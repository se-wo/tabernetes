package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestParsePodLinkHeader(t *testing.T) {
	src, dst, err := parsePodLinkHeader("TABP/1 tcp 10.244.0.3:0 10.244.1.5:80")
	if err != nil || src.String() != "10.244.0.3:0" || dst.String() != "10.244.1.5:80" {
		t.Errorf("got %v %v %v", src, dst, err)
	}
	for _, bad := range []string{"", "TABP/2 tcp 1.2.3.4:0 1.2.3.5:80", "TABP/1 udp 1.2.3.4:0 1.2.3.5:80", "TABP/1 tcp 1.2.3.4:0",
		"TABP/1 tcp localhost:0 1.2.3.5:80", "TABP/1 tcp 1.2.3.4:0 example.com:80", "TABP/1 tcp 1.2.3.4:0 1.2.3.5:0"} {
		if _, _, err := parsePodLinkHeader(bad); err == nil {
			t.Errorf("parsePodLinkHeader(%q) did not fail", bad)
		}
	}
}

func TestParseFlannelSubnet(t *testing.T) {
	n, err := parseFlannelSubnet(strings.NewReader("FLANNEL_NETWORK=10.244.0.0/16\nFLANNEL_SUBNET=10.244.3.1/24\nFLANNEL_MTU=1450\n"))
	if err != nil || n.String() != "10.244.3.0/24" {
		t.Errorf("got %v, %v", n, err)
	}
	if _, err := parseFlannelSubnet(strings.NewReader("FLANNEL_MTU=1450\n")); err == nil {
		t.Error("no subnet, no error")
	}
}

func TestLoopbackAddrCmds(t *testing.T) {
	want := []loopbackAddr{{"10.0.0.1", "host"}, {"10.0.0.2", "global"}}
	for _, c := range []struct {
		name, show string
		want       [][]string
	}{
		{"fresh", "1: lo    inet 127.0.0.1/8 scope host lo\\       valid_lft forever preferred_lft forever\n", [][]string{
			{"addr", "add", "10.0.0.1/32", "dev", "lo", "scope", "host"},
			{"addr", "add", "10.0.0.2/32", "dev", "lo", "scope", "global"},
		}},
		{"older agent", "1: lo    inet 127.0.0.1/8 scope host lo\\       valid_lft forever preferred_lft forever\n" +
			"1: lo    inet 10.0.0.1/32 scope global lo\\       valid_lft forever preferred_lft forever\n" +
			"1: lo    inet 10.0.0.2/32 scope global lo\\       valid_lft forever preferred_lft forever\n", [][]string{
			{"addr", "del", "10.0.0.1/32", "dev", "lo"},
			{"addr", "add", "10.0.0.1/32", "dev", "lo", "scope", "host"},
		}},
		{"restart", "1: lo    inet 127.0.0.1/8 scope host lo\\       valid_lft forever preferred_lft forever\n" +
			"1: lo    inet 10.0.0.1/32 scope host lo\\       valid_lft forever preferred_lft forever\n" +
			"1: lo    inet 10.0.0.2/32 scope global lo\\       valid_lft forever preferred_lft forever\n", nil},
	} {
		got := loopbackAddrCmds(c.show, want)
		if fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestRouteSource(t *testing.T) {
	out := "10.244.255.254 via 169.254.77.1 dev tabpods0 src 10.0.0.2 uid 0 \\    cache \n"
	if got := routeSource(out); got != "10.0.0.2" {
		t.Errorf("got %q", got)
	}
}

// TestPodLinkHostNetns checks connections of the node itself to a tab pod
// (#61): from the node's own address and masqueraded from eth0, as flannel
// --ip-masq does. The TPROXY listener must see the node IP 10.0.0.2, the
// source the page accepts. Same gate as TestPodLinkNetns; it needs ip and
// nft, not python3, so it also runs in the node image:
//
//	GOOS=linux go test -c -o /tmp/agent.test .
//	docker run --rm --privileged --entrypoint sh -v /tmp/agent.test:/t <image> \
//	  -c 'TABERNETES_NETNS_TEST=1 unshare -nm --propagation private /t -test.run HostNetns -test.v'
func TestPodLinkHostNetns(t *testing.T) {
	if os.Getenv("TABERNETES_NETNS_TEST") == "" {
		t.Skip("set TABERNETES_NETNS_TEST=1 and run in unshare, see TestPodLinkNetns")
	}
	netnsNode(t)
	// lo as an older agent left it: the apiserver address with scope global.
	if out, err := exec.Command("sh", "-c", "ip addr replace 10.0.0.1/32 dev lo && ip addr replace 10.0.0.2/32 dev lo").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	// TestPodLinkNetns uses 10.0.0.2 as the IP of a remote tab node: take
	// the addresses off lo again.
	defer exec.Command("sh", "-c", "ip addr del 10.0.0.1/32 dev lo; ip addr del 10.0.0.2/32 dev lo").Run()
	for i := 0; i < 2; i++ { // the second time as after a restart
		if err := setupLoopbackIPs("10.0.0.2"); err != nil {
			t.Fatal(err)
		}
		if err := setupPodLinkNet(); err != nil {
			t.Fatal(err)
		}
	}
	if out, _ := exec.Command("ip", "-o", "-4", "addr", "show", "dev", "lo").Output(); !strings.Contains(string(out), "10.0.0.1/32 scope host") {
		t.Errorf("10.0.0.1 on lo has not scope host:\n%s", out)
	}
	if b, _ := os.ReadFile("/proc/sys/net/ipv4/conf/" + podLinkIn + "/accept_local"); strings.TrimSpace(string(b)) != "1" {
		t.Errorf("accept_local of %s is %q", podLinkIn, b)
	}
	// The masquerade of flannel --ip-masq (FLANNEL-POSTRTG).
	rules := `table ip testmasq {
	chain post {
		type nat hook postrouting priority srcnat;
		ip saddr != 10.244.0.0/16 ip daddr 10.244.0.0/16 masquerade
	}
}`
	if err := nft(rules); err != nil {
		t.Fatal(err)
	}
	defer exec.Command("nft", "delete", "table", "ip", "testmasq").Run()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error { return setTransparent(c) }}
	tl, err := lc.Listen(ctx, "tcp4", fmt.Sprintf("0.0.0.0:%d", tproxyPort))
	if err != nil {
		t.Fatal(err)
	}
	defer tl.Close()
	got := make(chan string, 1)
	go func() {
		for {
			c, err := tl.Accept()
			if err != nil {
				return
			}
			got <- c.RemoteAddr().String()
			c.Close()
		}
	}()
	for _, from := range []string{"", "192.168.65.3", "10.0.0.1"} {
		d := net.Dialer{Timeout: 3 * time.Second}
		if from != "" {
			d.LocalAddr = &net.TCPAddr{IP: net.ParseIP(from)}
		}
		c, err := d.DialContext(ctx, "tcp4", "10.244.0.7:80")
		if err != nil {
			t.Errorf("node (from %q) -> tab pod: %v", from, err)
			continue
		}
		c.Close()
		select {
		case a := <-got:
			if !strings.HasPrefix(a, "10.0.0.2:") {
				t.Errorf("node (from %q) -> tab pod: the listener sees %s, want 10.0.0.2", from, a)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("node (from %q) -> tab pod: the listener got nothing", from)
		}
	}
}

// TestPodLinkNetns checks the TPROXY rule and the transparent dial in a
// network namespace like the one of a rootless node. It runs with
// TABERNETES_NETNS_TEST=1 as root of new user, network and mount namespaces
// whose uids and gids 0-65535 map to themselves, like agent/userns.go sets
// them up, for example as root on the host:
//
//	TABERNETES_NETNS_TEST=1 unshare -Unm --map-users=0:0:65536 --map-groups=0:0:65536 \
//	  --setuid 0 --setgid 0 --propagation private go test -run Netns .
//
// As root without user namespaces, "unshare -nm --propagation private" does.
// It needs ip, nft, python3 and TPROXY, nft_socket and br_netfilter in the
// kernel.
func TestPodLinkNetns(t *testing.T) {
	if os.Getenv("TABERNETES_NETNS_TEST") == "" {
		t.Skip("set TABERNETES_NETNS_TEST=1 and run in unshare, see above")
	}
	sh := func(cmd string) {
		t.Helper()
		if out, err := exec.Command("sh", "-c", cmd).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", cmd, err, out)
		}
	}
	netnsNode(t)
	// The rules for a kernel without nft_socket load too.
	if err := nft(podLinkRules(false)); err != nil {
		t.Fatal(err)
	}
	if err := setupPodLinkNet(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile("/proc/sys/net/bridge/bridge-nf-call-iptables"); strings.TrimSpace(string(b)) != "1" {
		t.Fatal("no bridge-nf-call-iptables: the test would not see what a node does")
	}
	// A second time, as after a restart of the agent.
	if err := setupPodLinkNet(); err != nil {
		t.Fatal(err)
	}
	// Count the packets of uid podLinkUID: what kube-network-policies sees.
	sh("nft add table inet test && nft 'add chain inet test out { type filter hook output priority 0; }' && nft add rule inet test out meta skuid 65534 counter")

	// Pod here -> tab pod: the listener gets the original destination.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan [2]string, 1)
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error { return setTransparent(c) }}
	tl, err := lc.Listen(ctx, "tcp4", "0.0.0.0:15001")
	if err != nil {
		t.Fatal(err)
	}
	defer tl.Close()
	go func() {
		for {
			c, err := tl.Accept()
			if err != nil {
				return
			}
			got <- [2]string{c.RemoteAddr().String(), c.LocalAddr().String()}
			c.Close()
		}
	}()
	// A cluster IP whose endpoint is a tab pod: the rule runs after the DNAT
	// of kube-proxy.
	sh("nft add table ip testnat && nft 'add chain ip testnat pre { type nat hook prerouting priority dstnat; }' && nft add rule ip testnat pre ip daddr 10.96.0.50 tcp dport 80 dnat to 10.244.0.7:8080")
	for _, c := range []struct{ dial, want string }{
		{"('10.244.0.7', 80)", "10.244.0.7:80"},
		{"('10.96.0.50', 80)", "10.244.0.7:8080"},
	} {
		out, err := exec.Command("ip", "netns", "exec", "pod", "python3", "-I", "-c", "import socket; socket.create_connection("+c.dial+", 2)").CombinedOutput()
		if err != nil {
			t.Fatalf("pod -> %s: %v %s", c.dial, err, out)
		}
		select {
		case a := <-got:
			if !strings.HasPrefix(a[0], "10.244.1.5:") || a[1] != c.want {
				t.Errorf("TPROXY: from %s to %s, want from 10.244.1.5 to %s", a[0], a[1], c.want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("pod -> %s: the TPROXY listener got nothing", c.dial)
		}
	}

	// Tab pod -> pod here: the pod sees the tab pod as the source. Also the
	// node IP of a tab node, which is outside the pod network.
	for _, from := range []string{"10.244.0.7", "10.0.0.2"} {
		srv := exec.Command("ip", "netns", "exec", "pod", "python3", "-I", "-c",
			"import socket; s=socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1); s.bind(('10.244.1.5', 8080)); s.listen(); c,a=s.accept(); print(a[0], flush=True)")
		srvOut := &strings.Builder{}
		srv.Stdout = srvOut
		if err := srv.Start(); err != nil {
			t.Fatal(err)
		}
		var c net.Conn
		for i := 0; i < 50; i++ {
			dctx, dcancel := context.WithTimeout(ctx, 2*time.Second)
			c, err = dialTransparent(dctx, net.ParseIP(from), &net.TCPAddr{IP: net.ParseIP("10.244.1.5"), Port: 8080})
			dcancel()
			if err == nil {
				break
			}
			time.Sleep(100 * time.Millisecond) // the server starts
		}
		if err != nil {
			srv.Process.Kill()
			t.Fatalf("transparent dial from %s: %v", from, err)
		}
		c.Close()
		srv.Wait()
		if s := strings.TrimSpace(srvOut.String()); s != from {
			t.Errorf("the pod sees %q, want %s", s, from)
		}
	}
	counter, _ := exec.Command("nft", "list", "chain", "inet", "test", "out").CombinedOutput()
	if strings.Contains(string(counter), "packets 0 ") {
		t.Errorf("no packet of uid %d:\n%s", podLinkUID, counter)
	}

	// A port without listener: refused, not a timeout, every time (the
	// answer can arrive before the dial waits for it).
	for i := 0; i < 50; i++ {
		dctx, dcancel := context.WithTimeout(ctx, 2*time.Second)
		_, err := dialTransparent(dctx, net.ParseIP("10.244.0.7"), &net.TCPAddr{IP: net.ParseIP("10.244.1.5"), Port: 8081})
		dcancel()
		if !errors.Is(err, syscall.ECONNREFUSED) {
			t.Fatalf("dial %d to a closed port: %v, want refused", i, err)
		}
	}
}

// netnsNodeOnce builds the node of the network namespace tests one time:
// the tests with the gate TABERNETES_NETNS_TEST run in the same namespace.
var (
	netnsNodeOnce sync.Once
	netnsNodeErr  error
)

// netnsNode builds the node: the bridge cni0 with a pod 10.244.1.5 behind
// it (network namespace "pod"), as the bridge plugin of CNI builds it, and
// a default route elsewhere (eth0). A tab pod is 10.244.0.7. With
// bridge-nf-call-iptables the packets of the pod pass prerouting inside the
// bridge, where TPROXY does not work.
func netnsNode(t *testing.T) {
	t.Helper()
	netnsNodeOnce.Do(func() {
		for _, cmd := range []string{
			"mount -t tmpfs none /run && mkdir -p /run/netns && ip link set lo up && echo 1 >/proc/sys/net/ipv4/ip_forward",
			// The loose reverse path filter, as on many hosts (Ubuntu).
			"echo 2 >/proc/sys/net/ipv4/conf/all/rp_filter && echo 2 >/proc/sys/net/ipv4/conf/default/rp_filter",
			"ip link add cni0 type bridge && ip addr add 10.244.1.1/24 dev cni0 && ip link set cni0 up",
			"ip link add veth0 type veth peer name eth0p && ip link set veth0 master cni0 && ip link set veth0 up",
			"ip link add eth0 type veth peer name eth0up && ip addr add 192.168.65.3/24 dev eth0 && ip link set eth0 up && ip link set eth0up up && ip route add default via 192.168.65.1",
			"ip netns add pod && ip link set eth0p netns pod",
			"ip netns exec pod sh -c 'ip link set lo up; ip addr add 10.244.1.5/24 dev eth0p; ip link set eth0p up; ip route add default via 10.244.1.1'",
		} {
			if out, err := exec.Command("sh", "-c", cmd).CombinedOutput(); err != nil {
				netnsNodeErr = fmt.Errorf("%s: %v\n%s", cmd, err, out)
				return
			}
		}
	})
	if netnsNodeErr != nil {
		t.Fatal(netnsNodeErr)
	}
}

// messages is a detached data channel: a read takes one whole message and
// fails when the buffer is smaller.
type messages struct {
	io.Writer
	io.Closer
	msgs [][]byte
}

func (m *messages) Read(p []byte) (int, error) {
	if len(m.msgs) == 0 {
		return 0, io.EOF
	}
	msg := m.msgs[0]
	if len(p) < len(msg) {
		return 0, io.ErrShortBuffer
	}
	m.msgs = m.msgs[1:]
	return copy(p, msg), nil
}

// The header line and the bytes after it, read from messages.
func TestDCStream(t *testing.T) {
	raw := &messages{msgs: [][]byte{[]byte("TABP/1 tcp 10.244.0.3:0 10.244.1.5:80\nGET"), []byte(" / HTTP/1.1\r\n")}}
	if _, err := readPodLinkLine(raw, 256); !errors.Is(err, io.ErrShortBuffer) {
		t.Fatalf("a data channel read byte by byte: %v, want a short buffer", err)
	}
	s := newDCStream(raw)
	line, err := readPodLinkLine(s, 256)
	if err != nil || line != "TABP/1 tcp 10.244.0.3:0 10.244.1.5:80" {
		t.Fatalf("header = %q, %v", line, err)
	}
	rest, err := io.ReadAll(s)
	if err != nil || string(rest) != "GET / HTTP/1.1\r\n" {
		t.Errorf("rest = %q, %v", rest, err)
	}
}
