package main

// NetworkPolicy for the tab nodes (docs/networking-policy.md). The decision
// engine of sigs.k8s.io/kube-network-policies, the NetworkPolicy
// implementation of SIG Network, without its nftables dataplane: it is asked
// when a connection opens, which is what the dataplane sends it on a real
// node, the first packet of a new connection.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"syscall"
	"time"

	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	corelisters "k8s.io/client-go/listers/core/v1"
	"sigs.k8s.io/kube-network-policies/pkg/api"
	"sigs.k8s.io/kube-network-policies/pkg/network"
	"sigs.k8s.io/kube-network-policies/pkg/networkpolicy"
	"sigs.k8s.io/kube-network-policies/pkg/podinfo"
	npav1alpha2 "sigs.k8s.io/kube-network-policies/plugins/npa-v1alpha2"
	npapi "sigs.k8s.io/network-policy-api/apis/v1alpha2"
	npaclient "sigs.k8s.io/network-policy-api/pkg/client/clientset/versioned"
	npainformers "sigs.k8s.io/network-policy-api/pkg/client/informers/externalversions"
)

// netPolicy decides whether a connection may open.
type netPolicy struct {
	engine   *networkpolicy.PolicyEngine
	provider api.PodInfoProvider
	nodes    corelisters.NodeLister

	mu       sync.Mutex
	admitted map[admitKey]*admission

	// Strict mode (tabnode_netpol_strict.go).
	liveMu sync.Mutex
	live   map[*liveConn]struct{}
	kick   chan struct{}
}

// admitKey is a connection that a dial has decided already: the source IP
// and the destination ip:port. The source port is not known before the dial.
type admitKey struct{ src, dst string }

type admission struct {
	n     int // dials that have not reached the listener yet
	until time.Time
}

// admitTTL is how long a decision waits for its connection to be accepted.
const admitTTL = 30 * time.Second

// synTimeout is how long a dropped connection takes to fail when the dial
// has no deadline: the SYN retries of Linux. A variable, so that tests can
// make it short.
var synTimeout = 127 * time.Second

// newNetPolicy starts the informers of the engine: all pods, namespaces,
// nodes, NetworkPolicies and ClusterNetworkPolicies of the cluster. Pods of
// other nodes are needed to know the source of a connection.
//
// The evaluators run in the order of upstream's npa-v1alpha2 build:
// ClusterNetworkPolicies of the Admin tier, NetworkPolicies, then the
// Baseline tier. Rules on domain names never match: the tab has no DNS
// traffic to learn the addresses from (egress to the internet goes through
// fetch(), without an IP).
func newNetPolicy(ctx context.Context, client kubernetes.Interface, npa npaclient.Interface, nodeName string) (*netPolicy, error) {
	factory := informers.NewSharedInformerFactoryWithOptions(client, 0,
		// The cache keeps every pod of the cluster: drop what the engine
		// never reads.
		informers.WithTransform(func(obj any) (any, error) {
			if m, err := meta.Accessor(obj); err == nil {
				m.SetManagedFields(nil)
			}
			return obj, nil
		}))
	pods := factory.Core().V1().Pods()
	namespaces := factory.Core().V1().Namespaces()
	nodes := factory.Core().V1().Nodes()
	policies := factory.Networking().V1().NetworkPolicies()

	resolver, err := podinfo.NewInformerResolver(pods.Informer())
	if err != nil {
		return nil, err
	}
	provider, err := podinfo.NewInformerProvider(pods, namespaces, nodes, nil, []podinfo.IPResolver{resolver})
	if err != nil {
		return nil, err
	}
	standard := networkpolicy.NewStandardNetworkPolicy(nodeName, namespaces, pods, policies)
	npaFactory := npainformers.NewSharedInformerFactory(npa, 0)
	cnps := npaFactory.Policy().V1alpha2().ClusterNetworkPolicies()
	evaluators := []api.PolicyEvaluator{
		npav1alpha2.NewClusterNetworkPolicy(npapi.AdminTier, cnps, nil, nodes.Lister()),
		standard,
		npav1alpha2.NewClusterNetworkPolicy(npapi.BaselineTier, cnps, nil, nodes.Lister()),
	}
	p := &netPolicy{
		engine:   networkpolicy.NewPolicyEngine(provider, evaluators),
		provider: provider,
		nodes:    nodes.Lister(),
		admitted: map[admitKey]*admission{},
		live:     map[*liveConn]struct{}{},
		kick:     make(chan struct{}, 1),
	}
	p.watchChanges(ctx, pods.Informer(), namespaces.Informer(), policies.Informer(), cnps.Informer())
	factory.Start(ctx.Done())
	npaFactory.Start(ctx.Done())
	return p, nil
}

// allowed reports whether a TCP connection from src to dst may open. Until
// the informers have synced it allows everything, like the fail-open default
// of kube-network-policies.
func (p *netPolicy) allowed(ctx context.Context, src, dst *net.TCPAddr) bool {
	return p.decide(ctx, v1.ProtocolTCP, src.IP, src.Port, dst.IP, dst.Port)
}

// allowedUDP reports whether the first datagram of a new UDP flow from src
// to dst may pass (FL6). src is the client, dst the endpoint after the
// Service translation. As for TCP (admitIngress), the host of the node is
// not examined: a source in 127.0.0.0/8, the node IP, and a datagram of a
// pod to its own pod IP. The engine evaluates the egress of the source and
// the ingress of the destination in one call.
func (p *netPolicy) allowedUDP(ctx context.Context, src, dst netip.AddrPort) bool {
	s, d := src.Addr().Unmap(), dst.Addr().Unmap()
	if s.IsLoopback() || s == d || s.String() == tabNodeIP {
		return true
	}
	return p.decide(ctx, v1.ProtocolUDP, net.IP(s.AsSlice()), int(src.Port()), net.IP(d.AsSlice()), int(dst.Port()))
}

// allowedICMP reports whether an ICMP echo request from src to dst may pass
// (IC4, IC5). The tab node gets no IP packets (decision 11), so it asks the
// engine for each echo request, as kube-network-policies does for a new
// ICMP flow: no protocol and port 0 (fact 15). A policy rule with ports thus
// does not match ICMP (IC7). The engine evaluates the egress of the source
// and the ingress of the destination in one call. As for TCP and UDP, the
// host of the node is not examined: a source in 127.0.0.0/8, the node IP,
// and an echo request of a pod to its own pod IP.
func (p *netPolicy) allowedICMP(ctx context.Context, src, dst net.IP) bool {
	if src.IsLoopback() || src.Equal(dst) || src.String() == tabNodeIP {
		return true
	}
	return p.decide(ctx, "", src, 0, dst, 0)
}

// icmpPolicy decides one echo request of ping (IC8: each one). Without a
// tab node, it allows. Tests replace it to count the decisions.
var icmpPolicy = func(ctx context.Context, src, dst net.IP) bool {
	n := theTabNode
	if n == nil {
		return true
	}
	return n.policy.allowedICMP(ctx, src, dst)
}

// decide asks the engine about the first packet of a connection or a flow
// of the protocol proto. Until the informers have synced it allows
// everything.
func (p *netPolicy) decide(ctx context.Context, proto v1.Protocol, srcIP net.IP, srcPort int, dstIP net.IP, dstPort int) bool {
	if p == nil || !p.engine.Ready() {
		return true
	}
	family := v1.IPv4Protocol
	if dstIP.To4() == nil {
		family = v1.IPv6Protocol
	}
	ok, err := p.engine.EvaluatePacket(ctx, &network.Packet{
		Family:  family,
		SrcIP:   srcIP,
		DstIP:   dstIP,
		Proto:   proto,
		SrcPort: srcPort,
		DstPort: dstPort,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "network policy: %s %s -> %s: %v\n", proto,
			net.JoinHostPort(srcIP.String(), strconv.Itoa(srcPort)), net.JoinHostPort(dstIP.String(), strconv.Itoa(dstPort)), err)
	}
	return ok
}

// The hook of the flow table (tabnode_flows.go): the first datagram of each
// new UDP flow asks the policy of this tab node. Without a tab node or a
// policy engine, it allows.
func init() {
	udpPolicy = func(ctx context.Context, src, dst netip.AddrPort) bool {
		n := theTabNode
		if n == nil {
			return true
		}
		return n.policy.allowedUDP(ctx, src, dst)
	}
}

// podByIP is the pod with the IP ip, from the informers of the engine.
func (p *netPolicy) podByIP(ip string) *api.PodInfo {
	if p == nil {
		return nil
	}
	pod, _ := p.provider.GetPodInfoByIP(ip)
	return pod
}

// admit notes that a dial from src to dst was allowed, so the listener of
// dst does not decide the same connection again.
func (p *netPolicy) admit(src net.IP, dst *net.TCPAddr) {
	if p == nil {
		return
	}
	now := time.Now()
	k := admitKey{src.String(), dst.String()}
	p.mu.Lock()
	defer p.mu.Unlock()
	for key, a := range p.admitted {
		if now.After(a.until) {
			delete(p.admitted, key)
		}
	}
	a := p.admitted[k]
	if a == nil {
		a = &admission{}
		p.admitted[k] = a
	}
	a.n++
	a.until = now.Add(admitTTL)
}

// consume takes one admission of src to dst, if there is one.
func (p *netPolicy) consume(src net.IP, dst *net.TCPAddr) bool {
	if p == nil {
		return false
	}
	k := admitKey{src.String(), dst.String()}
	p.mu.Lock()
	defer p.mu.Unlock()
	a := p.admitted[k]
	if a == nil || time.Now().After(a.until) {
		delete(p.admitted, k)
		return false
	}
	if a.n--; a.n <= 0 {
		delete(p.admitted, k)
	}
	return true
}

// dialFromPod dials addr (an ip:port) for the pod with the source src: the
// pod IP and a local port, or port 0 for a port of the in-process network. A
// cluster IP or node port goes to one endpoint, like the DNAT of kube-proxy,
// so the policy sees the pod behind it. A denied connection is dropped: the
// dial fails with a timeout, as NetworkPolicy drops the SYN on a real node.
// An allowed connection to a row of the loopback table of another pod is
// refused (section 8.11, TC4).
func (n *tabNode) dialFromPod(ctx context.Context, src *net.TCPAddr, addr string) (net.Conn, error) {
	srcIP := src.IP.String()
	dst, err := net.ResolveTCPAddr("tcp", addr)
	if err != nil || src.IP == nil || dst.IP == nil {
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr) // fails like before
	}
	if dst.IP.Equal(src.IP) {
		// The pod itself, also its localhost: loopback on a real node,
		// which NetworkPolicy never sees. A row of the loopback table
		// connects (TC3).
		return (&net.Dialer{LocalAddr: src}).DialContext(ctx, "tcp", addr)
	}
	ep := endpoint{ip: dst.IP.String(), port: int32(dst.Port)}
	if n.net != nil {
		e, ok, err := n.net.endpointFor(addr, srcIP)
		switch {
		case ok && err == errNoLocalEndpoints:
			// internalTrafficPolicy Local without a local endpoint:
			// kube-proxy drops, before any NetworkPolicy.
			return nil, dropped(ctx, dst)
		case ok && err != nil:
			return nil, refusedError(dst)
		case ok:
			ep = e
			dst = &net.TCPAddr{IP: net.ParseIP(e.ip), Port: int(e.port)}
		case !n.isTabPodIP(ep.ip):
			// A pod IP of another node: through the apiserver.
			if pod := n.policy.podByIP(ep.ip); pod != nil {
				ep.remote = true
				ep.node = pod.GetNode().GetName()
				ep.pod = &v1.ObjectReference{Kind: "Pod", Namespace: pod.GetNamespace().GetName(), Name: pod.GetName()}
			}
		}
	}
	if !n.policy.allowed(ctx, src, dst) {
		return nil, dropped(ctx, dst)
	}
	if !ep.remote && loopbackRefused("tcp", src.IP, dst) {
		// Only after the policy: a denied connection waits (TC10).
		return nil, refusedError(dst)
	}
	if !ep.remote {
		// The listener of a pod on this node does not decide again.
		n.policy.admit(src.IP, dst)
	}
	c, err := n.net.dialEndpoint(ctx, ep, src)
	if err != nil {
		if !ep.remote {
			// No connection reached the listener: nothing took the admission.
			n.policy.consume(src.IP, dst)
		}
		return nil, err
	}
	conn, ok := c.(net.Conn)
	if !ok {
		// A pod on another node, through the apiserver's port-forward.
		conn = &streamConn{ReadWriteCloser: c, local: src, remote: dst}
	}
	return n.policy.track(conn, src, dst), nil
}

// dropped waits like a client whose SYN is dropped: until its context ends,
// at most synTimeout, then the dial fails with a timeout.
func dropped(ctx context.Context, dst net.Addr) error {
	t := time.NewTimer(synTimeout)
	defer t.Stop()
	select {
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.Canceled) {
			return &net.OpError{Op: "dial", Net: "tcp", Addr: dst, Err: ctx.Err()}
		}
	case <-t.C:
	}
	return &net.OpError{Op: "dial", Net: "tcp", Addr: dst, Err: os.ErrDeadlineExceeded}
}

// refusedError is the answer to a connection nobody accepts, a service without
// endpoints included (kube-proxy rejects those).
func refusedError(dst net.Addr) error {
	return &net.OpError{Op: "dial", Net: "tcp", Addr: dst, Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
}

// policyListener decides the ingress of connections that no dial of this
// node has decided: dials that do not go through dialCluster. A denied one
// is closed right away; the dialer already has its connection.
type policyListener struct {
	net.Listener
	n *tabNode
}

func (l *policyListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		switch ok, decided := l.n.admitIngress(c); {
		case ok && decided:
			src, dst := c.RemoteAddr().(*net.TCPAddr), c.LocalAddr().(*net.TCPAddr)
			return l.n.policy.track(c, src, dst), nil
		case ok:
			return c, nil
		}
		c.Close()
	}
}

// admitIngress allows the host of the node (loopback, the node IP), the pod
// itself, connections a dial has decided, and what the policy allows.
// decided is true when the policy decided here; such a connection is
// tracked for strict mode.
func (n *tabNode) admitIngress(c net.Conn) (ok, decided bool) {
	src, ok1 := c.RemoteAddr().(*net.TCPAddr)
	dst, ok2 := c.LocalAddr().(*net.TCPAddr)
	if !ok1 || !ok2 {
		return true, false
	}
	switch {
	case src.IP.IsLoopback(), src.IP.Equal(net.ParseIP(tabNodeIP)), src.IP.Equal(dst.IP):
		return true, false
	case n.policy.consume(src.IP, dst):
		return true, false
	}
	return n.policy.allowed(context.Background(), src, dst), true
}

// streamConn is a byte stream to a pod on another node as a net.Conn. It has
// no deadlines; the callers on the tab node use contexts.
type streamConn struct {
	io.ReadWriteCloser
	local, remote net.Addr
}

func (c *streamConn) LocalAddr() net.Addr              { return c.local }
func (c *streamConn) RemoteAddr() net.Addr             { return c.remote }
func (c *streamConn) SetDeadline(time.Time) error      { return nil }
func (c *streamConn) SetReadDeadline(time.Time) error  { return nil }
func (c *streamConn) SetWriteDeadline(time.Time) error { return nil }

func (c *streamConn) CloseWrite() error {
	if cw, ok := c.ReadWriteCloser.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return c.Close()
}
