package main

import (
	"fmt"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
	v1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"
)

// srvQuery asks answerDNS and unpacks the answer.
func srvQuery(t *testing.T, s *serviceProxy, name string, typ dnsmessage.Type) dnsmessage.Message {
	t.Helper()
	q, err := dnsQueryMsg(7, name, typ)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.answerDNS(q, "udp", &corednsStats{})
	if err != nil {
		t.Fatal(err)
	}
	var m dnsmessage.Message
	if err := m.Unpack(b); err != nil {
		t.Fatal(err)
	}
	return m
}

func srvAnswers(m dnsmessage.Message) []string {
	var out []string
	for _, r := range m.Answers {
		if b, ok := r.Body.(*dnsmessage.SRVResource); ok {
			out = append(out, fmt.Sprintf("%s:%d/%d", b.Target, b.Port, b.Weight))
		}
	}
	return out
}

func TestDNSSRV(t *testing.T) {
	web := testService("default", "web", "10.96.1.1")
	web.Spec.Ports = []v1.ServicePort{{Name: "http", Port: 80}, {Name: "dns", Port: 53, Protocol: v1.ProtocolUDP}}
	hl := testService("default", "hl", v1.ClusterIPNone)
	hl.Spec.Ports = []v1.ServicePort{{Name: "dns", Port: 53, Protocol: v1.ProtocolUDP}}
	s := dnsTestProxy(web, hl)
	es := dnsSlice("default", "hl", "tab", true, []string{"dns/UDP"}, "10.244.0.5", "10.244.0.6")
	es.Endpoints[1].Hostname = ptr.To("db-0")
	s.slices.Add(es)
	s.slices.Add(dnsSlice("default", "hl", "node-1", false, []string{"dns/UDP"}, "10.244.1.9"))

	for _, c := range []struct {
		name  string
		rcode dnsmessage.RCode
		want  []string
	}{
		{"_http._tcp.web.default.svc.cluster.local", dnsmessage.RCodeSuccess, []string{"web.default.svc.cluster.local.:80/100"}},
		{"_HTTP._TCP.web.default.svc.cluster.local", dnsmessage.RCodeSuccess, []string{"web.default.svc.cluster.local.:80/100"}},
		{"_dns._udp.web.default.svc.cluster.local", dnsmessage.RCodeSuccess, []string{"web.default.svc.cluster.local.:53/100"}},
		{"web.default.svc.cluster.local", dnsmessage.RCodeSuccess, []string{"web.default.svc.cluster.local.:80/50", "web.default.svc.cluster.local.:53/50"}},
		{"*.*.web.default.svc.cluster.local", dnsmessage.RCodeSuccess, []string{"web.default.svc.cluster.local.:80/50", "web.default.svc.cluster.local.:53/50"}},
		{"_dns._tcp.web.default.svc.cluster.local", dnsmessage.RCodeNameError, nil},
		{"_nope._tcp.web.default.svc.cluster.local", dnsmessage.RCodeNameError, nil},
		{"_http._tcp.nope.default.svc.cluster.local", dnsmessage.RCodeNameError, nil},
		{"nope.default.svc.cluster.local", dnsmessage.RCodeNameError, nil},
		// Headless: one record per ready endpoint, the hostname or the IP
		// with dashes, the port of the endpoint.
		{"_dns._udp.hl.default.svc.cluster.local", dnsmessage.RCodeSuccess, []string{"10-244-0-5.hl.default.svc.cluster.local.:53/50", "db-0.hl.default.svc.cluster.local.:53/50"}},
	} {
		m := srvQuery(t, s, c.name, dnsmessage.TypeSRV)
		got := srvAnswers(m)
		if m.RCode != c.rcode || len(got) != len(c.want) {
			t.Errorf("%s: %v %v, want %v %v", c.name, m.RCode, got, c.rcode, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s: %v, want %v", c.name, got, c.want)
				break
			}
		}
	}

	// A name that exists with other records: no SRV, but not NXDOMAIN.
	m0 := srvQuery(t, s, "10-244-0-5.hl.default.svc.cluster.local", dnsmessage.TypeSRV)
	if m0.RCode != dnsmessage.RCodeSuccess || len(m0.Answers) != 0 {
		t.Errorf("endpoint name: %v %d answers", m0.RCode, len(m0.Answers))
	}
	// A ClusterIP Service: the A record of the target is additional.
	m0 = srvQuery(t, s, "_http._tcp.web.default.svc.cluster.local", dnsmessage.TypeSRV)
	if len(m0.Additionals) != 1 || m0.Additionals[0].Body.(*dnsmessage.AResource).A != [4]byte{10, 96, 1, 1} {
		t.Errorf("additional of web: %+v", m0.Additionals)
	}

	// The A records of the targets of a headless Service are additional
	// records, and the targets resolve.
	m := srvQuery(t, s, "_dns._udp.hl.default.svc.cluster.local", dnsmessage.TypeSRV)
	if len(m.Additionals) != 2 {
		t.Fatalf("additionals: %+v", m.Additionals)
	}
	if a, ok := m.Additionals[0].Body.(*dnsmessage.AResource); !ok || a.A != [4]byte{10, 244, 0, 5} {
		t.Errorf("additional: %+v", m.Additionals[0])
	}
	for name, want := range map[string]string{
		"10-244-0-5.hl.default.svc.cluster.local": "10.244.0.5",
		"db-0.hl.default.svc.cluster.local":       "10.244.0.6",
	} {
		if got, ok := s.resolve(name, "default"); !ok || got != want {
			t.Errorf("resolve %s = %s %v, want %s", name, got, ok, want)
		}
	}
}
