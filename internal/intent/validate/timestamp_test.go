package validate

import (
	"strings"
	"testing"
)

// A YAML timestamp written unquoted in a field Talos keeps untyped (a
// runtime spec override) makes the Talos library panic while it patches
// ("cannot deep copy time.Time"): the check says the text cannot be
// applied, as an error, and does not panic.
func TestATimestampInAnUntypedFieldIsAnErrorNotAPanic(t *testing.T) {
	text := `machine:
  baseRuntimeSpecOverrides:
    annotations:
      since: 2024-01-01
---
apiVersion: v1alpha1
kind: KmsgLogConfig
name: remote
url: tcp://192.0.2.1:5000/
`
	ps := problems(t, text, "1.14")
	var said bool
	for _, p := range errorsOf(ps) {
		said = said || strings.Contains(p.Message, "could not apply")
	}
	if !said {
		t.Errorf("want an error that the text could not be applied:%s", show(ps))
	}
}
