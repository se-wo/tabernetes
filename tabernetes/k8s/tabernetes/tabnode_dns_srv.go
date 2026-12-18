package main

// SRV records of the cluster DNS, like the kubernetes plugin of CoreDNS
// (https://github.com/kubernetes/dns/blob/master/docs/specification.md,
// section 2.4.2 and 2.5.2):
//
//   _<port>._<proto>.<svc>.<ns>.svc.cluster.local  one record per matching
//                                                  port of the Service
//   <svc>.<ns>.svc.cluster.local                   all ports
//
// A Service with a cluster IP gets the target <svc>.<ns>.svc.cluster.local
// and the port of the Service. A headless Service gets one record per ready
// endpoint: the target <hostname>.<svc>.<ns>.svc.cluster.local, where the
// hostname is the one of the endpoint or its IP with dashes, and the port of
// the endpoint; the A records of the targets go in the additional section.
// "*" and "any" match every port name and protocol, as in CoreDNS. Found by
// the parity table (docs/docker-node-check/parity.sh): the Docker node runs
// the real CoreDNS, the tab had no SRV records.

import (
	"net"
	"strings"

	v1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
)

type srvRecord struct {
	priority, weight, port uint16
	target                 string // fully qualified, without the dot at the end
	ip                     string // the A record of the target, "" for none
}

// srvName splits a name of the cluster domain into the port label, the
// protocol label, the Service and the namespace. Port and protocol are ""
// for <svc>.<ns>.svc.cluster.local.
func srvName(name string) (port, proto, svc, ns string, ok bool) {
	rest, found := strings.CutSuffix(strings.TrimSuffix(name, "."), ".svc."+clusterDomain)
	if !found {
		return "", "", "", "", false
	}
	labels := strings.Split(rest, ".")
	switch len(labels) {
	case 2:
		return "", "", labels[0], labels[1], true
	case 4:
		p, okp := strings.CutPrefix(labels[0], "_")
		q, okq := strings.CutPrefix(labels[1], "_")
		if (!okp && labels[0] != "*") || (!okq && labels[1] != "*") {
			return "", "", "", "", false
		}
		if labels[0] == "*" {
			p = "*"
		}
		if labels[1] == "*" {
			q = "*"
		}
		return p, q, labels[2], labels[3], true
	}
	return "", "", "", "", false
}

// srvMatch tells if a port name and protocol match the labels of the query.
func srvMatch(want, have string) bool {
	return want == "" || want == "*" || want == "any" || strings.EqualFold(want, have)
}

// lookupSRV answers an SRV query. ok is false when the name does not exist
// (NXDOMAIN).
func (s *serviceProxy) lookupSRV(name string) (recs []srvRecord, ok bool) {
	if !s.synced.Load() || s.services == nil {
		return nil, false
	}
	portLabel, protoLabel, svcName, ns, ok := srvName(strings.ToLower(name))
	if !ok {
		return nil, false
	}
	chargeDNS()
	svc, err := s.services.Services(ns).Get(svcName)
	if err != nil {
		return nil, false
	}
	match := func(name string, proto v1.Protocol) bool {
		if proto == "" {
			proto = v1.ProtocolTCP
		}
		return srvMatch(portLabel, name) && srvMatch(protoLabel, string(proto))
	}
	host := svcName + "." + ns + ".svc." + clusterDomain
	switch {
	case svc.Spec.Type == v1.ServiceTypeExternalName:
		// The external name is the target, as in CoreDNS.
		target := strings.TrimSuffix(strings.ToLower(svc.Spec.ExternalName), ".")
		for _, p := range svc.Spec.Ports {
			if match(p.Name, p.Protocol) {
				recs = append(recs, srvRecord{port: uint16(p.Port), target: target})
			}
		}
		if len(svc.Spec.Ports) == 0 && portLabel == "" {
			recs = append(recs, srvRecord{target: target})
		}
	case svc.Spec.ClusterIP != v1.ClusterIPNone:
		for _, p := range svc.Spec.Ports {
			if match(p.Name, p.Protocol) {
				recs = append(recs, srvRecord{port: uint16(p.Port), target: host, ip: svc.Spec.ClusterIP})
			}
		}
	default:
		if s.slices == nil {
			break
		}
		objs, _ := s.slices.ByIndex(sliceIndex, ns+"/"+svcName)
		seen := map[srvRecord]bool{}
		for _, obj := range objs {
			es := obj.(*discoveryv1.EndpointSlice)
			if es.AddressType != discoveryv1.AddressTypeIPv4 {
				continue
			}
			for _, p := range es.Ports {
				proto := v1.ProtocolTCP
				if p.Protocol != nil {
					proto = *p.Protocol
				}
				if p.Port == nil || !match(deref(p.Name), proto) {
					continue
				}
				for _, ep := range es.Endpoints {
					if len(ep.Addresses) == 0 || (ep.Conditions.Ready != nil && !*ep.Conditions.Ready && !svc.Spec.PublishNotReadyAddresses) {
						continue
					}
					ip := ep.Addresses[0]
					h := deref(ep.Hostname)
					if h == "" {
						h = strings.ReplaceAll(ip, ".", "-")
					}
					r := srvRecord{port: uint16(*p.Port), target: h + "." + host, ip: ip}
					if !seen[r] {
						seen[r] = true
						recs = append(recs, r)
					}
				}
			}
		}
	}
	if len(recs) == 0 {
		// No such port, or a headless Service without ready endpoints:
		// CoreDNS answers NXDOMAIN (errNoItems).
		return nil, false
	}
	// CoreDNS shares the weight 100 between the records of one priority.
	if n := len(recs); n > 0 {
		w := uint16(100 / n)
		if w == 0 {
			w = 1
		}
		for i := range recs {
			recs[i].weight = w
		}
	}
	return recs, true
}

// dashedIP is the IP of the first label of 10-244-0-5.web.default.svc.cluster.local,
// the name of an endpoint without a hostname behind a headless Service.
func dashedIP(label string) (string, bool) {
	ip := net.ParseIP(strings.ReplaceAll(label, "-", "."))
	if ip == nil || ip.To4() == nil || strings.Count(label, "-") != 3 {
		return "", false
	}
	return ip.String(), true
}
