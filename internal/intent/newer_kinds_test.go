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

// A field only Talos 1.15 has, in a kind 1.13 and 1.14 have, is refused as
// the loader of those lines refuses it: the document is not one of theirs.
// The same documents without the field are taken.
func TestAFieldOfALineNotSupportedIsRefused(t *testing.T) {
	for name, tc := range map[string]struct{ with, without string }{
		"KmsgLogConfig extraTags": {
			"apiVersion: v1alpha1\nkind: KmsgLogConfig\nname: remote\nurl: tcp://192.0.2.1:5000/\nextraTags:\n  site: one\n",
			"apiVersion: v1alpha1\nkind: KmsgLogConfig\nname: remote\nurl: tcp://192.0.2.1:5000/\n",
		},
		"machine.features.trustdCheckExtKeyUsage": {
			"machine:\n  features:\n    trustdCheckExtKeyUsage: true\n    rbac: true\n",
			"machine:\n  features:\n    rbac: true\n",
		},
		"KubePrismConfig readinessCheck": {
			"apiVersion: v1alpha1\nkind: KubePrismConfig\nport: 7445\nreadinessCheck: true\n",
			"apiVersion: v1alpha1\nkind: KubePrismConfig\nport: 7445\n",
		},
	} {
		_, refused := CheckDetailed(tc.with)
		var got []string
		for _, r := range refused {
			got = append(got, fmt.Sprintf("%s %s", str(r.Part.Path), r.Part.Reason))
		}
		if !slices.Equal(got, []string{" notConfigDocument"}) {
			t.Errorf("%s: refused %q, want the document refused", name, got)
		}
		if _, refused := CheckDetailed(tc.without); len(refused) != 0 {
			t.Errorf("%s: without the field, refused %v", name, refused)
		}
	}
}
