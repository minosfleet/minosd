package describe

import "testing"

func TestPlanVersions(t *testing.T) {
	for _, c := range []struct {
		name     string
		declared string
		allow    bool
		seen     Seen
		want     Verdict
		runs     string
	}{
		{"as it runs", "v1.37.3", false, Seen{Versions: []string{"v1.37.3"}}, Same, "v1.37.3"},
		{"newer is an upgrade", "v1.38.1", false, Seen{Versions: []string{"v1.37.3"}}, Upgrade, "v1.37.3"},
		{"mid-upgrade, judged by the newest", "v1.37.3", false, Seen{Versions: []string{"v1.37.3", "v1.38.0"}}, Older, "v1.38.0"},
		{"a stale file is refused", "v1.37.1", false, Seen{Versions: []string{"v1.37.3"}}, Older, "v1.37.3"},
		{"older, allowed", "v1.37.1", true, Seen{Versions: []string{"v1.37.3"}}, OlderAllowed, "v1.37.3"},
		{"a cluster that went back is judged by its last upgrade", "v1.37.1", false, Seen{Versions: []string{"v1.37.1"}, Upgraded: "v1.37.3"}, Older, "v1.37.3"},
		{"no version read", "v1.37.3", false, Seen{}, Unknown, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := &Description{Versions: Versions{Talos: "v1.14.7", Kubernetes: c.declared, AllowDowngrade: c.allow}}
			got := PlanVersions(d, Seen{Versions: []string{"v1.14.7"}}, c.seen)
			if got[0].Verdict != Same || got[1].Verdict != c.want || got[1].Runs != c.runs {
				t.Errorf("%+v, want kubernetes %s from %s", got, c.want, c.runs)
			}
		})
	}
}
