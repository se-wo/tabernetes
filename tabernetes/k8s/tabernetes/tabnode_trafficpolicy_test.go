package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"syscall"
	"testing"
	"time"

	v1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/utils/ptr"
)

// The traffic policies (set tp of the parity table, F1 of the second slice):
// internalTrafficPolicy Local with endpoints on other nodes only. kube-proxy
// v1.37 (pkg/proxy/iptables/proxier.go) DROPs those connections, with the
// filter rule "<svc> has no local endpoints"; it REJECTs only a Service
// without any endpoint. externalTrafficPolicy Local does not apply to pods
// and to the host of the node: kube-proxy sends their traffic to a node port
// to the cluster endpoints (the rules "pod traffic for ... external
// destinations" and "route LOCAL traffic for ... external destinations").

// tpEPPort is the port http 8080/TCP of an EndpointSlice.
func tpEPPort() discoveryv1.EndpointPort {
	return discoveryv1.EndpointPort{Name: ptr.To("http"), Port: ptr.To(int32(8080)), Protocol: ptr.To(v1.ProtocolTCP)}
}

// awayEndpoint is a ready endpoint on node-1, out of the pod CIDR of the tab.
func awayEndpoint(ip string) discoveryv1.Endpoint {
	return discoveryv1.Endpoint{Addresses: []string{ip}, NodeName: ptr.To("node-1"), Conditions: discoveryv1.EndpointConditions{Ready: ptr.To(true)}}
}

// tpNode sets a tab node with three TCP Services, port 80 (http), whose only
// endpoint is 10.244.1.7:8080 on node-1:
//
//	itp      10.96.140.1, internalTrafficPolicy Local
//	cluster  10.96.140.2, internalTrafficPolicy Cluster
//	etp      10.96.140.3, NodePort 30140, externalTrafficPolicy Local
//
// and empty, 10.96.140.4, internalTrafficPolicy Local without endpoints.
func tpNode(t *testing.T) *serviceProxy {
	t.Helper()
	svc := func(name, ip string) *v1.Service {
		return udpService(name, ip, v1.ServicePort{Name: "http", Port: 80, Protocol: v1.ProtocolTCP})
	}
	itp := svc("itp", "10.96.140.1")
	itp.Spec.InternalTrafficPolicy = ptr.To(v1.ServiceInternalTrafficPolicyLocal)
	cluster := svc("cluster", "10.96.140.2")
	etp := udpService("etp", "10.96.140.3", v1.ServicePort{Name: "http", Port: 80, NodePort: 30140, Protocol: v1.ProtocolTCP})
	etp.Spec.Type = v1.ServiceTypeNodePort
	etp.Spec.ExternalTrafficPolicy = v1.ServiceExternalTrafficPolicyLocal
	empty := svc("empty", "10.96.140.4")
	empty.Spec.InternalTrafficPolicy = ptr.To(v1.ServiceInternalTrafficPolicyLocal)
	var slices []*discoveryv1.EndpointSlice
	for _, name := range []string{"itp", "cluster", "etp"} {
		es := udpSlice(name, tpEPPort())
		es.Endpoints = append(es.Endpoints, awayEndpoint("10.244.1.7"))
		slices = append(slices, es)
	}
	return flowNode(t, []*v1.Service{itp, cluster, etp, empty}, slices...)
}

// TestLocalPolicyNoLocalEndpoint: the DNAT of a pod (endpointFor) tells
// "no local endpoint" (DROP) apart from "no endpoint" (REJECT). The Cluster
// policy and the node port with externalTrafficPolicy Local reach the
// endpoint on node-1.
func TestLocalPolicyNoLocalEndpoint(t *testing.T) {
	s := tpNode(t)
	client := nextLoopbackIP()
	if _, ok, err := s.endpointFor("10.96.140.1:80", client); !ok || err != errNoLocalEndpoints {
		t.Errorf("itp: ok %v, err %v; want errNoLocalEndpoints", ok, err)
	}
	if _, ok, err := s.endpointFor("10.96.140.4:80", client); !ok || err != errNoEndpoints {
		t.Errorf("empty: ok %v, err %v; want errNoEndpoints", ok, err)
	}
	for _, addr := range []string{"10.96.140.2:80", net.JoinHostPort(tabNodeIP, "30140"), "127.0.0.1:30140", "10.96.140.3:80"} {
		e, ok, err := s.endpointFor(addr, client)
		if !ok || err != nil || e.ip != "10.244.1.7" || !e.remote {
			t.Errorf("%s: endpoint %+v, ok %v, err %v; want 10.244.1.7 on node-1", addr, e, ok, err)
		}
	}
}

// TestLocalPolicyLocalEndpoint: with a ready endpoint on this node, Local
// uses only that one, never the endpoint on node-1.
func TestLocalPolicyLocalEndpoint(t *testing.T) {
	here := nextLoopbackIP()
	svc := udpService("itp", "10.96.140.5", v1.ServicePort{Name: "http", Port: 80, Protocol: v1.ProtocolTCP})
	svc.Spec.InternalTrafficPolicy = ptr.To(v1.ServiceInternalTrafficPolicyLocal)
	es := udpSlice("itp", tpEPPort(), here)
	es.Endpoints = append(es.Endpoints, awayEndpoint("10.244.1.8"))
	s := flowNode(t, []*v1.Service{svc}, es)
	for range 20 {
		e, ok, err := s.endpointFor("10.96.140.5:80", nextLoopbackIP())
		if !ok || err != nil || e.ip != here {
			t.Fatalf("endpoint %+v, ok %v, err %v; want %s", e, ok, err, here)
		}
	}
}

// TestLocalPolicyServingTerminating: Local picks the endpoints of this node
// on their own, as CategorizeEndpoints does: with no local ready endpoint it
// falls back to the local serving ones that are terminating, even when an
// endpoint on node-1 is ready (a rolling update of a node-local Service).
// A local endpoint that is not serving is not used: the connection drops.
func TestLocalPolicyServingTerminating(t *testing.T) {
	here, notServing := nextLoopbackIP(), nextLoopbackIP()
	terminating := func(ip string, serving bool) discoveryv1.Endpoint {
		return discoveryv1.Endpoint{Addresses: []string{ip}, NodeName: ptr.To(tabNodeName), Conditions: discoveryv1.EndpointConditions{
			Ready: ptr.To(false), Serving: ptr.To(serving), Terminating: ptr.To(true)}}
	}
	svc := func(name, ip string, local bool) *v1.Service {
		s := udpService(name, ip, v1.ServicePort{Name: "http", Port: 80, Protocol: v1.ProtocolTCP})
		if local {
			s.Spec.InternalTrafficPolicy = ptr.To(v1.ServiceInternalTrafficPolicyLocal)
		}
		return s
	}
	term := udpSlice("term", tpEPPort())
	term.Endpoints = append(term.Endpoints, terminating(here, true), awayEndpoint("10.244.1.10"))
	cl := udpSlice("cl", tpEPPort())
	cl.Endpoints = append(cl.Endpoints, terminating(here, true), awayEndpoint("10.244.1.11"))
	gone := udpSlice("gone", tpEPPort())
	gone.Endpoints = append(gone.Endpoints, terminating(notServing, false), awayEndpoint("10.244.1.12"))
	s := flowNode(t, []*v1.Service{svc("term", "10.96.140.7", true), svc("cl", "10.96.140.8", false), svc("gone", "10.96.140.9", true)}, term, cl, gone)
	for range 20 {
		if e, ok, err := s.endpointFor("10.96.140.7:80", nextLoopbackIP()); !ok || err != nil || e.ip != here {
			t.Fatalf("local: endpoint %+v, ok %v, err %v; want the terminating %s", e, ok, err, here)
		}
		// Cluster: a ready endpoint anywhere wins over a terminating one.
		if e, ok, err := s.endpointFor("10.96.140.8:80", nextLoopbackIP()); !ok || err != nil || e.ip != "10.244.1.11" {
			t.Fatalf("cluster: endpoint %+v, ok %v, err %v; want the ready 10.244.1.11", e, ok, err)
		}
	}
	if _, ok, err := s.endpointFor("10.96.140.9:80", nextLoopbackIP()); !ok || err != errNoLocalEndpoints {
		t.Errorf("not serving: ok %v, err %v; want errNoLocalEndpoints", ok, err)
	}
}

// TestLocalPolicySessionAffinity: sessionAffinity ClientIP picks among the
// endpoints that Local leaves, as the chain of kube-proxy matches its
// "recent" entries only after the Local filter. A sticky entry to an
// endpoint on another node does not survive, and a dropped connection
// creates no entry.
func TestLocalPolicySessionAffinity(t *testing.T) {
	here := nextLoopbackIP()
	svc := func(name, ip string) *v1.Service {
		s := udpService(name, ip, v1.ServicePort{Name: "http", Port: 80, Protocol: v1.ProtocolTCP})
		s.Spec.InternalTrafficPolicy = ptr.To(v1.ServiceInternalTrafficPolicyLocal)
		s.Spec.SessionAffinity = v1.ServiceAffinityClientIP
		return s
	}
	both := udpSlice("both", tpEPPort(), here)
	both.Endpoints = append(both.Endpoints, awayEndpoint("10.244.1.13"))
	away := udpSlice("away", tpEPPort())
	away.Endpoints = append(away.Endpoints, awayEndpoint("10.244.1.14"))
	s := flowNode(t, []*v1.Service{svc("both", "10.96.140.10"), svc("away", "10.96.140.11")}, both, away)
	client := nextLoopbackIP()
	key := func(name string) string { return "default/" + name + ":http|" + client }

	s.mu.Lock()
	s.sticky[key("both")] = &stickyEP{addr: "10.244.1.13:8080", last: time.Now()}
	s.mu.Unlock()
	for range 5 {
		if e, ok, err := s.endpointFor("10.96.140.10:80", client); !ok || err != nil || e.ip != here {
			t.Fatalf("sticky remote: endpoint %+v, ok %v, err %v; want %s", e, ok, err, here)
		}
	}
	s.mu.Lock()
	st := s.sticky[key("both")]
	s.mu.Unlock()
	if want := net.JoinHostPort(here, "8080"); st == nil || st.addr != want {
		t.Errorf("sticky entry %+v, want %s", st, want)
	}

	if _, ok, err := s.endpointFor("10.96.140.11:80", client); !ok || err != errNoLocalEndpoints {
		t.Errorf("away: ok %v, err %v; want errNoLocalEndpoints", ok, err)
	}
	s.mu.Lock()
	st = s.sticky[key("away")]
	s.mu.Unlock()
	if st != nil {
		t.Errorf("a drop created the sticky entry %+v", st)
	}
}

// isTimeout reports whether err is a dial timeout, not a refusal.
func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout() && !errors.Is(err, syscall.ECONNREFUSED)
}

// TestLocalPolicyDropsPod: a pod that dials a Service with
// internalTrafficPolicy Local and no local endpoint waits until its
// deadline, then times out: no connection refused.
func TestLocalPolicyDropsPod(t *testing.T) {
	tpNode(t)
	ctx, cancel := context.WithTimeout(podCtx(t, nextLoopbackIP()), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := dialCluster(ctx, "tcp", "10.96.140.1:80")
	if !isTimeout(err) || time.Since(start) < 200*time.Millisecond {
		t.Errorf("pod: %v after %v, want a timeout at the deadline", err, time.Since(start))
	}
	// Without any endpoint: refused at once (REJECT).
	start = time.Now()
	_, err = dialCluster(podCtx(t, nextLoopbackIP()), "tcp", "10.96.140.4:80")
	if !errors.Is(err, syscall.ECONNREFUSED) || time.Since(start) > 150*time.Millisecond {
		t.Errorf("pod, no endpoints: %v after %v, want connection refused at once", err, time.Since(start))
	}
}

// TestLocalPolicyDropsHost: the host of the node (the terminal, hostNetwork
// pods; dialService) gets the same drop.
func TestLocalPolicyDropsHost(t *testing.T) {
	tpNode(t)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := dialCluster(ctx, "tcp", "10.96.140.1:80")
	if !isTimeout(err) || time.Since(start) < 200*time.Millisecond {
		t.Errorf("host: %v after %v, want a timeout at the deadline", err, time.Since(start))
	}
	if _, err := hostGet("10.96.140.4:80"); !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("host, no endpoints: %v, want connection refused", err)
	}
}

// TestLocalPolicyHoldsForward: a connection that reached the listener of the
// service proxy without dialCluster (forward) is held without an answer, as
// a dropped SYN leaves the client waiting; a Service without endpoints
// closes it at once.
func TestLocalPolicyHoldsForward(t *testing.T) {
	tpNode(t)
	c, err := net.Dial("tcp", "10.96.140.1:80")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	if n, err := c.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("itp: read %d, %v; want no answer until the deadline", n, err)
	}
	if _, err := c.Write([]byte("GET / HTTP/1.0\r\n\r\n")); err != nil {
		t.Errorf("itp: write: %v; want the bytes consumed", err)
	}
	c2, err := net.Dial("tcp", "10.96.140.4:80")
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	c2.SetReadDeadline(time.Now().Add(2 * time.Second))
	if b, err := io.ReadAll(c2); err != nil || len(b) != 0 {
		t.Errorf("empty: %q, %v; want the connection closed", b, err)
	}
}

// TestLocalPolicyForwardHoldEnds: the hold of forward is bounded: the
// service proxy closes a held connection at synTimeout, so an abandoned
// client is not held forever.
func TestLocalPolicyForwardHoldEnds(t *testing.T) {
	old := synTimeout
	synTimeout = 300 * time.Millisecond
	t.Cleanup(func() { synTimeout = old })
	tpNode(t)
	c, err := net.Dial("tcp", "10.96.140.1:80")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	start := time.Now()
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	b, err := io.ReadAll(c)
	if d := time.Since(start); err != nil || len(b) != 0 || d < 250*time.Millisecond || d > 2*time.Second {
		t.Errorf("itp: %q, %v after %v; want EOF at synTimeout (300ms)", b, err, d)
	}
}

// TestUDPLocalPolicyDrops: a datagram to a UDP Service with
// internalTrafficPolicy Local and endpoints on other nodes only is dropped:
// no flow, no datagram to the other node, and no connection refused for a
// connected sender (UD10 gives one only without endpoints).
func TestUDPLocalPolicyDrops(t *testing.T) {
	svc := udpService("uloc", "10.96.140.6", udpSvcPort("u", 53))
	svc.Spec.InternalTrafficPolicy = ptr.To(v1.ServiceInternalTrafficPolicyLocal)
	es := udpSlice("uloc", udpEPPort("u", 53))
	es.Endpoints = append(es.Endpoints, awayEndpoint("10.244.1.9"))
	s := flowNode(t, []*v1.Service{svc}, es)
	rec := udpNodeRecord(t)
	c := udpDial(t, podCtx(t, nextLoopbackIP()), "10.96.140.6:53")
	for i := range 3 {
		if _, err := c.Write([]byte("q")); err != nil {
			t.Fatalf("write %d: %v, want no error", i, err)
		}
	}
	udpNothing(t, c)
	if got := rec.calls(); len(got) != 0 {
		t.Errorf("udpToNode got %v", got)
	}
	if n := s.flowCount(); n != 0 {
		t.Errorf("%d flows", n)
	}
	if _, ok, v := s.translateUDP(netip.MustParseAddrPort("10.244.88.250:40000"), netip.MustParseAddrPort("10.96.140.6:53")); !ok || v != udpDrop {
		t.Errorf("translateUDP: service %v, verdict %v; want udpDrop", ok, v)
	}
}
