package intent

import "testing"

func TestShownDigest(t *testing.T) {
	a := []Shown{{"v1alpha1", "machine.sysctls.a", "differs", ""}, {"TimeSyncConfig", "", "absent", ""}}
	b := []Shown{{"TimeSyncConfig", "", "absent", ""}, {"v1alpha1", "machine.sysctls.a", "differs", ""}, {"v1alpha1", "machine.sysctls.a", "differs", ""}}
	if ShownDigest(a) != ShownDigest(b) {
		t.Error("the order or a repeat changes the digest")
	}
	for _, other := range [][]Shown{
		{{"v1alpha1", "machine.sysctls.a", "absent", ""}, {"TimeSyncConfig", "", "absent", ""}},
		{{"v1alpha1", "machine.sysctls.a", "differs", ""}},
		{{"v1alpha1", "machine.sysctls.a", "differs", ""}, {"TimeSyncConfig", "", "absent", ""}, {"v1alpha1", "machine.sysctls.b", "extra", ""}},
		{{"v1alpha1", "machine.sysctls", "a\x00differs", ""}, {"TimeSyncConfig", "", "absent", ""}},
		{{"v1alpha1", "machine.sysctls.a", "differs", "pool-a"}, {"TimeSyncConfig", "", "absent", ""}},
	} {
		if ShownDigest(other) == ShownDigest(a) {
			t.Errorf("%q has the digest of %q", other, a)
		}
	}
	if ShownDigest(nil) == ShownDigest(a) {
		t.Error("no difference has the digest of some")
	}
}
