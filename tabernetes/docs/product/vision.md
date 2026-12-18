# Product vision

Status: draft, December 2026. Owner: Sebastian (se-wo). This page states what
Tabernetes is for and how we decide what to build. The plan that follows from
it is in [roadmap.md](roadmap.md).

## Vision

A real Kubernetes cluster that anyone can open in a browser tab in seconds,
and that behaves like the cluster they will meet at work or in the exam.

## Problem

People who learn Kubernetes need a cluster to practise on. Today they choose
between:

- a local cluster (kind, minikube, k3d): needs Docker or a VM, admin rights,
  several GB of RAM, and time to set up. Many work laptops do not allow it.
- a hosted playground (for example Killercoda, KodeKloud, Play with
  Kubernetes): often needs an account, has session limits, and runs on
  someone else's servers.
- a simulator: starts fast but is not Kubernetes. What works there may fail on
  a real cluster, and the other way round.

Tabernetes removes that choice: the upstream kube-apiserver,
kube-controller-manager, kube-scheduler and kubectl run in the tab, with a
node in the tab. No install, no account, no server, nothing leaves the
browser. A reload gives a clean cluster.

## Users

1. **The exam candidate (primary).** Practises for the CKAD (later CKA). Wants
   to drill tasks with kubectl, YAML, helm and the shell tools, fast and
   often, and must trust that the result matches a real cluster. The issues
   #19 to #34, #55, #56, #61 and #62 were written for this user: "someone who
   practises for the CKAD should feel like they use a real cluster".
2. **The trainer.** Runs a workshop or a course. Wants every participant to
   have a working cluster in the first minute, without a setup chapter, and
   wants to hand out tasks with a known starting state.
3. **The curious engineer.** Wants to try a manifest, a chart or a
   NetworkPolicy now, without starting a cluster. Also enjoys the technical
   showcase (Wasm, WebRTC nodes, WebGPU as a DRA device, Doom).

Not a target: running real workloads, production, or a shared cluster for
several people. The tab node is not a sandbox and keeps nothing.

## Principles

These decide between options when the roadmap does not.

1. **Real over simulated.** Use upstream code where possible (control plane,
   kubectl, helm, kube-network-policies). Where we imitate, the Docker node is
   the reference, and a test shows the difference.
2. **Same manifest, same result.** A manifest gives the same result on the
   tab node, a worker node and a Docker node, or the difference is
   documented in `README.md` and checked by a test (#98).
3. **Zero setup.** Every feature works in the tab without an account, a
   server or Docker. The Docker node is an addition, never a requirement.
4. **Private by default.** No accounts, no tracking, no data leaves the
   browser except what the user fetches.
5. **Fast enough to practise.** Boot and every common command must keep the
   flow of an exam drill. Time to prompt is a product metric.
6. **Honest limits.** `README.md` says what does not work, in plain words.
7. **License and credit.** Tabernetes is the work of Jan-Otto Kröpke, under
   CC BY-NC-SA 4.0. This version stays non-commercial, keeps the attribution
   and the license, and goes its own way: we do not plan to upstream changes
   to the original.

## What success looks like

| Outcome | Measure | Today | Target |
| --- | --- | --- | --- |
| Trust | parity scenarios with the same result on tab, worker and Docker node (#98) | no shared scenario table | all scenarios pass or have a documented, tested difference |
| Exam coverage | CKAD competencies that can be practised in the tab alone | most; gaps listed in roadmap.md | every competency, or a documented reason |
| Fast start | median time to prompt, first visit, headless Chromium (`docs/boot-time.md`, PR #114) | ~18 s | ≤ 10 s |
| Flow | first pod Ready after `kubectl run` | ~0.7 s | stays ≤ 1 s |
| Practice | a user can start a task and get an automatic check of the result | not possible | a set of tasks per CKAD domain |
| Reach | browsers where the page works, including WASI pods | Chrome/Edge 137, Firefox 153, Safari 27 | stays on current versions of all four |

We do not collect usage data (principle 4). Signals of adoption are GitHub
stars, issues and feedback from trainers, not analytics.

## Product decisions

All decided by the owner. A change to one of them goes through this section
and [roadmap.md](roadmap.md).

- **Primary user** (December 2026): the exam candidate comes first. Trainers
  get what the practice mode gives them, and their own features follow later.
- **Practice tasks** (December 2026): Tabernetes has its own tasks with
  automatic checks inside the page (`task`, `task check`), not only an embed
  mode for existing courses. Tasks from a file or URL let trainers write
  their own later. Embedding stays a later addition, not the main path.
- **State** (December 2026): a cluster can be exported to a file and imported
  again (all objects as YAML, the files of the terminal), and a share link
  starts a cluster with a given manifest or task. The link carries its
  content in the URL fragment, so no server is involved (principle 4). A
  reload without an import still gives a clean cluster.
- **Upstream** (December 2026): this version stays separate from the original
  Tabernetes. We keep the attribution and the license (principle 7) but do
  not plan to offer changes back.
