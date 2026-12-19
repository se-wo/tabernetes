package main

// The resolver of a pod and NetworkPolicy (#137). The tools of a pod (wget,
// curl, nc, telnet, ping, the name lookups of WebAssembly pods) resolve
// names in the process, from the service proxy, which is what CoreDNS
// answers. On a real node the resolver of the pod sends its queries to the
// nameservers of its /etc/resolv.conf (the ClusterIP of kube-dns on 53/UDP
// for dnsPolicy ClusterFirst), and an egress policy of the pod that does not
// allow them drops them: the resolver waits for the options timeout and
// attempts of /etc/resolv.conf, and the tool fails, busybox wget with "bad
// address". nslookup sends real queries over the UDP table (coreutils.go),
// so the policy already applies there. dnsBlocked asks the same question
// for the in-process lookup: for each nameserver of the pod the Service
// translation of kube-proxy, then the policy of the flow table (udpPolicy),
// the same steps as the first datagram of nslookup.
//
// The model of the waits is the resolver of glibc (busybox:latest is the
// glibc variant). musl (busybox:musl, alpine, curlimages/curl) waits
// differently (timeout in total for each query, no search walk after a
// timeout); the tab does not tell the two apart.

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// clusterDNSIP is the nameserver of the pods with dnsPolicy ClusterFirst:
// the --cluster-dns of the kubelet, the ClusterIP of kube-dns in
// addons/coredns.yaml. The one source of the address: nslookup and
// dnsServer fall back to it, and the resolver reads it from resolv.conf.
const clusterDNSIP = "10.96.0.10"

// The limits of the kubelet on resolv.conf (formDNSConfigFitsLimits,
// pkg/apis/core/validation): at most 3 nameservers, at most 32 search
// domains of at most 253 characters, 2048 characters in all.
const (
	maxDNSNameservers     = 3
	maxDNSSearchPaths     = 32
	maxDNSSearchListChars = 2048
	maxDNSSearchLen       = 253
)

// podResolvConf is /etc/resolv.conf of a pod as the kubelet writes it
// (pkg/kubelet/network/dns): for dnsPolicy ClusterFirst the cluster DNS, the
// search path of the namespace and ndots:5; for None nothing. Then
// dnsConfig: its nameservers and searches come after, without duplicates,
// and its options replace those of the same name or come after. An option
// without a value is its bare name. The limits of the kubelet apply.
//
// dnsPolicy Default, and ClusterFirst with hostNetwork, get the resolv.conf
// of the node from a kubelet (podDNSHost: its --resolv-conf, no cluster
// search path). A browser tab has no resolv.conf of its own: names outside
// the cluster go to the resolver of the browser (fetch). So these pods get
// the cluster resolv.conf on the tab, and their lookups resolve the names of
// the cluster, which a real node's resolver would not.
func podResolvConf(pod *v1.Pod) string {
	var servers, searches, options []string
	if pod.Spec.DNSPolicy != v1.DNSNone {
		servers = []string{clusterDNSIP}
		searches = []string{pod.Namespace + ".svc." + clusterDomain, "svc." + clusterDomain, clusterDomain}
		options = []string{"ndots:5"}
	}
	if c := pod.Spec.DNSConfig; c != nil {
		servers = omitDuplicates(append(servers, c.Nameservers...))
		searches = omitDuplicates(append(searches, c.Searches...))
		for _, o := range c.Options {
			opt := o.Name
			if o.Value != nil && *o.Value != "" {
				opt += ":" + *o.Value
			}
			i := slices.IndexFunc(options, func(s string) bool {
				name, _, _ := strings.Cut(s, ":")
				return name == o.Name
			})
			if i >= 0 {
				options[i] = opt
			} else {
				options = append(options, opt)
			}
		}
	}
	servers = servers[:min(len(servers), maxDNSNameservers)]
	searches = searchFitsLimits(searches)
	var b strings.Builder
	if len(searches) > 0 {
		fmt.Fprintf(&b, "search %s\n", strings.Join(searches, " "))
	}
	for _, s := range servers {
		fmt.Fprintf(&b, "nameserver %s\n", s)
	}
	if len(options) > 0 {
		fmt.Fprintf(&b, "options %s\n", strings.Join(options, " "))
	}
	return b.String()
}

// searchFitsLimits cuts the search path as formDNSSearchFitsLimits of the
// kubelet does.
func searchFitsLimits(searches []string) []string {
	searches = searches[:min(len(searches), maxDNSSearchPaths)]
	searches = slices.DeleteFunc(searches, func(s string) bool { return len(s) > maxDNSSearchLen })
	for len(searches) > 0 && len(strings.Join(searches, " ")) > maxDNSSearchListChars {
		searches = searches[:len(searches)-1]
	}
	return searches
}

func omitDuplicates(list []string) []string {
	var out []string
	for _, s := range list {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// resolvConf is what the resolver of a pod reads of /etc/resolv.conf.
type resolvConf struct {
	servers  []netip.Addr // at most 3 (MAXNS)
	searches int
	timeout  time.Duration
	attempts int
}

// parseResolvConf reads resolv.conf like glibc: timeout 5 s (at most 30),
// attempts 2 (at most 5), at most 3 nameservers.
func parseResolvConf(b []byte) resolvConf {
	rc := resolvConf{timeout: 5 * time.Second, attempts: 2}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 0 {
			continue
		}
		switch f[0] {
		case "nameserver":
			if len(rc.servers) >= 3 || len(f) < 2 {
				continue
			}
			if a, err := netip.ParseAddr(f[1]); err == nil {
				rc.servers = append(rc.servers, a.Unmap())
			}
		case "search", "domain":
			rc.searches = len(f) - 1
		case "options":
			for _, o := range f[1:] {
				name, val, _ := strings.Cut(o, ":")
				n, err := strconv.Atoi(val)
				if err != nil || n < 0 {
					continue
				}
				switch name {
				case "timeout":
					rc.timeout = time.Duration(min(n, 30)) * time.Second
				case "attempts":
					rc.attempts = min(n, 5)
				}
			}
		}
	}
	return rc
}

// nsWait is how long send_dg of glibc (res_send.c) waits for nameserver i
// in one attempt: timeout for the first one, timeout<<i divided by the
// number of nameservers for the others, at least 1 s. The queries for A and
// AAAA go out together.
func (rc resolvConf) nsWait(i int) time.Duration {
	d := rc.timeout << i
	if i > 0 {
		d /= time.Duration(max(len(rc.servers), 1))
	}
	return max(d, time.Second)
}

// failNames is how many names the resolver of glibc queries when no
// nameserver answers. __res_context_search stops the search path at the
// first timeout (TRY_AGAIN without SERVFAIL: done++), but still tries the
// name as is if it has not yet: so 2 names (web.<ns>.svc.cluster.local and
// web, or with ndots ≤ dots the name as is and the first search domain),
// and 1 with a trailing dot or without a search path.
func (rc resolvConf) failNames(name string) int {
	if strings.HasSuffix(name, ".") || rc.searches == 0 {
		return 1
	}
	return 2
}

// walkNames is how many names the resolver queries when each answer is
// NXDOMAIN: the whole search path and the name as is.
func (rc resolvConf) walkNames(name string) int {
	if strings.HasSuffix(name, ".") {
		return 1
	}
	return rc.searches + 1
}

// failDelay is how long the resolver of glibc waits for name when no
// nameserver answers: each name it queries (failNames), each attempt, each
// nameserver (nsWait). With one nameserver, the defaults (timeout:5
// attempts:2) and the search path of a pod, a name fails after 20 s; with
// timeout:1 attempts:1 after 2 s.
func (rc resolvConf) failDelay(name string) time.Duration {
	var round time.Duration
	for i := range max(len(rc.servers), 1) {
		round += rc.nsWait(i)
	}
	return time.Duration(rc.failNames(name)*max(rc.attempts, 1)) * round
}

// skipDelay is how long one query waits for the nameservers before
// nameserver i, which do not answer, in the first attempt.
func (rc resolvConf) skipDelay(i int) time.Duration {
	var d time.Duration
	for j := range i {
		d += rc.nsWait(j)
	}
	return d
}

// podResolv reads /etc/resolv.conf of the container of ctx. Without the
// file, the one of ClusterFirst in the namespace of the pod.
func podResolv(ctx context.Context) resolvConf {
	if pe := procOf(ctx); pe != nil && pe.w != nil && pe.c != nil && pe.w.dir != "" {
		f := filepath.Join(pe.w.dir, "containers", pe.c.spec.Name, "rootfs", "etc", "resolv.conf")
		if b, err := os.ReadFile(f); err == nil {
			return parseResolvConf(b)
		}
	}
	return parseResolvConf([]byte(podResolvConf(&v1.Pod{})))
}

// dnsQuery tells which nameserver of servers (the resolv.conf of the pod of
// ctx) first gets the query of the resolver: for each, the Service
// translation of kube-proxy on 53/UDP to one endpoint, then the policy, as
// routeUDP does. server is its index, -1 if the policy drops the queries to
// all of them; cluster tells whether it is the cluster DNS (the ClusterIP of
// kube-dns or a CoreDNS pod), which knows the names of the cluster. ok is
// false for the terminal and a hostNetwork pod (the node IP), and for a pod
// without nameservers: the lookup goes on as before. The cluster DNS
// without a ready endpoint of kube-dns for 53/UDP counts as answering:
// nslookup answers from the service proxy in that case too (kubeDNSProto).
//
// The translation goes through pick, as the first datagram would; with
// sessionAffinity on kube-dns that records the affinity of the pod.
func (s *serviceProxy) dnsQuery(ctx context.Context, servers []netip.Addr) (server int, cluster, ok bool) {
	pe := procOf(ctx)
	if s == nil || pe == nil || pe.ip == "" || pe.ip == tabNodeIP || len(servers) == 0 {
		return 0, false, false
	}
	src, err := netip.ParseAddr(pe.ip)
	if err != nil {
		return 0, false, false
	}
	from := netip.AddrPortFrom(src.Unmap(), 0)
	kubeDNS, _ := netip.ParseAddr(s.dnsServer())
	coreDNS := s.coreDNSPods()
	served := s.kubeDNSProto() == "udp"
	for i, ns := range servers {
		isCluster := ns == kubeDNS.Unmap() || slices.Contains(coreDNS, ns)
		if isCluster && !served {
			return i, true, true
		}
		ep, _, v := s.translateUDP(from, netip.AddrPortFrom(ns, 53))
		if v == udpDeliver && udpPolicy(ctx, from, ep) {
			return i, isCluster, true
		}
	}
	return -1, false, true
}

// coreDNSPods are the IPs of the endpoints of kube-dns for 53/UDP.
func (s *serviceProxy) coreDNSPods() []netip.Addr {
	if s == nil || !s.synced.Load() || s.slices == nil {
		return nil
	}
	svc, err := s.services.Services(metav1.NamespaceSystem).Get("kube-dns")
	if err != nil {
		return nil
	}
	var ips []netip.Addr
	for _, sp := range svc.Spec.Ports {
		if sp.Port != 53 || sp.Protocol != v1.ProtocolUDP {
			continue
		}
		for _, e := range s.endpoints(svcPort{namespace: svc.Namespace, name: svc.Name, portName: sp.Name, proto: v1.ProtocolUDP}) {
			if a, err := netip.ParseAddr(e.ip); err == nil {
				ips = append(ips, a.Unmap())
			}
		}
	}
	return ips
}

// dnsEgressAllowed reports whether the resolver of the pod of ctx reaches
// a nameserver of its resolv.conf.
func (s *serviceProxy) dnsEgressAllowed(ctx context.Context) bool {
	i, _, ok := s.dnsQuery(ctx, podResolv(ctx).servers)
	return !ok || i >= 0
}

// resolverWait waits d, or until ctx ends. Tests replace it.
var resolverWait = func(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// dnsBlocked reports whether a name lookup of the pod of ctx fails at the
// nameservers of its /etc/resolv.conf, and waits as the resolver of glibc
// does:
//   - the egress policy drops the queries to all of them: failDelay;
//   - the first that gets the query is not the cluster DNS (dnsPolicy None,
//     or dnsConfig nameservers before it is reached): it answers NXDOMAIN
//     for the names of the cluster (and for names without a dot), after the
//     waits for the nameservers before it for each name of the search path;
//     other names resolve outside the cluster as before;
//   - the cluster DNS gets it: the name resolves from the service proxy,
//     after the waits for the nameservers before it (for one query).
//
// An IP and a name of /etc/hosts of the pod need no query. A caller that
// has a deadline checks ctx after the call: the wait ends with ctx.
func dnsBlocked(ctx context.Context, name string) bool {
	if name == "" || net.ParseIP(strings.Trim(name, "[]")) != nil {
		return false
	}
	if theTabNode == nil || theTabNode.net == nil || procOf(ctx) == nil {
		return false
	}
	if len(hostsLookup(podHosts(ctx), strings.TrimSuffix(name, "."))) > 0 {
		return false
	}
	rc := podResolv(ctx)
	i, cluster, ok := theTabNode.net.dnsQuery(ctx, rc.servers)
	wait := func(d time.Duration) {
		if d > 0 {
			resolverWait(ctx, d)
		}
	}
	switch {
	case !ok:
		return false
	case i < 0:
		wait(rc.failDelay(name))
		return true
	case cluster:
		wait(rc.skipDelay(i))
		return false
	case inCluster(ctx, name) || noSuchHost(ctx, name):
		wait(time.Duration(rc.walkNames(name)) * rc.skipDelay(i))
		return true
	default:
		wait(rc.skipDelay(i))
		return false
	}
}
