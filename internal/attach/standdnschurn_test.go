package attach

import (
	"strings"
	"testing"
)

// dnsChurn says whether a difference from the snapshot before attach is
// what CoreDNS scaled to no pod and back changes (make stand-e2e-dns): its
// pods, the kube-dns Endpoints and EndpointSlices, and the generation of
// its Deployment and ReplicaSets, nothing else of them.
func dnsChurn(u string) bool {
	for _, p := range []string{"added: pods kube-system/coredns-", "removed: pods kube-system/coredns-",
		"changed: endpoints kube-system/kube-dns at ", "changed: endpointslices.discovery.k8s.io kube-system/kube-dns-",
		"added: endpointslices.discovery.k8s.io kube-system/kube-dns-", "removed: endpointslices.discovery.k8s.io kube-system/kube-dns-"} {
		if strings.HasPrefix(u, p) {
			return true
		}
	}
	if u == "changed: deployments.apps kube-system/coredns at .metadata.generation" {
		return true
	}
	rest, ok := strings.CutPrefix(u, "changed: replicasets.apps kube-system/coredns-")
	if !ok {
		return false
	}
	name, at, ok := strings.Cut(rest, " at ")
	return ok && !strings.ContainsAny(name, " /") && at == ".metadata.generation"
}

// taintChurn says whether a difference is one the apply phase's removal
// and return of the control plane's taint leaves: kube-dns's Endpoints and
// EndpointSlice stamped again (their annotations, the slice's generation),
// and nothing of their addresses. Seen on q14 on 2026-12-10 with the phase
// and not without it; why the stamps move (a kubelet restart on the
// control plane, believed) is not shown.
func taintChurn(u string) bool {
	if u == "changed: endpoints kube-system/kube-dns at .metadata.annotations" {
		return true
	}
	rest, ok := strings.CutPrefix(u, "changed: endpointslices.discovery.k8s.io kube-system/kube-dns-")
	if !ok {
		return false
	}
	name, at, ok := strings.Cut(rest, " at ")
	return ok && !strings.ContainsAny(name, " /") &&
		(at == ".metadata.annotations" || at == ".metadata.generation" || at == ".metadata.annotations, .metadata.generation")
}

func TestTaintChurn(t *testing.T) {
	for u, want := range map[string]bool{
		"changed: endpoints kube-system/kube-dns at .metadata.annotations":                                                   true,
		"changed: endpointslices.discovery.k8s.io kube-system/kube-dns-66ktw at .metadata.annotations, .metadata.generation": true,
		"changed: endpointslices.discovery.k8s.io kube-system/kube-dns-66ktw at .metadata.generation":                        true,
		"changed: endpoints kube-system/kube-dns at .subsets":                                                                false,
		"changed: endpointslices.discovery.k8s.io kube-system/kube-dns-66ktw at .endpoints[0].addresses[0]":                  false,
		"removed: endpointslices.discovery.k8s.io kube-system/kube-dns-66ktw":                                                false,
		"changed: endpointslices.discovery.k8s.io kube-system/other at .metadata.annotations":                                false,
		"changed: endpoints kube-system/other at .metadata.annotations":                                                      false,
	} {
		if taintChurn(u) != want {
			t.Errorf("taintChurn(%q) = %v, want %v", u, !want, want)
		}
	}
}

func TestDNSChurn(t *testing.T) {
	cases := map[string]bool{
		"added: pods kube-system/coredns-f98564579-nhr6c":                                                        true,
		"removed: pods kube-system/coredns-f98564579-abcde":                                                      true,
		"changed: endpoints kube-system/kube-dns at .subsets":                                                    true,
		"changed: endpointslices.discovery.k8s.io kube-system/kube-dns-bsvnt at .endpoints[0].addresses[0]":      true,
		"changed: deployments.apps kube-system/coredns at .metadata.generation":                                  true,
		"changed: replicasets.apps kube-system/coredns-f98564579 at .metadata.generation":                        true,
		"changed: deployments.apps kube-system/coredns at .metadata.generation, .spec.replicas":                  false,
		"changed: replicasets.apps kube-system/coredns-f98564579 at .metadata.generation, .spec.replicas":        false,
		"changed: replicasets.apps kube-system/coredns-f98564579 at .metadata.annotations.minosd.io/stand-trial": false,
		"changed: pods kube-system/coredns-f98564579-nhr6c at .spec.containers[0].image":                         false,
		"added: pods kube-system/kube-proxy-srq68":                                                               false,
		"changed: configmaps kube-system/coredns at .data.Corefile":                                              false,
		"added: pods default/minosd-e2e-dns-0a1b2c3d":                                                            false,
	}
	for u, want := range cases {
		if got := dnsChurn(u); got != want {
			t.Errorf("dnsChurn(%q) = %v, want %v", u, got, want)
		}
	}
}
