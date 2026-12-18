# Roadmap

Status: draft, December 2026. Follows from [vision.md](vision.md). Horizons,
not dates: **Now** is the next few weeks, **Next** the quarter after, **Later**
is direction. Each item names the issue or PR it builds on and the measure of
the vision it moves.

## Where we stand

Done since the fork (PRs #1 to #112): the tab node and worker nodes, Docker
nodes over WebRTC, the CKAD gap list #19 to #34 (volumes, securityContext,
memory limits, probes, CoreDNS, ingress-nginx, local-path storage,
metrics-server, helm, shell tools), NetworkPolicy and ClusterNetworkPolicy,
WASI pods with TCP, UDP, name lookup and ICMP (phases W1 to W6), WebGPU as a
DRA device.

Done in the last **Now** (December 2026): the open fixes (PRs
113, 114, 116 and 117); the first slice of the parity table (PR #124); NodePort
and hostNetwork from a Docker node to tab pods (#61, PR #125); CPU
accounting of busy shell loops (#62, PR #126); boot step 1, the client
rate limit of kube-controller-manager (PR #127); the CKAD coverage map
([ckad-coverage.md](ckad-coverage.md), PR #129); `kubectl auth can-i`
with the answer "no" (#128, PR #130).

So the platform is broad. What holds the product back now is not a missing
feature but three things: we cannot prove that it behaves like a real
cluster, it takes ~18 s to start, and a user gets a cluster but no task.

## Themes

| # | Theme | Vision measure |
| --- | --- | --- |
| T1 | Trust: same manifest, same result | Trust |
| T2 | Fast start | Fast start, Flow |
| T3 | Practice: tasks with checks | Practice, Exam coverage |
| T4 | Keep and share: export, import, share link | Practice (trainer) |
| T5 | Sustain: upgrades, size, licenses | Reach |

## Now

| Item | Theme | Builds on | Done when |
| --- | --- | --- | --- |
| Practice mode, MVP: the `task` command lists tasks, sets up the start state, and `task check` verifies the result with kubectl queries; 9 tasks, 3 in each of 3 CKAD domains ([docs/practice-tasks.md](../practice-tasks.md)); issue n/a | T3 | coverage map, #130 | the experiment below can start |

## Next

| Item | Theme | Builds on | Done when |
| --- | --- | --- | --- |
| Parity table, second slice: traffic policies, session affinity, terminating endpoints, NetworkPolicy, UDP, loopback-only listeners, the Docker column of `docs/wasi-sockets.md` section 10 | T1 | first slice | all cases pass or are documented differences |
| One decision layer for connections; reuse the endpoint rules of kube-proxy (`CategorizeEndpoints`) | T1 | #98 proposal 2 | only where the table shows drift |
| Boot, step 2: cache the compiled Wasm, count the first `go.run` in the node CPU | T2 | `docs/boot-time.md` ranking | median ≤ 12 s; return visit faster than first visit |
| Practice mode, more tasks: the other 2 domains (6 tasks), ResourceQuota, rollback; data only | T3 | MVP (Now) | experiment below passes |
| Close coverage gaps that the map finds and the tab can close (the list "Gaps the tab can close" in [ckad-coverage.md](ckad-coverage.md); kustomize, ResourceQuota, LimitRange and CronJob timing already work) | T3 | coverage map | gaps closed or documented |
| Export and import of the cluster (all objects as YAML, the files of the terminal) | T4 | vision.md decision "State" | a reload after import gives the same objects |

## Later

- **Practice at scale:** a timed exam-style session (several tasks, a timer,
  a score), tasks from a file or URL so trainers can write their own.
- **Share and embed:** a share link that starts a cluster with a given
  manifest or task, carried in the URL fragment so no server sees it; later
  an embed mode for course pages (no footer chrome, a preloaded scenario).
- **Boot, step 3:** an init snapshot or hibernation of the started cluster,
  target ≤ 10 s.
- **CKA track:** what a CKA candidate needs beyond the CKAD (static pods,
  node maintenance, etcd backup with the shim, kubeadm-like tasks) as far as
  the tab allows.
- **Container images:** a way to practise "build an image" in the tab, or a
  clear pointer to the Docker node for it.

## Not planned

- Persistence on a server, accounts, or a multi-user cluster.
- Usage analytics.
- Commercial use (license).
- Upstreaming changes to the original Tabernetes (decided December 2026).
- SCTP, and ICMP between nodes (see `README.md`).

## Experiment for the practice mode

Minimum viable experiment before building more than the MVP:

- **Hypothesis:** an exam candidate who gets a task with an automatic check
  practises longer and comes back more often than one who only gets a
  cluster.
- **Test:** 9 tasks (3 domains × 3) behind the `task` command; ask 5 to 10
  people who prepare for the CKAD to use it for a week.
- **Signal, without tracking:** their feedback in a short form or issue;
  tasks they finish; tasks they report as "behaves differently from a real
  cluster" (feeds T1).
- **Go on if:** most of them use it more than once and the reported
  differences are few and fixable.

## How the roadmap changes

The owner reviews it when a horizon is done or a decision in
[vision.md](vision.md) changes. Items become GitHub issues when they move to
**Now**.
