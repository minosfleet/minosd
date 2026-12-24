package intentview

import (
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/describe"
)

func TestRequestedUpgrades(t *testing.T) {
	v := describe.Versions{Talos: "v1.14.7", Kubernetes: "v1.36.3"}
	one := "v1.35.1"
	for name, c := range map[string]struct {
		o    *server.ClusterObserved
		want []string
	}{
		"no report":                         {nil, nil},
		"what is asked for runs":            {&server.ClusterObserved{TalosVersions: []string{"v1.14.7"}, KubernetesVersions: &[]string{"v1.36.3"}}, nil},
		"newer runs":                        {&server.ClusterObserved{TalosVersions: []string{"v1.14.8"}, KubernetesVersions: &[]string{"v1.37.0"}}, nil},
		"one machine is behind":             {&server.ClusterObserved{TalosVersions: []string{"v1.14.7", "v1.13.12"}, KubernetesVersions: &[]string{"v1.36.3"}}, []string{"talos v1.13.12 v1.14.7"}},
		"an agent that reports one version": {&server.ClusterObserved{TalosVersions: []string{"v1.14.7"}, KubernetesVersion: &one}, []string{"kubernetes v1.35.1 v1.36.3"}},
		"a version that is not one":         {&server.ClusterObserved{TalosVersions: []string{"unknown"}}, nil},
	} {
		var got []string
		for _, u := range RequestedUpgrades(v, c.o, "cluster.yaml", time.Time{}) {
			got = append(got, string(u.Kind)+" "+u.FromVersion+" "+u.ToVersion)
		}
		if len(got) != len(c.want) || (len(got) == 1 && got[0] != c.want[0]) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}
