package intent

import (
	"fmt"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config"
)

// counted is Talos's redaction and how many times a document was loaded
// for it.
func counted(loads *int) Redaction {
	return func(cfg config.Provider, replacement string) config.Provider {
		*loads++
		return TalosRedaction(cfg, replacement)
	}
}

// Both forms refuse a document that nests deeper, or has a map of more
// keys, than any configuration of Talos, before anything reads it: the
// work of the YAML readers and of the checks grows with the square of
// either. A text at the bound is judged as ever.
func TestADocumentPastTheBoundsIsRefusedUnread(t *testing.T) {
	// In a list, where the count of paths bounds nothing.
	plugin := "cluster:\n  apiServer:\n    admissionControl:\n      - name: PodSecurity\n        configuration: %s\n"
	keys := func(n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "k%d: 1, ", i)
		}
		return fmt.Sprintf(plugin, "{"+b.String()+"}")
	}
	// The configuration of a plugin stands five deep.
	deep := func(n int) string {
		return fmt.Sprintf(plugin, strings.Repeat("{a: ", n-5)+"1"+strings.Repeat("}", n-5))
	}
	for _, tc := range []struct {
		name, text string
		line       int32
	}{
		{"keys at the bound", keys(maxKeys), 0},
		{"a key more", keys(maxKeys + 1), 5},
		{"depth at the bound", deep(maxDepth), 0},
		{"a level more", deep(maxDepth + 1), 5},
		{"in the second document", "machine:\n  sysctls:\n    a.b: \"1\"\n---\n" + keys(maxKeys+1), 9},
		{"two such documents", keys(maxKeys+1) + "---\n" + keys(maxKeys+1), 5},
	} {
		loads := 0
		_, refused := CheckDetailedWith(tc.text, counted(&loads))
		_, why := CheckSettings(tc.text, TalosRedaction)
		if tc.line == 0 {
			if len(refused) > 0 || why != "" {
				t.Errorf("%s: patches %+v, settings %q; want both taken", tc.name, refused, why)
			}
			continue
		}
		if len(refused) != 1 || refused[0].Part.Reason != ReasonLimit || refused[0].Part.Line != tc.line {
			t.Errorf("%s: patches %+v; want limit at line %d", tc.name, refused, tc.line)
		}
		if tc.name != "in the second document" && loads != 0 {
			t.Errorf("%s: loaded %d times before it was refused", tc.name, loads)
		}
		if why != SettingsUnreadable {
			t.Errorf("%s: settings %q; want %q", tc.name, why, SettingsUnreadable)
		}
	}
}

// Settings are held to the bounds before they are compiled: what the text
// would else be refused for is not reached.
func TestSettingsPastTheBoundsAreRefusedBeforeTheirPaths(t *testing.T) {
	identity := "cluster:\n  clusterName: a\n"
	if _, why := CheckSettings(identity, TalosRedaction); why != SettingsIdentity {
		t.Fatalf("the identity alone: %q", why)
	}
	text := identity + "  apiServer:\n    admissionControl:\n      - name: a\n        configuration: " +
		strings.Repeat("{a: ", maxDepth) + "1" + strings.Repeat("}", maxDepth) + "\n"
	if _, why := CheckSettings(text, TalosRedaction); why != SettingsUnreadable {
		t.Errorf("past a bound: %q; want %q", why, SettingsUnreadable)
	}
}

// The loads that tell empty values apart are bounded by the size of the
// document: many empty fields beside one long list are over the limit
// after a few loads, and a document of an ordinary size has them all.
func TestALargeDocumentIsLoadedOnlyAFewTimes(t *testing.T) {
	text := func(elements int) string {
		return "machine:\n  install:\n    wipe: ~\n    legacyBIOSSupport: ~\n    disk: ''\n  features:\n    rbac: ~\n    stableHostname: ~\n" +
			"    apidCheckExtKeyUsage: ~\n    diskQuotaSupport: ~\ncluster:\n  proxy:\n    disabled: ~\n  discovery:\n    enabled: ~\n" +
			"  allowSchedulingOnControlPlanes: ~\n  apiServer:\n    disablePodSecurityPolicy: ~\n    admissionControl:\n" +
			"      - name: a\n        configuration: {a: [" + strings.Repeat("1,", elements) + "]}\n"
	}
	if _, refused := CheckDetailed(text(1)); len(refused) > 0 {
		t.Fatalf("a small text: %+v", refused)
	}
	// Just under a load's nodes: every empty field is still told apart.
	if _, refused := CheckDetailed(text(9_800)); len(refused) > 0 {
		t.Errorf("a long text: %+v", refused)
	}
	_, refused := CheckDetailed(text(100_000))
	if len(refused) != 1 || refused[0].Part.Reason != ReasonLimit {
		t.Errorf("a large text: %+v; want limit", refused)
	}
}
