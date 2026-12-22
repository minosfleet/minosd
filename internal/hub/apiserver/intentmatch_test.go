package apiserver

import (
	"context"
	"encoding/json"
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
	if _, err := h.said(in, matchedAt("10.5.0.2")); err != nil {
		t.Fatalf("an agent that does not say roles: %v", err)
	}
	if got, _ := h.linkIntent(); got.GetLayers()[0].GetMatch().GetResolved() != "" {
		t.Errorf("resolved on the word of an agent that does not hold roles: %q", got.GetLayers()[0].GetMatch().GetResolved())
	}
	if m := h.layerMatched("ly-k"); m == nil || m.State != server.IntentMatchAgentOutdated || len(m.MachineIds) != 0 {
		t.Errorf("the read after an agent that does not say roles: %+v", m)
	}
	if why := h.unresolvedDetail(); !strings.HasSuffix(why, "Update the agent") || !strings.Contains(why, "agent is older than this hub") {
		t.Errorf("the refusal after an agent that does not say roles: %q", why)
	}
	other := &linkv1alpha1.IntentMatchOutcome{Layer: "ly-k", State: linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_OTHER_ROLE, Machines: []string{"10.5.0.2"}}
	if err := h.saidRoles(in, other); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.linkIntent(); got.GetLayers()[0].GetMatch().GetResolved() != "" {
		t.Errorf("resolved on a machine of another role: %q", got.GetLayers()[0].GetMatch().GetResolved())
	}
	if why := h.unresolvedDetail(); !strings.Contains(why, "gives it the role worker") || !strings.Contains(why, "is not of that role") {
		t.Errorf("the refusal on a machine of another role: %q", why)
	}
	// On a described cluster the layer is written by the description: the
	// refusal points there.
	if err := h.db.Write(h.ctx, func(q store.Queries) error {
		return q.PutClusterDescription(h.ctx, store.ClusterDescription{ClusterID: "cl-1", ID: "ds-1", File: "cluster.yaml", Files: `[{"path":"cluster.yaml","text":""}]`,
			Version: 1, SavedByKind: "anonymous", Etag: "e"})
	}); err != nil {
		t.Fatal(err)
	}
	if why := h.unresolvedDetail(); !strings.Contains(why, "correct the description file and push it") || strings.Contains(why, "replace or delete") {
		t.Errorf("the refusal on a described cluster: %q", why)
	}
	if m := h.layerMatched("ly-k"); m == nil || m.State != server.IntentMatchOtherRole || len(m.MachineIds) != 1 || m.MachineIds[0] != h.ids[0] {
		t.Errorf("the read: %+v", m)
	}
	if err := h.saidRoles(in, matchedAt("10.5.0.3")); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.linkIntent(); got.GetLayers()[0].GetMatch().GetResolved() != "10.5.0.3" {
		t.Errorf("of the role it gives: resolved to %q", got.GetLayers()[0].GetMatch().GetResolved())
	} // An outdated agent on a described cluster: the description is right,
	// the agent is to be updated.
	if _, err := h.said(in, matchedAt("10.5.0.2")); err != nil {
		t.Fatal(err)
	}
	if why := h.unresolvedDetail(); !strings.HasSuffix(why, "Update the agent") || strings.Contains(why, "description") {
		t.Errorf("the refusal after an outdated agent on a described cluster: %q", why)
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
	if p, refused := resp.(server.CreateIntentLayer422ApplicationProblemPlusJSONResponse); !refused || p.Detail == nil || *p.Detail != matchWholeForm {
		t.Errorf("a match target on an intent of the whole form, not refused for its form: %#v", resp)
	}
}

// layerMatched is a layer's matched as the API reads it.
func (h *chosenHub) layerMatched(id string) *server.IntentLayerMatched {
	h.t.Helper()
	resp, err := h.s.GetIntentLayer(h.ctx, server.GetIntentLayerRequestObject{ClusterId: "cl-1", LayerId: id})
	if err != nil {
		h.t.Fatal(err)
	}
	l, ok := resp.(server.GetIntentLayer200JSONResponse)
	if !ok {
		h.t.Fatalf("the read of %s: %T", id, resp)
	}
	return l.Body.Matched
}

// unresolvedDetail is the detail of the 409 a request gets while a layer
// is unresolved.
func (h *chosenHub) unresolvedDetail() string {
	h.t.Helper()
	p, ok := h.create().(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse)
	if !ok || p.Conflict != server.ApplyConflictMachineLayerUnresolved || p.Detail == nil {
		h.t.Fatalf("a request with a layer unresolved: %#v", p)
	}
	return *p.Detail
}

// roleDescribed names n1 a worker with a layer of its own and a group.
const roleDescribed = `apiVersion: minosd.io/v1alpha1
kind: Cluster
metadata:
  name: roles
spec:
  endpoint: https://10.9.0.10:6443
  versions: {talos: v1.14.7, kubernetes: v1.36.3, contract: v1.14}
  base: imported
  machines:
    - {name: n1, match: {hostname: n1}, role: worker, groups: [gpu]}
  layers:
    - {to: {machine: n1}, file: m.yaml}
    - {to: {group: gpu}, file: g.yaml}
`

// The read of a description, which a token limited to the description
// may make, says each described machine its agent found of the other
// role, once, by the description's name: what `minosctl describe plan`
// says from it.
func TestTheDescriptionsReadSaysAMachineOfAnotherRole(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	h.describeRoles()
	read := func() []server.DescriptionRoleMismatch {
		t.Helper()
		r, err := h.s.GetClusterDescription(h.ctx, server.GetClusterDescriptionRequestObject{ClusterId: "cl-1"})
		if err != nil {
			t.Fatal(err)
		}
		d, ok := r.(server.GetClusterDescription200JSONResponse)
		if !ok || d.Body.RoleMismatches == nil {
			t.Fatalf("the read: %#v", r)
		}
		return *d.Body.RoleMismatches
	}
	if got := read(); len(got) != 0 {
		t.Errorf("before the agent said: %+v", got)
	}
	// Of base imported: its files reach by role as well as by name, and no
	// machine is said to be left out.
	if got := h.unmatchedNow(); got != nil {
		t.Errorf("a description of base imported names machines not matched: %q", got)
	}
	h.agentMatches(h.agentSays(true))
	in, _ := h.linkIntent()
	var outcomes []*linkv1alpha1.IntentMatchOutcome
	for _, l := range in.GetLayers() {
		if l.GetMatch() == nil {
			continue
		}
		if l.GetMatch().GetRole() != "worker" {
			t.Errorf("a described machine's layer to the agent: %v", l.GetMatch())
		}
		outcomes = append(outcomes, &linkv1alpha1.IntentMatchOutcome{Layer: l.GetId(), State: linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_OTHER_ROLE, Machines: []string{"10.5.0.2"}})
	}
	if len(outcomes) != 2 {
		t.Fatalf("the described machine's layers: %d, want 2", len(outcomes))
	}
	if err := h.saidRoles(in, outcomes...); err != nil {
		t.Fatal(err)
	}
	got := read()
	if len(got) != 1 || got[0].Name != "n1" || got[0].Described != server.Worker || got[0].Actual != server.Controlplane ||
		got[0].Match.Hostname == nil || *got[0].Match.Hostname != "n1" {
		t.Errorf("the read: %+v", got)
	}
	// Of the role the description gives: nothing to say.
	for _, o := range outcomes {
		o.State = linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_MATCHED
	}
	if err := h.saidRoles(in, outcomes...); err != nil {
		t.Fatal(err)
	}
	if got := read(); len(got) != 0 {
		t.Errorf("of its role: %+v", got)
	}
	// Files this hub now refuses: nothing read from them, nor from the
	// layers they rendered, is shown.
	for _, o := range outcomes {
		o.State = linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_OTHER_ROLE
	}
	if err := h.saidRoles(in, outcomes...); err != nil {
		t.Fatal(err)
	}
	if got := read(); len(got) != 1 {
		t.Fatalf("before the files are refused: %+v", got)
	}
	refused := "machine:\n  files:\n    - path: /k\n      op: create\n      content: |\n        -----BEGIN EC PRIVATE KEY-----\n        MHcCAQEEIOg=\n        -----END EC PRIVATE KEY-----\n"
	h.write(func(q store.Queries) error {
		row, err := q.GetClusterDescription(h.ctx, "cl-1")
		if err != nil {
			return err
		}
		files, err := json.Marshal([]storedFile{{Path: "cluster.yaml", Text: roleDescribed}, {Path: "m.yaml", Text: refused}, {Path: "g.yaml", Text: "machine: {}\n"}})
		if err != nil {
			return err
		}
		row.Files = string(files)
		return q.PutClusterDescription(h.ctx, row)
	})
	if got := read(); len(got) != 0 {
		t.Errorf("of files the hub refuses: %+v", got)
	}
}

// roleDescription is the files of roleDescribed.
func roleDescription() server.ClusterDescriptionWrite {
	text := func(v string) *string {
		s := "machine:\n  sysctls:\n    net.core.somaxconn: \"" + v + "\"\n"
		return &s
	}
	return server.ClusterDescriptionWrite{File: "cluster.yaml", Files: []server.DescriptionFile{
		{Path: "cluster.yaml", Text: ptr(roleDescribed)}, {Path: "m.yaml", Text: text("1")}, {Path: "g.yaml", Text: text("2")}}}
}

// describeRoles saves roleDescribed as cl-1's description.
func (h *chosenHub) describeRoles() {
	h.t.Helper()
	body := roleDescription()
	resp, err := h.s.CreateClusterDescription(h.ctx, server.CreateClusterDescriptionRequestObject{ClusterId: "cl-1", Body: &body})
	if err != nil {
		h.t.Fatal(err)
	}
	if _, ok := resp.(server.CreateClusterDescription201JSONResponse); !ok {
		h.t.Fatalf("create: %#v", resp)
	}
}

// A description kept by a hub that rendered no role: its machine's layers
// lack the role the files give. A push of the same files renders them
// again, under the same version of the description; a push after that
// changes nothing.
func TestTheSameFilesRenderAgainALayerWithoutItsRole(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	h.describeRoles()
	state := func() (intentVersion int64, roles []string) {
		h.t.Helper()
		h.write(func(q store.Queries) error {
			in, _, err := getIntent(h.ctx, q, "cl-1")
			if err != nil {
				return err
			}
			intentVersion = in.Version
			ls, err := q.ListIntentLayers(h.ctx, "cl-1")
			for _, l := range ls {
				if k, ok := intent.MatchOf(l.Target); ok {
					roles = append(roles, k.Role)
				}
			}
			return err
		})
		return intentVersion, roles
	}
	v0, roles := state()
	if strings.Join(roles, ",") != "worker,worker" {
		t.Fatalf("the rendering: %v", roles)
	}
	// As an earlier hub kept it.
	h.write(func(q store.Queries) error {
		ls, err := q.ListIntentLayers(h.ctx, "cl-1")
		if err != nil {
			return err
		}
		for _, l := range ls {
			if _, ok := intent.MatchOf(l.Target); ok {
				l.Target = strings.Replace(l.Target, `,"role":"worker"`, "", 1)
				if err := q.PutIntentLayer(h.ctx, l); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if _, roles := state(); strings.Join(roles, ",") != "," {
		t.Fatalf("as an earlier hub kept it: %v", roles)
	}
	push := func() int64 {
		h.t.Helper()
		body := roleDescription()
		resp, err := h.s.ReplaceClusterDescription(h.ctx, server.ReplaceClusterDescriptionRequestObject{ClusterId: "cl-1", Body: &body,
			Params: server.ReplaceClusterDescriptionParams{IfMatch: `"stale"`}})
		if err != nil {
			h.t.Fatal(err)
		}
		d, ok := resp.(server.ReplaceClusterDescription200JSONResponse)
		if !ok {
			h.t.Fatalf("the push: %#v", resp)
		}
		return d.Body.Version
	}
	if dv := push(); dv != 1 {
		t.Errorf("the same files gave description version %d", dv)
	}
	v1, roles := state()
	if strings.Join(roles, ",") != "worker,worker" || v1 != v0+1 {
		t.Errorf("after the push: intent version %d (was %d), roles %v", v1, v0, roles)
	}
	push()
	if v2, _ := state(); v2 != v1 {
		t.Errorf("a second push of the same files: intent version %d, want %d", v2, v1)
	}
}
