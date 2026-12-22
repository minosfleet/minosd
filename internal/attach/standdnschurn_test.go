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

// endpointStamps says whether a difference is an endpoint written again
// with nothing of its addresses changed: kube-dns's Endpoints and
// EndpointSlices with a new time of their last change, and the generation
// of the default/kubernetes slice.
func endpointStamps(u string) bool {
	if u == "changed: endpointslices.discovery.k8s.io default/kubernetes at .metadata.generation" {
		return true
	}
	if rest, ok := strings.CutPrefix(u, "changed: endpoints kube-system/kube-dns at "); ok {
		return rest == ".metadata.annotations.endpoints.kubernetes.io/last-change-trigger-time"
	}
	rest, ok := strings.CutPrefix(u, "changed: endpointslices.discovery.k8s.io kube-system/kube-dns-")
	if !ok {
		return false
	}
	name, at, ok := strings.Cut(rest, " at ")
	return ok && !strings.ContainsAny(name, " /") &&
		(at == ".metadata.annotations.endpoints.kubernetes.io/last-change-trigger-time" || at == ".metadata.generation" ||
			at == ".metadata.annotations.endpoints.kubernetes.io/last-change-trigger-time, .metadata.generation")
}

// ownRequest says whether a difference is a certificate request that the
// run itself made a kubelet ask for: by a machine's link cut and given back
// (the virtual IP phase), or by the configurations given back at the end of
// the apply phase. own holds their names, read when minosd wrote nothing in
// between; any other new request stays a difference.
func ownRequest(u string, own map[string]bool) bool {
	name, ok := strings.CutPrefix(u, "added: certificatesigningrequests.certificates.k8s.io /")
	return ok && own[name]
}

// apiServerChurn is what the apply phase's API server flag on the only
// control plane leaves after the flag was applied and the configuration
// given back: the API server's mirror pod made again, with Talos's
// configuration version of the restored flags, and the endpoints that
// follow the API server. Nothing else of the pod, and no other pod.
func apiServerChurn(u string) bool {
	if endpointStamps(u) {
		return true
	}
	rest, ok := strings.CutPrefix(u, "changed: pods kube-system/kube-apiserver-")
	if !ok {
		return false
	}
	name, at, ok := strings.Cut(rest, " at ")
	if !ok || strings.ContainsAny(name, " /") {
		return false
	}
	for _, f := range strings.Split(at, ", ") {
		switch f {
		case ".metadata.annotations.kubernetes.io/config.hash", ".metadata.annotations.kubernetes.io/config.mirror",
			".metadata.annotations.kubernetes.io/config.seen", ".metadata.annotations.talos.dev/config-version",
			".metadata.uid", ".metadata.creationTimestamp":
		default:
			return false
		}
	}
	return true
}

func TestAPIServerChurn(t *testing.T) {
	for u, want := range map[string]bool{
		"changed: pods kube-system/kube-apiserver-minosd-q13-controlplane-1 at .metadata.annotations.kubernetes.io/config.hash, .metadata.annotations.kubernetes.io/config.mirror, .metadata.annotations.kubernetes.io/config.seen, .metadata.annotations.talos.dev/config-version, .metadata.creationTimestamp, .metadata.uid": true,
		"changed: endpointslices.discovery.k8s.io kube-system/kube-dns-shp57 at .metadata.annotations.endpoints.kubernetes.io/last-change-trigger-time, .metadata.generation":                                                                                                                                                   true,
		"changed: endpoints kube-system/kube-dns at .metadata.annotations.endpoints.kubernetes.io/last-change-trigger-time":                                                                                                                                                                                                     true,
		"changed: endpointslices.discovery.k8s.io default/kubernetes at .metadata.generation":                                                                                                                                                                                                                                   true,
		"changed: pods kube-system/kube-apiserver-cp-1 at .spec.containers[0].command":                                                                                                                                                                                                                                          false,
		"changed: pods kube-system/kube-scheduler-cp-1 at .metadata.uid":                                                                                                                                                                                                                                                        false,
		"removed: pods kube-system/kube-apiserver-cp-1":                                                                                                                                                                                                                                                                         false,
		"changed: endpoints kube-system/kube-dns at .subsets":                                                                                                                                                                                                                                                                   false,
	} {
		if apiServerChurn(u) != want {
			t.Errorf("apiServerChurn(%q) = %v, want %v", u, !want, want)
		}
	}
}

func TestOwnRequest(t *testing.T) {
	own := map[string]bool{"csr-w5qnv": true}
	for u, want := range map[string]bool{
		"added: certificatesigningrequests.certificates.k8s.io /csr-w5qnv":                    true,
		"added: certificatesigningrequests.certificates.k8s.io /csr-other":                    false,
		"changed: certificatesigningrequests.certificates.k8s.io /csr-w5qnv at .status":       false,
		"changed: endpointslices.discovery.k8s.io default/kubernetes at .metadata.generation": false,
	} {
		if ownRequest(u, own) != want {
			t.Errorf("ownRequest(%q) = %v, want %v", u, !want, want)
		}
	}
	if ownRequest("added: certificatesigningrequests.certificates.k8s.io /csr-w5qnv", nil) {
		t.Error("a run that named no request of its own forgives a new one")
	}
}

func TestEndpointStamps(t *testing.T) {
	for u, want := range map[string]bool{
		"changed: endpointslices.discovery.k8s.io default/kubernetes at .metadata.generation":                               true,
		"changed: endpoints kube-system/kube-dns at .metadata.annotations.endpoints.kubernetes.io/last-change-trigger-time": true,
		"changed: endpoints kube-system/kube-dns at .subsets":                                                               false,
		"changed: endpointslices.discovery.k8s.io kube-system/kube-dns-tx5z7 at .endpoints[0].addresses[0]":                 false,
		"changed: pods kube-system/kube-apiserver-cp-1 at .metadata.uid":                                                    false,
	} {
		if endpointStamps(u) != want {
			t.Errorf("endpointStamps(%q) = %v, want %v", u, !want, want)
		}
	}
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

// matrixChurn is what the apply matrix leaves on a stand whose
// configuration it gave back: its certificate names went and came, so
// Talos issued the control plane's certificates again and made its static
// pods again, with new config and secrets versions. Nothing else.
func matrixChurn(u string) bool {
	if u == "changed: endpointslices.discovery.k8s.io default/kubernetes at .metadata.generation" {
		return true
	}
	rest, ok := strings.CutPrefix(u, "changed: pods kube-system/")
	if !ok {
		return false
	}
	name, at, ok := strings.Cut(rest, " at ")
	if !ok || strings.ContainsAny(name, " /") {
		return false
	}
	static := false
	for _, p := range []string{"kube-apiserver-", "kube-controller-manager-", "kube-scheduler-"} {
		static = static || strings.HasPrefix(name, p)
	}
	if !static {
		return false
	}
	for _, f := range strings.Split(at, ", ") {
		switch f {
		case ".metadata.annotations.kubernetes.io/config.hash", ".metadata.annotations.kubernetes.io/config.mirror",
			".metadata.annotations.kubernetes.io/config.seen", ".metadata.annotations.talos.dev/config-version",
			".metadata.annotations.talos.dev/secrets-version", ".metadata.uid", ".metadata.creationTimestamp":
		default:
			return false
		}
	}
	return true
}

func TestMatrixChurn(t *testing.T) {
	versions := " at .metadata.annotations.kubernetes.io/config.hash, .metadata.annotations.kubernetes.io/config.mirror, .metadata.annotations.kubernetes.io/config.seen, .metadata.annotations.talos.dev/config-version, .metadata.annotations.talos.dev/secrets-version, .metadata.creationTimestamp, .metadata.uid"
	for u, want := range map[string]bool{
		"changed: pods kube-system/kube-apiserver-minosd-hc-controlplane-1" + versions:          true,
		"changed: pods kube-system/kube-controller-manager-minosd-hc-controlplane-1" + versions: true,
		"changed: pods kube-system/kube-scheduler-minosd-hc-controlplane-1" + versions:          true,
		"changed: endpointslices.discovery.k8s.io default/kubernetes at .metadata.generation":   true,
		"changed: pods kube-system/coredns-abc" + versions:                                      false,
		"changed: pods kube-system/kube-apiserver-cp-1 at .spec.containers[0].command":          false,
		"added: pods kube-system/kube-apiserver-cp-2":                                           false,
	} {
		if got := matrixChurn(u); got != want {
			t.Errorf("matrixChurn(%q) = %v, want %v", u, got, want)
		}
	}
}
