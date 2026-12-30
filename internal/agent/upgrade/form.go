package upgrade

import "golang.org/x/mod/semver"

// containerLine is the first Talos line on which the agent is a container
// Talos runs on every control plane. An agent in a Kubernetes Deployment
// never takes its cluster there: the owner detaches the cluster, upgrades
// Talos with talosctl, and attaches it again. The hub refuses such a
// request too (internal/upgradetargets); the engine does not count on it.
const containerLine = "v1.15"

// formMoves says that req is a Talos upgrade to containerLine or later and
// that this agent is not a container Talos runs. A version is read by its
// line, a pre-release as its release. A version semver cannot read (a
// pre-release with a leading zero, which Request.valid lets through) is
// taken as a move: the gate cannot tell its line, and refuses it.
func (e *Engine) formMoves(req Request) bool {
	if req.Kind != KindTalos || e.cfg.ContainerForm {
		return false
	}
	return !semver.IsValid(req.ToVersion) || semver.Compare(semver.MajorMinor(req.ToVersion), containerLine) >= 0
}
