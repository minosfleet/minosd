package apiserver

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// matchTarget is the kept target of a layer that names its machine by
// keys, as ReadTarget keeps it.
func matchTarget(t *testing.T, raw string) string {
	t.Helper()
	var tg server.IntentLayerTarget
	if err := tg.UnmarshalJSON([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	read, bad := intent.ReadTarget(tg)
	if bad != "" {
		t.Fatalf("the target %s: %s", raw, bad)
	}
	return read.JSON
}

// withMatchLayer gives the chosen hub's intent a layer that names its
// machine by a host name.
func withMatchLayer(h *chosenHub, raw string) {
	h.t.Helper()
	target := matchTarget(h.t, raw)
	h.write(func(q store.Queries) error {
		return q.PutIntentLayer(h.ctx, store.IntentLayer{ID: "ly-k", ClusterID: "cl-1", Target: target,
			Patches: layerLabel("example.com/keys", "1"), SavedByKind: "anonymous", Etag: "e"})
	})
}

// agentMatches records that the session of epoch said it matches keys.
func (h *chosenHub) agentMatches(epoch int64) {
	h.t.Helper()
	h.write(func(q store.Queries) error { _, err := q.SetClusterAgentIntentMatch(h.ctx, "cl-1", epoch); return err })
}

// said is what the agent says of the cluster's match layers for the set
// in; changed when the hub holds another set.
func (h *chosenHub) said(in *linkv1alpha1.ClusterIntent, outcomes ...*linkv1alpha1.IntentMatchOutcome) (changed bool, err error) {
	h.t.Helper()
	write := IntentMatch(nil)
	err = h.db.Write(h.ctx, func(q store.Queries) error {
		var err error
		changed, _, err = write(h.ctx, q, "cl-1", &linkv1alpha1.IntentMatchRequest{IntentVersion: in.GetVersion(), IntentDigest: in.GetDigest(), Outcomes: outcomes}, h.clock)
		return err
	})
	return changed, err
}

// saidRoles is said, from an agent that holds each layer to the role it
// gives.
func (h *chosenHub) saidRoles(in *linkv1alpha1.ClusterIntent, outcomes ...*linkv1alpha1.IntentMatchOutcome) error {
	h.t.Helper()
	write := IntentMatch(nil)
	return h.db.Write(h.ctx, func(q store.Queries) error {
		_, _, err := write(h.ctx, q, "cl-1", &linkv1alpha1.IntentMatchRequest{IntentVersion: in.GetVersion(), IntentDigest: in.GetDigest(), Outcomes: outcomes, Roles: true}, h.clock)
		return err
	})
}

func matchedAt(addr string) *linkv1alpha1.IntentMatchOutcome {
	return &linkv1alpha1.IntentMatchOutcome{Layer: "ly-k", State: linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_MATCHED, Machines: []string{addr}}
}

// A layer that names its machine by keys reaches only an agent that said
// it matches keys, with its keys and no address until the agent says which
// machine they match; then with that machine's address while the view has
// it. What the agent said is of the keys it was said for: new keys are
// matched anew. Until then, and while the keys match none or several, no
// apply request is made on the intent.
func TestAMatchLayerIsResolvedByWhatTheAgentSaid(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3", "10.5.0.4")
	withMatchLayer(h, `{"kind":"match","match":{"hostname":"node-1","mac":"AA-BB-CC-00-00-01"}}`)
	e := h.agentSays(true)
	if in, _ := h.linkIntent(); in != nil {
		t.Fatalf("an intent with a match layer to an agent that does not match keys: %v", in)
	}
	if p, ok := h.create().(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse); !ok || p.Conflict != server.ApplyConflictAgentCannotLayer {
		t.Fatalf("a request for an agent that does not match keys: %#v", p)
	}
	h.agentMatches(e)
	in, _ := h.linkIntent()
	if len(in.GetLayers()) != 1 {
		t.Fatalf("the intent: %v", in)
	}
	m := in.GetLayers()[0].GetMatch()
	if m.GetHostname() != "node-1" || m.GetMac() != "aa:bb:cc:00:00:01" || m.GetResolved() != "" || in.GetLayers()[0].GetRank() != 3 {
		t.Errorf("the match layer before the agent said: %v", in.GetLayers()[0])
	}
	if p, ok := h.create().(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse); !ok || p.Conflict != server.ApplyConflictMachineLayerUnresolved {
		t.Fatalf("a request before the agent matched: %#v", h.create())
	}

	if changed, err := h.said(in, matchedAt("10.5.0.3")); changed || err != nil {
		t.Fatalf("the agent's match: %v %v", changed, err)
	}
	in, _ = h.linkIntent()
	if got := in.GetLayers()[0].GetMatch().GetResolved(); got != "10.5.0.3" {
		t.Errorf("resolved to %q, want 10.5.0.3", got)
	}
	made := h.made(h.create())
	// A later session that takes layers and does not say it matches keys
	// is offered nothing, and the request fails for it.
	e2 := h.agentSays(true)
	var o *linkv1alpha1.ApplyOffer
	h.write(func(q store.Queries) (err error) { o, _, err = h.link.Offer(h.ctx, q, "cl-1", e2, h.clock); return err })
	if o != nil {
		t.Fatalf("offered to a session that does not match keys: %v", o)
	}
	if got := h.read(made.Id); got.Reason == nil || *got.Reason != server.ApplyReasonAgentCannotLayer {
		t.Errorf("the request after the offer: %s %v, want %s", got.State, got.Reason, server.ApplyReasonAgentCannotLayer)
	}
	h.agentMatches(e2)

	// Several, or none: no address, no request.
	for _, o := range []*linkv1alpha1.IntentMatchOutcome{
		{Layer: "ly-k", State: linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_SEVERAL, Machines: []string{"10.5.0.3", "10.5.0.4"}},
		{Layer: "ly-k", State: linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_NONE},
		{Layer: "ly-k", State: linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_UNREAD},
		matchedAt("10.5.0.9"), // a machine the view does not have
	} {
		if _, err := h.said(in, o); err != nil {
			t.Fatal(err)
		}
		if got, _ := h.linkIntent(); got.GetLayers()[0].GetMatch().GetResolved() != "" {
			t.Errorf("%v: resolved to %q", o, got.GetLayers()[0].GetMatch().GetResolved())
		}
		if p, ok := h.create().(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse); !ok || p.Conflict != server.ApplyConflictMachineLayerUnresolved {
			t.Errorf("%v: a request was taken", o)
		}
	}

	// New keys: what was said of the old ones is no answer.
	if _, err := h.said(in, matchedAt("10.5.0.3")); err != nil {
		t.Fatal(err)
	}
	h.write(func(q store.Queries) error {
		l, err := q.GetIntentLayer(h.ctx, "cl-1", "ly-k")
		if err != nil {
			return err
		}
		l.Target = matchTarget(t, `{"kind":"match","match":{"hostname":"node-2"}}`)
		return q.PutIntentLayer(h.ctx, l)
	})
	if got, _ := h.linkIntent(); got.GetLayers()[0].GetMatch().GetResolved() != "" {
		t.Errorf("new keys resolved by what was said of the old: %q", got.GetLayers()[0].GetMatch().GetResolved())
	}
}

// What the agent says is held to the set it names and to the set's match
// layers: another version is not kept (changed), and a layer missing,
// named twice by the link's form, of another kind or a machine not named
// by an address is refused.
func TestWhatTheAgentSaysOfMatchesIsHeldToTheSet(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	withLayers(h)
	withMatchLayer(h, `{"kind":"match","match":{"serial":"SN-1"}}`)
	h.agentMatches(h.agentSays(true))
	in, _ := h.linkIntent()
	old := &linkv1alpha1.ClusterIntent{Version: in.GetVersion(), Digest: "sha256:" + "0000000000000000000000000000000000000000000000000000000000000000"}
	if changed, err := h.said(old, matchedAt("10.5.0.3")); !changed || err != nil {
		t.Errorf("another set: changed=%v %v", changed, err)
	}
	for name, outcomes := range map[string][]*linkv1alpha1.IntentMatchOutcome{
		"none":            nil,
		"a role layer":    {{Layer: "ly-r", State: linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_NONE}},
		"a machine layer": {matchedAt("10.5.0.3"), {Layer: "ly-m", State: linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_NONE}},
		"not an address":  {matchedAt("node-1")},
		"not canonical":   {matchedAt("::ffff:10.5.0.3")},
	} {
		if _, err := h.said(in, outcomes...); !errors.Is(err, content.ErrRefused) {
			t.Errorf("%s: %v, want refused", name, err)
		}
	}
	var rows []store.IntentMatch
	if err := h.db.Read(h.ctx, func(q store.Queries) (err error) { rows, err = q.ListIntentMatches(h.ctx, "cl-1"); return err }); err != nil || len(rows) != 0 {
		t.Errorf("a refused or changed match was kept: %v %v", rows, err)
	}
}

// The layer's read says what the agent last said of its keys, with the
// machine's id; unknown before it said anything of these keys.
func TestALayersReadSaysWhatItsKeysMatch(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	withMatchLayer(h, `{"kind":"match","match":{"address":"10.5.0.3"}}`)
	h.agentMatches(h.agentSays(true))
	read := func() *server.IntentLayerMatched {
		t.Helper()
		resp, err := h.s.GetIntentLayer(h.ctx, server.GetIntentLayerRequestObject{ClusterId: "cl-1", LayerId: "ly-k"})
		if err != nil {
			t.Fatal(err)
		}
		l, ok := resp.(server.GetIntentLayer200JSONResponse)
		if !ok {
			t.Fatalf("the read: %#v", resp)
		}
		return l.Body.Matched
	}
	if m := read(); m == nil || m.State != server.IntentMatchUnknown || len(m.MachineIds) != 0 {
		t.Errorf("before the agent said: %+v", m)
	}
	in, _ := h.linkIntent()
	if _, err := h.said(in, matchedAt("10.5.0.3")); err != nil {
		t.Fatal(err)
	}
	if m := read(); m == nil || m.State != server.IntentMatchMatched || len(m.MachineIds) != 1 || m.MachineIds[0] != h.ids[1] || m.At == nil {
		t.Errorf("after the agent said: %+v", m)
	}
	if _, err := h.said(in, &linkv1alpha1.IntentMatchOutcome{Layer: "ly-k", State: linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_SEVERAL, Machines: []string{"10.5.0.3", "10.5.0.4", "10.5.0.5"}}); err != nil {
		t.Fatal(err)
	}
	if m := read(); m == nil || m.State != server.IntentMatchSeveral || len(m.MachineIds) != 3 || m.MachineIds[0] != h.ids[1] {
		t.Errorf("several: %+v", m)
	}
	// New keys: what was said of the old ones is not read as theirs.
	h.write(func(q store.Queries) error {
		l, err := q.GetIntentLayer(h.ctx, "cl-1", "ly-k")
		if err != nil {
			return err
		}
		l.Target = matchTarget(t, `{"kind":"match","match":{"address":"10.5.0.2"}}`)
		return q.PutIntentLayer(h.ctx, l)
	})
	if m := read(); m == nil || m.State != server.IntentMatchUnknown || len(m.MachineIds) != 0 {
		t.Errorf("new keys read with the old keys' match: %+v", m)
	}
}

// A layer that gives the role of its machine (a description's machine
// layer, described as a worker): the agent is given the role; what an
// agent that does not say roles says of it is refused and not kept; a
// machine of the other role (a control plane) resolves the layer to none,
// so no apply request is made, and the layer's read says otherRole with
// that machine; the role it gives resolves it.
func TestAMatchLayerThatGivesARoleIsResolvedOnlyOnThatRole(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	withMatchLayer(h, `{"kind":"match","match":{"hostname":"n1"},"role":"worker"}`)
	h.agentMatches(h.agentSays(true))
	in, _ := h.linkIntent()
	if got := in.GetLayers()[0].GetMatch(); got.GetRole() != "worker" || got.GetHostname() != "n1" {
		t.Fatalf("the layer to the agent: %v", got)
	}
	if _, err := h.said(in, matchedAt("10.5.0.2")); !errors.Is(err, content.ErrRefused) {
		t.Errorf("an agent that does not say roles: %v, want refused", err)
	}
	if got, _ := h.linkIntent(); got.GetLayers()[0].GetMatch().GetResolved() != "" {
		t.Errorf("resolved on the word of an agent that does not hold roles: %q", got.GetLayers()[0].GetMatch().GetResolved())
	}
	other := &linkv1alpha1.IntentMatchOutcome{Layer: "ly-k", State: linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_OTHER_ROLE, Machines: []string{"10.5.0.2"}}
	if err := h.saidRoles(in, other); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.linkIntent(); got.GetLayers()[0].GetMatch().GetResolved() != "" {
		t.Errorf("resolved on a machine of another role: %q", got.GetLayers()[0].GetMatch().GetResolved())
	}
	if p, ok := h.create().(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse); !ok || p.Conflict != server.ApplyConflictMachineLayerUnresolved {
		t.Errorf("a request on a machine of another role: %#v", p)
	}
	resp, err := h.s.GetIntentLayer(h.ctx, server.GetIntentLayerRequestObject{ClusterId: "cl-1", LayerId: "ly-k"})
	if err != nil {
		t.Fatal(err)
	}
	l, _ := resp.(server.GetIntentLayer200JSONResponse)
	if m := l.Body.Matched; m == nil || m.State != server.IntentMatchOtherRole || len(m.MachineIds) != 1 || m.MachineIds[0] != h.ids[0] {
		t.Errorf("the read: %+v", m)
	}
	if err := h.saidRoles(in, matchedAt("10.5.0.3")); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.linkIntent(); got.GetLayers()[0].GetMatch().GetResolved() != "10.5.0.3" {
		t.Errorf("of the role it gives: resolved to %q", got.GetLayers()[0].GetMatch().GetResolved())
	}
}

// rawTarget is a target as a client sends it, JSON and all.
func rawTarget(t *testing.T, raw string) server.IntentLayerTarget {
	t.Helper()
	var tg server.IntentLayerTarget
	if err := tg.UnmarshalJSON([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	return tg
}

// A layer that names its machine by keys is kept with its keys in one
// form, and read with matched unknown until the agent says. A machine's
// SMBIOS UUID is refused by name, as is a key the contract does not name
// (never dropped), a placeholder serial, no key at all, and any match
// target on an intent of the whole form.
func TestAMatchTargetIsKeptInOneFormAndRefusesTheUUID(t *testing.T) {
	ctx := context.Background()
	s, db := layersHub(t)
	got := hubLayer(t, s, "cl-1", server.IntentLayerWrite{Target: rawTarget(t, `{"kind":"match","match":{"mac":"AA-BB-CC-00-00-01","address":"::ffff:10.5.0.3"}}`), Patches: "machine: {}\n"})
	if js, _ := got.Target.MarshalJSON(); string(js) != `{"kind":"match","match":{"address":"10.5.0.3","mac":"aa:bb:cc:00:00:01"}}` {
		t.Errorf("kept as %s", js)
	}
	if got.Matched == nil || got.Matched.State != server.IntentMatchUnknown {
		t.Errorf("matched on create: %+v", got.Matched)
	}
	withRole := hubLayer(t, s, "cl-1", server.IntentLayerWrite{Target: rawTarget(t, `{"role":"controlplane","match":{"hostname":"cp-1"},"kind":"match"}`), Patches: "machine: {}\n"})
	if js, _ := withRole.Target.MarshalJSON(); string(js) != `{"kind":"match","match":{"hostname":"cp-1"},"role":"controlplane"}` {
		t.Errorf("with a role, kept as %s", js)
	}
	for what, raw := range map[string]string{
		"the UUID":            `{"kind":"match","match":{"uuid":"4c4c4544-0042-3510-8051-c7c04f4b3232"}}`,
		"the UUID beside":     `{"kind":"match","match":{"hostname":"w-1","uuid":"4c4c4544-0042-3510-8051-c7c04f4b3232"}}`,
		"an unknown key":      `{"kind":"match","match":{"hostname":"w-1","rack":"r1"}}`,
		"a placeholder":       `{"kind":"match","match":{"serial":"To Be Filled By O.E.M."}}`,
		"no key":              `{"kind":"match","match":{}}`,
		"a field beside":      `{"kind":"match","match":{"hostname":"w-1"},"machineId":"mc-1"}`,
		"a key not a text":    `{"kind":"match","match":{"hostname":7}}`,
		"a role off the list": `{"kind":"match","match":{"hostname":"w-1"},"role":"init"}`,
		"a role alone":        `{"kind":"match","match":{},"role":"worker"}`,
	} {
		w := server.IntentLayerWrite{Target: rawTarget(t, raw), Patches: "machine: {}\n"}
		resp, err := s.CreateIntentLayer(ctx, server.CreateIntentLayerRequestObject{ClusterId: "cl-1", Body: &w})
		if err != nil {
			t.Fatal(err)
		}
		p, refused := resp.(server.CreateIntentLayer422ApplicationProblemPlusJSONResponse)
		if !refused {
			t.Errorf("%s: %T", what, resp)
			continue
		}
		if what == "the UUID" && (p.Detail == nil || !strings.Contains(*p.Detail, "UUID")) {
			t.Errorf("the UUID refused without saying why: %+v", p)
		}
	}
	// An intent of the whole form takes no match target.
	if err := db.Write(ctx, func(q store.Queries) error {
		cur, err := q.GetClusterIntent(ctx, "cl-2")
		if errors.Is(err, store.ErrNotFound) {
			cur = store.ClusterIntent{ClusterID: "cl-2", ID: "in-2", Version: 1, SavedByKind: "anonymous", Etag: "e"}
		} else if err != nil {
			return err
		}
		cur.Form = string(server.IntentFormWhole)
		return q.PutClusterIntent(ctx, cur)
	}); err != nil {
		t.Fatal(err)
	}
	w := server.IntentLayerWrite{Target: rawTarget(t, `{"kind":"match","match":{"hostname":"w-1"}}`), Patches: "machine: {}\n"}
	resp, err := s.CreateIntentLayer(ctx, server.CreateIntentLayerRequestObject{ClusterId: "cl-2", Body: &w})
	if err != nil {
		t.Fatal(err)
	}
	if p, refused := resp.(server.CreateIntentLayer422ApplicationProblemPlusJSONResponse); !refused || p.Detail == nil || !strings.Contains(*p.Detail, "patches form only") {
		t.Errorf("a match target on an intent of the whole form, not refused for its form: %#v", resp)
	}
}
