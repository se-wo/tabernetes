# Practice tasks

The `task` command of the terminal sets CKAD-style tasks and checks the
result (`README.md`, section "Practice tasks"). This page describes the
task format and how to add a task.

## Files

- `k8s/tabernetes/tasks/<id>.yaml`: one file per task, embedded in the
  binary. The file name is the id.
- `k8s/tabernetes/task_def.go`: the format and its rules (`validate`).
- `k8s/tabernetes/task_run.go`: setup and checks.
- `k8s/tabernetes/task.go`: the command.
- `k8s/tabernetes/task_test.go`: Go tests of all of it, with a fake kubectl.
- `web/test/e2e/task.test.mjs`: runs every task in the page.

## Format

```yaml
apiVersion: tabernetes.io/v1alpha1
kind: Task
id: svc-fix                       # [a-z0-9-], the file name
domain: Services and Networking   # one of the 5 CKAD domains
title: Repair a broken Service
namespace: task-svcfix            # must start with task-
text: |
  In namespace task-svcfix, ...   # pre-wrapped at 72 columns
setup:
  files:                          # written to /root/tasks/<id>/
    base/kustomization.yaml: |
      ...
  manifests: |                    # applied in the namespace
    apiVersion: apps/v1
    ...
  kubectl:                        # more steps, argv after "kubectl"
  - [rollout, status, deployment/api, --timeout=90s]
wait: 15s                         # default 15s, at most 60s
checks:
- name: client gets the nginx page from http://api
  kubectl: [exec, client, --, wget, -qO-, -T, "3", http://api]
  contains: Welcome to nginx
solution: |
  kubectl -n task-svcfix patch service api -p '...'
```

`task start` does this, in order:

1. Delete the namespace if it exists and has the label
   `tabernetes.io/task=<id>`. A namespace of that name without the label
   is left alone, and the start fails.
2. Create the namespace with the label.
3. Write the files to `/root/tasks/<id>/`, after deleting that directory.
4. Apply the manifests in the namespace (`kubectl apply -f -`).
5. Run the `kubectl` steps.

## Checks

A check is one kubectl command. Its argv gets `-n <namespace>` in front
unless a namespace flag (`-n`, `--namespace`, `-A`) comes before `--`.
Everything after `--` is the command in the container. All commands run
with `--kubeconfig=/etc/kubernetes/admin.conf`.

A check passes when the exit code and the output match:

| Field | Passes when |
| --- | --- |
| (none) | the exit code is 0 |
| `equals` | the trimmed stdout is this text |
| `contains` | stdout contains this text |
| `matches` | stdout matches this Go regular expression |
| `exitCode` | the exit code is this number (default 0) |
| `fails: true` | the exit code is not 0 |
| `timeout` | (one run of the command, default 20s) |

At most one of `equals`, `contains` and `matches`; not both `exitCode`
and `fails`.

`task check` runs all checks. It runs a failing check again every second
until it passes or until `wait` is over, then prints one line per check.
Right after the user's last command, a rollout, an EndpointSlice or the
ingress controller may not be ready yet; the wait covers that. A failing
check shows the first lines of its output, never the expected value.

Write checks that:

- fail in the start state, so that the task cannot pass untouched;
- check the result, not the way to it (`rollout status` rather than a
  revision number);
- do not need a fixed exit code of a tool inside a container: write
  `sh -c '... && echo open || echo blocked'` and check the output.

## Rules of `validate`

- `apiVersion` and `kind` as above; `domain` one of the 5 CKAD domains.
- `namespace` is a DNS label that starts with `task-`; ids and
  namespaces are unique.
- At least one check; `title` and `text` are set.
- No kubectl argv sets the identity or the cluster: `--kubeconfig`,
  `--server`, `-s`, `--token`, `--as`, `--as-group`, `--context`,
  `--user` and the TLS flags are refused before `--`. The one exception:
  a check `auth can-i ...` may use
  `--as=system:serviceaccount:<task namespace>:<name>`.
- File paths are relative, without `..`.

## Add a task

1. Write `k8s/tabernetes/tasks/<id>.yaml`. Use only images the tab node
   has built in (`nginx`, `busybox`, `hashicorp/http-echo:1.0.0`, ...)
   and features that work on the tab node (`docs/product/ckad-coverage.md`).
2. Run the Go tests: `mise run test`. `TestTasksEmbedded` counts the
   tasks per domain; change it with the new task.
3. Run the task in the page: `task start <id>`, `task check` must fail,
   run the solution, `task check` must pass. The end-to-end test does the
   same for all tasks:

   ```bash
   node web/test/e2e/run.mjs web/test/e2e/task.test.mjs
   ```

## Progress

The current task lives in the page. The ids of the finished tasks are
kept in the browser's `localStorage` under `tabernetes.tasks.done`;
`task list --reset` forgets them. Nothing is sent anywhere.
