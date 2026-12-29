package intent

import (
	"fmt"
	"slices"
	"testing"

	"go.yaml.in/yaml/v4"
)

// openEveryLine lets the documents of every line be written for the test, so
// that Talos's own redaction of the kinds of a line not supported yet is
// still held to the tables.
func openEveryLine(t *testing.T) {
	t.Helper()
	was := lineOpen
	lineOpen = func(string) bool { return true }
	t.Cleanup(func() { lineOpen = was })
}

// redactedOnlyWith names, per kind, the top-level switch without which
// Talos does not redact the kind at all: an inline data volume is redacted
// (its file paths renamed, its contents replaced) only when it is marked
// secret.
var redactedOnlyWith = map[string]string{"InlineDataVolumeConfig": "secret"}

// The kinds Talos v1.15.0 registers and v1.14.7 does not, counted by hand
// from the registrations of the two machineries.
var kindsOf115 = []string{
	"CPUPartitionConfig", "CPUScalingConfig", "ContentLibraryConfig",
	"DiskSMARTConfig", "EtcdCAConfig", "EtcdMemberConfig",
	"InlineDataVolumeConfig", "KubeAuthenticationWebhookConfig",
	"MacVLANConfig", "NetworkLinkIngressConfig", "SeccompProfileConfig",
	"StaticEndpointsConfig", "StoragePoolConfig", "VXLANConfig",
	"VirtualMachineConfig", "VirtualMachineProfileConfig",
	"WorkloadResourceConfig",
}

// A document of a kind only Talos 1.15 knows is refused whole while 1.15 is
// not a supported line, filled as the redaction walk fills it (its secrets
// included), and the refusal names no field of it.
func TestAKindOfALineNotSupportedIsRefusedWhole(t *testing.T) {
	registered := registeredKinds(t)
	for _, kind := range kindsOf115 {
		if !slices.Contains(registered, kind) {
			t.Errorf("%s: the machinery does not register it", kind)
			continue
		}
		filled, _, ok := machineryRedacted(kind)
		if !ok {
			filled = map[string]any{}
		}
		doc := map[string]any{}
		for k, v := range filled {
			doc[k] = v
		}
		doc["apiVersion"], doc["kind"] = "v1alpha1", kind
		if _, named := filled["name"]; named {
			doc["name"] = "walk"
		}
		text, err := yaml.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		_, refused := CheckDetailed(string(text))
		var got []string
		for _, r := range refused {
			got = append(got, fmt.Sprintf("%s %s", str(r.Part.Path), r.Part.Reason))
		}
		if !slices.Equal(got, []string{" notConfigDocument"}) {
			t.Errorf("%s: refused %q, want it refused whole\n%s", kind, got, text)
		}
	}
	for _, kind := range []string{"BondConfig", "KubeletConfig"} {
		if !supportedKind(kind) {
			t.Errorf("%s: a kind of a supported line is refused", kind)
		}
	}
}
