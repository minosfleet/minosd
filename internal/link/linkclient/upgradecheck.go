package linkclient

import (
	"context"
	"errors"
	"math"
	"net/netip"
	"regexp"
	"slices"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// Bounds of a check's answer and of what a request accepts. The hub holds
// the same ones.
const (
	// MaxCheckFindings is how many findings an answer names, and how many
	// a request accepts.
	MaxCheckFindings = 64
	// MaxCheckManifests is how many manifests an answer names.
	MaxCheckManifests = 256
	// maxFindingName is the length of a finding's name.
	maxFindingName = 256
	// maxObjectName is the length of a Kubernetes object's name, and of
	// its group, its kind and its namespace.
	maxObjectName = 253
)

// ErrCheckUnknown says that the hub has no such check open in this
// session: the agent drops it.
var ErrCheckUnknown = errors.New("linkclient: the hub has no such check of an upgrade in this session")

// ErrCheckRefused says that the hub does not take the answer for what it
// carries: the same answer is refused again.
var ErrCheckRefused = errors.New("linkclient: the hub refused the answer to a check of an upgrade")

var (
	checkForm = regexp.MustCompile(`^uc-[0-9a-f]{24}$`)
	// findingForm is a finding's name: its kind, its component (none for
	// an API) and its value, of printable characters without a space.
	findingForm = regexp.MustCompile(`^(flag|featureGate|admissionPlugin|api)/[!-.0-~]*/[!-~]+$`)
)

// acceptedForm says whether the names a request accepts are findings'
// names, each once, within their bound.
func acceptedForm(names []string) bool {
	if len(names) > MaxCheckFindings {
		return false
	}
	for i, n := range names {
		if len(n) > maxFindingName || !findingForm.MatchString(n) || slices.Contains(names[:i], n) {
			return false
		}
	}
	return true
}

// UpgradeCheckOffer is a check of an upgrade: look at what a request for
// it would find, and change nothing.
type UpgradeCheckOffer struct {
	Request    string
	Kubernetes bool
	ToVersion  string
	// Machines, when not empty, are the machines the request would name.
	Machines []string
}

// upgradeCheckOffer reads the upgrade_check reply of ApplyPoll, as
// upgradeOffer reads a request's.
func upgradeCheckOffer(o *linkv1alpha1.UpgradeCheckOffer, kubernetes bool) (ApplyOffer, bool, error) {
	kube := o.GetKind() == linkv1alpha1.UpgradeKind_UPGRADE_KIND_KUBERNETES
	if !checkForm.MatchString(o.GetRequest()) || (kube && !kubernetes) || (!kube && o.GetKind() != linkv1alpha1.UpgradeKind_UPGRADE_KIND_TALOS) ||
		len(o.GetToVersion()) > maxVersion || !versionForm.MatchString(o.GetToVersion()) || (len(o.GetMachines()) > 0 && !chosenForm(o.GetMachines())) {
		return ApplyOffer{}, false, ErrBadAnswer
	}
	return ApplyOffer{Check: &UpgradeCheckOffer{Request: o.GetRequest(), Kubernetes: kube, ToVersion: o.GetToVersion(), Machines: append([]string(nil), o.GetMachines()...)}}, true, nil
}

// UpgradeCheckFinding is something the version removes and the cluster
// uses, of closed lists.
type UpgradeCheckFinding struct {
	Kind, Component, Value string
	// Machines are the addresses of the machines it was found on.
	Machines []string
	// Objects is how many objects of an API the cluster holds.
	Objects int
}

// UpgradeCheckManifest is an object the sync of the bootstrap manifests
// would write: names only, and none of a Secret.
type UpgradeCheckManifest struct {
	Action, Group, Kind, Namespace, Name string
}

// UpgradeCheckAnswer is what a check found. With TimedOut nothing else is
// said.
type UpgradeCheckAnswer struct {
	Request  string
	TimedOut bool
	// Refused is the word a request made now would be refused with, and
	// Machine the address of the machine it is about; "" for none.
	Refused, Machine string
	Findings         []UpgradeCheckFinding
	FindingsMore     bool
	Manifests        []UpgradeCheckManifest
	ManifestsMore    bool
	ManifestsRead    bool
}

// ReportUpgradeCheck sends the answer to a check. ErrCheckUnknown: the hub
// has no such check open in this session. ErrFenced and ErrUnimplemented
// as for Poll; ErrBadAnswer for an answer this client does not send.
func (c *Client) ReportUpgradeCheck(ctx context.Context, epoch uint64, stream string, a UpgradeCheckAnswer) error {
	if _, err := c.ready(); err != nil {
		return err
	}
	req := &linkv1alpha1.UpgradeCheckReportRequest{Epoch: epoch, Stream: stream, Request: a.Request, TimedOut: a.TimedOut,
		Refused: a.Refused, Machine: a.Machine, FindingsMore: a.FindingsMore, ManifestsMore: a.ManifestsMore, ManifestsRead: a.ManifestsRead}
	if !checkForm.MatchString(a.Request) || len(a.Findings) > MaxCheckFindings || len(a.Manifests) > MaxCheckManifests ||
		(a.Refused != "" && !upgradeWordForm.MatchString(a.Refused)) || (a.Machine != "" && !addressForm(a.Machine)) {
		return ErrBadAnswer
	}
	for _, f := range a.Findings {
		name := f.Kind + "/" + f.Component + "/" + f.Value
		if len(name) > maxFindingName || !findingForm.MatchString(name) || len(f.Machines) > maxChosen || f.Objects < 0 || f.Objects > math.MaxInt32 ||
			slices.ContainsFunc(f.Machines, func(m string) bool { return !addressForm(m) }) {
			return ErrBadAnswer
		}
		req.Findings = append(req.Findings, &linkv1alpha1.UpgradeCheckFinding{Kind: f.Kind, Component: f.Component, Value: f.Value,
			Machines: append([]string(nil), f.Machines...), Objects: uint32(f.Objects)}) //nolint:gosec // held to int32 above
	}
	for _, m := range a.Manifests {
		if m.Action == "" || m.Kind == "" || max(len(m.Group), len(m.Kind), len(m.Namespace), len(m.Name)) > maxObjectName {
			return ErrBadAnswer
		}
		req.Manifests = append(req.Manifests, &linkv1alpha1.UpgradeCheckManifest{Action: m.Action, Group: m.Group, Kind: m.Kind, Namespace: m.Namespace, Name: m.Name})
	}
	ctx, try := newAttempt(ctx)
	resp, err := c.link.UpgradeCheckReport(ctx, connect.NewRequest(req))
	if err != nil {
		if connect.CodeOf(err) == connect.CodeInvalidArgument {
			return ErrCheckRefused
		}
		return unimplemented(try, "upgrade check report", err)
	}
	switch resp.Msg.GetReply().(type) {
	case *linkv1alpha1.UpgradeCheckReportResponse_Taken:
		return nil
	case *linkv1alpha1.UpgradeCheckReportResponse_Unknown:
		return ErrCheckUnknown
	case *linkv1alpha1.UpgradeCheckReportResponse_Fenced:
		return ErrFenced
	}
	return ErrBadAnswer
}

// addressForm says whether a machine is named by an address in its one
// form.
func addressForm(s string) bool {
	a, err := netip.ParseAddr(s)
	return err == nil && a.Zone() == "" && a.String() == s
}
