package apiserver

import (
	"errors"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/audit"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// checking is a hub whose cluster runs Kubernetes v1.36.7 and whose agent
// answers checks.
func checking(t *testing.T) *upFixture {
	t.Helper()
	f := newUpFixture(t)
	f.kubeView("v1.36.7")
	f.kubernetes, f.steps, f.checks = true, true, true
	f.hello(true)
	return f
}

func (f *upFixture) check(kind server.UpgradeKind, to string) server.UpgradeCheckRequest {
	f.t.Helper()
	resp, err := f.s.CreateUpgradeCheck(f.ctx, server.CreateUpgradeCheckRequestObject{ClusterId: "cl-1", Body: &server.UpgradeCheckRequestCreate{Kind: kind, ToVersion: to}})
	if err != nil {
		f.t.Fatal(err)
	}
	made, ok := resp.(server.CreateUpgradeCheck201JSONResponse)
	if !ok {
		f.t.Fatalf("not created: %+v", resp)
	}
	return made.Body
}

func (f *upFixture) checkNow(id string) server.UpgradeCheckRequest {
	f.t.Helper()
	resp, err := f.s.GetUpgradeCheck(f.ctx, server.GetUpgradeCheckRequestObject{ClusterId: "cl-1", Id: id})
	if err != nil {
		f.t.Fatal(err)
	}
	return server.UpgradeCheckRequest(resp.(server.GetUpgradeCheck200JSONResponse))
}

func (f *upFixture) mode(m string) {
	f.t.Helper()
	f.write(func(q store.Queries) error {
		_, err := q.SetClusterAgentMode(f.ctx, "cl-1", m, true, 0, 0, 0)
		return err
	})
}

func (f *upFixture) offeredCheck() (o *linkv1alpha1.UpgradeCheckOffer) {
	f.t.Helper()
	f.write(func(q store.Queries) (err error) {
		o, _, err = f.link.OfferCheck(f.ctx, q, "cl-1", f.epoch, f.clock)
		return err
	})
	return o
}

func (f *upFixture) answer(id string, edit func(r *linkv1alpha1.UpgradeCheckReportRequest)) (known bool, err error) {
	f.t.Helper()
	req := &linkv1alpha1.UpgradeCheckReportRequest{Epoch: uint64(f.epoch), Stream: "s1", Request: id}
	if edit != nil {
		edit(req)
	}
	err = f.db.Write(f.ctx, func(q store.Queries) (err error) {
		known, _, err = f.link.AnswerCheck(f.ctx, q, "cl-1", req, f.clock)
		return err
	})
	return known, err
}

func kubeFinding(kind, component, value string, machines ...string) *linkv1alpha1.UpgradeCheckFinding {
	return &linkv1alpha1.UpgradeCheckFinding{Kind: kind, Component: component, Value: value, Machines: machines}
}

// A check goes to the agent's session, is given again until it is answered,
// and its answer is read back with the machines named by their ids.
func TestACheckOfAnUpgradeGoesToTheAgentAndBack(t *testing.T) {
	f := checking(t)
	c := f.check(server.UpgradeKindKubernetes, "v1.37.3")
	if c.State != server.UpgradeCheckPending || len(f.woken) != 1 {
		t.Errorf("made %+v, woken %v", c, f.woken)
	}
	for range 2 {
		if o := f.offeredCheck(); o.GetRequest() != c.Id || o.GetToVersion() != "v1.37.3" || o.GetKind() != linkv1alpha1.UpgradeKind_UPGRADE_KIND_KUBERNETES || len(o.GetMachines()) != 0 {
			t.Fatalf("offered %v", o)
		}
	}
	if got := f.checkNow(c.Id); got.State != server.UpgradeCheckChecking {
		t.Errorf("given, it is %s", got.State)
	}
	known, err := f.answer(c.Id, func(r *linkv1alpha1.UpgradeCheckReportRequest) {
		r.Findings = []*linkv1alpha1.UpgradeCheckFinding{kubeFinding("flag", "kubelet", "cadvisor-port", upMachine, "10.5.0.99"), {Kind: "api", Value: "workloads.v1alpha2.scheduling.k8s.io", Objects: 3}}
		r.Manifests = []*linkv1alpha1.UpgradeCheckManifest{{Action: "change", Group: "apps", Kind: "DaemonSet", Namespace: "kube-system", Name: "kube-proxy"}, {Action: "create", Kind: "Secret", Namespace: "kube-system"}}
		r.ManifestsRead = true
	})
	if err != nil || !known {
		t.Fatalf("answered: %v %v", known, err)
	}
	got := f.checkNow(c.Id)
	if got.State != server.UpgradeCheckReady || got.RefusedBecause != nil || len(got.Findings) != 2 || !got.ManifestsRead || len(got.Manifests) != 2 ||
		got.ExpiresAt == nil || !got.ExpiresAt.Equal(f.clock.Add(time.Hour)) {
		t.Fatalf("read back %+v", got)
	}
	flag, api := got.Findings[0], got.Findings[1]
	if flag.Name != "flag/kubelet/cadvisor-port" || len(flag.Machines) != 2 || flag.Machines[0].MachineId == nil || *flag.Machines[0].MachineId != MachineID("cl-1", upMachine) || flag.Machines[1].MachineId != nil {
		t.Errorf("the flag: %+v", flag)
	}
	if api.Name != "api//workloads.v1alpha2.scheduling.k8s.io" || api.Component != nil || api.Objects == nil || *api.Objects != 3 {
		t.Errorf("the API: %+v", api)
	}
	if got.Manifests[1].Name != nil {
		t.Errorf("a Secret's name is shown: %+v", got.Manifests[1])
	}
	if o := f.offeredCheck(); o != nil {
		t.Errorf("offered after its answer: %v", o)
	}
	if known, err := f.answer(c.Id, nil); known || err != nil {
		t.Errorf("a second answer: %v %v", known, err)
	}
	// Its hour: a read says so before the sweep, and the sweep drops it.
	f.clock = f.clock.Add(time.Hour)
	if got := f.checkNow(c.Id); got.State != server.UpgradeCheckExpired || len(got.Findings)+len(got.Manifests) != 0 {
		t.Errorf("after an hour %+v", got)
	}
	if err := SweepUpgradeChecks(f.ctx, f.db, events.NewLog(10), f.clock); err != nil {
		t.Fatal(err)
	}
	f.write(func(q store.Queries) error {
		rows, err := q.ListUpgradeChecks(f.ctx, "cl-1")
		if len(rows) != 1 || rows[0].Answer.Valid || rows[0].State != "expired" {
			t.Errorf("after the sweep %+v", rows)
		}
		return err
	})
}

// A check is given only in the session whose Hello said that the agent
// answers them, and in the next one again; the answer of a session that did
// not get it is not taken.
func TestACheckIsOfItsSession(t *testing.T) {
	f := checking(t)
	id := f.check(server.UpgradeKindTalos, "v1.14.7").Id
	if o := f.offeredCheck(); o.GetRequest() != id || o.GetKind() != linkv1alpha1.UpgradeKind_UPGRADE_KIND_TALOS {
		t.Fatalf("offered %v", o)
	}
	// A poll of the session before this one, still on its way, is given nothing.
	f.epoch--
	if o := f.offeredCheck(); o != nil {
		t.Errorf("offered to a session that is over: %v", o)
	}
	f.epoch++
	// The owner took the manage mode back: the mode is read at each poll.
	f.mode(store.AgentObserve)
	if o := f.offeredCheck(); o != nil {
		t.Errorf("offered to an agent that observes: %v", o)
	}
	f.mode(store.AgentManage)
	f.checks = false
	f.hello(true)
	if o := f.offeredCheck(); o != nil {
		t.Errorf("offered to an agent that answers none: %v", o)
	}
	if known, err := f.answer(id, nil); known || err != nil {
		t.Errorf("the answer of a session it was not given in: %v %v", known, err)
	}
	resp, err := f.s.CreateUpgradeCheck(f.ctx, server.CreateUpgradeCheckRequestObject{ClusterId: "cl-1", Body: &server.UpgradeCheckRequestCreate{Kind: server.UpgradeKindTalos, ToVersion: "v1.14.7"}})
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := resp.(server.CreateUpgradeCheck409ApplicationProblemPlusJSONResponse); !ok || c.Conflict != server.UpgradeConflictAgentCannotCheck {
		t.Errorf("a check for an agent that answers none: %+v", resp)
	}
	f.checks = true
	f.hello(true)
	if o := f.offeredCheck(); o.GetRequest() != id {
		t.Errorf("not given in the next session: %v", o)
	}
	if known, err := f.answer(id, nil); !known || err != nil {
		t.Errorf("the next session's answer: %v %v", known, err)
	}
}

// A check nobody answers ends, by a read at once and by the sweep in the
// store; one the agent could not finish says so; an upgrade request given to
// the agent ends the rest.
func TestAnOpenCheckEnds(t *testing.T) {
	f := checking(t)
	id := f.check(server.UpgradeKindKubernetes, "v1.37.3").Id
	f.clock = f.clock.Add(UpgradeCheckLost - time.Second)
	if got := f.checkNow(id); got.State != server.UpgradeCheckPending {
		t.Errorf("before the bound %+v", got)
	}
	f.clock = f.clock.Add(time.Second)
	failed := func(what, id string, why server.UpgradeCheckFailure) {
		t.Helper()
		if got := f.checkNow(id); got.State != server.UpgradeCheckFailed || got.Failure == nil || *got.Failure != why {
			t.Errorf("%s: %+v, want %s", what, got, why)
		}
	}
	failed("past the bound", id, server.UpgradeCheckFailureAgentLost)
	if o := f.offeredCheck(); o != nil {
		t.Errorf("offered past the bound: %v", o)
	}

	f.kubeView("v1.36.7")
	late := f.check(server.UpgradeKindKubernetes, "v1.37.3").Id
	f.offeredCheck()
	if known, err := f.answer(late, func(r *linkv1alpha1.UpgradeCheckReportRequest) { r.TimedOut = true }); !known || err != nil {
		t.Fatal(known, err)
	}
	failed("timed out", late, server.UpgradeCheckFailureTimedOut)

	given, waits := f.check(server.UpgradeKindTalos, "v1.14.7").Id, f.check(server.UpgradeKindTalos, "v1.14.6").Id
	f.offeredCheck()
	f.created()
	if o := f.offered(); o == nil {
		t.Fatal("the request was not offered")
	}
	failed("given, then a request", given, server.UpgradeCheckFailureSuperseded)
	failed("waiting, then a request", waits, server.UpgradeCheckFailureSuperseded)
}

// An answer is held to the closed lists: nothing of one that is not is
// kept, and no Secret's name comes through.
func TestACheckAnswerIsHeldToItsLists(t *testing.T) {
	f := checking(t)
	id := f.check(server.UpgradeKindKubernetes, "v1.37.3").Id
	f.offeredCheck()
	type R = linkv1alpha1.UpgradeCheckReportRequest
	manifest := func(m *linkv1alpha1.UpgradeCheckManifest) func(r *R) {
		return func(r *R) { r.ManifestsRead, r.Manifests = true, []*linkv1alpha1.UpgradeCheckManifest{m} }
	}
	finding := func(fs ...*linkv1alpha1.UpgradeCheckFinding) func(r *R) {
		return func(r *R) { r.Findings = fs }
	}
	flag := func() *linkv1alpha1.UpgradeCheckFinding {
		return kubeFinding("flag", "kubelet", "cadvisor-port", upMachine)
	}
	for name, edit := range map[string]func(r *R){
		"a word off the list":            func(r *R) { r.Refused = "theyAreAllFine" },
		"a machine and no refusal":       func(r *R) { r.Machine = upMachine },
		"a machine that is no address":   func(r *R) { r.Refused, r.Machine = "configUnread", "node-1" },
		"a kind off the list":            finding(kubeFinding("image", "kubelet", "x", upMachine)),
		"a value of free text":           finding(kubeFinding("flag", "kubelet", "a b", upMachine)),
		"a flag of no component":         finding(kubeFinding("flag", "", "x", upMachine)),
		"a flag twice":                   finding(flag(), flag()),
		"a flag with objects":            finding(&linkv1alpha1.UpgradeCheckFinding{Kind: "flag", Component: "kubelet", Value: "x", Objects: 1}),
		"a flag on a name":               finding(kubeFinding("flag", "kubelet", "x", "node-1")),
		"an API without objects":         finding(kubeFinding("api", "", "a.v1.b")),
		"an API on a machine":            finding(&linkv1alpha1.UpgradeCheckFinding{Kind: "api", Value: "a.v1.b", Objects: 1, Machines: []string{upMachine}}),
		"an action off the list":         manifest(&linkv1alpha1.UpgradeCheckManifest{Action: "replace", Kind: "Service", Name: "x"}),
		"a Secret's name":                manifest(&linkv1alpha1.UpgradeCheckManifest{Action: "create", Kind: "Secret", Name: "bootstrap-token-abcdef"}),
		"a manifest without a name":      manifest(&linkv1alpha1.UpgradeCheckManifest{Action: "create", Kind: "ConfigMap"}),
		"a manifest's kind of two words": manifest(&linkv1alpha1.UpgradeCheckManifest{Action: "create", Kind: "Config Map", Name: "a"}),
		"a manifest's name of a space":   manifest(&linkv1alpha1.UpgradeCheckManifest{Action: "create", Kind: "ConfigMap", Name: " a"}),
		"a manifest's name of two lines": manifest(&linkv1alpha1.UpgradeCheckManifest{Action: "create", Kind: "ConfigMap", Name: "a\nb"}),
	} {
		if known, err := f.answer(id, edit); known || !errors.Is(err, content.ErrRefused) {
			t.Errorf("%s: %v %v", name, known, err)
		}
	}
	if got := f.checkNow(id); got.State != server.UpgradeCheckChecking {
		t.Errorf("after the refused answers it is %s", got.State)
	}
	// The check asked for last is given first, whatever is open before it:
	// its asker is the one who waits.
	for _, answer := range []func(r *R){func(r *R) { r.Refused = "unexpected" }, func(r *R) { r.Refused = "busy" },
		manifest(&linkv1alpha1.UpgradeCheckManifest{Action: "change", Group: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "our own role"})} {
		f.clock = f.clock.Add(time.Second)
		id := f.check(server.UpgradeKindKubernetes, "v1.37.3").Id
		if got := f.offeredCheck().GetRequest(); got != id {
			t.Fatalf("offered %s, the last asked for is %s", got, id)
		}
		if known, err := f.answer(id, answer); !known || err != nil {
			t.Fatalf("an answer the agent may give: %v %v", known, err)
		}
	}
	// A check of Talos finds nothing of Kubernetes.
	g := checking(t)
	id = g.check(server.UpgradeKindTalos, "v1.14.7").Id
	g.offeredCheck()
	if known, err := g.answer(id, finding(flag())); known || !errors.Is(err, content.ErrRefused) {
		t.Errorf("a finding on a check of Talos: %v %v", known, err)
	}
}

// What a request accepts reaches the agent, is read back, and stands in the
// audit log by name, one entry each; an agent that does not say it answers
// checks is never given such a request.
func TestAcceptedFindingsReachTheAgentAndTheAuditLog(t *testing.T) {
	f := checking(t)
	names := []string{"flag/kubelet/cadvisor-port", "api//workloads.v1alpha2.scheduling.k8s.io"}
	f.s.audit = audit.NewRecorder(f.db, events.NewLog(100), slog.New(slog.DiscardHandler))
	f.ctx = auth.WithPrincipal(f.ctx, &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{{Role: auth.Operator, Clusters: []string{"cl-1"}}}})
	accept := func(b *server.UpgradeRequestCreate) {
		kubeRequest("v1.37.3")(b)
		b.AcceptedFindings, b.BootstrapManifests = &names, ptr(server.BootstrapManifestsLeave)
	}
	f.checks = false
	f.hello(true)
	if c, ok := f.createWith(accept).(server.CreateUpgradeRequest409ApplicationProblemPlusJSONResponse); !ok || c.Conflict != server.UpgradeConflictAgentCannotCheck {
		t.Fatalf("made for an agent that takes none: %+v", c)
	}
	f.checks = true
	f.hello(true)
	made, ok := f.createWith(accept).(server.CreateUpgradeRequest201JSONResponse)
	if !ok || !slices.Equal(made.Body.AcceptedFindings, names) || made.Body.BootstrapManifests != server.BootstrapManifestsLeave {
		t.Fatalf("made %+v", made.Body)
	}
	f.checks = false
	f.hello(true)
	if o := f.offered(); o != nil {
		t.Errorf("given to a session that does not take them: %v", o)
	}
	f.checks = true
	f.hello(true)
	if o := f.offered(); !slices.Equal(o.GetAcceptedFindings(), names) || !o.GetLeaveManifests() {
		t.Errorf("offered %v", o)
	}
	var got []string
	f.write(func(q store.Queries) error {
		entries, err := q.ListAuditEvents(f.ctx, store.AuditFromStart(false, 20))
		for _, e := range entries {
			if e.Action == "acceptUpgradeFinding" && e.ResourceID.String == made.Body.Id && e.ActorID.String == "us-1" && e.Outcome == string(audit.OutcomeSuccess) {
				name, _, _ := strings.Cut(e.Reason.String, ", removed by v1.37.3")
				got = append(got, name)
			}
		}
		return err
	})
	slices.Sort(got)
	if want := slices.Sorted(slices.Values(names)); !slices.Equal(got, want) {
		t.Errorf("in the audit log %v, want %v", got, want)
	}
}

// The hub waits longer for an answer than the agent may take for one, with
// the sending. The agent's bound is read from its source: neither package
// imports the other.
func TestTheHubWaitsLongerThanACheckTakes(t *testing.T) {
	src, err := os.ReadFile("../../agent/run/upgradecheck.go")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`checkBound = (\d+) \* time\.Minute`).FindSubmatch(src)
	if m == nil {
		t.Fatal("no checkBound in the agent's source")
	}
	n, _ := strconv.Atoi(string(m[1]))
	if bound := time.Duration(n) * time.Minute; UpgradeCheckLost < bound+2*time.Minute {
		t.Errorf("the hub waits %s for a check of up to %s", UpgradeCheckLost, bound)
	}
	if !strings.HasPrefix(upgradeCheckPrefix, "uc") {
		t.Errorf("the id's prefix is %q", upgradeCheckPrefix)
	}
}
