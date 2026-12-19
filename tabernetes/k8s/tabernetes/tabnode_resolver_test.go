package main

import (
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	v1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

// The resolver of a pod and NetworkPolicy (#137).

func TestPodResolvConf(t *testing.T) {
	pod := func(policy v1.DNSPolicy, c *v1.PodDNSConfig) *v1.Pod {
		return &v1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "ns"}, Spec: v1.PodSpec{DNSPolicy: policy, DNSConfig: c}}
	}
	for _, tc := range []struct {
		name string
		pod  *v1.Pod
		want string
	}{
		{"ClusterFirst", pod("", nil),
			"search ns.svc.cluster.local svc.cluster.local cluster.local\nnameserver 10.96.0.10\noptions ndots:5\n"},
		{"options", pod(v1.DNSClusterFirst, &v1.PodDNSConfig{Options: []v1.PodDNSConfigOption{
			{Name: "timeout", Value: ptr.To("1")}, {Name: "attempts", Value: ptr.To("1")}, {Name: "ndots", Value: ptr.To("2")}, {Name: "edns0"},
		}}), "search ns.svc.cluster.local svc.cluster.local cluster.local\nnameserver 10.96.0.10\noptions ndots:2 timeout:1 attempts:1 edns0\n"},
		{"nameservers and searches", pod("", &v1.PodDNSConfig{Nameservers: []string{"1.1.1.1", "10.96.0.10"}, Searches: []string{"example.com", "cluster.local"}}),
			"search ns.svc.cluster.local svc.cluster.local cluster.local example.com\nnameserver 10.96.0.10\nnameserver 1.1.1.1\noptions ndots:5\n"},
		{"None", pod(v1.DNSNone, &v1.PodDNSConfig{Nameservers: []string{"1.1.1.1"}, Options: []v1.PodDNSConfigOption{{Name: "timeout", Value: ptr.To("2")}}}),
			"nameserver 1.1.1.1\noptions timeout:2\n"},
	} {
		if got := podResolvConf(tc.pod); got != tc.want {
			t.Errorf("%s:\n%q\nwant\n%q", tc.name, got, tc.want)
		}
	}
}

func TestResolvFailDelay(t *testing.T) {
	cluster := "search ns.svc.cluster.local svc.cluster.local cluster.local\nnameserver 10.96.0.10\n"
	for _, tc := range []struct {
		conf, name string
		want       time.Duration
	}{
		{cluster + "options ndots:5\n", "web", 40 * time.Second},
		{cluster + "options ndots:5 timeout:1 attempts:1\n", "web", 4 * time.Second},
		{cluster + "options timeout:1 attempts:1\n", "web.example.com.", time.Second},
		{cluster + "options timeout:99 attempts:9\n", "web", 4 * 5 * 30 * time.Second},
		{cluster + "nameserver 1.1.1.1\noptions timeout:4 attempts:1\n", "web", 4 * (4 + 4) * time.Second},
		{"nameserver 10.96.0.10\noptions timeout:0 attempts:0\n", "web", time.Second},
	} {
		if got := parseResolvConf([]byte(tc.conf)).failDelay(tc.name); got != tc.want {
			t.Errorf("%q %s: %v, want %v", tc.conf, tc.name, got, tc.want)
		}
	}
}

// waits records the waits of the resolver instead of waiting.
type waits struct {
	mu       sync.Mutex
	d        []time.Duration
	deadline bool // a wait had a context with a deadline
}

func recordWaits(t *testing.T) *waits {
	w := &waits{}
	saved := resolverWait
	resolverWait = func(ctx context.Context, d time.Duration) {
		w.mu.Lock()
		w.d = append(w.d, d)
		if _, ok := ctx.Deadline(); ok {
			w.deadline = true
		}
		w.mu.Unlock()
	}
	t.Cleanup(func() { resolverWait = saved })
	return w
}

func (w *waits) take() []time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	d := w.d
	w.d = nil
	w.deadline = false
	return d
}

// resolverPodCtx is the context of the container c of a pod of the
// namespace default with IP ip and /etc/resolv.conf conf.
func resolverPodCtx(t *testing.T, ip, conf string) context.Context {
	dir := t.TempDir()
	etc := filepath.Join(dir, "containers", "c", "rootfs", "etc")
	if err := os.MkdirAll(etc, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(etc, "resolv.conf"), []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	w := &podWorker{namespace: "default", dir: dir}
	ctx, cancel := context.WithCancel(withProc(context.Background(), &procEnv{w: w, c: &ctr{w: w, spec: v1.Container{Name: "c"}}, ip: ip}))
	t.Cleanup(cancel)
	return ctx
}

// An egress policy of the pod without a rule for DNS drops the queries to
// kube-dns: wget, nc, ping and the lookups of WebAssembly pods fail after
// the timeouts of resolv.conf, as busybox does on a real node. A pod
// without the policy resolves, a policy that allows 53/UDP to the CoreDNS
// pods lets the lookup through, and an IP or a name of /etc/hosts needs no
// query.
func TestDNSEgressPolicy(t *testing.T) {
	cip, oip, dip := nextLoopbackIP(), nextLoopbackIP(), nextLoopbackIP()
	coredns := testPod("coredns", dip, "tab", map[string]string{"k8s-app": "kube-dns"})
	coredns.Namespace = metav1.NamespaceSystem
	s, _, client := udpPolicyNode(t, []*v1.Service{kubeDNSService(), testService("default", "web", "10.96.1.1")},
		&v1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: metav1.NamespaceSystem, Labels: map[string]string{"kubernetes.io/metadata.name": metav1.NamespaceSystem}}},
		coredns,
		testPod("client", cip, "tab", map[string]string{"role": "client"}),
		testPod("other", oip, "tab", map[string]string{"role": "other"}),
		&networkingv1.NetworkPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: "deny", Namespace: "default"},
			Spec: networkingv1.NetworkPolicySpec{
				PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{"role": "client"}},
				PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeEgress},
			},
		},
	)
	s.slices.Add(dnsSlice("kube-system", "kube-dns", tabNodeName, true, []string{"dns/UDP", "dns-tcp/TCP"}, dip))
	s.sync()
	waits := recordWaits(t)
	conf := "search default.svc.cluster.local svc.cluster.local cluster.local\nnameserver 10.96.0.10\noptions ndots:5 timeout:1 attempts:1\n"
	cctx, octx := resolverPodCtx(t, cip, conf), resolverPodCtx(t, oip, conf)
	waitFor(t, "the engine does not deny the client", func() bool { return !s.dnsEgressAllowed(cctx) })

	if ip, ok := resolveName(cctx, "web"); ok {
		t.Errorf("client: web resolves to %s", ip)
	}
	if got := waits.take(); !slices.Equal(got, []time.Duration{4 * time.Second}) {
		t.Errorf("client: waits %v, want 4s", got)
	}
	if ips := lookupAddrs(cctx, "web"); ips != nil {
		t.Errorf("client: lookupAddrs %v", ips)
	}
	waits.take()
	for _, tc := range []struct{ script, want string }{
		// -T does not cut the name lookup short, as in busybox.
		{"wget -qO- -T 1 http://web", "wget: bad address 'web'\n"},
		{"wget -qO- http://web:8080/x", "wget: bad address 'web:8080'\n"},
		{"nc -z web 80", "nc: bad address 'web'\n"},
		{"ping -c 1 web", "ping: bad address 'web'\n"},
	} {
		out, code := shCtx(t, cctx, tc.script)
		if code == 0 || out != tc.want {
			t.Errorf("client: %s: %q (exit %d), want %q", tc.script, out, code, tc.want)
		}
		waits.mu.Lock()
		if waits.deadline {
			t.Errorf("client: %s: the resolver waits with a deadline", tc.script)
		}
		waits.mu.Unlock()
		if got := waits.take(); len(got) != 1 {
			t.Errorf("client: %s: waits %v, want one", tc.script, got)
		}
	}
	// No query: an IP, a name of /etc/hosts.
	if ip, ok := resolveName(cctx, "10.96.1.1"); !ok || ip != "10.96.1.1" {
		t.Errorf("client: an IP gives %q %v", ip, ok)
	}
	if ips := lookupAddrs(cctx, "localhost"); len(ips) == 0 {
		t.Error("client: localhost does not resolve")
	}
	if got := waits.take(); got != nil {
		t.Errorf("client: waits %v for an IP and localhost", got)
	}
	// A pod without the policy resolves.
	if ip, ok := resolveName(octx, "web"); !ok || ip != "10.96.1.1" {
		t.Errorf("other: web gives %q %v", ip, ok)
	}

	// A policy that allows DNS to the CoreDNS pods.
	udp, tcp := v1.ProtocolUDP, v1.ProtocolTCP
	allow := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "dns", Namespace: "default"},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{"role": "client"}},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeEgress},
			Egress: []networkingv1.NetworkPolicyEgressRule{{
				To: []networkingv1.NetworkPolicyPeer{{
					NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"kubernetes.io/metadata.name": metav1.NamespaceSystem}},
					PodSelector:       &metav1.LabelSelector{MatchLabels: map[string]string{"k8s-app": "kube-dns"}},
				}},
				Ports: []networkingv1.NetworkPolicyPort{npPort(udp, 53), npPort(tcp, 53)},
			}},
		},
	}
	if _, err := client.NetworkingV1().NetworkPolicies("default").Create(context.Background(), allow, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the engine does not allow DNS", func() bool { return s.dnsEgressAllowed(cctx) })
	if ip, ok := resolveName(cctx, "web"); !ok || ip != "10.96.1.1" {
		t.Errorf("client with DNS allowed: web gives %q %v", ip, ok)
	}
	if got := waits.take(); got != nil {
		t.Errorf("client with DNS allowed: waits %v", got)
	}

	// Without a ready endpoint of kube-dns, the lookup answers from the
	// service proxy, as nslookup does (kubeDNSProto).
	if err := client.NetworkingV1().NetworkPolicies("default").Delete(context.Background(), "dns", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the engine still allows DNS after the delete", func() bool { return !s.dnsEgressAllowed(cctx) })
	s.slices.Replace(nil, "")
	s.sync()
	if ip, ok := resolveName(cctx, "web"); !ok || ip != "10.96.1.1" {
		t.Errorf("client without kube-dns endpoints: web gives %q %v", ip, ok)
	}
}

// The terminal and a hostNetwork pod (the node IP) are not examined.
func TestDNSEgressHost(t *testing.T) {
	s := flowNode(t, []*v1.Service{kubeDNSService()}, dnsSlice("kube-system", "kube-dns", tabNodeName, true, []string{"dns/UDP"}, nextLoopbackIP()))
	setUDPPolicy(t, func(context.Context, netip.AddrPort, netip.AddrPort) bool { return false })
	if !s.dnsEgressAllowed(context.Background()) {
		t.Error("the terminal is denied")
	}
	if !s.dnsEgressAllowed(podCtx(t, tabNodeIP)) {
		t.Error("a hostNetwork pod is denied")
	}
	if s.dnsEgressAllowed(podCtx(t, nextLoopbackIP())) {
		t.Error("a pod is allowed")
	}
}
