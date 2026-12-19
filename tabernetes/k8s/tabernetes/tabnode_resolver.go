package main

// The resolver of a pod and NetworkPolicy (#137). The tools of a pod (wget,
// curl, nc, telnet, ping, the name lookups of WebAssembly pods) resolve
// names in the process, from the service proxy, which is what CoreDNS
// answers. On a real node the resolver of the pod sends its queries to the
// ClusterIP of kube-dns on 53/UDP, and an egress policy of the pod that does
// not allow them drops them: the resolver waits for the options timeout and
// attempts of /etc/resolv.conf for each name of the search path, and the
// tool fails, busybox wget with "bad address". nslookup sends real queries
// over the UDP table (coreutils.go), so the policy already applies there.
// dnsBlocked asks the same question for the in-process lookup: the Service
// translation of kube-proxy for kube-dns, then the policy of the flow table
// (udpPolicy), the same steps as the first datagram of nslookup.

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
)

// clusterDNSIP is the nameserver of the pods with dnsPolicy ClusterFirst:
// the --cluster-dns of the kubelet, the ClusterIP of kube-dns.
const clusterDNSIP = "10.96.0.10"

// podResolvConf is /etc/resolv.conf of a pod as the kubelet writes it
// (pkg/kubelet/network/dns): for dnsPolicy ClusterFirst (and the others of
// the tab) the cluster DNS, the search path of the namespace and ndots:5;
// for None nothing. Then dnsConfig: its nameservers and searches come after,
// without duplicates, and its options replace those of the same name or
// come after.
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
			if o.Value != nil {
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
	nameservers int // at most 3 (MAXNS)
	searches    int
	timeout     time.Duration
	attempts    int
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
			if len(f) > 1 && rc.nameservers < 3 {
				rc.nameservers++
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

// failDelay is how long the resolver of glibc waits for name when no
// nameserver answers: each name of the search path (and the name itself),
// each attempt, each nameserver. send_dg of res_send.c waits timeout for the
// first nameserver and timeout<<i divided by the number of nameservers for
// nameserver i, at least 1 s. The queries for A and AAAA go out together.
// With one nameserver, the defaults (timeout:5 attempts:2) and the search
// path of a pod, a name fails after 40 s; with timeout:1 attempts:1 after
// 4 s.
func (rc resolvConf) failDelay(name string) time.Duration {
	names := rc.searches + 1
	if strings.HasSuffix(name, ".") {
		names = 1
	}
	ns := max(rc.nameservers, 1)
	var round time.Duration
	for i := range ns {
		d := rc.timeout << i
		if i > 0 {
			d /= time.Duration(ns)
		}
		round += max(d, time.Second)
	}
	return time.Duration(names*max(rc.attempts, 1)) * round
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

// dnsEgressAllowed reports whether the first query of the resolver of the
// pod of ctx gets out: the Service translation of the ClusterIP of kube-dns
// on 53/UDP to one endpoint, then the policy, as routeUDP does. The
// terminal, a hostNetwork pod (the node IP) and a node without a ready
// endpoint of kube-dns for 53/UDP are not examined: nslookup answers from
// the service proxy in that case too (kubeDNSProto).
func (s *serviceProxy) dnsEgressAllowed(ctx context.Context) bool {
	pe := procOf(ctx)
	if s == nil || pe == nil || pe.ip == "" || pe.ip == tabNodeIP || s.kubeDNSProto() != "udp" {
		return true
	}
	src, err := netip.ParseAddr(pe.ip)
	if err != nil {
		return true
	}
	dst, err := netip.ParseAddr(s.dnsServer())
	if err != nil {
		return true
	}
	from := netip.AddrPortFrom(src.Unmap(), 0)
	ep, _, v := s.translateUDP(from, netip.AddrPortFrom(dst.Unmap(), 53))
	if v != udpDeliver {
		return true
	}
	return udpPolicy(ctx, from, ep)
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

// dnsBlocked reports whether a name lookup of the pod of ctx fails because
// its egress policy drops the queries to kube-dns. It then waits as the
// resolver does (failDelay). An IP and a name of /etc/hosts of the pod need
// no query.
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
	if theTabNode.net.dnsEgressAllowed(ctx) {
		return false
	}
	resolverWait(ctx, podResolv(ctx).failDelay(name))
	return true
}
