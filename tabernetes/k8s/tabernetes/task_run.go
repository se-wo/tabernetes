package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// taskKubectl runs kubectl as the admin, whatever /root/.kube/config says:
// the user may change that file and its context (the CSR task of the CKAD).
// Tests replace it.
var taskKubectl = func(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return runKubectl(ctx, append([]string{"--kubeconfig=" + kubeconfigPath("admin")}, args...), stdin, stdout, stderr)
}

// taskRoot holds the files of the tasks, /root/tasks/<id>/. Tests replace it:
// under go_js_wasm_exec the file system is the one of the host.
var taskRoot = "/root/tasks"

// taskPollInterval is the pause between two rounds of failing checks,
// taskWaitLimit caps the wait of a task (tests make both short).
var (
	taskPollInterval = time.Second
	taskWaitLimit    = taskMaxWait
)

// errTaskSetup is a failed setup step: exit code 1.
var errTaskSetup = errors.New("setup failed")

// withNamespace puts "-n ns" in front of args unless args already choose a
// namespace. Only the flags before "--" count: what follows is the command in
// the container of a kubectl exec.
func withNamespace(args []string, ns string) []string {
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "-n" || a == "-A" || a == "--namespace" || a == "--all-namespaces" ||
			strings.HasPrefix(a, "--namespace=") || strings.HasPrefix(a, "--all-namespaces=") ||
			strings.HasPrefix(a, "-n") && !strings.HasPrefix(a, "--") {
			return args
		}
	}
	return append([]string{"-n", ns}, args...)
}

// kubectlIn runs kubectl in the namespace of the task and returns stdout,
// stderr and the exit code.
func kubectlIn(ctx context.Context, ns string, args []string, stdin io.Reader) (string, string, int) {
	var out, errOut bytes.Buffer
	code := taskKubectl(ctx, withNamespace(slices.Clone(args), ns), stdin, &out, &errOut)
	return out.String(), errOut.String(), code
}

// taskNamespaceOwner tells whether the namespace exists and the task id of
// its label ("" without the label).
func taskNamespaceOwner(ctx context.Context, ns string) (exists bool, owner string, err error) {
	var out, errOut bytes.Buffer
	code := taskKubectl(ctx, []string{"get", "namespace", ns, "-o", `jsonpath={.metadata.labels.tabernetes\.io/task}`}, nil, &out, &errOut)
	switch {
	case code == 0:
		return true, strings.TrimSpace(out.String()), nil
	case strings.Contains(errOut.String(), "NotFound") || strings.Contains(errOut.String(), "not found"):
		return false, "", nil
	}
	return false, "", fmt.Errorf("kubectl get namespace %s: %s", ns, taskFirstLine(errOut.String()))
}

// deleteTaskNamespace deletes the namespace of t if it exists and carries
// the label of t. It refuses any other namespace of the same name.
func deleteTaskNamespace(ctx context.Context, t *taskDef, out io.Writer) (bool, error) {
	exists, owner, err := taskNamespaceOwner(ctx, t.Namespace)
	if err != nil || !exists {
		return false, err
	}
	if owner != t.ID {
		return false, fmt.Errorf("namespace %s exists but is not the namespace of task %s (no label %s=%s); "+
			"it is left alone: delete or rename it yourself", t.Namespace, t.ID, taskLabel, t.ID)
	}
	fmt.Fprintf(out, "Deleting namespace %s ...\n", t.Namespace)
	var errOut bytes.Buffer
	if code := taskKubectl(ctx, []string{"delete", "namespace", t.Namespace, "--ignore-not-found", "--wait", "--timeout=90s"}, nil, io.Discard, &errOut); code != 0 {
		return true, fmt.Errorf("kubectl delete namespace %s: %s", t.Namespace, taskFirstLine(errOut.String()))
	}
	return true, nil
}

// startTask brings the task to its start state: a fresh namespace with the
// task label, the files, the manifests and the setup steps.
//
// It checks ctx before each step: kubectl notices a cancel only on its next
// write, so without the checks a step that starts after Ctrl-C would still
// run and could race a second "task start".
func startTask(ctx context.Context, t *taskDef, out io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := deleteTaskNamespace(ctx, t, out); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	fmt.Fprintf(out, "Setting up task %s in namespace %s ...\n", t.ID, t.Namespace)
	nsYAML := fmt.Sprintf("apiVersion: v1\nkind: Namespace\nmetadata:\n  name: %s\n  labels:\n    %s: %s\n", t.Namespace, taskLabel, t.ID)
	var errOut bytes.Buffer
	if code := taskKubectl(ctx, []string{"apply", "-f", "-"}, strings.NewReader(nsYAML), io.Discard, &errOut); code != 0 {
		return fmt.Errorf("%w: kubectl apply namespace %s: %s", errTaskSetup, t.Namespace, strings.TrimSpace(errOut.String()))
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	if len(t.Setup.Files) > 0 {
		dir := filepath.Join(taskRoot, t.ID)
		if _, err := os.Stat(dir); err == nil {
			fmt.Fprintf(out, "Recreating %s/ (your changes there are replaced).\n", dir)
		}
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("%w: %v", errTaskSetup, err)
		}
		for _, name := range slices.Sorted(maps.Keys(t.Setup.Files)) {
			p := filepath.Join(dir, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return fmt.Errorf("%w: %v", errTaskSetup, err)
			}
			if err := os.WriteFile(p, []byte(t.Setup.Files[name]), 0o644); err != nil {
				return fmt.Errorf("%w: %v", errTaskSetup, err)
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(t.Setup.Manifests) != "" {
		if _, stderr, code := kubectlIn(ctx, t.Namespace, []string{"apply", "-f", "-"}, strings.NewReader(t.Setup.Manifests)); code != 0 {
			return fmt.Errorf("%w: kubectl apply: %s", errTaskSetup, strings.TrimSpace(stderr))
		}
	}
	for _, step := range t.Setup.Kubectl {
		if err := ctx.Err(); err != nil {
			return err
		}
		if stdout, stderr, code := kubectlIn(ctx, t.Namespace, step, nil); code != 0 {
			return fmt.Errorf("%w: kubectl %s: %s", errTaskSetup, strings.Join(step, " "), strings.TrimSpace(stderr+stdout))
		}
	}
	return ctx.Err()
}

// checkResult is the outcome of one check.
type checkResult struct {
	ok  bool
	got string
}

// checkTask runs the checks of t and writes one ✓/✗ line for each. A
// failing check is tried again every taskPollInterval until it passes or
// the wait of the task is over: right after the user's last command, a
// rollout, an EndpointSlice or the ingress controller may not be there yet.
func checkTask(ctx context.Context, t *taskDef, out io.Writer) (passed, failed int) {
	wait, _ := t.wait()
	wait = min(wait, taskWaitLimit)
	fmt.Fprintf(out, "Task %s: %s (namespace %s)\n", t.ID, t.Title, t.Namespace)
	if wait > 0 {
		fmt.Fprintf(out, "checking ... (waits up to %v for the cluster to settle)\n", wait)
	}
	deadline := time.Now().Add(wait)
	results := make([]checkResult, len(t.Checks))
	for {
		pending := false
		for i, c := range t.Checks {
			if results[i].ok || ctx.Err() != nil {
				continue
			}
			results[i] = runCheck(ctx, t.Namespace, c)
			pending = pending || !results[i].ok
		}
		if !pending || ctx.Err() != nil || !time.Now().Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(taskPollInterval):
		}
	}
	if ctx.Err() != nil {
		// Ctrl-C: the prompt is back already, print nothing after it.
		for _, r := range results {
			if r.ok {
				passed++
			} else {
				failed++
			}
		}
		return passed, failed
	}
	for i, c := range t.Checks {
		if results[i].ok {
			passed++
			fmt.Fprintf(out, "  ✓ %s\n", c.Name)
			continue
		}
		failed++
		fmt.Fprintf(out, "  ✗ %s\n", c.Name)
		if results[i].got != "" {
			fmt.Fprintf(out, "      got: %s\n", strings.ReplaceAll(results[i].got, "\n", "\n           "))
		}
	}
	return passed, failed
}

func runCheck(ctx context.Context, ns string, c taskCheck) checkResult {
	timeout := taskCheckTimeout
	if c.Timeout != "" {
		timeout, _ = time.ParseDuration(c.Timeout)
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stdout, stderr, code := kubectlIn(cctx, ns, c.Kubectl, nil)
	if cctx.Err() != nil && ctx.Err() == nil {
		return checkResult{got: fmt.Sprintf("no answer within %v", timeout)}
	}
	ok, got := matchCheck(c, stdout, stderr, code)
	return checkResult{ok, got}
}

// matchCheck compares the result of a check's kubectl with what it expects.
// got is what to show when the check fails: the first lines of stdout, or
// the exit code and the first line of stderr.
func matchCheck(c taskCheck, stdout, stderr string, code int) (ok bool, got string) {
	out := strings.TrimSpace(stdout)
	codeOK := code == 0
	switch {
	case c.Fails:
		codeOK = code != 0
	case c.ExitCode != nil:
		codeOK = code == *c.ExitCode
	}
	outOK := true
	switch {
	case c.Equals != nil:
		outOK = out == strings.TrimSpace(*c.Equals)
	case c.Contains != "":
		outOK = strings.Contains(out, c.Contains)
	case c.Matches != "":
		outOK = regexp.MustCompile(c.Matches).MatchString(out)
	}
	if codeOK && outOK {
		return true, ""
	}
	lines := strings.Split(out, "\n")
	if len(lines) > 3 {
		lines = append(lines[:3], "...")
	}
	got = strings.Join(lines, "\n")
	if !codeOK {
		msg := fmt.Sprintf("exit code %d", code)
		if e := taskFirstLine(stderr); e != "" {
			msg += ": " + e
		}
		if got != "" {
			msg = got + "\n" + msg
		}
		got = msg
	}
	if got == "" {
		got = "(nothing)"
	}
	return false, got
}

func taskFirstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}
