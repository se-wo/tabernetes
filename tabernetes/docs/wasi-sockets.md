# Sockets for WebAssembly pods

Status: draft design, revision 4. No part of this design is in the code.
Revisions 2, 3 and 4 contain the findings of three independent reviews.
Revision 4 also contains the changes on `main` up to commit 7286cdd.
Phase 0 starts after revision 4, without a fourth review of the text.

## Language

This document obeys the rules of ASD-STE100 Simplified Technical English.
These words have a special function:

- Technical names: the names of code, files, Kubernetes objects, protocols,
  standards, programs and the terms of section 3.
- These words are also technical names: cache, import, export, exit code,
  status code. An import or an export is an item of a WebAssembly module or
  component.
- Technical verbs. Each verb has the same definition as in computer
  networks or in WebAssembly. This document uses these words only as verbs:
  - accept, bind, bundle, compile, connect, decompress, deny, dial, drop
  - exit, fail, forward, instantiate, intercept, listen, load, parse, poll
  - publish, run, serve, suspend, throw, transpile, trap, wrap
- "must" and "must not" give a requirement. "can" gives a possibility, not a
  requirement.
- "stop" means "halt". "prevent" means "make sure that a thing does not occur".
- "Linux node" means a node with a Linux kernel, for example a Docker node.

Paths are relative to `tabernetes/`. The path `.github/` is at the root of
the repository.

## 1 Purpose

WebAssembly pods on a tab node cannot open sockets. A server in such a pod
cannot receive connections. A client in such a pod cannot connect to a
Service. This document gives a design that adds TCP sockets, UDP sockets,
name lookup and HTTP to these pods.

The same pod manifest must have the same results on a tab node and on a
Docker node. This rule controls most decisions in this document. Section 11
lists the differences that stay.

## 2 Scope

These items are in the scope of this document:

- WASI preview 2 components on tab nodes, in the command world and in the
  proxy world.
- TCP and UDP sockets of `wasi:sockets`, and `wasi:sockets/ip-name-lookup`.
- The volumes of components.
- Client requests of proxy components.
- UDP for all pods of a tab node: a UDP table, Services, flows,
  NetworkPolicy and cluster DNS.
- UDP between tab nodes and Docker nodes.
- An ICMP echo reply for the `ping` built-in command, on one tab node.
- The CPU time of the socket work, in `kubectl top`.

These items are not in the scope of this document:

- Sockets for WASI preview 1 modules. Section 13 gives the reason.
- WASI preview 3 components.
- Components with an import of `tabernetes_webgpu` or `wasi:webgpu`.
- Components that the mirror transpiles before publication.
- Threads, `fork` and `exec` in WebAssembly pods.
- IPv6 in the cluster.
- Raw sockets, IP packets, `tcpdump` and `traceroute` on tab nodes.
- Connections and client requests from a pod to the internet.
- ICMP between nodes.
- Multicast and broadcast.
- NodePort and hostPort for UDP with an endpoint on `tab`. The fix of issue
  #61 lets the host network namespace of a Docker node reach tab pods, but
  the parity table checks it for TCP only (section 4.4).
- Bodies of HTTP requests and responses in parts (streams). Section 13
  gives the reason.
- The current behavior of CoreDNS: it moves from the tab node to a Docker
  node (`tabnode_coredns.go`). This document does not change this behavior.

## 3 Terms

| Term | Definition |
| --- | --- |
| page | The web page of Tabernetes in the browser tab. It runs the first tab node. |
| tab node | A kubelet in the Wasm binary (`k8s/tabernetes/tabnode*.go`). The page runs one tab node. Each node worker runs one more tab node. |
| node worker | A Web Worker that runs a tab node without the control plane (`web/src/node.worker.js`). |
| Docker node | A node in a Docker container, with containerd, runwasi and the node agent (`node/`). |
| Go thread | The thread that runs the Wasm binary of one tab node. It also runs `web/src/wasi.js` of that tab node. Each tab node has its own Go thread. |
| Go side | The code of a tab node on its Go thread that starts pod workers and has the sockets of their pods. |
| pod worker | The Web Worker that runs one container of a WebAssembly pod: `web/src/wasi.worker.js` for a module, `web/src/component.worker.js` for a component. |
| transpile worker | A new Web Worker that transpiles components with jco. Each Go thread has one transpile worker. |
| module | A WASI preview 1 core module (`wasm32-wasip1`, `GOOS=wasip1`). |
| component | A WASI preview 2 component (`wasm32-wasip2`). |
| world | The set of exports that shows how a runtime runs a component. |
| command component | A component in the command world: it has the export `wasi:cli/run`. |
| proxy component | A component in the proxy world: it has the export `wasi:http/incoming-handler`. |
| instance | One instantiation of the core modules of a component, with its own memory. |
| client request | An HTTP request that a component sends with `wasi:http/outgoing-handler`. |
| HTTP path | The code in the pod worker that moves requests, responses and client requests between the component and the Go side. It is a `wasi:http` of Tabernetes (decision 4). |
| mirror | The OCI mirror of WebAssembly images that the page reads (`wasm-images/`). |
| in-process network | The network of Go for `js/wasm` (`net_fake.go`). `net.Listen` and `net.Dial` connect goroutines of the same Go thread. |
| UDP table | A new table of UDP sockets in each tab node. It is separate from the in-process network. |
| loopback table | A new table in each tab node of the sockets that bind to `127.0.0.1` (section 8.11). |
| Service translation | The change of a ClusterIP and port to the IP and port of an endpoint, as kube-proxy does it with DNAT. |
| flow | The state of one UDP conversation, with a timeout. |
| strict mode | The part of the tab node that examines open connections again after a NetworkPolicy changes (`tabnode_netpol_strict.go`). |
| source node, destination node | The node that sends a datagram, and the node that receives it. |
| message | A message between two threads (`postMessage`), or a message on a channel between nodes. |
| credit | A number of bytes or items that a receiver can take. The sender stops when its credit is 0. |
| Docker check | The script `docs/docker-node-check/check.sh`. It joins a Docker node in a headless Chromium and runs steps on it (`docs/docker-node-check.md`). |
| deferred test | A test with NetworkPolicy on a Docker node. It runs only after the nfqueue item of section 4.4 closes (section 9). |

## 4 Current condition

### 4.1 Pod workers

- A pod worker runs modules with `@bjorn3/browser_wasi_shim`. It has no
  socket functions. The section "Limits" of `README.md` (line 782) gives
  this limit.
- For a component, `web/src/wasi.js` (lines 48 to 50) gives an
  "unsupported" text.
- A pod worker uses JSPI. `fd_read` on stdin and `poll_oneoff` can suspend
  until a message arrives. The page does not use cross-origin isolation.
- Without a subscription to stdin, `poll_oneoff` waits with `Atomics.wait`
  if shared memory is available (`wasi.worker.js`, lines 13 to 17 and 295
  to 296). During this wait, the worker cannot receive messages.
- A pod worker sends `mem` messages (`wasi.worker.js`, lines 191 to 198).
  The tab node uses them for `limits.memory`.
- A pod worker gives the import module `tabernetes_webgpu` to modules
  (`wasi.worker.js`, lines 210 to 214).
- A module gets a copy of the files of its container (`wasmPreopens`,
  `tabnode_wasi.go`, lines 664 to 671). The root and each directory volume
  are preopened directories. The copy has a limit of 64 MiB. The writes of
  the module stay in the pod worker and end with it.
- The pod worker makes the preopened directories with `PreopenDirectory` of
  `browser_wasi_shim` (`wasi.worker.js`, lines 58 and 176). Each file of a
  read-only volume has the flag `readonly`.

### 4.2 The Go thread and the build

- `wasi.js` keeps compiled modules in a cache. The key is the layer digests
  and the path (`wasi.js`, line 19).
- Each node worker installs its own `wasi.js` (`web/src/node.worker.js`,
  lines 11 and 38). So each tab node has its own cache and its own pod
  workers.
- The task `web` of `mise.toml` bundles each `src/*.worker.js` with esbuild
  in the IIFE format (lines 109 to 112). In this format, `import.meta.url`
  is empty.

### 4.3 The network of a tab node

- The tab node uses the in-process network for TCP. `listenPod` and
  `dialCluster` (`tabnode_dial.go`) bind the pod IP.
- `listenPod` changes `0.0.0.0`, `::`, `127.0.0.1` and `::1` to the pod IP
  (lines 27 to 29). The tab node has no loopback for each pod.
- `dialCluster` always dials TCP. It does not use its `network` argument
  (lines 49 to 60).
- `httpClientFor` gives a cluster client for hosts in the cluster. For other
  hosts, it gives `http.DefaultClient`, which uses `fetch()` of the browser
  (lines 109 to 118).
- `tabnode_net.go` (the kube-proxy and the DNS of the tab node) does not
  forward UDP ports (lines 162 and 163). Until phase 4, CoreDNS on a tab node
  used TCP only. Phase 4 (UD18) adds DNS over UDP on the UDP table (section
  8.7).
- `netPolicy.allowed` examines TCP only (`tabnode_netpol.go`, line 135).
- `dialFromPod` decides NetworkPolicy before the connection exists
  (`tabnode_netpol.go`, lines 201 to 244). `policyListener.Accept` decides
  ingress after `Accept` and then closes the connection (lines 282 to 297).
- A connection that NetworkPolicy denies waits for `synTimeout` (127
  seconds, `tabnode_netpol.go`, line 64) and then fails.
- The strict mode closes open connections that a new policy denies
  (`tabnode_netpol_strict.go`, lines 62 to 79).
- CoreDNS answers with `lookupName` (`tabnode_coredns.go`, line 342).
  `lookupName` calls `chargeDNS` one time for each query. Commit 84da797
  removed a second charge for queries over TCP.

### 4.4 Other nodes

- Node workers connect to the page through MessagePorts
  (`web/src/channel.js`, `web/src/nodes.js`). Docker nodes connect to the
  page through WebRTC.
- A MessagePort has no signal for back pressure. `channel.js` sets
  `bufferedAmount` to 0 (line 10).
- The pod channel between nodes has one ordered channel for each TCP
  connection (`k8s/tabernetes/podlink.go`, lines 7 to 21). The label of the
  channel gives the source node. The first line is `TABP/1 tcp <src> <dst>`.
  The destination node sends `ok` or `refused`.
- The page examines the header of each pod channel that it forwards. A
  Docker node has no informers and does not examine the header again
  (`docs/networking-policy.md`, lines 531 to 533).
- On a Docker node, `node/agent/podlink.go` intercepts TCP to tab pods with
  TPROXY. Its nftables rules are for TCP only (lines 100 and 109).
- The rules of kube-network-policies accept every packet of uid 0 on a
  Docker node. So the agent makes each socket to a pod on a thread with the
  file system uid 65534. `podLinkUID` (line 70) and `socketAs` (lines 419
  to 443) do this. `docs/networking-policy.md` (lines 534 to 536) gives the
  reason.
  `socketAs` makes TCP sockets only.
- runwasi (`containerd-shim-wasmtime` v0.6.1, `node/Dockerfile` line 24)
  runs WebAssembly pods on Docker nodes.
- The NetworkPolicy tests on a Docker node must have nfqueue in a rootless
  node. On the GitHub runner, kube-network-policies runs and denies on the
  node (the step `netpol` of the Docker check, phase 0 of
  `docs/networking-policy.md`). A host kernel without `nft_queue` gives SKIP.
- The host network namespace of a Docker node reaches tab pods since the
  fix of issue #61 (`docs/docker-node-check.md`, "Known limits"). Before,
  the kernel dropped packets on `tabpods1` with a node address as their
  source. The parity table checks it for TCP, not for UDP.
- Without a proxy, a Docker node has no internet. It pulls only from the
  OCI mirror of its node image (`node/agent/imagemirror.go`). This mirror
  has the pause image and the images of the add-ons, for example
  kube-proxy, flannel and CoreDNS.
- The Docker check drives a Docker node from headless Chromium
  (`docs/docker-node-check/`: `check.sh`, `tab.mjs`, `browser.mjs`,
  `manifests.yaml`). Each step writes PASS, FAIL or SKIP. `IMPORT=1`
  imports images such as busybox into the node.

### 4.5 CPU time on a tab node

- `countBusy` (`web/src/clock.js`, line 24) measures the busy time of the
  Go thread.
- `nodeSysModel.sample` (`k8s/tabernetes/tabnode_stats.go`, line 263) takes
  the time that containers got with `ChargeCPU` off this busy time.
- `cpShares` (line 179) divides the time that remains between the control
  plane pods by the bytes of their REST requests.
- `tabnode_images_ingress.go` (lines 1103 to 1106) charges its work to the
  container with `acctFrom(ctx).ChargeCPU(time.Since(start))`.
- A WebAssembly container has the profile `wasmProfile` with 0 CPU
  (`tabnode_acct.go`, line 95). The pod worker runs on its own thread, so
  `countBusy` does not see its time.

## 5 Facts that control the design

The author and three reviewers examined these facts in the sources on
2026-11-13. Section 15 gives the sources.

1. runwasi v0.6.1 gives a command component the complete network of the
   pod. `wasi_builder` (`instance.rs`, lines 415 to 434) calls
   `inherit_network()`, `allow_tcp(true)`, `allow_udp(true)` and
   `allow_ip_name_lookup(true)`.
2. runwasi gives a module no sockets. It runs a module with `build_p1()`
   (`instance.rs`, line 220). In wasmtime 36.0.10, the version of runwasi,
   `sock_accept`, `sock_recv`, `sock_send` and `sock_shutdown` always return
   `Notsock` (`crates/wasi/src/preview1.rs`, lines 2647 to 2693).
3. The CLI of wasmtime gives sockets that listen to modules only with its
   legacy implementation of preview 1 (`-S preview2=n`,
   `crates/cli-flags/src/lib.rs`, lines 592 to 600). For components, the
   CLI fails with the text "components do not support --tcplisten" (line
   364 of `src/common.rs`). runwasi does not use the CLI, so fact 2 is the important
   fact.
4. runwasi serves a proxy component itself (`http_proxy.rs`):
   - It parses `WASMTIME_HTTP_PROXY_SOCKET_ADDR` and binds the complete
     address, with its IP and its port (lines 75 to 98).
   - If the environment does not contain this variable, or if the value does
     not parse, the address is `0.0.0.0:8080`. No error occurs.
   - The value `[::]:8080` parses and gives an IPv6 socket (lines 84 to
     87). Linux then also serves IPv4 on it.
   - runwasi removes `WASMTIME_HTTP_PROXY_SOCKET_ADDR` and
     `WASMTIME_HTTP_BACKLOG` from the environment of the component.
   - Each request gets a new store and a new instance. Requests run at the
     same time, each in a task of its own (lines 165 to 239). Requests on
     one HTTP/1.1 connection run in sequence.
   - The context of a request contains the environment and `REQUEST_ID`, a
     counter that starts at 0. It has no arguments, no preopened
     directories, no stdio and no network.
   - If the instance traps, runwasi gives an error to hyper (lines 214 to
     233). The container continues to run.
   - If the instance sets an error code as its response, runwasi also gives
     an error to hyper (line 216).
   - If `handle` returns normally and sets no response, runwasi calls
     `expect_err` on a result without an error (lines 225 to 228). This
     causes a panic. The release profile of runwasi sets `panic = "abort"`
     (`Cargo.toml`, lines 60 and 61). Phase 0 (item 14) examines the
     published binary.
   - runwasi has no timeout for a request.
   - The linker of a proxy component contains `wasi:http`
     (`instance.rs`, lines 263 to 265).
5. runwasi finds the world of a component from its exports (`instance.rs`,
   lines 32 to 51). The first export with the name prefix
   `wasi:http/incoming-handler` sets the proxy world. The first export with
   the prefix `wasi:cli/run` sets the command world. For other components,
   runwasi calls the function that the entrypoint names (lines 292 to 307).
   The linker of a command component contains no `wasi:http` (lines 402 to
   413).
6. The default context of wasmtime 36.0.10 has `tcp: true`, `udp: true` and
   `ip_name_lookup: false` (`crates/wasi/src/sockets/mod.rs`, lines 42 to
   50). `SocketAddrCheck` denies all addresses (lines 122 to 126). For each
   function of `wasi:sockets` in a proxy component, the tab node must have
   the same result. Phase 0 records these results.
7. Go cannot compile a component with sockets. Go 1.27.3 (the version in
   `mise.toml`) and the `master` branch have the port `wasip1` only
   (`src/internal/syslist/syslist.go`). The preview 1 adapter can wrap a
   module into a component, but this component gets no `wasi:sockets`. Rust
   (`wasm32-wasip2`) and TinyGo (target `wasip2`) can compile components.
8. jco 1.42.0 has an export for the browser,
   `@bytecodealliance/jco/component`, with the function `generate`. The
   option for JSPI is `asyncMode: {tag: "jspi", val: {imports, exports}}`.
   The list of jco itself (`dist/common.js`, lines 9 to 19) contains:
   - imports: `wasi:io/poll#poll`, `pollable.block`,
     `input-stream.blocking-read`, `input-stream.blocking-skip`,
     `output-stream.blocking-flush`, `output-stream.blocking-write-and-flush`,
     `output-stream.blocking-write-zeroes-and-flush` and
     `output-stream.blocking-splice`;
   - exports: `wasi:cli/run#run` and `wasi:http/incoming-handler#handle`.

   Only a function in `asyncMode.val.imports` can suspend. The option for
   the browser is `instantiation: {tag: "async"}`
   (`js-component-bindgen-component-instantiation.d.ts`, lines 33 to 36).
9. The browser shim of jco (`@bytecodealliance/preview2-shim` 0.31.1):
   - All functions of `dist/browser/sockets.js` throw `not-supported`. The
     file also exports `InMemoryTcpSockets` and `InMemoryUdpSockets`.
   - The class `WASIShim` (`dist/common/instantiation.js`) is the point for
     extensions. Its comment marks it "(EXPERIMENTAL)" (line 3).
   - `WASIShim` takes `environment`, `arguments`, `initialCwd`, `stdin`,
     `stdout` and `stderr`, and calls `createCli` itself (lines 110 to 126).
   - It takes a complete `sockets` object, or `tcpSockets` and `udpSockets`
     (lines 160 to 181). It has no option for `ip-name-lookup` alone.
   - It takes a complete `http` object (line 182).
   - It takes `filesystem`, or `browserFilesystem` with an adapter and
     preopens (lines 128 to 156). `createCli` gives no files.
   - `dist/browser/io.js` exports `pollableCreate`, `inputStreamCreate` and
     `outputStreamCreate`.
   - `poll` with a ready pollable continues after `setTimeout(0)`
     (`dist/browser/io.js`, lines 331 to 343).
   - The shim removes the factories of its HTTP resources after it loads
     (`dist/browser/http.js`, lines 573 to 575, 627 to 629, 708 to 710 and
     830). Other code cannot make these resources.
   - The shim reads `clone()`, `headers.entries()`, `body`, `method`, `url`
     and `arrayBuffer()` of a request (lines 612 to 621). It makes the
     response with `new Response(body, {status, headers})` (lines 661 to
     672). It keeps the complete response body without a limit (lines 250
     to 270).
   - `method()` gives `{tag: method.toLowerCase()}` (line 581). A method
     that is not standard then gives a variant that is not correct.
   - For a response with an error code, the shim sends status code 500 with
     the text "WASI HTTP handler error" (line 691).
   - `wasi:http/outgoing-handler` calls `globalThis.fetch` (line 800). The
     shim changes each failure of `fetch` to `internal-error`, or to
     `connection-timeout` for an `AbortError` (`mapFetchError`, lines 739
     to 744). It stops a `fetch` after its default of 600 seconds or when
     the component discards the future.
   - `cli.js` (lines 13 to 25) gives only the exit codes 0 and 1. Other
     exit codes need the unstable function `exit-with-code`.
10. The transpiler is in `@bytecodealliance/jco-transpile` 0.24.0, a
    dependency of jco. The browser path uses `dist/component.js`, the
    `-instantiation.js` file (558,290 bytes) and four core modules in
    `vendor/`. The largest core module has a size of 5,669,325 bytes
    (1,935,646 bytes with `gzip -9`). The code loads the core modules from
    `new URL('../vendor/…', import.meta.url)`. A parser for components
    (wasm-tools) is one more core module of 2.4 MB.
11. The in-process network of Go has these properties for UDP (`net_fake.go`
    of Go 1.27.3, the same as `master`; tests with Go 1.24.7):
    - The key of a socket is the address family and `ip:port`, without the
      protocol. TCP and UDP cannot use the same port on the same IP.
    - The receive queue of a socket has 65,535 bytes. In a test, 47 of 100
      datagrams of 1,400 bytes arrived. The other sends failed with
      `ENOBUFS`. `SetReadBuffer` can change the size of the queue.
    - `WriteTo` to an address without a socket gives no error. `Write` on a
      connected socket gives `ECONNRESET`.
    - `WriteTo` puts the datagram into the queue of the receiver. No
      NetworkPolicy and no Service translation occur.
    - A socket on a wildcard address receives nothing.
    - Ephemeral ports start at 1, for all IPs together. This is also true
      for TCP.
    - A socket can send a datagram of 65,535 bytes. This is more than the
      IPv4 limit of 65,507 bytes.
    - The boundaries of datagrams and the source address do not change.
12. `wasi:sockets` 0.2 (`tcp.wit`):
    - A socket cannot use IPv4-mapped IPv6 addresses (lines 61 and 103:
      `invalid-argument`). An IPv6 socket cannot connect to IPv4 peers.
    - A remote address of the wrong family gives `invalid-argument` (line
      101).
    - A second bind to an address gives `address-in-use` (line 64). An
      address that the network cannot bind gives `address-not-bindable`
      (line 65).
    - `set-listen-backlog-size` with the value 0 gives `invalid-argument`
      (line 247).
13. pion/sctp is the SCTP of the node agent. Its maximum message size is
    65,536 bytes if the configuration does not set a different size
    (`association.go`, line 84).
14. JSPI is in Chrome and Edge 137, Firefox 153 and Safari 27. The dataset
    `web-features` 3.46.0 gives the value "Baseline newly available" since
    2026-09-14.
15. kube-network-policies v1.1.3 (the version in `mise.toml`) examines
    ICMP. `ParsePacket` gives no protocol and port 0 for ICMP
    (`pkg/network/packet.go`, lines 160 to 162). The engine examines a
    connection again after a policy changes
    (`pkg/dataplane/controller.go`, lines 265 to 272). It does not examine
    ICMP flows again (lines 448 to 453).
16. Linux has these defaults:
    - `nf_conntrack_udp_timeout` is 30 seconds.
    - `nf_conntrack_udp_timeout_stream` is 120 seconds.
    - A flow gets the timeout of 120 seconds only if it has answers. It must
      also be active 2 seconds after its first datagram
      (`nf_conntrack_udp_packet` in `net/netfilter/nf_conntrack_proto_udp.c`).
    - `ip_local_port_range` is 32768 to 60999.
17. In the iptables mode of kube-proxy, a ClusterIP without endpoints
    rejects a datagram with ICMP "port unreachable". A connected socket then
    gets `ECONNREFUSED`.
18. `@wasmer/sdk` 0.19.1 runs WASIX programs. It must have cross-origin
    isolation. Its network is a WISP connection to a server, HTTP to
    listeners through its own service worker, and TCP between its sandboxes.
    Its type definitions export no interface for a different network.
19. In a worker of Chrome 153, a browser `Request` and `Response` change the
    data:
    - `new Request` with 17 headers kept only `authorization`,
      `content-type` and one custom header. It removed, for example, `Host`,
      `Cookie`, `Origin`, `Referer`, `User-Agent` and `Accept-Encoding`.
    - `new Request` throws for `TRACE`, `CONNECT`, a GET with a body and a
      URL with credentials.
    - `new Response` removes `Set-Cookie`. It throws `RangeError` for a
      status code outside 200 to 599. It throws `TypeError` for 204 or 304
      with a body.
20. wasmtime 36.0.10 `crates/wasi-http/src/types.rs`:
    - It removes 9 headers from a request that arrives (lines 324 to 334 and
      588): `connection`, `keep-alive`, `proxy-authenticate`,
      `proxy-authorization`, `proxy-connection`, `transfer-encoding`,
      `upgrade`, `host` and `http2-settings`.
    - For a client request, a name that does not resolve gives `DNS-error`.
      The connect timeout of 600 seconds gives `connection-timeout`. Each
      other connect error gives `connection-refused` (lines 402 to 419).
21. In a worker of Chrome 153, 200 chained calls of `setTimeout(0)` took
    807 ms, because of a minimum of 4 ms. A message on a `MessageChannel`
    has no such minimum.
22. In Chrome 153, a worker from a `data:` URL has an opaque origin.
    IndexedDB and `caches` throw `SecurityError` in it. It has JSPI, and it
    can `import()` a `Blob` URL that it makes.

## 6 Decisions

1. WebAssembly pods get sockets through WASI preview 2 only. Facts 1 and 2
   show that only components have sockets on a Docker node. Modules stay
   without sockets.
2. Each Go thread has one transpile worker and one cache of results. The
   key of the cache contains the layer digests, the path, the version of
   jco, the entrypoint and the lists of `asyncMode`.
3. The pod worker runs the output of jco in JSPI mode, with `WASIShim`
   (fact 9). The pod worker gives these objects to `WASIShim`:
   - a complete `sockets` object, with `ip-name-lookup`;
   - `environment`, `arguments`, `stdin`, `stdout` and `stderr`;
   - a `browserFilesystem` adapter over the copy of the files of section
     4.1 (section 8.10);
   - a complete `http` object: the `wasi:http` of Tabernetes (decision 4);
   - `clocks` with timers for each instance (section 8.6).

   The shim gives the other interfaces.
4. A browser `Request` or `Response` object must not hold the data of a
   request, a response or a client request. Fact 19 shows the data that it
   removes. The HTTP path is a `wasi:http` of Tabernetes, through the option
   `http` of `WASIShim`. Phase 0 (item 12) selected it (section 9.2).
   Request bodies and response bodies are complete blocks, with a maximum
   of 16 MiB.
5. The Go side has every socket. TCP sockets use the in-process network
   through `listenPod` and `dialCluster`. UDP sockets use the UDP table,
   because the in-process network cannot keep TCP and UDP on one port
   (fact 11).
6. A socket that binds to `127.0.0.1` listens on the pod IP. The loopback
   table (section 8.11) records it. Each path that dials such a socket
   examines the loopback table before it connects. So a client from outside
   the pod gets `connection-refused`, as on a Linux node.
7. The tab node serves proxy components the same as runwasi (fact 4). Each
   request gets a new instance. Requests run at the same time, with the same
   context as on runwasi.
8. Client requests of proxy components use the cluster client of
   `tabnode_dial.go`. Client requests to hosts outside the cluster fail,
   because the internet is out of scope. The error codes are those of
   wasmtime (fact 20). Command components get no `wasi:http`, the same as
   on runwasi (fact 5).
9. The UDP table is for all pods of a tab node. CoreDNS, `nslookup` and
   `nc -u` of the tab node use it.
10. The page examines the source of each datagram between nodes, the same
    as for TCP. Docker nodes do not examine the source again.
11. The tab node does not get IP packets. The ICMP echo reply is a function
    of the tab node. The NetworkPolicy engine examines each echo request.
12. For a failure, the tab node gives the same pod status as runwasi.
    Phase 0 records the status on runwasi for each failure of section 7.1.
13. The pod worker of a component runs in a worker with an opaque origin,
    from a `data:` URL (fact 22). Phase 0 examined it in Chrome only
    (item 16). If it fails in Firefox or Safari, the pod worker runs from a
    `Blob` URL on the origin of the page.
14. The Go side examines each message from a pod worker before it does the
    step of the message. The generated JavaScript runs next to the message
    port, so it can send each message (section 7.12).
15. The Go side charges the CPU time of its socket work to the container
    with `ChargeCPU` (section 4.5). Without this, `kubectl top` shows this
    time as CPU of the control plane pods.
16. A test with NetworkPolicy on a Docker node is a deferred test. A phase
    can end without its deferred tests. Phase 5 cannot end before all
    deferred tests give correct results.

## 7 Requirements

Each table has a column "Note" for the reason or for an example. A note is
not a requirement.

### 7.1 Components

| ID | Requirement | Note |
| --- | --- | --- |
| CO1 | The tab node must run a command component in a pod worker. | |
| CO2 | The tab node must find the world of a component in the same sequence as runwasi. | Fact 5. |
| CO3 | For a component without the two exports, the tab node must call the function that the entrypoint names. | runwasi does this (fact 5). The pod worker puts this function into `asyncMode.val.exports`. |
| CO4 | If this function is not in the exports, the pod must get the status that runwasi gives. | Phase 0, item 7. |
| CO5 | The arguments, the environment, stdin, stdout and stderr of a command component must agree with those of a module. | `WASIShim` gives them through `createCli` (fact 9). Section 7.10 gives the files. |
| CO6 | The memory of each instance must be part of the memory that `limits.memory` controls. | |
| CO7 | When the pod worker discards an instance, the counted memory must decrease by the memory of this instance. | The browser frees the memory later, at garbage collection. |
| CO8 | The transpile worker must transpile a component one time for each key of the cache. | Decision 2. Other pods and restarts use the result in the cache. |
| CO9 | The transpiler must not run on a Go thread. | A transpiler on the Go thread stops all other work of the tab node. |
| CO10 | If the browser has no JSPI, a component pod must get `CreateContainerError` with a text that gives the cause. | Fact 14: old browsers only. |
| CO11 | If a component has an import that the tab node does not give, the pod must get the status that runwasi gives. | Examples: WASI 0.3, `wasi:keyvalue`, a function of a newer `wasi:*@0.2.x` version. On runwasi, the container exits with status 137 (section 9.2). |
| CO12 | The status text must give the name of the import. | |
| CO13 | A module must run with no change. A module gets no socket functions. | |
| CO14 | The generated JavaScript of a component must run only in a pod worker. | Not on a Go thread and not in the page. |
| CO15 | The transpile worker must examine all names of imports and exports in the result of `generate`. It must do this before the result goes to the Go side. | A parser before `generate` is 2.4 MB more (fact 10). |
| CO16 | A name with characters that are not in the WIT syntax must fail with `CreateContainerError`. | Section 8.2. |
| CO17 | The pod worker must count the calls in sequence that do not wait and give no data. After 1,000 such calls, it must suspend the next call for one task of the event loop. | Section 8.5 gives the calls. Without this pause, a component that polls never receives messages. |
| CO18 | A command component must exit with the exit code 0 or 1, as on runwasi. A component with an import of `exit-with-code` must get the status of CO11. | runwasi does not link `exit-with-code` (section 9.2, item 13). The shim has it (fact 9), so the pod worker must not give it. |
| CO19 | The pod worker must continue a suspended call with a message on a `MessageChannel`, not with `setTimeout`. | Fact 21. |

### 7.2 Proxy components

| ID | Requirement | Note |
| --- | --- | --- |
| PX1 | The tab node must serve a proxy component on the address of `WASMTIME_HTTP_PROXY_SOCKET_ADDR`. | Fact 4. |
| PX2 | If the environment does not contain this variable, the address must be `0.0.0.0:8080`. | |
| PX3 | If the value does not parse, the address must be `0.0.0.0:8080`, without an error. | runwasi does the same. |
| PX4 | The IPs `0.0.0.0` and `::` must listen on the pod IP. | Linux serves IPv4 on `[::]` (fact 4). |
| PX5 | The IP `127.0.0.1` must listen on the pod IP and accept only connections from the pod IP. | Decision 6. |
| PX6 | The tab node must remove `WASMTIME_HTTP_PROXY_SOCKET_ADDR` and `WASMTIME_HTTP_BACKLOG` from the environment of the component. | |
| PX7 | Each request must get a new instance of the component. | |
| PX8 | Requests must run at the same time. | The instances use one thread. Section 11. |
| PX9 | One container must have a maximum of 16 instances at the same time. | runwasi has no maximum. Section 11. |
| PX10 | When 16 instances run, more requests must wait in a queue. | |
| PX11 | The environment of an instance must contain `REQUEST_ID`. | |
| PX12 | The first request of a container must get the `REQUEST_ID` 0. Each request after it must get the next number. | |
| PX13 | An instance must get no arguments, no preopened directories and an empty stdin. | |
| PX14 | The tab node must discard stdout and stderr of an instance. | runwasi gives no stdio. |
| PX15 | Each function of `wasi:sockets` in an instance must give the same result as on runwasi. | Fact 6. Phase 0, item 7. |
| PX16 | The response must go to the client with its status code, all its headers and its body. | `Set-Cookie` is an example (fact 19). |
| PX17 | If the response has no `Content-Type`, the tab node must not add one. | `net/http` of Go adds one if the code does not prevent it. |
| PX18 | A request body or a response body of more than 16 MiB must fail. | Decision 4. |
| PX19 | For a request body of more than 16 MiB, the client must get the status code 413. | |
| PX20 | For a response body of more than 16 MiB, the client must get the status code 500. | The `wasi:http` of Tabernetes fails the write at the limit (section 9.2, item 12). |
| PX21 | If an instance traps, the client must get the same result as on runwasi. | Section 9.2: the client gets no response, and the connection closes. |
| PX22 | After an instance traps, the container must continue to run. | Fact 4. |
| PX23 | The tab node must not set a timeout for a request. | runwasi has no timeout. |
| PX24 | If the client closes its connection, the pod worker must discard the instance of this request. It must also cancel the timers, the client requests and the pollables of this instance. | Section 8.6 gives the method. Section 9.2, item 15. |
| PX25 | The pod worker must discard an instance after `handle` returns and after the response body is complete. | |
| PX26 | If `handle` returns and sets no response, the client, the container state and the restart count must be the same as on runwasi. | Section 9.2: the client gets no response, and the container exits with status 139. |
| PX27 | If the instance sets an error code as its response, the client must get the same result as on runwasi. | Section 9.2: the client gets no response. |
| PX28 | The component must get all headers of the request, except the 9 headers of fact 20. | `Cookie`, `User-Agent` and `Origin` are examples. |
| PX29 | The component must get each method and each request body. | Examples: a method that is not standard, `TRACE`, a GET with a body (fact 19). |
| PX30 | The tab node must send each status code that runwasi sends. | Examples: 204, 304, a status code outside 200 to 599. |
| PX31 | For the same response, the client must get the same header names as from runwasi. | Examples: `Date`, `Content-Length` or `Transfer-Encoding: chunked`, a client with HTTP/1.0. |
| PX32 | With port 0 in the address, the tab node must listen on an ephemeral port from 32768 to 60999. | |
| PX33 | With an IP that the pod cannot bind, the container must get the same result as on runwasi. | Phase 0, item 7. |
| PX34 | If the browser cannot make the memory of a new instance, the request must wait in the queue of PX10. It must not fail. | All pod workers of a tab share a limit of approximately 125 Wasm memories (section 9.2, item 15). |

### 7.3 Client requests

| ID | Requirement | Note |
| --- | --- | --- |
| CR1 | A client request of a proxy component must use the cluster client of `tabnode_dial.go`. | Service names, ClusterIPs and NetworkPolicy then have the same results as for other pods. |
| CR2 | A client request to a hostname outside the cluster must fail with the error code `DNS-error`. | wasmtime gives this code for a name that does not resolve (fact 20). Decision 8. |
| CR3 | The cluster client must not follow redirects. | wasmtime gives a redirect to the component. |
| CR4 | The cluster client must not add headers other than `Host`. | wasmtime adds `Host`. Other examples: `User-Agent`, `Accept-Encoding`. |
| CR5 | The cluster client must not decompress the body. | |
| CR6 | A command component with an import of `wasi:http` must get the status that runwasi gives. | Fact 5. Phase 0, item 7. |
| CR7 | A client request to an IP outside the cluster must fail with `connection-refused`. | wasmtime gives this code for a connect error that is not a timeout (fact 20). |
| CR8 | A client request that NetworkPolicy denies must fail after the same time and with the same error code as on a Docker node. | Phase 0, item 17: `connection-refused` after 134 seconds. |
| CR9 | The pod worker must give the error code of the Go side to the component without a change. | The shim changes each failure of `fetch` (fact 9). The `wasi:http` of Tabernetes does not use `fetch`. |
| CR10 | If the component discards a client request, the pod worker must send `fetch-cancel`. The Go side must then close the connection. | |
| CR11 | A client request must fail with `connection-timeout` if the connection does not occur in 600 seconds. | The default of wasmtime (fact 20). |

### 7.4 TCP

| ID | Requirement | Note |
| --- | --- | --- |
| TC1 | When an IPv4 TCP socket binds to the pod IP or to `0.0.0.0`, it must listen and accept on the pod IP. | |
| TC2 | When a TCP socket binds to `127.0.0.1`, it must listen on the pod IP. | Decision 6. |
| TC3 | This socket must accept only connections from the pod IP. | |
| TC4 | Other connections to this socket must fail with `connection-refused` when the client dials. | A Linux node gives this result. An examination after `Accept` gives a connection that then closes. Section 8.11. |
| TC5 | After a socket binds to `127.0.0.1`, `local-address` must give `127.0.0.1`. | |
| TC6 | An IPv6 socket must be able to bind to `::`. | |
| TC7 | An IPv6 socket must not listen in the in-process network. | Fact 12. `listenPod` changes `::` to the pod IP, so the Go side must not call it for IPv6. |
| TC8 | A socket that connects must use `dialCluster`. | |
| TC9 | A socket that connects before it binds must get an ephemeral port from 32768 to 60999. | Fact 11: the in-process network starts at 1. Section 8.3.2 gives the table of ports. |
| TC10 | A connection that NetworkPolicy denies must fail with `timeout`. | The wait is 127 seconds (section 4.3). |
| TC11 | A connection to a port without a listener must fail with `connection-refused`. | |
| TC12 | Each connection must have a credit of 256 KiB in each direction. | Section 8.4. |
| TC13 | `shutdown` must close the receive direction, the send direction or the two directions, as the component asks. | |
| TC14 | When a container stops, the Go side must close all sockets of the container. | |
| TC15 | A kubelet probe, the Service proxy and the pod channel must get `connection-refused` from a socket of TC2. | Their source is not the pod IP. Section 8.11. |
| TC16 | `kubectl port-forward` must reach a socket of TC2. | On a Linux node, port-forward connects in the network namespace of the pod. |
| TC17 | For a connection from the same pod to `127.0.0.1`, the two sockets must show `127.0.0.1` as their local address and as their remote address. | |
| TC18 | A second bind to the same IP, port and protocol must fail with `address-in-use`. | Fact 12. |
| TC19 | A bind to an IP other than the pod IP, `0.0.0.0` or `127.0.0.1` must fail with `address-not-bindable`. | Fact 12. |
| TC20 | An IPv6 socket that connects to an IPv4 address must fail with `invalid-argument`. | Fact 12. |
| TC21 | `set-listen-backlog-size` with the value 0 must fail with `invalid-argument`. | Fact 12. |
| TC22 | Each socket option must keep its value and give it back. It must have no other effect on a tab node. | Examples: keep-alive, buffer sizes, hop limit. Section 11. |

### 7.5 UDP on a tab node

| ID | Requirement | Note |
| --- | --- | --- |
| UD1 | The key of the UDP table must contain the protocol, the IP and the port. | TCP and UDP can then use the same port on the same IP. |
| UD2 | When a UDP socket binds to the pod IP or to `0.0.0.0`, it must receive on the pod IP. | |
| UD3 | A socket that binds to port 0, or that sends before it binds, must get an ephemeral port from 32768 to 60999. | Fact 16. |
| UD4 | Each IP must have its own range of ephemeral ports. The first ephemeral port of an IP must be 32768. | |
| UD5 | Each UDP socket must have a receive queue of 256 KiB. | Section 8.4. |
| UD6 | If the queue of a socket has no space, the tab node must drop the datagram. | The sender gets no error, as on Linux. |
| UD7 | Each datagram must go through the Service translation and the flow table of section 8.8 before it arrives. | |
| UD8 | The tab node must drop a datagram to a pod IP and a port without a socket on the same tab node. | |
| UD9 | After such a datagram, a connected socket must get `connection-refused` on its next receive or send. | Linux gives this result after ICMP "port unreachable". |
| UD10 | The tab node must drop a datagram to a ClusterIP without endpoints. | Fact 17. |
| UD11 | After such a datagram, a connected socket must get `connection-refused` on its next receive or send. | |
| UD12 | The tab node must drop a datagram to a ClusterIP and a port that no Service has. The sender must get no error. | No rule of kube-proxy matches it. |
| UD13 | A pod must be able to send a datagram to a Service that has this pod as its endpoint. | The datagram goes back to its source pod. |
| UD14 | A datagram of more than 65,507 bytes must fail with `datagram-too-large`. | 65,507 bytes is the IPv4 limit. The in-process network accepts 65,535 bytes (fact 11). `send` does not wait, so the pod worker gives the error code. The UDP table also refuses such a datagram (section 8.3.3, rule 5). |
| UD15 | The boundaries and the source address of a datagram must not change. | |
| UD16 | `tabnode_net.go` must forward UDP for Services with `protocol: UDP`. | |
| UD17 | One ClusterIP must be able to have the same port for TCP and for UDP. | Example: the Service `kube-dns`. |
| UD18 | CoreDNS on a tab node must give answers over UDP and over TCP on port 53. | |
| UD19 | `nslookup` and `nc -u` of a tab node must use the UDP table. | Phase 5: `nslookup` uses UDP for the default server with a ready endpoint of `kube-dns` on any node (section 8.7). |
| UD20 | A UDP socket that binds to `127.0.0.1` must receive only datagrams from the pod IP. | Decision 6. |
| UD21 | The tab node must drop other datagrams to this socket. UD9 then applies. | A Linux node gives ICMP "port unreachable". |
| UD22 | An answer of CoreDNS over UDP that is larger than the query allows must have the TC bit. | 512 bytes without EDNS0. The client then asks again over TCP. |

### 7.6 UDP flows

| ID | Requirement | Note |
| --- | --- | --- |
| FL1 | The key of a flow must contain the tuple before the Service translation and the tuple after it. | |
| FL2 | A flow without answers must close after 30 seconds without a datagram. | Fact 16. |
| FL3 | A flow that has answers and is active 2 seconds after its first datagram must close after 120 seconds without a datagram. | Fact 16. |
| FL4 | Other flows with answers must close after 30 seconds without a datagram. | Example: one DNS query and its answer. |
| FL5 | When the EndpointSlices of a Service no longer contain an endpoint, the tab node must remove all flows to this endpoint. | kube-proxy removes these conntrack entries. |
| FL6 | NetworkPolicy must examine the first datagram of a flow. | |
| FL7 | The next datagrams of an open flow, in the two directions, must not get a new examination. | As conntrack on a Linux node. |
| FL8 | After a NetworkPolicy change, the strict mode must examine all open flows again, with its delay. | Fact 15. |
| FL9 | The strict mode must remove the flows that the policy denies now. | |
| FL10 | `sessionAffinity: ClientIP` must have the same results for UDP as for TCP. | |
| FL11 | `internalTrafficPolicy: Local` must have the same results for UDP as for TCP. | |
| FL12 | A datagram that NetworkPolicy denies must not make a flow. | Else a later policy that allows it has no effect for 30 seconds. |
| FL13 | When a pod stops, the tab node must remove all flows of its pod IP. | A new pod can get the same pod IP and the same first port 32768 (UD4). |

### 7.7 Name lookup

| ID | Requirement | Note |
| --- | --- | --- |
| NL1 | `ip-name-lookup` must find names with the search path of the pod. | |
| NL2 | `ip-name-lookup` must use the same resolver as `nslookup` in a pod of the tab node. | Before the resolver, the Go side uses the names of `/etc/hosts` of the pod, as runwasi does (section 8.3.2). |
| NL3 | A name outside the cluster must fail with `name-unresolvable`. | A Docker node finds such names. Section 11. |

### 7.8 UDP between nodes

| ID | Requirement | Note |
| --- | --- | --- |
| ND1 | The test images of each phase must have the same results on a tab node, on a node worker and on a Docker node. | Section 11 lists the differences that stay. |
| ND2 | Between the page and a node worker, UDP must use one channel `udp` for each node worker, on the MessagePort of `web/src/channel.js`. | |
| ND3 | Between the page and a Docker node, UDP must use one WebRTC data channel `udp` for each node, with `ordered: false` and `maxRetransmits: 0`. | Phase 0, item 10. |
| ND4 | Each message on a `udp` channel must start with a header of 14 bytes. | Section 8.9. |
| ND5 | The largest message must not be more than 65,536 bytes. | 14 + 65,507 = 65,521 bytes. Fact 13. |
| ND6 | The source node must examine the egress policy of the source pod. | |
| ND7 | For each datagram from a node, the page must make sure that the source IP belongs to that node. | The node IP or the pod CIDR of the node. The page knows the node from the channel. |
| ND8 | The page must drop a datagram with a source IP that does not belong to the node. | |
| ND9 | A tab node that is the destination node must examine the ingress policy of the destination pod. | |
| ND10 | On a Docker node, the nftables rules of kube-network-policies must examine the ingress policy. | |
| ND11 | If the node worker did not acknowledge more than 1 MiB of datagrams, the page must drop the next datagram to it. | A MessagePort has no `bufferedAmount` (section 4.4). ND20 gives the acknowledgement. |
| ND12 | The page and the node agent must drop a datagram on a WebRTC `udp` channel when `bufferedAmount` is more than 1 MiB. | |
| ND13 | The node agent must intercept UDP from Docker pods to tab pods with an nftables `tproxy` rule for UDP and an `IP_TRANSPARENT` socket. | |
| ND14 | The node agent must find the original destination of each datagram with `IP_RECVORIGDSTADDR`. | |
| ND15 | The node agent must send answers to a Docker pod from a socket with the original destination as its address. | The answer then has the tab pod IP as its source. |
| ND16 | The node agent must send a datagram from a tab pod to a Docker pod through an `IP_TRANSPARENT` socket. This socket must have the IP and the port of the tab pod. | |
| ND17 | A thread with the file system uid 65534 must make this socket. | Section 4.4. Without it, kube-network-policies does not examine the datagram. |
| ND18 | The node agent must forward the answers of the Docker pod back to the page on the same `udp` channel. | |
| ND19 | The node agent must keep flows with the timeouts of FL2 to FL4. | |
| ND20 | A node worker must send a `credit` message on the `udp` channel for the bytes of the datagrams that it took. | Section 8.9. |

### 7.9 ICMP echo

| ID | Requirement | Note |
| --- | --- | --- |
| IC1 | The `ping` built-in command must get an echo reply from a pod IP on the same tab node. NetworkPolicy must allow the echo request. | IC4 and IC5 give the examination. |
| IC2 | The `ping` built-in command must get an echo reply from the node IP of the tab node. | |
| IC3 | For an IP on another node, `ping` must give no echo reply and must show that ICMP between nodes is not available. | Out of scope. The text is `ping: <ip> is on node <name>: ICMP between nodes is not available`. `ping` then exits with 1 at once and sends no echo request. An IP is on another node if it is the node IP of that node or is in its pod CIDR (`nodeOf`, `nodeOwns`). |
| IC4 | The tab node must examine each echo request with the engine of kube-network-policies, with no protocol and with port 0. | Fact 15. |
| IC5 | The tab node must examine the egress policy of the source and the ingress policy of the destination. | |
| IC6 | A ClusterIP must give no echo reply. | The iptables mode of kube-proxy has the same result. The Docker nodes use it. |
| IC7 | `README.md` must show that a policy rule with `ports` does not match ICMP. | |
| IC8 | `README.md` must show that a tab node examines each echo request, but a Docker node examines only the first one. | Fact 15. |

### 7.10 Files of components

| ID | Requirement | Note |
| --- | --- | --- |
| FS1 | A command component must get the same preopened directories as a module of the same container. | The copy of section 4.1. |
| FS2 | A file of a read-only volume must be read-only for a component. | |
| FS3 | The writes of a component must stay in the pod worker and end with it, as for a module. | |
| FS4 | A copy of more than 64 MiB must fail with the same text as for a module. | `wasmSnapshotLimit`. |

### 7.11 CPU time

| ID | Requirement | Note |
| --- | --- | --- |
| AC1 | The Go side must charge the CPU time of its work for a pod to the container with `acctFrom(ctx).ChargeCPU`. | The work: Service translation, the UDP table, flows, the steps of the proxy server, the messages of the pod worker. Section 4.5. |
| AC2 | The pod worker can send a `cpu` message with the busy time of its instances. If it does, the tab node must charge this time to the container. | `wasmProfile` has 0 CPU (section 4.5). The `cpu` message is next to the `mem` message. |
| AC3 | An answer of CoreDNS over UDP must call `lookupName` only. It must not call `chargeDNS` a second time. | Commit 84da797 (section 4.3). |

### 7.12 Messages of the pod worker

| ID | Requirement | Note |
| --- | --- | --- |
| MS1 | The Go side must examine each message from a pod worker before it does the step of the message. | Decision 14. |
| MS2 | Each socket ID in a message must belong to the container of the pod worker. | |
| MS3 | The IP of a `bind` must obey TC19. | The answer is `bound` with `address-not-bindable`. The Go side does not drop this message (section 8.3.2). |
| MS4 | Sizes and credits in a message must not be more than the limits of section 8.4. | |
| MS5 | The URL of each `fetch` must obey CR1, CR2 and CR7. | |
| MS6 | If a message fails the examination, the Go side must drop the message and close the socket or the request of the message. | |

## 8 Design

### 8.1 Parts of one tab node

```text
+------------------+         +-----------------------------------------+
| transpile worker |  result | Go thread of the tab node               |
| jco-transpile    |<------->| wasi.js: cache of transpile results     |
| generate()       |         | tabnode_wasi.go: sockets, proxy server  |
+------------------+         | tabnode_udp.go: UDP table               |
                             | tabnode_net.go: Services, flows, policy |
                             +-----------------------------------------+
                                   ^ messages of section 8.3
                                   v
                             +-----------------------------------------+
                             | pod worker (one for each container)     |
                             | output of jco, in JSPI mode             |
                             | WASIShim with Tabernetes sockets, CLI   |
                             | and files; the HTTP path                |
                             +-----------------------------------------+
```

The page and each node worker have these parts. The pod worker opens no
network connections. It only moves bytes and events between the component
and the Go side.

### 8.2 Transpiler

The Go side does these steps for a component layer:

1. Make the key of decision 2.
2. Find the key in the cache of `wasi.js`.
3. If the cache does not contain the key, send the bytes to the transpile
   worker.
4. Compile the core modules of the result with `WebAssembly.compile`.
5. Keep the JavaScript and the compiled core modules in the cache.
6. Send the JavaScript and the core modules to the pod worker.

The transpile worker does these steps:

1. Transpile with `instantiation: {tag: "async"}` and the lists of section
   8.5.
2. Read the names of all imports and exports in the result of `generate`.
3. Make sure that each name obeys the WIT syntax (CO15, CO16).
4. If a name does not obey it, discard the result and send an error.

The mode `instantiation: {tag: "async"}` gives a function that takes all
imports as an object. The generated JavaScript then has no bare module
names, which a `Blob` URL cannot find. Phase 0 (item 3) makes sure of this.

The Go thread starts its transpile worker for the first component. The
transpile worker then loads the transpiler. A Go thread without components
does not load it.

The task `web` of `mise.toml` must bundle the transpile worker in the ESM
format, with `--external:node:*`, and start it as a module worker. The task
must copy the four core modules of `jco-transpile` to `../vendor/`, relative
to the bundle (fact 10). The server must send them with
`Content-Type: application/wasm` for `WebAssembly.compileStreaming`.
The bundle is `transpile/transpile.worker.js` next to `tabernetes.js`, so the
core modules are in `vendor/` next to `transpile/`. The page and the site
keep the two directories in the same place.

`wasi.js` gives a component result only to a caller that sets
`components: true` in `load`. Other callers get an "unsupported" text after
the transpiler run. So pods with components get `CreateContainerError` until
the pod worker can run components. The function of an entrypoint
(`/file.wasm#go`) goes into the lists of `asyncMode` only if it is a WIT
label.

The pod worker of a component starts from a `data:` URL (decision 13). It
loads the generated JavaScript from a `Blob` URL that it makes.

A worker from a `data:` URL cannot load other files of the page. So the task
`web` bundles `web/src/component.worker.js` with `WASIShim` and
`wasi_messages.js` into one script, as each `*.worker.js`. The pod worker of
modules (`wasi.worker.js`) stays a different script. `wasi.js` gets the text
of `component.worker.js` one time. It starts each pod worker of a component
from `data:text/javascript,` and this text. If the worker sends an `error`
event before its first message `ready`, `wasi.js` starts it again from a
`Blob` URL with the same text. The next pod workers of the page or of the
node worker then also start from this `Blob` URL. The generated JavaScript
never goes into these URLs. It goes to the pod worker in the message
`start`.

jco gives the names of imports without a version, for example
`wasi:cli/exit`, if the component imports one version of the interface. The
version is then only in the generated JavaScript. The pod worker makes the
import object with the same names: `getImportObject()` of `WASIShim` for a
name without a version, `getImportObject({asVersion})` for a name with a
version.

The lists of jco are not sufficient for CO2, CO11 and CO12:

- jco sorts the exports by name. So the sequence of the exports of the
  component is not in the list.
- jco adds an alias in camelCase for each interface that the component
  exports, for example `run` and `incomingHandler`. These aliases do not
  obey the WIT syntax. The check of CO15 accepts an alias only if the list
  also contains the interface of the alias.
- jco puts two versions of one interface under one name. For example,
  `wasi-test-wasi03` imports `wasi:clocks/monotonic-clock@0.2.9` and
  `wasi:clocks/monotonic-clock@0.3.0`, and jco gives only
  `wasi:clocks/monotonic-clock`.

Thus, the transpile worker also reads the import section and the export
section of the outer component itself (`web/src/component_world.js`). It does
not read types, core modules or nested components. The result of the
transpile worker contains these names, with their versions and in the
sequence of the component. It also contains the world that runwasi finds
(fact 5): `command`, `proxy` or none. The Go side and the pod worker use
this world. Each of these names must also obey the WIT syntax (CO16).

runwasi takes the function of CO3 from the first word of the command of the
container (`path#function`). The command of a pod replaces the entrypoint
of the image. Thus, the tab node uses the function after `#` in the first
word of the command, if the pod has a command. The file stays the file of
the entrypoint of the image.

### 8.3 Messages

The pod worker and the Go side use the current message channel of the pod
worker (`wasi.js`). Bytes go as a transferable `ArrayBuffer`. This transfer
makes no copy between the threads, but Go copies the bytes into its memory
and out of it. The Go side examines each message (section 7.12).

Socket messages:

| Type | Direction | Contents |
| --- | --- | --- |
| `bind` | worker to Go | socket ID, protocol, family, address, port |
| `bound` | Go to worker | socket ID, local address and port, or an error code |
| `listen` | worker to Go | socket ID, backlog |
| `listening` | Go to worker | socket ID, or an error code |
| `accepted` | Go to worker | listener socket ID, new socket ID, local and remote address and port |
| `connect` | worker to Go | socket ID, protocol, remote address and port |
| `connected` | Go to worker | socket ID, local and remote address and port, or an error code |
| `data` | the two directions | socket ID, bytes (TCP) |
| `datagram` | the two directions | socket ID, remote address and port, bytes (UDP) |
| `credit` | the two directions | socket ID, kind (bytes, datagram bytes or connections), number |
| `error` | Go to worker | socket ID, error code for the next receive or send |
| `shutdown` | worker to Go | socket ID, receive or send or the two |
| `closed` | the two directions | socket ID, error code or none |
| `lookup` | worker to Go | request ID, name |
| `addresses` | Go to worker | request ID, addresses or an error code |

For UDP, `connect` sets the remote address of the socket (section 8.3.3). `error` gives
`connection-refused` for UD9 and UD11. The pod worker keeps the socket
options (TC22) and sends no message for them.

HTTP messages:

| Type | Direction | Contents |
| --- | --- | --- |
| `request` | Go to worker | request ID, method, URL, headers, body |
| `response` | worker to Go | request ID, status code, headers, body, or the result of the instance |
| `cancel` | Go to worker | request ID |
| `fetch` | worker to Go | fetch ID, method, URL, headers, body |
| `fetched` | Go to worker | fetch ID, status code, headers, body, or an error code |
| `fetch-cancel` | worker to Go | fetch ID |

Other messages:

| Type | Direction | Contents |
| --- | --- | --- |
| `cpu` | worker to Go | busy time of the instances since the last `cpu` message (AC2) |

The pod worker measures the busy time of its instances (`web/src/cpu.js`).
An instance is busy from the start of an export call to its end, but not
while it is suspended. jco makes each import that can suspend with
`new WebAssembly.Suspending`. The pod worker wraps this constructor, so it
knows when the instance suspends and when it continues. A thread that runs
an instance runs no timers. So the pod worker also sends `cpu` from the
functions of the imports: a loop of CPU work that reads a clock sends a
`cpu` message each second. A loop without imports sends its time only at its
end. The Go side charges the time to the container with `ChargeWorker`
(`tabnode_acct.go`). This time did not run on the Go thread, so
`nodeSysModel.sample` does not take it off the time of the control plane.

CLI messages of a component:

| Type | Direction | Contents |
| --- | --- | --- |
| `ready` | worker to Go | none. The first message of the pod worker. `wasi.js` uses it and does not send it to the Go side. |
| `start` | Go to worker | the transpile result (section 8.2), arguments, environment, working directory, the copy of the files (`preopens`, section 8.10) |
| `stdout`, `stderr` | worker to Go | bytes |
| `stdin` | Go to worker | bytes, and a flag for the end of stdin |
| `mem` | worker to Go | the size of the memory of the instances (CO6) |
| `exit` | worker to Go | exit code, and a text for stderr or none |

Messages of the broker of the Wasm memories (section 8.6, package W2.4):

| Type | Direction | Contents |
| --- | --- | --- |
| `memory-ask` | worker to Go | none. An instance 2 to 16 of a proxy container asks for a grant. |
| `memory-grant` | Go to worker | none. One grant. |
| `memory-free` | worker to Go | none. The pod worker gives one grant back. |
| `memory-full` | worker to Go | none. The browser refused a Wasm memory. |
| `collect` | Go to worker | none. The pod worker makes one Wasm memory and drops it. |

These messages are in the two contract files, but they do not go to the Go
side. `wasi.js` takes them out of the transport, as it does with `ready`,
and gives them to the broker of the page (`web/src/memory.js`). The broker
examines them with `wasi_messages.js` and sends `memory-grant` and `collect`.
The Go dispatcher has no handler for them. On a node worker, they go through
`node.worker.js` and `nodes.js` to the broker of the page.

#### 8.3.1 Format of the messages

`web/src/wasi_messages.js` and `k8s/tabernetes/tabnode_wasi_msg.go` contain
the same table of the messages. A unit test compares the two tables. These
rules apply to all messages:

- A message is a plain object with the field `type` and the fields of the
  table. Other fields are not permitted.
- Bytes are an `ArrayBuffer`. The sender transfers it.
- Each ID is an integer from 1 to 4,294,967,295. The pod worker makes the IDs
  from 1 to 2,147,483,647. The Go side makes the IDs from 2,147,483,648. So
  the two sides never make the same ID.
- The ID of `lookup` and `addresses` is the field `lookup`. The ID of the HTTP
  messages `request`, `response` and `cancel` is the field `request`. The
  ID of `fetch`, `fetched` and `fetch-cancel` is the field `fetch`.
- A socket ID belongs to the container after `bind` or `connect` with a new
  ID, or after `accepted`. It stops to belong to the container after
  `closed`. A request ID belongs to the container after `request` and until
  `response`. A fetch ID belongs to it after `fetch` and until `fetched` or
  `fetch-cancel`. A lookup ID belongs to it after `lookup` and until
  `addresses`.
- `response` and `fetched` give an error code in the field `error`, or a
  status code, headers and a body. `response` also gives the result of an
  instance that traps in the field `error`.

The HTTP messages obey these rules:

- A body is one `ArrayBuffer`. The sides do not stream bodies. The field
  `body` of `request` and `fetch` is always present. It is empty for a
  request without a body. A `response` or `fetched` with `status` also has
  `headers` and `body`.
- Headers are a list of name and value pairs in their sequence. A name is in
  lowercase letters. A value is the bytes of the header line.
- The `url` of `request` is `http://`, the value of the `host` header and
  the request target with no change. The pod worker gets the authority and
  the path from it. The `url` of `fetch` is an absolute URL. The pod worker
  sends no `host` header in `fetch`.
- An error code has the name that wasmtime gives, for example `DNS-error`
  or `connection-refused`. The pod worker uses `trap` for an instance that
  traps and `cancelled` for a request after `cancel`.
- For each `request`, the pod worker sends one `response`. It also does this
  after `cancel` and for a request in the queue of PX10. Then the error code
  is `cancelled`.
- If the write of a response body fails at the limit of 16 MiB, the pod
  worker sends `response` with the status code 500, no headers and an empty
  body (PX20).
- For a `response` with an error code, the Go side closes the connection of
  the client and sends no response. The container continues to run (PX21,
  PX22, PX27).
- For a `response` with no status code and no error code, the Go side closes
  the connection, and the container exits with the exit code 139 (PX26).
  The pod worker does not do this step.
- The pod worker counts `REQUEST_ID` (PX11, PX12). It keeps the queue of
  PX9, PX10 and PX34. The Go side has no queue.
- A side ignores `cancel` and `fetched` for an ID that it does not know.
  These messages can cross a `response` or a `fetch-cancel`. After
  `fetch-cancel`, the Go side sends no `fetched`. The pod worker sends
  `fetch-cancel` only before `fetched`.
- For a response with no `content-length` header, the Go side sends the
  body with `transfer-encoding: chunked` (PX31).

The Go side does these steps for a client request (`tabnode_wasi_fetch.go`):

- It examines the `url` of `fetch` before it makes a connection (MS5). A URL
  that is not an absolute `http` or `https` URL with a host gives
  `HTTP-request-URI-invalid`. A host outside the cluster gives `DNS-error`
  for a name (CR2) and `connection-refused` for an IP (CR7). The Go side
  sends only the code name. The pod worker adds the payload of the code.
- It does not send the 9 headers of fact 20, if the pod worker sends them.
  It sends no other headers than these of `fetch` and `host` (CR4).
- Each client request has a connection of its own. The Go side does not
  keep the connection for a different request.
- A connect error gives `connection-refused`. A connection that
  NetworkPolicy drops also gives `connection-refused`, after `synTimeout`
  (CR8). Only the connect timeout of 600 seconds gives `connection-timeout`
  (CR11).
- An error after the connection gives `HTTP-protocol-error`. An error of
  the certificate gives `TLS-certificate-error`, another TLS error gives
  `TLS-protocol-error`. An error during the read of the response body gives
  `HTTP-response-incomplete`.
- A response body of more than 16 MiB gives `HTTP-response-body-size`. More
  than 1,000 header lines give `HTTP-response-header-section-size`. A header
  name or value above its limit gives `HTTP-response-header-size`.
- `net/http` of Go does not keep the sequence of different header names. So
  the headers of `fetched` are in the alphabetical sequence of their names.
  The values of one name stay in their sequence. `net/http` removes
  `transfer-encoding` from the headers. The Go side adds it again.

The fields have these limits in addition to section 8.4:

| Field | Limit |
| --- | --- |
| Bytes of `stdout`, `stderr` and `stdin` | 1 MiB in one message |
| Bytes of `datagram` | 65,507 (section 8.3.3, rule 5) |
| Credits of `credit` | 256 KiB |
| Backlog of `listen` | 1 to 4,096 |
| Name of `lookup` | 1 to 253 characters |
| URL | 8,192 characters |
| Headers | 1,000 lines, a name of 256 characters, a value of 64 KiB |
| Addresses of `addresses` | 256 |
| Text of `exit` | 4,096 characters |
| Arguments and environment of `start` | 65,536 items, each 1 MiB |

If a message from a pod worker fails the examination (MS6), the Go side
drops it. If the message has a correct ID in its first ID field, the Go side
closes this ID:

- It releases the ID, if the ID belongs to the container. The handlers of
  later phases register a function for this step.
- It sends a message to the pod worker that ends the ID:

| ID | Message to the pod worker |
| --- | --- |
| socket | `closed` with the error code `invalid-argument` |
| request | `cancel` |
| fetch | `fetched` with the error code `internal-error` |
| lookup | `addresses` with the error code `invalid-argument` |

Each side has a registry of handlers by message type. A later phase adds its
handlers in a file of its own. On the Go side, an `init` function calls
`wasiHandle(type, handler)` and `wasiOnClose(kind, function)`. In the pod
worker, the code calls `peer.on(type, handler)` on the dispatcher of
`createPeer`.

`wasi.js` does not examine the messages. It sends them between the pod
worker and the Go side with no change. `kill` and the errors of the worker
stay in `wasi.js`. For these, it gives the Go side the message `exit` with
the exit code 137 or 128. The path of modules has no messages of this table
(CO13).

The pod worker of a command component gives these exit codes:

- `exit` of `wasi:cli/exit` gives 0 for `ok` and 1 for `err` (CO18). The pod
  worker does not give `exit-with-code`.
- A return of `run` without an error gives 0.
- A trap, an error result of `run` and a component that cannot instantiate
  give 137, with a text on stderr. The step `wasi-command` of the Docker
  check has no test image that traps. The source of runwasi v0.6.1 gives the
  result: `executor.rs` of `containerd-shim-wasm` (lines 66 to 71) exits with
  137 for each error of `run_wasi`. A trap, an error result of `run`
  ("failed to run component targeting `wasi:cli/command` world") and a
  failed instantiation are such errors. This agrees with section 9.2.

The function of an entrypoint (CO3) gives the same exit codes as `run`.

The Go side examines a component before it starts a pod worker. It uses the
names and the world of the transpile worker (section 8.2), in the sequence
of runwasi:

1. A proxy component gets the interfaces of step 2 and also
   `wasi:http/types` and `wasi:http/outgoing-handler`, each with a version
   `0.2.x`. The linker of runwasi has them for the proxy world (fact 4). A
   proxy component needs no function (step 3). The proxy server of section
   8.6 serves it.
2. Each import must be an interface of WASI 0.2 that the linker of runwasi
   has for the command world: `wasi:cli`, `wasi:clocks`, `wasi:filesystem`,
   `wasi:io`, `wasi:random` and `wasi:sockets`, each with a version `0.2.x`.
   `wasi:http` is not in this list (CR6). Another import gives the text of
   wasmtime: "component imports instance `<name>`, but a matching
   implementation was not found in the linker" (CO11, CO12).
3. A component without `wasi:cli/run` must export the function of the
   entrypoint, or `_start` without a function. If it does not, the text is
   `component does not have exported function "<function>"` (CO4).

For step 2 and step 3, the container starts with no pod worker. The Go side
writes the text to stderr, and the container exits with 137. The pod then
shows the exit code 137 and the reason `Error`, as on runwasi. runwasi
writes the text only into the log of its shim. The tab node writes it into
the log of the container, so that the name of the import shows (CO12).

A function that the shim does not give, in an interface that the shim
gives, fails in the pod worker. Examples are `exit-with-code` of CO18 and a
function of a newer version `0.2.x`. The Go side cannot find these
functions in the import section, because they are in the types of the
component. The generated JavaScript of jco reads each function of the
import object at the instantiation, and throws for a function that is not
there. The pod worker records the functions that the generated JavaScript
does not find. It writes the text of step 2 with the version of the
interface and the name of the function to stderr, and exits with 137.

The pod worker gives a component these parts:

- stdin: the Go side sends the bytes of stdin in `stdin` messages. Without
  stdin in the container spec, the Go side sends one `stdin` message with no
  bytes and the end flag, as `/dev/null` gives. A read without data
  suspends until the next `stdin` message (CO5).
- memory: the pod worker gives its own `instantiateCore` to the generated
  JavaScript. It records the memories that each core instance exports or
  imports. It sends `mem` with the sum of their sizes when the sum changes
  (CO6). An instance that the pod worker discards removes its memories from
  the sum (CO7).
- sockets: for the instances of a proxy component, `web/src/sockets.js`
  gives the results of the proxy world on runwasi (section 9.2, item 7, PX15).
  This does not change in phase 3. `create-tcp-socket` and
  `create-udp-socket` give a socket. `start-bind` and `start-connect` give
  `access-denied`. `resolve-addresses` gives `permanent-resolver-failure`.
  Until phase 3, the other components also get these results. From phase 3,
  a command component and the function of an entrypoint get the sockets of
  section 8.3.2. The count of CO17 and the pause of CO19 are in
  `sockets.js`. The stream functions of stdin, of `http.js` and of TCP use
  the same count.
- `poll` of `wasi:io/poll` continues after one message on a
  `MessageChannel` if a pollable is ready, not after `setTimeout` (CO19).
- files: none until W1.5 (section 8.10).

#### 8.3.2 TCP and name lookup

The socket messages and the lookup messages of section 8.3 obey these rules.
They are in addition to the rules of section 8.3.1. The Go side does the
steps in `k8s/tabernetes/tabnode_wasi_tcp.go`. The pod worker does them in
`web/src/sockets.js`.

1. IDs. The pod worker makes the socket ID of `bind`, and of `connect`
   without `bind`. The Go side makes the socket ID of `accepted`. The pod
   worker makes the lookup ID.
2. Addresses. In `bound`, `accepted` and `connected`, the Go side sends the
   addresses of the in-process network: the pod IP and the real port. The
   pod worker gives the component these addresses:
   - The local address of a socket that binds to `127.0.0.1` or to
     `0.0.0.0` is this IP, with the port of `bound` (TC5).
   - The remote address of a connection that the component makes with
     `connect` is the address that the component gave to `connect`, for
     example a ClusterIP and its port. `dialFromPod` changes a ClusterIP to
     an endpoint, but Linux gives the ClusterIP after DNAT. Only the local
     port comes from `connected`.
   - The local address of a connection to `127.0.0.1` is `127.0.0.1` (TC17).
   - A connection that a socket on `127.0.0.1` accepts has `127.0.0.1` as
     its local address and as its remote address (TC17).
   - A socket on `0.0.0.0` cannot find that a client of the same pod used
     `127.0.0.1`. Its connection shows the pod IP (section 11).
3. `bind`. The Go side answers with `bound`. It gives the port or an error
   code:
   - Port 0 gives an ephemeral port from 32768 to 60999 (TC9). The Go side
     keeps one table of the ports in use for each IP. Binds, listeners and
     the local ports of connections use this table. The in-process network
     gives ports from 1 (fact 11), so the Go side does not use port 0 of the
     in-process network.
   - An IP other than the pod IP, `0.0.0.0` and `127.0.0.0/8` gives
     `address-not-bindable` (TC19). This answer is the examination of MS3.
     The Go side does not drop the message, and the socket stays open.
   - A socket of the family `ipv6` can bind to `::` and to `::1` (TC6). It
     gets no listener in the in-process network (TC7). Another IPv6 address
     gives `address-not-bindable`.
   - An IP and a port that have a listener give `address-in-use` (TC18).
     The source of wasmtime sets `SO_REUSEADDR` for a port that is not 0.
     Linux then lets two sockets bind to one address while neither socket
     listens. Phase 0 did not examine this. Package W3.3a records the result
     of runwasi for a second bind with a listener and without a listener.
     The Go side gives the same result. Until then, the Go side gives
     `address-in-use` only for an address with a listener.
4. `listen`. The Go side listens with `listenPod`. It answers with
   `listening` or with an error code (`address-in-use`). After `listening`,
   the Go side can send `accepted` for the number of connections of the
   backlog without a `credit` message. A `credit` of the kind `connections`
   adds connections. The pod worker sends it when the component takes a
   connection with `accept`. When the credit is 0, the Go side does not
   accept. The in-process network keeps the connections in its queue, as the
   backlog of the kernel does.
5. `connect`. The Go side dials with `dialCluster` and the context of the
   container. A `connect` without `bind` gets an ephemeral port (rule 3).
   The error codes are:
   - `connection-refused` for a port without a listener (TC11), for a row of
     the loopback table (TC4, TC15) and for a ClusterIP without endpoints.
   - `timeout` for a connection that NetworkPolicy denies, after
     `synTimeout` (TC10). The Go side dials with a deadline of `synTimeout`.
     A listener with a full queue then also gives `timeout`: the in-process
     network gives `ETIMEDOUT` at the end of the context (`net_fake.go`).
     Linux gives the same result after its SYN retries.
   - `remote-unreachable` for an IPv6 address. The cluster has no IPv6
     (section 2), and Linux gives `ENETUNREACH` for an address without a
     route. Package W3.3a records the result of runwasi.
6. Credits of bytes. After `connected` or `accepted`, each side can send
   256 KiB of `data` on the connection without a `credit` message. A
   `credit` of the kind `bytes` adds bytes. The Go side sends it after it
   writes the bytes to the connection. The pod worker sends it after the
   component reads the bytes. A side never sends more bytes than its credit.
   A `data` with more bytes than the credit fails the examination (MS4). The
   Go side then drops the message and closes the socket (MS6).
7. End of a stream. When the peer closes its send direction, the Go side
   sends `data` with 0 bytes. The pod worker uses `shutdown` for its send
   direction (TC13). It never sends `data` with 0 bytes, and the Go side
   ignores such a message.
8. Errors after the connection. The Go side sends `error` one time, for
   example with `connection-reset`. The pod worker gives this error code to
   the next read or write.
9. End of a socket ID:
   - The pod worker sends `closed` when the component drops the socket. It
     also does this after `bound` or `connected` with an error code: the ID
     belongs to the container until `closed`.
   - When the component drops a listener, the pod worker also sends
     `closed` for each accepted connection that the component did not take.
   - For `closed` from the pod worker, the Go side first writes all bytes of
     `data` that it has for the connection. Then it closes the connection.
     The peer then gets the end of the stream, not a reset. Linux does the
     same for `close()`.
   - The Go side sends `closed` only for MS6. It can send it also for an ID
     that does not belong to the container (section 8.3.1). The pod worker
     accepts `closed` from the Go side in each state of a socket. Each later
     call of the socket and of its streams then fails, and the pod worker
     sends no `closed` for this ID.
   - After `closed`, a side sends no more messages for the ID. A `closed`
     from the pod worker for an ID that does not belong to the container is
     a dropped message (MS6).
   - Messages can cross `closed`. The pod worker ignores messages for a
     socket ID that it does not know. For `accepted` on a listener that it
     closed, it sends `closed` for the new ID. On the Go side, the send of a
     message fails for an ID that does not belong to the container. The Go
     side then discards the message without a log.
10. When the container stops, the Go side closes all sockets of the
    container (TC14).
11. Name lookup:
    - The pod worker gives an IP address in text form without a message, as
      wasmtime does. A name that is not correct gives `invalid-argument`.
    - For each other name, the pod worker sends `lookup`. The Go side
      answers with `addresses`, or with `name-unresolvable` (NL3).
    - The Go side first uses the names of `/etc/hosts` of the pod
      (`localhost` and the hostname of the pod). Then it uses the resolver
      of `nslookup` (NL1, NL2). runwasi uses the resolver of the system,
      which reads `/etc/hosts` and sorts the addresses as `getaddrinfo`
      does. Package W3.3a recorded `::1` and then `127.0.0.1` for
      `localhost` on runwasi, although `/etc/hosts` has `127.0.0.1` first.
      So the Go side gives the IPv6 addresses of `/etc/hosts` first, and
      else keeps the sequence of the file.
    - The lookup messages have no cancel. The pod worker ignores
      `addresses` for a stream that the component dropped.
12. Proxy components. The instances of a proxy component keep the results
    of runwasi (PX15, fact 6, section 8.3.1). They send no socket messages.

#### 8.3.3 UDP

The socket messages for UDP obey these rules. They are in addition to the
rules of section 8.3.1 and to rules 1, 9, 10 and 12 of section 8.3.2. The
Go side does the steps in `k8s/tabernetes/tabnode_wasi_udp.go` with the UDP
table of section 8.7. The pod worker does them in `web/src/sockets.js`. In
`wasi:sockets/udp` 0.2, only `start-bind` and `finish-bind` wait for an
answer. `stream`, `receive`, `check-send` and `send` give their result at
once, so the pod worker cannot wait for the Go side in these calls.

1. Messages. A UDP socket uses `bind`, `bound`, `connect`, `datagram`,
   `credit` with the kind `datagram-bytes`, `error` and `closed`.
   - `data` and `shutdown` for a UDP socket fail the examination (MS6).
     This is also true for `data` with 0 bytes, which rule 7 of section
     8.3.2 ignores for TCP.
   - `listen` for a UDP socket gets `listening` with `invalid-state`, as for
     a TCP socket that is not bound.
   - `connect` and `datagram` for a UDP socket that is not bound fail the
     examination.
   - One socket ID has one protocol. `bind` or `connect` with the other
     protocol does not make a second socket with the same ID.
2. `bind` with the protocol `udp`. The Go side answers with `bound`, as in
   rule 3 of section 8.3.2, with these differences:
   - The UDP table has its own ports (UD1). A TCP socket and a UDP socket
     can use the same port of an IP.
   - Only one UDP socket can bind to an IP and a port. A second bind gives
     `address-in-use`. wasmtime sets `SO_REUSEADDR` only for TCP. Package
     W4.5a records the result of runwasi.
   - The IPs `0.0.0.0`, `127.0.0.0/8` and the pod IP are one IP of the table
     of the ports in use, as for TCP. Linux lets `127.0.0.1:P` and the pod IP
     with the port P bind at the same time (section 11).
   - Port 0 gives the first free UDP port of the pod IP from 32768 to 60999
     (UD3, UD4).
   - A bind to `127.0.0.0/8` adds a row with the protocol `udp` to the
     loopback table (UD20).
   - A socket of the family `ipv6` can bind to `::` and to `::1`. It gets no
     socket in the UDP table and receives no datagram (section 11). Another
     IPv6 address gives `address-not-bindable`, as for TCP.
3. Addresses. In `bound` and in each `datagram` to the pod worker, the Go
   side sends the addresses of the UDP table: the pod IP and the real port.
   The source of a datagram is the source after the flow table of section
   8.8. For an answer through a Service, this is the ClusterIP and the port
   of the Service (FL1, UD15). The pod worker gives the component these
   addresses:
   - The local address of a socket is the IP of `bind`, with the port of
     `bound`.
   - The remote address of a connected socket is the address that the
     component gave to `stream`.
   - The source of a datagram is the address of the message. For a socket
     that binds to `127.0.0.0/8` or connects to `127.0.0.0/8`, the pod IP
     shows as `127.0.0.1`.
   - A socket on `0.0.0.0` that sends to `127.0.0.1` gets the answers from
     the pod IP (section 11).
4. `connect`. `stream` with a remote address sends `connect` with the
   protocol `udp`. The pod worker does not wait for an answer. The Go side
   sends no `connected` for UDP.
   - The pod worker examines the address of `stream` and of `send` before it
     sends a message (fact 12). The wrong family, an IPv4-mapped address,
     the unspecified address (`0.0.0.0`, `::`) and the port 0 give
     `invalid-argument`, as `udp.wit` says. A broadcast address and a
     multicast address give the result that package W4.5a records on
     runwasi. An IPv6 address of a socket of the family `ipv6` gives the
     code that W4.5a records (expected: `remote-unreachable`, as rule 5 of
     section 8.3.2). These answers have no message.
   - `stream` without an address, on a connected socket, sends `connect`
     with the address `0.0.0.0` (`::` for the family `ipv6`) and the port 0.
     This removes the remote address. A component cannot give this address
     (the item above), so only this step sends it.
   - A connected socket receives only the datagrams from its remote
     address. The Go side discards other datagrams for it, as Linux does.
     A datagram from another source can cross the `connect` message. The
     pod worker discards it and gives its credit back at once.
5. Datagrams. A `datagram` from the pod worker has the destination address
   and port. For a connected socket, this is the remote address. A
   `datagram` from the Go side has the source address and port. A datagram
   has a maximum of 65,507 bytes, the IPv4 limit (UD14). This is the limit
   of the field `bytes` of `datagram` (section 8.3.1). `send` does not wait,
   so the pod worker gives `datagram-too-large` for a larger datagram and
   sends no message. The UDP table also refuses a larger datagram from the
   programs of the tab node (`nc -u`, CoreDNS).
6. Credits of datagram bytes. After `bound`, each side can send 256 KiB of
   datagram bytes for the socket without a `credit` message. A `credit` of
   the kind `datagram-bytes` adds bytes.
   - The Go side sends `credit` after it gave the datagram to the UDP table.
     It also does this when the table dropped the datagram or did not send
     it (rule 7).
   - The pod worker sends `credit` after the component took the datagram
     with `receive`.
   - If a datagram arrives for a socket and the credit of the Go side is
     less than its size, the Go side drops the datagram (UD6). Thus the
     queue of the socket (UD5) is in the pod worker, with 256 KiB.
   - A `datagram` from the pod worker with more bytes than its credit fails
     the examination (MS4).
   - `check-send` gives the permit of wasmtime: 16 datagrams, not a count of
     bytes (package W4.5a). A datagram that is larger than the credit is not
     sent: `send` stops there, as a send that would block on runwasi. Then
     `check-send` gives 0 until the credit permits a datagram of 65,507
     bytes.
7. Errors. The UDP table can refuse a datagram of a connected socket to its
   remote address, because no socket can receive it (UD8, UD10, UD21). The
   socket then has one pending error (section 8.7):
   - Exactly one call of the Go side takes the pending error: the next
     receive or the next send of the socket. A send that takes it does not
     send its datagram, as on Linux. The Go side gives the credit of this
     datagram back.
   - For each pending error, the Go side sends one `error` with
     `connection-refused` (UD9, UD11).
   - The pod worker gives this error code to the next `send` of the
     component, one time, as runwasi does (package W4.5a). This send does
     not send its datagram. `receive` never gets the error, and
     `check-send` does not change. Two `error` messages before this send
     give one error.
   - Different from rule 8 of section 8.3.2, the socket continues. A later
     datagram can make a new pending error.
   - A socket that is not connected gets no `error`, as on Linux.
8. End of a socket ID. Rule 9 of section 8.3.2 applies. For `closed` from
   the pod worker, the Go side first sends the datagrams that it has for the
   socket. On Linux, these datagrams went out before `close()`. Then it
   closes the socket. For MS6 and for the stop of the container, it closes
   the socket at once.

### 8.4 Credits and queues

A pod worker reads its messages only while the component waits. So each
direction must have a limit:

| Item | Limit | At the limit |
| --- | --- | --- |
| TCP bytes, each direction of a connection | 256 KiB | The sender stops until the receiver sends `credit`. |
| UDP bytes in the queue of a socket in the pod worker | 256 KiB | The Go side drops the datagram (UD6). |
| Accepted connections that the component did not take | the backlog of `listen` | The Go side does not accept more connections. |
| HTTP bodies | 16 MiB | PX18 to PX20. |
| Datagram bytes to a node worker without a `credit` | 1 MiB | The page drops the datagram (ND11). |
| Datagrams on a WebRTC `udp` channel | 1 MiB in `bufferedAmount` | The sender drops the datagram (ND12). |

### 8.5 Calls that wait

The pod worker gives these functions in the list `asyncMode.val.imports`
of jco:

- all imports of fact 8;
- all functions of `wasi:sockets/tcp`, `wasi:sockets/udp` and
  `wasi:sockets/ip-name-lookup`;
- the functions of `wasi:io/streams` that do not block: `read`, `skip`,
  `check-write`, `write`, `flush`, `write-zeroes` and `splice`.

In `wasi:sockets` 0.2, no function waits. All waits go through `poll`,
`pollable.block` and the functions of streams that block. A function in the
list suspends only when it returns a promise. The functions of the second
and the third item return a promise only for CO17. The pod worker counts
the calls in sequence that give no data. After 1,000 such calls, the next
call returns a promise that continues after one message on a
`MessageChannel` (CO19).

The pod worker gives these functions in the list `asyncMode.val.exports`:

- `wasi:cli/run#run`
- `wasi:http/incoming-handler#handle`
- the function that the entrypoint names (CO3)

A call that the pod worker suspended continues in these conditions:

- A message from the Go side changes the state of a pollable.
- The time of a clock pollable ends.
- The pause of CO17 ends.

The pod worker of a component must not use `Atomics.wait`. During
`Atomics.wait`, the worker cannot receive messages. The current module path
with `Atomics.wait` stays only for modules.

A component in a loop of CPU work without calls of section 8.5 does not
suspend. The pod worker then receives no messages, also no `cancel`. The
tab node can only stop the pod worker. Section 11 gives this difference.

### 8.6 Proxy components

The Go side does these steps for a proxy component:

1. Parse the address of PX1 to PX5, PX32 and PX33.
2. Listen on this address with `net/http`.
3. For each request, read the body to a maximum of 16 MiB.
4. Send a `request` message to the pod worker.
5. Wait for the `response` message.
6. Send the response to the client. Do not add a `Content-Type`.
7. If the client closes the connection, send `cancel`.

The pod worker does these steps for each `request` message:

1. Instantiate the core modules again, with a new context (PX11 to PX15).
2. Make an `incoming-request` of the `wasi:http` of Tabernetes from the
   message.
3. Call `handle` of the component.
4. Send the `response` message to the Go side.
5. Discard the instance (PX25).

JSPI can suspend many instances in one pod worker. One suspended instance
does not stop the others. The compiled core modules are the same for all
instances. Only the memory of an instance is new.

For a `cancel` message, the pod worker does these steps (PX24):

1. Cancel the timers and the client requests of the instance.
2. Continue each suspended call of the instance with an exception. The stack
   of the instance then unwinds.
3. Remove all references to the instance.

Step 2 is necessary. Chrome does not free a suspended instance that does not
continue (section 9.2, item 15). So each pollable of an instance must be
able to fail its wait. The pod worker gives `WASIShim` its own clocks for
this reason.

The proxy server of the Go side (`tabnode_wasi_proxy.go`) obeys these
rules. They close gaps of the requirements:

- The proxy server listens before the pod worker starts. If it cannot
  listen, no pod worker starts. The Go side writes the text of runwasi to
  stderr, and the container exits with 137. An IP that is not the pod IP,
  not a wildcard IP and not a loopback IP gives "Address not available (os
  error 99)" (PX33). A port in use gives "Address in use (os error 98)".
- A loopback IP (`127.0.0.0/8` or `::1`) listens on the pod IP. `listenPod`
  adds a row to the loopback table, so only the pod itself can connect (PX5,
  section 8.11).
- For port 0, the proxy server tries the ports 32768 to 60999 in sequence
  and listens on the first free port (PX32).
- The pod worker gets no arguments and no preopened directories for a proxy
  component (PX13). The environment does not contain the variables of PX6.
- `net/http` of Go does not keep the sequence of headers with different
  names. The headers of `request` have the names in alphabetical sequence.
  The values of one name keep their sequence.
- A request without a `host` header (HTTP/1.0) does not go to the pod
  worker. The proxy server closes the connection and sends no response.
  runwasi does the same (step `wasi-proxy` of the Docker check). For such a
  request of HTTP/1.1, `net/http` of Go sends 400.
- A request that is more than a limit of section 8.3.1 does not go to the
  pod worker. A URL of more than 8,192 characters gets the status code
  414. Headers over their limits get 431. A method of more than 64
  characters gets 501.
- For a request body of more than 16 MiB, the proxy server reads and
  discards the rest of the body, to a maximum of 64 MiB, and then sends 413.
  A client that sends the complete body before it reads the response then
  also gets the 413. A client that sends `Expect: 100-continue` gets the
  413 at once.
- The proxy server charges the time of its steps to the container with
  `ChargeCPU` (AC1). The time that it waits for the `response` message is
  not part of this time.

For client requests, the HTTP path sends a `fetch` message. The Go side
does the client request with the cluster client and sends `fetched`. The
error code in `fetched` goes to the component without a change (CR9).

The pod worker (`web/src/component.js` and `web/src/http.js`) also obeys
these rules:

- Before the first request, the pod worker makes one instance without a
  request and discards it. runwasi also links the component before it
  serves. If a function of an import is not there, the container exits with
  137 and the text of CO12.
- If an instantiation fails for a different cause than memory, the
  `response` has the error code `trap`.
- If the browser cannot make the memory of an instance (PX34), the request
  goes back to the front of the queue. It starts again when another instance
  of the container ends, or after 1 second. The timer of 1 second also runs
  when other instances of the container run: these instances can wait for a
  long time, and other pods of the tab can free memory before them.
- When a request starts to wait for memory, the pod worker writes this line
  to stderr of the container: "tabernetes: the browser tab has no Wasm memory
  left for a new instance; N requests of this container wait (PX34)". While
  the wait continues, it writes the line again after 60 seconds or more. When
  an instance gets its memory again, it writes "tabernetes: a new instance got
  its Wasm memory after S s". So a wait for memory is not silent. runwasi
  does not write these lines (section 11).
- If the browser cannot make the memory of the instance of the link check,
  the pod worker writes the line of PX34 and tries the link check again after
  1 second. Requests wait in the queue until the link check is complete. So a
  component with an import that is not there also gets the status of CO12
  when the tab is full.
- If the component sets a response and its body is complete, the pod worker
  sends this response, also if the instance then traps. runwasi does the
  same, because it sends the response when the component sets it.
- If the component sets a response and does not finish its body, the
  `response` has the error code `HTTP-response-incomplete`.
- If a `response` or a `fetch` fails the examination of `wasi_messages.js`
  (for example, more than 1,000 header lines), the pod worker sends
  `response` with the error code `HTTP-response-header-section-size`. The
  component gets `HTTP-request-header-section-size` for the client request.
- The pod worker gets the authority from the `url` of `request` up to the
  first `/` or `*` after `http://`. The rest is the request target.
- The pod worker also removes the 9 headers of fact 20 from `request`. A
  component cannot set these headers. The error code is `forbidden`, as on
  wasmtime.
- A client request without a scheme uses `https`, as wasmtime. A client
  request without an authority fails with `HTTP-request-URI-invalid`.
- The pod worker sends `fetch` when the request body is complete. If the
  component discards the client request before this, the pod worker sends
  no `fetch`.
- The pod worker ignores the timeouts of `request-options`. The messages
  have no field for them. The Go side uses its timeouts (CR8, CR11).
- An error code in `fetched` that `wasi:http` does not have goes to the
  component as `internal-error` with the name of the code as its text.

The Wasm memories of a tab (open question 2) obey these rules:

- Each container keeps a maximum of 16 instances (PX9). The tab has no
  limit of its own.
- A proxy component waits for memory (PX34), with the lines in its log of
  the rules above.
- A command component or a component with an entrypoint that cannot get its
  memory does not start. The container exits with 137. Its log contains "the
  component cannot instantiate: the browser tab has no Wasm memory left for a
  new instance", and the text of the browser.
- A module (WASI preview 1) that cannot get its memory exits with 128. Its
  log contains "the module cannot instantiate: the browser tab has no Wasm
  memory left for a new instance", and the text of the browser: "Out of
  memory: Cannot allocate Wasm memory for new instance". `wasi.worker.js`
  gives this status, not `component.js`.
- With `restartPolicy: Always`, kubelet starts these containers again with
  its back-off. So a full tab gives a status and a restart, not a pod that
  waits without a trace.
- The broker of the page (`web/src/memory.js`, package W2.4) counts the
  Wasm memories of the tab with the numbers of section 14: the Go binary of
  the page 2, each node worker 1, each transpile worker 1, the pod worker of
  each component 1, each module 2, and 1 for each grant.
- The broker uses the limit 125 of section 14. No interface of the browser
  gives the limit. When the browser refuses a memory (`memory-full`) while
  the count is lower, the broker uses the count as the limit for 10 seconds.
  The garbage of pod workers also causes refusals, so this limit does not
  stay.
- A start never waits for the broker. The pod worker of a component, a
  module, a node worker and one instance of a proxy container start without
  a grant: the count of the pod worker is for the instance that starts while
  no other instance uses it. They fail as the rules above say if the browser refuses the memory.
- After the link check, the pod worker asks for one grant without a wait.
  It counts the memory of the link check until the end of the pod worker
  (section 14).
- An instance 2 to 16 of a proxy container (PX9) sends `memory-ask`. The
  broker gives a grant while more than 8 memories (the reserve for starts)
  are free. Else the ask waits in one queue for all containers, in the
  sequence of the asks (FIFO). So one container cannot take all memories. The
  pod worker gives the grant back at the end of the instance.
- A wait for a grant has the limit of 2 seconds. After it, the request
  writes the line of PX34, and the pod worker tries to instantiate without a
  grant. PX34 handles a failure. So a broker that counts too high never stops
  a container. A grant that comes too late goes back at once.
- The broker counts the memory of an instance only until the end of the
  instance, not until the garbage collection of its pod worker. A
  `FinalizationRegistry` in the pod worker reports a memory only after the
  garbage collection, and Chrome runs it late in an idle worker (section 14).
- While asks wait, and after `memory-full`, the broker sends `collect` to all
  pod workers, a maximum of one time in 1 second. The pod worker makes one
  Wasm memory and drops it. On a full tab this fails, and Chrome collects the
  garbage of that worker first: the memories of its ended instances go.
- The end of a pod worker (`end` in `newPodWorkers`, or the exit of a module)
  frees all its memories and grants.
- A node worker whose Go binary gets no memory shows the state "no Wasm
  memory" in the status line, and the terminal shows the cause. The page
  then frees the prepared node (`removeNode`). No Node object exists at this
  time, so the node has no status in the API.

`web/test/e2e/wasi-memory.test.mjs` measures the numbers of section 14 and
tests these rules on a full tab.

### 8.7 UDP table

`tabnode_udp.go` (new) keeps the UDP sockets of all pods of one tab node.
It gives the same functions to all code of the tab node:

- `listenPodUDP(ctx, addr)` gives a socket (`udpConn`, a `net.PacketConn`)
  on the pod IP. The hosts `0.0.0.0`, `::`, `127.0.0.0/8`, `localhost` and
  `::1` give the pod IP. A loopback host also adds a row with the protocol
  `udp` to the loopback table (UD20). Another IP gives `EADDRNOTAVAIL`.
  Port 0 gives the first free UDP port of the IP from 32768 (UD3, UD4). An
  address in use gives `errPortInUse`. Outside a pod and in a `hostNetwork`
  pod, the IP is the node IP. The socket closes at the end of the context
  of the container.
- `dialClusterUDP(ctx, addr)` gives a connected socket with an ephemeral
  port. The host resolves as for `dialCluster`.
- `Connect` sets the remote address of a socket. The zero address, and
  `0.0.0.0` with the port 0, remove it. A connected socket receives only
  from its remote address.
- `WriteTo` and `Write` never wait. `ReadFrom` and `Read` wait for a
  datagram, a deadline, `Close` or the end of the context.

The UDP table does not use the in-process network of Go. Its ports are in
the table of the ports in use of `tabnode_dial.go`, with the protocol `udp`.
A UDP bind is exclusive, as a listener is (section 8.3.3, rule 2).

The UDP table does these steps for each datagram:

1. More than 65,507 bytes give `EMSGSIZE` (UD14).
2. A destination in `127.0.0.0/8` becomes the IP of the socket.
3. The hook `udpRoute(ctx, src, dst)` gives the Service translation and
   the flows of section 8.8. `src` is the address of the socket that sends.
   `dst` is the destination after step 2. The hook gives the source for the
   receiver, the destination socket and the result "deliver", "drop" or
   "refuse". Without section 8.8, it delivers with no change.
4. A destination without a socket: for a pod IP or the node IP of this tab
   node, "refuse" (UD8). For another IP, the UDP table gives the datagram to
   the hook `udpToNode` with the source and the destination of `udpRoute`.
   The hook sends a datagram for a pod CIDR or a node IP of another node on
   the `udp` channel and drops the others (section 8.9.1, rule 5). The
   sender gets no error (rule 7).
5. A socket with a row in the loopback table receives only from its own pod
   IP. Else "refuse" (UD21). The examination uses the real sender, not the
   source that `udpRoute` gives.
6. A connected receiver drops a datagram from another source. A full queue
   of the receiver drops the datagram (UD6).

For "refuse", a connected sender gets one pending `ECONNREFUSED`, if the
destination is its remote address (UD9, UD11). Exactly one call takes it:
the next send. A receive does not take it, as on runwasi (package W4.5a).
The send that takes it does not send its datagram. Two refused datagrams
before the next send give one error.

The other programs of the tab node use the UDP table:

- CoreDNS answers over UDP and over TCP (UD18).
- `nc -u` (`ncCmd` in `coreutils_misc.go`) uses it for its datagrams.
- `nslookup` sends its queries over UDP to a server that the command gives.
  For the default server (the ClusterIP of `kube-dns`), it uses UDP if
  `kube-dns` has a ready endpoint for 53/UDP on any node. Since phase 5, a
  datagram can go to another node, for example to CoreDNS on a Docker node
  after the handover (section 4.4). If `kube-dns` has no ready endpoint (or
  the service proxy did not sync), the service proxy gives the answer, as
  CoreDNS of the tab node does. busybox gives ";; connection timed out; no
  servers could be reached" in this case; the answer keeps `nslookup`
  usable before CoreDNS runs (`kubeDNSProto` in `tabnode_coredns.go`).
  `nslookup -vc` uses TCP, and an answer with the TC bit makes `nslookup`
  ask again over TCP (UD22).
- `dnsLookup` (`ip-name-lookup`, `wget`, `nc`) does not use DNS messages. It
  gives the same answers (NL2).

### 8.8 UDP flows

The flow table is in `tabnode_flows.go`, next to the service proxy of
`tabnode_net.go`. It sets the hook `udpRoute` of section 8.7 in an `init`
function. The UDP ports of the Services have no listener: `sync` keeps them
by ClusterIP and port, next to the TCP listeners, so one ClusterIP can have
the same port for TCP and UDP (UD17). `svcPort` has the protocol of its
port, and `endpoints` uses the port of the EndpointSlice with the same
protocol. Inside the tab node, the node IP and the node port of a UDP
Service also get the translation. A flow has these items:

- the tuple before the Service translation and the tuple after it
- the endpoint that the service proxy selected
- the result of the NetworkPolicy examination
- the time of the first datagram
- the time of the last datagram in each direction

The service proxy, NetworkPolicy and the node agent use the same timeouts
(FL2 to FL4). A flow with an answer becomes a "stream" at a datagram 2
seconds or more after its first datagram, as in `nf_conntrack`. A datagram
that finds a closed flow removes it. A timer removes the other closed flows.
The tests use the clock `flowNow`. The tab node removes flows in these
conditions:

- An endpoint is not in the EndpointSlices, or the Service port is gone
  (FL5). An event of the EndpointSlices or of the Services starts this
  examination.
- A policy changes (FL8, FL9).
- A pod stops (FL13). `releaseIP` (`tabnode.go`) removes the flows of the
  pod IP, before a new pod can get it.

A denied datagram makes no flow (FL12). The hook `udpPolicy` of the flow
table gives the NetworkPolicy examination of the first datagram of a flow
(`tabnode_netpol.go`). It gets the tuple after the Service translation. Only
new flows go to `udpPolicy`: the next datagrams of an open flow, in the two
directions, use the flow (FL7). `recheckFlows` examines all open flows again
for the strict mode and removes the flows that the policy denies now (FL8,
FL9). The work of the translation and of `udpPolicy` is in `udpRoute`, so
the UDP table charges it to the sender (AC1).

The `init()` of `tabnode_netpol.go` sets `udpPolicy` to `allowedUDP` of the
policy of the tab node. Without a tab node or a policy engine, it allows.
`allowedUDP` gives the engine of kube-network-policies a packet with the
protocol UDP, the client as the source and the endpoint as the destination.
Thus a rule for a Service port uses the port of the endpoint, as for TCP. A
port of the protocol TCP in a policy does not allow UDP, and a port of the
protocol UDP does not allow TCP. The engine examines the egress of the
client and the ingress of the endpoint in one call. Until the informers of
the engine have synced, `allowedUDP` allows all datagrams, as for TCP. As
`admitIngress` does for TCP, `allowedUDP` does not examine the host of the
node: a source in 127.0.0.0/8, the node IP, and a datagram of a pod to its
own pod IP.

The strict mode (`tabnode_netpol_strict.go`) calls `recheckFlows` in the
same recheck as the TCP connections. Each change of a pod, a namespace, a
NetworkPolicy or a ClusterNetworkPolicy starts the recheck after
`recheckDelay` (200 milliseconds). Thus a flow that a new policy denies is
gone approximately 200 milliseconds after the informer gets the change. The
next datagram of that flow is a new flow and gets a new examination. A
denied datagram makes no flow, so the first datagram after a policy that
allows it arrives (FL12).

For a new datagram to a ClusterIP and a port of a UDP Service, the flow
table does these steps:

- A Service without endpoints: "refuse" (UD10, UD11, fact 17). The table
  makes no flow.
- Else `pick` selects one of all ready endpoints, also on other nodes, with
  `sessionAffinity` and `internalTrafficPolicy` as for TCP (FL10, FL11).
  Each endpoint has the same probability, as in kube-proxy in iptables
  mode (`-m statistic --mode random`). A new client of `sessionAffinity`
  gets an endpoint at random too and keeps it. The flow keeps its endpoint
  until it closes, as conntrack does: only a new flow gets a new selection.
  The unit tests seed the random source. The end-to-end test of FL11 sends
  16 flows without `Local`: all on one node has a probability of 2^-15.
  With `internalTrafficPolicy: Local`, it selects only endpoints on this
  tab node. The flow keeps an endpoint on another node, and step 4 of
  section 8.7 gives the datagram to `udpToNode`. The answers through
  `udpFromNode` get the ClusterIP and port as their source (UD15). An
  endpoint on the node IP of a tab node or a node worker (a `hostNetwork`
  pod) receives the datagram. An endpoint on the node IP of a Docker node
  does not (section 11).
- A ClusterIP without a UDP Service on this port: "drop" (UD12).

Two flows can have the same tuple after the translation, for example when
one client socket sends to two ClusterIPs with the same endpoint. The
original destinations of the two flows are different, so the two flows stay
apart (FL1), as on Linux (fact 11 of package W4.5a). The answers of the
endpoint must then have different tuples. Thus the second flow gets another
source port on the IP of the client, as the source NAT of Linux does at a
clash. The endpoint sees this port. The flow changes the answers to this
port back to the client socket, with the ClusterIP and the port of the
flow as the source. Each answer thus comes from its own ClusterIP. The new
port is the first port from 32768 that no flow to the endpoint and no
socket of the UDP table uses. The newest flow wins only at a real clash:
the same tuple after the translation and the same original destination.

### 8.9 UDP between nodes

```text
tab pod -> UDP table -> page -> udp channel -> node agent
        -> IP_TRANSPARENT socket (thread with fsuid 65534) -> Docker pod
Docker pod -> tproxy -> node agent -> udp channel -> page
        -> UDP table -> tab pod
```

The page is the center. The page forwards each datagram between two
nodes, as for TCP. Each message has a header of 14 bytes. The numbers are
in network byte order (big-endian). Section 8.9.1 gives the rules of the
channel.

| Byte | Contents |
| --- | --- |
| 0 | Version: 1 |
| 1 | Type: 1 for a datagram, 2 for a credit. Other values are for a later design. |
| 2 to 5 | Source IPv4 address. For a credit: the number of bytes. |
| 6 and 7 | Source port. For a credit: 0. |
| 8 to 11 | Destination IPv4 address. For a credit: 0. |
| 12 and 13 | Destination port. For a credit: 0. |

The datagram follows the header. A Docker node has no informers, so the
page examines the source (ND7, ND8). Between the page and a node worker,
the channel has no loss. Between the page and a Docker node, loss can occur
(ND3).

A node worker sends a credit after it takes datagrams from the channel
(ND20). The page subtracts the credit from the bytes that it sent (ND11).
Only the channel to a node worker has credits. A WebRTC channel has
`bufferedAmount`.

The Go side of the page and of a node worker is in
`k8s/tabernetes/podlink_udp.go`:

- `attachChannel` (`tunnel.go`) gives a channel with the label `udp` to
  `udpLinkAttach`. The page reads `ordered` and `maxRetransmits` only for a
  Docker node. The field `worker` of `joinedNode` marks a node worker. The
  page closes a `udp` channel of a node that is not in `nodes`.
  `forgetNode` closes the `udp` channel of the node, because a terminated
  worker sends no `null` on its ports.
- A node worker opens its `udp` channel one time, after `startTabNode`.
- The page and the node worker find the node of an IP in a parsed table
  of the pod CIDRs and the node IPs. They make the table again at most
  one time each second. The examination of the source (ND7, ND8) uses
  the same table.
- The callback of a node worker also counts a message that it drops (a
  full queue, more than 65,521 bytes) for the credit. Else the count of
  the page does not become 0 again.
- A send that is not possible is a counted drop. The reasons in the log
  line are `short`, `version`, `type`, `size`, `port`, `credit`, `queue`,
  `source`, `destination`, `no channel`, `table`, `address`, `state`,
  `buffered`, `send` and `closed`. The log line is
  `udp channel: dropped N messages (reason=count ...)`. A channel with
  wrong settings gives the line
  `udp channel of NODE: ordered=X maxRetransmits=Y, want false and 0: closed`.
- In JavaScript, `RTCDataChannel.send` does not wait. When the buffer of
  the browser is full, it throws. The page catches the exception and counts
  a drop (`send`). The page relays datagrams between other nodes as work
  of the control plane. No pod pays for this CPU time.

In pion, a write on a detached data channel can wait when
`EnableDataChannelBlockWrite` is set: SCTP waits until the queue of the
association (all channels of the peer connection) has space. Thus the node
agent (`node/agent/udplink.go`) writes to the `udp` channel from one
goroutine. A queue of 64 messages is in front of this goroutine. The agent
drops a datagram when the queue is full. Each tab address that has flows
has one socket on the Docker node. The agent closes this socket after the
last flow of the address closed.

The kernel part of the agent is in `node/agent/udplink_net.go`. The route
of the pod network sends a datagram from a Docker pod to a tab address
into the veth pair of the pod channel (`tabpods0`, `tabpods1`).
`podLinkRules` has the same two rules for UDP as for TCP, before the drop
rule of `tabpods1`:

- The `tproxy` rule sends the datagram to the TPROXY socket of the agent
  on `0.0.0.0:15001` (ND13). This socket has `IP_TRANSPARENT` and
  `IP_RECVORIGDSTADDR`. The agent reads the original destination from the
  control message `IP_ORIGDSTADDR` (ND14).
- The rule `socket transparent 1` needs `nft_socket` in the kernel. It
  sends a datagram to a tab address that has a socket to this socket.
  `tproxy` finds only connected UDP sockets, and the socket of a tab
  address is not connected. Thus without `nft_socket`, all datagrams
  arrive at the TPROXY socket.

Both rules need the address 169.254.77.2/32 on `tabpods1`. Without an
IPv4 address on `tabpods1`, the loose reverse path filter (`rp_filter` 2)
drops the datagram after the rule (see "Implementation" in
`networking-policy.md`).

The socket of a tab address has `IP_TRANSPARENT` and the address and port
of the tab side (ND16). A thread with the file system uid 65534 makes it
(ND17). It is not connected: two Docker pods can share it. The answers of
the tab side leave from this socket, so the Docker pod sees the tab
address as the source (ND15). Both sockets give each datagram of a pod to
the same flow table, with the tab address as the destination (ND18). The
node IP of a tab node in a Web Worker is not in `10.244.0.0/16`. Only the
rule `socket transparent 1` brings the answers to this address back to the
agent. Without `nft_socket`, the agent writes this in the log. An error of
the kernel on a socket, for example from ICMP, sends nothing to the page
(channel rule 7). The agent writes the first error of each kind in the
log. The agent uses IPv4 only.

#### 8.9.1 The udp channel

These rules are the contract between the page and a node worker
(`k8s/tabernetes/podlink_udp.go`) and between the page and the node agent
(`node/agent/udplink.go`). "The node" is the node worker or the Docker
node at the other end of the channel.

1. Channel. The node opens one channel with the label `udp` to the page.
   The page does not open it.
   - A node worker opens it with `tabernetesOpen("udp")`, after its tab
     node started. It is a MessagePort (`web/src/channel.js`).
   - The node agent opens a WebRTC data channel with `ordered: false` and
     `maxRetransmits: 0` (ND3). It opens it after the peer connection is
     connected. If the channel closes while the connection continues, the
     node agent writes a line to its log and does not open it again.
   - The page closes a `udp` channel of a Docker node with other settings
     and writes a line to its log (ND3).
   - A second `udp` channel of the same node replaces the first one. The
     page closes the first one.
   - A `kubectl` connection of `join --kubectl` gets no `udp` channel.
2. Messages. Each message of the channel is one header and, for a
   datagram, the datagram. One `send` is one message.
   - Type 1, datagram: bytes 2 to 13 have the source and the destination.
     The datagram follows. A datagram has 0 to 65,507 bytes, so a message
     has 14 to 65,521 bytes (ND5).
   - Type 2, credit: bytes 2 to 5 have the number of bytes (an unsigned
     32-bit number). The sender writes 0 into bytes 6 to 13. The receiver
     ignores them. A credit has exactly 14 bytes.
3. Examination. Each receiver (the page, the node worker and the node
   agent) drops a message and sends nothing back in these conditions:
   - It has less than 14 bytes, or the version is not 1.
   - The type is not 1 or 2. Other types are for a later design.
   - A datagram message has more than 65,521 bytes, or a port is 0.
   - A credit does not come from a node worker to the page, or it does
     not have 14 bytes.

   The receiver counts the dropped messages. It writes a line to its log
   at most one time each 10 seconds.
4. The page as the center. For each datagram from the channel of node N,
   the page does these steps:
   - The source must be the node IP or in a pod CIDR of N. Else the page
     drops the datagram (ND7, ND8).
   - The destination node is the node whose pod CIDR contains the
     destination IP, or whose node IP (`InternalIP`) is the destination
     IP. Without a destination node, or when the destination node is N,
     the page drops the datagram.
   - For the node of the page, the page gives the datagram to its UDP
     table (section 8.7).
   - For another node, the page sends the datagram on the `udp` channel of
     that node, with no change. Without such a channel, the page drops
     the datagram.
5. A tab node as the source. The UDP table sends a datagram to the `udp`
   channel when the destination after `udpRoute` (section 8.7, step 4) is
   in the pod CIDR of another node or is the node IP of another node. The
   page sends it to the channel of the destination node. A node worker
   sends it to the page. Other destinations without a socket stay as in
   section 8.7: "refuse" for an IP of this tab node, else "drop". The node
   IP is a source for the terminal and for `hostNetwork` pods, so the
   answers to them go to a node IP.
6. NetworkPolicy. The page forwards a datagram between two other nodes
   without an examination. A tab node examines the first datagram of each
   flow in its flow table (section 8.8): as the source node the egress
   (ND6), and as the destination node the ingress (ND9). On a Docker
   node, the kernel examines the datagrams (ND10).
7. No refusal. The channel has no message for "port unreachable". A
   datagram to a pod of another node without a socket is lost. The sender
   gets no error (section 11). Rule 7 of section 8.3.3 applies only to
   refusals on the same tab node.
8. Credits (ND11, ND20). Only the channel between the page and a node
   worker has credits.
   - The page counts the bytes of each message (the header and the
     datagram) that it sends to a node worker. The page subtracts each
     credit. A credit that is larger than the count sets the count to 0.
   - The count belongs to one channel. A new `udp` channel of the node
     starts at 0.
   - If the count plus the next message is more than 1,048,576 bytes, the
     page drops this message (ND11).
   - The node worker sends a credit for the bytes of the messages that it
     took from the channel (rule 10). It can put the bytes of many
     messages into one credit. It sends the credit before it has 65,536
     bytes without a credit, and not later than 50 ms after it took the
     first message of the credit.
   - The page does not send credits. A node worker sends to the page
     without a limit.
9. WebRTC (ND12). Before each send on a `udp` data channel, the page and
   the node agent read `bufferedAmount`. If it is more than 1,048,576
   bytes, the sender drops the datagram. A send never waits.
10. Work in the callbacks. The page and the node worker get each message
    in a callback of JavaScript. The callback copies the message, puts it
    into a queue of at most 1,048,576 bytes and returns. A full queue
    drops the message. One goroutine for each channel takes the messages
    from the queue and does the work. A node worker counts a message for
    its credit when this goroutine took it, also when it drops it.
11. Limits of the node agent. The node agent keeps at most 4,096 flows
    and 1,024 sockets for tab addresses. A datagram that needs a new flow
    or a new socket above the limit is a counted drop.

Two unit tests, one in each file, use these messages:

- A datagram from 10.244.1.5:5353 to 10.244.0.7:53 with the two bytes
  `hi`: `01 01 0a f4 01 05 14 e9 0a f4 00 07 00 35 68 69` (16 bytes).
- A credit of 65,521 bytes: `01 02 00 00 ff f1 00 00 00 00 00 00 00 00`.

The Go side of the tab node has two hooks between the UDP table and the
channel (`k8s/tabernetes/udplink_hooks.go`):

- `udpToNode(src, dst, b) bool`: the UDP table gives a datagram to
  the channel. `podlink_udp.go` sets it. It must not wait and must not
  keep `b`. It gives false when it dropped the datagram.
- `udpFromNode(src, dst, b)`: the channel gives a datagram for this tab
  node to the UDP table. `tabnode_udp.go` sets it. It must not wait. It
  can keep `b`.
- The addresses are IPv4 addresses without the IPv4-in-IPv6 form
  (`Unmap`). `udpToNode` drops another address.
- A hook that is not set drops the datagram.

### 8.10 Files of components

The pod worker gives `WASIShim` the option `browserFilesystem`. Its adapter
implements `BrowserFilesystemAdapter` (`dist/browser/filesystem.d.ts`, line
32) over the copy that `wasmPreopens` makes (section 4.1). The preopens
have the same guest paths as for a module. The adapter obeys the flag
`readOnly` of each preopen (FS2). Writes change only the copy in the pod
worker (FS3).

The Go side sends the copy in the field `preopens` of `start`. It makes the
copy before the pod worker starts. So a copy of more than 64 MiB fails with
the text of `wasmPreopens`, the same as for a module (FS4). The adapter
(`web/src/files.js`) keeps the files in the in-memory file system of the
shim. A write to a read-only preopen gives the error code `io`. runwasi gives
the same error for a read-only volume: Rust shows "I/O error (os error 29)".
On runwasi, the writes to a volume stay in the volume, and a restart shows
them. On the tab node, the writes end with the pod worker, as for a module
(FS3, section 11).

### 8.11 Loopback table

Each tab node keeps a loopback table. A row has the pod IP, the protocol and
the port of a socket that listens on a loopback IP (`127.0.0.0/8`,
`localhost` or `::1`). `listenPod` adds the row and removes it when the
listener closes. This applies to each program of a pod: components, the
proxy server (PX5) and the programs of the tab node, for example `nginx`
with `listen 127.0.0.1`. Linux has the same result for these programs.

Each path that dials a pod IP examines the loopback table before it
connects. The kubelet probes, the lifecycle hooks and `kubectl port-forward`
all dial with the source `127.0.0.1` (section 4.3). So the examination
depends on the path, not on the source:

| Path | Source | Result for a row in the loopback table |
| --- | --- | --- |
| `dialFromPod`, the same pod | the pod IP | Connect (TC3). This includes a dial to the pod IP and to a Service of the pod (section 11). |
| `dialFromPod`, another pod | another pod IP | `connection-refused` after the NetworkPolicy examination (TC4). |
| `dialCluster` without a pod: the terminal | the node IP | `connection-refused` (TC15). |
| Kubelet probes (`tabnode_probe.go`, `grpcProbe` in `tabnode_grpc.go`) and lifecycle hooks (`tabnode_lifecycle.go`) | `127.0.0.1` | The probe or the hook fails with "connection refused" (TC15, PX5). These paths dial with `net.Dialer`, not with `dialCluster`. Each path examines the table itself. |
| The Service proxy of `tabnode_net.go` (`dialEndpoint`) | the node IP | `connection-refused` for `dialFromPod`. A client that connected to the listener of the ClusterIP (the terminal) already has its connection. The Service proxy closes it at once, as for a Service without endpoints (TC15). |
| The destination side of the pod channel | another node | The answer `refused` (TC15). |
| `kubectl port-forward` (`tabStreamer.PortForward`) | `127.0.0.1` | Connect (TC16). |
| The UDP table | another pod IP | Drop, then UD9 (UD21). |

The emulated `nc` and `wget` of the tab node change `localhost` to the pod
IP before they dial. Thus the loopback table cannot examine the original
destination of a dial from the same pod. A dial from the same pod to the
pod IP or to a Service of the pod connects. Linux refuses these dials
(section 11).

The loopback table does not examine at `Accept`. `policyListener.Accept`
(section 4.3) closes a connection after it exists, so the client sees a
connection and then its end.

### 8.12 Changes to files

| File | Change |
| --- | --- |
| `web/src/transpile.worker.js` (new) | Transpile components with jco (section 8.2). |
| `web/src/wasi.js` | Start components. Keep the results of the transpile worker in the cache. |
| `web/src/wasi.worker.js` | No change: the pod worker of modules (CO13). |
| `web/src/component.worker.js` (new), `web/src/component.js` (new) | The pod worker of components (section 8.2). Run components in JSPI mode with `WASIShim`. Instantiate proxy components for each request. Send the messages of section 8.3. |
| `web/src/sockets.js` (new) | The `sockets` object for `WASIShim`, with `ip-name-lookup`. The count of CO17. |
| `web/src/wasi_messages.js` (new), `k8s/tabernetes/tabnode_wasi_msg.go` (new) | The names and the fields of the messages of section 8.3, and the dispatcher of each side. Phase 1 makes them. Later phases add a handler for each message in a file of their own, for example `tabnode_wasi_proxy.go`. |
| `web/src/http.js` (new) | The `wasi:http` of Tabernetes (decision 4), with `fetch` and `fetch-cancel`. The base is `docs/wasi-sockets-poc/browser/src/http-own.js`. |
| `web/src/files.js` (new) | The `browserFilesystem` adapter of section 8.10. |
| `web/src/channel.js`, `web/src/nodes.js` | The `udp` channel to node workers, with credits. |
| `web/package.json` | Add `@bytecodealliance/jco` and `@bytecodealliance/preview2-shim` with a fixed version. |
| `mise.toml` | The task `web` bundles the transpile worker as ESM and copies the core modules of `jco-transpile` to `../vendor/`. Add Rust with the target `wasm32-wasip2`. |
| `site/build.mjs` | Copy the core modules of `jco-transpile` to the site. Send them with `Content-Type: application/wasm`. |
| `k8s/tabernetes/tabnode_wasi.go` | The sockets of each container, the proxy server, client requests and the examination of messages (section 7.12). Close all sockets when a container stops. Charge the CPU time (AC1, AC2). |
| `k8s/tabernetes/tabnode_udp.go` (new) | The UDP table, `listenPodUDP` and `dialClusterUDP` (section 8.7). |
| `k8s/tabernetes/tabnode_flows.go` (new) | The flow table (section 8.8). |
| `k8s/tabernetes/tabnode_wasi_udp.go` (new) | The UDP sockets of components (section 8.3.3). |
| `k8s/tabernetes/tabnode_loopback.go` (new) | The loopback table (section 8.11). |
| `k8s/tabernetes/tabnode_wasi_tcp.go` (new) | The TCP sockets and the name lookup of components (section 8.3.2). |
| `k8s/tabernetes/tabnode_dial.go` | Add the table of ports in use and the ephemeral ports for TCP (phase 3) and for UDP (phase 4). Examine the loopback table. Change the cluster client for CR3 to CR5. |
| `k8s/tabernetes/tabnode_probe.go`, `tabnode_grpc.go`, `tabnode_lifecycle.go` | Examine the loopback table before a probe or a hook dials (section 8.11). |
| `k8s/tabernetes/tabnode_net.go` | UDP Services and the events of the EndpointSlices for the flow table. Examine the loopback table. |
| `k8s/tabernetes/tabnode_netpol.go`, `tabnode_netpol_strict.go` | NetworkPolicy for UDP flows and for ICMP. The strict mode for flows. Examine the loopback table in `dialFromPod`. |
| `k8s/tabernetes/tabnode_coredns.go` | Answers over UDP with `lookupName` only (AC3). The TC bit (UD22). |
| `k8s/tabernetes/tabnode_acct.go` | Charge the `cpu` message (AC2). |
| `k8s/tabernetes/coreutils.go`, `coreutils_misc.go` | `nslookup` over UDP (`coreutils.go`), `nc -u` and the ICMP echo of `ping` (`coreutils_misc.go`). |
| `k8s/tabernetes/podlink.go` | The `udp` channel and the examination of the source in the page. The loopback table for the pod channel. |
| `node/agent/podlink.go` | nftables rules for UDP, transparent UDP sockets from `socketAs`, flows. |
| `wasm-images/images.txt`, `wasm-images/build.sh` | Test images in Rust (section 10.1). |
| `docs/docker-node-check/check.sh`, `manifests.yaml` | The steps of section 10.2. An import of the test images. |
| `.github/workflows/ci.yaml` | Rust for the test images. |
| `README.md` | The new behavior and the differences of section 11. Remove "Not covered: UDP" (line 597). |
| `docs/networking-policy.md` | UDP flows, the `udp` channel and ICMP. |

## 9 Phases

Each phase starts only after all tests of the phase before it give correct
results. Deferred tests are not part of this rule (decision 16). Section 10
gives the tests.

Some tests need a part of a later phase. Each of these tests moves to the
phase that makes the part:

- The test of CO17 and CO19 needs a socket. It moves to phase 3 and uses a
  TCP socket.
- The test of PX5 needs the loopback table. It moves to phase 3.
- The part of the test of CO2 with `wasi:http/incoming-handler` first needs
  the proxy server. It moves to phase 2. In phase 1, the test makes sure that
  the tab node finds the proxy world and gives the "unsupported" text of
  section 8.3.1.
- AC1 has a part in each phase. Phase 2 tests the proxy server, phase 3
  TCP and phase 4 UDP.
- The unit test of MS1 to MS6 grows in each phase. Each phase adds the
  messages that it makes.

Phase 5 cannot end before its deferred tests give correct results. Phase 6
can start before phase 5 ends, because phase 5 has only deferred tests.
`docs/wasi-sockets-plan.md` cuts the phases into work packages.

| Phase | Contents |
| --- | --- |
| 0 | Proof of concept in `docs/wasi-sockets-poc/`. Section 9.1 gives its items. Complete. |
| 1 | Components without network: CO1 to CO19, FS1 to FS4, MS1, MS6, AC2. |
| 2 | Proxy components and client requests: PX1 to PX34, CR1 to CR11, MS5, AC1. |
| 3 | TCP and name lookup: TC1 to TC22, NL1 to NL3, MS2 to MS4. |
| 4 | UDP on a tab node: UD1 to UD22, FL1 to FL13, AC3. |
| 5 | UDP between nodes: ND1 to ND20. All deferred tests. |
| 6 | ICMP echo: IC1 to IC8. |

### 9.1 Items of phase 0

The proof of concept must give a result for each item. Phase 0 writes each
result into this document. If a result changes a decision, phase 0 changes
the decision and its requirements.

Phase 0 is complete. It ends without three results: Firefox and Safari in
items 1 and 16, and item 6. These results do not block phase 1. A later
phase can examine them.

1. Transpile a command component and a proxy component in a transpile
   worker. Do this in Chrome, Firefox and Safari.
2. Measure the time and the size for a component of 1 MB. Do the same
   for a component of more than 10 MB.
3. Load the output from a `Blob` URL in a pod worker. Make sure that it has
   no bare module names.
4. Make sure that the page has no Content Security Policy that prevents
   code from a `Blob` URL.
5. Run 16 instances of a proxy component in one pod worker with JSPI. Make
   sure that they continue in a different sequence.
6. Send 10,000 requests in a sequence to a proxy component. Record the
   memory of the browser tab.
7. On a Docker node with runwasi v0.6.1, record these results:
   - the result of each function of `wasi:sockets` in a proxy component
     (PX15)
   - what the client gets after an instance traps (PX21)
   - what the client gets for an error code as the response (PX27)
   - the pod status for a component without the necessary export (CO4)
   - the pod status for an import that the tab node does not give (CO11)
   - the pod status for a command component with an import of `wasi:http`
     (CR6)
   - the name lookup of a Service by its short name (NL1)
   - the addresses `[::]:8080`, port 0 and an IP that the pod cannot bind
     (PX4, PX32, PX33)
8. Run the echo image for TCP, the echo image for UDP and the proxy image on
   the Docker node with the Docker check.
9. Bind TCP and UDP on the same port in a prototype of the UDP table.
10. Send a message of 65,521 bytes on an unordered WebRTC data channel from
    the browser to pion. Send the same message from pion to the browser.
    Record the settings of the channel `udp` that each side sees
    (ND3).
11. Bundle the transpile worker as ESM with the task `web`. Load the four
    core modules from `../vendor/` with `compileStreaming`.
12. Select the HTTP path of decision 4. Make a prototype of each candidate.
    For each candidate, record these items:
    - the results of PX16, PX20, PX28 to PX30 and CR9
    - the time of 1,000 requests
    - the memory after 1,000 requests
    - the size of the code
13. Record the exit codes 0, 1 and 3 of a Rust `wasm32-wasip2` command
    component on runwasi and through the shim. Record if
    `exit-with-code` works on the two (CO18).
14. Examine if the published binary of runwasi v0.6.1 has `panic = "abort"`.
    For a proxy component that sets no response, record what the client
    gets, the container state and the restart count (PX26).
15. Cancel 1,000 instances that JSPI suspended. Record the memory before and
    after garbage collection (PX24).
16. Run the pod worker in a worker with an opaque origin in Firefox and
    Safari. Send a `WebAssembly.Module` to it with `postMessage`
    (decision 13).
17. On a Docker node, send a client request that NetworkPolicy denies.
    Record the error code and the time until it fails (CR8). This item is a
    deferred test.
18. Get the Rust test images onto a Docker node without internet. Select
    access to ghcr.io or an import step in the Docker check, as `IMPORT=1`
    does for busybox (section 10.2).

### 9.2 Results of phase 0

`docs/wasi-sockets-poc/run.sh` gives these results. The commands `browser`,
`proxy`, `opaque` and `webrtc` of `run.sh` run in headless Chrome 153 on
Linux x86-64. The command `udptable` runs Go for `js/wasm` in Node.js. The
command `runwasi` runs the test components of `docs/wasi-sockets-poc/components/`
with the published `containerd-shim-wasmtime` v0.6.1 and containerd 2.4.2.
It runs without kubelet. So it records the exit status of the task, not the
pod status and not the restart count. The command `docker` runs
`docs/wasi-sockets-poc/docker/checks.sh` on a Docker node that joined with
the Docker check. That node runs kubelet, so it records the pod status and
the restart count. The test host has cgroups v1 and nested Docker: the
Docker check needs `--privileged` and `OOM_WORKAROUND=1` there. The
workflow `.github/workflows/wasi-sockets-poc.yaml` runs the command `docker`
again on a GitHub runner with Ubuntu, Linux 7.0, cgroups v2 and IPv6. That
runner needs two changes before the join: the sysctl
`kernel.apparmor_restrict_unprivileged_userns=0` and the kernel module
`br_netfilter`. Without the sysctl, the node agent cannot make its user
namespace. Without the module, flannel does not start on the node.

| Item | Result | Effect on the design |
| --- | --- | --- |
| 7, PX15 | `create-tcp-socket` and `create-udp-socket` give a socket. `start-bind` and `start-connect` give `access-denied`. `resolve-addresses` gives `permanent-resolver-failure`. | PX15 uses these results. |
| 7, PX21 | After an instance traps, the client gets no response. The connection closes. The container continues to run. | PX21. |
| 7, PX27 | After an error code as the response, the client gets no response. The connection closes. | PX27. |
| 7, PX16, PX28 | `Cookie`, `User-Agent` and `Origin` arrive at the component. Two `Set-Cookie` headers arrive at the client. | PX16 and PX28 stay. |
| 7, PX30, PX31 | hyper sends `date`. For a body without `Content-Length`, it sends `transfer-encoding: chunked`. A response with 204 has only `date`. The status code 599 arrives. | The tab node sends the same header names (PX31). |
| 7, PX11 | The environment contains the variables of the container spec, for example `PATH` and `HOSTNAME`, and `REQUEST_ID`. | PX11 stays. |
| 7, PX3, PX32 | A value that does not parse gives `0.0.0.0:8080`. Port 0 gives an ephemeral port of the kernel. | PX3 and PX32 stay. |
| 7, PX33 | The IP 192.0.2.7 gives "Address not available (os error 99)". The task exits with status 137. | The tab node gives the same status. |
| 7, PX4 | On the GitHub runner, the proxy component on `[::]:8080` runs without a restart and answers on the IPv4 pod IP. On the test host without IPv6, `[::]:8080` gives "Address family not supported by protocol" and a restart loop with status 137. | PX4 stays. |
| 7, CO11, CR6 | A component with an import that the linker does not have does not start. The log names the interface, for example `wasi:http/types@0.2.12`. The task exits with status 137. A command component with `wasi:http` gets this result. | CO11, CR6. |
| 7, CO3, CO4 | On the Docker node, the entrypoint `/core.wasm#go` calls the export `go`, and the pod ends with `Completed`. Without `#go`, runwasi looks for `_start`: "component does not have exported function", status 137, reason `Error`. | CO3 and CO4. |
| 7, NL1 | On the Docker node, a command component finds `kubernetes` and `kubernetes.default.svc.cluster.local`: 10.96.0.1. | NL1 stays. |
| 7, CR2, CR7 | On the Docker node, a client request to a name that does not resolve gives `DNS-error` with the rcode "address not available". A ClusterIP port without a Service gives `connection-refused`. On the GitHub runner, this request has no response after 30 seconds. | CR2 and CR7 stay. |
| 7, CO11, CR6, 13 | On the Docker node, the pods with `exit-with-code` and with `wasi:http` in a command component end with status 137 and the reason `Error`. `exit(3)` gives the exit code 1. | CO11, CR6 and CO18. |
| 13 | `std::process::exit` of Rust gives 0 for 0, 1 for 1 and 1 for 3. Rust 1.97 imports only `exit`. A component with an import of `exit-with-code` does not link (status 137). | CO18: exit codes 0 and 1 only. |
| 14 | If `handle` sets no response, the client gets no response. The task then exits with status 139. The published binary does not continue after the panic. On the Docker node, the container ends with 139 and the reason `Error`. kubelet starts it again, with the restart count 1. `REQUEST_ID` then starts at 0 again. A trap and an error code cause no restart. | PX26. |
| 1 | In Chrome 153, a module worker transpiles the command component and the proxy component. Firefox and Safari: not examined. | Phase 0 ends without Firefox and Safari. |
| 2 | The first transpiler run takes 393 to 427 ms, with the load of the transpiler from a local server. A component of 3.4 MB takes 79 to 83 ms. A component of 4.4 MB takes 135 to 165 ms. A component of 12.0 MB from componentize-js takes 593 to 614 ms. | Open question 1: the time in Chrome is far below 10 seconds. |
| 2 | The generated JavaScript of the proxy component has 785,828 bytes. It contains the runtime of jco for JSPI. | The cache of decision 2 keeps it one time for each key. |
| 3 | The pod worker loads the generated JavaScript from a `Blob` URL. It runs the command component with `WASIShim`. The JavaScript has no bare module names. | Section 8.2 stays. |
| 4 | `site/page.html` and `site/terminal.html` have no Content Security Policy. The service worker `web/proxy-sw.js` has only the scope `tabernetes-proxy/`. The headers of the published site: not examined. | |
| 11 | esbuild bundles the transpile worker as ESM only with `--external:node:*`. jco-transpile has dynamic imports of `node:fs/promises` for Node.js. The bundle has 652,619 bytes. It loads the four core modules from `../vendor/` with `Content-Type: application/wasm`. | Section 8.2 gets the flag. |
| 13 | In the shim, `exit(3)` of Rust gives 1. A component that calls `exit-with-code(3)` gives 3. | CO18: the pod worker must not give `exit-with-code`. |
| 12 | Two prototypes in `docs/wasi-sockets-poc/browser/src/`: `http-own.js` (a `wasi:http` of Tabernetes) and `http-shim.js` (objects for the shim). The two give the same results for PX16, PX21, PX26 to PX30 and CR9. | |
| 12 | The prototype for the shim must replace the globals `Headers` and `Response`. It must also wrap `method`, `ResponseOutparam.set` and `FutureIncomingResponse.prototype.get`, and put the error code into the text of an `Error`. | Decision 4: the `wasi:http` of Tabernetes. |
| 12 | A response body of 17 MiB: the `wasi:http` of Tabernetes fails the write after 16 MiB, in 98 ms. The shim keeps all 17 MiB, in 833 ms. | PX20. |
| 12 | 1,000 requests in a sequence take 1.77 ms (own) and 1.79 ms (shim) each. After garbage collection, the browser freed all 1,014 instances of each prototype. | CO7. |
| 12 | Minified size: 5,114 bytes (own) and 12,733 bytes (shim with the wrappers). | |
| 5 | 16 requests that wait from 800 ms down to 50 ms end in the opposite sequence. 20 requests that wait 1 second end after 1,040 ms. | PX8. |
| 6 | Not examined with 10,000 requests. In item 12, the browser freed 1,000 instances. | Phase 0 ends without this item. |
| 15 | One renderer process of Chrome 153 has approximately 125 Wasm memories. The next instantiation fails with "Out of memory: Cannot allocate Wasm memory for new instance". Two pod workers share this limit: 100 and 25. | PX34, a new risk in section 12, open question 2. |
| 15 | A cancel that only clears the timers frees none of 125 suspended instances. After it, each new instantiation fails. | Section 8.6. |
| 15 | A cancel that continues the suspended call with an exception frees all 100 instances, in each of three rounds. | Section 8.6, step 2. |
| 9 | `docs/wasi-sockets-poc/udptable/` binds TCP in the in-process network and UDP in a UDP table on `10.244.0.2:53`. The in-process network alone gives "Address already in use". Ephemeral ports start at 32768 for each IP. A queue of 256 KiB keeps 256 datagrams of 1,024 bytes. | UD1, UD3 to UD6. |
| 10 | Chrome 153 and pion v4.2.26 each open a channel `udp`. The other side sees `ordered: false` and `maxRetransmits: 0` for each channel. Messages of 65,521 bytes and of 65,537 bytes arrive in the two directions. Chrome gives `sctp.maxMessageSize` 262,144. | ND3 and ND5 stay. |
| 8 | On the Docker node, the echo component answers through the Services `echo-tcp` (TCP) and `echo-udp` (UDP). The Rust standard library on `wasm32-wasip2` has no `TcpStream::try_clone`. | Section 10.1. |
| 17 | On the GitHub runner, an egress policy that allows only DNS gives `connection-refused` after 134 seconds. Without it: status code 200. The kernel stops the connect after its SYN retries. wasmtime then gives `connection-refused` (fact 20). | CR8: `connection-refused` after `synTimeout` (127 seconds). On the tab node, a deferred test (decision 16). |
| 18 | The Docker check imports the images from the Docker of the host with `ctr images import`, as `IMPORT=1` does. The pods use `imagePullPolicy: Never`. | Section 10.2: the import step. |
| 16 | In Chrome 153, a module worker from a `data:` URL has the origin `null`. A `WebAssembly.Module` from the page arrives through `postMessage` and runs. IndexedDB and `caches` throw `SecurityError`. A `fetch` to the origin of the page fails. Firefox and Safari: not examined. | Decision 13 stays. Phase 0 ends without Firefox and Safari. |

## 10 Tests

### 10.1 Test images

The mirror gets these images, in Rust. The crates are in
`wasm-images/rust/`. `wasm-images/build.sh` builds them for
`wasm32-wasip2` (the kind `component` in `wasm-images/images.txt`). Each
image name starts with `ghcr.io/se-wo/tabernetes/`.

| Image | Contents |
| --- | --- |
| `wasi-test-cmd` | A command component. It writes its arguments, its environment, a file of a volume and stdin. It writes a file, looks up a name and exits with a code. Environment variables select each part. |
| `wasi-test-exitcode` | A command component with an import of `exit-with-code` (CO18). |
| `wasi-test-cmdhttp` | A command component with an import of `wasi:http` (CR6). |
| `wasi-test-core` | A component without the two exports. It exports the function `go` (CO3, CO4). |
| `wasi-test-both` | A component with the export `wasi:cli/run` and then the export `wasi:http/incoming-handler` (CO2). |
| `wasi-test-bothrev` | The same component with the two exports in the opposite sequence (CO2). |
| `wasi-test-wasi03` | A command component with an import of `wasi:clocks/monotonic-clock@0.3.0` (CO11, CO12). |
| `wasi-test-echo` | An echo server for TCP, or for UDP with `PROTO=udp`. |
| `wasi-test-proxy` | A proxy component. The path of the request selects the behavior. The path `/context` shows its context. The path `/fetch/<URL>` sends a client request. |

One proxy component has the two functions that phase 0 had in one component.
Thus the mirror has one proxy image, not two.

The images are on ghcr.io and in the mirror of the page. A push to `main`
copies them to ghcr.io (`.github/workflows/docker-check.yaml`). A Docker node
without a proxy cannot pull them (section 4.4). The step `wasi-images` of the
Docker check imports them into the node with `ctr images import` (section
9.2, item 18). The step takes the `.wasm` file of each image from the
mirror. It builds an image with the same name and the same entrypoint in the
Docker of the host.

### 10.2 Tests on a Docker node

The Docker check runs the tests of the column "Docker". Each step has a
script and a manifest file in `docs/docker-node-check/`, for example
`wasi-command.sh` and `wasi-command.yaml`. `check.sh` runs the scripts. A
later package changes only the files of its step.

| Phase | Step | Contents |
| --- | --- | --- |
| 1 | `wasi-images` | The import of the test images of section 10.1. |
| 1 | `wasi-command` | The command components and the files. |
| 2 | `wasi-proxy` | The proxy components and the client requests. |
| 3 | `wasi-sockets` | TCP and name lookup. |
| 4, 5 | `wasi-udp` | UDP in a pod of the Docker node, and UDP between nodes. |

A step that needs NetworkPolicy writes SKIP until the nfqueue item of
section 4.4 closes. The Docker check records the result of each step in
`$OUT/<step>.txt`. A step of a later phase records the results of runwasi
and writes SKIP until the tab node has the parts of its phase.

The workflow `.github/workflows/docker-check.yaml` runs the steps `images`,
`join` and `wasi-*` on a GitHub runner. The workflow fails if a step writes
FAIL.

### 10.3 Tests for each requirement

The column "Nodes" gives the nodes for the test:

- "tab" is the tab node of the page.
- "worker" is a node worker.
- "Docker" is a Docker node with runwasi, through the Docker check.
- "Docker (deferred)" is a deferred test.

| Requirements | Test | Nodes |
| --- | --- | --- |
| CO1, CO5, FS1 | The command component writes its arguments, its environment and a file of a volume to stdout. It reads stdin. | tab, worker, Docker |
| CO18 | The command component exits with 0, 1 and 3. The pod shows the exit codes 0, 1 and 1. A component with `exit-with-code` gets the status of CO11. | tab, Docker |
| CO2 | A component with the two exports runs in the world of its first export. With `wasi:cli/run` first, the component gets the command world. Its import of `wasi:http/types` then gives the status of CR6. With `wasi:http/incoming-handler` first, the component gets the proxy world and answers requests. | tab, Docker |
| CO3, CO4 | A component without the two exports runs the function of the entrypoint. A second component without this function gets the status of phase 0. | tab, Docker |
| CO6, CO7 | A component that uses more memory than `limits.memory` gets `OOMKilled`. During one request, the counted memory increases by the memory of the instance. After the response, it decreases by the same number. | tab |
| CO8 | Two pods of the same image cause one transpiler run. A second entrypoint causes a second run. | tab, worker |
| CO9 | During the transpiler run of a large component on the page, the terminal shows each typed character immediately. On a node worker, a readiness probe of a pod of that node continues to give correct results. | tab, worker |
| CO10 | The test removes `WebAssembly.Suspending`. A component pod then gets `CreateContainerError` with the cause. | tab |
| CO11, CO12 | A component with a WASI 0.3 import gets the status of phase 0 with the name of the import. | tab, Docker |
| CO13 | All current tests of `tabnode_wasi_test.go` give correct results. | tab |
| CO14 | A unit test makes sure that the page and the Go thread load no generated JavaScript. | tab |
| CO15, CO16 | A component with a name that contains a quotation mark gets `CreateContainerError`. | tab |
| CO17, CO19 | A component accepts a TCP connection and calls `read` in a loop without a wait. The client sends data 1 second after the connection. The data arrives at the component in less than 1 second after the send. The mode `poll` gives the time from `accept` to the data: less than 2,000 ms (runwasi: 999 ms). UDP is not available in phase 3 (section 9). | tab |
| FS2, FS3 | The command component writes to a read-only volume and gets an error. It writes to another volume, and a restart shows the old file. | tab, Docker |
| FS4 | A volume of 65 MiB gives the same text for a component and for a module. | tab |
| PX1, PX4, PX16 | `kubectl expose` and `wget -qO- <service>` get the response. A readiness probe with `httpGet` gives a correct result. | tab, worker, Docker |
| PX2, PX3 | A pod without the variable and a pod with an incorrect value listen on port 8080. | tab, Docker |
| PX4, PX32, PX33 | Pods with `[::]:8080`, with port 0 and with a foreign IP get the results of phase 0. | tab, Docker |
| PX5 | With `127.0.0.1:9000`, another pod gets `connection-refused`. A second container of the same pod gets the response. This container is a second proxy component that sends a client request to `127.0.0.1:9000`: on runwasi, each container of a pod with `runtimeClassName: wasmtime` is a WebAssembly container. A kubelet `httpGet` probe on port 9000 fails. | tab, Docker |
| PX6, PX11, PX13 | The context component writes its environment, its arguments and its preopened directories into the response. | tab, Docker |
| PX7 | The component increases a global counter and writes it into the response. Each response shows 1. | tab, Docker |
| PX8, PX9, PX10 | 20 requests at the same time go to a component that waits 1 second. On the tab node, all responses arrive in approximately 2 seconds. On a Docker node, they arrive in approximately 1 second. | tab, Docker |
| PX12 | 3 requests in a sequence get the `REQUEST_ID` values 0, 1 and 2. | tab, Docker |
| PX14 | The component writes to stdout and to stderr. `kubectl logs` shows no text from the instance. | tab, Docker |
| PX15 | The component calls each function of `wasi:sockets` and writes the results into the response. The results agree with phase 0. | tab, Docker |
| PX16, PX28 | A request with `Cookie`, `User-Agent` and `Origin` arrives with these headers. A response with two `Set-Cookie` headers arrives with them. | tab, Docker |
| PX17 | A response without `Content-Type` arrives without `Content-Type`. | tab, Docker |
| PX18, PX19, PX20 | A request body of 17 MiB gets the status code 413. A response body of 17 MiB gets the status code 500. A body of 1 MiB arrives without a change. | tab |
| PX21, PX22 | A request that causes a trap gives the result of phase 0. The next request gets a response. | tab, Docker |
| PX23, PX24, PX25 | A request that waits for 10 minutes stays open. A client that closes the connection sets the number of instances to 0. A client request of the instance then closes on the Go side. | tab |
| PX26 | A component that sets no response gives the client result, the container state and the restart count of phase 0. | tab, Docker |
| PX27 | A component that sets an error code gives the result of phase 0. | tab, Docker |
| PX29 | Requests with the method `PURGE`, with `TRACE` and a GET with a body arrive at the component without a change. | tab, Docker |
| PX30 | Responses with the status codes 204, 304 and 599 arrive with the same status code as on a Docker node. | tab, Docker |
| PX31 | A test compares the header names of the same response from a tab node and from a Docker node, for HTTP/1.1 and HTTP/1.0. Only the values of `Date` are different. | tab, Docker |
| PX34 | A unit test of the pod worker lets instantiation fail with "Out of memory". The request waits. After another instance ends, it gets its response. | tab |
| CR1 | The component gets a response from another Service by its name. | tab, worker, Docker |
| CR1, CR8 | A NetworkPolicy that denies the client request gives the error code and the time of phase 0. | tab, Docker |
| CR1, CR8 (Docker) | The step `wasi-proxy` adds a policy that denies the ingress of the server: the client request gets no response within 10 seconds. runwasi gives `connection-refused` after 134 seconds; the step does not wait for it (plan rule 5). Without `nft_queue` in the host kernel, the line is SKIP. | Docker |
| CR2, CR7 | A client request to `example.com` fails with `DNS-error`. A client request to `192.0.2.1` fails with `connection-refused`. | tab |
| CR3, CR4, CR5 | A test Service sends a redirect and a compressed body, and writes the headers that it receives. The component gets the redirect, the compressed body and no added headers other than `Host`. | tab, Docker |
| CR6 | A command component with an import of `wasi:http` gets the status of phase 0. | tab, Docker |
| CR9 | A unit test of the pod worker gives each error code in `fetched`. The component gets the same code. | tab |
| CR10 | The component discards a client request to a Service that does not answer. The Go side closes the connection. | tab |
| CR11 | A unit test with a short timer makes sure that the Go side gives `connection-timeout`. | tab |
| TC1, TC8 | The TCP echo pod gives answers through a Service. The end-to-end tests of phase 3 are in `web/test/e2e/wasi-sockets.test.mjs`. The unit tests of the Go side are `TestWasiTCPEcho` and `TestWasiTCPConnect` (`tabnode_wasi_tcp_test.go`). | tab, worker, Docker |
| TC2, TC3, TC4, TC5, TC17 | A server on `127.0.0.1` gives `127.0.0.1` as `local-address`. A client in the same pod connects and sees `127.0.0.1` at the two ends. A client in another pod gets `connection-refused` from `connect`. The unit tests `TestListenPodLoopback` and `TestLoopbackDialFromPod` examine the Go side. | tab, Docker |
| TC15, TC16 | A kubelet `tcpSocket` probe of a server on `127.0.0.1` fails. `kubectl port-forward` to this server connects. The unit tests of `tabnode_loopback_test.go` examine each path of section 8.11, and `TestProxyLoopback` examines PX5. A gRPC probe of a row fails after its timeout, as the kubelet does. | tab, Docker |
| TC6, TC7 | A bind to `::` gives no error. A connection from another pod to the pod IP gets `connection-refused`: wasmtime makes IPv6 sockets IPv6 only. On a Docker node, only a host with IPv6 gives a result (section 9.2, PX4). On a host without IPv6, the Docker check writes SKIP. The unit test of the Go side is `TestWasiTCPIPv6`. | tab, Docker |
| TC6, TC7 (Go side) | An IPv6 socket gets no reservation in the table of ports. For port 0, it gets a port from 32768 to 60999 from a counter. `TestWasiTCPIPv6` makes sure of this. | tab |
| TC9 | A client that connects before it binds has a local port from 32768 to 60999. The unit tests `TestReservePort` and `TestDialClusterFrom` examine the table of the ports in use. On runwasi, a client to a Service shows the ClusterIP as its remote address (rule 2 of section 8.3.2). | tab, Docker |
| TC10 | A unit test with a clock that the test controls: a denied client gets `timeout` after `synTimeout`. A real wait of 127 seconds is not permitted (`wasi-sockets-plan.md`, rule 5). The unit test is `TestWasiTCPPolicyTimeout`. `TestWasiTCPFullQueue` makes sure that a listener with a full queue also gives `timeout`. | tab |
| TC10 (Docker) | The step `wasi-sockets` adds a policy that denies the ingress of a TCP echo server: a component client has no answer and no error after 10 seconds, and the server sees no connection. runwasi gives `timeout` after 127 seconds; the step does not wait for it. Without `nft_queue` in the host kernel, the line is SKIP. | Docker |
| TC11 | A client to a closed port gets `connection-refused`. The unit test of the Go side is `TestWasiTCPRefused`. | tab, Docker |
| TC12 | A unit test sends 10 MB to a server that does not read. The buffer of the Go side for this connection stays at 256 KiB or less. The unit test is `TestWasiTCPCredit`. | tab |
| TC13 | The client closes its send direction. The server reads the end of the stream and sends its answer. | tab, Docker |
| TC14 | After `kubectl delete pod --grace-period=0 --force` of the server, the client gets the end of its connection. The unit test of the Go side is `TestWasiTCPStop`. At the stop, the Go side closes each connection at once. It does not write the bytes of `data` that it did not write yet. After `closed` from the pod worker, it writes them first (`TestWasiTCPClosedDrains`). | tab |
| TC18, TC19, TC20, TC21 | The component does a second bind, a bind to a foreign IP, an IPv6 connect to an IPv4 address and a backlog of 0. On runwasi, a second bind without a listener gives no error. With a listener, it gives `address-in-use` (rule 3 of section 8.3.2). The other calls give the error codes of fact 12. | tab, Docker |
| TC18, TC19 (Go side) | `TestWasiTCPAddressInUse` and `TestWasiTCPNotBindable`. `listen` on a socket that is not bound, a second `bind` and a second `connect` give `invalid-state`. Since phase 4, `bind` and `connect` with the protocol `udp` make a UDP socket (rule 1 of section 8.3.3, `TestWasiUDPEcho`, `TestWasiUDPConnect`). | tab |
| TC22 | The component sets and reads each socket option. On a tab node, the values agree. On a Docker node, all options other than the buffer sizes agree (section 11). The defaults of runwasi: keep-alive off, 7,200 s, 75 s, count 9, hop limit 64, buffers 65,536 and 8,192 bytes. An idle time of 1.5 s gives 2 s. The value 0 gives `invalid-argument`. | tab, Docker |
| NL1, NL2 | A component finds a Service by its short name. On runwasi, the name `localhost` gives `::1` and then `127.0.0.1` (section 8.3.2, rule 11). The unit test of the Go side is `TestWasiTCPLookup`. It also makes sure that the hostname of the pod gives the pod IP. | tab, worker, Docker |
| NL3 | The name `example.com` fails with `name-unresolvable`. The end-to-end test uses the mode `client` of the echo image, which writes the name of the error code. A name with characters outside ASCII gives `invalid-argument` (section 11). The unit test of the Go side is `TestWasiTCPLookup`. | tab |
| TC5, TC17 (pod worker) | A unit test with a fake Go side (`web/test/tcp.test.mjs`). A socket on `127.0.0.1` shows `127.0.0.1` with the port of `bound`. Its accepted connections show `127.0.0.1` at the two ends. A socket on `0.0.0.0` shows the addresses of `accepted`. A connection to a ClusterIP shows the ClusterIP as its remote address, with the local port of `connected`. | tab |
| TC6, TC20, TC21 (pod worker) | A unit test: an IPv6 socket sends `bind` with `::` and the family `ipv6`. The wrong family and an IPv4-mapped address give `invalid-argument` without a message. As in wasmtime, multicast, broadcast, and in `connect` the unspecified address and port 0, also give `invalid-argument`. A backlog of 0 gives `invalid-argument`. | tab |
| TC21, TC22 (pod worker) | A unit test: `listen` sends the backlog 128 (the default of wasmtime), or the value of `set-listen-backlog-size` within 1 to 4096. Each socket option has the default of runwasi, keeps its value and sends no message. As on runwasi, the keep-alive idle time goes up to whole seconds. A buffer size of 1 gives 1152 (receive) or 2304 (send). | tab |
| TC12, TC13 (pod worker) | A unit test: the pod worker never sends more than 256 KiB of `data` without `credit`. It sends `credit` for the bytes that the component read, at 64 KiB or when its buffer is empty. `shutdown` sends the message. After `send`, writes give `closed`. After `receive`, reads give `closed`. `data` with 0 bytes gives `closed` after the bytes before it. | tab |
| Rule 8, rule 9 (pod worker) | A unit test: after `error`, the reads first give the bytes before it. Then one read or write gives `last-operation-failed`, and the two streams then give `closed`. The drop of a socket sends `closed`, also after an error answer. The drop of a listener sends `closed` for each connection in its queue. `accepted` after the drop gets `closed`. | tab |
| Rule 9 (pod worker) | A unit test: after `closed` from Go, reads and writes give `last-operation-failed` with the error code of `closed` (else `connection-aborted`). Socket calls give `invalid-state`, and the drop sends no `closed`. After a `bind` that failed, the next `bind` or `connect` sends `closed` for the old ID and uses a new ID. | tab |
| TC1 to TC22 (pod worker) | A unit test: a call of `start-bind`, `start-connect` or `start-listen` while one of these operations is in progress gives `concurrency-conflict`, as in wasmtime. Other calls in the wrong state give `invalid-state` or `not-in-progress` (`tcp.wit`). | tab |
| NL1, NL2, NL3 (pod worker) | A unit test (`web/test/lookup.test.mjs`): an IP literal gives its address without a message. A correct name has 1 to 253 characters and labels of 1 to 63 ASCII letters, digits, `-` or `_`. A dot at the end is permitted. Another name gives `invalid-argument` without a message. A correct name sends `lookup`. | tab |
| NL3 (pod worker) | A unit test: the error code of `addresses` comes from `resolve-next-address` one time. Then the stream is empty. `addresses` for a dropped stream is discarded. | tab |
| CO17 (pod worker) | A unit test: 1,000 TCP reads without bytes, 1,000 calls of `check-write` that give 0, or 1,000 calls of `resolve-next-address` that give `would-block`, give a pause. A read with bytes, a `check-write` with credit, and `finish-connect`, `finish-bind`, `finish-listen` or `accept` without an error reset the count. | tab |
| UD1, UD16, UD17, UD18 | The Service `kube-dns` has 53/UDP and 53/TCP. `nslookup` over UDP and over TCP get answers from CoreDNS on the tab node. Unit tests: `TestUDPAndTCPSamePort`, `TestWasiUDPAddressInUse`, `TestUDPServiceTCPAndUDP`, `TestDNSOverUDP`. End-to-end test: `wasi-udp.test.mjs`. | tab |
| UD22 | A query over UDP for a name with 40 addresses gets an answer with the TC bit. The name is a Service without a selector, with an EndpointSlice of 40 addresses. The test does not change the Corefile. Unit tests: `TestDNSTruncated`, `TestNslookupTCP`. End-to-end test: `wasi-udp.test.mjs`. `nc -u` sends the query. | tab |
| AC3 | A unit test sends one query over UDP. `chargeDNS` charges one time. The unit test is `TestCoreDNSChargeUDP`. | tab |
| UD2, UD7, UD15 | The UDP echo pod gives answers through a Service. On runwasi and on the tab node, the answers come from the ClusterIP and the port of the Service, for a connected socket and for a socket without `stream` to an address. Unit tests: `TestWasiUDPEcho`, `TestUDPServiceTCPAndUDP`. End-to-end test: `wasi-udp.test.mjs`. | tab, worker, Docker |
| UD3, UD4 | Two pods bind to port 0 at the same time. Each pod gets port 32768. Unit tests: `TestUDPEphemeralPorts`, `TestWasiUDPEphemeralPort`. End-to-end test: `wasi-udp.test.mjs`. | tab |
| UD5, UD6 | A client sends 1,000 datagrams of 1,024 bytes to a server that does not read. The sender gets no error. The server then reads 256 datagrams. Unit tests: `TestUDPQueueFull`, `TestWasiUDPNoCredit`. End-to-end test: `wasi-udp.test.mjs`. runwasi keeps 455 (section 11). | tab |
| UD8, UD9 | A connected client sends to a port without a socket. On runwasi (wasmtime 36) and on the tab node (rule 7 of section 8.3.3), only the next `send` gives `connection-refused`, one time. This `send` sends nothing. `receive` does not give the error, also when it waits on its pollable. A socket without `stream` to an address gets no error. | tab, Docker |
| UD10, UD11 | A connected client sends to a Service without endpoints. The next `send` gives `connection-refused`. On a Docker node, the result depends on the host, as for UD12: kube-proxy has the rule `REJECT --reject-with icmp-port-unreachable` (fact 17), but on the GitHub runner the client gets no error and no answer. The Docker step accepts the two and records the result. | tab, Docker |
| UD12 | A client sends to a ClusterIP port without a Service. The client gets no error and no answer. On a Docker node, the result depends on the host, as for CR7 (section 9.2): no answer or `connection-refused`. The Docker step accepts the two and records the result. On the GitHub runner, the client gets no answer and no error. | tab, Docker |
| UD8 to UD12 (tests) | Unit tests: `TestUDPFact3Refused`, `TestWasiUDPRefused`, `TestWasiUDPRefusedOnWrite` (UD8, UD9), `TestUDPServiceNoEndpoints`, `TestUDPRouteRefuse` (UD10, UD11), `TestUDPServiceNoPort` (UD12). End-to-end test: `wasi-udp.test.mjs`, with the results of runwasi on the tab node. | tab |
| UD13 | The UDP echo pod sends to its own Service and gets its answer. On runwasi, the answer comes from the ClusterIP and the port of the Service. The unit test is `TestUDPServiceOwnPod`. End-to-end test: `wasi-udp.test.mjs`. | tab, Docker |
| UD14 | A datagram of 65,508 bytes fails with `datagram-too-large`. On runwasi, the `send` of this datagram gives the error. A datagram of 65,507 bytes arrives, and the next `send` works. The unit test is `TestUDPFact2DatagramSize`. End-to-end test: `wasi-udp.test.mjs`. Its lines of rules 2 to 7 are the lines of runwasi, with the differences of section 11. | tab, Docker |
| UD19 | `nc -u` sends a line to the UDP echo pod and receives it. Unit tests: `TestNslookup*`, `TestNcUDP*`. End-to-end test: `wasi-udp.test.mjs`. Also on a node worker. | tab |
| UD19 (phase 5) | `nslookup` over UDP between nodes: a tab pod to the pod IP of CoreDNS on a Docker node, and the default server (the ClusterIP of `kube-dns`) in a tab pod and in the terminal while CoreDNS runs only on the Docker node. The unit test of the default server is `TestNslookupDefaultServer`. | tab, Docker |
| UD19 (phase 5, other tests) | The Docker step `wasi-udp` has the line "UD19 (phase 5)", and a line for a Docker pod to CoreDNS on the tab node if CoreDNS runs there at that time (else a "facts:" line). `wasi-udp-nodes.test.mjs` has `nslookup` from a node worker to the pod IP of CoreDNS on the tab node. | tab, worker, Docker |
| UD20, UD21 | A UDP server on `127.0.0.1` receives from its own pod. A connected client in another pod gets `connection-refused`. On runwasi, the answer comes from `127.0.0.1:7`; on the tab node, from the pod IP (section 11). On both, the client in another pod gets the error on its second `send`. Tests: `TestUDPLoopback`, `TestWasiUDPLoopback`, `wasi-udp.test.mjs`. | tab, Docker |
| FL1 | A unit test sends from one client to two ClusterIPs with the same endpoint. The flow table has two flows. The unit test is `TestUDPFlowTuples`. | tab |
| FL6, FL7 | A unit test counts the calls of the NetworkPolicy engine. 10 datagrams and 10 answers of one flow cause one call. Unit tests: `TestUDPPolicyIngress`, `TestUDPPolicyProtocol`, `TestUDPPolicyOneDecision`. | tab |
| FL2 | A flow without answers is not in the flow table after 31 seconds. The unit test is `TestUDPFlowTimeoutNoAnswer`, with the clock `flowNow` (plan rule 5). | tab |
| FL3 | A flow with answers for 5 seconds is in the flow table after 100 seconds without datagrams. The unit test is `TestUDPFlowTimeoutStream`, with the clock `flowNow`. | tab |
| FL4 | One query and one answer: the flow is not in the flow table after 31 seconds. The unit test is `TestUDPFlowTimeoutAnswer`, with the clock `flowNow`. | tab |
| FL5 | A client sends one datagram each second to a UDP Deployment with 2 replicas. The test deletes the pod that answered. The client then gets answers from the other endpoint. The unit test is `TestUDPFlowEndpointGone`. End-to-end test: `wasi-udp-flows.test.mjs`. | tab |
| FL8, FL9 | A new policy denies an open flow. The next datagram does not arrive. The unit test is `TestUDPPolicyStrictMode`. End-to-end test: `wasi-udp-flows.test.mjs`. | tab |
| FL10 | With `sessionAffinity: ClientIP`, 10 sockets with different source ports in one client pod get answers from one endpoint. Without it, the endpoints are selected at random: both get datagrams, in no fixed order. The unit test is `TestUDPFlowAffinity`, with a fixed seed of the random source. End-to-end test: `wasi-udp-flows.test.mjs`. 10 `nc -u` at the same time give the 10 sockets. | tab |
| FL11 | With `internalTrafficPolicy: Local`, datagrams from a tab pod go only to endpoints on the same tab node. A Service without `Local` has endpoints on the tab node and on a node worker. Unit tests: `TestUDPFlowLocalPolicy` (one node), `TestUDPNodeLocalPolicy` (two nodes). End-to-end test: `wasi-udp-nodes.test.mjs` ("FL11: ..."), on the tab node and on the node worker. | tab, worker |
| FL12 | A policy denies a datagram. A new policy then allows it. The next datagram arrives in less than 5 seconds. Unit tests: `TestUDPFlowPolicyDeny`, `TestUDPPolicyDeniedNoFlow`. End-to-end test: `wasi-udp-flows.test.mjs`. | tab |
| FL13 | A unit test removes a pod. The flow table has no flow of its pod IP. The unit test is `TestUDPFlowReleaseIP`. | tab |
| ND1 | The tests with "worker" or "Docker" in this table. Each of these rows has a test, or a SKIP line with the reason in the Docker check. | worker, Docker |
| ND1 (where) | The Docker parts are in the step `wasi-udp` (function `udp_nodes` of `wasi-udp.sh`: one line for each row ND, IC3, UD19 and rule 7), in the step `wasi-proxy` (CR1, CR8) and in the step `wasi-sockets` (TC10). The parts on a node worker are in `wasi-udp-nodes.test.mjs`, `podlink_udp_test.go` and `tabnode_udp_nodes_test.go`. | worker, Docker |
| ND2 | UDP between pods on the page node and on a node worker. Unit tests: `TestUDPNodeSendPodIP`, `TestUDPNodeReceiveNodeIP`, `TestUDPLinkWorker` (the node worker side). End-to-end test: `wasi-udp-nodes.test.mjs` ("ND2: ..."), on the tab node and on the node worker. | tab, worker |
| ND3 | A unit test of the page and a unit test of the agent read the settings of the channel `udp`. The unit test of the page is `TestUDPLinkAttach`. The unit tests of the agent are `TestUDPLinkChannelSettings` and `TestUDPLinkChannelPeers`. | tab, Docker |
| ND3, ND4, ND5 | A tab pod sends a datagram of 65,507 bytes to a Docker pod. The Docker pod gets it. The Docker step `wasi-udp` sends 3 datagrams with the mode `udp-flood` (`SIZE` 65,507); the Docker pod must get at least one of them whole. | tab, Docker |
| ND3, ND4, ND5 (unit tests) | The header and the limit: `TestUDPChanHeader` (page), `TestUDPLinkTestVectors`, `TestUDPLinkExamination`, `TestUDPLinkFromPageDrops` (agent). `TestUDPLinkNetns` sends 65,507 bytes in the two directions through the kernel (by hand, `TABERNETES_NETNS_TEST=1`). | tab, Docker |
| ND6, ND9 | A denied tab pod and a denied Docker pod get no answers. A policy on a tab pod; the engine of the tab node decides: `TestUDPNodeEgressDenied`, `TestUDPNodeIngressPolicy`, the tests "ND6: ..." and "ND9: ..." of `wasi-udp-nodes.test.mjs`, and the lines ND6 and ND9 of the Docker step `wasi-udp`. | tab, worker, Docker |
| ND10 | A policy on a Docker pod; kube-network-policies on the Docker node decides: the line "ND10, ND17" of the Docker step `wasi-udp`. A deny test waits at most 10 seconds for "no answer". Without `nft_queue` in the host kernel, the line is SKIP. | tab, Docker |
| ND7, ND8 | A unit test of the page sends a datagram with a false source IP on the channel of a node. The page drops it. The unit test is `TestUDPLinkRoute`. | tab |
| ND11, ND20 | A unit test sends 2 MiB of datagrams to a node worker that sends no credit. The page drops the datagrams after 1 MiB. After a credit, datagrams go again. Unit tests: `TestUDPLinkCredits` (ND11), `TestUDPLinkWorker` (ND20). | tab, worker |
| ND12 | A unit test of the page and a unit test of the agent send to a WebRTC channel with a `bufferedAmount` of 2 MiB. Each drops the datagram. Unit tests: `TestUDPLinkBuffered` (page), `TestUDPLinkBufferedAmount` and `TestUDPLinkWriteWaitsQueueDrops` (agent). | tab, Docker |
| ND13, ND14, ND15 | A Docker pod sends to a tab pod and gets an answer from the tab pod IP. Through the Service of the tab pod, the answer comes from the ClusterIP. The tab pod sees the pod IP of the Docker pod. The Docker step `wasi-udp` has the line "ND13, ND14, ND15". | Docker |
| H8 (TCP), Docker pod to tab pod | Not a row of section 7.8: the same route and the TPROXY rule for TCP (`networking-policy.md`, H8). busybox `nc` on node-1 connects to a TCP server in a tab pod and gets its line. The Docker step `wasi-udp` has the line "H8 (TCP)". | Docker |
| ND13, ND14, ND15 (unit tests) | `TestPodLinkRulesUDP` (ND13), `TestParseOrigDst` (ND14), `TestUDPLinkFlowBothDirections`, and `TestUDPLinkNetns` (by hand). | Docker |
| ND16, ND18 | A tab pod sends to a Docker pod and to a Service with only a Docker endpoint, and gets the answers. The Docker step `wasi-udp` has the line "ND16, ND18", with busybox `nc -u` and the mode `udp-client`. Unit tests: `TestUDPLinkFlowBothDirections`, `TestUDPLinkNodeIPSource`, `TestBindTransparentUDPIPv4`. | tab, Docker |
| ND17 | A policy on the Docker node denies a second tab pod. The policy on the Docker pod permits one tab pod. The second tab pod gets no answer. The Docker step `wasi-udp` has the line "ND10, ND17" (SKIP without `nft_queue` in the host kernel). The unit test of the uid 65534 is `TestSocketAsType`. | tab, Docker |
| ND17 (note) | The engine of the tab node also evaluates the ingress policy of the destination (one call, section 8.8), so the line "ND10, ND17" does not show which of the two dropped the datagram. | tab, Docker |
| ND19 | A unit test of the agent makes sure that a flow without answers closes after 30 seconds. Unit tests: `TestUDPLinkFlowTimeouts`, `TestUDPLinkSharedSocketLastFlow`. | Docker |
| UDP between nodes, rule 7 of section 8.9.1 | A connected client to a port without a socket on another node gets no `connection-refused` (section 11). The unit test is `TestUDPNodeReceiveDrops`. End-to-end test: `wasi-udp-nodes.test.mjs` ("Rule 7, section 11: ..."). The Docker step `wasi-udp` has the line "Rule 7, section 11". | tab, worker, Docker |
| UD7, UD15 between nodes | A Service with its only endpoint on another node answers from the ClusterIP. The unit test is `TestUDPNodeServiceRemote`. End-to-end test: `wasi-udp-nodes.test.mjs` ("UD7, UD15: ..."). On a Docker node: the line "ND16, ND18" of the step `wasi-udp`. | tab, worker, Docker |
| Host traffic between nodes | `nc -u` in the terminal of the tab node to a pod on another node gets the answer. The source is the node IP. End-to-end test: `wasi-udp-nodes.test.mjs`. The Docker step `wasi-udp` has the line "Host traffic". It writes SKIP if the kernel of the Docker node has no `nft_socket` and no answer comes. | tab, worker, Docker |
| IC1, IC4, IC5 | `ping` to a pod IP gets echo replies. A policy without ICMP for the pod prevents them. Unit tests: `TestICMPPolicyEgressIngress`, `TestICMPPolicyPorts`. End-to-end test: `icmp.test.mjs`, also on a node worker. | tab, worker |
| IC2 | `ping` to the node IP gets echo replies. A pod with a default-deny egress policy gets no echo reply. The unit test is `TestICMPNodeIP`. End-to-end test: `icmp.test.mjs`, also on a node worker. | tab, worker |
| IC3 | `ping` to a pod on a Docker node shows that ICMP between nodes is not available. The unit test is `TestICMPOtherNode`: a pod IP and the node IP of a node worker, and a pod IP of a Docker node. End-to-end test: `icmp.test.mjs`, from the tab node to the node worker. | tab, Docker |
| IC3 (Docker) | The Docker step `wasi-udp` has the part on a Docker node: the line IC3, `ping -c 1` from a tab pod to a Docker pod. | Docker |
| IC6 | `ping` to a ClusterIP gets no echo reply. A pod IP of another node is not a pod of the tab node. The unit test is `TestICMPNoReply`. End-to-end test: `icmp.test.mjs`, also on a node worker. | tab, worker |
| IC7, IC8 | `README.md` contains the two texts. The test is in `icmp.test.mjs`. The unit tests `TestICMPPolicyPorts` (IC7) and `TestICMPEachRequest` (IC8) examine the behavior. | none |
| MS1 to MS6 | A unit test sends messages with a foreign socket ID, a size above the limit, `data` above the credit or a URL outside the cluster. The Go side drops each message and closes the socket or the request. A `bind` with a foreign IP gets `bound` with `address-not-bindable`, and the socket stays open (section 8.3.2). | tab |
| MS2 to MS4 (TCP) | The unit tests are `TestWasiTCPForeignID` (MS2), `TestWasiTCPNotBindable` (MS3) and `TestWasiTCPDataAboveCredit` (MS4). A `data` or a `shutdown` for a socket without a connection, and a `data` after `shutdown` of the send direction, also fail the examination (MS6). | tab |
| MS2 to MS4 (UDP) | The unit tests are `TestWasiUDPForeignID` (MS2), `TestWasiUDPNotBindable` (MS3) and `TestWasiUDPDatagramAboveCredit` (MS4). `data` and `shutdown` for a UDP socket also fail the examination (MS6, rule 1 of section 8.3.3). | tab |
| AC1 | A unit test sends 10 MB through a UDP Service and a TCP Service. The CPU of the container increases. The CPU of the control plane pods does not increase. The TCP part is `TestWasiTCPChargesCPU`. The UDP part is `TestWasiUDPServiceChargesCPU`: 10 MB through a UDP Service, and the answers back. | tab |
| AC2 | If the pod worker sends `cpu`, a component in a loop of CPU work shows CPU in `kubectl top pod`. | tab |

## 11 Differences from a Docker node

These differences stay after this design. `README.md` must show them.

| Item | Tab node | Docker node with runwasi |
| --- | --- | --- |
| Instances of a proxy component at the same time | A maximum of 16 | No maximum |
| Memory for new instances and pods | All pods and nodes of one browser tab share approximately 125 Wasm memories (section 14). A broker keeps 8 for new pods; proxy instances 2 to 16 wait up to 2 seconds for a grant (section 8.6). On a full tab, proxy requests wait with a log line, other pods exit with 137 or 128, a node worker shows "no Wasm memory". | The memory of the host |
| Instances of a proxy component on threads | One thread. An instance in a loop of CPU work stops the other instances and `cancel`. | Parallel tasks of tokio |
| A component in a loop of CPU work | It receives no messages. Only a stop of the container ends it. | The kernel stops it at the end of its time |
| Bodies of HTTP requests and responses | Complete blocks, a maximum of 16 MiB | Streams, no maximum |
| An instance after the client closes the connection | The pod worker discards it | It runs until `handle` returns |
| Client requests and name lookup to the internet | They fail | They work |
| A name with characters outside ASCII in `ip-name-lookup` | `invalid-argument` | wasmtime changes the name with IDNA, then looks it up |
| UDP in the tab node | No loss before a queue has no space | Loss is possible |
| `connection-refused` for UDP between nodes | Not available | Available |
| Socket options | They keep their values and have no effect | The kernel uses them. It can change the buffer sizes (Linux doubles `SO_RCVBUF`). For UDP, runwasi gives the hop limit 64 and the buffer sizes of the kernel divided by 2: on the GitHub runner, 524,288 bytes to receive and 106,496 bytes to send. |
| The connections that a listener keeps before an `accept` | The backlog and up to 128 more in the queue of the in-process network (`SOMAXCONN` of `net_fake.go`). Then a client waits. | The backlog and one more |
| A dial from a pod to its own socket on `127.0.0.1` through the pod IP or through a Service of the pod, also a UDP datagram | It connects, and the datagram arrives (section 8.11) | `connection-refused` |
| A bind to `127.0.0.1:P` and a bind to the pod IP with the same port P, TCP or UDP | `address-in-use`: the two IPs are one IP of the table of the ports in use | The two binds work, for TCP and for UDP (runwasi) |
| The datagrams that a UDP socket keeps before a receive | 256 KiB of payload (UD5) | `SO_RCVBUF` with the overhead of the kernel for each datagram. On the GitHub runner (`receive-buffer-size` 524,288), a server keeps 455 of 1,000 datagrams of 1,024 bytes. |
| A UDP socket on `0.0.0.0` that sends to `127.0.0.1` of its own pod | The answers come from the pod IP | The answers come from `127.0.0.1` |
| A UDP socket of the family `ipv6` on `::1` that sends to `::1` of its own pod | The `send` gives `remote-unreachable`, and nothing arrives: an IPv6 socket has no socket in the UDP table | The datagram arrives |
| A `send` of a connected UDP socket at once after a datagram that no socket can receive | The `send` works: the `error` message of the Go side comes later, and a later `send` gets `connection-refused` (rule 7 of section 8.3.3) | The `send` gets `connection-refused`: the kernel has the ICMP error already |
| UDP from a tab pod to a Service endpoint on the node IP of a Docker node (a `hostNetwork` pod) | The datagram is lost: the node agent drops destinations outside its pod CIDR | It arrives |
| A socket of a `hostNetwork` pod on `127.0.0.1` | It listens on the node IP without a row in the loopback table. Other pods can connect. | Only the host of the node can connect |
| The addresses of a connection that a socket on `0.0.0.0` accepts from a client of the same pod that used `127.0.0.1` | The pod IP | `127.0.0.1` |
| ICMP | Only on one tab node, each echo request examined | Between all nodes, only the first echo request examined |
| Writes of a WebAssembly container to a volume | They change only the copy in the worker. A restart does not show them. | They change the volume. A restart shows them. |
| Files of a WebAssembly container | A copy of a maximum of 64 MiB | The volumes, no maximum |
| CPU time of a component in `kubectl top` | Only from calls of imports and from waits. A loop without imports shows its time at its end. | The cgroup counts all time |
| `nslookup` to the default server (the ClusterIP of `kube-dns`) without a ready endpoint of `kube-dns` | The service proxy gives the answer (UD19, `kubeDNSProto` in `tabnode_coredns.go`). With a ready endpoint on any node, UDP as on a Docker node (phase 5). | ";; connection timed out; no servers could be reached", exit 1 |
| An answer of CoreDNS over UDP that is too large (UD22) | The header and the question with the TC bit, and no records | The TC bit and the records that fit |
| NodePort and hostPort for UDP with an endpoint on `tab` | Out of scope | Not checked: the fix of issue #61 is checked for TCP only |

## 12 Risks

| Risk | Effect | Action |
| --- | --- | --- |
| The transpiler is large (fact 10). | The first component pod of each Go thread loads approximately 2.5 MB more. | The transpile worker loads it only for the first component. The browser keeps the files in its HTTP cache for the other Go threads. |
| The transpiler run of a large component is slow. | The pod starts late. | The transpile worker keeps the Go thread free (CO9). Phase 0 measures the time. |
| The generated JavaScript contains names from the component. | A bad name can put code into the pod worker. With the origin of the page, the pod worker can use IndexedDB, Cache Storage and same-origin requests. | CO14 to CO16. The opaque origin of decision 13. The examination of messages (section 7.12). |
| A Content Security Policy can prevent code from a `Blob` URL. | Components cannot run. | The page sets no Content Security Policy now. Phase 0, item 4. |
| esbuild in the IIFE format makes `import.meta.url` empty. | The transpile worker cannot load the transpiler. | Section 8.2: ESM and a copy of the core modules to `../vendor/`. Phase 0, item 11. |
| `WASIShim` has the mark "(EXPERIMENTAL)" (fact 9). | A new version of the shim can change its options. | `web/package.json` fixes the version. Phase 1 tests the options. |
| The `poll` of the shim continues a ready pollable after `setTimeout(0)` (fact 9, fact 21). | A component that polls ready sockets does approximately 250 rounds each second. | Phase 1 measures it with the CO17 test. A later change can give the pod worker its own `poll`. |
| Go cannot compile components (fact 7). | The current test images in Go cannot use sockets. | The new test images are in Rust. `mise.toml` and CI get Rust. |
| Each request makes a new instance with a new memory. | The browser frees the memory only at garbage collection. Many requests can use too much memory. | PX9, CO7. Phase 0, items 6 and 15. |
| Chrome 153 gives one renderer process 125 Wasm memories. The page, the node workers and their pod workers share them (section 14). | 8 proxy containers with 16 requests each make the tab full. New components exit with 137, new modules with 128. A new node worker does not start. | PX34, section 8.6. A suspended instance continues with an exception. W2.4: 8 memories stay for starts for 2 s. |
| The memory of an instance that ended stays until the garbage collection of its pod worker. An idle pod worker collects its garbage late. | After a load, the tab stays full or almost full. New pods fail (section 14). | Chrome collects the garbage of a pod worker that cannot make a memory. A deletion of pods frees their memories. W2.4: `collect` on a full tab. |
| The Go thread moves the data of all sockets of pods. | Much network traffic of pods makes the control plane slower. This is the same reason as for the rejection of a TCP/IP stack in section 13, but only for traffic of pods. | The credits of section 8.4 set a limit to the memory. AC1 shows the time in the container. A later design can move bytes between workers with shared memory. |
| The tests of NetworkPolicy on a Docker node must have nfqueue in a rootless node. | Deferred tests cannot run. | Closed (W5.0). The step `netpol` of the Docker check shows nfqueue on the GitHub runner: a NetworkPolicy denies a connection on node-1 in 2 seconds. Without `nft_queue`: SKIP. Deferred tests can be PASS or FAIL lines. |
| A Docker node without a proxy has no internet (section 4.4). | The Docker check cannot pull the Rust test images. | Phase 0, item 18. |
| The host network namespace of a Docker node reaches tab pods since issue #61, checked for TCP only. | NodePort and hostPort for UDP with an endpoint on `tab` are not checked. | Out of scope. Section 11. |
| WASI 0.3 is near. jco-transpile already uses `preview3-shim`. | New components do not run on a tab node. | CO11 and CO12 give a clear text. A later design can add WASI 0.3. |
| The shim and wasmtime 36.0.10 have different versions of the `wasi:*@0.2.x` interfaces. | A component can link on one node and fail on the other. | CO11 gives the status of runwasi and the name of the import. |
| Old browsers have no JSPI (fact 14). | These browsers cannot run components. | CO10. Modules continue to run. |

## 13 Alternatives

| Alternative | Result | Reason |
| --- | --- | --- |
| Listen sockets for modules (WASI preview 1, `sock_accept`). | Rejected | runwasi gives no sockets to modules (fact 2). The same manifest then does not have the same results on a Docker node. |
| The socket extension of WasmEdge. | Rejected | The Docker node runs the wasmtime shim. A second shim makes the node image larger. Few toolchains use this extension. |
| WASIX with `@wasmer/sdk` (fact 18). | Rejected | It must have cross-origin isolation. Its network does not connect to the in-process network. runwasi does not run WASIX with the wasmtime shim. |
| A TCP/IP stack in user space (for example the netstack of gVisor) for IP packets. | Rejected | With this stack, the Go thread moves the data of all connections of a tab node through it. This also includes the connections of the control plane. A Docker node already has a Linux kernel. |
| ICMP sockets in WebAssembly pods. | Rejected | WASI has no ICMP. Images from registries for WebAssembly pods do not have `ping`. |
| UDP through the in-process network of Go. | Rejected | TCP and UDP cannot use the same port (fact 11). No policy examines the datagrams. |
| A change to the `net` package of Go. | Rejected | The project then must keep a patch of the standard library for each Go version. |
| One instance of a proxy component for all requests. | Rejected | runwasi makes a new instance for each request (fact 4). A component with state in global variables then has different results. |
| A transpiler on the Go thread. | Rejected | It stops the tab node for the complete time of the transpiler run. |
| One transpile worker in the page for all tab nodes. | Rejected | Node workers then must have a new channel to the page. The browser HTTP cache already prevents a second download. |
| Browser `Request` and `Response` objects for the shim. | Rejected | They remove headers, methods and status codes (fact 19). |
| Objects for the HTTP of the shim, without the rules of the browser. | Rejected | The pod worker must replace the globals `Headers` and `Response` and wrap four functions of the shim. The shim keeps a response body without a limit (section 9.2, item 12). |
| A `wasi:http` of Tabernetes with bodies in parts. | Later | Bodies in parts are a later design. |
| A parser of components before `generate`. | Rejected | It is 2.4 MB more (fact 10). CO15 examines the result of `generate`. |
| An examination of `127.0.0.1` sockets at `Accept`. | Rejected | The client sees a connection and then its end, not `connection-refused` (section 8.11). |
| Components that the mirror transpiles before publication. | Later | Pods can use images from other registries, so the transpile worker is necessary in all conditions. |

## 14 Open questions

1. How much time does the transpiler use for a component of more than
   10 MB?
   Phase 0 measures the time. The target is less than 10 seconds in Chrome
   on a laptop.
2. Is 16 the correct maximum of instances for PX9? All pod workers of a tab
   share approximately 125 Wasm memories (section 9.2, item 15). Phase 2
   must decide a limit for the tab and how the containers share it.

   Answer of phase 2 (package W2.3b). `web/test/e2e/wasi-memory.test.mjs`
   measures the numbers in headless Chromium 153 of Playwright 1.63, the
   browser of CI. A worker of the page makes Wasm memories until the browser
   refuses one. The number of these memories is the free memories of the tab.

   | Item | Wasm memories |
   | --- | --- |
   | An empty renderer process | 125 |
   | The tab node (the Go binary of the page, and one more) | 2 |
   | A node worker (its Go binary) | 1 |
   | The transpile worker of a Go thread, after its first component | 1 |
   | A command component that runs | 1 |
   | A module (WASI preview 1) that runs: the module and the shared memory of its sleeps | 2 |
   | A proxy container without requests: the instance of the link check, until garbage collection | 1 |
   | Each active instance of a proxy component | 1 |
   | The memory of an instance that ended | 1, until the garbage collection of its pod worker |

   - A module on a node worker decreases the free memories of the page by 2.
     So the page, all node workers and all their pod workers are in one
     renderer process, and they share one limit.
   - 8 proxy containers with 16 requests each (128 instances) made the tab
     full after 2.1 seconds. More requests waited (PX34). A new proxy
     container started and wrote the line of PX34 into its log. A new command
     component exited with 137 and the text of section 8.6. A new module
     exited with 128. A new node worker did not start: its Go binary got no
     memory, the node did not register, and only the status line of the page
     showed "stopped".
   - After the requests ended, the request of the new container waited 13.7
     seconds more. 5 and 30 seconds after the end, only 23 of 119 memories
     were free. The deletion of the containers freed all memories.
   - 160 requests in a sequence to one container decreased the free memories
     from 120 to 66. The pod worker then collected its garbage, and after 30
     seconds all memories were free.

   Decision: 16 stays the maximum of each container (PX9). The tab gets no
   limit of its own in phase 2. The rules of section 8.6 make a full tab
   visible: requests wait with a line in the log, other pods exit with a
   status and kubelet starts them again. Reasons:

   - The memories of the tab do not depend only on the active instances. The
     garbage of pod workers, the Go binaries and the transpile workers also
     use them. A limit for the active instances alone does not prevent a full
     tab.
   - A limit for the tab must have a broker in the page. Pod workers have
     opaque origins and are workers of different Go threads, so the broker
     must have new messages in both contract files. This is not a small
     change. Package W2.4 of `wasi-sockets-plan.md` does it.
   - A smaller maximum for each container does not prevent a full tab: 16
     containers with 8 instances also make it full.

   Answer of package W2.4. The broker of the page (`web/src/memory.js`) has
   the rules of section 8.6. The numbers come from
   `web/test/e2e/wasi-memory.test.mjs` and from tests with workers in a page,
   in headless Chromium 153 of Playwright 1.63:

   | Measurement | Result |
   | --- | --- |
   | A worker with 10 to 60 memories of ended instances makes one new memory, on a full tab | All its memories are free after 2 to 4 ms |
   | The same, on a tab with free memories | No memory is free after 3 seconds |
   | A `FinalizationRegistry` for the memories of ended instances, without a garbage collection | No callback after 5 seconds. The callbacks come with the garbage collection |
   | 60 requests in a sequence to one container, then `collect` without a full tab | 120 free before, 89 after the requests, 88 after `collect` |
   | The same, then `collect` on a full tab | 121 free after 1.5 seconds |
   | The full tab of W2.3b (8 proxy containers with 16 parked requests): the request of a new container after the end of the hold | Served after 0.6 to 3.7 seconds (without the broker: 12.7 and 13.7 seconds) |
   | The same, free memories 5 and 30 seconds after the end of the parked requests | 0 to 94, and 118 to 121 (without the broker: 0 to 23, and 23 to 38) |
   | 8 proxy containers, 16 clients each, 10 requests of 1 second each | Asks wait after 1.1 to 1.2 seconds, at a count of 117 of 125. A command component that started during the load ended with 0 after 3.0 to 3.4 seconds (3 runs). All 1,280 requests got their responses in 21 to 25 seconds |

   - `collect` frees the memories of ended instances only on a full tab. The
     refusal of the new memory starts the garbage collection of the worker
     (section 12). On a tab with free memories, nothing starts it. So 160
     requests in a sequence (one instance at a time, no asks) still free
     their memories only after approximately 30 seconds. The broker sends
     `collect` after `memory-full` and while asks wait, so it helps when the
     tab is full. The request stays in the code.
   - A `FinalizationRegistry` gives no earlier information than the garbage
     collection. The broker therefore counts an instance until its end, not
     until its garbage collection, and does not count the memories of ended
     instances.
   - The reserve of 8 memories keeps memories for starts while the asks wait
     less than 2 seconds. A longer overload, and the memories of ended
     instances, still make the tab full. Then the rules of section 8.6 apply:
     PX34, exit codes 137 and 128, and "no Wasm memory" for a node worker.
   - Decision: 16 stays the maximum of each container (PX9). The broker adds
     no wait to a start and no new failure. A command component does not ask
     the broker.
3. After phase 5, Docker pods can get UDP answers from CoreDNS on a tab
   node. Can CoreDNS then stay on the tab node? A later design must decide.

## 15 Sources

The author and the reviewers read these sources on 2026-11-13.

- runwasi v0.6.1, `crates/containerd-shim-wasmtime/src/instance.rs` and
  `http_proxy.rs`, and `Cargo.toml`:
  <https://github.com/containerd/runwasi/tree/containerd-shim-wasmtime/v0.6.1>
- wasmtime `main`, `src/common.rs` and `crates/cli-flags/src/lib.rs`, and
  wasmtime 36.0.10, `crates/wasi/src/preview1.rs`,
  `crates/wasi/src/sockets/mod.rs` and `crates/wasi-http/src/types.rs`:
  <https://github.com/bytecodealliance/wasmtime>
- Go `src/internal/syslist/syslist.go` and `src/net/net_fake.go`:
  <https://github.com/golang/go/tree/go1.27.3/src>
- TinyGo `targets/wasip2.json`:
  <https://github.com/tinygo-org/tinygo/blob/release/targets/wasip2.json>
- jco 1.42.0, jco-transpile 0.24.0 and preview2-shim 0.31.1 on npm:
  <https://www.npmjs.com/package/@bytecodealliance/jco>
- `wasi:sockets` `wit/tcp.wit`:
  <https://github.com/WebAssembly/wasi-sockets/blob/main/wit/tcp.wit>
- pion/sctp `association.go`:
  <https://github.com/pion/sctp/blob/master/association.go>
- `web-features` 3.46.0, feature `wasm-jspi`:
  <https://web-platform-dx.github.io/web-features-explorer/features/wasm-jspi>
- kube-network-policies v1.1.3, `pkg/network/packet.go` and
  `pkg/dataplane/controller.go`:
  <https://github.com/kubernetes-sigs/kube-network-policies/tree/v1.1.3>
- Linux `Documentation/networking/nf_conntrack-sysctl.rst`,
  `Documentation/networking/ip-sysctl.rst` and
  `net/netfilter/nf_conntrack_proto_udp.c` in the
  [repository of Linux](https://github.com/torvalds/linux)
- [`@wasmer/sdk` 0.19.1 on npm](https://www.npmjs.com/package/@wasmer/sdk)
- Tests in a worker of Chrome 153 for facts 19, 21 and 22, by the third
  reviewer.
