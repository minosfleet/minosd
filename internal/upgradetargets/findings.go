package upgradetargets

import (
	"regexp"
	"slices"

	"github.com/minosfleet/minosd/internal/api/server"
)

// MaxAccepted is how many findings a request accepts; the agent holds the
// same bound.
const MaxAccepted = 64

// findingName is the form of a finding's name: its kind, its component
// (none for an API) and its value, of printable characters without a space.
var findingName = regexp.MustCompile(`^(flag|featureGate|admissionPlugin|api)/[!-.0-~]*/[!-~]+$`)

// FindingName says whether s is of the form of a finding's name.
func FindingName(s string) bool { return len(s) <= 256 && findingName.MatchString(s) }

// The details of the rules of what a request of kind kubernetes accepts.
const (
	KubernetesOnlyDetail = "acceptedFindings and bootstrapManifests leave are options of kind kubernetes: leave them out for kind talos"
	NotAFindingDetail    = "acceptedFindings names what a check of the upgrade found, each once, by its name (flag/kube-apiserver/cloud-provider)"
)

// AcceptedRule is the rule broken by what a request accepts and by its
// leaving the bootstrap manifests, with its detail; "" for none.
func AcceptedRule(kind server.UpgradeKind, accepted []string, leave bool) (rule server.UpgradeCreateRule, detail string) {
	if kind != server.UpgradeKindKubernetes && (len(accepted) > 0 || leave) {
		return server.UpgradeRuleKubernetesOnly, KubernetesOnlyDetail
	}
	for i, n := range accepted {
		if len(accepted) > MaxAccepted || !FindingName(n) || slices.Contains(accepted[:i], n) {
			return server.UpgradeRuleNotAFinding, NotAFindingDetail
		}
	}
	return "", ""
}
