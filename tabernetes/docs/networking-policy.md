# NetworkPolicy on Tabernetes nodes

Status: phases 1 to 6 are implemented, see "Implementation" at the end.
Phase 0 (nfqueue in a rootless Docker node) is complete: the step `netpol` of
the Docker check shows it on a Linux host (the GitHub runner). The end-to-end
runs of phase 7 need a Docker node and are still open. The proofs of concept in
`networking-policy-poc/` answer the open questions that code could settle.

Before this work a NetworkPolicy was stored and nothing enforced it. This
design makes
the nodes enforce it with the decision engine of
[kube-network-policies](https://github.com/kubernetes-sigs/kube-network-policies),
the NetworkPolicy implementation of SIG Network. The engine is the same Go
code that decides on real nodes. Only its dataplane is replaced: on the tab
nodes, the engine is asked when a connection opens, not when a packet passes.
Docker nodes run the upstream DaemonSet unchanged, next to flannel.

## Summary

- The tab nodes (`tab` and `tab-worker-N`) link the engine into the Wasm
  binary. The pods there dial through `dialCluster`, which binds the pod IP as
  the source address. Before the connection exists, the engine sees source and
  destination, like the first packet of a connection on a real node.
- A denied connection behaves like a dropped SYN: the dial hangs until its
  deadline and fails with a timeout. A port nobody listens on still fails at
  once with "connection refused".
- Service IPs are resolved in `dialCluster` (in-process DNAT). The engine sees
  the endpoint pod, like the nftables dataplane sees the packet after
  kube-proxy's DNAT.
- Connections between nodes leave the apiserver's port-forward. A new channel
  `pod` carries them, node to node. Its first message names the source and the
  destination. The receiving node checks that the source belongs to the
  sending node, and asks its own engine again.
- Docker nodes run the upstream kube-network-policies DaemonSet with nftables
  and nfqueue. It hooks next to flannel and kube-proxy, as on any cluster that
  pairs flannel with a policy agent. The agent gets TPROXY rules, so pods on
  Docker nodes can reach tab pods, with their own pod IP as the source.

## What the proofs of concept show

`networking-policy-poc/run.sh` runs each one in a temporary directory.

| Question | Result |
| --- | --- |
| Do the engine packages build for `GOOS=js GOARCH=wasm`? (`run.sh engine`) | Yes, with one change to `pkg/network/packet.go`: js has no `syscall.IPPROTO_{DSTOPTS,HOPOPTS,ROUTING,FRAGMENT,SCTP}`, the patch writes their IANA numbers. `pkg/network/netlink.go` builds (mdlayher/netlink has a stub). The other packages need nothing. |
| Does it decide correctly in Wasm? (`run.sh engine`) | Yes. With a fake clientset, informers and a policy "web only from role=client on port 80" it allows client→web:80, denies client→web:8080, another pod→web and the node IP→web. One decision takes 0.1 ms, the first 1 ms. |
| Does the source IP survive the fake network of Go? (`run.sh fakenet`) | Yes. A `net.Dialer` with `LocalAddr` set to the pod IP gives the listener exactly that address as `RemoteAddr`. A dial to an address without a listener fails at once with "connection refused". |
| Can a rootless Docker node catch traffic to tab pods? (`run.sh tproxy`) | Yes, on this kernel. In a new user and network namespace (the agent's setup), an nftables `tproxy` rule hands a pod's connection to a listener with `IP_TRANSPARENT`. The listener sees the source pod IP and the original destination. |
| Is `net.bridge.bridge-nf-call-iptables` settable there? | Yes. It is per network namespace and writable by root of the user namespace (kernel 6.18, built-in `br_netfilter`). |

nfqueue in the rootless node works on a Linux host with `nft_queue`. The
sandbox kernel of the proofs of concept lacks `nft_queue` (`CONFIG_NFT_QUEUE`
is not set), so no rule with `queue` loads there. The step `netpol` of the
Docker check (`docker-node-check/netpol.sh`) runs on the GitHub runner
(Ubuntu 26.04, kernel 7.0, `nft_queue` and `nfnetlink_queue` already loaded,
no `modprobe` necessary). There the pod of kube-network-policies is Ready
without restarts, the network namespace of the node has the rules
`queue flags bypass to 98`, and a NetworkPolicy that denies ingress stops a
connection between two pods of the node within 2 seconds. The netlink calls
of nfqueue check `CAP_NET_ADMIN` in the user namespace that owns the network
namespace, so the rootless node is sufficient. Docker Desktop is not tried.
A host kernel without `nft_queue` keeps no policy on its Docker nodes: the
step `netpol` then writes SKIP with the reason.

A correction to earlier notes: kube-network-policies v1.1.3 (current) ships
`plugins/npa-v1alpha1` (AdminNetworkPolicy, BaselineAdminNetworkPolicy) and
`plugins/npa-v1alpha2` (ClusterNetworkPolicy), not a v1beta1 plugin. The
ClusterNetworkPolicy plugin follows the network-policy-api release the module
pins (v0.2.1).

## Connection path and hook points

```text
 node "tab" (main thread)                              node "tab-worker-1" (Web Worker)
+------------------------------------------------+    +---------------------------------+
| pod A (10.244.0.3)                             |    | pod C (10.244.1.4)              |
|   wget web / connect 10.244.1.4:80             |    |   listenPod 10.244.1.4:80       |
|        |                                       |    |        ^                        |
|        v                                       |    |        | [H4] accept: ingress   |
|   dialCluster ---------------------------+     |    |        |      (defense in depth)|
|   [H1] src = pod IP (LocalAddr)          |     |    |   dial from 10.244.0.3          |
|   [H2] cluster IP? pick endpoint (DNAT)  |     |    |        ^                        |
|   [H3] engine: egress + ingress          |     |    |   [H6] engine again,            |
|        |                                 |     |    |        src must be in the       |
|        | local pod IP       remote pod IP|     |    |        sender's pod CIDR        |
|        v                                 v     |    |        |                        |
|   listenPod 10.244.0.2:80     "pod" channel ======== MessageChannel ==> attachChannel |
|   [H4] accept: ingress        [H5] header:     |    |                                 |
|                               src, dst, proto |    +---------------------------------+
|                                     ||        |
| service listeners (cluster IPs,      ||        |    docker run tabernetes (rootless)
| node ports): host traffic only       ||        |   +----------------------------------+
| (terminal, apiserver, proxy panel)   ++====== WebRTC data channel "pod" ==> agent      |
|                                                |   |   [H7] transparent dial from the |
| kubelet port-forward: no policy (loopback)     |   |   tab pod IP, as uid != 0        |
+------------------------------------------------+   |        v                         |
                                                     |   nftables of kube-network-      |
                                                     |   policies (postrouting, nfqueue)|
                                                     |        v           ^             |
                                                     |   cni0 / flannel   | [H8] TPROXY |
                                                     |   pods on Docker --+ to tab pods |
                                                     +----------------------------------+
```

- **H1** `dialCluster` binds `LocalAddr` to the pod IP of `procOf(ctx)`. The
  fake network keeps it, so every listener sees which pod dials.
- **H2** A cluster IP is resolved in `dialCluster`: the service proxy's
  endpoint list and a random pick give one endpoint. The engine then sees the
  endpoint pod, as on a real node after DNAT.
- **H3** The engine evaluates egress and ingress (`PolicyEngine.EvaluatePacket`
  runs both, as upstream). Deny: no connection is made.
- **H4** `listenPod` wraps its listener. It catches dials that do not use
  `dialCluster`. H3 and H6 note each connection they admit (source and
  destination address, for a few seconds); `Accept` lets those through
  without asking again, so no connection is decided twice and a policy update
  between the two cannot reset one the dialer saw open. For any other
  connection `Accept` asks the engine for the ingress by `RemoteAddr`. A
  denied one is closed at once (a reset, the dialer already got a
  connection).
- **H5** For a pod IP of another node, `dialCluster` opens a `pod` channel to
  that node and sends a header first.
- **H6** The receiving node checks the header against the sending node and
  asks its own engine. Then it dials the pod from the source IP of the header,
  so H4 sees the real source there too (and skips it, see H4).
- **H7, H8** Docker nodes, see below.

### Denied connections

NetworkPolicy drops: the client of a real cluster sees a timeout, not a
refusal. The tab does the same where it can:

- H3 and H6 deny before a connection exists. `dialCluster` then waits until
  its context ends, or 127 seconds (the SYN retries of Linux), and returns an
  `i/o timeout` error. A sender across a `pod` channel gets no answer and
  times out the same way.
- No listener on the destination: "connection refused" at once, as today,
  and from the receiving node as a `refused` answer on the channel.
- H4 can only close a connection that already exists. It is a safety net. A
  test that sees "connected, then closed" there points at a dial that misses
  `dialCluster`.

### Services

The service listeners stay, for host traffic: the terminal, the apiserver's
service proxy, the proxy panel and port-forwards to services. Pods no longer
use them: `dialCluster` handles cluster IPs itself (H2). The terminal and
`hostNetwork` pods dial through `dialCluster` too: it picks their endpoint
when they dial (`dialService`), so a refusing endpoint refuses the dial.
Neither path nor `forward` tries another endpoint: kube-proxy picks one
endpoint per connection and does not retry (#133).

NodePorts on the tab answer only on the node IP and 127.0.0.1, so their
callers are the host as well.

### UDP on the tab nodes

The UDP table of a tab node (`tabnode_udp.go`, `tabnode_flows.go`,
`docs/wasi-sockets.md` section 8.8) asks the engine through the hook
`udpPolicy` (`allowedUDP` in `tabnode_netpol.go`):

- The engine sees each new flow once, after the Service translation. One
  call evaluates the egress of the source and the ingress of the
  destination. The ports of a policy match the port of the endpoint, not of
  the Service.
- The datagrams of an open flow are not examined again. The strict mode
  removes the flows that a policy change denies, 200 ms after the change
  (`recheckFlows`).
- The host of the node is not examined: a source in 127.0.0.0/8, the node
  IP, and a datagram of a pod to its own pod IP.
- Until the informers have synced, all datagrams pass.
- A denied datagram is lost. The sender gets no error, as on a real node.

Between nodes, the source node and the destination node each examine their
part (see "The udp channel").

### Name lookups on the tab nodes

`nslookup` sends its queries over the UDP table, so the policy applies as
above. The other tools of a pod (`wget`, `curl`, `nc`, `telnet`, `ping`, the
name lookups of WebAssembly pods) resolve in the process, from the service
proxy. Before such a lookup, `dnsBlocked` (`tabnode_resolver.go`) asks
`udpPolicy` about the query of the resolver to each nameserver of the pod's
`/etc/resolv.conf`, in order: from the pod IP to the nameserver on 53/UDP,
after the Service translation to one endpoint for the ClusterIP of kube-dns
(#137).

- If the policy drops the queries to all nameservers, the lookup fails
  after the time that glibc waits: `timeout` for each nameserver, `attempts`
  times, for two names (glibc stops the search path at the first timeout and
  then tries the name as is; one name with a trailing dot or without a
  search path). With the defaults that is 20 s, with `timeout:1 attempts:1`
  2 s (measured with `busybox:latest` on a Docker node, with the queries to
  the nameserver dropped: 2 s, 1 s for `web.`, 20 s and 10 s with the
  defaults, exit code 1). busybox `wget` then prints `bad address` (exit code 1), `curl` gives
  `Could not resolve host` (6), or `Resolving timed out` (28) when `-m`
  runs out first.
- If the first nameserver that gets the query is not the cluster DNS (the
  ClusterIP of kube-dns or a CoreDNS pod), for example with `dnsPolicy:
  None`, it does not know the names of the cluster: they fail (NXDOMAIN),
  other names resolve outside the cluster as before.
- Each denied nameserver before the one that answers costs its timeout.

The model is glibc's (`busybox:latest` is the glibc variant); musl images
(`busybox:musl`, alpine, `curlimages/curl`) wait differently. An IP or a
name of `/etc/hosts` needs no query. As for `nslookup`, the cluster DNS
without a ready kube-dns endpoint for 53/UDP is not examined, nor are the
terminal and hostNetwork pods.

The kubelet part of `/etc/resolv.conf` follows `dnsPolicy: None` and
`dnsConfig` (with the kubelet's limits: 3 nameservers, 32 search domains,
2048 characters). `dnsPolicy: Default`, and `ClusterFirst` with
`hostNetwork`, get the node's resolv.conf from a real kubelet; a browser tab
has none (names outside the cluster go to the browser's resolver), so on the
tab these pods get the cluster resolv.conf, and their lookups resolve the
names of the cluster, which they would not on a real node.

### ICMP on the tab nodes

`ping` (`docs/wasi-sockets.md`, section 7.9) asks the engine for each echo
request through the hook `icmpPolicy` (`allowedICMP`): one call with no
protocol and port 0, as kube-network-policies does for ICMP. A rule with
ports thus never matches ICMP; a rule without ports does. The same sources
as for UDP are not examined; `ping` also skips the engine for a destination
in 127.0.0.0/8 or its own pod IP. Until the informers have synced, it
allows. A ClusterIP gives no reply, and ICMP between nodes is not
available. A Docker node examines only the first echo request of a flow.

## Source identity between nodes

### The pod channel

Today a pod on another node is reached through the apiserver's port-forward.
The kubelet there dials from the node: the source pod is lost. Port-forward
also enters the pod like loopback, which NetworkPolicy never sees on a real
node either. So pod traffic moves to a channel of its own, next to `api` and
`kubelet:10250`:

- Label `pod`. The page creates it and stamps the label with the sending node,
  `pod;from=tab-worker-1`. The sender cannot choose that part. Worker to
  worker: the page creates a `MessageChannel` and gives one port to each
  worker, so the bytes do not pass the main thread. To and from a Docker node:
  an RTCDataChannel. A worker reaches a Docker node through the page, which
  splices the port and the data channel in JavaScript.
- The first message is one line: `TABP/1 tcp <src ip>:<port> <dst ip>:<port>`.
  The receiver answers one line: `ok`, `refused`, or nothing (denied). Then
  the channel is the byte stream.
- The target node of a pod IP comes from `node.spec.podCIDR`, which the
  controller-manager hands out from 10.244.0.0/16 for every node.

The receiving node accepts the header only if the source IP is the node IP of
the sending node or lies in its `podCIDR`. A node can speak for its own pods,
not for others. Then it asks its own engine (H6). Both nodes deciding is what
upstream does as well: each node evaluates the whole pipeline for the packets
it sees.

### The udp channel

UDP between nodes does not use the `pod` channel. Each node has one channel
`udp` to the page (`docs/wasi-sockets.md`, section 8.9.1): a MessagePort for
a node worker, an unordered WebRTC data channel without retransmits
(`ordered: false`, `maxRetransmits: 0`) for a Docker node. The node opens
it; the page never does. Each message is one datagram with a header of 14
bytes: the source and the destination IP and port.

- The page examines each datagram, not only the first one of a flow: the
  source IP must be the node IP of the sending node or lie in its
  `podCIDR` (ND7, ND8). Else the page drops it. The page then finds the
  node of the destination by its pod CIDR or node IP and sends the datagram
  on the channel of that node.
- The source node examines the egress policy of the source pod (ND6). A tab
  node that is the destination examines the ingress policy of the
  destination pod (ND9). A Docker node leaves both to the nftables rules of
  kube-network-policies (ND10, H7 and H8 below).
- There is no answer line and no refusal: a denied or lost datagram is
  only lost. `connection-refused` between nodes is not available.

### Why the receiving node may trust it

All nodes are one user's: the page and its Web Workers run one Wasm module of
one origin, and a Docker node joined with a bootstrap token the user pasted.
Only the page creates channels. A pod has no handle on them: native containers
are goroutines with a context, WASI pods have no sockets, and pods on Docker
nodes live in network namespaces of their own. WebRTC data channels run over
DTLS, with the fingerprints exchanged by copy and paste. So the channel is
an authenticated link between two nodes. The header is as trustworthy as the
node that sends it.

### Compared with Cilium

Cilium puts a numeric security identity of the source (derived from its
labels) into the tunnel header: the VNI of VXLAN, or a Geneve option. The
receiving node trusts it because the tunnel runs over the node network; with
WireGuard or IPsec the nodes are authenticated too. A node that lies can claim
any identity.

The `pod` header carries the source IP, not an identity:

- The engine looks pods up by IP (`PodInfoProvider.GetPodInfoByIP`) from its
  own informers. Labels from the sender could be stale or forged; the IP is
  checked against the sender's pod CIDR.
- Pod IPs are unique in the cluster: tab nodes and flannel take them from the
  same `podCIDR` of each node.
- The DTLS data channel plays the part of WireGuard: an encrypted link between
  authenticated nodes.

Like Cilium, a compromised node can lie about its own pods. Unlike Cilium's
default, it cannot claim the pods of other nodes.

## Docker nodes and flannel

Docker nodes run real containers. flannel connects them (`addons/flannel.yaml`:
the bridge `cni0` per node, VXLAN between nodes, `--ip-masq`, iptables mode),
and kube-proxy runs in iptables mode. flannel enforces no policy. The plan
keeps flannel and adds the upstream kube-network-policies DaemonSet, like
Canal pairs flannel with Calico's policy. kube-network-policies is made to run
next to any CNI.

Why the two fit:

- **Own nftables table.** kube-network-policies keeps its rules in a table of
  its own. Its main chain hooks `postrouting` at `srcnat - 5`, before the SNAT
  of flannel's `--ip-masq` and of kube-proxy. It sees pod IPs, after the DNAT
  of kube-proxy. flannel and kube-proxy write iptables rules in tables of
  their own. With the nft or the legacy backend, they coexist with a separate
  nftables table.
- **Unique pod IPs.** flannel's `--kube-subnet-mgr` takes the subnet of each
  node from `node.spec.podCIDR`, the same field the tab nodes use. flannel
  does not masquerade inside 10.244.0.0/16. A packet from a pod on another
  Docker node keeps its pod IP across VXLAN, and the engine finds the pod.
- **Pods on the same node.** They talk over the `cni0` bridge. nftables `inet`
  hooks see bridged packets only with `br_netfilter` and
  `net.bridge.bridge-nf-call-iptables=1`. The sysctl is per network
  namespace and the agent can set it in its rootless namespace (checked).
  The module must be loaded in the host kernel. kube-proxy's hairpin needs it
  already. The agent sets the sysctl and warns when `/proc/sys/net/bridge` is
  missing.
- **Tab nodes stay out of flannel.** flannel and the new DaemonSet keep the
  node affinity `tabernetes.io/tab DoesNotExist`. Tab nodes have no flannel
  annotations (`backend-data`, `public-ip`), so flannel adds no VXLAN routes
  or FDB entries for their pod CIDRs. The TPROXY rules for those CIDRs below
  conflict with nothing.
- **hairpinMode and portmap.** The packet a hairpin or hostPort produces goes
  through `postrouting` after DNAT like any other. Upstream behaviour, nothing
  to do.
- **Image.** The node image's `images` stage reads the images from the addon
  manifests. A new `addons/kube-network-policies.yaml` gets its image mirrored
  without extra work.

The DaemonSet asks for `privileged: true`. In the rootless node that means all
capabilities over the node's own user namespace, as for kube-proxy today.

### Tab pod to Docker pod (H7)

The agent receives the `pod` channel. It must not decide itself, and must not
dial as root: the upstream rules accept every packet of uid 0 on the node
(`meta skuid 0 ... accept`, so that kubelet probes always work). So the agent
dials through a small helper process with a non-zero uid and `CAP_NET_RAW` as
an ambient capability. The helper binds the tab pod's IP with
`IP_TRANSPARENT`. The packet then enters `cni0` from 10.244.0.3, and the
nftables of kube-network-policies decide on it like on any other packet. Its
answers come back through the same TPROXY rule and routing table as H8. If the
packet is dropped, the helper's connect times out and the agent sends no
answer on the channel. The tab side times out too.

UDP takes the same way (`node/agent/udplink.go`, `udplink_net.go`). For
each tab address of a flow (the IP and the port of the tab pod), the agent
opens one UDP socket with `IP_TRANSPARENT`, bound to that address, on a
thread whose file system uid is 65534 (ND16, ND17). The rules of
kube-network-policies thus examine its datagrams like those of a pod (the
rule for uid 0 does not accept them). A dropped datagram is only lost. The
answers of the Docker pod go to the same socket, and the agent sends them
back to the page on the channel `udp` (ND18). A socket closes after the
last flow of its address (the timeouts of FL2 to FL4, ND19).

### Docker pod to tab pod (H8)

Today a Docker pod cannot reach a tab pod at all: nothing routes into the
browser. The agent adds:

```text
table inet tabernetes {
  set tabpods { type ipv4_addr; flags interval; }   # podCIDRs of the tab nodes
  chain prerouting {
    type filter hook prerouting priority mangle;
    ip daddr @tabpods meta l4proto tcp tproxy ip to :15001 meta mark set 1
  }
}
ip rule add fwmark 1 lookup 100
ip route add local 0.0.0.0/0 dev lo table 100
```

The agent listens on :15001 with `IP_TRANSPARENT`. TPROXY keeps the original
destination, unlike `REDIRECT`. That matters: kube-network-policies evaluates
traffic from pods to the node in its `input` chain, and must see the tab pod as
the destination, not the node. So the egress policy of the Docker pod is
decided by the kernel on the Docker node. The agent then opens a `pod` channel
to the tab node of that pod CIDR, with the Docker pod as the source. The tab
node checks the source against the Docker node's `podCIDR` and decides
ingress (H6). This lifts the limit "Pods on Docker nodes cannot reach pods on
the tab nodes" for TCP.

For UDP, the chain `prerouting` of the table `tabernetes_podlink` on
`tabpods1` (see "Implementation", `podLinkRules` in `node/agent/podlink.go`)
has the same two rules as for TCP (ND13):

- `meta l4proto udp socket transparent 1 ... accept`: a datagram to a tab
  address with an open transparent socket goes to that socket. TPROXY finds
  only connected UDP sockets, and these sockets are not connected. This
  rule needs `nft_socket`.
- `iifname "tabpods1" ... meta l4proto udp tproxy ip to :15001 ... accept`:
  the other datagrams go to one transparent UDP socket on 0.0.0.0:15001 of
  uid 65534 (`node/agent/udplink_net.go`). It reads the original
  destination of each datagram with `IP_RECVORIGDSTADDR` (ND14) and sends
  it on the channel `udp` with the Docker pod as the source.
- The answers to the Docker pod leave from a socket with the tab address as
  its address, so they have the tab pod IP as their source (ND15).

So there are two rule sets: with `nft_socket` the two `socket transparent 1`
rules come first, without it the agent loads the rules without them. Then
all datagrams go to the socket on :15001, and only the host of a tab node
in a Web Worker gets no UDP answers from Docker pods (log line "udp
channel: no socket match, ..."). The kernel needs `nft_tproxy` and
`nf_defrag` for UDP. The drop rule `iifname "tabpods1" drop` stays last,
and the packets from `tabpods1` are not tracked (`notrack`).

The service IPs of tab pods need nothing more: kube-proxy on the Docker node
DNATs a cluster IP to the endpoint's pod IP, and the TPROXY rule sees the
pod IP of a tab node.

## Node and host traffic

A real node has a host: the kubelet, system daemons and hostNetwork pods.
NetworkPolicy cannot block a pod's own loopback or traffic from its own node
(Kubernetes docs, "What you can't do"). kube-network-policies skips both:
`iifname lo accept` and uid 0 on the node.

In the tab, the host of a node is everything of the Wasm instance that is not
a pod:

- the terminal and its commands (kubectl, `wget`, `proxy`),
- the control plane on `tab`: the apiserver, its service and pod proxy, the
  admission webhooks it calls,
- the kubelet: probes, lifecycle hooks, port-forward, exec,
- hostNetwork pods (they have the node IP).

Their dials have no `procOf(ctx)` pod and come from 127.0.0.1 or the node IP.

- To a pod on the same node: always allowed.
- To a pod on another node: the `pod` header carries the node IP as the
  source. The receiving node evaluates it, so `ipBlock` rules apply, as for
  host traffic between real nodes.
- A pod to a node IP, its own included: an egress to that IP, evaluated like
  upstream's `input` chain.
- A pod to itself (its pod IP, which is also its localhost): always allowed.
  On Linux this is loopback. The proof of concept shows that the engine
  would deny it, so `dialCluster` skips the engine when the address the pod
  dials, before H2, is its own IP. A pod that reaches itself through a
  Service (hairpin) is evaluated after H2 like any other connection, as on a
  Docker node, where the hairpinned packet passes the policy hooks.
- `kubectl port-forward` to a pod: never evaluated. CRI port-forward enters
  the pod like loopback on a real node too.

## Gaps

- **SCTP.** Never. UDP has no gap left: see "UDP on the tab nodes", "The
  udp channel", H7 and H8. The built-in `agnhost connect` still prints
  `OTHER` for `--protocol=udp`, so the UDP cases of the end-to-end tests
  fail.
- **Egress to the internet.** `wget` and `curl` to other hosts go through the
  browser's `fetch()`. There is no IP. For a pod with egress policy, the
  engine is asked with the destination 0.0.0.0 on port 80 or 443: a rule with
  `ipBlock: 0.0.0.0/0` allows it, other rules do not. This is close, not
  exact (`except` lists cannot match).
- **Strict mode.** Upstream (`--strict-mode`, the default) also cuts open
  connections when a policy changes. Phase 6: each node tracks open
  connections per pod and evaluates them again on a sync callback.
- **hostNetwork pods** on the tab share the node IP with the control plane.
  They are host traffic; policies do not select them (`PodOwnsIPs` is false
  for them upstream as well).
- **Named ports** work: the engine reads the container ports from the pod
  spec.
- **WASI pods** have no sockets. Nothing to enforce.

## Integration

### Vendoring

`k8s/patch.go` already vendors mvdan.cc/sh with `vendorModule`. The engine
goes in the same way:

- `KUBE_NETWORK_POLICIES_VERSION = "v1.1.3"` in `mise.toml`, with a renovate
  comment. Its `k8s.io/*` requirements are v0.37.2, the same as
  `KUBERNETES_VERSION`; renovate PRs show a mismatch at build time.
- `vendorModule("sigs.k8s.io/kube-network-policies", ..., "pkg/api",
  "pkg/network", "pkg/networkpolicy", "pkg/podinfo")`. `pkg/network/netlink.go`
  is not copied: only `pkg/dataplane` and `pkg/dns` use
  `IsNetlinkRejection`, and neither is vendored, so the mdlayher/netlink
  module is not needed. Vendoring `pkg/dns` later (FQDN rules) needs it
  back. `vendorModule` gets an exclude
  list for that.
- One `edit` in `packet.go`: the five `syscall.IPPROTO_*` become numbers. It
  fails like every patch when upstream changes the line. Better: an upstream PR
  that uses `golang.org/x/net/ipv4`-style constants of its own, then the edit
  goes.
- Kubernetes vendors everything else already: prometheus, protobuf, klog,
  client-go. The ClusterNetworkPolicy plugin (phase 5) adds
  `sigs.k8s.io/network-policy-api` (types, clientset, informers).

### Size

Measured on a small Wasm binary with client-go informers, with and without
the engine (`-s -w`):

| | raw | zstd -19 |
| --- | --- | --- |
| engine | +0.4 MB | about +0.1 MB |
| engine and the ClusterNetworkPolicy plugin with its clientset | +0.55 MB | about +0.1 MB |

Against 290 MB and 28 MB that is noise.

### Memory

The engine needs informers on all pods, namespaces, NetworkPolicies and nodes
of the cluster. Today the kubelet of a tab node watches only its own pods. A
pod costs a few KB in the cache; a transform that drops `managedFields` halves
that. 500 pods are a few MB per node. A worker is 100 MB and more already.
Each node runs its own engine: a worker must not ask the main thread about
every connection.

### Code

- `tabnode_netpol.go`: the engine, its informers (with the transform) and
  `allow(src, dst, port)` with the host and loopback rules. It starts with the
  node, in the main thread and in workers.
- `tabnode_dial.go`: H1 to H5.
- `tabnode_net.go`: endpoint selection for `dialCluster`, no fall-through on
  deny.
- `podlink.go`: the `pod` channel, sending and receiving (H5, H6).
- `web/src/nodes.js`, `join.js`, `node.worker.js`: route `pod` channels.
- `node/agent/`: the channel, the transparent helper, TPROXY rules, the
  bridge sysctl.

## Proof that it is real

The NetworkPolicy end-to-end tests of Kubernetes (`test/e2e/network/netpol`,
`[sig-network] Netpol`) create namespaces x, y, z with pods a, b, c and probe
every pair with `kubectl exec ... /agnhost connect <host:port> --timeout=<t>
--protocol=<p>`. [Cyclonus](https://github.com/mattfenwick/cyclonus) does
the same over many more generated policies.

What it takes:

1. **agnhost connect** in `tabnode_images.go`: dial with `dialCluster`
   within `--timeout`; on success exit 0; else print `TIMEOUT`, `REFUSED` or
   `OTHER: <err>` to stderr and exit 1, like upstream. `--protocol=udp`
   and `sctp` print `OTHER` (unsupported).
2. **Server containers.** The test pods run one agnhost server container
   per port and protocol (`serve-hostname` or `porter`, see
   `test/e2e/network/netpol/kubemanager.go` of the Kubernetes version). The
   built-in agnhost must accept their flags and listen on TCP. Accepting a
   connection is all `connect` needs.
3. **A driver.** `e2e.test` is a Linux binary and needs an apiserver. The only
   way in from outside is a Docker node: its container has the apiserver
   tunnel on 127.0.0.1:6443. Join one, cordon it, so all test pods land on
   `tab` and the workers, copy `kubectl config view --raw` into it, and run
   `e2e.test --provider=skeleton --ginkgo.focus='\[sig-network\] Netpol'
   --ginkgo.skip='SCTP|UDP'` there. Cyclonus runs as a Job on the same node.
4. **Mixed runs.** Uncordon the Docker node and let pods spread
   (`addnode 2` as well). This exercises the `pod` channel, H7 and H8.

Expected failures:

- every UDP case (`agnhost connect` has no UDP on tab nodes), SCTP
  everywhere;
- cases that expect a probe to the internet through an `ipBlock` with
  `except` (the `fetch()` approximation);
- timing: the tab runs one thread. Many pods and the exec probes of 3x3x3
  pairs can exceed the probe timeouts. Workers spread the pods; the test's
  `--timeout` may need raising, which says nothing about the policy;
- before phase 6: cases that change a policy while a connection stays open
  (few, mostly in Cyclonus).

Anything else that fails is a bug of this design.

## Phases

Each phase is one small PR.

| # | What | Effort |
| --- | --- | --- |
| 0 | Try nfqueue and the upstream DaemonSet in the rootless node, on Docker Desktop and a Linux host. Also a non-root helper with ambient `CAP_NET_RAW` and `IP_TRANSPARENT` (H7). If it fails, stop before phase 4 and decide again. Done on a Linux host (the step `netpol` of the Docker check); Docker Desktop is not tried. | 1 day |
| 1 | Vendor the engine (`patch.go`, `mise.toml`), `tabnode_netpol.go` with informers, nothing hooked. `kubectl get` shows nothing new; the build proves the vendoring. | 1 day |
| 2 | Tab nodes: H1 to H4, deny as timeout, host and loopback rules, `dialCluster` DNAT. Pods on one tab node obey NetworkPolicy. `agnhost connect`. | 3 days |
| 3 | The `pod` channel between tab nodes (tab, workers), H5 and H6; the service proxy stops using port-forward for pods. | 3 days |
| 4 | Docker nodes: the DaemonSet addon, the bridge sysctl, the `pod` channel in the agent with the transparent helper (H7) and TPROXY (H8). Docker pods reach tab pods. | 4 days |
| 5 | ClusterNetworkPolicy: the network-policy-api CRDs as an addon, `plugins/npa-v1alpha2` in the engine on tab nodes, the matching flag on the DaemonSet. | 2 days |
| 6 | Strict mode: cut open connections on policy changes. | 2 days |
| 7 | End-to-end and Cyclonus runs, documented in `README.md`, maybe in CI with a Docker node. | 2 days |

## Risks

- **nfqueue in the rootless node** is unverified (phase 0). Without it, Docker
  nodes keep no policy: the DaemonSet does not become ready, or lets traffic
  pass (`--fail-open`, the default). The agent should report it as a node
  condition.
- **Host kernels.** TPROXY, `nft_queue`, conntrack labels and `br_netfilter`
  must exist in the kernel of Docker Desktop (LinuxKit) and of Linux hosts.
  The agent checks each at start and says which is missing.
- **Engine API.** `PolicyEngine`, `PolicyEvaluator` and `podinfo` are internal
  packages of kube-network-policies, not a stable library. Updates may break
  the build; the version is pinned and renovate PRs show it.
- **The fake network** keeping `LocalAddr` is behaviour of Go's
  `syscall/net_fake.go`, not a documented promise. A Go update could change
  it; a test in `mise run test` (`fakenet` of the proof of concept) catches
  that.
- **Dials around `dialCluster`.** A program that calls `net.Dial` directly
  bypasses H1 to H3. H4 still checks ingress, with the source 127.0.0.1 (host).
  A test greps the image programs for raw dials.
- **One thread.** A decision costs about 0.1 ms per connection, nothing next to
  the rest. Informer updates of all pods cost more on big clusters.
- **Trust** rests on the page's JavaScript. Who controls the page controls the
  cluster anyway.

## Rejected alternatives

- **An unmodified CNI** (Cilium, Calico, kube-router, Antrea): they all
  enforce in the Linux kernel (eBPF, iptables/nftables, OVS), which the tab
  does not have.
- **eunomia-bpf / wasm-bpf**: only the loader runs in Wasm; the eBPF programs
  still need a kernel.
- **bpftime** (eBPF in userspace): would also need a packet layer, kernel
  helpers, hooks and emulated `bpf()` and netlink.
- **A Linux VM in the tab** (container2wasm, Bochs, TinyEMU, Linux on Wasm):
  could run a real CNI, but as a separate, very slow node with gigabytes of
  memory.
- **A NetworkPolicy evaluator of our own**: not "real"; it would drift from
  upstream semantics. The upstream engine is small and builds for Wasm.
- **Identity in the port-forward stream** (a preamble on the data of the
  apiserver's port-forward): anyone allowed to port-forward could forge it,
  and the path stays a detour through the apiserver.
- **Carrying labels or a Cilium-style numeric identity**: needs a cluster-wide
  identity allocator; the IP plus the sender's pod CIDR check is enough, and
  the engine works by IP.
- **REDIRECT instead of TPROXY on Docker nodes**: rewrites the destination to
  the node, so the kernel would evaluate a Docker pod's egress against the
  wrong address.
- **The agent deciding with its own engine for tab traffic**: would duplicate
  the DaemonSet and need cluster-wide read credentials on every Docker node;
  the transparent helper lets the kernel rules decide.

## Implementation

| Phase | Pull request | Tested |
| --- | --- | --- |
| 1 engine in the binary | #10 | build |
| 2 tab node hooks, `agnhost connect` | #12 | unit tests, browser |
| 3 pod channel between tab nodes | #13 | unit tests, browser with `addnode 2` |
| 4 Docker nodes | #14, #18 | agent tests in a network namespace with a bridge; a joined Docker node (below) |
| 5 ClusterNetworkPolicy | #15 | unit tests, browser |
| 6 strict mode | #16 | unit tests, browser regression |
| UDP on the tab nodes (`docs/wasi-sockets.md`, phase 4) | #95, #97 | unit tests, end-to-end tests |
| UDP between nodes (`docs/wasi-sockets.md`, phase 5) | #102, #104, #105, #107 and the step `wasi-udp` of the Docker check | unit tests; `TestUDPLinkNetns` by hand; end-to-end tests with a node worker; the Docker check with a Docker node (below) |
| ICMP echo (`docs/wasi-sockets.md`, phase 6) | #106 | unit tests, end-to-end tests |

"Browser" means the built page in headless Chromium, with scripts in the
terminal that create pods and policies and probe with `agnhost connect`.

Where the code differs from the design above:

- Pod channels between two Web Workers go through the Go of the page, not
  over a MessageChannel the page hands to both workers. Simpler, and the
  page checks every header it relays.
- The page checks the header of every channel it relays against the sending
  node, and `pod:*` lets it pick the node by destination. A Docker node has
  no informers; it trusts the page, which opens all its channels.
- The agent does not start a helper process for H7: it creates the socket
  on a thread whose file system uid is 65534 for that moment. The kernel
  takes the owner of a socket from there, and `meta skuid` sees it.
- The agent does not catch connections to tab pods with a TPROXY rule on
  the packets of the pods. A pod's packet enters through the bridge `cni0`,
  and with `bridge-nf-call-iptables` prerouting runs inside the bridge,
  before the IP layer takes the packet and drops the socket that TPROXY
  gave it: the SYN got no answer. The agent routes 10.244.0.0/16 into a
  veth pair instead (`tabpods0` to `tabpods1`). The routes of flannel are
  more specific, so the route takes what is left, the pod CIDRs of the tab
  nodes, and needs no set of them. The TPROXY rule sits on `tabpods1`,
  where prerouting runs in the IP layer.
- On the way into the veth pair the packet passes the node like any
  forwarded packet: the DNAT of kube-proxy (a cluster IP is the pod IP of a
  tab pod by then) and the postrouting chain of kube-network-policies,
  with the real destination. What arrives at `tabpods1` is not tracked by
  conntrack a second time; after DNAT the second entry would collide with
  the first.
- `tabpods1` has the address 169.254.77.2/32 with scope link. The node
  does not send from it. The reverse path filter needs it: in the loose
  mode (`rp_filter` 2, the default of Ubuntu and of the GitHub runner) the
  kernel drops each packet that arrives at an interface without an IPv4
  address when the route back to the source uses a different interface.
  The kernel takes the higher value of `all` and of the interface, thus
  `rp_filter` 0 on `tabpods1` alone does not prevent this. Without the
  address, path H8 (TCP and UDP) did not work on such a node: the TPROXY
  rule accepted the packet, then the input route dropped it.
- `tabpods1` has `accept_local` 1. Connections of the node itself to tab
  pods (a `hostNetwork` pod, a NodePort with an endpoint on `tab`) arrive
  with an address of the node as their source: flannel (`--ip-masq`) and
  kube-proxy masquerade them on `tabpods0`. Without `accept_local` the input
  route dropped them, and they timed out (#61).
- `tabpods0` has no IPv4 address, so the kernel takes the first address with
  scope global as the source there, for the route and for MASQUERADE. `lo`
  comes first. The agent gives the apiserver address `10.0.0.1` scope host,
  so the node IP is the only global address on `lo`, and the page accepts
  it as the source. `ip addr replace` keeps the scope of an address that is
  there, so the agent deletes and adds it when the scope is wrong. The
  apiserver tunnel still listens on `10.0.0.1:6443`. At the start the agent
  logs the source (`pod channel: connections of this node to tab pods leave
  from ...`).
- A second rule (`socket transparent 1`) delivers the answers to transparent
  dials whose source is outside the pod network: host traffic of a tab node
  in a Web Worker, which comes from its node IP.
- The agent reads a pod channel through a buffer. A detached data channel
  gives whole messages and fails a read into a smaller buffer, so the
  header line cannot be read byte by byte from it.
- The agent makes `/run/netns` a shared mount. The DaemonSet mounts it with
  `mountPropagation: HostToContainer`, and the kubelet refuses that on a
  private mount, which the root of the node container is.
- An endpoint that is not in the pod CIDR of its node (a hostNetwork pod)
  keeps the port-forward of the apiserver: no pod channel serves a node IP.
- A Docker pod whose connection a tab node denies sees it open, then end:
  TPROXY answers the SYN before the tab node decides.
- Strict mode closes a connection that a policy change denies. On a real
  node its next packets are dropped.
- The DaemonSet and the tab nodes run v1.1.3. The image of v1.1.2 queued
  the ICMP error of kube-proxy's REJECT for a Service without endpoints,
  and nfqueue dropped it: a pod of a Docker node timed out where a real
  node refuses (parity case svc-noep, upstream issue 425).

### Tested with a Docker node

The page in headless Chromium, a node from `join` in Docker on the same
machine, `addnode 1`, and pods on all three nodes:

- tab pod and worker pod to a Docker pod and its Service: open, with the
  pod IP as the source; a closed port is refused;
- the terminal and a hostNetwork pod of the worker to a Service of a Docker
  pod: open, with the node IP as the source;
- Docker pod to a tab pod, a worker pod and their Services (cluster IP and
  name): open; a closed port is reset;
- an ingress policy on a tab pod: a Docker pod it does not select gets no
  answer, one it selects gets through;
- an egress policy on a tab pod, and an ingress policy on a Docker pod:
  the tab pod times out;
- a Service whose endpoint is a hostNetwork pod of the Docker node: open.

The kernel of that test machine had no `nft_queue`: kube-network-policies
started, failed to bind its queue and exited, and pod traffic went on. On
the GitHub runner, the Docker check (`docs/docker-node-check/check.sh`)
tests the DaemonSet deciding on the Docker node: the step `netpol` (traffic
between two Docker pods), the lines CR1/CR8 and TC10 of the steps
`wasi-proxy` and `wasi-sockets`, and in the step `wasi-udp` UDP between the
tab node and the Docker node:

- tab pod to a Docker pod and its Service, Docker pod to a tab pod and its
  Service, with the pod IPs as sources (ND13 to ND18);
- Docker pod to a TCP server in a tab pod (H8 for TCP, the line "H8 (TCP)").
  Before the address on `tabpods1` (see "Implementation"), H8 did not work
  on the GitHub runner for TCP and for UDP, and no line showed it;
- the terminal of the tab node to a Docker pod, with the node IP as the
  source;
- an egress policy on a tab pod (ND6) and an ingress policy on a tab pod
  (ND9): the engine of the tab node decides;
- an ingress policy on a Docker pod that permits one tab pod and denies a
  second one (ND10, ND17): kube-network-policies on the Docker node decides.

A host kernel without `nft_queue` makes the lines of the DaemonSet SKIP.

### Running the end-to-end tests

The NetworkPolicy end-to-end tests of Kubernetes need a driver outside the browser:

1. `join` a Docker node and `kubectl cordon` it, so the test pods land on
   `tab` and the workers (`addnode 2`).
2. Copy `kubectl config view --raw` into the node container. It reaches the
   apiserver at 127.0.0.1:6443.
3. In the container, with `e2e.test` of the same Kubernetes version:
   `e2e.test --kubeconfig <file> --provider=skeleton
   --ginkgo.focus='\[sig-network\] Netpol' --ginkgo.skip='SCTP|UDP'`.
4. Uncordon the node for mixed runs.

Expected failures are listed in "Proof that it is real".
