package main

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
		// An option with an empty value is its bare name, as mergeDNSOptions
		// writes it.
		{"bare option", pod(v1.DNSNone, &v1.PodDNSConfig{Nameservers: []string{"1.1.1.1"}, Options: []v1.PodDNSConfigOption{{Name: "rotate", Value: ptr.To("")}, {Name: "edns0"}}}),
			"nameserver 1.1.1.1\noptions rotate edns0\n"},
		// The limits of the kubelet: 3 nameservers, 32 search domains.
		{"limits", pod(v1.DNSClusterFirst, &v1.PodDNSConfig{Nameservers: []string{"1.1.1.1", "2.2.2.2", "3.3.3.3"}, Searches: manyDomains(40)}),
			"search ns.svc.cluster.local svc.cluster.local cluster.local " + strings.Join(manyDomains(29), " ") +
				"\nnameserver 10.96.0.10\nnameserver 1.1.1.1\nnameserver 2.2.2.2\noptions ndots:5\n"},
	} {
		if got := podResolvConf(tc.pod); got != tc.want {
			t.Errorf("%s:\n%q\nwant\n%q", tc.name, got, tc.want)
		}
	}
}

func manyDomains(n int) []string {
	var d []string
	for i := range n {
		d = append(d, fmt.Sprintf("d%d.example", i))
	}
	return d
}

func TestSearchFitsLimits(t *testing.T) {
	long := strings.Repeat("a", 254)
	if got := searchFitsLimits([]string{"a", long, "b"}); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("a name over 253 characters: %v", got)
	}
	var wide []string
	for i := range 10 {
		wide = append(wide, fmt.Sprintf("%d%s", i, strings.Repeat("x", 249)))
	}
	got := searchFitsLimits(wide)
	if n := len(strings.Join(got, " ")); n > 2048 || len(got) != 8 {
		t.Errorf("2048 characters: %d domains, %d characters", len(got), n)
	}
}

// glibc stops the search path at the first timeout and then tries the name
// as is: 2 names, 1 with a trailing dot or without a search path.
func TestResolvFailDelay(t *testing.T) {
	cluster := "search ns.svc.cluster.local svc.cluster.local cluster.local\nnameserver 10.96.0.10\n"
	for _, tc := range []struct {
		conf, name string
		want       time.Duration
	}{
		{cluster + "options ndots:5\n", "web", 20 * time.Second},
		{cluster + "options ndots:5 timeout:1 attempts:1\n", "web", 2 * time.Second},
		{cluster + "options ndots:1 timeout:1 attempts:1\n", "web.example.com", 2 * time.Second},
		{cluster + "options timeout:1 attempts:1\n", "web.example.com.", time.Second},
		{cluster + "options timeout:99 attempts:9\n", "web", 2 * 5 * 30 * time.Second},
		{cluster + "nameserver 1.1.1.1\noptions timeout:4 attempts:1\n", "web", 2 * (4 + 4) * time.Second},
		{"nameserver 10.96.0.10\noptions timeout:0 attempts:0\n", "web", time.Second},
		{"nameserver 10.96.0.10\noptions timeout:5 attempts:2\n", "web", 10 * time.Second},
		{"nameserver 10.96.0.10\nnameserver bogus\noptions timeout:3 attempts:1\n", "web", 3 * time.Second},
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
	if got := waits.take(); !slices.Equal(got, []time.Duration{2 * time.Second}) {
		t.Errorf("client: waits %v, want 2s", got)
	}
	if ips := lookupAddrs(cctx, "web"); ips != nil {
		t.Errorf("client: lookupAddrs %v", ips)
	}
	waits.take()
	// curl -m runs out while the resolver waits: curl's timer wins.
	saved := resolverWait
	resolverWait = func(ctx context.Context, d time.Duration) { <-ctx.Done() }
	out, code := shCtx(t, cctx, "curl -sS -m 0.05 http://web")
	resolverWait = saved
	if code != 28 || !strings.HasPrefix(out, "curl: (28) Resolving timed out after ") {
		t.Errorf("client: curl -m: %q (exit %d), want (28) Resolving timed out", out, code)
	}
	for _, tc := range []struct {
		script, want string
		code         int
	}{
		// -T does not cut the name lookup short, as in busybox, and
		// busybox dies with exit code 1.
		{"wget -qO- -T 1 http://web", "wget: bad address 'web'\n", 1},
		{"wget -qO- http://web:8080/x", "wget: bad address 'web:8080'\n", 1},
		{"nc -z web 80", "nc: bad address 'web'\n", 1},
		{"ping -c 1 web", "ping: bad address 'web'\n", 1},
		{"curl -sS http://web", "curl: (6) Could not resolve host: web\n", 6},
	} {
		out, code := shCtx(t, cctx, tc.script)
		if code != tc.code || out != tc.want {
			t.Errorf("client: %s: %q (exit %d), want %q (exit %d)", tc.script, out, code, tc.want, tc.code)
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

// The resolver queries the nameservers of the pod's own resolv.conf, not
// always kube-dns (#137 S2). A nameserver outside the cluster answers, but
// it does not know the names of the cluster: NXDOMAIN for each name of the
// search path, without a wait. A denied nameserver before an allowed one
// costs its timeout for each query.
func TestDNSEgressNameservers(t *testing.T) {
	cip, oip, dip := nextLoopbackIP(), nextLoopbackIP(), nextLoopbackIP()
	coredns := testPod("coredns", dip, "tab", map[string]string{"k8s-app": "kube-dns"})
	coredns.Namespace = metav1.NamespaceSystem
	udp := v1.ProtocolUDP
	s, _, _ := udpPolicyNode(t, []*v1.Service{kubeDNSService(), testService("default", "web", "10.96.1.1")},
		&v1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: metav1.NamespaceSystem, Labels: map[string]string{"kubernetes.io/metadata.name": metav1.NamespaceSystem}}},
		coredns,
		testPod("client", cip, "tab", map[string]string{"role": "client"}),
		testPod("other", oip, "tab", map[string]string{"role": "other"}),
		// The client may query 1.1.1.1 only.
		&networkingv1.NetworkPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: "upstream", Namespace: "default"},
			Spec: networkingv1.NetworkPolicySpec{
				PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{"role": "client"}},
				PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeEgress},
				Egress: []networkingv1.NetworkPolicyEgressRule{{
					To:    []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: "1.1.1.1/32"}}},
					Ports: []networkingv1.NetworkPolicyPort{npPort(udp, 53)},
				}},
			},
		},
	)
	s.slices.Add(dnsSlice("kube-system", "kube-dns", tabNodeName, true, []string{"dns/UDP", "dns-tcp/TCP"}, dip))
	s.sync()
	waits := recordWaits(t)
	search := "search default.svc.cluster.local svc.cluster.local cluster.local\n"
	opts := "options ndots:5 timeout:1 attempts:1\n"
	cluster := resolverPodCtx(t, cip, search+"nameserver 10.96.0.10\n"+opts)
	waitFor(t, "the engine does not deny kube-dns", func() bool { return !s.dnsEgressAllowed(cluster) })

	for _, tc := range []struct {
		name   string
		ctx    context.Context
		host   string
		failed bool
		waits  []time.Duration
	}{
		// Only kube-dns, denied: the timeouts.
		{"client, kube-dns", cluster, "web", true, []time.Duration{2 * time.Second}},
		// Only 1.1.1.1 (dnsPolicy None), allowed: NXDOMAIN at once.
		{"client, 1.1.1.1", resolverPodCtx(t, cip, "nameserver 1.1.1.1\n"+opts), "web", true, nil},
		{"client, 1.1.1.1, a name outside", resolverPodCtx(t, cip, "nameserver 1.1.1.1\n"+opts), "example.com", false, nil},
		// kube-dns denied, then 1.1.1.1: 1 s for each of the 4 names.
		{"client, kube-dns then 1.1.1.1", resolverPodCtx(t, cip, search+"nameserver 10.96.0.10\nnameserver 1.1.1.1\n"+opts), "web", true, []time.Duration{4 * time.Second}},
		// 1.1.1.1 first: it answers NXDOMAIN, glibc does not ask kube-dns.
		{"client, 1.1.1.1 then kube-dns", resolverPodCtx(t, cip, search+"nameserver 1.1.1.1\nnameserver 10.96.0.10\n"+opts), "web", true, nil},
		// No policy: 1.1.1.1 does not know web either.
		{"other, 1.1.1.1", resolverPodCtx(t, oip, "nameserver 1.1.1.1\n"+opts), "web", true, nil},
		{"other, kube-dns", resolverPodCtx(t, oip, search+"nameserver 10.96.0.10\n"+opts), "web", false, nil},
		// The CoreDNS pod itself as the nameserver is the cluster DNS.
		{"other, a CoreDNS pod", resolverPodCtx(t, oip, search+"nameserver "+dip+"\n"+opts), "web", false, nil},
	} {
		if got := dnsBlocked(tc.ctx, tc.host); got != tc.failed {
			t.Errorf("%s: %s fails %v, want %v", tc.name, tc.host, got, tc.failed)
		}
		if got := waits.take(); !slices.Equal(got, tc.waits) {
			t.Errorf("%s: waits %v, want %v", tc.name, got, tc.waits)
		}
	}
}
