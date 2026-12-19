# Tabernetes

A real Kubernetes control plane in a browser tab. kube-apiserver,
kube-controller-manager, kube-scheduler and kubectl are compiled with
`GOOS=js GOARCH=wasm` into a single binary. The page
(original: [jkroepke.de/tabernetes](https://jkroepke.de/tabernetes/), this
version: [se-wo.github.io/tabernetes](https://se-wo.github.io/tabernetes/))
boots it in a terminal.
Pods run right away on the node `tab`, a kubelet inside the same binary. A
real node can join with Docker. The node talks to the browser over WebRTC.

## How it works

```text
browser tab (single wasm binary)                     docker run tabernetes
+---------------------------------------------+      +---------------------------+
| kubectl  --->  kube-apiserver :6443         |      | kubelet, kube-proxy, pods |
|                   |                         |      |        |                  |
| controller-manager, scheduler               |      |   127.0.0.1:6443          |
|                   |                         |      |   10.0.0.1:6443           |
|          etcd shim :2379 (in memory)       |      |        |                  |
|                                             |      |   tabernetes agent        |
| <ip>:10250 ---------- WebRTC data channels -------------> kubelet :10250    |
| 127.0.0.1:6443 <----- (one per TCP stream) <------------- 127.0.0.1:6443    |
+---------------------------------------------+      +---------------------------+
```

- Go's `js/wasm` port has an in-process fake network. `net.Listen` and
  `net.Dial` work between goroutines of the same binary. All components
  talk to each other over it, without any change to their code.
- etcd is replaced by `k8s/tabernetes/etcdshim`. It is a small in-memory
  implementation of the etcd v3 gRPC API (KV, Txn, Watch, Lease). It
  implements only what kube-apiserver uses. It persists nothing.
- The browser has no file system. `web/src/fs.js` is an in-memory file
  system with the Node.js callback API that Go's `syscall/js` expects.
- The terminal runs a real POSIX shell: [mvdan.cc/sh](https://github.com/mvdan/sh),
  a shell interpreter in Go, compiled into the same binary. Pipes, variables,
  loops, `$(...)`, redirects and here-documents work. There are no processes,
  so every command is a function: kubectl runs in-process, the shell tools
  live in `k8s/tabernetes/coreutils*.go`, and
  `join`, `logs` and `clear` are JavaScript. Files land in the in-memory file
  system, so `kubectl get cm x -o yaml > cm.yaml` works.
  `tar` and `gzip` (`k8s/tabernetes/coreutils_tar.go`) work in the terminal and
  in containers, so `kubectl cp` works in both directions.
  Tab completes commands and files, and kubectl through its own `__complete`
  command, so resource types and names come from the cluster.
  `wget` downloads through the `fetch()` of the browser, so it only works for
  servers that allow CORS, for example `raw.githubusercontent.com`.
  `localhost` and `127.0.0.1` of the terminal stay in the in-process network
  of the Wasm, so `k port-forward deploy/web 8080:80 &` and
  `wget -qO- localhost:8080` work. A socket that a pod opens on `127.0.0.1`
  is not one of them: only the pod itself and `kubectl port-forward` reach
  it, as on Linux.
- `helm` (Helm v4, `HELM_VERSION`) runs in-process like kubectl
  (`k8s/tabernetes/helm.go`). Releases are Secrets in the cluster, repositories
  and the cache are files of the terminal. Helm downloads chart repositories with
  `fetch()`, so a repository must send CORS headers: repositories on GitHub
  Pages work directly. `https://charts.bitnami.com/bitnami` and
  `oci://registry-1.docker.io/bitnamicharts/<chart>` come from `charts/bitnami/`
  next to the page instead: small charts in the style of Bitnami's
  (`tabernetes/charts/`, nginx, apache and redis) that run the official images on
  the tab node, so `helm repo add bitnami https://charts.bitnami.com/bitnami` and
  `helm install web bitnami/nginx` work. What helm prints for these charts
  (the notes, `helm show`) is the output of the real charts and says nothing
  about this project, so it reads as on a real cluster. There is no load
  balancer: the `EXTERNAL-IP` of a `LoadBalancer` service stays `<pending>`;
  use the cluster IP, the node port or `port-forward`. `proxy svc/<name>` shows
  a service next to the terminal.
- The shell tools are small Go versions with the common flags: `cp`, `mv`,
  `ln`, `chmod`, `chown`, `stat`, `find`, `diff`, `sed`, `awk`
  ([goawk](https://github.com/benhoyt/goawk)), `jq` and `yq`
  ([gojq](https://github.com/itchyny/gojq)), `date`, `watch`, `less`, `df`,
  `du`, `mount`, `nc`, `ping`, `telnet`, `openssl` and more; `help` lists them
  all. They work in the terminal and in `kubectl exec` of tab node
  containers, where paths go through the root of the container, `nc` and
  `telnet` dial from the pod IP, and `ping` sends ICMP echo requests from the
  pod IP (see [ICMP echo](#icmp-echo)). `openssl` covers keys, requests,
  signing and `x509 -text` for the CertificateSigningRequest exercise.
  `kubectl convert` is compiled in, because plugins cannot run in Wasm.
  `ls` prints like BusyBox, with `-l -n -a -A -d -h -i -L -R -r -S -t -1` and
  `--color`.
- `history` lists the command lines of the tab, and Ctrl-R searches them
  backwards like Bash. The history ends with the tab.
- `cmd &` runs in the background, `jobs` lists the jobs, `kill %1` stops one.
  Ctrl-C stops the foreground command, `kubectl port-forward` and
  `kubectl proxy` included. On Windows and Linux, Ctrl-C copies instead while
  text is selected, and Ctrl-V pastes.
- `kubectl exec -it`, `run -it`, `attach -it` and `debug -it` get the terminal
  as their TTY: the moby/term package of kubectl asks hooks of the terminal
  (`k8s/_overlay/vendor/github.com/moby/term/term_js.go`, `tty.go`), which
  switch it to raw mode, so every key goes to the container, Ctrl-C included,
  and report its size. On the tab node, a container with a TTY gets what the
  line discipline of a kernel tty does (`tabnode_tty.go`): echo, backspace,
  Ctrl-U, Ctrl-W, Ctrl-C ends the running command, Ctrl-D ends the input, and
  "\n" becomes "\r\n". A shell on a TTY shows a prompt like `/ #` (BusyBox),
  `root@<pod>:/#` (Bash) or its `PS1`.
- `proxy svc/web` shows the service `web` in a panel next to the terminal
  (`-n <namespace>`, `svc/web:8080` or a port name for another port).
  Every request goes through the service proxy of the tab on a connection of
  its own, so each reload of the panel shows the next ready replica, wherever
  it runs: on the tab node, a node in a Web Worker or a Docker node.
  `proxy 8080` shows `localhost:8080` of the Wasm instead, typically
  `kubectl port-forward`. `--tab` opens a new browser tab instead of the panel,
  `proxy --close` closes the panel. A service worker under `tabernetes-proxy/`
  next to the page (`web/proxy-sw.js`) hands every request of the panel to the
  terminal tab, which sends it to the in-process network. It works as long as
  the terminal tab is open; leaving the terminal page unregisters the worker.
  While `kubectl port-forward` runs, the status line under the terminal links
  each of its local ports the same way (`k8s/tabernetes/forwards.go`): a click
  shows it in the panel, Ctrl-click in a new tab.
- `vnc <port>` shows a VNC server on `localhost` of the Wasm (a
  `kubectl port-forward`) on top of the terminal.
  [noVNC](https://github.com/novnc/noVNC) speaks RFB, and `tabernetes.dial`
  (`k8s/tabernetes/dial.go`) gives it a TCP connection into the in-process
  network. `doom` uses it: it starts
  [KubeDoom](https://github.com/storax/kubedoom) on a Docker node with a
  Deployment of five pause pods (`k8s/tabernetes/doom/kubedoom.yaml`), and
  every pod of the default namespace is a monster. Shoot one, and KubeDoom
  deletes the pod. KubeDoom is a real container image, so it needs a node
  from `join`: node affinity keeps it off the nodes with the label
  `tabernetes.io/tab` (the tab node and the nodes in Web Workers). The
  monsters are pause pods and run anywhere, the tab node included.
- `free` shows the WebAssembly memory (wasm32 ends at 4 GiB, and the linear
  memory never shrinks), the Go heap and the number of goroutines.
- `vi` (`k8s/tabernetes/vi.go`) is a small vi for manifests. It runs in raw mode:
  while it runs, the terminal sends every key to it. `kubectl edit` opens it
  in-process, because js/Wasm cannot start an editor process.
- `join` creates a bootstrap token and a WebRTC offer. Signaling is copy and
  paste: the offer goes into the `docker run` command, and `join` then asks
  for the answer of the node (`accept <answer>` works later, too). A status
  line under the terminal shows every node and the state of its WebRTC
  connection. STUN is used for NAT traversal. The node agent
  also advertises `127.0.0.1` for the `-p 127.0.0.1:<port>:<port>/udp`
  mapping. That way it works on Docker Desktop, where the browser cannot
  reach container IPs.
- A Docker node leaves the cluster as soon as its agent stops, with Ctrl-C or
  `docker stop`. The agent sends `bye` on the `ctl` data channel, which the
  page opens with every connection, and waits up to three seconds for the
  answer. The tab then deletes the Node and its pods, so their controllers
  start new pods on other nodes right away. There is no drain first: the
  containers of the node stop with the agent anyway, and the 10 seconds of
  `docker stop` are too short to wait for PodDisruptionBudgets. A node whose
  agent dies without a bye (`docker kill`, a lost network) stays `NotReady`,
  and its pods move after the 300 second toleration, as in a real cluster.
- `join --kubectl` lets kubectl, helm or k9s on the Docker machine reach the
  cluster, see [kubectl outside the browser](#kubectl-outside-the-browser).

## The tab node

`k8s/tabernetes/tabnode*.go` is a kubelet inside the tab. It registers the
Node `tab` (InternalIP 10.0.0.1, labels `kubernetes.io/arch=wasm`,
`tabernetes.io/tab=true`, `tabernetes.io/wasm=true`) as `system:node:tab`,
keeps its Lease and runs the pods the scheduler binds to it. Like the first
node of kubeadm, `tab` is the control plane node: it has the role label
`node-role.kubernetes.io/control-plane` (set with the admin credentials, as
NodeRestriction forbids a kubelet to set it) and two taints,
`node-role.kubernetes.io/control-plane:PreferNoSchedule` and
`tabernetes.io/tab=true:PreferNoSchedule`. Both are soft, not NoSchedule:
while `tab` is the only node, everything lands here. With two taints, the
scheduler prefers a node in a Web Worker (one taint) over `tab`, and a Docker
node (none) over both. flannel and kube-proxy stay off it (the tab has a
kube-proxy of its own). CoreDNS runs here as a built-in image until a Docker
node is Ready, then moves there.

`kubectl get pods -n kube-system` shows the control plane as static pods, as
on a kubeadm node: `kube-apiserver-tab`, `kube-controller-manager-tab`,
`kube-scheduler-tab` and `etcd-tab` (`tabnode_static.go`). They are mirror
pods of the kubelet, with the manifests in `/etc/kubernetes/manifests`, the
certificates in `/etc/kubernetes/pki` and the kubeconfigs in
`/etc/kubernetes/*.conf`. The command of a pod is the real command line of
its component. `kubectl logs` shows the lines of that component only: a hook
in the shared logger sorts them by the pprof labels of the goroutine
(`complogs.go`). Ready comes from the health endpoints of the components.
`kubectl delete pod` creates the mirror pod again, with the start time of
the running component. `kubectl exec` is refused, like on a distroless image.
The node info shows Tabernetes as the OS and `6.0.0-tabernetes` as the
kernel, as `uname -r` does in a container.

A container is not a process:

- **Native containers** run their command line in a shell of their own
  (mvdan.cc/sh again) as goroutines, with the coreutils of the terminal,
  kubectl (with the service account of the pod, through 10.96.0.1) and the
  programs of the built-in images (`tabnode_images*.go`): nginx (it reads
  nginx.conf and conf.d), httpd, pause, whoami, http-echo, echo-server,
  agnhost, podinfo, hello-app, redis with redis-cli, the ingress-nginx
  controller, the `busybox`/`alpine`/`ubuntu`
  family, `curlimages/curl`, `bitnami/kubectl`. Any other image runs its command
  in the shell. A wrong image fails like on a real node: an unknown Docker Hub
  name such as `ngnix` or a tag such as `nginx:doesnotexist` waits in
  `ErrImagePull` and `ImagePullBackOff` (`tabnode_pull.go`). The tab cannot
  ask a registry, so it knows the official images of Docker Hub and the tags
  of the built-in images; other images pull, unless their name is a typo of a
  built-in one (`curlimages/crul`). Such an image without a command fails with
  `CreateContainerError`. A new image in the pod spec (`kubectl set image`)
  restarts the container with it. Each container sees its own root directory
  with the files of its image and its volume mounts.
- **WebAssembly containers** (`runtimeClassName: wasmtime`, the RuntimeClass
  of runwasi's wasmtime shim) run a WASI preview 1 module in a Web Worker of
  their own (`tabnode_wasi.go`, `web/src/wasi*.js`, with
  [browser_wasi_shim](https://github.com/bjorn3/browser_wasi_shim)). Workers
  are real threads: such a pod does not take CPU from the control plane.
  A WASI preview 2 command component (an export of `wasi:cli/run`) runs on the
  tab node and on node workers too, without network: a transpile worker
  transpiles it with jco one time for each image, and a pod worker runs it with
  JavaScript Promise Integration and the browser shim of jco
  (`web/src/component*.js`, `docs/wasi-sockets.md`). It gets the arguments,
  the environment, stdin, stdout and stderr, and the same copy of its files as
  a module (`web/src/files.js`): read-only volumes stay read-only, writes end
  with the pod worker, and a copy of more than 64 MiB fails. Its pod worker
  sends the busy time of the instance to `kubectl top` and the size of its
  memory to `limits.memory`. A proxy component (an export of
  `wasi:http/incoming-handler`) listens on the address of
  `WASMTIME_HTTP_PROXY_SOCKET_ADDR` (default `0.0.0.0:8080`), as on runwasi,
  so Services and `httpGet` probes reach it. Each request gets a new instance
  with its `REQUEST_ID`, a maximum of 16 at the same time for each container,
  more requests wait in a queue (`k8s/tabernetes/tabnode_wasi_proxy.go`,
  `web/src/http.js`). All pods and nodes of one browser tab share
  approximately 125 Wasm memories. A broker in the page (`web/src/memory.js`)
  counts them and keeps some for new pods; when they are used, requests to
  proxy components wait, other WebAssembly pods exit with a status and a new
  node worker shows "no Wasm memory" (`docs/wasi-sockets.md`, sections 8.6
  and 14). The client requests of a proxy
  component (`wasi:http/outgoing-handler`) reach Services, pods and ClusterIPs
  of the cluster with the same NetworkPolicy as other pods. They do not follow
  redirects, add no headers other than `Host` and do not decompress the body,
  as wasmtime. Command components and the function of an entrypoint have
  TCP sockets and name lookup (`wasi:sockets`, `k8s/tabernetes/tabnode_wasi_tcp.go`,
  `web/src/sockets.js`): they listen on the pod IP, connect to Services, pods
  and ClusterIPs with the NetworkPolicy of the pod, and look up names with
  the search path of the pod. They also have UDP sockets
  (`k8s/tabernetes/tabnode_wasi_udp.go`, `tabnode_udp.go`): a datagram to a
  ClusterIP goes through the Service translation and a flow table with the
  timeouts of conntrack (`tabnode_flows.go`), with `sessionAffinity`,
  `internalTrafficPolicy` and the NetworkPolicy of the pod; the strict mode
  removes the flows that a new policy denies. A socket on `127.0.0.1`
  accepts only its own pod. UDP goes between all nodes (phase 5): the page
  relays each datagram on a channel `udp` of each node worker and Docker
  node, and on a Docker node the agent sends it with a transparent socket
  of the tab pod address (`podlink_udp.go`, `node/agent/udplink*.go`). The browser
  cannot pull from ghcr.io or Docker Hub (no CORS headers), so the page ships
  an OCI mirror (`wasm-images/`, `images.txt`) next to it; other registries
  are tried over HTTPS. On a Docker node the same manifest runs with runwasi.

What works like on a real node: init and sidecar containers, restart
policies with CrashLoopBackOff, Jobs, emptyDir/configMap/secret/projected/
downwardAPI/hostPath volumes (hostPath is the file system of the terminal),
persistentVolumeClaim and generic ephemeral volumes (see below),
env from ConfigMaps, Secrets and the downward API, service links, probes,
graceful deletion, events, `kubectl logs/exec/attach/port-forward`
(`tabnode_server.go` serves the kubelet API on 10.0.0.1:10250 with the CRI
streaming library of Kubernetes).
configMap, secret, projected and downwardAPI volumes look like on a real
node (`tabnode_volwriter.go`): the files sit in a `..<timestamp>` directory,
`..data` links to it and every key links into `..data`. They get `defaultMode`
or `items[].mode`, so `ls -lL` shows `-r--------` for `defaultMode: 0400`.
Every minute the node writes them again (`tabnode_volrefresh.go`), so
`kubectl edit cm` reaches a running pod within about a minute. `subPath`
mounts and immutable objects keep their content, like on a real node.
Projected service account tokens are renewed at 80 % of their lifetime.
- `grpc` probes call `grpc.health.v1.Health/Check` with the gRPC prober of
  the kubelet, so a closed port or `NOT_SERVING` fails with the same
  `Unhealthy` event. `agnhost grpc-health-checking` (`--port`, `--http-port`,
  `--service`, `--delay-unhealthy-sec`; `/make-not-serving` and
  `/make-serving` on the HTTP port) and `podinfo --grpc-port` serve it.
`tabnode_lifecycle.go` adds what the kubelet drives on its own: `postStart`
and `preStop` hooks with `exec`, `httpGet` and `sleep` (a failed postStart
kills the container, preStop counts against the grace period),
`activeDeadlineSeconds` (phase Failed, reason `DeadlineExceeded`) and
ephemeral containers: `kubectl debug -i <pod> --image=busybox` starts one,
and `kubectl logs/exec/attach -c` reach it. `kubectl debug node/tab` runs its
pod with hostNetwork on the node IP and the file system of the terminal under
`/host`.

`tabnode_security.go` reads `securityContext` of the pod and the container.
It is emulation: the commands of the tab node check on behalf of the
container.

- `runAsUser`, `runAsGroup`, `supplementalGroups` and `fsGroup` show in `id`,
  `whoami`, `ps` and `/proc/1/status`. Without them, the user of the image
  counts: most built-in images run as root, `curlimages/curl` as `curl_user`.
  A uid without an entry in `/etc/passwd` shows as
  `uid=1000 gid=0(root) groups=0(root)`.
- Files have an owner and a mode. A user who is not root cannot write to
  `/etc`, but to `/tmp`, an emptyDir and its home (`Permission denied`).
  New files belong to the user, `ls -l` shows it. With `fsGroup`, volumes
  belong to that group and have the setgid bit.
- `readOnlyRootFilesystem: true`: writes outside volume mounts fail with
  `Read-only file system`.
- `runAsNonRoot: true` with a root image: `CreateContainerConfigError` with
  the message of the kubelet.
- `capabilities`, `privileged` and `allowPrivilegeEscalation` show in
  `CapPrm`, `CapEff`, `CapBnd` and `NoNewPrivs` of `/proc/1/status`. Root
  without `DAC_OVERRIDE` passes no permission check.
- nginx fails like the real image as another user or with a read-only root
  file system, until emptyDir volumes cover `/var/cache/nginx` and `/var/run`.

Only the shell and the coreutils check permissions. The servers of the
built-in images write their own files as before, and nothing checks the
execute bit, ports below 1024 or `seccompProfile`.

The kubelet serves `/stats/summary` and `/metrics/resource`, so
`kubectl get --raw /api/v1/nodes/tab/proxy/stats/summary` shows numbers, and
a metrics-server can scrape the node. The numbers are a model
(`tabnode_acct.go`): CPU comes from the commands of the shell and the work of
the built-in programs, `limits.cpu` works like the CFS quota, and the memory
of a container is the size of its image plus what its programs allocate. The
endpoints take a client certificate of the cluster CA or a bearer token that
the apiserver allows to get `nodes/stats` or `nodes/metrics`.

Some numbers are measured, the others are models
(`tabnode_stats.go`, `tabnode_acct.go`):

| Number | How | Anchored to | How far off |
| --- | --- | --- | --- |
| Node CPU | measured: the time the page runs the WebAssembly instance (`countBusy`, `web/src/clock.js`); more only when a model charges more than ran | the clock of the page | exact for the instance |
| Node memory | measured: what the Go runtime holds, plus the models of the containers | `runtime.MemStats` | the containers' part is a model |
| CPU of the four control plane pods | modelled: the node CPU, less the work charged to containers and less the garbage collector, split by the bytes each component moved (etcd: its listener; apiserver: etcd bytes and all client bodies; the others: the bodies of their own clients, watch streams included) | measured node CPU, byte counters, `/cpu/classes/gc` | see below |
| Memory of `etcd-tab` | measured: the bytes of its store (kept revisions and watch log) plus its share of the goroutine stacks | the store | close; gRPC buffers not counted |
| Memory of the other three control plane pods | modelled: live heap and stacks without the store, split by the goroutines of each component (counted 45 s after the node starts, then every 5 minutes; before that in four even parts, one for the node) | `/gc/heap/live:bytes`, the stacks | not checked |
| Add-ons | memory and idle CPU modelled (CoreDNS 13, metrics-server 18, local-path-provisioner 8, ingress-nginx 90 MiB); scrape parsing, metrics API and ingress reloads measured; DNS lookups and provisioner loops fixed costs | `kubectl top` of the real images: CoreDNS (11-12 MiB) and local-path-provisioner (7 MiB) compared on a Docker node, the other two not | rough |
| Ordinary containers | modelled: shell commands, the work of the built-in programs, image size plus allocations | the image profiles | shell commands: the time between two commands without the yields, never twice for two shells; a busy loop shows half of the thread at most, or its limit |

A `runtime/trace` of 30 s, idle and under load, compared the CPU of each
control plane pod with the time its goroutines ran:

| Pod | Idle | Load |
| --- | --- | --- |
| `kube-apiserver-tab` | 2.2 times too high | 2.5 times too high |
| `etcd-tab` | 4.0 times too high | 2.6 times too high |
| `kube-controller-manager-tab` | 0.7 times | 1.5 times |
| `kube-scheduler-tab` | 0 (it moves almost no bytes) | 0.5 times |

The pods are too high because the time the runtime spends outside of
goroutines (the scheduler, the calls between Go and JavaScript, timers;
about 40 % of the CPU when idle) goes to the pods, like kernel time is
charged to a cgroup, and so does part of the time of goroutines that belong
to no component (the node and the add-ons), which move few bytes.

The pods never add up to more than the node, for CPU and for memory: the
control plane pods are cut out of the heap of the Go runtime, and the part of
the CPU and of the memory that no pod has stays in the node.

The addon metrics-server (`addons/metrics-server.yaml`, the manifest of the
upstream release) serves `metrics.k8s.io`, so `kubectl top` and
HorizontalPodAutoscalers work. The image is a built-in image
(`tabnode_images_metrics.go`, `metricsserver*.go`): an extension apiserver of
`k8s.io/apiserver` behind the aggregator, with delegated authentication and
authorization. Every 15 seconds it scrapes `/metrics/resource` of every
kubelet with its service account token. Unlike upstream, the Deployment stays
on the node `tab`: only its network reaches the kubelets of all nodes. HTTPS
probes skip the certificate check, like the ones of the kubelet.

A claim binds without a PersistentVolume that you make first. The addon
`k8s/tabernetes/addons/local-path-storage.yaml` installs
[rancher/local-path-provisioner](https://github.com/rancher/local-path-provisioner)
as in k3s: the Deployment `local-path-provisioner` in the namespace
`local-path-storage`, the StorageClass `local-path` (default,
`WaitForFirstConsumer`, `Delete`) and `local-path-retain` (`Retain`). Once a pod
uses the claim, the scheduler picks the node, the provisioner starts a
`helper-pod-create-pvc-...` there that makes the directory
`/opt/local-path-provisioner/<pv>_<namespace>_<claim>`, and it creates a
hostPath volume with node affinity. Deleting the claim removes volume and
directory. On the tab node and in Web Workers the image is built-in
(`tabnode_localpath.go`); a Docker node runs the real one. A pod with
`nodeName` skips the scheduler, so its claim stays `Pending`, as on a real
cluster; use a `nodeSelector`.

Pods listen on their pod IP in the in-process network of the Wasm. There is
no loopback interface per pod: localhost of a pod is its pod IP. A program
that listens on `127.0.0.1` or `localhost` (for example `listen 127.0.0.1:80`
in the nginx emulation, or a proxy component with
`WASMTIME_HTTP_PROXY_SOCKET_ADDR=127.0.0.1:9000`) gets a row in the loopback
table (`tabnode_loopback.go`): only the pod itself and `kubectl port-forward`
reach it. Other pods, probes, the Service proxy and the terminal get
"connection refused", as on Linux. `tabnode_net.go` is
kube-proxy and DNS of the tab: it listens on every cluster IP and node port
and forwards to ready endpoints (endpoints on a Docker node through the
port-forward of the apiserver). `wget`, `curl` and `nslookup` resolve service names
with the search path of the pod, in pods and in the terminal:
`k expose deploy web --port 80; wget -qO- web`. Each new connection gets one
of the endpoints at random, as kube-proxy in iptables mode picks it on a
Docker node, but with `sessionAffinity: ClientIP` a client IP (a pod, or the
node IP for the terminal) keeps its first endpoint for `timeoutSeconds`, and
`internalTrafficPolicy: Local` uses the endpoints on the tab node only (the
ready ones, else the serving ones that are terminating, as kube-proxy picks
them); with endpoints only on other nodes the connection is dropped, as
kube-proxy drops it: the client times out. A client that reaches the
listener of the Service directly, not through the dial of a pod or the
terminal, sees the connection open and then no answer (`nc -z` reports the
port open); the tab closes it after 127 s. The apiserver dials pods directly
(`k8s/patch.go`), so its service and pod proxy work, too.

`tabnode_coredns.go` is the CoreDNS of the tab: the built-in image
`registry.k8s.io/coredns/coredns` logs like the real one, serves `/health`,
`/ready` and `/metrics` as the Corefile asks, and answers DNS over UDP and
TCP on port 53 of `kube-dns` from the same service proxy: A records of
Services and pods, PTR records, and SRV records of named ports
(`nslookup -type=srv _http._tcp.web.default.svc.cluster.local`; for a
headless Service one per ready endpoint). An answer over UDP
of more than 512 bytes gets the TC bit without records, and the client asks
again over TCP. `nslookup` (`-vc` for TCP) and `nc -u` in pods and in the
terminal use the UDP table of the tab node. `nslookup` to the default server
uses UDP to CoreDNS on any node, also on a Docker node; on a cluster without
a ready CoreDNS the service proxy answers (busybox would time out). `hosts` entries and
`rewrite name` rules of `kubectl edit cm coredns -n kube-system` apply to the
names of the tab at once. `forward` and the other plugins are ignored: the
browser has no DNS. Pods on a Docker node can reach the CoreDNS of a tab
node over UDP (phase 5), but the real CoreDNS is closer to them: once a
Docker node is Ready, each tab node evicts its CoreDNS pods (the Eviction API, at most every
two minutes) and the real CoreDNS runs there.

### Persistent volumes

kube-controller-manager binds claims to PersistentVolumes, and the scheduler
places a pod with a claim on a node that fits the node affinity of the volume.
The kubelet then follows the claim to its volume (`tabnode_pvc.go`):

- A `hostPath` or `local` volume is a directory in the file system of the
  node. The data outlives the pod, and pods on the same node share it. A node
  in a Web Worker has a file system of its own, so give a volume there node
  affinity for that node.
- `hostPath` creates its directory unless its type is `Directory`. A `local`
  path must exist, as on a real node.
- `readOnly: true` in the claim source makes every mount of the volume
  read-only.
- A claim that is not bound keeps the pod in `ContainerCreating`, with the
  `FailedMount` event of a real kubelet. Other volume sources (NFS, CSI) fail
  with an event.
- `persistentVolumeReclaimPolicy` is handled by the controller-manager, as on a
  real cluster.

### More nodes in Web Workers

`addnode [n]` starts more nodes, `tab-worker-1` and so on, each in a Web
Worker of its own (`k8s/tabernetes/nodeworker.go`, `web/src/nodes.js`,
`web/src/node.worker.js`). The worker gets the compiled WebAssembly module of
the page, so nothing is downloaded or compiled again, and runs it as a node
without the control plane. A worker is a thread with its own memory: the pods
of different nodes run in parallel, for example a Deployment with
`topologySpreadConstraints` on `kubernetes.io/hostname`. Real Wasm threads are
not needed for that; they would need a cross-origin isolated page, which
GitHub Pages cannot serve.

A worker node talks to the control plane like a Docker node, only over
MessageChannels instead of WebRTC data channels (`web/src/channel.js`):
`api` channels to the apiserver, `kubelet:10250` channels from it. Its node IP
comes from the same range as the Docker nodes, so both kinds mix: services
balance over the pods of all nodes, pods on other nodes are reached through the
port-forward of the apiserver. `rmnode <name>` first runs `kubectl drain` on
the node while its kubelet still runs: it cordons the node and evicts the pods,
respecting PodDisruptionBudgets, so the pods end gracefully and their
controllers make new ones elsewhere. Then it stops the worker and deletes the
node. A drain that fails (a PodDisruptionBudget blocks it) keeps the node,
cordoned; `rmnode --force <name>` skips the drain. Each worker is a
whole Go runtime of 100 MB and more, `addnode` stops at eight.

Wasm has no preemption: a busy loop in a goroutine would freeze the tab.
Every command of a native container yields, and a container that runs 10ms
without blocking sleeps as long, so it gets half of the thread at most (less
with `limits.cpu` below 500m). `kubectl top` shows the time the loop held the
thread: about 500m at most on the tab, but about 1000m on a Docker node. That
is a known difference.

`limits.memory` works like the memory cgroup: a container that passes it ends
with `OOMKilled` and exit code 137, and restarts by its restart policy. What
counts: the base size of its image, the memory `stress` and `stress-ng` hold
(`polinux/stress`, `progrium/stress`, `alexeiled/stress-ng`), files in
`emptyDir` volumes with `medium: Memory`, and the linear memory of a
WebAssembly container (a module or the instance of a component). A
container without a limit is never killed.

### WebGPU through DRA

The kubelets in the browser offer the WebGPU adapter of the browser to
WebAssembly pods as a device of the DRA driver `webgpu.tabernetes.io`
([Dynamic Resource Allocation](https://kubernetes.io/docs/concepts/scheduling-eviction/dynamic-resource-allocation/),
`resource.k8s.io/v1`). The tab node always offers it. A node in a Web Worker
offers it when you start it with `addnode --gpu`.

```console
$ k get resourceslices
NAME                  NODE           DRIVER                 POOL           AGE
tab-webgpu            tab            webgpu.tabernetes.io   tab            53s
tab-worker-1-webgpu   tab-worker-1   webgpu.tabernetes.io   tab-worker-1   25s
```

A pod asks for the GPU with a claim and lists the claim in the container that
uses it:

```yaml
apiVersion: resource.k8s.io/v1
kind: ResourceClaimTemplate
metadata:
  name: webgpu
spec:
  spec:
    devices:
      requests:
      - name: gpu
        exactly:
          deviceClassName: webgpu.tabernetes.io
---
apiVersion: v1
kind: Pod
metadata:
  name: mandelbrot
spec:
  runtimeClassName: wasmtime
  restartPolicy: Never
  resourceClaims:
  - name: gpu
    resourceClaimTemplateName: webgpu
  containers:
  - name: mandelbrot
    image: ghcr.io/se-wo/tabernetes/wasi-webgpu:latest
    resources:
      claims:
      - name: gpu
```

`k logs mandelbrot` shows the adapter, a kernel whose 65,536 results are
checked against the CPU, and the Mandelbrot set computed on the GPU.
`resources.limits: {tabernetes.io/webgpu: 1}` works, too: the DeviceClass has
`extendedResourceName`, so the scheduler creates the claim. Where no node has
WebGPU, the pod stays `Pending` with `cannot allocate all claims`.

How it works (`k8s/tabernetes/tabnode_gpu.go`, `web/src/gpu.js`,
`web/src/wasi.worker.js`, `k8s/tabernetes/addons/webgpu.yaml`):

1. **Detection.** `gpu.js` calls `navigator.gpu.requestAdapter()` in the tab,
   or in the worker of the node; Chrome and Edge offer WebGPU in dedicated
   workers. The kubelet probes at its start and again with every node status
   update, once a minute. These adapter fields become device attributes:
   `vendor` and `architecture` (from `adapter.info`, always set), plus
   `device` and `description` when the browser fills them. Chrome often
   leaves them empty. Also published:
   - `fallback` for a software adapter such as SwiftShader;
   - `shaderF16`, `subgroups` and `timestampQuery` for those features;
   - the limits `maxBufferSize`, `maxStorageBufferBindingSize`,
     `maxComputeWorkgroupStorageSize`, `maxComputeInvocations`
     (maxComputeInvocationsPerWorkgroup; attribute names have at most 32
     characters) and `maxComputeWorkgroupsPerDimension`;
   - `wasmJSPI`, whether WebAssembly can wait for the GPU;
   - `browser` and `type: webgpu`.

   A request selects on them with CEL, for example
   `device.attributes["webgpu.tabernetes.io"].maxBufferSize >= 1073741824` or
   `!device.attributes["webgpu.tabernetes.io"].fallback`. WebGPU has no
   attribute for the GPU memory, so there is no memory capacity.
2. **Publishing.** The addons install the DeviceClass `webgpu.tabernetes.io`.
   Its selector is `device.driver == "webgpu.tabernetes.io"`. Each node writes
   one ResourceSlice `<node>-webgpu`: the pool is the node, the slice is owned
   by the Node, and there is one device `gpu-0`. A real DRA kubelet plugin
   sends its slices to the kubelet over gRPC. Here the kubelet is the driver
   and writes the slice itself as `system:node:<name>`, and the Node
   authorizer and NodeRestriction allow a node its own slices. When the
   adapter goes away, the slice goes, too. The build needs no patch for
   this. `resource.k8s.io/v1` is in `stableAPIGroupVersionsEnabledByDefault`
   of kube-apiserver, the feature gate `DynamicResourceAllocation` is GA and
   locked on, and the scheduler adds the `DynamicResources` plugin to its
   default profile. The `resourceclaim` controller of the controller-manager
   (`--controllers=*`) creates claims from templates and writes
   `status.resourceClaimStatuses` of the pod.
3. **Allocation and preparation.** The scheduler allocates and binds. Before
   anything of the pod starts, the tab kubelet reads the claims of the pod;
   this is `PrepareDynamicResources` of the kubelet. They must be allocated
   and reserved for the pod, and their results must be devices of this
   node's pool. Otherwise the pod waits with the event
   `FailedPrepareDynamicResources`. The device goes only to containers that
   list the claim in `resources.claims`, or that the extended resource
   mapping names:
   - their WebAssembly worker gets the `tabernetes_webgpu` imports;
   - they get `TABERNETES_WEBGPU_DEVICE=webgpu.tabernetes.io/<node>/gpu-0`,
     which is what a CDI spec would add;
   - their status gets `allocatedResourcesStatus`
     (`claim:<name>[/<request>]`, `Healthy` while the adapter is there,
     `Unhealthy` after it is gone). This is the beta gate
     `ResourceHealthStatus`.

   The claim gets `status.devices`, a `Ready` condition with the adapter as
   `data`. The Node authorizer lets a node only read claims, and a real driver
   writes this with a service account of its own; here the admin credentials
   of the tab stand in for it. **Sharing:** the browser shares the GPU between
   all tabs and workers anyway, so the device has
   `allowMultipleAllocations: true`. That needs the gate
   `DRAConsumableCapacity`, beta and on in 1.37. The capacity `shares` is 8.
   A claim takes 1 by default, and one that wants the GPU alone asks for all
   of it with `capacity.requests.shares: "8"`. That pod waits until the other
   claims are gone, and later ones wait for it. Shares are a scheduling budget,
   not isolation: all pods of a tab share the memory of the GPU.
4. **Workload API.** We implemented a host import module, `tabernetes_webgpu`
   in `wasi.worker.js`. Its functions are `adapter_info`, `last_error`, and
   `compute(wgsl, data, x, y, z)`, which runs the entry point `main` of a
   WGSL compute shader over a read-write storage buffer. It waits for the GPU
   with JavaScript Promise Integration, so a WASI preview 1 module, such as a
   Go program with `//go:wasmimport` (`wasm-images/webgpu`), sees plain
   synchronous calls. We set aside two other options:
   - `wasi:webgpu` of [wasi-gfx](https://github.com/WebAssembly/wasi-gfx) is
     the standard to aim for, but it is a component-model interface, and the
     tab runs only preview 1 modules. It needs a preview 2 path first, for
     example components transpiled with jco.
   - A built-in image runtime like upstream's `webllm:<model>` gives the
     biggest demo, but it is no WASI workload and adds WebLLM to the bundle.
     It fits as a next step that asks for a claim of the same class instead
     of the extended resource `tabernetes.dev/webgpu`.
5. **GPU tabs.** All nodes of one tab use the same physical GPU. If every
   worker published it, the cluster would count the GPU several times, so
   only the tab offers it by default and `addnode --gpu` adds more on
   purpose. A pod there runs WebGPU in a worker of the node worker. Upstream's
   "every tab is a node" (control plane in a SharedWorker, `tabs.go`,
   `web/src/cluster.js`, not merged) composes with this: the probe belongs to
   the kubelet, not to the control plane. Every tab node would publish its
   own slice from the tab, and the SharedWorker needs no WebGPU. The slices
   are owned by their Node, so a closed tab takes its device with it.
6. **Docker nodes.** An existing DRA driver, such as the NVIDIA one
   (`gpu.nvidia.com`), publishes its own driver name. A single claim can
   still fit both kinds of node with `firstAvailable` (prioritized list, GA
   in 1.37) over `webgpu.tabernetes.io` and the class of that driver. The
   workload is the harder part: on a Docker node, runwasi's wasmtime has no
   `tabernetes_webgpu`, and wasi-gfx needs a wasmtime with `wasi:webgpu`. So
   one manifest needs one image that runs on both, and that comes only with
   `wasi:webgpu` on both sides. The node container would also need
   `docker run --gpus` and the driver in the node image. With
   `extendedResourceName`, a device plugin that announces
   `tabernetes.io/webgpu` on a Docker node would serve the same
   `resources.limits` there.

Limits of the prototype: the software adapter of a headless Chrome
(`--enable-unsafe-webgpu --use-webgpu-adapter=swiftshader`) is published like
a real one, with `fallback: true`. Firefox and Safari have no JSPI or no
WebGPU in workers in some versions; `wasmJSPI` and a missing slice show that.
A lost device is noticed at the next probe, within a minute.

## kubectl outside the browser

`join --kubectl` prints a `docker run` command like `join` does. The agent
runs in kubectl mode: it starts no kubelet and creates no namespaces, so it
needs none of the flags of a node. It forwards every TCP connection to port
6443 of the container through its own WebRTC data channel to the apiserver
in the tab, like the `api` channels of a node.

```bash
docker run --rm -p 127.0.0.1:<udp port>:<udp port>/udp -p 127.0.0.1:6443:6443 \
  --name tabernetes-kubectl-1 --pull always <image> \
  kubectl <token> > tabernetes.kubeconfig
kubectl --kubeconfig tabernetes.kubeconfig get nodes
```

- The agent writes the kubeconfig to stdout and its logs, the `accept` line
  included, to stderr. So the command has no `-t`: with a TTY, Docker mixes
  both. `docker logs <name> 2>/dev/null` prints the kubeconfig again.
- The kubeconfig trusts the CA of the tab and uses the token of a
  ServiceAccount `tabernetes-kubectl-<n>` in `kube-system`, bound to
  `cluster-admin`. Each `join --kubectl` makes a new one.
- The token is valid for 24 hours. A reload of the page makes a new cluster
  with a new CA and signing key, so the kubeconfig works only until then.
- `rmnode kubectl-<n>` closes the connection and deletes the ServiceAccount
  and its ClusterRoleBinding, which voids the token. The agent stops. When the
  agent stops first, it says `bye`, and the tab deletes both, too.
- The port is published only on `127.0.0.1`. The token is `cluster-admin`, so
  do not publish it on the LAN. If port 6443 is taken, publish another one,
  for example `-p 127.0.0.1:16443:6443`, and add
  `--server https://127.0.0.1:16443` before `kubectl`. The certificate of the
  apiserver is valid for `127.0.0.1` and `localhost` on any port.
- A token from `join --kubectl` does not join a node, and a token from `join`
  gives no kubectl access. The agent checks the kind of the token and names
  the right command.
- The control plane runs on the one thread of the tab. A busy kubectl
  outside, for example `kubectl get -A -w` or a large `helm install`, slows
  the whole cluster.

## NetworkPolicy

NetworkPolicies and ClusterNetworkPolicies (`policy.networking.k8s.io/v1alpha2`)
are enforced, on every node. The decisions come from the engine of
[kube-network-policies](https://github.com/kubernetes-sigs/kube-network-policies),
the NetworkPolicy implementation of SIG Network. The design is in
`docs/networking-policy.md`.

- The tab nodes have the engine in the binary (`tabnode_netpol.go`). It
  decides when a connection opens, which is what it gets on a real node: the
  first packet of a connection. A pod dials from its pod IP, and a service IP
  goes to one endpoint first, like the DNAT of kube-proxy. A denied connection
  times out, like a dropped SYN. A service without endpoints is refused.
- Pods of different nodes talk over a `pod` channel (`podlink.go`), not the
  port-forward of the apiserver. Its first line names the source and the
  destination. The page names the node a channel comes from, and checks that
  the source belongs to that node.
- Docker nodes run the upstream DaemonSet with nftables and nfqueue,
  next to flannel and kube-proxy. The agent dials pods for the tab from the
  tab pod's IP as uid 65534, so those rules decide it. Pods of a Docker node
  reach tab pods: a route into a veth pair and TPROXY hand their connections
  to the agent. The DaemonSet needs `nft_queue` in the kernel of the Docker
  host; without it, it restarts and the Docker node enforces nothing.
- A policy change also applies to open connections (strict mode): a denied
  one is closed.
- Never blocked, like on a real node: a pod to itself, and the host of a
  node to its own pods. The host of the tab node is the terminal, the
  kubelet, the apiserver and hostNetwork pods. To pods of other nodes, its
  traffic comes from the node IP, so only `ipBlock` rules can allow it.
- `agnhost connect <host:port> --timeout=1s` exits 0, or prints `TIMEOUT`
  or `REFUSED`, like in the NetworkPolicy end-to-end tests.

```bash
k run web --image=nginx -l app=web --port 80; k expose pod web
k run client --image=registry.k8s.io/e2e-test-images/agnhost:2.53 -l role=client -- pause
printf 'apiVersion: networking.k8s.io/v1\nkind: NetworkPolicy\nmetadata: {name: web}\nspec:\n  podSelector: {matchLabels: {app: web}}\n  ingress: [{from: [{podSelector: {matchLabels: {role: other}}}]}]\n' | k apply -f -
k exec client -- /agnhost connect web:80 --timeout=2s   # TIMEOUT
```

UDP of tab pods works like on a real node: the engine decides the first
datagram of a flow, a denied datagram makes no flow, and the strict mode
removes the open flows that a new policy denies. Between nodes, the source
node decides the egress and the destination node the ingress; on a Docker
node kube-network-policies decides, also for the datagrams of tab pods (the
Docker check tests it on the GitHub runner). Not covered: rules on domain names
(egress to the internet goes through `fetch()`, without an IP), and an exact
`except` of `ipBlock` for internet egress.

### ICMP echo

The tab node gets no IP packets, so the echo reply of `ping` is a function of
the tab node. Each echo request goes through the engine, with no protocol and
port 0, as kube-network-policies gives ICMP (`allowedICMP` in
`tabnode_netpol.go`): the egress of the source and the ingress of the
destination decide it. The source is the pod IP, or the node IP for the
terminal and `hostNetwork` pods, which are never blocked.

- A NetworkPolicy rule with `ports` does not match ICMP. A rule without
  `ports` matches it, so `ping` gets replies only where such a rule (or no
  policy) allows the pod.
- A tab node examines each echo request, so a new policy stops the next
  reply. A Docker node examines only the first echo request of an ICMP flow;
  a new policy does not stop a running `ping` there.
- Replies come from the pods of the same tab node, its node IP and
  `127.0.0.1`. A ClusterIP gives no reply, as with the iptables mode of
  kube-proxy. ICMP between nodes is not available: `ping` to a pod IP or a
  node IP of another node prints `ping: <ip> is on node <name>: ICMP between
  nodes is not available` and exits 1.
- `ping` to a pod on another node worked over TCP before; it now shows the
  text of IC3 (`docs/wasi-sockets.md`, section 7.9).

## Ingress

The addons install ingress-nginx (`k8s/tabernetes/addons/ingress-nginx.yaml`):
the upstream bare-metal manifest without the admission webhook. It has the
namespace `ingress-nginx`, the IngressClass `nginx`, and the NodePort service
`ingress-nginx-controller` on 30080 (http) and 30443 (https). Unlike the
upstream manifest, the class is the default class, so an Ingress without
`ingressClassName` works, and the node ports are fixed. On the tab node the controller is a built-in image
(`tabnode_images_ingress.go`). It watches Ingresses with the service account
of its pod, renders `/etc/nginx/nginx.conf` like ingress-nginx and reloads
the built-in nginx. On a Docker node the same manifest runs the real image.

What works: hosts and wildcard hosts, the path types `Exact`, `Prefix` and
`ImplementationSpecific`, `defaultBackend`, TLS with a Secret of type
`kubernetes.io/tls` (SNI, redirect to https), the status address, events, and
the annotations `rewrite-target`, `use-regex`, `ssl-redirect`,
`force-ssl-redirect`, `backend-protocol` and `service-upstream`. A service
without ready endpoints answers 503, an unknown host 404.

```bash
k create deploy web --image=nginxdemos/hello:plain-text --replicas=2; k expose deploy web --port 80
k create ingress web --rule="demo.local/*=web:80"
k get ingress                                # ADDRESS 10.0.0.1
curl -H 'Host: demo.local' 10.0.0.1:30080    # also from pods
k -n ingress-nginx logs deploy/ingress-nginx-controller   # access log
```

Not covered: the admission webhook, most other annotations and the ConfigMap
options, and TCP/UDP services. Gateway API is not provided, although
ingress-nginx is retired upstream: the CKAD material still uses it.

## Patches

`k8s/patch.go` patches a Kubernetes checkout. It is plain Go, so it works the
same on macOS and Linux:

- Build-tag stubs for unix-only syscalls (journal, flock, termios, mount
  helpers, SO_LINGER, `syscall.Exec` for kubectl plugins, signals).
- ECDSA instead of RSA for self-signed certificates. RSA key generation takes
  ages in single-threaded Wasm.
- A sleep in the APF bootstrap ensurer. It busy-loops until the informer
  catches up, and Wasm has no preemption, so the informer never gets the CPU.
- An idempotent `SetupSignalContext`, because all components share one process.
- A settable default stream for the text logger of `component-base/logs`.
  All components share one klog; the stream sorts the lines into the logs of
  the control plane pods.
- mvdan.cc/sh is vendored into the checkout at `MVDAN_SH_VERSION` from
  `mise.toml`. Kubernetes already vendors its only dependencies. A hook in
  its interpreter gives background jobs their own context, so they outlive
  their command line. In a container, a background job stops with the
  container (the kill at the end of the stop, or the end of the main
  process), and its connections close.
- gojq (with timefmt-go) and goawk are vendored the same way
  (`GOJQ_VERSION`, `TIMEFMT_GO_VERSION`, `GOAWK_VERSION`).
- The decision packages of kube-network-policies and the client of
  network-policy-api are vendored the same way
  (`KUBE_NETWORK_POLICIES_VERSION`, `NETWORK_POLICY_API_VERSION`), without
  the nftables dataplane. Their `packet.go` gets the IANA numbers of five
  `syscall.IPPROTO_*` constants that js lacks.
- Helm is vendored at `HELM_VERSION` with its whole module graph
  (`vendorGraph`): modules Kubernetes vendors stay at its version, only the
  missing modules and packages are added. Hooks give each helm the settings of
  its shell, its context and a `log.Fatal` that does not end the tab, send
  chart repositories without CORS headers to `charts/` next to the page, and
  replace flock with locks in the process.
- `kubectl port-forward` and `kubectl proxy` stop with their command
  context. Otherwise their listeners would stay until the tab closes.

Every content patch fails when its target is gone. A Kubernetes update shows
exactly what needs attention.

## Build

The tasks live in `tabernetes/mise.toml`. mise installs Go and Node.js.

```bash
cd tabernetes
mise run build       # .build/assets/{tabernetes.wasm.zst,tabernetes.js,unzstd.js,xterm.css,...}
mise run site        # .build/site/: the page, the assets, the proxy worker, the licenses
mise run node-image  # $NODE_IMAGE:latest for the local platform
python3 -m http.server -d .build/site 8080   # http://localhost:8080/
```

`site/build.mjs` builds the standalone page from `site/index.md` (the text),
`site/page.html` and `site/terminal.html`. All its URLs are relative, so it
works under any base path, such as `/tabernetes/` on GitHub Pages
(`.github/workflows/pages.yaml`). It also writes `THIRD_PARTY_LICENSES.txt`:
the Go modules in the binary (`go list -deps`, collected by the `wasm` task
while the Kubernetes checkout is there), the npm packages in the bundles and
the Helm charts of `charts/bitnami/` (Apache License 2.0, from Bitnami's
charts; the license text is `charts/bitnami/LICENSE`), each with its license
text. `site/charts.mjs` packages the charts of
`charts/` into chart repositories under `charts/` of the site. `join` prints
`TABERNETES_IMAGE` if set at build time, else `$NODE_IMAGE:latest`.

The binary is around 310 MB, or 30 MB with zstd (gzip: 47 MB). GitHub Pages
does not send `Content-Encoding` for it, and `DecompressionStream` has no
zstd. The page fetches the `.zst` file and unpacks it with
[fzstd](https://github.com/101arrowz/fzstd) in a Web Worker, block by block
while it downloads. The browser compiles the WebAssembly while the bytes
arrive, so download, unpacking and compiling overlap.

The page links every file with `?v=<hash of the content>`, so the URL of the
binary changes with its content. The page keeps the binary in the Cache Storage of
the browser and the next visit downloads nothing. GitHub Pages itself sends
only `max-age=600`.

## Update Kubernetes

1. Bump `KUBERNETES_VERSION` in `mise.toml`.
2. Run `mise run build`. When `patch.go` stops with "patch target not found",
   adapt that patch.
3. Run `mise run test` (etcd shim tests), then boot the page and run
   `join`.

The node image is built by `.github/workflows/tabernetes-image.yaml` with the same
version and pushed as `latest` only. The printed `docker run` uses
`--pull always`, so a join always runs the current image.

The node image also brings the images that every join needs: pause,
kube-proxy, flannel and CoreDNS. The `images` stage of `node/Dockerfile` takes
the list from the addon manifests in `k8s/tabernetes/addons/` and the pause
image from containerd, so an update needs no extra step. The agent serves them
to containerd from a read-only registry on 127.0.0.1
(`node/agent/imagemirror.go`); every other image comes from its registry as
before. Downloads from the registries stalled now and then on Docker Desktop,
and the join waited for the retries.

## Node without --privileged

The node container runs a kubelet, containerd and runc, but it needs neither
`--privileged` nor extra capabilities. The printed `docker run` uses:

| Flag | Why |
| --- | --- |
| `--pull always` | the image has only the `latest` tag; this fetches the current one instead of a cached old one |
| `--memory 2g --pids-limit 4096` | the node evicts and garbage collects almost never, so the limits keep a runaway pod from taking down the host |
| `--security-opt seccomp=unconfined` | Docker's profile allows a new user namespace only with `CAP_SYS_ADMIN` |
| `--security-opt systempaths=unconfined` | the kernel refuses a new `sysfs` and `cgroup2` mount while Docker masks parts of `/proc` and `/sys` |
| `--device /dev/net/tun` | pasta connects the node's network namespace through a tap device |
| `--security-opt apparmor=unconfined` | the `docker-default` AppArmor profile denies `mount` (Linux hosts with AppArmor, untested) |

Without `CAP_SYS_ADMIN`, the agent starts itself again in new user, mount,
network, cgroup, UTS and IPC namespaces (`agent/userns.go`). There it is root
with all capabilities, but only over these namespaces:

- uid and gid 0-65535 map to themselves, so files keep their owners.
- pasta copies the container's address into the new network namespace, NATs
  outgoing traffic and forwards the WebRTC UDP port. WebRTC, flannel and
  kube-proxy work as before.
- A new `cgroup2` mount gives the kubelet a writable cgroup tree.
  This needs a host with cgroups v2. On a host with cgroups v1 the node
  joins but stays NotReady, and every pod sandbox fails with
  `cpu.weight: no such file or directory`. `--privileged` works there.
- The kubelet runs with the feature gate `KubeletInUserNamespace`.
  containerd runs with `restrict_oom_score_adj` and without AppArmor.
- Docker's `/sys` is read-only, and in a user namespace the kernel allows only
  read-only `sysfs` mounts. containerd calls runc through the agent
  (`agent/runc.go`), which marks the `sysfs` mounts of containers read-only.
- `/dev/kmsg` links to `/dev/null`, so the kubelet's OOM watcher starts. OOM
  kills still show up as `OOMKilled` in the pod status.

Alternative that keeps Docker's seccomp profile: capabilities instead of a user
namespace.

```text
--cap-add SYS_ADMIN --cap-add NET_ADMIN --cap-add SYS_RESOURCE --cap-add SYS_PTRACE --security-opt apparmor=unconfined
```

Then the agent remounts `/sys/fs/cgroup` and `/proc/sys` read-write and calls
runc with `--no-new-keyring --no-pivot`, because the profile blocks `keyctl`
and `pivot_root`. `CAP_SYS_ADMIN` is close to root, though. `--privileged`
still works, too. Real isolation from the host needs rootless Docker or Podman.

WebAssembly pods (`runtimeClassName: wasmtime`) run with the wasmtime shim of
[runwasi](https://github.com/containerd/runwasi), and the node has the label
`tabernetes.io/wasm=true`. The shim creates containers with libcontainer
instead of runc. In the user namespace containerd starts it through the agent
(`agent/wasm.go`), which turns the `sysfs` mounts into read-only bind mounts of
`/sys`: libcontainer mounts `sysfs` read-write first, which the kernel refuses
there. With capabilities instead of the user namespace, the node runs no
WebAssembly pods and has no label: libcontainer has no `--no-pivot`.

## Practice tasks

`task` sets CKAD-style tasks with an automatic check, in the terminal. The
MVP has 9 tasks, 3 in each of the domains Application Deployment;
Application Environment, Configuration and Security; and Services and
Networking:

| ID | Task |
| --- | --- |
| `deploy-rollout` | rolling update with a set strategy |
| `deploy-canary` | canary next to a stable version |
| `deploy-kustomize` | Kustomize overlay, `kubectl apply -k` |
| `config-env` | ConfigMap and Secret as environment variables |
| `config-security` | a locked-down `securityContext` |
| `config-rbac` | ServiceAccount, Role and RoleBinding |
| `svc-fix` | repair a broken Service |
| `svc-ingress` | two hosts on one Ingress |
| `svc-netpol` | NetworkPolicy for a database |

```bash
task                         # the tasks, ✓ for the finished ones
task start svc-fix           # set up the task in namespace task-svcfix
task check                   # one ✓/✗ line per check, exit code 0 if all pass
task solution svc-fix        # a model solution
task reset --all             # delete the namespaces of all tasks
```

Each task runs in its own namespace `task-...` with the label
`tabernetes.io/task`. `task start` deletes and recreates that namespace;
it never deletes a namespace without the label. The checks are kubectl
queries (`kubectl get ... -o jsonpath=...`, `kubectl exec ... -- wget`)
that you can run yourself. They run as the admin, whatever
`/root/.kube/config` says, and retry a failing check for up to 15 seconds,
so a rollout or an endpoint can settle. Which tasks you finished stays in
the `localStorage` of the browser; nothing is sent anywhere. A wrong
check, or something that differs from a real cluster: please open an
[issue](https://github.com/se-wo/tabernetes/issues/new?template=practice-feedback.md).
[docs/practice-tasks.md](docs/practice-tasks.md) describes the task
format.

## Limits

- Wasm runs on one thread. The boot takes about 12 seconds to the prompt
  (headless Chromium on a 4-core cloud machine, a first visit and a return
  visit alike; 14 seconds before the change of step 1, measured on the same
  day; a slower machine takes longer; [docs/boot-time.md](docs/boot-time.md) has the phases).
  Everything shares one CPU core.
- Containers on the tab nodes get no signals. A container that stops gets
  its preStop hook and is then killed at once; the rest of the grace period
  is not waited for. `kubectl debug --target` shares no processes.
- No persistence: a reload starts a new cluster. Docker nodes and the
  kubeconfigs of `join --kubectl` do not survive it.
- The static pod manifests in `/etc/kubernetes/manifests` are not watched:
  an edit changes nothing. A component that exits stays down, its pod shows
  `CrashLoopBackOff`. The `etcd-tab` pod is the etcd shim.
- `yq` runs jq expressions on YAML with gojq: the yq v4 commands and flags
  work, its own functions mostly do not (`strenv` and `env` do). `jq` and
  `yq` print keys sorted. `awk` cannot run commands (`system()`, pipes).
- `nslookup` of the tab uses the search path of the pod for every name.
  `nslookup` of busybox 1.37 on a Docker node uses it only for a name
  without a dot: there `nslookup web.default` gives NXDOMAIN, and
  `nslookup web.default.svc.cluster.local` or `wget web.default` work.
  The parity table (`docs/docker-node-check.md`) lists this difference.
- `externalTrafficPolicy` is not applied on the tab and worker nodes: no
  client outside the cluster reaches their node ports. Their pods and their
  host (the terminal, `hostNetwork` pods) get the endpoints of the whole
  cluster, as kube-proxy gives them to traffic of pods and of the node
  itself on a Docker node (the set `tp` of the parity table).
- `ping` gets ICMP echo replies only on one tab node: from its pods, its node
  IP and `127.0.0.1`. To an IP of another node, it shows "ICMP between nodes
  is not available" ([ICMP echo](#icmp-echo)).
  `less` and `more` print the whole input.
- `kubectl exec`, `logs` and `port-forward` go through the WebRTC tunnel to
  the kubelet of a Docker node. The apiserver cannot reach pod IPs of a
  Docker node, so service proxy URLs work only for pods on the tab node.
- Pods on Docker nodes reach pods on the tab nodes over TCP and UDP, through
  the agent (TPROXY). If the tab node denies such a TCP connection, the pod
  sees it open and then end, not a timeout. So do `hostNetwork` pods and the
  Docker node itself, and a NodePort of a Docker node answers also when its
  only endpoints are on a tab node (#61). These connections arrive with the
  node IP of the Docker node as their source, as with SNAT in a real
  cluster: a NetworkPolicy of the tab pod must allow that IP (`ipBlock`).
- The tab node is not a sandbox: all its containers share the tab, its
  memory and its in-memory file system. Native containers only look like
  their images; nothing of a real image runs. The TTY of a tab node container
  has canonical mode only: full screen programs in a container (vi, top)
  see lines, not keys. A shell loop
  without any command (`for ((;;)); do x=1; done`) still freezes the tab.
- WASI preview 2 components need JavaScript Promise Integration (Chrome and
  Edge 137, Firefox 153, Safari 27 or newer); without it the pod gets
  `CreateContainerError`. Differences from runwasi on a Docker node
  (`docs/wasi-sockets.md`, section 11):
  - A component has TCP and UDP sockets and name lookup. Client requests,
    connections and name lookups to the internet fail: a name outside the
    cluster gives `DNS-error` (client requests) or `name-unresolvable`
    (lookups), an IP outside it gives `connection-refused`. A name with characters outside
    ASCII gives `invalid-argument`; wasmtime changes it with IDNA.
  - An IPv6 socket can bind to `::` and listen, but the tab node has no IPv6:
    nothing reaches it, and an IPv4 client gets `connection-refused`, as on
    runwasi (IPv6 only).
  - A socket on `127.0.0.1` accepts only its own pod, as on runwasi. Unlike
    runwasi, the pod also reaches it through its pod IP or a Service of the
    pod, for TCP and for UDP: runwasi gives `connection-refused` there, and
    the datagram does not arrive. A bind to `127.0.0.1:P` and a bind to the
    pod IP with the same port P give `address-in-use`; on runwasi the two
    binds work. A client of the same pod
    that dials `127.0.0.1` sees `127.0.0.1` at the two ends. A socket on
    `0.0.0.0` that accepts this client shows the pod IP at the two ends;
    runwasi shows `127.0.0.1`. A `hostNetwork` pod gets no row in the
    loopback table: its socket on `127.0.0.1` listens on the node IP, and
    other pods reach it.
  - The socket options (keep-alive, hop limit, buffer sizes) keep the values
    that a component sets, with the defaults of runwasi, and have no other
    effect. runwasi passes them to the kernel, which can change the buffer
    sizes.
  - A UDP socket keeps 256 KiB of datagrams before a receive and drops the
    next ones; the sender gets no error. Linux counts an overhead for each
    datagram: on the GitHub runner, it keeps 455 of 1,000 datagrams of
    1,024 bytes. In the tab, no datagram is lost before a queue is full.
  - A UDP socket on `0.0.0.0` that sends to `127.0.0.1` of its own pod gets
    the answers from the pod IP; runwasi shows `127.0.0.1`. An IPv6 UDP
    socket receives nothing, also on `::1`. After a refused datagram, a
    connected socket gets `connection-refused` on a later `send`, but not
    on a `send` at once after it: the error comes from the Go side a moment
    later. runwasi gives it to the next `send`.
  - ICMP (phase 6): `ping` gets echo replies only on one tab node, and the
    tab node examines each echo request. On a Docker node, ICMP goes between
    all nodes, and only the first echo request of a flow is examined.
  - UDP between nodes has no `connection-refused`: a datagram to a port
    without a socket on another node is only lost. UDP from a tab pod to a
    Service endpoint on the node IP of a Docker node (a `hostNetwork` pod)
    is lost: the agent drops destinations outside its pod CIDR. On runwasi
    both work.
  - A listener that does not accept keeps its backlog and up to 128 more
    connections (the queue of the in-process network) before a client
    waits; Linux keeps the backlog plus one.
  - A NetworkPolicy that denies a connection gives `timeout` after 127
    seconds. On a Docker node, the Docker check tests that such a
    connection gets no answer within 10 seconds.
  - A proxy component runs a maximum of 16 instances at the same time for
    each container (runwasi has no maximum), all on one thread: an instance
    in a loop of CPU work stops the other instances. Request and response
    bodies are complete blocks of at most 16 MiB (413 and 500 above it),
    not streams. When the client closes its connection, the pod worker
    discards the instance and its client requests; runwasi lets `handle`
    run to its end.
  - A request of HTTP/1.1 without a `Host` header gets 400 from the tab
    node; runwasi closes the connection with no response (as both do for
    HTTP/1.0 without `Host`).
  - `127.0.0.1` in `WASMTIME_HTTP_PROXY_SOCKET_ADDR` listens on the pod IP
    and accepts only the pod itself, as on runwasi: other pods and the
    `httpGet` probe get "connection refused". A NetworkPolicy for client
    requests is not tested on a Docker node yet.
  - The writes of a WebAssembly container to a volume stay in its worker
    and end with it, so a restart does not see them. The files of a
    container are a copy of at most 64 MiB.
  - A component in a loop of CPU work receives no messages, and only a stop
    of the container ends it. It shows CPU in `kubectl top` only when it
    calls an import (a clock, for example) or waits.
- The printed `docker run` works when Docker runs on the same machine as the
  browser. For Docker on another machine in the LAN, publish the port on all
  interfaces (`-p 50001:50001/udp` for the first node) and pass
  `--advertise <LAN IP>` before the token. The browser hides its own addresses
  behind mDNS names, and the container cannot resolve them, so the browser has
  to reach the container.
- Across different networks, WebRTC needs a port forward or TURN. There is no
  TURN server.
