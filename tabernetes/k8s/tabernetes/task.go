package main

import (
	"bytes"
	"context"
	"embed"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"mvdan.cc/sh/v3/interp"
)

// task is the practice mode: CKAD-style tasks with a start state and a check
// (docs/practice-tasks.md).
//
//	task [list] [--reset]   the tasks, ✓ for the finished ones
//	task start <id>         reset the namespace of the task, set it up, show it
//	task show [<id>]        the text of the current task
//	task check [<id>]       run the checks of the current task
//	task solution <id>      a model solution
//	task reset [<id>|--all] delete the namespace and files of a task

//go:embed tasks/*.yaml
var taskFS embed.FS

// taskFeedback is where a learner reports a task or a difference from a real
// cluster: the experiment of the practice mode counts on it.
const taskFeedback = "Feedback (a wrong check, something unlike a real cluster): https://github.com/se-wo/tabernetes/issues/new?template=practice-feedback.md"

var embeddedTasks = sync.OnceValues(func() ([]*taskDef, error) { return loadTasks(taskFS, "tasks") })

// taskState is the current task. A reload gives a fresh cluster, so it
// lives only as long as the page.
var taskState struct {
	sync.Mutex
	current *taskDef
}

func currentTask() *taskDef {
	taskState.Lock()
	defer taskState.Unlock()
	return taskState.current
}

func setCurrentTask(t *taskDef) {
	taskState.Lock()
	defer taskState.Unlock()
	taskState.current = t
}

const taskUsage = `usage: task [list] [--reset]   list the tasks (--reset forgets which are done)
       task start <id>          set up a task in its own namespace and show it
       task show [<id>]         show the current task again
       task check [<id>]        check the result (exit code 0: all checks pass)
       task solution <id>       show a model solution
       task reset [<id>|--all]  delete the namespace and files of a task
`

func taskCmd(ctx context.Context, hc interp.HandlerContext, args []string) error {
	tasks, err := embeddedTasks()
	if err != nil {
		fmt.Fprintf(hc.Stderr, "task: %v\n", err)
		return interp.ExitStatus(1)
	}
	sub := "list"
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	usage := func() error {
		fmt.Fprint(hc.Stderr, taskUsage)
		return interp.ExitStatus(2)
	}
	// find resolves the id argument, or the current task without one.
	find := func(optional bool) (*taskDef, error) {
		if len(args) > 1 {
			return nil, usage()
		}
		if len(args) == 0 {
			if t := currentTask(); optional && t != nil {
				return t, nil
			}
			if optional {
				fmt.Fprintln(hc.Stderr, "task: no current task: task start <id>")
				return nil, interp.ExitStatus(2)
			}
			return nil, usage()
		}
		for _, t := range tasks {
			if t.ID == args[0] {
				return t, nil
			}
		}
		fmt.Fprintf(hc.Stderr, "task: no task %q: task list shows them\n", args[0])
		return nil, interp.ExitStatus(2)
	}

	switch sub {
	case "help", "-h", "--help":
		fmt.Fprint(hc.Stdout, taskUsage)
		fmt.Fprintln(hc.Stdout, taskFeedback)
		return nil
	case "list", "ls":
		switch {
		case len(args) == 1 && args[0] == "--reset":
			taskDone.save(map[string]bool{})
			fmt.Fprintln(hc.Stdout, "Forgot which tasks are done.")
		case len(args) > 0:
			return usage()
		}
		taskList(hc.Stdout, tasks)
		return nil
	case "show":
		t, err := find(true)
		if err != nil {
			return err
		}
		taskShow(hc.Stdout, t)
		return nil
	case "solution":
		t, err := find(false)
		if err != nil {
			return err
		}
		fmt.Fprintf(hc.Stdout, "-- spoiler: a solution of %s --\n%s", t.ID, t.Solution)
		if !strings.HasSuffix(t.Solution, "\n") {
			fmt.Fprintln(hc.Stdout)
		}
		return nil
	case "start":
		t, err := find(false)
		if err != nil {
			return err
		}
		return inBackground(ctx, func(ctx context.Context) error {
			if err := startTask(ctx, t, hc.Stdout); err != nil {
				return err
			}
			setCurrentTask(t)
			fmt.Fprintln(hc.Stdout)
			taskShow(hc.Stdout, t)
			taskOthers(ctx, hc.Stdout, t)
			return nil
		}, hc.Stderr)
	case "check":
		t, err := find(true)
		if err != nil {
			return err
		}
		return inBackground(ctx, func(ctx context.Context) error {
			passed, failed := checkTask(ctx, t, hc.Stdout)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if failed > 0 {
				fmt.Fprintf(hc.Stdout, "%d of %d checks failed.\n", failed, passed+failed)
				return interp.ExitStatus(1)
			}
			done := taskDone.load()
			done[t.ID] = true
			taskDone.save(done)
			fmt.Fprintf(hc.Stdout, "All %d checks pass: task %s is done (%d of %d done).\n", passed, t.ID, countDone(tasks, done), len(tasks))
			fmt.Fprintln(hc.Stdout, taskFeedback)
			return nil
		}, hc.Stderr)
	case "reset":
		var reset []*taskDef
		switch {
		case len(args) == 1 && args[0] == "--all":
			reset = tasks
		default:
			t, err := find(true)
			if err != nil {
				return err
			}
			reset = []*taskDef{t}
		}
		return inBackground(ctx, func(ctx context.Context) error {
			var failed error
			for _, t := range reset {
				if _, err := deleteTaskNamespace(ctx, t, hc.Stdout); err != nil {
					fmt.Fprintf(hc.Stderr, "task: %v\n", err)
					failed = interp.ExitStatus(1)
					continue
				}
				dir := filepath.Join(taskRoot, t.ID)
				if _, err := os.Stat(dir); err == nil {
					os.RemoveAll(dir)
					fmt.Fprintf(hc.Stdout, "Deleted %s/\n", dir)
				}
				if currentTask() == t {
					setCurrentTask(nil)
				}
			}
			if failed == nil && len(reset) == 1 {
				fmt.Fprintf(hc.Stdout, "Task %s is reset: task start %s sets it up again.\n", reset[0].ID, reset[0].ID)
			}
			return failed
		}, hc.Stderr)
	}
	return usage()
}

// inBackground runs fn and returns at once on Ctrl-C (exit code 130), like
// (*shell).kubectl: kubectl notices the cancel only on its next write.
func inBackground(ctx context.Context, fn func(context.Context) error, stderr io.Writer) error {
	done := make(chan error, 1)
	go func() { done <- fn(ctx) }()
	select {
	case err := <-done:
		if _, ok := interp.IsExitStatus(err); ok || err == nil {
			return err
		}
		if ctx.Err() != nil {
			return interp.ExitStatus(130)
		}
		fmt.Fprintf(stderr, "task: %v\n", err)
		return interp.ExitStatus(1)
	case <-ctx.Done():
		return interp.ExitStatus(130)
	}
}

func taskList(w io.Writer, tasks []*taskDef) {
	done := taskDone.load()
	fmt.Fprintln(w, "Practice tasks (CKAD). Each runs in its own namespace task-...")
	domain := ""
	for _, t := range tasks {
		if t.Domain != domain {
			domain = t.Domain
			fmt.Fprintf(w, "\n%s\n", domain)
		}
		mark := " "
		if done[t.ID] {
			mark = "✓"
		}
		fmt.Fprintf(w, "  %s %-18s %s\n", mark, t.ID, t.Title)
	}
	fmt.Fprintf(w, "\n%d of %d done. ", countDone(tasks, done), len(tasks))
	if t := currentTask(); t != nil {
		fmt.Fprintf(w, "Current task: %s (task show, task check).\n", t.ID)
	} else {
		fmt.Fprintf(w, "Start with: task start %s\n", tasks[0].ID)
	}
	fmt.Fprintln(w, taskFeedback)
}

func countDone(tasks []*taskDef, done map[string]bool) int {
	n := 0
	for _, t := range tasks {
		if done[t.ID] {
			n++
		}
	}
	return n
}

func taskShow(w io.Writer, t *taskDef) {
	fmt.Fprintf(w, "Task %s: %s\n", t.ID, t.Title)
	fmt.Fprintf(w, "Domain: %s\nNamespace: %s\n", t.Domain, t.Namespace)
	if len(t.Setup.Files) > 0 {
		fmt.Fprintf(w, "Files: %s/\n", filepath.Join(taskRoot, t.ID))
	}
	fmt.Fprintf(w, "\n%s\n\n", strings.TrimRight(t.Text, "\n"))
	fmt.Fprintf(w, "When you are done: task check. Stuck: task solution %s\n", t.ID)
}

// taskOthers points to the namespaces of other tasks that still run: their
// pods share the one thread of the tab.
func taskOthers(ctx context.Context, w io.Writer, t *taskDef) {
	var out bytes.Buffer
	if taskKubectl(ctx, []string{"get", "namespaces", "-l", taskLabel, "-o", "name"}, nil, &out, io.Discard) != 0 {
		return
	}
	n := 0
	for _, l := range strings.Fields(out.String()) {
		if l != "namespace/"+t.Namespace {
			n++
		}
	}
	if n > 0 {
		fmt.Fprintf(w, "%d other task namespace(s) still run pods: task reset --all deletes them.\n", n)
	}
}
