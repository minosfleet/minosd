package describe

import "testing"

// A YAML timestamp written unquoted in a field Talos keeps untyped (a
// runtime spec override) makes the Talos library panic while it patches
// ("cannot deep copy time.Time"): applying the steps is an error, not a
// panic.
func TestATimestampInAnUntypedFieldIsAnErrorNotAPanic(t *testing.T) {
	base := []byte("version: v1alpha1\nmachine:\n  type: worker\n")
	steps := []Step{
		{Name: "001-a.yaml", Patch: []byte("machine:\n  baseRuntimeSpecOverrides:\n    annotations:\n      since: 2024-01-01\n")},
		{Name: "002-b.yaml", Patch: []byte("machine:\n  sysctls:\n    vm.d: \"1\"\n")},
	}
	if _, err := ApplySteps(base, steps); err == nil {
		t.Error("the steps applied, want an error")
	}
}
