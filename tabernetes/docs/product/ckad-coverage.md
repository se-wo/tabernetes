# CKAD coverage map

Status: December 2026. Follows the roadmap item "CKAD coverage map" in
[roadmap.md](roadmap.md). It feeds "Practice mode" and "Close coverage gaps"
of **Next**.

This page lists every competency of the CKAD curriculum and says how far
Tabernetes covers it on the tab node.

## Source

- The curriculum: `CKAD_Curriculum.pdf` of
  [cncf/curriculum](https://github.com/cncf/curriculum), the current CKAD
  version. The readme of that repository names it **v1.37**. The PDF itself
  has no version number; its metadata says "modified 2025-05-19". Downloaded
  on 2026-12-18 from `raw.githubusercontent.com/cncf/curriculum/master/`,
  SHA-256 `7736d2f0291239d62e9fc618304413ee9b6e53fc4580aac70bf4328203c1c210`.
- The competencies below are the lines of the PDF, word for word (the PDF
  writes "depreciations"). One word differs: the PDF has the short form of
  "command-line tools", which the style check of this repository rejects.
- Tabernetes: a local site build of 2026-12-18 with Kubernetes v1.37.2,
  Kustomize v5.8.1 and Helm v4.3.1, the same Kubernetes minor version as the
  curriculum. Only the tab node was used: no worker node, no Docker node.

## Legend

| Status | Meaning |
| --- | --- |
| works | A candidate can practise it as on a real cluster. Small cosmetic differences may be named. |
| works with a difference | It works, but something a candidate can see or rely on behaves differently, or a part is missing. |
| missing | A candidate cannot practise it in the tab. |

How each status was checked:

- **page**: tried in a running page with `kubectl` (and `helm`, `openssl`) in
  the terminal of the tab, on 2026-12-18.
- **docs**: from `README.md`, `docs/*.md` or an issue.
- **code**: from the source in `k8s/tabernetes/` or the Kubernetes tree.

"Not checked" means nobody tried it for this map.

## Application Design and Build (20 %)

| Competency | Status | Evidence |
| --- | --- | --- |
| Define, build and modify container images | missing | page; docs: `README.md` "Limits"; roadmap "Later: Container images" |
| Choose and use the right workload resource (Deployment, DaemonSet, CronJob, etc.) | works | page |
| Understand multi-container Pod design patterns (e.g. sidecar, init and others) | works with a difference | page; docs: `README.md` "Limits" |
| Utilize persistent and ephemeral volumes | works with a difference | page; docs: `README.md` "Persistent volumes"; issues #20, #33 |

- **Define, build and modify container images:** There is no `docker`,
  `podman` or `buildah` in the terminal (`docker: command not found`).
  Containers on the tab node only look like their images; nothing of a real
  image runs. A candidate can write a Dockerfile in `vi`, but not build or run
  it.
- **Choose and use the right workload resource (Deployment, DaemonSet,
  CronJob, etc.):** Deployment, DaemonSet, StatefulSet, Job and CronJob all
  ran. A CronJob with `*/1 * * * *` started a Job on the minute; `kubectl
  create job --from=cronjob/cj` worked. Cosmetic: busybox `date` prints
  `UTC+0` instead of `UTC`.
- **Understand multi-container Pod design patterns (e.g. sidecar, init and
  others):** An init container wrote a file to an emptyDir, a native sidecar
  (`restartPolicy: Always` in `initContainers`) appended to it while the main
  container ran; `kubectl logs -c` and `exec -c` reached each one. Containers
  get no signals, and `kubectl debug --target` shares no processes.
- **Utilize persistent and ephemeral volumes:** A PVC bound through the
  default StorageClass `local-path`, a pod wrote to it; emptyDir, configMap,
  secret, projected, downwardAPI and hostPath volumes work. NFS and CSI
  volumes fail with an event. Data ends with a reload, and a node in a Web
  Worker has its own file system.

## Application Deployment (20 %)

| Competency | Status | Evidence |
| --- | --- | --- |
| Use Kubernetes primitives to implement common deployment strategies (e.g. blue/green or canary) | works | page; docs: `README.md` (random endpoint) |
| Understand Deployments and how to perform rolling updates | works | page; issue #19 |
| Use the Helm package manager to deploy existing packages | works with a difference | page; docs: `README.md` (helm); issues #32, #54 |
| Kustomize | works | page |

- **Use Kubernetes primitives to implement common deployment strategies (e.g.
  blue/green or canary):** Blue/green: `kubectl set selector svc` moved all
  requests from `blue` to `green` at once. Canary: 3 + 1 replicas behind one
  Service gave 29 to 11 of 40 requests, as random endpoint choice should.
- **Understand Deployments and how to perform rolling updates:** `set image`,
  `rollout status`, `rollout history`, `rollout undo` worked. A bad tag
  (`nginx:doesnotexist`) stopped the rollout with `ImagePullBackOff` while the
  old pods kept running.
- **Use the Helm package manager to deploy existing packages:** `helm repo add
  bitnami ...`, `search`, `install`, `upgrade`, `history`, `rollback`,
  `uninstall` and `show values` worked. Differences: a repository must send
  CORS headers, and of Bitnami only nginx, apache and redis are mirrored next
  to the page. The terminal has Helm v4; which version the exam has is not
  checked. A `LoadBalancer` service stays `<pending>`.
- **Kustomize:** `kubectl kustomize` and `kubectl apply -k` / `delete -k`
  worked with `namespace`, `namePrefix`, `commonLabels`, `images`, `replicas`
  and `configMapGenerator`, and printed the upstream deprecation warning for
  `commonLabels`. There is no separate `kustomize` binary; whether the exam
  has one is not checked.

## Application Observability and Maintenance (15 %)

| Competency | Status | Evidence |
| --- | --- | --- |
| Understand API depreciations | works | page; docs: `README.md` (`kubectl convert`) |
| Implement probes and health checks | works with a difference | page (exec, httpGet, startup); code (gRPC): `tabnode_probe.go`; issue #26 |
| Use built-in command-line tools to monitor Kubernetes applications | works with a difference | page (top, events, describe); docs (HPA): `README.md` (metrics table); issues #23, #34, #55, #62 (fix in PR #126) |
| Utilize container logs | works | page; docs: `README.md` "The tab node" |
| Debugging in Kubernetes | works with a difference | page; docs: `README.md` "Limits" |

- **Understand API depreciations:** `kubectl api-versions` and `api-resources`
  list the served APIs. A manifest with `extensions/v1beta1` Deployment fails
  with "no matches for kind". `kubectl convert` is compiled in and converts it
  to `apps/v1`. `kubectl get endpoints` prints the v1.33+ deprecation warning,
  and the apiserver metric `apiserver_requested_deprecated_apis` counts it.
- **Implement probes and health checks:** exec, httpGet and startup probes
  gave the same `Unhealthy` and `Killing` events and restarts as the kubelet.
  gRPC probes use the gRPC prober of the kubelet (code only, not tried).
  Differences: the probe sends `User-Agent: kube-probe/tabernetes` (real:
  `kube-probe/1.37`), nginx logs the probe from `127.0.0.1`, and a refused
  probe reads `address 10.244.0.10:80: connect: Connection refused`.
- **Use built-in command-line tools to monitor Kubernetes applications:** `kubectl top
  nodes`, `top pods --containers`, `get events`, `describe` worked.
  metrics-server is the upstream manifest, so HorizontalPodAutoscalers work
  (not tried). The numbers are a model, and a busy shell loop shows far more
  CPU than it used.
- **Utilize container logs:** `kubectl logs` with `-c`, `--previous`,
  `--tail`, `-l ... --prefix` and `logs job/<name>` worked; the static control
  plane pods have their own logs. Cosmetic: requests from the terminal show
  `127.0.0.1` as the client in server logs (pod-to-pod requests show the pod
  IP).
- **Debugging in Kubernetes:** `describe`, events (`FailedScheduling:
  Insufficient cpu`), `exec`, `kubectl debug -i --image=busybox` (ephemeral
  container) and `kubectl debug node/tab` (host files under `/host`) worked.
  Differences: `--target` shares no processes (`ps` shows only the debug
  shell); containers get no signals. `kubectl debug --copy-to=... -i` with a
  short command did not return within 120 s in one try; not analysed.

## Application Environment, Configuration and Security (25 %)

| Competency | Status | Evidence |
| --- | --- | --- |
| Discover and use resources that extend Kubernetes (CRD, Operators) | works with a difference | page (CRD); docs: `README.md` "The tab node" (operators) |
| Understand authentication, authorization and admission control | works with a difference | page; code: `main.go` (apiserver flags), `kubectl.go`, `staging/.../kubectl/pkg/cmd/auth/cani.go` |
| Understand requests, limits, quotas | works | page; issue #22 |
| Define resource requirements | works with a difference | page; docs: `README.md` (CPU, `limits.memory`); issue #62 (open) |
| Understand ConfigMaps | works | page; docs: `README.md`; issue #28 |
| Create & consume Secrets | works | page; issue #28 |
| Understand ServiceAccounts | works | page |
| Understand Application Security (SecurityContexts, Capabilities, etc.) | works with a difference | page; docs: `README.md` (`tabnode_security.go`); issue #21 |

- **Discover and use resources that extend Kubernetes (CRD, Operators):** A
  CRD with a schema, short names and validation worked: `kubectl explain`,
  `api-resources --api-group`, and a missing required field was refused.
  Operators: a real operator image does not run on the tab node, because other
  images only run their command in the shell; an operator needs a Docker node.
  Installing an operator was not tried.
- **Understand authentication, authorization and admission control:** RBAC
  (Role, RoleBinding, `--as`), a ServiceAccount token, the CSR flow (`openssl
  req`, `certificate approve`, a kubeconfig context for the new user) and
  `kubectl auth whoami` worked. The apiserver runs `Node,RBAC` and its default
  admission plugins plus NodeRestriction; LimitRange and ResourceQuota
  admission refused pods. **Bug (#128):** `kubectl auth can-i` that answers
  "no" ends the whole Go program: the tab dies and needs a reload (reproduced
  twice). Upstream `cani.go` calls `os.Exit(1)` there instead of
  `cmdutil.CheckErr`, so the hook in `kubectl.go` does not catch it. Admission
  webhooks and ValidatingAdmissionPolicy: not checked.
- **Understand requests, limits, quotas:** A ResourceQuota counted and refused
  the third pod (`exceeded quota`); a LimitRange set default requests and
  limits and refused a limit above `max`. A memory limit ends a container with
  `OOMKilled`, exit code 137.
- **Define resource requirements:** Requests decide scheduling: a pod asking
  for 100 CPUs stayed `Pending` with `Insufficient cpu`. The node reports 4
  CPUs and 16 GiB, but everything shares one browser thread, and CPU use is a
  model (`limits.cpu` works like the CFS quota).
- **Understand ConfigMaps:** `create cm --from-literal`, `--from-file`,
  `envFrom` and a configMap volume worked. A volume is written again every
  minute, so an edit reaches a running pod within about a minute.
- **Create & consume Secrets:** `create secret generic`, `tls` and
  `docker-registry` worked; a Secret as `secretKeyRef` env and as a volume
  with `defaultMode: 0400` (with `fsGroup`: `-r--r-----`).
- **Understand ServiceAccounts:** `create sa`, `create token`, a pod with
  `serviceAccountName` got the token files; `kubectl` inside the pod
  (`bitnami/kubectl`) acted as the ServiceAccount: allowed `get pods`, refused
  `delete` with Forbidden.
- **Understand Application Security (SecurityContexts, Capabilities, etc.):**
  `runAsUser`, `runAsGroup`, `fsGroup` showed in `id`;
  `readOnlyRootFilesystem` gave `Read-only file system`; `capabilities` and
  `allowPrivilegeEscalation` showed in `/proc/1/status`; `runAsNonRoot` with a
  root image gave `CreateContainerConfigError`. It is emulation: only the
  shell and the coreutils check, nothing checks the execute bit, ports below
  1024 or `seccompProfile`. Seen once, to confirm: in an emptyDir with
  `fsGroup` mounted on `/tmp`, a new file got the primary group (3000), not
  the fsGroup (2000).

## Services and Networking (20 %)

| Competency | Status | Evidence |
| --- | --- | --- |
| Demonstrate basic understanding of NetworkPolicies | works with a difference | page; docs: `README.md` "NetworkPolicy", "Limits", `docs/networking-policy.md` |
| Provide and troubleshoot access to applications via services | works with a difference | page; docs: `README.md`; issue #61 (fix in PR #125) |
| Use Ingress rules to expose applications | works | page; issues #29, #56 (open) |

- **Demonstrate basic understanding of NetworkPolicies:** A default deny of
  ingress plus an allow for `role=cli` on port 80: the `cli` pod got the page,
  another pod timed out. On a Docker node a denied TCP connection from a pod
  to a tab pod looks open and then ends, not a timeout.
- **Provide and troubleshoot access to applications via services:** ClusterIP,
  NodePort (from the terminal and from a pod on the node IP), service DNS
  names and `nslookup`, `get endpoints` and selector changes worked.
  Differences: a `LoadBalancer` gets no external IP; NodePort and hostNetwork
  connections from a Docker node to tab pods time out; node ports 30080 and
  30443 belong to the ingress-nginx controller, so `--node-port=30080` fails.
- **Use Ingress rules to expose applications:** The IngressClass `nginx` is
  the default. Host and path rules routed to the Service, through the
  controller's ClusterIP and node port 30080; an unknown host got the default
  backend's 404. The real controller image on a Docker node is not verified.

## Summary

| Domain | Weight | works | works with a difference | missing |
| --- | --- | --- | --- | --- |
| Application Design and Build | 20 % | 1 | 2 | 1 |
| Application Deployment | 20 % | 3 | 1 | 0 |
| Application Observability and Maintenance | 15 % | 2 | 3 | 0 |
| Application Environment, Configuration and Security | 25 % | 4 | 4 | 0 |
| Services and Networking | 20 % | 1 | 2 | 0 |
| **All 24 competencies** | 100 % | **11** | **12** | **1** |

Every competency got at least one check in the page. These parts were taken
from the docs or the code only: operators, gRPC probes,
HorizontalPodAutoscalers, the ConfigMap refresh, and everything on worker and
Docker nodes.

In short: a candidate can practise 23 of 24 competencies in the tab. The one
that is missing is building images. Most differences are small (texts, client
IPs, models of CPU) and are documented in `README.md`. One is serious: a
"no" from `kubectl auth can-i` kills the cluster.

## Gaps the tab can close

For the roadmap item "Close coverage gaps" in **Next**, most important first:

1. `kubectl auth can-i` with the answer "no" ends the tab (#128). Catch the
   `os.Exit(1)` of `cani.go` (an overlay, or an exit hook for in-process
   kubectl) and return exit code 1 to the shell.
2. Building an image: at least a `docker` command that says what is missing
   and points to the Docker node; at most a small `docker build` for simple
   Dockerfiles into the image list of the tab node (roadmap **Later**).
3. Probes: send `User-Agent: kube-probe/<major>.<minor>` and the node IP as
   the source, and use the Linux text for a refused connection.
4. Client address: requests from the terminal show `127.0.0.1` in server
   logs; a real node shows the node IP.
5. `fsGroup` on an emptyDir: check that new files get the fsGroup (setgid
   directory), as on a real node.
6. `kubectl debug --copy-to ... -i`: find out why it did not return.
7. Operators: document that they need a Docker node, or ship one small
   example operator that runs on the tab node.
8. Helm: mirror more charts that CKAD courses use, if they can run on the
   built-in images.
9. Cosmetic texts: busybox `date` (`UTC+0`), the user agent of busybox
   `wget` (`Go-http-client/1.1`).

## Gaps for the Docker node

These need the real kubelet and container runtime, or are open for it:

1. Build and run your own images: whether an image built with Docker on the
   host can run on a joined node without a registry is not checked.
2. Operators and other real images, for example installed with Helm.
3. NodePort and hostNetwork from a Docker node to tab pods (#61).
4. Verify the CKAD features on a Docker node: the real ingress-nginx
   controller, PVCs with the real local-path-provisioner, metrics, CoreDNS
   moving (#56).
5. securityContext as the kernel enforces it (`seccompProfile`, ports below
   1024, the execute bit): only a Docker node can show it.
6. NetworkPolicy: a denied connection from a Docker node pod to a tab pod
   looks open and then ends; the parity table (#98) should cover it.

## How this page changes

Run the checks again when Kubernetes, the curriculum or one of the gaps
above changes. The practice mode can reuse the commands of the "page" checks
as tasks.
