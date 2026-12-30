package attach

// The plants of the end-to-end stand test (MINOSD_E2E_PLANT, see
// stande2e_test.go). They live outside the stand build so that the
// reading of the setting is tested with the package's ordinary tests.

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

const (
	e2ePlantView   = "view"
	e2ePlantMirror = "mirror"
	e2ePlantLog    = "log"
	e2ePlantKeys   = "keys"
	e2ePlantWipe   = "wipe"
	e2ePlantSkew   = "skew"
	e2ePlantBudget = "budget"
	e2ePlantStale  = "stale"
	e2ePlantNoop   = "noop"
	e2ePlantReady  = "ready"
	// hand skips the apply that overwrites a change made by hand
	// (standwhole_test.go): the walk's checks must catch it.
	e2ePlantHand = "hand"
	// The plants of the owner's own upgrade (standownerup_test.go), each
	// caught by the check it names there.
	e2ePlantOwnerView   = "owner-view"
	e2ePlantOwnerLink   = "owner-link"
	e2ePlantOwnerApply  = "owner-apply"
	e2ePlantOwnerKube   = "owner-kube"
	e2ePlantOwnerReason = "owner-reason"
	e2ePlantOwnerTry    = "owner-try"
	e2ePlantOwnerConfig = "owner-config"
	e2ePlantOwnerHealth = "owner-health"
	// The two changes over the owner's upgrade that need a cause and have
	// none: a document in a machine's configuration, a label on an
	// owner's object, both put into what is read just after the upgrade.
	e2ePlantOwnerUpConfig = "owner-upgrade-config"
	e2ePlantOwnerUpObject = "owner-upgrade-object"
)

// e2eOwnerPlants are the plants of the owner's own upgrade.
var e2eOwnerPlants = []string{e2ePlantOwnerView, e2ePlantOwnerLink, e2ePlantOwnerApply, e2ePlantOwnerKube, e2ePlantOwnerReason,
	e2ePlantOwnerTry, e2ePlantOwnerConfig, e2ePlantOwnerHealth, e2ePlantOwnerUpConfig, e2ePlantOwnerUpObject}

// e2eScenarioPlants are the plants of the scenario suite and of the owner's
// own upgrade. Each is caught by its own watcher or check, so they may be
// given together.
var e2eScenarioPlants = append([]string{e2ePlantSkew, e2ePlantBudget, e2ePlantStale, e2ePlantNoop, e2ePlantReady, e2ePlantHand}, e2eOwnerPlants...)

// e2ePlants reads MINOSD_E2E_PLANT: no plant, one plant, or several of
// the scenario suite's, separated by commas.
func e2ePlants(v string) ([]string, error) {
	all := append([]string{e2ePlantView, e2ePlantMirror, e2ePlantLog, e2ePlantKeys, e2ePlantWipe, e2ePlantSkew, e2ePlantBudget, e2ePlantStale, e2ePlantNoop, e2ePlantReady, e2ePlantHand}, e2eOwnerPlants...)
	var out []string
	for _, p := range strings.Split(v, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if !slices.Contains(all, p) {
			return nil, fmt.Errorf("%q is not one of %s", p, strings.Join(all, ", "))
		}
		if slices.Contains(out, p) {
			return nil, fmt.Errorf("%q is given twice", p)
		}
		out = append(out, p)
	}
	if len(out) > 1 {
		for _, p := range out {
			if !slices.Contains(e2eScenarioPlants, p) {
				return nil, fmt.Errorf("%q comes alone: only %s may be given together", p, strings.Join(e2eScenarioPlants, ", "))
			}
		}
	}
	return out, nil
}

func TestE2EPlants(t *testing.T) {
	for v, want := range map[string]string{
		"":                       "[]",
		"view":                   "[view]",
		"wipe":                   "[wipe]",
		"skew,budget":            "[skew budget]",
		" stale , noop,budget ":  "[stale noop budget]",
		"skew,budget,stale,noop": "[skew budget stale noop]",
		"view,budget":            "error",
		"budget,keys":            "error",
		"budget,budget":          "error",
		"nothing":                "error",
		"skew,":                  "[skew]",
		"stale,ready":            "[stale ready]",
		"noop,hand":              "[noop hand]",
		"hand,view":              "error",
		"owner-view,owner-try":   "[owner-view owner-try]",
		"owner-health,view":      "error",
	} {
		got, err := e2ePlants(v)
		s := fmt.Sprint(got)
		if err != nil {
			s = "error"
		}
		if s != want {
			t.Errorf("e2ePlants(%q) = %s (%v), want %s", v, s, err, want)
		}
	}
}
