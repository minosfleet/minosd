package linkclient

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

const checkA = "uc-000000000000000000000001"

// checkHub is an upgradeHub that keeps the last answer to a check, answered
// with taken.
type checkHub struct {
	upgradeHub
	taken *linkv1alpha1.UpgradeCheckReportResponse
	sent  chan *linkv1alpha1.UpgradeCheckReportRequest
}

func (h checkHub) UpgradeCheckReport(_ context.Context, req *connect.Request[linkv1alpha1.UpgradeCheckReportRequest]) (*connect.Response[linkv1alpha1.UpgradeCheckReportResponse], error) {
	h.sent <- req.Msg
	if h.err != nil {
		return nil, h.err
	}
	return connect.NewResponse(h.taken), nil
}

func pollOf(c *linkv1alpha1.UpgradeCheckOffer) *linkv1alpha1.ApplyPollResponse {
	return &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_UpgradeCheck{UpgradeCheck: c}}
}

// A check is read only in its form, and only by an agent that runs upgrade
// requests.
func TestACheckIsTakenOnlyInItsForm(t *testing.T) {
	good := func() *linkv1alpha1.UpgradeCheckOffer {
		return &linkv1alpha1.UpgradeCheckOffer{Request: checkA, Kind: linkv1alpha1.UpgradeKind_UPGRADE_KIND_KUBERNETES, ToVersion: "v1.38.0", Machines: []string{"10.5.0.2"}}
	}
	kube := func(c *Config) { c.UpgradesKubernetes = true }
	o, ok, err := clientOf(t, upgradeHub{resp: pollOf(good())}, kube).Poll(context.Background(), 1, "s1", true, false)
	if err != nil || !ok || o.Check == nil || o.Check.Request != checkA || !o.Check.Kubernetes || o.Check.ToVersion != "v1.38.0" || !slices.Equal(o.Check.Machines, []string{"10.5.0.2"}) {
		t.Fatalf("a check: %+v %v %v", o, ok, err)
	}
	if _, _, err := clientOf(t, upgradeHub{resp: pollOf(good())}, kube).Poll(context.Background(), 1, "s1", false, false); !errors.Is(err, ErrBadAnswer) {
		t.Errorf("a check nobody asked for: %v", err)
	}
	if _, _, err := clientOf(t, upgradeHub{resp: pollOf(good())}).Poll(context.Background(), 1, "s1", true, false); !errors.Is(err, ErrBadAnswer) {
		t.Errorf("a check of Kubernetes for a build that runs none: %v", err)
	}
	for name, edit := range map[string]func(c *linkv1alpha1.UpgradeCheckOffer){
		"an upgrade request's id": func(c *linkv1alpha1.UpgradeCheckOffer) { c.Request = upgA },
		"no kind":                 func(c *linkv1alpha1.UpgradeCheckOffer) { c.Kind = 0 },
		"no version":              func(c *linkv1alpha1.UpgradeCheckOffer) { c.ToVersion = "" },
		"a version of free text":  func(c *linkv1alpha1.UpgradeCheckOffer) { c.ToVersion = "v1.38.0 x" },
		"a machine by its name":   func(c *linkv1alpha1.UpgradeCheckOffer) { c.Machines = []string{"node-1"} },
	} {
		c := good()
		edit(c)
		if _, _, err := clientOf(t, upgradeHub{resp: pollOf(c)}, kube).Poll(context.Background(), 1, "s1", true, false); !errors.Is(err, ErrBadAnswer) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// An offer's accepted findings and the word to leave the manifests come
// through, and one of another form is no offer.
func TestAnOffersAcceptedFindings(t *testing.T) {
	kube := func(c *Config) { c.UpgradesKubernetes = true }
	offer := func(names ...string) *linkv1alpha1.ApplyPollResponse {
		return &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_Upgrade{Upgrade: &linkv1alpha1.UpgradeOffer{Request: upgA,
			Kind: linkv1alpha1.UpgradeKind_UPGRADE_KIND_KUBERNETES, ToVersion: "v1.38.0", DrainTimeoutSeconds: 600, AcceptedFindings: names, LeaveManifests: true}}}
	}
	name := "flag/kubelet/cadvisor-port"
	o, _, err := clientOf(t, upgradeHub{resp: offer(name)}, kube).Poll(context.Background(), 1, "s1", true, false)
	if err != nil || o.Upgrade == nil || !slices.Equal(o.Upgrade.AcceptedFindings, []string{name}) || !o.Upgrade.LeaveManifests {
		t.Fatalf("%+v %v", o.Upgrade, err)
	}
	many := make([]string, MaxCheckFindings+1)
	for i := range many {
		many[i] = "flag/kubelet/f" + strings.Repeat("x", i)
	}
	for what, names := range map[string][]string{"twice": {name, name}, "a kind off the list": {"image/kubelet/x"}, "free text": {"flag/kubelet/a b"}, "too many": many} {
		if _, _, err := clientOf(t, upgradeHub{resp: offer(names...)}, kube).Poll(context.Background(), 1, "s1", true, false); !errors.Is(err, ErrBadAnswer) {
			t.Errorf("%s: %v", what, err)
		}
	}
}

// An answer is sent as it is; what this client does not send, it says; and
// the hub's replies are told apart.
func TestACheckAnswer(t *testing.T) {
	sent := make(chan *linkv1alpha1.UpgradeCheckReportRequest, 4)
	reply := func(r *linkv1alpha1.UpgradeCheckReportResponse, err error) *Client {
		return clientOf(t, checkHub{upgradeHub: upgradeHub{err: err}, taken: r, sent: sent})
	}
	cl := reply(&linkv1alpha1.UpgradeCheckReportResponse{Reply: &linkv1alpha1.UpgradeCheckReportResponse_Taken{Taken: &linkv1alpha1.UpgradeCheckTaken{}}}, nil)
	a := UpgradeCheckAnswer{Request: checkA, Refused: "configUnread", Machine: "10.5.0.2", ManifestsRead: true, FindingsMore: true,
		Findings:  []UpgradeCheckFinding{{Kind: "api", Value: "workloads.v1alpha2.scheduling.k8s.io", Objects: 3}},
		Manifests: []UpgradeCheckManifest{{Action: "change", Group: "apps", Kind: "DaemonSet", Namespace: "kube-system", Name: "kube-proxy"}}}
	if err := cl.ReportUpgradeCheck(context.Background(), 3, "s1", a); err != nil {
		t.Fatal(err)
	}
	if r := <-sent; r.GetEpoch() != 3 || r.GetStream() != "s1" || r.GetRequest() != checkA || r.GetRefused() != "configUnread" || r.GetMachine() != "10.5.0.2" || !r.GetManifestsRead() ||
		!r.GetFindingsMore() || r.GetManifestsMore() || len(r.GetFindings()) != 1 || r.GetFindings()[0].GetObjects() != 3 || len(r.GetManifests()) != 1 || r.GetManifests()[0].GetName() != "kube-proxy" {
		t.Errorf("sent %v", r)
	}
	for name, bad := range map[string]UpgradeCheckAnswer{
		"another id":                 {Request: upgA},
		"a refusal of free text":     {Request: checkA, Refused: "not one"},
		"a machine by its name":      {Request: checkA, Refused: "configUnread", Machine: "node-1"},
		"a finding of free text":     {Request: checkA, Findings: []UpgradeCheckFinding{{Kind: "flag", Component: "kubelet", Value: "a b"}}},
		"a finding on a name":        {Request: checkA, Findings: []UpgradeCheckFinding{{Kind: "flag", Component: "kubelet", Value: "a", Machines: []string{"node-1"}}}},
		"a manifest without a kind":  {Request: checkA, Manifests: []UpgradeCheckManifest{{Action: "create", Name: "x"}}},
		"a name past the bound":      {Request: checkA, Manifests: []UpgradeCheckManifest{{Action: "create", Kind: "ConfigMap", Name: strings.Repeat("x", 254)}}},
		"more findings than allowed": {Request: checkA, Findings: make([]UpgradeCheckFinding, MaxCheckFindings+1)},
	} {
		if err := cl.ReportUpgradeCheck(context.Background(), 3, "s1", bad); !errors.Is(err, ErrBadAnswer) {
			t.Errorf("%s: %v", name, err)
		}
	}
	unknown := &linkv1alpha1.UpgradeCheckReportResponse{Reply: &linkv1alpha1.UpgradeCheckReportResponse_Unknown{Unknown: &linkv1alpha1.UpgradeCheckUnknown{}}}
	fenced := &linkv1alpha1.UpgradeCheckReportResponse{Reply: &linkv1alpha1.UpgradeCheckReportResponse_Fenced{Fenced: &linkv1alpha1.Fenced{}}}
	for _, tc := range []struct {
		name string
		resp *linkv1alpha1.UpgradeCheckReportResponse
		err  error
		want error
	}{
		{"unknown", unknown, nil, ErrCheckUnknown},
		{"fenced", fenced, nil, ErrFenced},
		{"no reply", &linkv1alpha1.UpgradeCheckReportResponse{}, nil, ErrBadAnswer},
		{"refused", nil, connect.NewError(connect.CodeInvalidArgument, errors.New("report")), ErrCheckRefused},
	} {
		if err := reply(tc.resp, tc.err).ReportUpgradeCheck(context.Background(), 3, "s1", UpgradeCheckAnswer{Request: checkA}); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
	}
}
