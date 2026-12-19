package main

import (
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"sigs.k8s.io/yaml"
)

// The format of a practice task (docs/practice-tasks.md). The embedded tasks
// are in tasks/; a task from a file or URL will use the same format and the
// same checks of validate.

const (
	taskAPIVersion = "tabernetes.io/v1alpha1"
	taskKind       = "Task"
	// taskNamespacePrefix starts every task namespace, so that "task start"
	// never meets a namespace of the user by chance.
	taskNamespacePrefix = "task-"
	// taskLabel marks a namespace as owned by a task. start and reset delete
	// only namespaces with this label.
	taskLabel = "tabernetes.io/task"
	// taskDefaultWait is how long "task check" retries a failing check: the
	// cluster needs some seconds to settle after the user's last command.
	taskDefaultWait  = 15 * time.Second
	taskMaxWait      = 60 * time.Second
	taskCheckTimeout = 20 * time.Second
)

// ckadDomains are the five domains of the CKAD, in the order of the
// curriculum. "task list" groups by them.
var ckadDomains = []string{
	"Application Design and Build",
	"Application Deployment",
	"Application Observability and Maintenance",
	"Application Environment, Configuration and Security",
	"Services and Networking",
}

type taskDef struct {
	APIVersion string      `json:"apiVersion"`
	Kind       string      `json:"kind"`
	ID         string      `json:"id"`
	Domain     string      `json:"domain"`
	Title      string      `json:"title"`
	Namespace  string      `json:"namespace"`
	Text       string      `json:"text"`
	Setup      taskSetup   `json:"setup"`
	Wait       string      `json:"wait,omitempty"`
	Checks     []taskCheck `json:"checks"`
	Solution   string      `json:"solution"`
}

type taskSetup struct {
	// Files are written to /root/tasks/<id>/, the keys are relative paths.
	Files map[string]string `json:"files,omitempty"`
	// Manifests are applied in the task namespace.
	Manifests string `json:"manifests,omitempty"`
	// Kubectl are more steps after the manifests, for example a rollout
	// status or a set image.
	Kubectl [][]string `json:"kubectl,omitempty"`
}

type taskCheck struct {
	Name string `json:"name"`
	// Kubectl is the argv after "kubectl". "-n <namespace>" goes in front
	// unless a namespace flag comes before "--".
	Kubectl  []string `json:"kubectl"`
	Equals   *string  `json:"equals,omitempty"`
	Contains string   `json:"contains,omitempty"`
	Matches  string   `json:"matches,omitempty"`
	ExitCode *int     `json:"exitCode,omitempty"`
	Fails    bool     `json:"fails,omitempty"`
	Timeout  string   `json:"timeout,omitempty"`
}

var (
	taskIDRe    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$`)
	dnsLabelRe  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	taskNoFlags = []string{
		// The runner sets the identity and the cluster of every command.
		"--kubeconfig", "--server", "--token", "--as", "--as-group", "--as-uid",
		"--context", "--user", "--cluster", "--username", "--password",
		"--certificate-authority", "--client-certificate", "--client-key",
		"--insecure-skip-tls-verify", "--tls-server-name",
	}
)

// decodeTask decodes one task definition and validates it.
func decodeTask(b []byte) (*taskDef, error) {
	var t taskDef
	if err := yaml.UnmarshalStrict(b, &t); err != nil {
		return nil, err
	}
	if err := t.validate(); err != nil {
		if t.ID != "" {
			return nil, fmt.Errorf("task %s: %w", t.ID, err)
		}
		return nil, err
	}
	return &t, nil
}

func (t *taskDef) validate() error {
	switch {
	case t.APIVersion != taskAPIVersion || t.Kind != taskKind:
		return fmt.Errorf("apiVersion/kind must be %s/%s", taskAPIVersion, taskKind)
	case !taskIDRe.MatchString(t.ID):
		return fmt.Errorf("id %q: lower case letters, digits and -, at most 40", t.ID)
	case !slices.Contains(ckadDomains, t.Domain):
		return fmt.Errorf("domain %q is not a CKAD domain", t.Domain)
	case strings.TrimSpace(t.Title) == "" || strings.TrimSpace(t.Text) == "":
		return fmt.Errorf("title and text are required")
	case !dnsLabelRe.MatchString(t.Namespace) || !strings.HasPrefix(t.Namespace, taskNamespacePrefix):
		return fmt.Errorf("namespace %q: a DNS label that starts with %q", t.Namespace, taskNamespacePrefix)
	case len(t.Checks) == 0:
		return fmt.Errorf("no checks")
	}
	if _, err := t.wait(); err != nil {
		return err
	}
	for name := range t.Setup.Files {
		if name == "" || path.IsAbs(name) || path.Clean(name) != name || name == ".." || strings.HasPrefix(name, "../") {
			return fmt.Errorf("setup file %q: a relative path without ..", name)
		}
	}
	for _, step := range t.Setup.Kubectl {
		if err := t.checkArgv(step, false); err != nil {
			return fmt.Errorf("setup step %q: %w", strings.Join(step, " "), err)
		}
	}
	for i, c := range t.Checks {
		if err := t.validateCheck(c); err != nil {
			return fmt.Errorf("check %d (%s): %w", i+1, c.Name, err)
		}
	}
	return nil
}

func (t *taskDef) validateCheck(c taskCheck) error {
	n := 0
	for _, set := range []bool{c.Equals != nil, c.Contains != "", c.Matches != ""} {
		if set {
			n++
		}
	}
	switch {
	case strings.TrimSpace(c.Name) == "":
		return fmt.Errorf("no name")
	case n > 1:
		return fmt.Errorf("at most one of equals, contains, matches")
	case c.ExitCode != nil && c.Fails:
		return fmt.Errorf("exitCode and fails exclude each other")
	}
	if c.Matches != "" {
		if _, err := regexp.Compile(c.Matches); err != nil {
			return err
		}
	}
	if c.Timeout != "" {
		if d, err := time.ParseDuration(c.Timeout); err != nil || d <= 0 || d > 2*time.Minute {
			return fmt.Errorf("timeout %q: a duration up to 2m", c.Timeout)
		}
	}
	return t.checkArgv(c.Kubectl, true)
}

// checkArgv refuses flags that change the identity or the cluster of kubectl.
// Only "auth can-i" in a check may ask as a ServiceAccount of the task
// namespace: --as=system:serviceaccount:<namespace>:<name>.
func (t *taskDef) checkArgv(argv []string, check bool) error {
	if len(argv) == 0 {
		return fmt.Errorf("empty kubectl argv")
	}
	canI := check && len(argv) >= 2 && argv[0] == "auth" && argv[1] == "can-i"
	for i, a := range argv {
		if a == "--" {
			break // the command in the container
		}
		if a == "-s" || strings.HasPrefix(a, "-s") && !strings.HasPrefix(a, "--") {
			return fmt.Errorf("flag %s is not allowed", a)
		}
		for _, f := range taskNoFlags {
			if a != f && !strings.HasPrefix(a, f+"=") {
				continue
			}
			if f == "--as" && canI {
				v, ok := strings.CutPrefix(a, "--as=")
				if !ok && i+1 < len(argv) {
					v, ok = argv[i+1], true
				}
				if sa, found := strings.CutPrefix(v, "system:serviceaccount:"+t.Namespace+":"); ok && found && dnsLabelRe.MatchString(sa) {
					continue
				}
				return fmt.Errorf("--as only as system:serviceaccount:%s:<name>", t.Namespace)
			}
			return fmt.Errorf("flag %s is not allowed", f)
		}
	}
	return nil
}

// wait is how long "task check" retries failing checks.
func (t *taskDef) wait() (time.Duration, error) {
	if t.Wait == "" {
		return taskDefaultWait, nil
	}
	d, err := time.ParseDuration(t.Wait)
	if err != nil || d < 0 || d > taskMaxWait {
		return 0, fmt.Errorf("wait %q: a duration up to %v", t.Wait, taskMaxWait)
	}
	return d, nil
}

// loadTasks reads, decodes and validates dir/*.yaml of fsys, sorted by CKAD
// domain, then id. The file name must be the id.
func loadTasks(fsys fs.FS, dir string) ([]*taskDef, error) {
	names, err := fs.Glob(fsys, path.Join(dir, "*.yaml"))
	if err != nil {
		return nil, err
	}
	var tasks []*taskDef
	ids, namespaces := map[string]bool{}, map[string]bool{}
	for _, name := range names {
		b, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, err
		}
		t, err := decodeTask(b)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if want := strings.TrimSuffix(path.Base(name), ".yaml"); t.ID != want {
			return nil, fmt.Errorf("%s: id %q must be %q", name, t.ID, want)
		}
		if ids[t.ID] || namespaces[t.Namespace] {
			return nil, fmt.Errorf("%s: id or namespace used twice", name)
		}
		ids[t.ID], namespaces[t.Namespace] = true, true
		tasks = append(tasks, t)
	}
	slices.SortStableFunc(tasks, func(a, b *taskDef) int {
		if d := slices.Index(ckadDomains, a.Domain) - slices.Index(ckadDomains, b.Domain); d != 0 {
			return d
		}
		return strings.Compare(a.ID, b.ID)
	})
	return tasks, nil
}
