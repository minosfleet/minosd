package intent

import (
	"fmt"
	"strings"
	"testing"
)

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
	} {
		_, refused := CheckDetailed(tc.text)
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
		if why != SettingsUnreadable {
			t.Errorf("%s: settings %q; want %q", tc.name, why, SettingsUnreadable)
		}
	}
}
