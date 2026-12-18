package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	"mvdan.cc/sh/v3/interp"
	"mvdan.cc/sh/v3/syntax"
)

// useMemStore keeps the done marks of a test in memory: go_js_wasm_exec runs
// in Node.js, whose localStorage (Node.js 25+) is not the browser's.
func useMemStore(t *testing.T) *memStore {
	t.Helper()
	m := &memStore{}
	old := taskDone
	taskDone = m
	t.Cleanup(func() { taskDone = old })
	return m
}

func TestTasksEmbedded(t *testing.T) {
	useMemStore(t)
	tasks, err := embeddedTasks()
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 9 {
		t.Fatalf("%d tasks, want 9", len(tasks))
	}
	perDomain := map[string]int{}
	for _, task := range tasks {
		perDomain[task.Domain]++
		if strings.TrimSpace(task.Solution) == "" {
			t.Errorf("%s: no solution", task.ID)
		}
		// The text names the namespace, as exam texts do.
		if !strings.Contains(task.Text, task.Namespace) {
			t.Errorf("%s: the text does not name the namespace %s", task.ID, task.Namespace)
		}
		// The terminal shows the text as it is: pre-wrapped at 72 columns.
		for _, l := range strings.Split(task.Text, "\n") {
			if n := len([]rune(l)); n > 72 {
				t.Errorf("%s: text line of %d columns: %q", task.ID, n, l)
			}
		}
		// A solution is what a learner would type: no flag that the checks
		// may not use either, and it parses as a shell script.
		if _, err := syntax.NewParser().Parse(strings.NewReader(task.Solution), ""); err != nil {
			t.Errorf("%s: solution: %v", task.ID, err)
		}
	}
	for _, d := range []string{"Application Deployment", "Application Environment, Configuration and Security", "Services and Networking"} {
		if perDomain[d] != 3 {
			t.Errorf("%d tasks in %q, want 3", perDomain[d], d)
		}
	}
}

func TestTaskManifestsDecode(t *testing.T) {
	tasks, err := embeddedTasks()
	if err != nil {
		t.Fatal(err)
	}
	docSep := regexp.MustCompile(`(?m)^---\s*$`)
	for _, task := range tasks {
		for _, doc := range docSep.Split(task.Setup.Manifests, -1) {
			if strings.TrimSpace(doc) == "" {
				continue
			}
			obj, gvk, err := scheme.Codecs.UniversalDeserializer().Decode([]byte(doc), nil, nil)
			if err != nil {
				t.Errorf("%s: %v", task.ID, err)
				continue
			}
			m, err := meta.Accessor(obj)
			if err != nil {
				t.Errorf("%s: %s: %v", task.ID, gvk.Kind, err)
				continue
			}
			if ns := m.GetNamespace(); ns != "" && ns != task.Namespace {
				t.Errorf("%s: %s %s in namespace %s", task.ID, gvk.Kind, m.GetName(), ns)
			}
		}
	}
}

func TestTaskValidate(t *testing.T) {
	good := func() *taskDef {
		return &taskDef{
			APIVersion: taskAPIVersion, Kind: taskKind, ID: "x", Domain: "Services and Networking",
			Title: "x", Text: "x", Namespace: "task-x", Solution: "x",
			Checks: []taskCheck{{Name: "c", Kubectl: []string{"get", "pods"}}},
		}
	}
	if err := good().validate(); err != nil {
		t.Fatalf("good task: %v", err)
	}
	for name, change := range map[string]func(*taskDef){
		"no id":               func(d *taskDef) { d.ID = "" },
		"bad id":              func(d *taskDef) { d.ID = "A_b" },
		"bad domain":          func(d *taskDef) { d.Domain = "Networking" },
		"bad namespace":       func(d *taskDef) { d.Namespace = "task_x" },
		"namespace no prefix": func(d *taskDef) { d.Namespace = "default" },
		"no checks":           func(d *taskDef) { d.Checks = nil },
		"two matchers": func(d *taskDef) {
			d.Checks[0].Equals, d.Checks[0].Contains = ptr.To("a"), "b"
		},
		"bad regexp":         func(d *taskDef) { d.Checks[0].Matches = "(" },
		"exitCode and fails": func(d *taskDef) { d.Checks[0].ExitCode, d.Checks[0].Fails = ptr.To(1), true },
		"kubeconfig":         func(d *taskDef) { d.Checks[0].Kubectl = []string{"get", "pods", "--kubeconfig=/x"} },
		"server short":       func(d *taskDef) { d.Checks[0].Kubectl = []string{"-s", "https://x", "get", "pods"} },
		"token in setup":     func(d *taskDef) { d.Setup.Kubectl = [][]string{{"get", "pods", "--token", "x"}} },
		"as outside can-i":   func(d *taskDef) { d.Checks[0].Kubectl = []string{"get", "pods", "--as=system:serviceaccount:task-x:a"} },
		"as other namespace": func(d *taskDef) {
			d.Checks[0].Kubectl = []string{"auth", "can-i", "get", "pods", "--as=system:serviceaccount:kube-system:a"}
		},
		"as user": func(d *taskDef) { d.Checks[0].Kubectl = []string{"auth", "can-i", "get", "pods", "--as", "admin"} },
		"as in setup": func(d *taskDef) {
			d.Setup.Kubectl = [][]string{{"auth", "can-i", "get", "pods", "--as=system:serviceaccount:task-x:a"}}
		},
		"file ..":         func(d *taskDef) { d.Setup.Files = map[string]string{"../x": ""} },
		"file absolute":   func(d *taskDef) { d.Setup.Files = map[string]string{"/etc/x": ""} },
		"wait too long":   func(d *taskDef) { d.Wait = "10m" },
		"bad timeout":     func(d *taskDef) { d.Checks[0].Timeout = "soon" },
		"check w/o name":  func(d *taskDef) { d.Checks[0].Name = "" },
		"bad api version": func(d *taskDef) { d.APIVersion = "v1" },
	} {
		d := good()
		change(d)
		if err := d.validate(); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	// What is allowed: --as of a ServiceAccount of the task for auth can-i,
	// and flags of the command in the container.
	for _, argv := range [][]string{
		{"auth", "can-i", "get", "pods", "--as=system:serviceaccount:task-x:a"},
		{"auth", "can-i", "get", "pods", "--as", "system:serviceaccount:task-x:a"},
		{"exec", "p", "--", "wget", "-s", "--token=x"},
		{"get", "pods", "--sort-by=.metadata.name"},
	} {
		d := good()
		d.Checks[0].Kubectl = argv
		if err := d.validate(); err != nil {
			t.Errorf("%q: %v", argv, err)
		}
	}
}

func TestLoadTasks(t *testing.T) {
	task := func(id, ns string) *fstest.MapFile {
		return &fstest.MapFile{Data: []byte(`apiVersion: tabernetes.io/v1alpha1
kind: Task
id: ` + id + `
domain: Services and Networking
title: t
namespace: ` + ns + `
text: t
checks:
- name: c
  kubectl: [get, pods]
solution: s
`)}
	}
	if _, err := loadTasks(fstest.MapFS{"t/a.yaml": task("a", "task-a"), "t/b.yaml": task("b", "task-b")}, "t"); err != nil {
		t.Errorf("two good tasks: %v", err)
	}
	for name, fsys := range map[string]fstest.MapFS{
		"id is not the file name": {"t/a.yaml": task("b", "task-a")},
		"namespace twice":         {"t/a.yaml": task("a", "task-a"), "t/b.yaml": task("b", "task-a")},
		"unknown field":           {"t/a.yaml": {Data: append(task("a", "task-a").Data, "color: red\n"...)}},
	} {
		if _, err := loadTasks(fsys, "t"); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestWithNamespace(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want []string
	}{
		{[]string{"get", "pods"}, []string{"-n", "ns", "get", "pods"}},
		{[]string{"get", "pods", "-n", "x"}, []string{"get", "pods", "-n", "x"}},
		{[]string{"get", "pods", "-nx"}, []string{"get", "pods", "-nx"}},
		{[]string{"get", "pods", "--namespace=x"}, []string{"get", "pods", "--namespace=x"}},
		{[]string{"get", "pods", "-A"}, []string{"get", "pods", "-A"}},
		{[]string{"exec", "a", "--", "wget", "-n", "x"}, []string{"-n", "ns", "exec", "a", "--", "wget", "-n", "x"}},
		{[]string{"exec", "a", "--", "sh", "-c", "-n"}, []string{"-n", "ns", "exec", "a", "--", "sh", "-c", "-n"}},
		{[]string{"get", "pods", "--no-headers"}, []string{"-n", "ns", "get", "pods", "--no-headers"}},
	} {
		if got := withNamespace(slices.Clone(tc.args), "ns"); !slices.Equal(got, tc.want) {
			t.Errorf("withNamespace(%q) = %q, want %q", tc.args, got, tc.want)
		}
	}
}

func TestMatchCheck(t *testing.T) {
	for _, tc := range []struct {
		name   string
		c      taskCheck
		stdout string
		code   int
		ok     bool
	}{
		{"exit 0", taskCheck{}, "", 0, true},
		{"exit 1", taskCheck{}, "", 1, false},
		{"equals trimmed", taskCheck{Equals: ptr.To("a")}, " a\n", 0, true},
		{"equals other", taskCheck{Equals: ptr.To("a")}, "ab", 0, false},
		{"equals empty", taskCheck{Equals: ptr.To("")}, "\n", 0, true},
		{"equals but exit 1", taskCheck{Equals: ptr.To("a")}, "a", 1, false},
		{"contains", taskCheck{Contains: "b"}, "abc", 0, true},
		{"contains not", taskCheck{Contains: "x"}, "abc", 0, false},
		{"matches", taskCheck{Matches: "^[0-9]+$"}, "42\n", 0, true},
		{"matches not", taskCheck{Matches: "^[0-9]+$"}, "4a", 0, false},
		{"exitCode", taskCheck{ExitCode: ptr.To(1)}, "", 1, true},
		{"exitCode other", taskCheck{ExitCode: ptr.To(1)}, "", 2, false},
		{"fails", taskCheck{Fails: true, Equals: ptr.To("no")}, "no", 1, true},
		{"fails but exit 0", taskCheck{Fails: true}, "", 0, false},
	} {
		ok, got := matchCheck(tc.c, tc.stdout, "boom\nmore", tc.code)
		if ok != tc.ok {
			t.Errorf("%s: ok = %v, want %v (got %q)", tc.name, ok, tc.ok, got)
		}
		if !ok && got == "" {
			t.Errorf("%s: no got", tc.name)
		}
	}
	_, got := matchCheck(taskCheck{}, "", "error: not found\nmore", 1)
	if got != "exit code 1: error: not found" {
		t.Errorf("got = %q", got)
	}
	_, got = matchCheck(taskCheck{Equals: ptr.To("x")}, "1\n2\n3\n4\n", "", 0)
	if got != "1\n2\n3\n..." {
		t.Errorf("got = %q", got)
	}
}

// fakeKubectl records the kubectl calls of the task code and answers them
// with answer.
type fakeKubectl struct {
	calls  [][]string
	stdins []string
	answer func(args []string) (stdout, stderr string, code int)
}

func (f *fakeKubectl) install(t *testing.T) {
	t.Helper()
	old, oldRoot, oldPoll, oldWait := taskKubectl, taskRoot, taskPollInterval, taskWaitLimit
	taskKubectl = func(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
		args = append([]string{"--kubeconfig=" + kubeconfigPath("admin")}, args...)
		in := ""
		if stdin != nil {
			b, _ := io.ReadAll(stdin)
			in = string(b)
		}
		f.calls, f.stdins = append(f.calls, args), append(f.stdins, in)
		o, e, code := f.answer(args[1:])
		io.WriteString(stdout, o)
		io.WriteString(stderr, e)
		return code
	}
	taskRoot = t.TempDir()
	taskPollInterval, taskWaitLimit = time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { taskKubectl, taskRoot, taskPollInterval, taskWaitLimit = old, oldRoot, oldPoll, oldWait })
}

func TestTaskStartAndCheck(t *testing.T) {
	useMemStore(t)
	task, err := decodeTask([]byte(`apiVersion: tabernetes.io/v1alpha1
kind: Task
id: demo
domain: Application Deployment
title: Demo
namespace: task-demo
text: Do it in task-demo.
wait: 50ms
setup:
  files:
    base/a.yaml: "a: 1\n"
  manifests: |
    apiVersion: v1
    kind: ConfigMap
    metadata:
      name: cm
  kubectl:
  - [rollout, status, deployment/web]
checks:
- name: image
  kubectl: [get, deployment, web, -o, "jsonpath={.spec.template.spec.containers[0].image}"]
  equals: nginx:1.28
- name: exec
  kubectl: [exec, client, --, wget, -qO-, http://web]
  contains: Welcome
solution: echo
`))
	if err != nil {
		t.Fatal(err)
	}

	f := &fakeKubectl{}
	image := "nginx:1.27"
	f.answer = func(args []string) (string, string, int) {
		switch {
		case args[0] == "get" && args[1] == "namespace":
			return "demo", "", 0
		case args[0] == "-n" && args[2] == "get":
			return image, "", 0
		case args[0] == "-n" && args[2] == "exec":
			return "<h1>Welcome to nginx!</h1>", "", 0
		}
		return "", "", 0
	}
	f.install(t)

	var out bytes.Buffer
	if err := startTask(context.Background(), task, &out); err != nil {
		t.Fatalf("start: %v\n%s", err, out.String())
	}
	admin := "--kubeconfig=" + kubeconfigPath("admin")
	want := [][]string{
		{admin, "get", "namespace", "task-demo", "-o", `jsonpath={.metadata.labels.tabernetes\.io/task}`},
		{admin, "delete", "namespace", "task-demo", "--ignore-not-found", "--wait", "--timeout=90s"},
		{admin, "apply", "-f", "-"},
		{admin, "-n", "task-demo", "apply", "-f", "-"},
		{admin, "-n", "task-demo", "rollout", "status", "deployment/web"},
	}
	if len(f.calls) != len(want) {
		t.Fatalf("calls:\n%q\nwant\n%q", f.calls, want)
	}
	for i := range want {
		if !slices.Equal(f.calls[i], want[i]) {
			t.Errorf("call %d: %q, want %q", i, f.calls[i], want[i])
		}
	}
	if !strings.Contains(f.stdins[2], "tabernetes.io/task: demo") || !strings.Contains(f.stdins[2], "name: task-demo") {
		t.Errorf("namespace manifest: %q", f.stdins[2])
	}
	if !strings.Contains(f.stdins[3], "kind: ConfigMap") {
		t.Errorf("manifests: %q", f.stdins[3])
	}
	if b, err := os.ReadFile(filepath.Join(taskRoot, "demo", "base", "a.yaml")); err != nil || string(b) != "a: 1\n" {
		t.Errorf("file: %q, %v", b, err)
	}

	// One check fails: exit 1 in taskCmd, no done mark.
	out.Reset()
	passed, failed := checkTask(context.Background(), task, &out)
	if passed != 1 || failed != 1 {
		t.Errorf("passed %d, failed %d; want 1, 1\n%s", passed, failed, out.String())
	}
	if !strings.Contains(out.String(), "✗ image\n      got: nginx:1.27\n") || !strings.Contains(out.String(), "✓ exec\n") {
		t.Errorf("output:\n%s", out.String())
	}
	for _, c := range f.calls[5:] {
		if c[0] != admin || c[1] != "-n" || c[2] != "task-demo" {
			t.Errorf("check call %q: not admin in task-demo", c)
		}
	}

	// A check that passes only on a later try passes.
	calls := 0
	f.answer = func(args []string) (string, string, int) {
		calls++
		if args[2] == "get" && calls > 3 {
			return "nginx:1.28", "", 0
		}
		return "<h1>Welcome to nginx!</h1>", "", 0
	}
	out.Reset()
	if passed, failed := checkTask(context.Background(), task, &out); passed != 2 || failed != 0 {
		t.Errorf("retry: passed %d, failed %d\n%s", passed, failed, out.String())
	}

	// A namespace of the same name without the label is not deleted.
	f.answer = func(args []string) (string, string, int) {
		if args[0] == "get" {
			return "", "", 0
		}
		t.Errorf("unexpected call %q", args)
		return "", "", 1
	}
	f.calls = nil
	if err := startTask(context.Background(), task, &out); err == nil || !strings.Contains(err.Error(), "left alone") {
		t.Errorf("start over a foreign namespace: %v", err)
	}
	if len(f.calls) != 1 {
		t.Errorf("calls: %q", f.calls)
	}
}

// taskSh runs script with the task command and the coreutils.
func taskSh(t *testing.T, script string) (string, int) {
	t.Helper()
	var out bytes.Buffer
	handler := func(next interp.ExecHandlerFunc) interp.ExecHandlerFunc {
		return func(ctx context.Context, args []string) error {
			if args[0] == "task" {
				return taskCmd(ctx, interp.HandlerCtx(ctx), args[1:])
			}
			return next(ctx, args)
		}
	}
	r, err := interp.New(interp.StdIO(strings.NewReader(""), &out, &out), interp.Dir(t.TempDir()), interp.ExecHandlers(handler))
	if err != nil {
		t.Fatal(err)
	}
	f, err := syntax.NewParser().Parse(strings.NewReader(script), "")
	if err != nil {
		t.Fatal(err)
	}
	err = r.Run(context.Background(), f)
	code := 0
	if st, ok := interp.IsExitStatus(err); ok {
		code = int(st)
	} else if err != nil {
		t.Fatalf("%s: %v", script, err)
	}
	return out.String(), code
}

func TestTaskCmd(t *testing.T) {
	store := useMemStore(t)
	setCurrentTask(nil)
	t.Cleanup(func() { setCurrentTask(nil) })
	f := &fakeKubectl{answer: func(args []string) (string, string, int) {
		if args[0] == "get" && args[1] == "namespace" {
			return "", `Error from server (NotFound): namespaces "x" not found`, 1
		}
		return "", "", 0
	}}
	f.install(t)

	out, code := taskSh(t, "task")
	if code != 0 || strings.Count(out, "\n  ") != 9 || !strings.Contains(out, "0 of 9 done") ||
		!strings.Contains(out, "issues/new") || !strings.Contains(out, "Start with: task start ") {
		t.Errorf("task: %d\n%s", code, out)
	}
	for _, tc := range []struct {
		script string
		code   int
		want   string
	}{
		{"task check", 2, "no current task"},
		{"task show", 2, "no current task"},
		{"task reset", 2, "no current task"},
		{"task start", 2, "usage"},
		{"task start nope", 2, `no task "nope"`},
		{"task bogus", 2, "usage"},
		{"task help", 0, "issues/new"},
		{"task solution deploy-rollout", 0, "-- spoiler"},
		{"task solution config-rbac", 0, "create rolebinding"},
		{"task reset svc-fix", 0, "is reset"},
	} {
		out, code := taskSh(t, tc.script)
		if code != tc.code || !strings.Contains(out, tc.want) {
			t.Errorf("%s: %d, want %d with %q\n%s", tc.script, code, tc.code, tc.want, out)
		}
	}

	// start makes the task current; show and check use it.
	out, code = taskSh(t, "task start svc-fix && task show")
	if code != 0 || !strings.Contains(out, "Namespace: task-svcfix") || !strings.Contains(out, "Task svc-fix: Repair") {
		t.Errorf("start: %d\n%s", code, out)
	}
	// The fake answers "" to every check: they fail.
	out, code = taskSh(t, "task check")
	if code != 1 || !strings.Contains(out, "✗") || !strings.Contains(out, "checks failed") {
		t.Errorf("check: %d\n%s", code, out)
	}
	if store.load()["svc-fix"] {
		t.Error("svc-fix marked done after a failed check")
	}
	store.save(map[string]bool{"svc-fix": true})
	out, _ = taskSh(t, "task list")
	if !strings.Contains(out, "✓ svc-fix") || !strings.Contains(out, "1 of 9 done") {
		t.Errorf("list after done:\n%s", out)
	}
	out, _ = taskSh(t, "task list --reset")
	if !strings.Contains(out, "0 of 9 done") || len(store.load()) != 0 {
		t.Errorf("list --reset:\n%s", out)
	}
}

func TestTaskCheckDone(t *testing.T) {
	store := useMemStore(t)
	t.Cleanup(func() { setCurrentTask(nil) })
	tasks, _ := embeddedTasks()
	setCurrentTask(embeddedTask(t, tasks, "config-rbac"))
	f := &fakeKubectl{answer: rbacAnswer("Role/pod-reader/monitor", "no")}
	f.install(t)
	out, code := taskSh(t, "task check")
	if code != 0 || !strings.Contains(out, "All 9 checks pass") || !store.load()["config-rbac"] ||
		!strings.Contains(out, "issues/new?template=practice-feedback.md") {
		t.Errorf("check: %d\n%s", code, out)
	}
}

func embeddedTask(t *testing.T, tasks []*taskDef, id string) *taskDef {
	t.Helper()
	for _, task := range tasks {
		if task.ID == id {
			return task
		}
	}
	t.Fatalf("no task %s", id)
	return nil
}

// rbacAnswer answers the checks of config-rbac as a cluster would where
// the roleRef and subjects of RoleBinding pod-reader read binding, and where
// "auth can-i get secrets" says secrets.
func rbacAnswer(binding, secrets string) func(args []string) (string, string, int) {
	return func(args []string) (string, string, int) {
		s := strings.Join(args, " ")
		switch {
		case strings.Contains(s, "can-i delete"):
			return "no\n", "", 1
		case strings.Contains(s, "can-i get secrets"):
			if secrets == "no" {
				return "no\n", "", 1
			}
			return "yes\n", "", 0
		case strings.Contains(s, "get rolebinding pod-reader"):
			return binding, "", 0
		case strings.Contains(s, "can-i"):
			return "yes\n", "", 0
		case strings.Contains(s, "get serviceaccount"):
			return "serviceaccount/monitor", "", 0
		case strings.Contains(s, "serviceAccountName"):
			return "monitor", "", 0
		}
		return "", "", 0
	}
}

// Answers that are correct, or wrong, in a way the first checks of a task
// did not tell apart.
func TestTaskChecksAlternativeAnswers(t *testing.T) {
	tasks, err := embeddedTasks()
	if err != nil {
		t.Fatal(err)
	}
	// securityContext with an emptyDir on /tmp and drop [ALL, NET_RAW]: correct.
	secure := func(touch, drop string) func(args []string) (string, string, int) {
		return func(args []string) (string, string, int) {
			s := strings.Join(args, " ")
			switch {
			case strings.Contains(s, "id -u"):
				return "1000\n", "", 0
			case strings.Contains(s, "id -g"):
				return "3000\n", "", 0
			case strings.Contains(s, "touch /x"):
				return touch, "", 0
			case strings.Contains(s, "readOnlyRootFilesystem"):
				return "true", "", 0
			case strings.Contains(s, "allowPrivilegeEscalation"):
				return "false", "", 0
			case strings.Contains(s, "capabilities.drop"):
				return drop, "", 0
			}
			return "", "", 0
		}
	}
	netpol := func(ports string) func(args []string) (string, string, int) {
		return func(args []string) (string, string, int) {
			s := strings.Join(args, " ")
			switch {
			case strings.Contains(s, "-o name"):
				return "networkpolicy.networking.k8s.io/db-allow-backend", "", 0
			case strings.Contains(s, "ports[*].port"):
				return ports, "", 0
			case strings.Contains(s, "exec backend"):
				return "<h1>Welcome to nginx!</h1>", "", 0
			case strings.Contains(s, "exec other"):
				return "blocked\n", "", 0
			}
			return "", "", 0
		}
	}
	for _, tc := range []struct {
		name, id string
		answer   func(args []string) (string, string, int)
		failed   int
		want     string
	}{
		{"rbac solution", "config-rbac", rbacAnswer("Role/pod-reader/monitor", "no"), 0, ""},
		// ClusterRole view grants no secrets: only the roleRef check tells.
		{"rbac with ClusterRole view", "config-rbac", rbacAnswer("ClusterRole/view/monitor", "no"), 1, "✗ RoleBinding pod-reader gives Role pod-reader to monitor"},
		{"rbac with a Role on all resources", "config-rbac", rbacAnswer("Role/pod-reader/monitor", "yes"), 1, "✗ monitor may not get secrets"},
		{"secure, emptyDir on /tmp", "config-security", secure("touch: /x: Read-only file system\n", "ALL NET_RAW"), 0, ""},
		{"secure, writable root", "config-security", secure("touch: /x: Permission denied\n", "ALL"), 1, "✗ secure cannot write to its root file system"},
		{"secure, drop NET_RAW only", "config-security", secure("touch: /x: Read-only file system\n", "NET_RAW"), 1, "✗ secure drops all capabilities"},
		{"netpol, port 80", "svc-netpol", netpol("80"), 0, ""},
		{"netpol, all ports", "svc-netpol", netpol(""), 1, "✗ db-allow-backend allows only port 80"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeKubectl{answer: tc.answer}
			f.install(t)
			var out bytes.Buffer
			_, failed := checkTask(context.Background(), embeddedTask(t, tasks, tc.id), &out)
			if failed != tc.failed || !strings.Contains(out.String(), tc.want) {
				t.Errorf("failed %d, want %d (%q)\n%s", failed, tc.failed, tc.want, out.String())
			}
		})
	}
}

// After Ctrl-C, start runs no further kubectl step, and check prints
// nothing: the prompt is back already.
func TestTaskCancel(t *testing.T) {
	tasks, err := embeddedTasks()
	if err != nil {
		t.Fatal(err)
	}
	task := embeddedTask(t, tasks, "config-rbac")
	ctx, cancel := context.WithCancel(context.Background())
	f := &fakeKubectl{}
	f.answer = func(args []string) (string, string, int) {
		if args[0] == "get" && args[1] == "namespace" {
			return "", `Error from server (NotFound): namespaces "x" not found`, 1
		}
		if args[0] == "apply" {
			cancel() // Ctrl-C while the namespace is applied
		}
		return "", "", 0
	}
	f.install(t)
	var out bytes.Buffer
	if err := startTask(ctx, task, &out); err != context.Canceled {
		t.Errorf("start: %v", err)
	}
	if len(f.calls) != 2 {
		t.Errorf("calls after the cancel: %q", f.calls)
	}

	out.Reset()
	ctx, cancel = context.WithCancel(context.Background())
	f.answer = func(args []string) (string, string, int) {
		cancel() // Ctrl-C during the first check
		return "", "", 1
	}
	passed, failed := checkTask(ctx, task, &out)
	if passed != 0 || failed != len(task.Checks) || strings.ContainsAny(out.String(), "✓✗") {
		t.Errorf("check after cancel: %d, %d\n%s", passed, failed, out.String())
	}
}

// Outside a page, localStorage is missing or (Node.js 25+) without working
// methods: the store keeps nothing and does not panic.
func TestTaskLocalStoreOutsidePage(t *testing.T) {
	var s localStore
	s.save(map[string]bool{"x": true})
	if done := s.load(); done == nil || len(done) != 0 && !done["x"] {
		t.Errorf("load = %v", done)
	}
	s.save(nil)
}

func TestTaskComplete(t *testing.T) {
	if !slices.Contains(commandNames("ta", nil), "task") {
		t.Error("commandNames: no task")
	}
	s := &shell{}
	for line, want := range map[string]string{
		"task st":        "start",
		"task start svc": "svc-fix",
		"task reset --":  "--all",
		"task list --":   "--reset",
	} {
		if c := s.complete(line, nil); !slices.Contains(c.items, want) {
			t.Errorf("complete(%q) = %q, want %q in it", line, c.items, want)
		}
	}
}
