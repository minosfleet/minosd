package upgradetargets

import "github.com/minosfleet/minosd/internal/api/server"

// The first Talos line on which the agent is a container Talos runs, on
// every control plane. An agent in a Kubernetes Deployment, the form of the
// lines before it, is never taken there by minosd: the owner detaches the
// cluster, upgrades Talos with talosctl, and attaches it again. The agent's
// upgrade engine holds the same line by itself (internal/agent/upgrade).
const (
	containerMajor = 1
	containerMinor = 15
)

// onContainerLine says whether a Talos version is of the container line or
// a later one; ok is false for a text that is not a version.
func onContainerLine(v string) (on, ok bool) {
	p, ok := parse(v)
	if !ok {
		return false, false
	}
	return p.major > containerMajor || (p.major == containerMajor && p.minor >= containerMinor), true
}

// FormMoves says that a Talos upgrade to target would take a cluster whose
// agent runs in a Kubernetes Deployment to a line where minosd does not keep
// that form. A text that is not a version moves too: what cannot be told is
// refused.
func FormMoves(target string) bool {
	on, ok := onContainerLine(target)
	return on || !ok
}

// FormMoveRule is the rule a request of kind talos to target breaks on a
// cluster whose agent is not known to be a container Talos runs:
// containerForm is true only when the cluster's live bindings are of that
// form. "" for none.
func FormMoveRule(kind server.UpgradeKind, target string, containerForm bool) server.UpgradeCreateRule {
	if kind == server.UpgradeKindTalos && !containerForm && FormMoves(target) {
		return server.UpgradeRuleAgentFormMove
	}
	return ""
}

// FormMoveDetail says FormMoveRule in the words of a refusal. This release of
// minosctl does not attach a cluster on Talos 1.15, and the words say so.
const FormMoveDetail = "the cluster's agent runs in a Kubernetes Deployment, and minosd takes no cluster of that form to Talos 1.15 or later. " +
	"Detach the cluster with minosctl detach, upgrade Talos with talosctl, then attach it again with a minosctl that attaches on Talos 1.15; " +
	"this release does not"

// FormMoveNoAgentDetail is FormMoveDetail for a cluster with no live
// binding: no agent is attached, so its form is not known and is not said.
const FormMoveNoAgentDetail = "no agent of the cluster is attached, so the hub cannot tell its form, and minosd takes a cluster to Talos 1.15 or later " +
	"only when its agent is one Talos runs. Upgrade Talos with talosctl, then attach the cluster with a minosctl that attaches on Talos 1.15; " +
	"this release does not"

// RunsContainerLine says that the cluster of an agent in a Kubernetes
// Deployment already runs the container line on some machine, upgraded
// outside minosd: versions are its machines' Talos versions. A version that
// cannot be read says nothing. False for an agent that is a container Talos
// runs (containerForm).
func RunsContainerLine(versions []string, containerForm bool) bool {
	if containerForm {
		return false
	}
	for _, v := range versions {
		if on, ok := onContainerLine(v); ok && on {
			return true
		}
	}
	return false
}
