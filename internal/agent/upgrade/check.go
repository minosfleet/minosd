package upgrade

import (
	"context"
	"slices"
	"strings"
)

// A check of an upgrade before anybody asks for it: the run's own start,
// up to and with its plan, on a run that goes no further. It writes to no
// machine, no object and no registry, and it cannot say another word than
// a request made now would, because it is the same code. What the target
// removes and the cluster uses (Finding) does not end a check: it is
// named, so that a person can accept it by name in the request
// (Request.Accepted), and the request, which looks again, refuses what was
// not accepted. Nothing else can be accepted.

// FindingKind is what the target version removes.
type FindingKind string

// The kinds of finding.
const (
	FindingFlag            FindingKind = "flag"
	FindingFeatureGate     FindingKind = "featureGate"
	FindingAdmissionPlugin FindingKind = "admissionPlugin"
	FindingAPI             FindingKind = "api"
)

// FindingKinds are every kind of finding.
var FindingKinds = []FindingKind{FindingFlag, FindingFeatureGate, FindingAdmissionPlugin, FindingAPI}

// Finding is something the target version removes and the cluster uses. Its
// words come from the fixed lists of the pre-checks' library, never from an
// object of the cluster.
type Finding struct {
	Kind FindingKind
	// Component is the Kubernetes component that is given the flag, the
	// gate or the plugin; "" for an API.
	Component string
	// Value is the flag, the gate, the plugin, or the API
	// (resource.version.group).
	Value string
	// Machines are the addresses of the machines it was found on, sorted;
	// none for an API.
	Machines []string
	// Objects is how many objects of an API the cluster holds.
	Objects int
}

// Name is what a person accepts the finding by: its kind, its component
// and its value. The machines are not part of it: the same flag on one more
// machine is the same thing accepted.
func (f Finding) Name() string { return string(f.Kind) + "/" + f.Component + "/" + f.Value }

// Bounds of the accepted names of a request.
const (
	// MaxAccepted is how many findings a request accepts.
	MaxAccepted = 64
	// MaxFindingName is the length of one name.
	MaxFindingName = 256
)

// notAccepted is the word that refuses a request for the findings its names
// do not accept; "" when it accepts every one.
func notAccepted(found []Finding, accepted []string) Reason {
	var flags, kubelet, apis bool
	for _, f := range found {
		if slices.Contains(accepted, f.Name()) {
			continue
		}
		switch {
		case f.Kind == FindingAPI:
			apis = true
		case f.Kind == FindingFlag && f.Component == "kubelet":
			kubelet = true
		default:
			flags = true
		}
	}
	switch {
	case flags:
		return ReasonRemovedFlags
	case kubelet:
		return ReasonRemovedKubeletFlags
	case apis:
		return ReasonRemovedAPIs
	}
	return ""
}

// ManifestAction is what the sync would do with an object.
type ManifestAction string

// What the sync would do.
const (
	ManifestCreate ManifestAction = "create"
	ManifestChange ManifestAction = "change"
	ManifestDelete ManifestAction = "delete"
)

// ManifestDiff is an object the sync of the bootstrap manifests would
// write: what it is, never what it holds. A Secret has no name here: a
// bootstrap token's holds the token's id.
type ManifestDiff struct {
	Action ManifestAction
	// Group and Kind are the object's.
	Group, Kind     string
	Namespace, Name string
}

// CheckReport is what a check found.
type CheckReport struct {
	// Refused is the word a request made now would be refused with, "" for
	// none; Machine is the machine it is about, "" when it is of the
	// request whole.
	Refused Reason
	Machine string
	// Findings are what the target removes and the cluster uses.
	Findings []Finding
	// Manifests are what the sync would write, and ManifestsRead whether
	// that could be read. The kube-proxy a request moves is among them
	// always.
	Manifests     []ManifestDiff
	ManifestsRead bool
}

// Check looks at what a request would find at its start, and changes
// nothing. A request that runs holds the engine: the check is then refused
// busy, as a second request would be.
func (e *Engine) Check(ctx context.Context, req Request) (rep CheckReport) {
	select {
	case e.running <- struct{}{}:
	default:
		return CheckReport{Refused: ReasonBusy}
	}
	defer func() { <-e.running }()
	r := &run{e: e, req: req, phase: PhaseRunning, toEnd: ctx, manifests: ManifestsStep{State: Pending}, look: true}
	defer func() {
		// A panic is contained; its value is never printed.
		if recover() != nil {
			e.cfg.Log.Error("agent: upgrade: the check of an upgrade ended unexpectedly")
			rep = CheckReport{Refused: ReasonUnexpected}
		}
	}()
	refuse := func(en *entry, why Reason) CheckReport {
		out := CheckReport{Refused: r.calledOffOr(ctx, why), Findings: r.findings}
		if en != nil {
			out.Machine = en.addr
		}
		return out
	}
	// A check begins nothing and takes nothing over.
	if !req.valid() || len(req.Last) > 0 || req.Resumed {
		return refuse(nil, ReasonBadRequest)
	}
	if e.formMoves(req) {
		return refuse(nil, ReasonFormMove)
	}
	t, err := e.open(ctx)
	if err != nil {
		return refuse(nil, ReasonUnreachable)
	}
	defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	var entries []*entry
	if why := e.reread(ctx, func() (why Reason) {
		entries, why = e.members(ctx, t, req.Machines)
		return why
	}, ReasonMembers); why != "" {
		return refuse(nil, why)
	}
	r.entries = entries
	for _, en := range r.entries {
		if en.chosen && en.guess && !r.named(ctx, en) {
			return refuse(en, ReasonUnreachable)
		}
	}
	if en, why := r.plan(ctx, t); why != "" {
		return refuse(en, why)
	}
	rep = CheckReport{Findings: r.findings}
	if req.Kind != KindKubernetes || req.LeaveManifests {
		return rep
	}
	var cps []string
	for _, en := range r.controlPlanes() {
		cps = append(cps, en.addr)
	}
	rep.Manifests, rep.ManifestsRead = e.cfg.Manifests.Preview(ctx, req.ToVersion, cps)
	return rep
}

// acceptedValid says whether the names a request accepts are of the form a
// finding's name has, each once.
func acceptedValid(names []string) bool {
	if len(names) > MaxAccepted {
		return false
	}
	seen := map[string]bool{}
	for _, n := range names {
		kind, rest, ok := strings.Cut(n, "/")
		if !ok || seen[n] || len(n) > MaxFindingName || !slices.Contains(FindingKinds, FindingKind(kind)) || !strings.Contains(rest, "/") {
			return false
		}
		for _, c := range n {
			if c <= ' ' || c > '~' {
				return false
			}
		}
		seen[n] = true
	}
	return true
}
