package intentview

import (
	"slices"
	"time"

	"golang.org/x/mod/semver"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/describe"
)

// RequestedUpgrades are the upgrades a description of versions v asks for:
// each kind whose version there is newer than one the cluster runs, as its
// agent last reported. A description starts no upgrade, so each waits for a
// person. None without a report.
func RequestedUpgrades(v describe.Versions, o *server.ClusterObserved, file string, savedAt time.Time) []server.RequestedUpgrade {
	if o == nil {
		return nil
	}
	var kubernetes []string
	switch {
	case o.KubernetesVersions != nil && len(*o.KubernetesVersions) > 0:
		kubernetes = *o.KubernetesVersions
	case o.KubernetesVersion != nil:
		// An agent that does not list them reports the API server's alone.
		kubernetes = []string{*o.KubernetesVersion}
	}
	var out []server.RequestedUpgrade
	for _, k := range []struct {
		kind     server.UpgradeKind
		declared string
		runs     []string
	}{
		{server.UpgradeKindTalos, v.Talos, o.TalosVersions},
		{server.UpgradeKindKubernetes, v.Kubernetes, kubernetes},
	} {
		runs := slices.DeleteFunc(slices.Clone(k.runs), func(r string) bool { return !semver.IsValid(r) })
		if !semver.IsValid(k.declared) || len(runs) == 0 {
			continue
		}
		if from := slices.MinFunc(runs, semver.Compare); semver.Compare(from, k.declared) < 0 {
			out = append(out, server.RequestedUpgrade{Kind: k.kind, FromVersion: from, ToVersion: k.declared, File: file, SavedAt: savedAt})
		}
	}
	return out
}
