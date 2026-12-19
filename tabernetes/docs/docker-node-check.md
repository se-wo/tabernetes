# Checks with a joined Docker node

The CKAD features of #19 to #34 were built and tested on tab nodes. Issue #56
asks for the same checks on a Docker node, which runs the real kubelet,
containerd and runc. `docker-node-check/` does that without a person at the
keyboard: headless Chromium runs the page, a script types `join`, starts the
node container and pastes its `accept` line.

It needs a Docker daemon that can run a privileged or nearly privileged
container, a built site and about 15 minutes. The workflow
`.github/workflows/docker-check.yaml` runs the steps `images`, `join`,
`kubectl`, `wasi-*` and `leave` on a GitHub runner.

## What is in it

- `browser.mjs` starts Chromium with the page and keeps it open. It writes
  every console line of the page to `browser-console.log`.
- `tab.mjs` connects to that browser on the DevTools port:
  `run '<command line>'` runs a command in the tab's shell, `join` and
  `accept '<line>'` drive the join, `status`, `screen` and `logs` show the
  status line, the terminal and the control plane log.
- `check.sh` runs the steps `images join kubectl apply coredns storage
  metrics ingress sanity wasi-images wasi-command wasi-proxy wasi-sockets
  wasi-udp leave` and prints PASS, FAIL or SKIP for each.
- The step `kubectl` runs `join --kubectl`, starts the agent in kubectl mode
  and takes the kubeconfig from its stdout. A real kubectl on the host
  (`KUBECTL_VERSION`, default the Kubernetes version of the page) then reads
  and writes through it. Last, `rmnode kubectl-<n>` must stop the agent and
  delete its ServiceAccount. It also checks that the node mode refuses the
  kubectl token.
- The step `leave` stops the node with `docker stop`. The agent says bye, and
  the node must be gone within 30 seconds.
- The step `parity` runs the parity table of #98 (`parity.sh` and
  `parity-<set>.sh`, objects in `parity.yaml` and `parity-<set>.yaml`): the
  same cases on the tab node, a node in a Web Worker
  (`addnode` starts one if there is none) and the Docker node, see
  [The parity table](#the-parity-table).
- `manifests.yaml` has the test objects. All pods run on `node-1` and use
  busybox.
- `wasi-*.sh` and `wasi-*.yaml` are the steps for WebAssembly components and
  their objects, see section 10.2 of `wasi-sockets.md`. `wasi-images` imports
  the test images from the OCI mirror of the built site (`OCI`, default
  `.build/site/oci`).

## How to run it

You need Docker, Node.js with Playwright and its Chromium, jq, and the site:

```bash
mise run build && mise run site
python3 -m http.server -d .build/site 8080 &
node docs/docker-node-check/browser.mjs &   # waits for the terminal
docs/docker-node-check/check.sh             # all steps, output in ./out
```

`browser.mjs` opens `http://127.0.0.1:8080/#boot`, `SITE_URL` changes that.
Run single steps with `check.sh join apply`, or single commands:

```bash
node docs/docker-node-check/tab.mjs run 'kubectl get pods -A -o wide'
node docs/docker-node-check/tab.mjs screen 30
```

The shell of the tab runs one command line at a time, so do not start two
`tab.mjs run` at once.

Settings of `check.sh`, as environment variables:

- `NODE_FLAGS`: the `docker run` flags. The default is what `join` prints,
  without `--pull always`.
- `IMPORT=1`: copy the host's `ctr` into the node and import busybox and
  local-path-provisioner from the host's Docker.
- `OOM_WORKAROUND=1`: let containerd in the node keep the `oom_score_adj` of
  its parent, see below.
- `KUBECTL`: the kubectl of the step `kubectl`. Without it, the step downloads
  kubectl `KUBECTL_VERSION` from `dl.k8s.io` into `$OUT/bin`.
- `KUBECTL_PORT`: the host port of the step `kubectl` (default 6443). Another
  port also tests the flag `--server` of the agent.

## The parity table

A cluster with tab nodes, worker nodes and Docker nodes must behave like one
cluster: the same manifest must give the same result on every node (#98).
The Docker node runs the real dataplane (kube-proxy in iptables mode,
CoreDNS), so it is the reference. `check.sh parity` creates the objects of
`parity.yaml` once per node, in the namespace `parity-<node>`: two busybox
`httpd` behind a ClusterIP, a NodePort and a headless Service, and a client
pod, all on that node. Then it runs each case in the client pod and prints a
table, `$OUT/parity.md`.

The cases come in sets. `PARITY_SETS` picks the sets that run, for example
`PARITY_SETS=base` or `PARITY_SETS=base,svc` (default: all). Only the
objects of those sets are created. The set `base` is in `parity.sh` and
`parity.yaml`. Every other set is a pair of files of its own:

- `parity-<set>.sh` has the array `PARITY_CASES_<set>` (one
  `name|what|expected` entry per case), the function `parity_set_<set>
  <node>`, and the `PARITY_KNOWN` entries of the set. `parity.sh` sources
  every `parity-*.sh`.
- `parity-<set>.yaml` has the objects. A new pod there may have a name that
  starts with `web-` (the classifier reads that as "a web pod answered"),
  but never the label `app=web`: `headless` and `endpoints` count those
  pods, and the setup fails when there are more than 2.

So a new set adds two files and touches no shared code. The helpers for the
cases are in `parity.sh`:

- `parity_req <url> [count]` requests a URL with `wget -T 3`, one connection
  each.
- `parity_outcomes` turns the output into one outcome per request: the name
  of the web pod, `refused`, `timeout`, `reset` or `no answer: <line>`. The
  error text of `wget` decides (busybox and the tab print the same texts).
  The time decides only when there is no text.
- `parity_order` and `parity_mix` sum the outcomes up.
- `parity_barrier` waits for the data plane before a set measures:
  requests to each Service until they show an answer, a refused
  connection, or both. The EndpointSlice alone is not enough, because
  kube-proxy and the proxy of the tab follow it with a delay. The log has
  the time each barrier took.

The set `base`:

| Case | Expected |
| --- | --- |
| `svc-ip`, `svc-name`, `svc-fqdn`: a ClusterIP Service by IP, short name and full name | a web pod answers |
| `nodeport`: the NodePort on the IP of the client's own node | a web pod answers |
| `headless`: A records of a headless Service | 2 pod IPs |
| `endpoints`: 40 requests to a Service with 2 endpoints | both, in random order (not round robin) |
| `dns-a`: A record of a Service | its ClusterIP |
| `dns-srv`: SRV record of a named port | port 80 |
| `dns-search`: the search path of `/etc/resolv.conf` | `<ns>.svc.cluster.local svc.cluster.local cluster.local` |
| `dns-partial`: `wget web.<ns>` | a web pod answers |
| `nslookup-dots`: busybox `nslookup web.<ns>` | NXDOMAIN |
| `dns-nxdomain`: a name that does not exist | NXDOMAIN |

A case passes when every node gives the expected result, or a known
difference (`PARITY_KNOWN` in `parity.sh`, each with a line in the limits of
`README.md`). It needs only `browser.mjs`: without a joined Docker node, the
table has the columns `tab` and the worker node, and the DNS answers come from
the CoreDNS of the tab. After `join` the CoreDNS pods move to the Docker node,
so the workflow runs the table twice: after the join, and after `leave`.
The step removes the worker node it started, because the next `join` would
name the Docker node after it (`node-2`), and the other steps want `node-1`.

```bash
node docs/docker-node-check/browser.mjs &
docs/docker-node-check/check.sh parity              # tab and worker
docs/docker-node-check/check.sh join parity leave   # and node-1
PARITY_NODES="tab node-1" docs/docker-node-check/check.sh parity
```

With a Docker node and `tab` in the list, the table has five more rows, for
the Docker node only (the other columns are `n/a`). The target is the `web`
of `tab`. The Docker node also gets `hostclient`, a `hostNetwork` pod:

| Case | Expected |
| --- | --- |
| `cross-svc`: a pod of the Docker node to the tab ClusterIP | a web pod answers |
| `cross-nodeport-pod`: a pod of the Docker node to `<node IP>:<tab NodePort>` | a web pod answers |
| `host-pod`: `hostclient` to a tab pod IP | a web pod answers |
| `host-nodeport-lo`: `hostclient` to `127.0.0.1:<tab NodePort>` | a web pod answers |
| `ext-nodeport`: the Docker host to `<container IP>:<tab NodePort>` | a web pod answers; `n/a` when the host does not reach the node's own NodePort either (the agent without `CAP_SYS_ADMIN`, as with the flags of `join`) |

Without a Docker node or without `tab`, the step prints one SKIP line for
them. Before #61 was fixed, all but `cross-svc` timed out. They belong to the
set `base`.

The set `svc` (`parity-svc.sh`, `parity-svc.yaml`): Services beyond a plain
ClusterIP. Each case sends its requests in one `kubectl exec`.

| Case | Expected |
| --- | --- |
| `affinity`: 20 requests to a ClusterIP Service with `sessionAffinity: ClientIP` | one endpoint, 20/20 |
| `affinity-np`: the same through its NodePort on the client's node IP | one endpoint, 20/20 (kube-proxy applies the affinity for NodePorts too) |
| `svc-noep`: a Service whose selector matches no pod | `refused` (kube-proxy rejects; it does not drop) |
| `dead-endpoint`: 20 requests to a Service with two ready endpoints, one of which does not listen | answers and refused (kube-proxy does not try the other endpoint) |
| `host-dead-endpoint`: the same from `hostclient-svc`, a `hostNetwork` pod, to the ClusterIP of the Service | answers and refused (the host path of `tab` and the worker node does not try the other endpoint either, #133) |

Without affinity, 20 requests reach one endpoint with a chance of 2⁻¹⁹; all
20 requests of `dead-endpoint` land on one side with the same chance. The
set gives every node `hostclient-svc`, a `hostNetwork` pod that listens on
no port. On `tab` and the worker node its connections take the host path,
like the terminal of the tab: it picks one endpoint when it dials, as the
pod path (`dead-endpoint`) does, and does not retry
([#133](https://github.com/se-wo/tabernetes/issues/133)).

The set `term` (`parity-term.sh`, `parity-term.yaml`): terminating
endpoints (ProxyTerminatingEndpoints, GA in Kubernetes 1.28). The Service
`term` has two busybox `httpd` pods, `web-term-a` and `web-term-b`, with the
label `app=term`. Their `preStop` hook waits until `/tmp/stop` exists, and
their readiness probe checks `/tmp/ready`. The cases run one after the other
on the same two pods:

| Case | State of the EndpointSlice | Expected |
| --- | --- | --- |
| `term-mixed`: `web-term-a` is deleted; 20 requests | `web-term-a` terminating and serving, `web-term-b` ready | the ready one only, 20/20 (kube-proxy uses terminating endpoints only when no endpoint is ready) |
| `term-serving`: `web-term-b` is deleted too; 20 requests | both terminating and serving | both, no failure (the fallback to the serving terminating endpoints) |
| `term-notserving`: the script removes `/tmp/ready` in both pods; 5 requests | both terminating, not serving | `refused` (no usable endpoint: kube-proxy rejects) |

The pods stay terminating until the script creates `/tmp/stop` at the end,
so a slow node does not shorten a state: there is no fixed wait. Each state
has two barriers. First the EndpointSlice must show the state; then
requests must show it in the data plane: 10 answers in a row from
`web-term-b`, an answer from `web-term-a`, or a refused connection. After
the requests, the script checks the EndpointSlice again. A case whose state
is not reached, or changes during the requests, gives the state as its
result, so a pod that left the EndpointSlice too early cannot make
`term-notserving` pass. In `term-serving`, 20 requests miss one of the two
pods with a chance of 2⁻¹⁹, a false FAIL. In the first runs, each
EndpointSlice state took at most 2 s, and the data plane followed in at most
1 s, on every node.

The set `tp` (`parity-tp.sh`, `parity-tp.yaml`): traffic policies. In the
namespace of each node, the pod `web-away` (label `tp=yes`, not `app=web`)
runs on the next node in the list, round robin: the placeholder `AWAY` of
`parity_setup`. So every column has the same layout. The two `web` pods
carry `tp=yes` too. With one node, every case is `n/a`. The set gives every
node `hostclient-tp`, a `hostNetwork` pod that listens on no port.

| Case | Expected |
| --- | --- |
| `itp-local`: 20 requests to `itp` (`internalTrafficPolicy: Local`, the two `web` pods and `web-away`) | local only, 20/20 |
| `itp-none`: `itp-away` (`internalTrafficPolicy: Local`, `web-away` only) | `timeout` (kube-proxy drops: "has no local endpoints"; it rejects only a Service without any endpoint) |
| `host-itp-none`: the same from `hostclient-tp` to the ClusterIP | `timeout` (on `tab` and the worker node the host path, like the terminal) |
| `etp-pod`: `<node IP>:<NodePort>` of `etp-away` (`externalTrafficPolicy: Local`, `web-away` only) | a web pod answers (kube-proxy gives pod traffic the Cluster policy) |
| `host-etp-lo`: `hostclient-tp` to `127.0.0.1:<the same NodePort>` | a web pod answers (traffic of the node itself, `src-type LOCAL`, gets the Cluster policy too) |
| `ext-etp-remote`: the Docker host to `<container IP>:<the same NodePort>` | `timeout` (traffic from outside the cluster, no local endpoint); Docker node only; never runs in CI (`n/a`) |
| `ext-etp-local`: the Docker host to `<container IP>:<NodePort of etp-here>` (`externalTrafficPolicy: Local`, the `web` pods) | a web pod answers; Docker node only; never runs in CI (`n/a`) |

The two `ext-` rows have the guard of `ext-nodeport`: they are `n/a` when
the Docker host does not reach the node's own NodePort. That is the case
for the agent without `CAP_SYS_ADMIN`, so with the flags of `join` that CI
uses the two rows are always `n/a`: CI neither confirms nor refutes them.
The Docker host is the only client outside the cluster that the check has;
the runner already is that client, so there is no other way to test them
in CI. They run locally with `NODE_FLAGS="--privileged ..."`. In such a run
(2026-12-19, `PARITY_SETS=base,svc,term,tp`), the guard passed, and
`ext-etp-remote` timed out (`curl: (28) Connection timed out after 3002
milliseconds`) while `ext-etp-local` got a web pod: kube-proxy of the node
counts the Docker host as outside the cluster. The tab and
the worker node have no client outside the cluster: every pod is in the
ClusterCIDR, the rest is the host of the node, and no Docker host reaches
their node IP. So `externalTrafficPolicy` cannot make a difference there;
the limits of `README.md` say so. Before the set, the tab refused
`itp-none` and `host-itp-none` at once; now it drops them, as kube-proxy
does, on the pod path, the host path and for UDP. Before the requests, the
set waits for the data plane: answers from `itp` and `etp-away` (pod and
host), `web-away` ready in the EndpointSlice of `itp-away`, and `itp-away`
no longer refused. `itp-local` also checks that the
EndpointSlice of `itp` lists 3 ready endpoints; without `web-away` it
would pass without testing anything. A false pass of `itp-local` without
Local has a chance of (2/3)²⁰, about 0.03 %.

The workflow names the sets of each parity step in `PARITY_SETS`:
`base,svc,term,tp` after the join, and only `base` after the leave, because the
leave changes only the DNS answers. A new set therefore runs in CI only
when a step names it, so a set that needs another step first (for example
the NetworkPolicy engine of `netpol`) gets a parity step of its own after
that step.

What the first run found and fixed: busybox `httpd` in the tab was Apache
(`tabnode_images_bbhttpd.go`), the tab's DNS had no SRV records
(`tabnode_dns_srv.go`), and endpoints rotated instead of being picked at
random (#113). Known differences: `nslookup-dots`, `host-dead-endpoint`.

### The set np

The set `np` (`parity-np.sh`, `parity-np.yaml`): NetworkPolicy, with the
results of upstream Kubernetes. A denied connection is dropped, so `wget`
times out. The set adds two pods per node: `np-client` with the label
`role=client`, and `other` without it. The policies come one after the
other, because each one changes what the others measure:

| Case | Policy | Expected |
| --- | --- | --- |
| `np-deny`: `np-client` to a web pod IP | the web pods, `Ingress`, no rule | `timeout` |
| `np-deny-svc`: `np-client` to the Service `web` | the same | `timeout`: the policy sees the pod behind the ClusterIP |
| `np-ns`: `other` to the Service `web` | plus ingress from `namespaceSelector` `kubernetes.io/metadata.name: <ns>` | a web pod answers: policies add up |
| `np-allow-label`: `np-client` to the Service `web` | only ingress from `role=client` on port 8080 | a web pod answers |
| `np-allow-other`: `other` to the Service `web` | the same | `timeout` |
| `np-svcport`: `np-client` to the Service `web` (port 80 → 8080) | only ingress from `role=client` on port 80 | `timeout`: a policy matches the port of the pod, not the port of the Service |
| `np-egress-dns`: `nslookup` of the Service in `np-client` | egress of `role=client` only to `k8s-app=kube-dns` in `kube-system`, 53/UDP and 53/TCP | its ClusterIP |
| `np-egress-http`: `wget` to the Service in `np-client` | the same | `timeout` |
| `np-egress-deny`: `wget` to the Service in `np-client` | egress of `role=client`, no rule | `bad address`: the DNS queries are dropped too |
| `np-cross-in`: `np-client` of `tab` to a web pod IP of the Docker node | deny on the web pods of the Docker node | `timeout` |
| `np-cross-out`: `np-client` of the Docker node to a web pod IP of `tab` | deny on the web pods of `tab` | `timeout` |

The cross-node rows are in the column of the Docker node, with `tab` in the
list; the other columns are `n/a`. The tab decides both: it evaluates the
egress of the source and the ingress of the destination at the dial, also
for a pod of another node, and it decides the ingress of its own pods for
connections through the podlink.

`np-client` has the resolver options `timeout:1` and `attempts:1`, so a
name whose queries time out fails after about 2 s, not 20 s: glibc (the
resolver of `busybox:latest`) stops the search path at the first timeout
and then tries the name as is, so it queries two names. A `wget` that prints
`bad address` is its own outcome, also when it took seconds. The tab and its
worker nodes resolve names in the process, but first ask the policy about
the query to each nameserver of the pod's `/etc/resolv.conf` (53/UDP, after
the Service translation for the ClusterIP of kube-dns), and a denied query
waits the timeouts of `/etc/resolv.conf` too, so `np-egress-deny` gives
`bad address` there as well.

Each policy waits for the data plane: requests every second, at most 20 s,
until the connection that the policy changes shows its new outcome (a
timeout twice in a row). The log has a `facts:` line with the time. Only then the cases measure. A barrier
that does not end does not stop the cases, so a policy that does not work
fails the case.

The Docker node enforces NetworkPolicy with kube-network-policies through
nfqueue. Its rules queue with `bypass`, so the node passes every packet until
the daemon has bound its queue, or while it restarts. So the set runs in the
workflow in a step of its own, "Parity, NetworkPolicy", after the step
`netpol`. The same-node cases of the Docker node run only after a `PASS
netpol: deny` that comes after the last `join` line in `$OUT/summary.txt`,
and only while the pod of kube-network-policies that passed deny is the one
Running pod on the node, with the same restart count. The step `netpol`
records its uid and restart count in `$OUT/netpol-engine.txt`. The set
checks this again at its end, so a restart or a new pod during the set
counts too. Otherwise the cells are `n/a`, and a SKIP line gives the reason.
The workflow sets `PARITY_NP_REQUIRE=1`, which makes that line a FAIL, so
the column of the Docker node cannot stay `n/a` unnoticed. A row that is
`n/a` on every node is a SKIP, not a PASS. Locally:

```bash
docs/docker-node-check/check.sh join netpol
PARITY_SETS=np docs/docker-node-check/check.sh parity
```

A kernel without `nft_queue` (the `netpol` step says SKIP or FAIL) gives
`n/a` for the same-node cases of the Docker node (FAIL with
`PARITY_NP_REQUIRE=1`); the CI runner has it. Locally, on a host without
`nft_queue`, the set took 166 s on tab, a new worker and node-1, with the
setup and the cleanup.

## Known limits

- **A host with cgroups v1 needs `--privileged`.** With the flags of `join`
  the agent runs in a user namespace and mounts `cgroup2`. On a cgroups v1
  host that tree has no controllers, and every pod sandbox fails with
  `openat2 /sys/fs/cgroup/kubepods/.../cpu.weight: no such file or directory`.
  The node joins but stays NotReady.
- **Nested Docker without `CAP_SYS_RESOURCE`.** Some sandboxes run dockerd
  without this capability. Then runc cannot lower `oom_score_adj`, and every
  sandbox fails with `failed to update /proc/self/oom_score_adj: Permission
  denied`, also with `--privileged`. `OOM_WORKAROUND=1` sets
  `restrict_oom_score_adj` in the node's containerd config.
- **The node has no internet without a proxy.** It pulls only what its image
  brings (the image mirror of `node/agent/imagemirror.go`). Images from Docker
  Hub need `IMPORT=1` in a node image built before the mirror fix of #56.
- **The real ingress-nginx controller** comes from `registry.k8s.io` and is not
  in the node image. Without that registry the controller stays on `tab`, and
  the `ingress` step checks only the tab controller with a backend on node-1.
- **A node lost without a bye is slow.** `leave` stops the node with
  `docker stop`, so the agent tells the tab, and the node and its pods are
  gone at once. A node that ends with `docker kill`, a crash or a lost
  network stays `NotReady`, like in a real cluster without a cloud
  controller. Its pods move only after the default 300 second toleration for
  `not-ready`, and the old pods stay `Terminating` until
  `kubectl delete node node-1`.
- **Fixed: the host of a Docker node did not reach tab pods (#61).** A
  connection from the node's own network namespace timed out, and so did a
  NodePort on the Docker node whose only endpoint is a pod on `tab`. The
  kernel dropped it on the pod link (`tabpods1`), because its source was an
  address of the node itself. The agent now sets `accept_local` there, and
  gives `10.0.0.1` on `lo` scope host, so the node IP is the source. The
  cross-node rows of the parity table check it.
