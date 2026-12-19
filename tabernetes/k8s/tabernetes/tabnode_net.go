package main

// The service proxy: kube-proxy and the cluster DNS of the tab. There is no
// real network in the wasm, only Go's in-process one, where a socket is an
// exact ip:port. So instead of iptables rules the proxy listens on every
// cluster IP and port of every Service (and on the node ports) and splices
// each connection to an endpoint. Names of services resolve from the same
// informer cache (resolve), which is what CoreDNS would answer.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	v1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
)

const (
	clusterDomain = "cluster.local"
	sliceIndex    = "service"
)

// serviceProxy is kube-proxy for the tab: it serves cluster IPs and node
// ports in the in-process network and resolves service names.
type serviceProxy struct {
	client   kubernetes.Interface
	services corelisters.ServiceLister
	slices   cache.Indexer
	synced   atomic.Bool
	kick     chan struct{}
	corefile atomic.Pointer[corefileState] // kube-system/coredns (tabnode_coredns.go)

	mu        sync.Mutex
	listeners map[string]*svcListener // by ip:port
	failed    map[string]string       // addresses that could not listen, by error
	sticky    map[string]*stickyEP    // sessionAffinity: service port and client IP
	rand      *rand.Rand              // picks endpoints and shuffles A records; tests seed it

	// The UDP Services (UD16, UD17). UDP has no listener: the flow table
	// (tabnode_flows.go) translates each new datagram with these targets.
	udpTargets   map[netip.AddrPort]*svcPort // by ClusterIP or node IP and port
	clusterIPSet map[netip.Addr]bool         // all ClusterIPs, for UD12

	flowTable

	restOnce sync.Once
	rest     *rest.Config
	restErr  error
}

// svcPort is what a listener forwards to.
type svcPort struct {
	namespace, name string
	portName        string
	proto           v1.Protocol   // TCP or UDP; empty is TCP
	affinity        time.Duration // sessionAffinity ClientIP: how long a client sticks to an endpoint, 0 for none
	local           bool          // internalTrafficPolicy Local, on cluster IPs only
}

// stickyEP is the endpoint a client IP is bound to by sessionAffinity.
type stickyEP struct {
	addr string // ip:port of the endpoint
	last time.Time
}

type svcListener struct {
	ln     net.Listener
	target atomic.Pointer[svcPort]
}

func newServiceProxy(client kubernetes.Interface) *serviceProxy {
	s := &serviceProxy{
		client:    client,
		kick:      make(chan struct{}, 1),
		listeners: map[string]*svcListener{},
		failed:    map[string]string{},
		sticky:    map[string]*stickyEP{},
		rand:      rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64())),
	}
	return s
}

// run watches services and endpoint slices until ctx ends.
func (s *serviceProxy) run(ctx context.Context) {
	s.watchCorefile(ctx)
	factory := informers.NewSharedInformerFactory(s.client, 0)
	svcInformer := factory.Core().V1().Services()
	sliceInformer := factory.Discovery().V1().EndpointSlices().Informer()
	if err := sliceInformer.AddIndexers(cache.Indexers{sliceIndex: func(obj any) ([]string, error) {
		es := obj.(*discoveryv1.EndpointSlice)
		if svc := es.Labels[discoveryv1.LabelServiceName]; svc != "" {
			return []string{es.Namespace + "/" + svc}, nil
		}
		return nil, nil
	}}); err != nil {
		fmt.Fprintln(os.Stderr, "service proxy:", err)
		return
	}
	s.slices = sliceInformer.GetIndexer()
	s.services = svcInformer.Lister()
	kick := func() {
		select {
		case s.kick <- struct{}{}:
		default:
		}
	}
	svcInformer.Informer().AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(any) { kick() },
		UpdateFunc: func(any, any) { kick() },
		DeleteFunc: func(any) { kick() },
	})
	// FL5: an endpoint that leaves the EndpointSlices of its Service ends
	// its UDP flows.
	sliceInformer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(any) { s.pruneFlows() },
		UpdateFunc: func(any, any) { s.pruneFlows() },
		DeleteFunc: func(any) { s.pruneFlows() },
	})
	factory.Start(ctx.Done())
	if !cache.WaitForCacheSync(ctx.Done(), svcInformer.Informer().HasSynced, sliceInformer.HasSynced) {
		return
	}
	s.synced.Store(true)
	kick()
	for {
		select {
		case <-ctx.Done():
			s.mu.Lock()
			for addr, l := range s.listeners {
				l.ln.Close()
				delete(s.listeners, addr)
			}
			s.mu.Unlock()
			return
		case <-s.kick:
			s.sync()
		}
	}
}

// sync opens a listener for every TCP cluster IP and node port and closes
// the ones of services and ports that are gone. The UDP ports go to the
// targets of the flow table; the flows of ports and endpoints that are gone
// end (FL5).
func (s *serviceProxy) sync() {
	s.syncPorts()
	s.pruneFlows()
}

func (s *serviceProxy) syncPorts() {
	services, err := s.services.List(labels.Everything())
	if err != nil {
		return
	}
	want := map[string]svcPort{}
	wantUDP := map[netip.AddrPort]*svcPort{}
	cips := map[netip.Addr]bool{}
	for _, svc := range services {
		if svc.Spec.Type == v1.ServiceTypeExternalName {
			continue
		}
		for _, ip := range clusterIPs(svc) {
			if a, err := netip.ParseAddr(ip); err == nil {
				cips[a.Unmap()] = true
			}
		}
		for _, p := range svc.Spec.Ports {
			proto := p.Protocol
			if proto == "" {
				proto = v1.ProtocolTCP
			}
			if proto != v1.ProtocolTCP && proto != v1.ProtocolUDP {
				continue // SCTP has no place in the tab node
			}
			t := svcPort{namespace: svc.Namespace, name: svc.Name, portName: p.Name, proto: proto}
			if svc.Spec.SessionAffinity == v1.ServiceAffinityClientIP {
				t.affinity = 10800 * time.Second // the default of kube-proxy
				if c := svc.Spec.SessionAffinityConfig; c != nil && c.ClientIP != nil && c.ClientIP.TimeoutSeconds != nil {
					t.affinity = time.Duration(*c.ClientIP.TimeoutSeconds) * time.Second
				}
			}
			tc := t
			tc.local = svc.Spec.InternalTrafficPolicy != nil && *svc.Spec.InternalTrafficPolicy == v1.ServiceInternalTrafficPolicyLocal
			if proto == v1.ProtocolUDP {
				udpTargetsOf(svc, p, tc, t, wantUDP)
				continue
			}
			for _, ip := range clusterIPs(svc) {
				want[net.JoinHostPort(ip, strconv.Itoa(int(p.Port)))] = tc
			}
			if p.NodePort > 0 && (svc.Spec.Type == v1.ServiceTypeNodePort || svc.Spec.Type == v1.ServiceTypeLoadBalancer) {
				// The node IP, and localhost: on a real node, a node port
				// answers on every address, and "proxy <port>" of the page
				// opens localhost ports.
				for _, ip := range []string{tabNodeIP, "127.0.0.1"} {
					want[net.JoinHostPort(ip, strconv.Itoa(int(p.NodePort)))] = t
				}
			}
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.udpTargets, s.clusterIPSet = wantUDP, cips
	now := time.Now()
	for k, st := range s.sticky {
		if now.Sub(st.last) > 24*time.Hour { // the longest timeout of the API; pick checks the real one
			delete(s.sticky, k)
		}
	}
	for addr, l := range s.listeners {
		if _, ok := want[addr]; !ok {
			l.ln.Close()
			delete(s.listeners, addr)
		}
	}
	for addr := range s.failed {
		if _, ok := want[addr]; !ok {
			delete(s.failed, addr)
		}
	}
	for addr, t := range want {
		if l := s.listeners[addr]; l != nil {
			l.target.Store(&t)
			continue
		}
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			// Log once per address, sync runs on every service change.
			if s.failed[addr] != err.Error() {
				fmt.Fprintf(os.Stderr, "service proxy: %s/%s: %v\n", t.namespace, t.name, err)
				s.failed[addr] = err.Error()
			}
			continue
		}
		delete(s.failed, addr)
		l := &svcListener{ln: ln}
		l.target.Store(&t)
		s.listeners[addr] = l
		go s.serve(l)
	}
}

func clusterIPs(svc *v1.Service) []string {
	ips := svc.Spec.ClusterIPs
	if len(ips) == 0 && svc.Spec.ClusterIP != "" {
		ips = []string{svc.Spec.ClusterIP}
	}
	var out []string
	for _, ip := range ips {
		if ip != "" && ip != v1.ClusterIPNone {
			out = append(out, ip)
		}
	}
	return out
}

func (s *serviceProxy) serve(l *svcListener) {
	for {
		c, err := l.ln.Accept()
		if err != nil {
			return
		}
		client := ""
		if a, ok := c.RemoteAddr().(*net.TCPAddr); ok {
			client = a.IP.String()
		}
		go s.forward(c, *l.target.Load(), client)
	}
}

// endpoint is one address of a service port.
type endpoint struct {
	ip     string
	port   int32
	node   string
	pod    *v1.ObjectReference
	remote bool // on another node, out of reach of this instance
}

// forward connects c to an endpoint of t: one of all ready endpoints at
// random, as kube-proxy in iptables mode does, the ones on this node
// directly, the ones on other nodes (Docker, Web Workers) through the
// apiserver. Like kube-proxy it tries no other endpoint when that one cannot
// be reached (#133): c ends. forward serves only connections that do not
// dial through dialCluster; those pick their endpoint when they dial
// (dialService), so a refusing endpoint refuses the dial.
func (s *serviceProxy) forward(c net.Conn, t svcPort, client string) {
	eps, hasAny := s.endpointsAny(t)
	if len(eps) == 0 && hasAny {
		// internalTrafficPolicy Local without an endpoint on this node:
		// kube-proxy drops the SYN. The connection is already accepted, so
		// it stays silent until the client gives up.
		holdDropped(c)
		return
	}
	if len(eps) == 0 {
		c.Close() // like a REJECT rule of kube-proxy: no endpoints
		return
	}
	e := eps[s.pick(t, client, eps)]

	ctx, cancel := context.WithTimeout(context.Background(), endpointDialTimeout)
	defer cancel()
	up, err := s.dialEndpoint(ctx, e, nil)
	if err != nil {
		if !refused(err) { // a refusing endpoint is no fault of the proxy
			fmt.Fprintf(os.Stderr, "service proxy: %s/%s:%s: %v\n", t.namespace, t.name, t.portName, err)
		}
		c.Close()
		return
	}
	go pipeConns(c, up)
}

// holdDropped is a dropped connection for a client that the listener has
// already accepted: no answer and no close until the client closes, at most
// synTimeout, as long as a dropped SYN keeps a client waiting.
func holdDropped(c net.Conn) {
	// A timer, not a read deadline: it bounds the hold for every net.Conn,
	// also for one whose SetReadDeadline does nothing.
	t := time.AfterFunc(synTimeout, func() { c.Close() })
	defer t.Stop()
	io.Copy(io.Discard, c)
	c.Close()
}

// endpointDialTimeout bounds the dial of one endpoint by the service proxy:
// a port-forward through the apiserver can hang in its upgrade.
var endpointDialTimeout = 15 * time.Second

// dialService is the DNAT of kube-proxy for the host of the node: the
// terminal, the kubelet and hostNetwork pods (dialClusterSrc). If addr is a
// cluster IP or node port, it dials one endpoint, picked as forward picks
// it, with sessionAffinity for the client hostClient(src); ok is true. The
// dial fails as the endpoint fails: a refusing endpoint refuses the dial,
// with addr as its address, and no other endpoint is tried, as kube-proxy
// does not (#133). A service without endpoints refuses (the REJECT rule);
// one with internalTrafficPolicy Local and endpoints on other nodes only
// drops: the dial waits until ctx ends, then times out (the DROP rule "has
// no local endpoints"). Any other failure (the apiserver, a port-forward, an
// endpoint out of reach) is logged, as forward logs it, and the client gets
// what a kernel would report for addr: a timeout after endpointDialTimeout,
// else "no route to host", without the endpoint or the internal error.
// src is the source of a hostNetwork pod with a local port, else nil (the
// node IP).
func (s *serviceProxy) dialService(ctx context.Context, addr string, src *net.TCPAddr) (c net.Conn, ok bool, err error) {
	t, ok := s.target(addr)
	if !ok {
		return nil, false, nil
	}
	dst := literalTCPAddr(addr)
	eps, hasAny := s.endpointsAny(t)
	if len(eps) == 0 && hasAny {
		return nil, true, dropped(ctx, dst)
	}
	if len(eps) == 0 {
		return nil, true, refusedError(dst)
	}
	e := eps[s.pick(t, hostClient(src), eps)]
	if src != nil && src.Port == 0 {
		src = nil
	}
	dctx, cancel := context.WithTimeout(ctx, endpointDialTimeout)
	defer cancel()
	up, err := s.dialEndpoint(dctx, e, src)
	if err != nil {
		if refused(err) {
			// The client dialed the service, not the endpoint.
			return nil, true, refusedError(dst)
		}
		if ctx.Err() != nil { // the caller gave up: no fault of the proxy
			return nil, true, &net.OpError{Op: "dial", Net: "tcp", Addr: dst, Err: ctx.Err()}
		}
		fmt.Fprintf(os.Stderr, "service proxy: %s/%s:%s: %v\n", t.namespace, t.name, t.portName, err)
		if dctx.Err() != nil || errors.Is(err, os.ErrDeadlineExceeded) {
			return nil, true, &net.OpError{Op: "dial", Net: "tcp", Addr: dst, Err: os.ErrDeadlineExceeded}
		}
		return nil, true, &net.OpError{Op: "dial", Net: "tcp", Addr: dst, Err: os.NewSyscallError("connect", syscall.EHOSTUNREACH)}
	}
	conn, isConn := up.(net.Conn)
	if !isConn {
		// A pod on another node, through the apiserver's port-forward.
		var local net.Addr = src
		if src == nil {
			local = &net.TCPAddr{IP: net.ParseIP(tabNodeIP)}
		}
		conn = &streamConn{ReadWriteCloser: up, local: local, remote: dst}
	}
	return conn, true, nil
}

// hostClient is the client IP of the host of the node for sessionAffinity:
// the address forward saw for the same connection, src with a local port,
// else 127.0.0.1, the source of a dial without a local address in the
// in-process network.
func hostClient(src *net.TCPAddr) string {
	if src != nil && src.Port != 0 && src.IP != nil {
		return src.IP.String()
	}
	return "127.0.0.1"
}

// randomIndex is one of 0 to n-1, each with the same probability: the
// statistic match of kube-proxy in iptables mode (--mode random
// --probability 1/n, 1/(n-1), ...).
func (s *serviceProxy) randomIndex(n int) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rand.IntN(n)
}

// pick is the index in eps for a new connection of client: the endpoint it is
// bound to by sessionAffinity, else one at random. A new client of
// sessionAffinity gets an endpoint at random too, and sticks to it.
func (s *serviceProxy) pick(t svcPort, client string, eps []endpoint) int {
	if t.affinity <= 0 || client == "" {
		return s.randomIndex(len(eps))
	}
	key := t.namespace + "/" + t.name + ":" + t.portName + "|" + client
	now := time.Now()
	s.mu.Lock()
	st := s.sticky[key]
	s.mu.Unlock()
	if st != nil && now.Sub(st.last) <= t.affinity {
		for i, e := range eps {
			if net.JoinHostPort(e.ip, strconv.Itoa(int(e.port))) == st.addr {
				s.mu.Lock()
				st.last = now
				s.mu.Unlock()
				return i
			}
		}
	}
	i := s.randomIndex(len(eps))
	s.mu.Lock()
	s.sticky[key] = &stickyEP{addr: net.JoinHostPort(eps[i].ip, strconv.Itoa(int(eps[i].port))), last: now}
	s.mu.Unlock()
	return i
}

var (
	errNoEndpoints      = errors.New("service has no ready endpoints")
	errNoLocalEndpoints = errors.New("service has no local endpoints")
)

// endpointFor is the DNAT of kube-proxy for a pod (tabnode_netpol.go): the
// endpoint that a connection to addr, a cluster IP or node port, goes to.
// ok is false when addr is not a service; err is errNoEndpoints when the
// service has no endpoint (kube-proxy rejects those connections), and
// errNoLocalEndpoints for internalTrafficPolicy Local when its endpoints are
// all on other nodes (kube-proxy drops those connections).
func (s *serviceProxy) endpointFor(addr, client string) (e endpoint, ok bool, err error) {
	t, ok := s.target(addr)
	if !ok {
		return endpoint{}, false, nil
	}
	eps, hasAny := s.endpointsAny(t)
	if len(eps) == 0 && hasAny {
		return endpoint{}, true, errNoLocalEndpoints
	}
	if len(eps) == 0 {
		return endpoint{}, true, errNoEndpoints
	}
	return eps[s.pick(t, client, eps)], true, nil
}

// target is the service port that addr, a cluster IP or node port, belongs
// to; ok is false when addr is not a service.
func (s *serviceProxy) target(addr string) (t svcPort, ok bool) {
	s.mu.Lock()
	l := s.listeners[addr]
	s.mu.Unlock()
	if l == nil {
		return svcPort{}, false
	}
	return *l.target.Load(), true
}

// dialEndpoint connects to an endpoint: on this node directly, from src if
// it is set, to a pod IP of another node over a pod channel (podlink.go)
// with src or the node IP as the source, else through the apiserver. An
// endpoint on this node with a row in the loopback table refuses a source
// that is not its pod IP: src nil is the node IP (section 8.11, TC15).
func (s *serviceProxy) dialEndpoint(ctx context.Context, e endpoint, src *net.TCPAddr) (io.ReadWriteCloser, error) {
	if e.remote && theTabNode.podLinkTarget(e.node, e.ip) {
		from := src
		if from == nil {
			from = &net.TCPAddr{IP: net.ParseIP(tabNodeIP)}
		}
		return dialPodLink(ctx, e.node, from, &net.TCPAddr{IP: net.ParseIP(e.ip), Port: int(e.port)})
	}
	if e.remote {
		if e.pod == nil {
			return nil, fmt.Errorf("endpoint %s on node %s is not a pod, it cannot be reached from the tab", e.ip, e.node)
		}
		return s.portForward(ctx, e.pod.Namespace, e.pod.Name, e.port)
	}
	ip := e.ip
	if ip == advertiseIP && e.port == 6443 { // the apiserver, also from a node in a Web Worker
		// The kubernetes service: the apiserver listens on 127.0.0.1 only.
		ip = "127.0.0.1"
	}
	dst := &net.TCPAddr{IP: net.ParseIP(ip), Port: int(e.port)}
	var from net.IP
	if src != nil {
		from = src.IP
	}
	if loopbackRefused("tcp", from, dst) {
		return nil, refusedError(dst)
	}
	d := &net.Dialer{}
	if src != nil {
		d.LocalAddr = src
	}
	return d.DialContext(ctx, "tcp", net.JoinHostPort(ip, strconv.Itoa(int(e.port))))
}

// endpoints lists the ready endpoints of a service port, with the protocol
// of the port (TCP or UDP); if there are none, the serving ones that are
// terminating, as kube-proxy does.
func (s *serviceProxy) endpoints(t svcPort) []endpoint {
	eps, _ := s.endpointsAny(t)
	return eps
}

// endpointsAny is endpoints, and whether the service port has a usable
// endpoint anywhere in the cluster (hasAnyEndpoints of CategorizeEndpoints
// in kube-proxy). The two differ for internalTrafficPolicy Local with
// endpoints on other nodes only: kube-proxy drops those connections (the
// rule "has no local endpoints"), it does not reject them.
func (s *serviceProxy) endpointsAny(t svcPort) (eps []endpoint, hasAny bool) {
	if s.slices == nil {
		return nil, false
	}
	objs, _ := s.slices.ByIndex(sliceIndex, t.namespace+"/"+t.name)
	var ready, serving []endpoint
	seen := map[string]bool{}
	for _, obj := range objs {
		es := obj.(*discoveryv1.EndpointSlice)
		if es.AddressType != discoveryv1.AddressTypeIPv4 {
			continue
		}
		var port int32
		found := false
		want := t.proto
		if want == "" {
			want = v1.ProtocolTCP
		}
		for _, p := range es.Ports {
			proto := v1.ProtocolTCP
			if p.Protocol != nil {
				proto = *p.Protocol
			}
			if p.Port != nil && deref(p.Name) == t.portName && proto == want {
				port, found = *p.Port, true
				break
			}
		}
		if !found {
			continue
		}
		for _, ep := range es.Endpoints {
			if len(ep.Addresses) == 0 {
				continue
			}
			e := endpoint{ip: ep.Addresses[0], port: port, node: deref(ep.NodeName), pod: ep.TargetRef}
			e.remote = e.node != "" && e.node != tabNodeName
			if theTabNode != nil && theTabNode.isTabPodIP(e.ip) {
				e.remote = false
			}
			if e.pod != nil && e.pod.Kind != "Pod" {
				e.pod = nil
			}
			if k := net.JoinHostPort(e.ip, strconv.Itoa(int(port))); seen[k] {
				continue
			} else {
				seen[k] = true
			}
			c := ep.Conditions
			switch {
			case c.Ready == nil || *c.Ready:
				ready = append(ready, e)
			case (c.Serving == nil || *c.Serving) && c.Terminating != nil && *c.Terminating:
				serving = append(serving, e)
			}
		}
	}
	hasAny = len(ready) > 0 || len(serving) > 0
	if t.local {
		// internalTrafficPolicy Local: the endpoints on the node of the
		// client, chosen on their own as CategorizeEndpoints chooses them:
		// the local ready ones, else the local serving ones that are
		// terminating, even if a remote endpoint is ready.
		isRemote := func(e endpoint) bool { return e.remote }
		if l := slices.DeleteFunc(ready, isRemote); len(l) > 0 {
			return l, hasAny
		}
		return slices.DeleteFunc(serving, isRemote), hasAny
	}
	if len(ready) == 0 {
		ready = serving
	}
	return ready, hasAny
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// pipeConns copies both ways and keeps half-closes: a client that is done
// sending still gets the answer.
func pipeConns(a, b io.ReadWriteCloser) {
	var wg sync.WaitGroup
	var once sync.Once
	closeBoth := func() { a.Close(); b.Close() }
	cp := func(dst, src io.ReadWriteCloser) {
		defer wg.Done()
		if _, err := io.Copy(dst, src); err != nil {
			once.Do(closeBoth)
			return
		}
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			cw.CloseWrite()
		} else {
			once.Do(closeBoth)
		}
	}
	wg.Add(2)
	go cp(a, b)
	go cp(b, a)
	wg.Wait()
	once.Do(closeBoth)
}

// portForward tunnels to a pod on a joined node through the port-forward of
// the apiserver, which reaches the kubelet there over the WebRTC tunnel. The
// wasm cannot dial pod IPs of other nodes.
func (s *serviceProxy) portForward(ctx context.Context, namespace, pod string, port int32) (io.ReadWriteCloser, error) {
	s.restOnce.Do(func() {
		s.rest, s.restErr = clientcmd.BuildConfigFromFlags("", kubeconfigPath("admin"))
	})
	if s.restErr != nil {
		return nil, s.restErr
	}
	transport, upgrader, err := spdy.RoundTripperFor(s.rest)
	if err != nil {
		return nil, err
	}
	u := s.client.CoreV1().RESTClient().Post().Resource("pods").Namespace(namespace).Name(pod).SubResource("portforward").URL()
	type result struct {
		conn httpstream.Connection
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		conn, _, err := spdy.NewDialer(upgrader, &http.Client{Transport: transport}, http.MethodPost, u).Dial(portforward.PortForwardProtocolV1Name)
		ch <- result{conn, err}
	}()
	var conn httpstream.Connection
	select {
	case r := <-ch:
		if r.err != nil {
			return nil, fmt.Errorf("port-forward to pod %s/%s: %w", namespace, pod, r.err)
		}
		conn = r.conn
	case <-ctx.Done():
		go func() {
			if r := <-ch; r.conn != nil {
				r.conn.Close()
			}
		}()
		return nil, ctx.Err()
	}
	h := http.Header{}
	h.Set(v1.StreamType, v1.StreamTypeError)
	h.Set(v1.PortHeader, strconv.Itoa(int(port)))
	h.Set(v1.PortForwardRequestIDHeader, "0")
	errStream, err := conn.CreateStream(h)
	if err != nil {
		conn.Close()
		return nil, err
	}
	errStream.Close() // nothing to send on it
	h.Set(v1.StreamType, v1.StreamTypeData)
	data, err := conn.CreateStream(h)
	if err != nil {
		conn.Close()
		return nil, err
	}
	go func() {
		// The kubelet reports a failed dial in the pod on the error stream,
		// after portForward has returned: a refusing pod is accepted, then
		// closed, not refused as with kube-proxy. Waiting for that report
		// would delay every connection, as no message means success.
		if msg, _ := io.ReadAll(errStream); len(msg) > 0 {
			fmt.Fprintf(os.Stderr, "service proxy: port-forward to pod %s/%s:%d: %s\n", namespace, pod, port, msg)
			conn.Close()
		}
	}()
	return &forwardConn{Stream: data, conn: conn}, nil
}

// forwardConn is the data stream of a port-forward as a connection.
type forwardConn struct {
	httpstream.Stream
	conn httpstream.Connection
}

func (f *forwardConn) CloseWrite() error { return f.Stream.Close() }
func (f *forwardConn) Close() error {
	f.Stream.Reset()
	return f.conn.Close()
}

// dnsAnswer is what the cluster DNS would answer for a name.
type dnsAnswer struct {
	name  string   // the fully qualified name that matched
	cname string   // ExternalName services
	ips   []string // A records
}

// lookup answers a name the way CoreDNS does for a pod of namespace: with
// the search path <ns>.svc.cluster.local, svc.cluster.local, cluster.local.
func (s *serviceProxy) lookup(host, namespace string) (dnsAnswer, bool) {
	if !s.synced.Load() {
		return dnsAnswer{}, false
	}
	host = strings.ToLower(host)
	var candidates []string
	if abs, ok := strings.CutSuffix(host, "."); ok {
		candidates = []string{abs}
	} else if host == clusterDomain || strings.HasSuffix(host, "."+clusterDomain) {
		candidates = []string{host}
	} else {
		if namespace != "" {
			candidates = append(candidates, host+"."+namespace+".svc."+clusterDomain)
		}
		// The name as given last, for hosts of the Corefile.
		candidates = append(candidates, host+".svc."+clusterDomain, host+"."+clusterDomain, host)
	}
	for _, name := range candidates {
		if a, ok := s.lookupName(name); ok {
			return a, true
		}
	}
	return dnsAnswer{}, false
}

func (s *serviceProxy) lookupFQDN(name string, depth int) (dnsAnswer, bool) {
	rest, ok := strings.CutSuffix(name, "."+clusterDomain)
	if !ok || depth > 4 {
		return dnsAnswer{}, false
	}
	a := dnsAnswer{name: name}
	labels := strings.Split(rest, ".")
	switch {
	case len(labels) == 3 && labels[2] == "pod":
		// 10-244-0-5.default.pod.cluster.local
		ip := net.ParseIP(strings.ReplaceAll(labels[0], "-", "."))
		if ip == nil || ip.To4() == nil {
			return a, false
		}
		a.ips = []string{ip.String()}
		return a, true
	case len(labels) == 3 && labels[2] == "svc":
		svc, err := s.services.Services(labels[1]).Get(labels[0])
		if err != nil {
			return a, false
		}
		switch {
		case svc.Spec.Type == v1.ServiceTypeExternalName:
			a.cname = strings.TrimSuffix(strings.ToLower(svc.Spec.ExternalName), ".")
			if t, ok := s.lookupFQDN(a.cname, depth+1); ok {
				a.ips = t.ips
			}
			return a, true
		case svc.Spec.ClusterIP == v1.ClusterIPNone:
			for _, e := range s.endpoints(svcPort{namespace: svc.Namespace, name: svc.Name, portName: anyPort(svc), proto: anyProtocol(svc)}) {
				a.ips = append(a.ips, e.ip)
			}
			a.ips = uniqStrings(a.ips)
		default:
			a.ips = clusterIPs(svc)
		}
		return a, len(a.ips) > 0
	case len(labels) == 4 && labels[3] == "svc":
		// hostname.subdomain.ns.svc.cluster.local: pods with spec.hostname
		// and spec.subdomain behind a headless service (StatefulSets).
		// An endpoint without a hostname has its IP with dashes, the target
		// of its SRV record (tabnode_dns_srv.go).
		dashed, _ := dashedIP(labels[0])
		objs, _ := s.slices.ByIndex(sliceIndex, labels[2]+"/"+labels[1])
		for _, obj := range objs {
			for _, ep := range obj.(*discoveryv1.EndpointSlice).Endpoints {
				if len(ep.Addresses) == 0 {
					continue
				}
				if h := deref(ep.Hostname); h == labels[0] || (h == "" && dashed == ep.Addresses[0]) {
					a.ips = append(a.ips, ep.Addresses[0])
				}
			}
		}
		a.ips = uniqStrings(a.ips)
		return a, len(a.ips) > 0
	}
	return a, false
}

// anyPort is the name of the first port of a service; the endpoints of a
// headless service are the same for all of its ports.
func anyPort(svc *v1.Service) string {
	if len(svc.Spec.Ports) > 0 {
		return svc.Spec.Ports[0].Name
	}
	return ""
}

// anyProtocol is the protocol of the first port of a service.
func anyProtocol(svc *v1.Service) v1.Protocol {
	if len(svc.Spec.Ports) > 0 {
		return svc.Spec.Ports[0].Protocol
	}
	return ""
}

func uniqStrings(list []string) []string {
	slices.Sort(list)
	return slices.Compact(list)
}

// resolve resolves a DNS name of the cluster seen from namespace: web,
// web.ns, web.ns.svc, web.ns.svc.cluster.local, 10-244-0-5.ns.pod...
func (s *serviceProxy) resolve(host, namespace string) (string, bool) {
	a, ok := s.lookup(host, namespace)
	if !ok || len(a.ips) == 0 {
		return "", false
	}
	if len(a.ips) == 1 {
		return a.ips[0], true
	}
	// Several A records (headless services): the client takes the first
	// one. The loadbalance plugin of CoreDNS shuffles them in each answer,
	// so that is one at random; without it, always the same one.
	if !s.loadbalance() {
		return a.ips[0], true
	}
	return a.ips[s.randomIndex(len(a.ips))], true
}

// reverse is the PTR record of a cluster IP: the name of its service.
func (s *serviceProxy) reverse(ip string) (string, bool) {
	if !s.synced.Load() {
		return "", false
	}
	services, _ := s.services.List(labels.Everything())
	for _, svc := range services {
		if slices.Contains(clusterIPs(svc), ip) {
			return svc.Name + "." + svc.Namespace + ".svc." + clusterDomain, true
		}
	}
	return "", false
}

// dnsServer is the address nslookup reports: the kube-dns service.
func (s *serviceProxy) dnsServer() string {
	if s.synced.Load() {
		if svc, err := s.services.Services(metav1.NamespaceSystem).Get("kube-dns"); err == nil && len(clusterIPs(svc)) > 0 {
			return clusterIPs(svc)[0]
		}
	}
	return clusterDNSIP
}

// serviceEnv is the docker-link style environment of services of a namespace
// (KUBERNETES_SERVICE_HOST etc. always, the others with links), as the
// kubelet sets it.
func (s *serviceProxy) serviceEnv(namespace string, links bool) []string {
	list := s.envServices(namespace, links)
	byName := map[string]*v1.Service{}
	for _, svc := range list {
		if len(clusterIPs(svc)) == 0 {
			continue
		}
		switch {
		case svc.Namespace == metav1.NamespaceDefault && svc.Name == "kubernetes":
			if _, ok := byName[svc.Name]; !ok {
				byName[svc.Name] = svc
			}
		case svc.Namespace == namespace && links:
			byName[svc.Name] = svc
		}
	}
	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	sort.Strings(names)
	var env []string
	for _, name := range names {
		svc := byName[name]
		ip := clusterIPs(svc)[0]
		prefix := strings.ToUpper(strings.ReplaceAll(svc.Name, "-", "_"))
		env = append(env, prefix+"_SERVICE_HOST="+ip)
		for i, p := range svc.Spec.Ports {
			port := strconv.Itoa(int(p.Port))
			proto := strings.ToLower(string(p.Protocol))
			if proto == "" {
				proto = "tcp"
			}
			if i == 0 {
				env = append(env, prefix+"_SERVICE_PORT="+port, prefix+"_PORT="+proto+"://"+net.JoinHostPort(ip, port))
			}
			if p.Name != "" {
				env = append(env, prefix+"_SERVICE_PORT_"+strings.ToUpper(strings.ReplaceAll(p.Name, "-", "_"))+"="+port)
			}
			pp := prefix + "_PORT_" + port + "_" + strings.ToUpper(proto)
			env = append(env, pp+"="+proto+"://"+net.JoinHostPort(ip, port), pp+"_PROTO="+proto, pp+"_PORT="+port, pp+"_ADDR="+ip)
		}
	}
	return env
}

// envServices are the services of namespace and default. Before the
// informer has synced (a pod that starts with the node), they come straight
// from the apiserver.
func (s *serviceProxy) envServices(namespace string, links bool) []*v1.Service {
	if s.synced.Load() {
		var list []*v1.Service
		if k, err := s.services.Services(metav1.NamespaceDefault).Get("kubernetes"); err == nil {
			list = append(list, k)
		}
		if links {
			ns, _ := s.services.Services(namespace).List(labels.Everything())
			list = append(list, ns...)
		}
		return list
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var list []*v1.Service
	if k, err := s.client.CoreV1().Services(metav1.NamespaceDefault).Get(ctx, "kubernetes", metav1.GetOptions{}); err == nil {
		list = append(list, k)
	}
	if links {
		if ns, err := s.client.CoreV1().Services(namespace).List(ctx, metav1.ListOptions{}); err == nil {
			for i := range ns.Items {
				list = append(list, &ns.Items[i])
			}
		}
	}
	return list
}
