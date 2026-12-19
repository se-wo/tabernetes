package main

import (
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	v1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/utils/ptr"
)

// hostSvc sets a tab node with the TCP Service web, ClusterIP ip, port 80,
// and the endpoints eps on this node (port 8080), with sessionAffinity
// ClientIP if sticky. The service proxy listens on ip:80.
func hostSvc(t *testing.T, ip string, sticky bool, eps ...string) *serviceProxy {
	t.Helper()
	svc := udpService("web", ip, v1.ServicePort{Name: "http", Port: 80, Protocol: v1.ProtocolTCP})
	if sticky {
		svc.Spec.SessionAffinity = v1.ServiceAffinityClientIP
	}
	s := flowNode(t, []*v1.Service{svc}, udpSlice("web", discoveryv1.EndpointPort{Name: ptr.To("http"), Port: ptr.To(int32(8080)), Protocol: ptr.To(v1.ProtocolTCP)}, eps...))
	seedProxy(s, 7)
	return s
}

// serveName answers each connection on ip:8080 with ip, then closes it.
func serveName(t *testing.T, ip string) {
	t.Helper()
	ln, err := net.Listen("tcp", net.JoinHostPort(ip, "8080"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Write([]byte(ip))
			c.Close()
		}
	}()
}

// hostGet dials addr as the terminal does (dialCluster without a pod) and
// reads the answer: the IP of the endpoint, or the error of the dial.
func hostGet(addr string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := dialCluster(ctx, "tcp", addr)
	if err != nil {
		return "", err
	}
	defer c.Close()
	b, err := io.ReadAll(c)
	return string(b), err
}

// TestHostDialDeadEndpoint (#133): the terminal and hostNetwork pods get one
// endpoint per connection, as kube-proxy picks it, and no other when it
// refuses: some connections answer, the others are refused at the dial,
// with the ClusterIP as their address. Before, the proxy accepted each
// connection and tried the next endpoint, so every one answered.
func TestHostDialDeadEndpoint(t *testing.T) {
	live, dead := nextLoopbackIP(), nextLoopbackIP()
	hostSvc(t, "10.96.133.1", false, live, dead)
	serveName(t, live)

	answers, refusals := 0, 0
	for range 40 {
		got, err := hostGet("10.96.133.1:80")
		switch {
		case err == nil && got == live:
			answers++
		case err != nil && refused(err):
			refusals++
			if !strings.Contains(err.Error(), "10.96.133.1:80") {
				t.Errorf("the refusal names the endpoint, not the service: %v", err)
			}
		default:
			t.Fatalf("answer %q, error %v: want %s or a refused dial", got, err, live)
		}
	}
	if answers == 0 || refusals == 0 {
		t.Errorf("answers %d, refused %d: want both, kube-proxy does not retry", answers, refusals)
	}
}

// TestHostDialNoEndpoints: a Service without endpoints refuses the dial of
// the host, like the REJECT rule of kube-proxy.
func TestHostDialNoEndpoints(t *testing.T) {
	hostSvc(t, "10.96.133.2", false)
	if _, err := hostGet("10.96.133.2:80"); err == nil || !refused(err) {
		t.Errorf("err %v, want connection refused", err)
	}
}

// TestHostDialAffinity: with sessionAffinity ClientIP the host sticks to one
// endpoint, on the dial path and on the listener path (forward), which share
// the client 127.0.0.1. Stuck to the dead endpoint, every dial is refused,
// as on a real node, until the affinity ends.
func TestHostDialAffinity(t *testing.T) {
	a, b := nextLoopbackIP(), nextLoopbackIP()
	hostSvc(t, "10.96.133.3", true, a, b)
	serveName(t, a)
	serveName(t, b)
	first, err := hostGet("10.96.133.3:80")
	if err != nil {
		t.Fatal(err)
	}
	for range 20 {
		if got, err := hostGet("10.96.133.3:80"); err != nil || got != first {
			t.Fatalf("got %q (%v), want %s every time", got, err, first)
		}
	}
	// A dial that does not go through dialCluster reaches the listener of
	// the service proxy: forward, with the same client and the same
	// endpoint.
	for range 5 {
		c, err := net.Dial("tcp", "10.96.133.3:80")
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(c)
		c.Close()
		if string(got) != first {
			t.Fatalf("forward gave %q, want %s", got, first)
		}
	}

	// Stuck to a dead endpoint: refused every time, never the other one.
	x, y := nextLoopbackIP(), nextLoopbackIP()
	s := hostSvc(t, "10.96.133.4", true, x, y)
	serveName(t, x)
	key := "default/web:http|127.0.0.1"
	s.mu.Lock()
	s.sticky[key] = &stickyEP{addr: net.JoinHostPort(y, "8080"), last: time.Now()}
	s.mu.Unlock()
	for range 10 {
		if got, err := hostGet("10.96.133.4:80"); err == nil || !refused(err) {
			t.Fatalf("got %q (%v), want refused: the client is bound to %s", got, err, y)
		}
	}
}

// TestForwardNoRetry (#133): a connection that reaches the listener of the
// service proxy without dialCluster gets one endpoint too. When it refuses,
// the connection ends without an answer; forward tries no other endpoint.
func TestForwardNoRetry(t *testing.T) {
	live, dead := nextLoopbackIP(), nextLoopbackIP()
	hostSvc(t, "10.96.133.5", false, live, dead)
	serveName(t, live)
	answers, ended := 0, 0
	for range 40 {
		c, err := net.Dial("tcp", "10.96.133.5:80")
		if err != nil {
			t.Fatal(err)
		}
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		got, _ := io.ReadAll(c)
		c.Close()
		switch string(got) {
		case live:
			answers++
		case "":
			ended++
		default:
			t.Fatalf("answer %q", got)
		}
	}
	if answers == 0 || ended == 0 {
		t.Errorf("answers %d, ended %d: want both", answers, ended)
	}
}

// TestHostDialNodePort: a node port, on 127.0.0.1 and on the node IP, takes
// the dial path of the host as a cluster IP does: one endpoint per
// connection, a refusing one refuses the dial with the node port as its
// address.
func TestHostDialNodePort(t *testing.T) {
	live, dead := nextLoopbackIP(), nextLoopbackIP()
	svc := udpService("np", "10.96.133.6", v1.ServicePort{Name: "http", Port: 80, NodePort: 30133, Protocol: v1.ProtocolTCP})
	svc.Spec.Type = v1.ServiceTypeNodePort
	s := flowNode(t, []*v1.Service{svc}, udpSlice("np", discoveryv1.EndpointPort{Name: ptr.To("http"), Port: ptr.To(int32(8080)), Protocol: ptr.To(v1.ProtocolTCP)}, live, dead))
	seedProxy(s, 7)
	serveName(t, live)
	for _, addr := range []string{"127.0.0.1:30133", "localhost:30133", net.JoinHostPort(tabNodeIP, "30133")} {
		want := strings.Replace(addr, "localhost", "127.0.0.1", 1)
		answers, refusals := 0, 0
		for range 40 {
			got, err := hostGet(addr)
			switch {
			case err == nil && got == live:
				answers++
			case err != nil && refused(err):
				refusals++
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%s: the refusal does not name the node port: %v", addr, err)
				}
			default:
				t.Fatalf("%s: answer %q, error %v: want %s or a refused dial", addr, got, err, live)
			}
		}
		if answers == 0 || refusals == 0 {
			t.Errorf("%s: answers %d, refused %d: want both", addr, answers, refusals)
		}
	}
}

// TestHostDialLocalPort: a hostNetwork pod that dials a cluster IP from a
// local port (dialClusterFrom) reaches the endpoint from the node IP and
// that port, and a refusing endpoint refuses its dial with the ClusterIP.
func TestHostDialLocalPort(t *testing.T) {
	live, dead := nextLoopbackIP(), nextLoopbackIP()
	hostSvc(t, "10.96.133.7", false, live, dead)
	ln, err := net.Listen("tcp", net.JoinHostPort(live, "8080"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	serveEcho(ln)
	ctx := podCtx(t, tabNodeIP) // a hostNetwork pod: the node IP
	answers, refusals := 0, 0
	for i := range 40 {
		port := 40100 + i
		c, err := dialClusterFrom(ctx, "10.96.133.7:80", port)
		if err != nil {
			if !refused(err) || !strings.Contains(err.Error(), "10.96.133.7:80") {
				t.Fatalf("dial: %v, want refused by 10.96.133.7:80", err)
			}
			refusals++
			continue
		}
		answers++
		if got, want := firstLine(t, c), net.JoinHostPort(tabNodeIP, strconv.Itoa(port)); got != want {
			t.Errorf("the endpoint sees %s, want %s", got, want)
		}
	}
	if answers == 0 || refusals == 0 {
		t.Errorf("answers %d, refused %d: want both", answers, refusals)
	}
}

// TestHostDialUnreachable: an endpoint the tab cannot reach (on another
// node, not a pod) fails the dial as a kernel would, "no route to host" for
// the ClusterIP, without the endpoint or the internal error.
func TestHostDialUnreachable(t *testing.T) {
	ip := "10.96.133.8"
	es := udpSlice("web", discoveryv1.EndpointPort{Name: ptr.To("http"), Port: ptr.To(int32(8080)), Protocol: ptr.To(v1.ProtocolTCP)}, "10.250.0.9")
	es.Endpoints[0].NodeName = ptr.To("elsewhere")
	flowNode(t, []*v1.Service{udpService("web", ip, v1.ServicePort{Name: "http", Port: 80, Protocol: v1.ProtocolTCP})}, es)
	_, err := hostGet(ip + ":80")
	if !errors.Is(err, syscall.EHOSTUNREACH) {
		t.Fatalf("err %v, want no route to host", err)
	}
	if msg := err.Error(); !strings.Contains(msg, ip+":80") || strings.Contains(msg, "10.250.0.9") || strings.Contains(msg, "elsewhere") {
		t.Errorf("error %q: want the ClusterIP only", msg)
	}
}
