package describe

import (
	"slices"

	"golang.org/x/mod/semver"
)

// Verdict says how a declared version stands against the cluster.
type Verdict string

const (
	// Same: every machine of the cluster runs the declared version.
	Same Verdict = "same"
	// Upgrade: the declared version is newer than the cluster runs, or than
	// some machines run while others are on it: an upgrade half done.
	Upgrade Verdict = "upgrade"
	// Older: the declared version is older than the cluster runs, and the
	// description does not say allowDowngrade.
	Older Verdict = "older"
	// OlderAllowed: older, and the description says allowDowngrade.
	OlderAllowed Verdict = "olderAllowed"
	// Unknown: the hub has no version of the cluster for the kind.
	Unknown Verdict = "unknown"
)

// VersionPlan is one kind's declared version against the cluster.
type VersionPlan struct {
	Kind     string // "talos" or "kubernetes"
	Declared string
	// Runs is the newest version the cluster reports, or the version the
	// hub's last finished upgrade of the kind went to when that is newer:
	// a cluster that went back is judged by where it was upgraded to. When
	// that is the declared version and machines are left on older ones, it
	// is the oldest of those.
	Runs    string
	Verdict Verdict
}

// Seen is what the hub says of a cluster for one kind: the versions its
// machines report and the version of its last finished upgrade, if any.
type Seen struct {
	Versions []string
	Upgraded string
}

// PlanVersions judges the description's versions against the cluster.
func PlanVersions(d *Description, talos, kubernetes Seen) []VersionPlan {
	return []VersionPlan{
		planOne("talos", d.Versions.Talos, talos, d.Versions.AllowDowngrade),
		planOne("kubernetes", d.Versions.Kubernetes, kubernetes, d.Versions.AllowDowngrade),
	}
}

func planOne(kind, declared string, s Seen, allow bool) VersionPlan {
	p := VersionPlan{Kind: kind, Declared: declared}
	vs := slices.Clone(s.Versions)
	if s.Upgraded != "" {
		vs = append(vs, s.Upgraded)
	}
	for _, v := range vs {
		if semver.IsValid(v) && (p.Runs == "" || semver.Compare(v, p.Runs) > 0) {
			p.Runs = v
		}
	}
	switch c := semver.Compare(declared, p.Runs); {
	case p.Runs == "" || !semver.IsValid(declared):
		p.Verdict = Unknown
	case c == 0:
		p.Verdict = Same
		for _, v := range s.Versions {
			if semver.IsValid(v) && semver.Compare(v, p.Runs) < 0 {
				p.Runs, p.Verdict = v, Upgrade
			}
		}
	case c > 0:
		p.Verdict = Upgrade
	case allow:
		p.Verdict = OlderAllowed
	default:
		p.Verdict = Older
	}
	return p
}
