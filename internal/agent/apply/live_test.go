package apply

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/types/v1alpha1"

	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/intent"
)

// The lists were read against one version of the Talos machinery. Another
// version in go.mod turns this red until someone has read Talos 1.13's
// CanApplyImmediate and the apply path of 1.14 again, in the new versions,
// and changed livelist.ReviewedMachinery (and Reviewed113Source) with the
// lists.
func TestTheListsWereReadForThePinnedMachinery(t *testing.T) {
	b, err := os.ReadFile("../../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	const mod = "github.com/siderolabs/talos/pkg/machinery "
	found := ""
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), mod); ok {
			found = strings.Fields(v)[0]
		}
	}
	if found != livelist.ReviewedMachinery {
		t.Errorf("go.mod pins the Talos machinery %q; the live lists were read for %s: read them again (live.go) before moving the pin", found, livelist.ReviewedMachinery)
	}
	if livelist.Reviewed113Source != "v1.13.12" {
		t.Errorf("the 1.13 list names its source as %s; the list in live.go was read from v1.13.12", livelist.Reviewed113Source)
	}
}

// fieldOf follows YAML names through a Go type; ok is false at the first
// name no field carries.
func fieldOf(t reflect.Type, path []string) bool {
	for _, name := range path {
		for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice {
			t = t.Elem()
		}
		if t.Kind() != reflect.Struct {
			return false
		}
		found := false
		for i := range t.NumField() {
			f := t.Field(i)
			tag := strings.Split(f.Tag.Get("yaml"), ",")[0]
			if tag == name {
				t, found = f.Type, true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// Every field of the lists is a field of the pinned machinery, and every
// document kind one that both lines know (or the line that lists it).
func TestEveryListedFieldExists(t *testing.T) {
	for line, l := range lines {
		for _, x := range append(append([]field(nil), l.allow...), l.refuse...) {
			var typ reflect.Type
			if x.kind == legacy {
				typ = reflect.TypeFor[v1alpha1.Config]()
			} else {
				if known, decided := intent.KnownTo(x.kind, tags[line]); !known || !decided {
					t.Errorf("%s lists the document kind %s, which Talos %s does not know", line, x.kind, line)
					continue
				}
				p, err := configloader.NewFromBytes([]byte("apiVersion: v1alpha1\nkind: "+x.kind+"\n"), configloader.WithNoValidation())
				if err != nil || len(p.Documents()) != 1 {
					t.Errorf("%s: the machinery cannot make a document %s", line, x.kind)
					continue
				}
				typ = reflect.TypeOf(p.Documents()[0])
			}
			if !fieldOf(typ, x.path) {
				t.Errorf("%s lists %s %s, which is no field of the machinery", line, x.kind, strings.Join(x.path, "."))
			}
		}
	}
}

// What each line allows, field by field.
func TestWhatEachLineAllows(t *testing.T) {
	for _, c := range []struct {
		line, kind, path string
		want             bool
	}{
		{"1.13", legacy, "machine.nodeLabels.a", true},
		{"1.13", legacy, "machine.nodeAnnotations.a", true},
		{"1.13", legacy, "machine.nodeTaints.a", true},
		{"1.13", legacy, "machine.registries.mirrors.x", true},
		{"1.13", legacy, "machine.pods", false},
		{"1.13", legacy, "machine.registries.config.r.tls.ca", false},
		{"1.13", legacy, "machine.registries.config.r.auth.username", false},
		{"1.13", legacy, "machine.logging.destinations", false},
		{"1.13", legacy, "machine.kubelet.credentialProviderConfig", false},
		{"1.13", legacy, "machine.kubelet.extraConfig.maxPods", false},
		{"1.14", legacy, "machine.pods", false},
		{"1.14", legacy, "machine.registries.config.r.auth.username", false},
		{"1.14", legacy, "machine.logging.destinations", false},
		{"1.13", legacy, "machine.kubelet.extraArgs.v", true},
		{"1.13", legacy, "machine.network.interfaces.[0].dhcp", true},
		{"1.13", legacy, "cluster.apiServer.extraArgs.v", true},
		{"1.13", legacy, "cluster.controllerManager.extraArgs.v", true},
		{"1.13", legacy, "cluster.scheduler.extraArgs.v", true},
		{"1.13", legacy, "cluster.apiServer.certSANs", false},
		{"1.13", legacy, "cluster.apiServer.image", false},
		{"1.13", legacy, "cluster.discovery.enabled", false},
		{"1.13", legacy, "cluster.adminKubeconfig.certLifetime", false},
		{"1.13", legacy, "cluster.proxy.disabled", false},
		{"1.13", legacy, "cluster.coreDNS.disabled", false},
		{"1.13", legacy, "cluster.inlineManifests", false},
		{"1.13", legacy, "cluster.somethingTalosAddsLater", false},
		{"1.13", legacy, "cluster", false},
		{"1.13", legacy, "debug", true},
		{"1.13", legacy, "machine.features.kubePrism.port", true},
		{"1.13", legacy, "machine.features.rbac", false},
		{"1.13", legacy, "machine.features.kubernetesTalosAPIAccess.allowedRoles", false},
		{"1.13", legacy, "machine.ca.crt", false},
		{"1.13", legacy, "machine.acceptedCAs", false},
		{"1.13", legacy, "machine.install.image", false},
		{"1.13", legacy, "machine.token", false},
		{"1.13", legacy, "machine.env.A", false},
		{"1.13", legacy, "machine.files", false},
		{"1.13", legacy, "machine.type", false},
		{"1.13", legacy, "version", false},
		{"1.13", legacy, "cluster.etcd.extraArgs.a", false},
		{"1.13", legacy, "cluster.network.podSubnets", false},
		{"1.13", legacy, "cluster.controlPlane.endpoint", false},
		{"1.13", legacy, "cluster.clusterName", false},
		{"1.13", legacy, "cluster.ca.crt", false},
		{"1.13", legacy, "cluster.aggregatorCA.crt", false},
		{"1.13", legacy, "cluster.serviceAccount.key", false},
		{"1.13", legacy, "cluster.token", false},
		{"1.13", legacy, "cluster.secretboxEncryptionSecret", false},
		{"1.13", legacy, "cluster.aescbcEncryptionSecret", false},
		{"1.13", legacy, "cluster.id", false},
		{"1.13", legacy, "cluster.secret", false},
		{"1.13", legacy, "cluster.acceptedCAs", false},
		{"1.13", legacy, "cluster.extraManifestHeaders.Authorization", false},
		{"1.13", "KubeNodeConfig", "labels.a", false},
		{"1.13", "TimeSyncConfig", "enabled", false},
		{"1.14", "KubeNodeConfig", "labels.a", true},
		{"1.14", "KubeNodeConfig", "annotations.a", true},
		{"1.14", "KubeNodeConfig", "taints.a", true},
		{"1.14", "KubeNodeConfig", "nodeIP.validSubnets", false},
		{"1.14", "KubeNodeConfig", "apiVersion", false},
		{"1.14", "KubeletConfig", "extraArgs.v", false},
		{"1.14", legacy, "machine.env.A", false},
		{"1.14", legacy, "machine.files", false},
		{"1.14", legacy, "machine.nodeLabels.a", true},
		{"1.14", legacy, "cluster.etcd.extraArgs.a", false},
	} {
		l := lines[c.line]
		if got := l.allows(c.kind, strings.Split(c.path, ".")); got != c.want {
			t.Errorf("%s: %s %s allowed: %v, want %v", c.line, c.kind, c.path, got, c.want)
		}
	}
	for _, tag := range []string{"v1.12.9", "v1.15.0", "v2.13.0", "1.14.5", ""} {
		if _, ok := liveFor(tag); ok {
			t.Errorf("%q has a list", tag)
		}
	}
}
