package linkclient

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/api/ids"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1/linkv1alpha1connect"
)

// An upgrade request names itself by the id the API gave it.
func TestTheAPIsUpgradeIDsAreInTheAgentsForm(t *testing.T) {
	for range 20 {
		if id := ids.New("up"); !upgradeForm.MatchString(id) {
			t.Fatalf("the API's id %q is not in the form the agent takes", id)
		}
	}
}

// upgradeHub answers a poll with resp and keeps the last upgrade report,
// answered with report.
type upgradeHub struct {
	linkv1alpha1connect.UnimplementedAgentLinkHandler
	resp   *linkv1alpha1.ApplyPollResponse
	report *linkv1alpha1.UpgradeProgressResponse
	err    error
	got    chan *linkv1alpha1.UpgradeProgressRequest
}

func (h upgradeHub) ApplyPoll(context.Context, *connect.Request[linkv1alpha1.ApplyPollRequest]) (*connect.Response[linkv1alpha1.ApplyPollResponse], error) {
	return connect.NewResponse(h.resp), nil
}

func (h upgradeHub) UpgradeProgress(_ context.Context, req *connect.Request[linkv1alpha1.UpgradeProgressRequest]) (*connect.Response[linkv1alpha1.UpgradeProgressResponse], error) {
	h.got <- req.Msg
	if h.err != nil {
		return nil, h.err
	}
	return connect.NewResponse(h.report), nil
}

// clientOf starts a hub that serves h and returns a client of it with an
// identity loaded.
func clientOf(t *testing.T, h linkv1alpha1connect.AgentLinkHandler, edit ...func(*Config)) *Client {
	t.Helper()
	ca := newCA(t)
	chain, key, err := ca.IssueServer(nil, []net.IP{net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	path, handler := linkv1alpha1connect.NewAgentLinkHandler(h)
	mux := http.NewServeMux()
	mux.Handle(path, handler)
	hub := httptest.NewUnstartedServer(mux)
	hub.EnableHTTP2 = true
	hub.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: chain, PrivateKey: key}}, MinVersion: tls.VersionTLS13}
	hub.StartTLS()
	t.Cleanup(hub.Close)
	mem := &MemoryStore{}
	cfg := Config{HubURL: hub.URL, HubCAPEM: ca.CertificatePEM(), ClusterID: "cl-1", Store: mem}
	for _, f := range edit {
		f(&cfg)
	}
	cl, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cl.Close() })
	agentKey, der, _ := signed(t, ca, "cl-1", nil)
	if err := mem.Save(context.Background(), &Identity{Key: agentKey, Certificate: der}); err != nil {
		t.Fatal(err)
	}
	if ok, err := cl.Load(context.Background()); !ok || err != nil {
		t.Fatalf("load: %v %v", ok, err)
	}
	return cl
}

const upgA = "up-000000000000000000000001"

// An upgrade request and its resume are read only by an agent that runs
// upgrade requests, and only in their form; to any other they are not an
// answer (as for an agent of a version without them), so that ApplyPoll
// never gives one as an apply request.
func TestAnUpgradeOfferIsTakenOnlyInItsFormAndOnlyWhenAsked(t *testing.T) {
	good := func() *linkv1alpha1.UpgradeOffer {
		return &linkv1alpha1.UpgradeOffer{Request: upgA, Kind: linkv1alpha1.UpgradeKind_UPGRADE_KIND_TALOS, ToVersion: "v1.14.7",
			Machines: []string{"10.5.0.2"}, BatchPercent: 10, Drain: true, DrainTimeoutSeconds: 600, PauseAfterFirstWorker: true}
	}
	offer := func(edit func(o *linkv1alpha1.UpgradeOffer)) *linkv1alpha1.ApplyPollResponse {
		o := good()
		edit(o)
		return &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_Upgrade{Upgrade: o}}
	}
	for name, c := range map[string]struct {
		resp *linkv1alpha1.ApplyPollResponse
		bad  bool
	}{
		"an upgrade":            {resp: offer(func(*linkv1alpha1.UpgradeOffer) {})},
		"an apply request's id": {resp: offer(func(o *linkv1alpha1.UpgradeOffer) { o.Request = "ar-000000000000000000000001" }), bad: true},
		"no kind":               {resp: offer(func(o *linkv1alpha1.UpgradeOffer) { o.Kind = 0 }), bad: true},
		"a kind not known":      {resp: offer(func(o *linkv1alpha1.UpgradeOffer) { o.Kind = 7 }), bad: true},
		// An agent whose build runs no upgrade of Kubernetes: an offer of
		// that kind, taken, would run as a Talos upgrade to a Kubernetes
		// version.
		"kind kubernetes": {resp: offer(func(o *linkv1alpha1.UpgradeOffer) {
			o.Kind, o.ToVersion = linkv1alpha1.UpgradeKind_UPGRADE_KIND_KUBERNETES, "v1.37.3"
		}), bad: true},
		"not a version":            {resp: offer(func(o *linkv1alpha1.UpgradeOffer) { o.ToVersion = "1.14.7" }), bad: true},
		"a machine twice":          {resp: offer(func(o *linkv1alpha1.UpgradeOffer) { o.Machines = []string{"10.5.0.2", "10.5.0.2"} }), bad: true},
		"a machine not an address": {resp: offer(func(o *linkv1alpha1.UpgradeOffer) { o.Machines = []string{"cp-1"} }), bad: true},
		"two batches":              {resp: offer(func(o *linkv1alpha1.UpgradeOffer) { o.BatchCount = 2 }), bad: true},
		"a drain too short":        {resp: offer(func(o *linkv1alpha1.UpgradeOffer) { o.DrainTimeoutSeconds = 59 }), bad: true},
		"a drain too long":         {resp: offer(func(o *linkv1alpha1.UpgradeOffer) { o.DrainTimeoutSeconds = 3601 }), bad: true},
		"a schematic acknowledged": {resp: offer(func(o *linkv1alpha1.UpgradeOffer) {
			o.Schematic, o.SchematicOverride = "ce4c980550dd2ab1b17bbf2b08801c7eb59418eafe8f279833297925d67c7515", true
		})},
		"a schematic not acknowledged": {resp: offer(func(o *linkv1alpha1.UpgradeOffer) {
			o.Schematic = "ce4c980550dd2ab1b17bbf2b08801c7eb59418eafe8f279833297925d67c7515"
		})},
		"a schematic in upper case": {resp: offer(func(o *linkv1alpha1.UpgradeOffer) {
			o.Schematic = strings.ToUpper("ce4c980550dd2ab1b17bbf2b08801c7eb59418eafe8f279833297925d67c7515")
		}), bad: true},
		"a schematic too short": {resp: offer(func(o *linkv1alpha1.UpgradeOffer) {
			o.Schematic = "ce4c980550dd2ab1b17bbf2b08801c7eb59418eafe8f279833297925d67c7515"[:63]
		}), bad: true},
		"an acknowledgement without a schematic": {resp: offer(func(o *linkv1alpha1.UpgradeOffer) { o.SchematicOverride = true }), bad: true},
	} {
		t.Run(name, func(t *testing.T) {
			cl := clientOf(t, upgradeHub{resp: c.resp})
			got, ok, err := cl.Poll(context.Background(), 1, "s1", true, false)
			switch {
			case c.bad && (!errors.Is(err, ErrBadAnswer) || ok):
				t.Errorf("taken: %+v %v %v", got, ok, err)
			case !c.bad && (err != nil || !ok || got.Request != "" || got.Upgrade == nil || got.Upgrade.Request != upgA || got.Upgrade.ToVersion != "v1.14.7" ||
				len(got.Upgrade.Machines) != 1 || got.Upgrade.BatchPercent != 10 || !got.Upgrade.Drain || got.Upgrade.DrainTimeout != 10*time.Minute ||
				!got.Upgrade.PauseAfterFirstWorker || got.Upgrade.AllowTwoControlPlanes):
				t.Errorf("the upgrade: %+v %v %v", got.Upgrade, ok, err)
			}
			if c.bad {
				return
			}
			if got, ok, err := cl.ApplyPoll(context.Background(), 1, "s1"); !errors.Is(err, ErrBadAnswer) || ok {
				t.Errorf("an agent that does not run upgrades read one: %+v %v %v", got, ok, err)
			}
		})
	}
	named := offer(func(o *linkv1alpha1.UpgradeOffer) {
		o.Schematic, o.SchematicOverride = "ce4c980550dd2ab1b17bbf2b08801c7eb59418eafe8f279833297925d67c7515", true
	})
	if got, ok, err := clientOf(t, upgradeHub{resp: named}).Poll(context.Background(), 1, "s1", true, false); err != nil || !ok || got.Upgrade == nil ||
		got.Upgrade.Schematic != "ce4c980550dd2ab1b17bbf2b08801c7eb59418eafe8f279833297925d67c7515" || !got.Upgrade.SchematicOverride {
		t.Errorf("the named schematic: %+v %v %v", got.Upgrade, ok, err)
	}
	if got, ok, err := clientOf(t, upgradeHub{resp: offer(func(*linkv1alpha1.UpgradeOffer) {})}).Poll(context.Background(), 1, "s1", true, false); err != nil || !ok ||
		got.Upgrade == nil || got.Upgrade.Schematic != "" || got.Upgrade.SchematicOverride {
		t.Errorf("no schematic: %+v %v %v", got.Upgrade, ok, err)
	}
	resume := &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_UpgradeResume{UpgradeResume: &linkv1alpha1.UpgradeResume{Request: upgA}}}
	cl := clientOf(t, upgradeHub{resp: resume})
	if got, ok, err := cl.Poll(context.Background(), 1, "s1", true, false); err != nil || !ok || got.Resume == nil || got.Resume.Request != upgA || got.Upgrade != nil {
		t.Errorf("the resume: %+v %v %v", got, ok, err)
	}
	if got, ok, err := cl.ApplyPoll(context.Background(), 1, "s1"); !errors.Is(err, ErrBadAnswer) || ok {
		t.Errorf("an agent that does not run upgrades read a resume: %+v %v %v", got, ok, err)
	}
	bad := &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_UpgradeResume{UpgradeResume: &linkv1alpha1.UpgradeResume{Request: "up-1"}}}
	if got, ok, err := clientOf(t, upgradeHub{resp: bad}).Poll(context.Background(), 1, "s1", true, false); !errors.Is(err, ErrBadAnswer) || ok {
		t.Errorf("a resume out of form: %+v %v %v", got, ok, err)
	}
	// Picks of a waiting run: each names a machine's address and a pod.
	picks := func(request string, machine ...string) *linkv1alpha1.ApplyPollResponse {
		p := &linkv1alpha1.UpgradeHeldPicks{Request: request}
		for _, m := range machine {
			p.Picks = append(p.Picks, &linkv1alpha1.HeldPodPick{Machine: m, Pod: &linkv1alpha1.PodPick{Namespace: "istio-system", Name: "istiod-1", Uid: "0000aaaa-0000-4000-8000-000000000001"}})
		}
		return &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_UpgradeHeldPicks{UpgradeHeldPicks: p}}
	}
	cl = clientOf(t, upgradeHub{resp: picks(upgA, "10.5.0.3")})
	want := HeldPodPick{Machine: "10.5.0.3", Pod: PodPick{Namespace: "istio-system", Name: "istiod-1", UID: "0000aaaa-0000-4000-8000-000000000001"}}
	if got, ok, err := cl.Poll(context.Background(), 1, "s1", true, false); err != nil || !ok || got.HeldPicks == nil || got.HeldPicks.Request != upgA ||
		len(got.HeldPicks.Picks) != 1 || got.HeldPicks.Picks[0] != want {
		t.Errorf("the picks of a wait: %+v %v %v", got.HeldPicks, ok, err)
	}
	if got, ok, err := cl.ApplyPoll(context.Background(), 1, "s1"); !errors.Is(err, ErrBadAnswer) || ok {
		t.Errorf("an agent that does not run upgrades read picks: %+v %v %v", got, ok, err)
	}
	noPod := picks(upgA, "10.5.0.3")
	noPod.GetUpgradeHeldPicks().Picks[0].Pod = nil
	for name, r := range map[string]*linkv1alpha1.ApplyPollResponse{
		"no pick": picks(upgA), "another request's form": picks("up-1", "10.5.0.3"), "no machine": picks(upgA, ""), "a host name": picks(upgA, "worker-1"),
		"one pod twice": picks(upgA, "10.5.0.3", "10.5.0.4"), "no pod": noPod,
	} {
		if got, ok, err := clientOf(t, upgradeHub{resp: r}).Poll(context.Background(), 1, "s1", true, false); !errors.Is(err, ErrBadAnswer) || ok {
			t.Errorf("picks with %s: %+v %v %v", name, got.HeldPicks, ok, err)
		}
	}
	// A resume names the step its pause waits before, in its form.
	namedResume := &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_UpgradeResume{UpgradeResume: &linkv1alpha1.UpgradeResume{Request: upgA,
		Next: &linkv1alpha1.UpgradeStep{Machine: "10.5.0.3", Part: linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_CONTROL_PLANE_IMAGES}}}}
	if got, ok, err := clientOf(t, upgradeHub{resp: namedResume}).Poll(context.Background(), 1, "s1", true, false); err != nil || !ok || got.Resume == nil ||
		got.Resume.Next == nil || *got.Resume.Next != (UpgradeStep{Machine: "10.5.0.3", Part: StepImages}) {
		t.Errorf("a resume naming its step: %+v %v %v", got.Resume, ok, err)
	}
	for name, n := range map[string]*linkv1alpha1.UpgradeStep{
		"no machine":       {Part: linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_MACHINE},
		"not an address":   {Machine: "cp-1", Part: linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_MACHINE},
		"no part":          {Machine: "10.5.0.3"},
		"an unknown part":  {Machine: "10.5.0.3", Part: 9},
		"an address zoned": {Machine: "fe80::1%eth0", Part: linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_MACHINE},
	} {
		r := &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_UpgradeResume{UpgradeResume: &linkv1alpha1.UpgradeResume{Request: upgA, Next: n}}}
		if got, ok, err := clientOf(t, upgradeHub{resp: r}).Poll(context.Background(), 1, "s1", true, false); !errors.Is(err, ErrBadAnswer) || ok {
			t.Errorf("a resume naming a step of %s: %+v %v %v", name, got.Resume, ok, err)
		}
	}
	// The offer says where the run pauses; a word this client does not
	// know is not said.
	for p, want := range map[linkv1alpha1.UpgradePauses]UpgradePauses{
		linkv1alpha1.UpgradePauses_UPGRADE_PAUSES_UNSPECIFIED: PausesUnsaid,
		linkv1alpha1.UpgradePauses_UPGRADE_PAUSES_AS_ASKED:    PausesAsAsked,
		linkv1alpha1.UpgradePauses_UPGRADE_PAUSES_EACH_STEP:   PausesEachStep,
		linkv1alpha1.UpgradePauses_UPGRADE_PAUSES_NONE:        PausesNone,
		9: PausesUnsaid,
	} {
		got, ok, err := clientOf(t, upgradeHub{resp: offer(func(o *linkv1alpha1.UpgradeOffer) { o.Pauses = p })}).Poll(context.Background(), 1, "s1", true, false)
		if err != nil || !ok || got.Upgrade == nil || got.Upgrade.Pauses != want {
			t.Errorf("pauses %v: %+v %v %v", p, got.Upgrade, ok, err)
		}
	}
}

// A takeover carries the last step of each machine and whether the pause
// was resumed, each in its form; a resume without steps is no takeover.
func TestATakeoverIsReadInItsForm(t *testing.T) {
	started := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	step := func() *linkv1alpha1.UpgradeMachineStep {
		return &linkv1alpha1.UpgradeMachineStep{Machine: "10.5.0.3", State: "rebooting", FromVersion: "v1.13.12", StartedMicros: started.UnixMicro(),
			InstalledDigest: "sha256:" + strings.Repeat("ab", 32)}
	}
	offer := func(edit func(o *linkv1alpha1.UpgradeOffer)) *linkv1alpha1.ApplyPollResponse {
		o := &linkv1alpha1.UpgradeOffer{Request: upgA, Kind: linkv1alpha1.UpgradeKind_UPGRADE_KIND_TALOS, ToVersion: "v1.14.7",
			Machines: []string{"10.5.0.2", "10.5.0.3"}, DrainTimeoutSeconds: 600, Last: []*linkv1alpha1.UpgradeMachineStep{step()}, Resumed: true, Takeover: true}
		edit(o)
		return &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_Upgrade{Upgrade: o}}
	}
	got, ok, err := clientOf(t, upgradeHub{resp: offer(func(*linkv1alpha1.UpgradeOffer) {})}).Poll(context.Background(), 1, "s1", true, false)
	if err != nil || !ok || got.Upgrade == nil || !got.Upgrade.Resumed || !got.Upgrade.Takeover || len(got.Upgrade.Last) != 1 {
		t.Fatalf("the takeover: %+v %v %v", got.Upgrade, ok, err)
	}
	if l := got.Upgrade.Last[0]; l.Machine != "10.5.0.3" || l.State != "rebooting" || l.FromVersion != "v1.13.12" || !l.Started.Equal(started) || !l.Ended.IsZero() || l.InstalledDigest == "" {
		t.Errorf("the last step: %+v", l)
	}
	// The gate that stopped a machine: one of another form is left out, and
	// the takeover is kept.
	for _, tc := range []struct{ gate, machine, wantGate, wantMachine string }{
		{"etcdMemberUnhealthy", "10.5.0.2", "etcdMemberUnhealthy", "10.5.0.2"},
		{"etcdUnhealthy", "a text", "etcdUnhealthy", ""},
		{"a text", "10.5.0.2", "", ""},
	} {
		got, ok, err := clientOf(t, upgradeHub{resp: offer(func(o *linkv1alpha1.UpgradeOffer) {
			o.Last[0].State, o.Last[0].Reason, o.Last[0].Gate, o.Last[0].GateMachine = "failed", "gatesFailed", tc.gate, tc.machine
		})}).Poll(context.Background(), 1, "s1", true, false)
		if err != nil || !ok || len(got.Upgrade.Last) != 1 || got.Upgrade.Last[0].Gate != tc.wantGate || got.Upgrade.Last[0].GateMachine != tc.wantMachine {
			t.Errorf("gate %q of %q: %+v %v %v", tc.gate, tc.machine, got.Upgrade, ok, err)
		}
	}
	// What the run does with a kube-proxy that is off: likewise.
	for word, want := range map[string]string{"versionOnly": "versionOnly", "": "", "a text": ""} {
		got, ok, err := clientOf(t, upgradeHub{resp: offer(func(o *linkv1alpha1.UpgradeOffer) { o.Last[0].KubeProxyOff = word })}).Poll(context.Background(), 1, "s1", true, false)
		if err != nil || !ok || len(got.Upgrade.Last) != 1 || got.Upgrade.Last[0].KubeProxyOff != want {
			t.Errorf("kube-proxy off %q: %+v %v %v", word, got.Upgrade, ok, err)
		}
	}
	// A machine paused on a held drain carries its held pods.
	hold := func() *linkv1alpha1.DrainHold {
		return &linkv1alpha1.DrainHold{Namespace: "istio-system", Name: "istiod-1", Uid: "0000aaaa-0000-4000-8000-000000000001", Budgets: []string{"istiod"},
			CurrentHealthy: 1, DesiredHealthy: 1, ExpectedPods: 1, Always: true, ControllerKind: "Deployment", ControllerName: "istiod"}
	}
	got, ok, err = clientOf(t, upgradeHub{resp: offer(func(o *linkv1alpha1.UpgradeOffer) { o.Last[0].Holds = []*linkv1alpha1.DrainHold{hold()} })}).Poll(context.Background(), 1, "s1", true, false)
	if err != nil || !ok || len(got.Upgrade.Last) != 1 || len(got.Upgrade.Last[0].Holds) != 1 {
		t.Fatalf("a takeover with holds: %+v %v %v", got.Upgrade, ok, err)
	}
	if h := got.Upgrade.Last[0].Holds[0]; h.UID != "0000aaaa-0000-4000-8000-000000000001" || h.Budgets[0] != "istiod" || h.Expected != 1 || !h.Always || h.ControllerName != "istiod" {
		t.Errorf("the hold: %+v", h)
	}
	// A takeover whose earlier session reported no machine: still one.
	got, ok, err = clientOf(t, upgradeHub{resp: offer(func(o *linkv1alpha1.UpgradeOffer) { o.Last, o.Resumed = nil, false })}).Poll(context.Background(), 1, "s1", true, false)
	if err != nil || !ok || !got.Upgrade.Takeover || len(got.Upgrade.Last) != 0 {
		t.Errorf("a takeover with no step: %+v %v %v", got.Upgrade, ok, err)
	}
	edit := func(f func(m *linkv1alpha1.UpgradeMachineStep)) func(o *linkv1alpha1.UpgradeOffer) {
		return func(o *linkv1alpha1.UpgradeOffer) { f(o.Last[0]) }
	}
	for name, e := range map[string]func(o *linkv1alpha1.UpgradeOffer){
		"resumed, not a takeover":  func(o *linkv1alpha1.UpgradeOffer) { o.Takeover, o.Last = false, nil },
		"steps, not a takeover":    func(o *linkv1alpha1.UpgradeOffer) { o.Takeover, o.Resumed = false, false },
		"a machine twice":          func(o *linkv1alpha1.UpgradeOffer) { o.Last = append(o.Last, step()) },
		"a machine not an address": edit(func(m *linkv1alpha1.UpgradeMachineStep) { m.Machine = "w-1" }),
		"a state of free text":     edit(func(m *linkv1alpha1.UpgradeMachineStep) { m.State = "two words" }),
		"a reason of free text":    edit(func(m *linkv1alpha1.UpgradeMachineStep) { m.Reason = "two words" }),
		"not a version":            edit(func(m *linkv1alpha1.UpgradeMachineStep) { m.FromVersion = "1.13.12" }),
		"not a digest":             edit(func(m *linkv1alpha1.UpgradeMachineStep) { m.InstalledDigest = "sha512:ab" }),
		"a time before the epoch":  edit(func(m *linkv1alpha1.UpgradeMachineStep) { m.StartedMicros = -1 }),
		"a hold of no budget": edit(func(m *linkv1alpha1.UpgradeMachineStep) {
			h := hold()
			h.Budgets = nil
			m.Holds = []*linkv1alpha1.DrainHold{h}
		}),
		"a hold's UID not one": edit(func(m *linkv1alpha1.UpgradeMachineStep) {
			h := hold()
			h.Uid = "pod-1"
			m.Holds = []*linkv1alpha1.DrainHold{h}
		}),
	} {
		if got, ok, err := clientOf(t, upgradeHub{resp: offer(e)}).Poll(context.Background(), 1, "s1", true, false); !errors.Is(err, ErrBadAnswer) || ok {
			t.Errorf("%s: taken: %+v %v %v", name, got.Upgrade, ok, err)
		}
	}
}

// A report goes in the link's form; the answer's stop, unknown and a
// refusal that asks to stop come back to the agent.
func TestAnUpgradeReport(t *testing.T) {
	got := make(chan *linkv1alpha1.UpgradeProgressRequest, 4)
	taken := &linkv1alpha1.UpgradeProgressResponse{Reply: &linkv1alpha1.UpgradeProgressResponse_Taken{Taken: &linkv1alpha1.UpgradeProgressTaken{Stop: true,
		Pauses: linkv1alpha1.UpgradePauses_UPGRADE_PAUSES_EACH_STEP}}}
	cl := clientOf(t, upgradeHub{report: taken, got: got})
	started := time.UnixMicro(1_800_000_000_000_000)
	uid := "0f0e0d0c-0b0a-4908-8706-050403020100"
	p := UpgradeProgress{Request: upgA, Phase: UpgradePaused, Revision: 7, Machines: []UpgradeMachineStep{{Machine: "10.5.0.2", ControlPlane: true, State: "done",
		FromVersion: "v1.13.12", Started: started, InstalledDigest: "sha256:" + strings.Repeat("a", 64), NodeUID: uid,
		Gate: "etcdUnhealthy", GateMachine: "10.5.0.4", KubeProxyOff: "noImage", PutOff: true}},
		Next: &UpgradeStep{Machine: "10.5.0.3", Part: StepKubelet}}
	stop, pauses, err := cl.ReportUpgrade(context.Background(), 3, "s1", p)
	if err != nil || !stop || pauses != PausesEachStep {
		t.Fatalf("taken with stop: %v %v %v", stop, pauses, err)
	}
	req := <-got
	if req.GetEpoch() != 3 || req.GetStream() != "s1" || req.GetRequest() != upgA || req.GetPhase() != linkv1alpha1.UpgradePhase_UPGRADE_PHASE_PAUSED ||
		len(req.GetMachines()) != 1 || req.GetMachines()[0].GetFromVersion() != "v1.13.12" || req.GetMachines()[0].GetStartedMicros() != started.UnixMicro() ||
		!req.GetMachines()[0].GetControlPlane() || req.GetMachines()[0].GetInstalledDigest() != "sha256:"+strings.Repeat("a", 64) ||
		req.GetRevision() != 7 || req.GetMachines()[0].GetNodeUid() != uid ||
		req.GetMachines()[0].GetGate() != "etcdUnhealthy" || req.GetMachines()[0].GetGateMachine() != "10.5.0.4" ||
		req.GetMachines()[0].GetKubeProxyOff() != "noImage" || !req.GetMachines()[0].GetPutOff() ||
		req.GetNext().GetMachine() != "10.5.0.3" || req.GetNext().GetPart() != linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_KUBELET {
		t.Errorf("sent: %v", req)
	}
	end := UpgradeProgress{Request: upgA, Phase: UpgradeEnded, Reason: "refused", Refused: "schematicUnknown", Revision: 8}
	if _, _, err := cl.ReportUpgrade(context.Background(), 3, "s1", end); err != nil {
		t.Fatal(err)
	}
	if req := <-got; req.GetRefused() != "schematicUnknown" || req.GetReason() != "refused" || req.GetRevision() != 8 {
		t.Errorf("the refusal sent: %v", req)
	}
	// What this client does not send.
	for name, bad := range map[string]UpgradeProgress{
		"no phase":                    {Request: upgA, Revision: 1},
		"another id":                  {Request: "ar-000000000000000000000001", Phase: UpgradeRunning, Revision: 1},
		"a reason while it runs":      {Request: upgA, Phase: UpgradeRunning, Reason: "gateFailed", Revision: 1},
		"a reason of free text":       {Request: upgA, Phase: UpgradeEnded, Reason: "gate failed", Revision: 1},
		"no revision":                 {Request: upgA, Phase: UpgradeRunning},
		"a refusal word alone":        {Request: upgA, Phase: UpgradeEnded, Refused: "busy", Revision: 1},
		"a refusal word of free text": {Request: upgA, Phase: UpgradeEnded, Reason: "refused", Refused: "not one", Revision: 1},
		"a Node UID not one":          {Request: upgA, Phase: UpgradeRunning, Revision: 1, Machines: []UpgradeMachineStep{{Machine: "10.5.0.2", State: "draining", NodeUID: "node-1"}}},
		"a step while it runs":        {Request: upgA, Phase: UpgradeRunning, Revision: 1, Next: &UpgradeStep{Machine: "10.5.0.2", Part: StepMachine}},
		"a step of no part":           {Request: upgA, Phase: UpgradePaused, Revision: 1, Next: &UpgradeStep{Machine: "10.5.0.2", Part: "etcd"}},
	} {
		if _, _, err := cl.ReportUpgrade(context.Background(), 3, "s1", bad); !errors.Is(err, ErrBadAnswer) {
			t.Errorf("%s: %v", name, err)
		}
	}
	unknown := &linkv1alpha1.UpgradeProgressResponse{Reply: &linkv1alpha1.UpgradeProgressResponse_Unknown{Unknown: &linkv1alpha1.UpgradeUnknown{}}}
	if stop, _, err := clientOf(t, upgradeHub{report: unknown, got: got}).ReportUpgrade(context.Background(), 3, "s1", UpgradeProgress{Request: upgA, Phase: UpgradeRunning, Revision: 1}); !errors.Is(err, ErrUpgradeUnknown) || !stop {
		t.Errorf("unknown: %v %v", stop, err)
	}
	refusal := connect.NewError(connect.CodeInvalidArgument, errors.New("report"))
	refusal.Meta().Set(UpgradeStopHeader, "1")
	if stop, _, err := clientOf(t, upgradeHub{err: refusal, got: got}).ReportUpgrade(context.Background(), 3, "s1", UpgradeProgress{Request: upgA, Phase: UpgradeRunning, Revision: 1}); err == nil || !stop {
		t.Errorf("a refusal that asks to stop: %v %v", stop, err)
	}
}

// A build that runs upgrades of Kubernetes takes an offer of that kind,
// as such, and one that names an installer of none.
func TestAKubernetesOfferIsTakenByABuildThatRunsThem(t *testing.T) {
	kube := func(cfg *Config) { cfg.UpgradesKubernetes = true }
	offer := func(edit func(o *linkv1alpha1.UpgradeOffer)) *linkv1alpha1.ApplyPollResponse {
		o := &linkv1alpha1.UpgradeOffer{Request: upgA, Kind: linkv1alpha1.UpgradeKind_UPGRADE_KIND_KUBERNETES, ToVersion: "v1.37.3", DrainTimeoutSeconds: 600}
		edit(o)
		return &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_Upgrade{Upgrade: o}}
	}
	got, ok, err := clientOf(t, upgradeHub{resp: offer(func(*linkv1alpha1.UpgradeOffer) {})}, kube).Poll(context.Background(), 1, "s1", true, false)
	if err != nil || !ok || got.Upgrade == nil || !got.Upgrade.Kubernetes || got.Upgrade.ToVersion != "v1.37.3" {
		t.Errorf("kind kubernetes: %+v %v %v", got.Upgrade, ok, err)
	}
	got, ok, err = clientOf(t, upgradeHub{resp: offer(func(o *linkv1alpha1.UpgradeOffer) { o.Kind = linkv1alpha1.UpgradeKind_UPGRADE_KIND_TALOS })}, kube).Poll(context.Background(), 1, "s1", true, false)
	if err != nil || !ok || got.Upgrade == nil || got.Upgrade.Kubernetes {
		t.Errorf("kind talos: %+v %v %v", got.Upgrade, ok, err)
	}
	for name, edit := range map[string]func(o *linkv1alpha1.UpgradeOffer){
		"a schematic": func(o *linkv1alpha1.UpgradeOffer) {
			o.Schematic = "ce4c980550dd2ab1b17bbf2b08801c7eb59418eafe8f279833297925d67c7515"
		},
		"an acknowledgement": func(o *linkv1alpha1.UpgradeOffer) { o.SchematicOverride = true },
		"a kind not known":   func(o *linkv1alpha1.UpgradeOffer) { o.Kind = 7 },
	} {
		if got, ok, err := clientOf(t, upgradeHub{resp: offer(edit)}, kube).Poll(context.Background(), 1, "s1", true, false); !errors.Is(err, ErrBadAnswer) || ok {
			t.Errorf("%s: taken %+v %v %v", name, got.Upgrade, ok, err)
		}
	}
}

// The Hello says upgrade_requests only in the manage mode.
func TestUpgradesAreSaidOnlyInTheManageMode(t *testing.T) {
	said := make(chan *linkv1alpha1.HelloRequest, 2)
	h := helloHub{said: said}
	ca := newCA(t)
	chain, key, err := ca.IssueServer(nil, []net.IP{net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	path, handler := linkv1alpha1connect.NewAgentLinkHandler(h)
	mux := http.NewServeMux()
	mux.Handle(path, handler)
	hub := httptest.NewUnstartedServer(mux)
	hub.EnableHTTP2 = true
	hub.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: chain, PrivateKey: key}}, MinVersion: tls.VersionTLS13}
	hub.StartTLS()
	defer hub.Close()
	mem := &MemoryStore{}
	cl, err := New(Config{HubURL: hub.URL, HubCAPEM: ca.CertificatePEM(), ClusterID: "cl-1", Store: mem, UpgradesKubernetes: true, UpgradeSteps: true})
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	agentKey, der, _ := signed(t, ca, "cl-1", nil)
	if err := mem.Save(context.Background(), &Identity{Key: agentKey, Certificate: der}); err != nil {
		t.Fatal(err)
	}
	if ok, err := cl.Load(context.Background()); !ok || err != nil {
		t.Fatalf("load: %v %v", ok, err)
	}
	base := Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1, Upgrades: true}
	for _, manage := range []bool{false, true} {
		h := base
		h.Manage = manage
		sess, err := cl.Hello(context.Background(), h)
		if err != nil || !sess.UpgradeRequests {
			t.Fatalf("hello: %+v %v", sess, err)
		}
		if got := <-said; got.GetUpgradeRequests() != manage || got.GetUpgradeSchematic() != manage || got.GetUpgradeKubernetes() != manage || got.GetUpgradeSteps() != manage {
			t.Errorf("manage %v: said upgrade_requests %v, upgrade_schematic %v, upgrade_kubernetes %v, upgrade_steps %v", manage, got.GetUpgradeRequests(),
				got.GetUpgradeSchematic(), got.GetUpgradeKubernetes(), got.GetUpgradeSteps())
		}
	}
	// A build that does not run them never says upgrade_kubernetes, nor
	// upgrade_steps.
	cl.kubernetes, cl.steps = false, false
	hh := base
	hh.Manage = true
	if _, err := cl.Hello(context.Background(), hh); err != nil {
		t.Fatal(err)
	}
	if got := <-said; !got.GetUpgradeRequests() || got.GetUpgradeKubernetes() || got.GetUpgradeSteps() {
		t.Errorf("a build without them said upgrade_kubernetes %v, upgrade_steps %v", got.GetUpgradeKubernetes(), got.GetUpgradeSteps())
	}
}

// helloHub grants every Hello a session that says it takes upgrade
// requests, and keeps what the Hello said.
type helloHub struct {
	linkv1alpha1connect.UnimplementedAgentLinkHandler
	said chan *linkv1alpha1.HelloRequest
}

func (h helloHub) Hello(_ context.Context, req *connect.Request[linkv1alpha1.HelloRequest]) (*connect.Response[linkv1alpha1.HelloResponse], error) {
	h.said <- req.Msg
	return connect.NewResponse(&linkv1alpha1.HelloResponse{Reply: &linkv1alpha1.HelloResponse_Session{Session: &linkv1alpha1.Session{
		Epoch: 1, Resume: linkv1alpha1.Resume_RESUME_SNAPSHOT, UpgradeRequests: true}}}), nil
}

// Only the hub's word that it does not take what a read carries is a
// refusal of the read; anything else may be answered at the next try.
func TestARefusedImportReadIsKnownAsOne(t *testing.T) {
	m := &ConfigImportMachine{Machine: "10.0.0.1", Role: "worker", Text: "machine: {}\n"}
	for code, want := range map[connect.Code]bool{connect.CodeInvalidArgument: true, connect.CodeUnavailable: false, connect.CodeInternal: false} {
		err := clientOf(t, upgradeHub{err: connect.NewError(code, errors.New("read"))}).ConfigImportRead(context.Background(), 1, "s1", "ci-000000000000000000000001", m, 1)
		if err == nil || errors.Is(err, ErrImportRefused) != want {
			t.Errorf("%s: %v; a refusal: want %v", code, err, want)
		}
	}
}

func (h upgradeHub) ConfigImportRead(context.Context, *connect.Request[linkv1alpha1.ConfigImportReadRequest]) (*connect.Response[linkv1alpha1.ConfigImportReadResponse], error) {
	return nil, h.err
}
