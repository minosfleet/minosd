package run

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/ids"
	"github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// newApplyHubStand is newHubStand with the hub's apply requests and intent.
func newApplyHubStand(t *testing.T) *hubStand {
	t.Helper()
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	st, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	h := &hubStand{t: t, ca: ca, store: st, logs: &lockedBuffer{}, apply: true}
	t.Cleanup(func() { _ = st.Close() })
	h.addr = h.serve(0)
	return h
}

const hubIntent = "machine:\n  nodeLabels:\n    minosd.test/applied: \"yes\"\n"

// request records the intent and a pending apply request of it, with the
// cluster taking requests, as the API does: on the chosen machines, the two
// of newEngine when none is named, bound to what each was judged on.
func (h *hubStand) request(clusterID, id string, chosen ...string) {
	if len(chosen) == 0 {
		chosen = []string{"10.5.0.2", "10.5.0.3"}
	}
	judged := map[string]string{}
	for _, m := range chosen {
		judged[m] = strings.Repeat("a", 64)
	}
	machines, _ := json.Marshal(chosen)
	shown, _ := json.Marshal(judged)
	h.write(func(ctx context.Context, q store.Queries) error {
		if err := q.PutClusterIntent(ctx, store.ClusterIntent{ClusterID: clusterID, ID: "in-1", Patches: hubIntent, Version: 1,
			Digest: intentview.Digest(hubIntent), SavedByKind: "anonymous", Etag: "e", Form: "settings", Contract: "1.14"}); err != nil {
			return err
		}
		if _, err := q.SetClusterApply(ctx, clusterID, store.ApplyOnRequest); err != nil {
			return err
		}
		now := store.Micros(time.Now())
		r := store.ApplyRequest{ID: id, ClusterID: clusterID, IntentVersion: 1, IntentDigest: intentview.Digest(hubIntent),
			State: "pending", RequestedByKind: "user", RequestedByID: sql.NullString{String: "us-1", Valid: true}, CreatedAt: now, UpdatedAt: now, Machines: "[]",
			ChosenMachines: sql.NullString{String: string(machines), Valid: true}, Shown: sql.NullString{String: string(shown), Valid: true}}
		return q.InsertApplyRequest(ctx, r)
	})
}

func (h *hubStand) applyRequest(id string) store.ApplyRequest {
	var r store.ApplyRequest
	h.write(func(ctx context.Context, q store.Queries) (err error) {
		r, err = q.GetApplyRequest(ctx, id)
		return err
	})
	return r
}

func (h *hubStand) agentMode(clusterID string) string {
	var c store.Cluster
	h.write(func(ctx context.Context, q store.Queries) (err error) {
		c, err = q.GetCluster(ctx, clusterID)
		return err
	})
	return c.AgentMode
}

// hubRequest is an id as the API makes it.
var hubRequest = ids.New("ar")

// Over the hub's own link listener: an agent in the manage mode says so,
// takes the request, runs it with its engine (faked here) on the intent the
// hub holds, and the request ends done with every machine confirmed; what
// the hub kept of it is states and addresses, never the intent's text.
func TestARequestRunsOverTheLink(t *testing.T) {
	hub := newApplyHubStand(t)
	hub.cluster("cl-1")
	p := newPod(t, hub, "cl-1")
	e := newEngine()
	close(e.release)
	p.applier = e
	hub.request("cl-1", hubRequest)
	pr := p.run()
	p.eventually("the request is done", pr, func() bool { return hub.applyRequest(hubRequest).State == "done" })
	pr.end()
	if got := hub.agentMode("cl-1"); got != store.AgentManage {
		t.Errorf("the hub holds the agent's mode as %q", got)
	}
	r := hub.applyRequest(hubRequest)
	var steps []struct{ Machine, State string }
	if err := json.Unmarshal([]byte(r.Machines), &steps); err != nil || len(steps) != 2 || steps[0].State != "confirmed" || steps[1].State != "confirmed" {
		t.Errorf("the machines: %s", r.Machines)
	}
	if !r.SentAt.Valid || !r.StartedAt.Valid || !r.EndedAt.Valid {
		t.Errorf("the times of the request: %+v", r)
	}
	if e.count() != 1 || e.runs[0] != hubIntent {
		t.Errorf("the engine ran %d times on %q", e.count(), e.runs)
	}
	if strings.Contains(r.Machines, "nodeLabels") || strings.Contains(p.hub.logs.String(), "minosd.test/applied") {
		t.Error("the intent's text reached what the hub keeps or logs")
	}
}

// An agent that observes (the observe build: no engine) says so in its
// Hello; the hub fails the cluster's request and the agent runs nothing.
func TestAnObservingAgentsRequestFails(t *testing.T) {
	hub := newApplyHubStand(t)
	hub.cluster("cl-1")
	p := newPod(t, hub, "cl-1")
	hub.request("cl-1", hubRequest)
	pr := p.run()
	p.eventually("the request failed", pr, func() bool { return hub.applyRequest(hubRequest).State == "failed" })
	p.eventually("a published snapshot", pr, func() bool { return pr.agent.Status().Published >= 2 })
	pr.end()
	if r := hub.applyRequest(hubRequest); r.Reason.String != "agentObserves" {
		t.Errorf("the reason: %q", r.Reason.String)
	}
	if strings.Contains(p.logs.String(), "apply request was taken") {
		t.Error("an agent that observes took a request")
	}
}

// reportsOff is a link whose reports of a run carry a state off the list:
// the hub refuses them for what they carry.
type reportsOff struct{ Link }

func (r reportsOff) ReportApply(ctx context.Context, epoch uint64, stream string, p linkclient.ApplyProgress) (bool, error) {
	for i := range p.Machines {
		p.Machines[i].State = "keptAnyway"
	}
	return r.Link.ReportApply(ctx, epoch, stream, p)
}

// reportsOutOfForm is a link whose reports of a run carry a word that is
// not a word: the hub refuses them for their form.
type reportsOutOfForm struct{ Link }

func (r reportsOutOfForm) ReportApply(ctx context.Context, epoch uint64, stream string, p linkclient.ApplyProgress) (bool, error) {
	for i := range p.Machines {
		p.Machines[i].State = "two words"
	}
	return r.Link.ReportApply(ctx, epoch, stream, p)
}

// Over the hub's own link: a report the hub refuses, for what it carries
// or for its form, stops the run in the agent.
func TestARefusedReportStopsTheRunOverTheLink(t *testing.T) {
	for name, wrap := range map[string]func(Link) Link{
		"off the list": func(l Link) Link { return reportsOff{l} },
		"out of form":  func(l Link) Link { return reportsOutOfForm{l} },
	} {
		t.Run(name, func(t *testing.T) {
			hub := newApplyHubStand(t)
			hub.cluster("cl-1")
			p := newPod(t, hub, "cl-1")
			e := newEngine()
			p.applier, p.wrap = e, wrap
			hub.request("cl-1", hubRequest)
			pr := p.run()
			select {
			case err := <-e.ended:
				if err == nil {
					t.Error("the run ended without its context")
				}
			case <-time.After(20 * time.Second):
				t.Fatalf("a run whose reports the hub refuses was not stopped\nagent log:\n%s", p.logs)
			}
			pr.end()
		})
	}
}

// chooser is an engine that keeps to the machines it is given, as the real
// one does: each chosen machine confirmed, the others not chosen at the end.
type chooser struct {
	mu     sync.Mutex
	chosen [][]string
}

func (c *chooser) Apply(ctx context.Context, _ linkclient.Intent, chosen []string, progress func([]linkclient.MachineStep), proceed func(context.Context) error) ([]linkclient.MachineStep, string) {
	c.mu.Lock()
	c.chosen = append(c.chosen, chosen)
	c.mu.Unlock()
	var out []linkclient.MachineStep
	for _, m := range []string{"10.5.0.2", "10.5.0.3", "10.5.0.4"} {
		if !slices.Contains(chosen, m) {
			continue
		}
		if err := proceed(ctx); err != nil {
			return out, ""
		}
		out = append(out, linkclient.MachineStep{Machine: m, State: "confirmed", Started: time.Now(), Ended: time.Now()})
		progress(slices.Clone(out))
	}
	all := []linkclient.MachineStep{{Machine: "10.5.0.2", ControlPlane: true, State: "notChosen"}}
	for _, m := range []string{"10.5.0.3", "10.5.0.4"} {
		st := linkclient.MachineStep{Machine: m, State: "notChosen"}
		for _, o := range out {
			if o.Machine == m {
				st = o
			}
		}
		all = append(all, st)
	}
	return all, ""
}

// Over the hub's own link: a request limited to chosen machines reaches
// the engine with them, from an agent that said it takes such a request;
// the request ends done with the others not chosen.
func TestARequestOfChosenMachinesRunsOverTheLink(t *testing.T) {
	hub := newApplyHubStand(t)
	hub.cluster("cl-1")
	p := newPod(t, hub, "cl-1")
	e := &chooser{}
	p.applier = e
	hub.request("cl-1", hubRequest, "10.5.0.4")
	pr := p.run()
	p.eventually("the request is done", pr, func() bool { return hub.applyRequest(hubRequest).State == "done" })
	pr.end()
	var c store.Cluster
	hub.write(func(ctx context.Context, q store.Queries) (err error) {
		c, err = q.GetCluster(ctx, "cl-1")
		return err
	})
	if !c.AgentChooses {
		t.Error("the hub does not hold that the agent takes chosen machines")
	}
	e.mu.Lock()
	got := e.chosen
	e.mu.Unlock()
	if len(got) != 1 || !slices.Equal(got[0], []string{"10.5.0.4"}) {
		t.Errorf("the engine was given %v", got)
	}
	var steps []struct{ Machine, State string }
	r := hub.applyRequest(hubRequest)
	if err := json.Unmarshal([]byte(r.Machines), &steps); err != nil || len(steps) != 3 || steps[2].State != "confirmed" || steps[0].State != "notChosen" || steps[1].State != "notChosen" {
		t.Errorf("the machines: %s", r.Machines)
	}
}

// Over the hub's own link: an engine that reports a change of a machine
// the request does not name is refused, and the refusal stops its run.
func TestARunBeyondItsChosenMachinesIsStoppedOverTheLink(t *testing.T) {
	hub := newApplyHubStand(t)
	hub.cluster("cl-1")
	p := newPod(t, hub, "cl-1")
	e := newEngine()
	p.applier = e
	hub.request("cl-1", hubRequest, "10.5.0.3")
	pr := p.run()
	select {
	case err := <-e.ended:
		if err == nil {
			t.Error("the run ended without its context")
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("a run that changed a machine not chosen was not stopped\nagent log:\n%s", p.logs)
	}
	pr.end()
	if !strings.Contains(hub.logs.String(), "a machine that was not chosen reported in the run") {
		t.Errorf("the hub did not say which rule refused the report")
	}
}

// word tells the agents waiting on the newest hub of the stand that an
// apply request of the cluster was made or canceled, as the API does after
// its commit.
func (h *hubStand) word(clusterID string) {
	h.mu.Lock()
	srv := h.servers[len(h.servers)-1]
	h.mu.Unlock()
	srv.ApplyWord(clusterID)
}

// waitsAtTheHub waits until the agent's log shows a session that takes
// waits and has had time to take its mark and wait with it.
func (p *pod) waitsAtTheHub(pr *process) {
	p.t.Helper()
	p.eventually("a session that takes waits", pr, func() bool { return strings.Contains(p.logs.String(), `"applyWait":true`) })
	// The first wait takes a mark at once; the one after it is held.
	time.Sleep(300 * time.Millisecond)
}

// Over the hub's own link listener, with the agent's poll an hour apart: a
// request made and told is offered and taken within a second of the word.
func TestARequestIsTakenAtOnceOnTheHubsWord(t *testing.T) {
	hub := newApplyHubStand(t)
	hub.cluster("cl-1")
	p := newPod(t, hub, "cl-1")
	e := newEngine()
	close(e.release)
	p.applier, p.applyPoll = e, time.Hour
	pr := p.run()
	p.waitsAtTheHub(pr)
	hub.request("cl-1", hubRequest)
	time.Sleep(300 * time.Millisecond)
	if r := hub.applyRequest(hubRequest); r.State != "pending" {
		t.Fatalf("the request was taken without a word: %s", r.State)
	}
	told := time.Now()
	hub.word("cl-1")
	p.eventually("the request is taken", pr, func() bool { return e.count() == 1 })
	took := time.Since(told)
	p.eventually("the request is done", pr, func() bool { return hub.applyRequest(hubRequest).State == "done" })
	pr.end()
	t.Logf("the request was taken %s after the word", took)
	if took > time.Second {
		t.Errorf("the request was taken %s after the word", took)
	}
}

// Over the link: a cancel told while a run goes brings its stop at once,
// though the run's next report is an hour away.
func TestACancelReachesARunAtOnceOnTheHubsWord(t *testing.T) {
	hub := newApplyHubStand(t)
	hub.cluster("cl-1")
	p := newPod(t, hub, "cl-1")
	e := newEngine()
	p.applier, p.applyPoll = e, time.Hour
	hub.request("cl-1", hubRequest)
	pr := p.run()
	p.eventually("the run is applying the worker", pr, func() bool { return strings.Contains(hub.applyRequest(hubRequest).Machines, `"10.5.0.3"`) })
	p.waitsAtTheHub(pr)
	hub.write(func(ctx context.Context, q store.Queries) error {
		r, err := q.GetApplyRequest(ctx, hubRequest)
		if err != nil {
			return err
		}
		r.CancelRequested = true
		_, err = q.UpdateApplyRequest(ctx, r)
		return err
	})
	select {
	case err := <-e.ended:
		t.Fatalf("the run ended without a word: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	told := time.Now()
	hub.word("cl-1")
	select {
	case err := <-e.ended:
		took := time.Since(told)
		t.Logf("the stop reached the run %s after the word", took)
		if err == nil || took > time.Second {
			t.Errorf("the run ended %s after the word, with %v", took, err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the word did not bring the stop\nagent log:\n%s", p.logs)
	}
	pr.end()
}

// noWaits is the link of an agent of an earlier version: it never waits,
// because it does not know the session's field.
type noWaits struct{ Link }

func (n noWaits) Hello(ctx context.Context, h linkclient.Hello) (linkclient.Session, error) {
	s, err := n.Link.Hello(ctx, h)
	s.ApplyWait = false
	return s, err
}

func (n noWaits) ApplyWait(context.Context, uint64, string, uint64) (bool, uint64, error) {
	panic("an agent that does not know the call waited")
}

// An agent that does not wait (an earlier version) is served by its poll;
// a word for its cluster reaches nobody and changes nothing.
func TestAnAgentThatDoesNotWaitIsServedByItsPoll(t *testing.T) {
	hub := newApplyHubStand(t)
	hub.cluster("cl-1")
	p := newPod(t, hub, "cl-1")
	e := newEngine()
	close(e.release)
	p.applier = e
	p.wrap = func(l Link) Link { return noWaits{l} }
	pr := p.run()
	hub.word("cl-1")
	hub.request("cl-1", hubRequest)
	hub.word("cl-1")
	p.eventually("the request is done", pr, func() bool { return hub.applyRequest(hubRequest).State == "done" })
	pr.end()
}
