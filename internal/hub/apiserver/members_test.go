package apiserver

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/intent/validate"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/intentanswer"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// genDescribed names the chosen hub's two machines by their host names,
// with their roles, over Talos's base; its one layer is for the workers.
const genDescribed = `apiVersion: minosd.io/v1alpha1
kind: Cluster
metadata:
  name: gen
spec:
  endpoint: https://10.9.0.10:6443
  versions: {talos: v1.14.7, kubernetes: v1.36.3, contract: v1.14}
  base: generated
  machines:
    - {name: cp-0, match: {hostname: node-0}, role: controlplane}
    - {name: wk-1, match: {hostname: node-1}, role: worker}
  layers:
    - {to: {role: worker}, file: w.yaml}
`

func genDescription() server.ClusterDescriptionWrite {
	w := "machine:\n  sysctls:\n    net.core.somaxconn: \"2048\"\n"
	return server.ClusterDescriptionWrite{File: "cluster.yaml", Files: []server.DescriptionFile{
		{Path: "cluster.yaml", Text: ptr(genDescribed)}, {Path: "w.yaml", Text: &w}}}
}

// describeGenerated pushes genDescribed as cl-1's first description.
func (h *chosenHub) describeGenerated() server.CreateClusterDescriptionResponseObject {
	h.t.Helper()
	body := genDescription()
	resp, err := h.s.CreateClusterDescription(h.ctx, server.CreateClusterDescriptionRequestObject{ClusterId: "cl-1", Body: &body})
	if err != nil {
		h.t.Fatal(err)
	}
	return resp
}

// agentBuildsMembers is a Hello of an agent that takes layers, matches
// keys and members, and builds the settings form; it returns the epoch.
func (h *chosenHub) agentBuildsMembers(members bool) int64 {
	h.t.Helper()
	epoch := h.agentSays(true)
	h.agentMatches(epoch)
	h.write(func(q store.Queries) error {
		if _, err := q.SetClusterAgentIntentSettings(h.ctx, "cl-1", epoch); err != nil {
			return err
		}
		var said int64
		if members {
			said = epoch
		}
		_, err := q.SetClusterAgentIntentMembers(h.ctx, "cl-1", said)
		return err
	})
	return epoch
}

// membersSaid is what an agent that says roles says of the members of the
// set in.
func (h *chosenHub) membersSaid(in *linkv1alpha1.ClusterIntent, roles bool, members ...*linkv1alpha1.IntentMatchOutcome) error {
	h.t.Helper()
	write := IntentMatch(nil)
	return h.db.Write(h.ctx, func(q store.Queries) error {
		_, _, err := write(h.ctx, q, "cl-1", &linkv1alpha1.IntentMatchRequest{IntentVersion: in.GetVersion(), IntentDigest: in.GetDigest(), Members: members, Roles: roles}, h.clock)
		return err
	})
}

func memberAt(id, addr string) *linkv1alpha1.IntentMatchOutcome {
	return &linkv1alpha1.IntentMatchOutcome{Layer: id, State: linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_MATCHED, Machines: []string{addr}}
}

func memberNone(id string) *linkv1alpha1.IntentMatchOutcome {
	return &linkv1alpha1.IntentMatchOutcome{Layer: id, State: linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_NONE}
}

// unmatchedNow is the described machines matched to none, as the
// description's read says: "name state" of each; nil when it gives no list.
func (h *chosenHub) unmatchedNow() []string {
	h.t.Helper()
	resp, err := h.s.GetClusterDescription(h.ctx, server.GetClusterDescriptionRequestObject{ClusterId: "cl-1"})
	if err != nil {
		h.t.Fatal(err)
	}
	r, ok := resp.(server.GetClusterDescription200JSONResponse)
	if !ok {
		h.t.Fatalf("the description's read: %#v", resp)
	}
	if r.Body.Unmatched == nil {
		return nil
	}
	out := []string{}
	for _, u := range *r.Body.Unmatched {
		out = append(out, u.Name+" "+string(u.State))
	}
	return out
}

// coveredNow is the machines the cluster's intent covers, as its read
// says.
func (h *chosenHub) coveredNow() []string {
	h.t.Helper()
	resp, err := h.s.GetClusterIntent(h.ctx, server.GetClusterIntentRequestObject{ClusterId: "cl-1"})
	if err != nil {
		h.t.Fatal(err)
	}
	r, ok := resp.(server.GetClusterIntent200JSONResponse)
	if !ok || r.Body.MachineIds == nil {
		h.t.Fatalf("the intent's read: %#v", resp)
	}
	return *r.Body.MachineIds
}

func (h *chosenHub) intentRow() store.ClusterIntent {
	h.t.Helper()
	var row store.ClusterIntent
	h.write(func(q store.Queries) (err error) {
		row, _, err = getIntent(h.ctx, q, "cl-1")
		return err
	})
	return row
}

// A description of base generated is saved as an intent of the settings
// form over its contract, its machines as members by keys and role, no
// list of machines: it covers the machines the agent matched the members
// to, read when asked. It goes only to an agent that matches members; an
// agent's word is held to the intent's members, each once; an agent that
// does not say roles matches none; deleting the description keeps what is
// matched then.
func TestADescriptionOfBaseGeneratedCoversTheMachinesItsMembersMatch(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	// No session yet: the push is taken.
	if r, ok := h.describeGenerated().(server.CreateClusterDescription201JSONResponse); !ok {
		t.Fatalf("the push: %#v", r)
	}
	row := h.intentRow()
	var members []struct{ ID string }
	if err := json.Unmarshal([]byte(row.Members), &members); err != nil {
		t.Fatal(err)
	}
	if row.Form != string(server.IntentFormSettings) || row.Contract != "1.14" || row.CoversBy != store.CoversMatch || row.MachineIds.Valid ||
		len(members) != 2 || members[0].ID != "cp-0" || members[1].ID != "wk-1" {
		t.Fatalf("the intent saved: form %q contract %q covers by %q ids %v members %s", row.Form, row.Contract, row.CoversBy, row.MachineIds, row.Members)
	}
	if got := h.coveredNow(); len(got) != 0 {
		t.Errorf("covered before the agent said: %v", got)
	}
	if got := h.unmatchedNow(); !slices.Equal(got, []string{"cp-0 unknown", "wk-1 unknown"}) {
		t.Errorf("not matched before the agent said: %q", got)
	}

	epoch := h.agentBuildsMembers(false)
	if in, _ := h.linkIntent(); in != nil {
		t.Fatalf("given to an agent that does not match members: %v", in)
	}
	h.write(func(q store.Queries) error {
		_, err := q.SetClusterAgentIntentMembers(h.ctx, "cl-1", epoch)
		return err
	})
	in, _ := h.linkIntent()
	if in == nil || len(in.GetMembers()) != 2 || in.GetMembers()[0].GetId() != "cp-0" || in.GetMembers()[0].GetMatch().GetHostname() != "node-0" ||
		in.GetMembers()[0].GetMatch().GetRole() != "controlplane" || in.GetMembers()[1].GetMatch().GetResolved() != "" {
		t.Fatalf("the intent as given: %v", in)
	}

	// Each member once, and no other.
	for name, said := range map[string][]*linkv1alpha1.IntentMatchOutcome{
		"one of two":      {memberAt("cp-0", "10.5.0.2")},
		"another member":  {memberAt("cp-0", "10.5.0.2"), memberAt("wk-9", "10.5.0.3")},
		"a layer's place": nil,
	} {
		if name == "a layer's place" {
			// Said as layers' outcomes, members are no answer.
			write := IntentMatch(nil)
			err := h.db.Write(h.ctx, func(q store.Queries) error {
				_, _, err := write(h.ctx, q, "cl-1", &linkv1alpha1.IntentMatchRequest{IntentVersion: in.GetVersion(), IntentDigest: in.GetDigest(),
					Outcomes: []*linkv1alpha1.IntentMatchOutcome{memberAt("cp-0", "10.5.0.2"), memberAt("wk-1", "10.5.0.3")}, Roles: true}, h.clock)
				return err
			})
			if !errors.Is(err, content.ErrRefused) {
				t.Errorf("%s: %v, want a refusal", name, err)
			}
			continue
		}
		if err := h.membersSaid(in, true, said...); !errors.Is(err, content.ErrRefused) {
			t.Errorf("%s: %v, want a refusal", name, err)
		}
	}

	if err := h.membersSaid(in, true, memberAt("cp-0", "10.5.0.2"), memberNone("wk-1")); err != nil {
		t.Fatal(err)
	}
	if got := h.coveredNow(); !slices.Equal(got, []string{h.ids[0]}) {
		t.Errorf("covered with one member matched: %v, want %v", got, h.ids[:1])
	}
	if got := h.unmatchedNow(); !slices.Equal(got, []string{"wk-1 none"}) {
		t.Errorf("not matched with one member matched: %q", got)
	}
	if in, _ = h.linkIntent(); in.GetMembers()[0].GetMatch().GetResolved() != "10.5.0.2" || in.GetMembers()[1].GetMatch().GetResolved() != "" {
		t.Errorf("resolved: %v", in.GetMembers())
	}
	// An agent that does not say roles matched keys alone: no member is
	// held to a machine.
	if err := h.membersSaid(in, false, memberAt("cp-0", "10.5.0.2"), memberAt("wk-1", "10.5.0.3")); err != nil {
		t.Fatal(err)
	}
	if got := h.coveredNow(); len(got) != 0 {
		t.Errorf("covered from an agent that does not say roles: %v", got)
	}
	if err := h.membersSaid(in, true, memberAt("cp-0", "10.5.0.2"), memberAt("wk-1", "10.5.0.3")); err != nil {
		t.Fatal(err)
	}
	want := slices.Sorted(slices.Values(h.ids))
	if got := h.coveredNow(); !slices.Equal(got, want) {
		t.Errorf("covered with both matched: %v, want %v", got, want)
	}
	if got := h.unmatchedNow(); got == nil || len(got) != 0 {
		t.Errorf("not matched with both matched: %#v", got)
	}

	// Deleted, the description leaves its intent covering what is matched
	// now, as an import's list.
	resp, err := h.s.DeleteClusterDescription(h.ctx, server.DeleteClusterDescriptionRequestObject{ClusterId: "cl-1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := resp.(server.DeleteClusterDescription204Response); !ok {
		t.Fatalf("the delete: %#v", resp)
	}
	after := h.intentRow()
	if after.Version != row.Version+1 || after.CoversBy != store.CoversImport || after.Members != "[]" || after.Form != string(server.IntentFormSettings) {
		t.Errorf("the intent after the delete: version %d (was %d) covers by %q members %s form %q", after.Version, row.Version, after.CoversBy, after.Members, after.Form)
	}
	if got := h.coveredNow(); !slices.Equal(got, want) {
		t.Errorf("covered after the delete: %v, want %v", got, want)
	}
}

// Deleted while the agent has said nothing, the description leaves its
// intent covering no machine, never every machine.
func TestADescriptionDeletedBeforeAnyMatchLeavesNoMachineCovered(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	if r, ok := h.describeGenerated().(server.CreateClusterDescription201JSONResponse); !ok {
		t.Fatalf("the push: %#v", r)
	}
	if _, err := h.s.DeleteClusterDescription(h.ctx, server.DeleteClusterDescriptionRequestObject{ClusterId: "cl-1"}); err != nil {
		t.Fatal(err)
	}
	after := h.intentRow()
	if after.CoversBy != store.CoversImport || !after.MachineIds.Valid || after.MachineIds.String != "[]" {
		t.Errorf("the intent after the delete: covers by %q, ids %v", after.CoversBy, after.MachineIds)
	}
}

// A push of base generated is refused while the cluster's last session
// did not say that its agent builds the settings form and matches members;
// it is taken once the session says both.
func TestAPushOfBaseGeneratedWaitsForAnAgentThatBuildsIt(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	refused := func(when string) {
		t.Helper()
		p, ok := h.describeGenerated().(server.CreateClusterDescription409ApplicationProblemPlusJSONResponse)
		if !ok || p.Type == nil || *p.Type != settingsNotBuiltType {
			t.Fatalf("%s: %#v, want %s", when, p, settingsNotBuiltType)
		}
	}
	h.agentSays(true)
	refused("an agent that said neither")
	h.agentBuildsMembers(false)
	refused("an agent that builds the form and does not match members")
	epoch := h.agentBuildsMembers(true)
	h.write(func(q store.Queries) error { _, err := q.SetClusterAgentIntentSettings(h.ctx, "cl-1", 0); return err })
	refused("an agent that matches members and does not build the form")
	epoch = h.agentBuildsMembers(true)
	// A word of an earlier session is no word of the last one.
	h.agentSays(true)
	refused("an agent whose words were of the session before")
	h.write(func(q store.Queries) error {
		sess, err := q.GetLinkSession(h.ctx, "cl-1")
		if err != nil {
			return err
		}
		epoch = sess.Epoch
		if _, err := q.SetClusterAgentIntentSettings(h.ctx, "cl-1", epoch); err != nil {
			return err
		}
		_, err = q.SetClusterAgentIntentMembers(h.ctx, "cl-1", epoch)
		return err
	})
	if r, ok := h.describeGenerated().(server.CreateClusterDescription201JSONResponse); !ok {
		t.Fatalf("the push to an agent that builds it: %#v", r)
	}
}

// An apply of an intent of described machines is made only for an agent
// that matches members, and offered only while every chosen machine is
// the one a member is matched to now.
func TestAnApplyOfDescribedMachinesReachesOnlyMatchedMembers(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	if r, ok := h.describeGenerated().(server.CreateClusterDescription201JSONResponse); !ok {
		t.Fatalf("the push: %#v", r)
	}
	epoch := h.agentBuildsMembers(true)
	in, _ := h.linkIntent()
	if err := h.membersSaid(in, true, memberAt("cp-0", "10.5.0.2"), memberAt("wk-1", "10.5.0.3")); err != nil {
		t.Fatal(err)
	}
	version := h.intentRow().Version
	for _, id := range h.ids {
		h.write(func(q store.Queries) error {
			return q.PutIntentReport(h.ctx, store.IntentReport{MachineID: id, ClusterID: "cl-1", IntentVersion: version, IntentDigest: in.GetDigest(),
				TalosVersion: "v1.14.5", ReportedAt: store.Micros(h.clock), Paths: "[]"})
		})
	}
	tries := 0
	create := func() server.CreateApplyRequestResponseObject {
		t.Helper()
		var resp server.CreateApplyRequestResponseObject
		body := &server.ApplyRequestCreate{IntentVersion: version}
		for range 2 {
			tries++
			key := "k-" + t.Name() + "-" + strconv.Itoa(tries)
			var err error
			if resp, err = h.s.CreateApplyRequest(h.ctx, server.CreateApplyRequestRequestObject{ClusterId: "cl-1", Body: body,
				Params: server.CreateApplyRequestParams{IdempotencyKey: &key}}); err != nil {
				t.Fatal(err)
			}
			p, ok := resp.(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse)
			if !ok || p.Conflict != server.ApplyConflictWarningsNotAcknowledged || p.Warnings == nil {
				break
			}
			body.AcknowledgedWarnings = p.Warnings
		}
		return resp
	}

	// Without the agent's word of members, no request.
	h.write(func(q store.Queries) error { _, err := q.SetClusterAgentIntentMembers(h.ctx, "cl-1", 0); return err })
	if p, ok := create().(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse); !ok || p.Conflict != server.ApplyConflictAgentCannotLayer {
		t.Fatalf("a request for an agent that does not match members: %#v", p)
	}
	h.write(func(q store.Queries) error {
		_, err := q.SetClusterAgentIntentMembers(h.ctx, "cl-1", epoch)
		return err
	})
	made := h.made(create())
	if made.MachineIds == nil || len(*made.MachineIds) != 2 {
		t.Fatalf("the request's machines: %v", made.MachineIds)
	}
	offer := func() (*linkv1alpha1.ApplyOffer, string) {
		t.Helper()
		var (
			o   *linkv1alpha1.ApplyOffer
			why string
		)
		h.write(func(q store.Queries) error {
			r, err := q.GetApplyRequest(h.ctx, made.Id)
			if err != nil {
				return err
			}
			c, err := q.GetCluster(h.ctx, "cl-1")
			if err != nil {
				return err
			}
			o, why, err = h.link.offerOf(h.ctx, q, c, r, epoch)
			return err
		})
		return o, why
	}
	if o, why := offer(); o == nil || why != "" {
		t.Fatalf("not offered while both members are matched: %v %q", o, why)
	}
	// The worker's keys now match none: the intent is the same set, and
	// the request is not offered.
	if err := h.membersSaid(in, true, memberAt("cp-0", "10.5.0.2"), memberNone("wk-1")); err != nil {
		t.Fatal(err)
	}
	if o, why := offer(); o != nil || why != string(server.ApplyReasonMachineLayerUnresolved) {
		t.Errorf("offered after a chosen machine's member matched none: %v %q", o, why)
	}
	// Nor to a session that did not say it matches members.
	if err := h.membersSaid(in, true, memberAt("cp-0", "10.5.0.2"), memberAt("wk-1", "10.5.0.3")); err != nil {
		t.Fatal(err)
	}
	h.write(func(q store.Queries) error { _, err := q.SetClusterAgentIntentMembers(h.ctx, "cl-1", 0); return err })
	if o, why := offer(); o != nil || why != string(server.ApplyReasonAgentCannotLayer) {
		t.Errorf("offered to a session that does not match members: %v %q", o, why)
	}
}

// A request of the settings form is refused for a machine whose Talos line
// is older than the intent's contract, or not known yet.
func TestAnApplyOfTheSettingsFormRefusesAMachineOlderThanItsContract(t *testing.T) {
	for talos, want := range map[string]string{"v1.13.4": "older than the intent's contract", "": "is not known yet"} {
		h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
		h.putSettings(settingsText, "1.14")
		h.write(func(q store.Queries) error {
			m, err := q.GetMachine(h.ctx, h.ids[1])
			if err != nil {
				return err
			}
			var doc server.Machine
			if err := json.Unmarshal([]byte(m.Doc), &doc); err != nil {
				return err
			}
			doc.Versions.Talos = talos
			b, err := json.Marshal(doc)
			if err != nil {
				return err
			}
			m.Doc = string(b)
			return q.UpsertMachine(h.ctx, m)
		})
		p, ok := h.create().(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse)
		if !ok || p.Conflict != server.ApplyConflictIntentRefused || p.Detail == nil || !strings.Contains(*p.Detail, want) || !strings.Contains(*p.Detail, h.ids[1]) {
			t.Errorf("Talos %q: %#v, want a refusal that says %q of %s", talos, p, want, h.ids[1])
		}
		// Left out, the machine is no reason to refuse.
		if p, ok := h.create(h.ids[0]).(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse); ok && p.Conflict == server.ApplyConflictIntentRefused {
			t.Errorf("Talos %q: a request of the other machine refused: %v", talos, *p.Detail)
		}
	}
}

// A description is checked against the lines this hub validates; each is
// a contract the agents build Talos's base for, so that an intent saved
// from one is one an agent can build.
func TestEveryValidatedLineIsAContractTheAgentsBuild(t *testing.T) {
	for _, line := range validate.Lines() {
		if !validContract(line) {
			t.Errorf("the hub validates descriptions for %s, and the agents build no base for it", line)
		}
	}
}

// A description of base generated kept by an earlier hub in the patches
// form is saved again, in the settings form with its members, on the next
// push of the same files; a push after that changes nothing.
func TestTheSameFilesOfBaseGeneratedAreSavedAgainInTheSettingsForm(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	if r, ok := h.describeGenerated().(server.CreateClusterDescription201JSONResponse); !ok {
		t.Fatalf("the push: %#v", r)
	}
	// As an earlier hub kept it.
	h.write(func(q store.Queries) error {
		row, _, err := getIntent(h.ctx, q, "cl-1")
		if err != nil {
			return err
		}
		row.Form, row.Contract, row.CoversBy, row.Members = string(server.IntentFormPatches), "", store.CoversImport, "[]"
		return q.PutClusterIntent(h.ctx, row)
	})
	v0 := h.intentRow().Version
	push := func() {
		t.Helper()
		body := genDescription()
		resp, err := h.s.ReplaceClusterDescription(h.ctx, server.ReplaceClusterDescriptionRequestObject{ClusterId: "cl-1", Body: &body,
			Params: server.ReplaceClusterDescriptionParams{IfMatch: `"stale"`}})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := resp.(server.ReplaceClusterDescription200JSONResponse); !ok {
			t.Fatalf("the push: %#v", resp)
		}
	}
	push()
	row := h.intentRow()
	if row.Version != v0+1 || row.Form != string(server.IntentFormSettings) || row.CoversBy != store.CoversMatch || !strings.Contains(row.Members, `"cp-0"`) {
		t.Errorf("after the push: version %d (was %d) form %q covers by %q members %s", row.Version, v0, row.Form, row.CoversBy, row.Members)
	}
	push()
	if again := h.intentRow(); again.Version != row.Version {
		t.Errorf("a second push of the same files saved version %d", again.Version)
	}
}

// Members are in the set's digest: a set without them is named as before,
// and one whose members' keys or roles change is another set.
func TestMembersAreInTheSetsDigest(t *testing.T) {
	text := "machine: {}\n"
	if got := intent.SetDigest(text, nil, nil, nil); got != intent.Digest(text) {
		t.Errorf("a set without members or layers: %s, want the text's digest", got)
	}
	cp := intent.SetMember{ID: "cp-0", Target: `{"kind":"match","match":{"hostname":"node-0"},"role":"controlplane"}`}
	wk := cp
	wk.Target = strings.Replace(cp.Target, "controlplane", "worker", 1)
	with := intent.SetDigest(text, nil, nil, []intent.SetMember{cp})
	if with == intent.Digest(text) || with == intent.SetDigest(text, nil, nil, []intent.SetMember{wk}) {
		t.Errorf("the members are not in the digest: %s", with)
	}
}

// A thousand described machines, each by a host name of 63 characters and
// a name of 63, fit with their addresses in what the agent reads of an
// intent at once.
func TestAThousandDescribedMachinesFitTheAgentsRead(t *testing.T) {
	members := make([]intent.SetMember, 1000)
	for i := range members {
		host := fmt.Sprintf("%s%04d", strings.Repeat("h", 59), i)
		members[i] = intent.SetMember{ID: fmt.Sprintf("%s%04d", strings.Repeat("m", 59), i),
			Target: matchTarget(t, `{"kind":"match","match":{"hostname":"`+host+`"},"role":"controlplane"}`)}
	}
	b, err := json.Marshal(members)
	if err != nil {
		t.Fatal(err)
	}
	set, err := setOf(store.ClusterIntent{ClusterID: "cl-1", Version: 1, Form: string(server.IntentFormSettings), Contract: "1.14",
		CoversBy: store.CoversMatch, Members: string(b)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	out, _, err := set.linkSet(nil)
	if err != nil {
		t.Fatal(err)
	}
	size := intentanswer.Bound(out)
	t.Logf("a thousand members take %d bytes of the %d an agent reads", size, intentanswer.MaxBytes)
	if size > intentanswer.MaxBytes {
		t.Errorf("a thousand members take %d bytes, more than the %d an agent reads", size, intentanswer.MaxBytes)
	}
	// The bound counts each member resolved to the longest address.
	if wide := size - intentanswer.Size(out); wide < len(members)*intentanswer.LongestAddress {
		t.Errorf("the bound adds %d bytes for the members' addresses, fewer than %d", wide, len(members)*intentanswer.LongestAddress)
	}
}

// An apply of an intent of the settings form, as one saved from a
// description of base generated, names each path it returns to Talos's
// base (its report marks it talosDefault) with returnsToDefault, and waits
// for a person to acknowledge it; a path a layer sets is not one, nor a
// document a part states, nor any path of an intent of the whole form.
func TestAnApplyOfADescriptionNamesWhatGoesBackToTalossDefaults(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	if r, ok := h.describeGenerated().(server.CreateClusterDescription201JSONResponse); !ok {
		t.Fatalf("the push: %#v", r)
	}
	epoch := h.agentBuildsMembers(true)
	in, _ := h.linkIntent()
	if err := h.membersSaid(in, true, memberAt("cp-0", "10.5.0.2"), memberAt("wk-1", "10.5.0.3")); err != nil {
		t.Fatal(err)
	}
	var layer string
	h.write(func(q store.Queries) error {
		ls, err := q.ListIntentLayers(h.ctx, "cl-1")
		if len(ls) > 0 {
			layer = ls[0].ID
		}
		return err
	})
	if layer == "" {
		t.Fatal("the description saved no layer")
	}
	// Each machine reports against the set as it is now: none, then the
	// worker a path of the base and one of the layer.
	reportAll := func() intentSet {
		t.Helper()
		var set intentSet
		h.write(func(q store.Queries) (err error) {
			set, _, err = readIntentSet(h.ctx, q, "cl-1")
			return err
		})
		// As the hub keeps a checked report: talosDefault where no part
		// gives a value.
		entries := map[string][]server.IntentPathResult{h.ids[0]: {}, h.ids[1]: {
			{Document: "v1alpha1", Path: "machine.sysctls.a", State: server.IntentDiffers, TalosDefault: ptr(true)},
			{Document: "v1alpha1", Path: "machine.sysctls.b", State: server.IntentDiffers, LayerId: &layer},
			{Document: "v1alpha1", Path: "machine.time.servers", State: server.IntentDiffers, LayerId: &layer, TalosDefault: ptr(true)},
			{Document: "ExtensionServiceConfig/foo", State: server.IntentAbsent},
		}}
		for id, e := range entries {
			b, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			h.write(func(q store.Queries) error {
				return q.PutIntentReport(h.ctx, store.IntentReport{MachineID: id, ClusterID: "cl-1", IntentVersion: set.Version, IntentDigest: set.digest,
					TalosVersion: "v1.14.5", ReportedAt: store.Micros(h.clock), Paths: string(b)})
			})
		}
		return set
	}
	named := func(set intentSet) (paths []string, word bool) {
		t.Helper()
		var lines []server.ApplyWarningsLine
		h.write(func(q store.Queries) (err error) {
			lines, err = wholeSetWarnings(h.ctx, q, set, h.clock)
			return err
		})
		for _, l := range lines {
			word = word || slices.Contains(l.Warnings, server.ApplyWarningReturnsToDefault)
			for _, p := range l.Paths {
				if slices.Contains(p.Warnings, server.ApplyWarningReturnsToDefault) {
					paths = append(paths, pathText(p.Path))
				}
			}
		}
		return paths, word
	}
	set := reportAll()
	if paths, word := named(set); !word || !slices.Equal(paths, []string{"machine.sysctls.a", "machine.time.servers"}) {
		t.Errorf("the paths back to Talos's default: %v (the word %v), want the paths no part gives a value", paths, word)
	}
	key := "k-" + t.Name()
	resp, err := h.s.CreateApplyRequest(h.ctx, server.CreateApplyRequestRequestObject{ClusterId: "cl-1", Body: &server.ApplyRequestCreate{IntentVersion: set.Version},
		Params: server.CreateApplyRequestParams{IdempotencyKey: &key}})
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := resp.(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse); !ok || p.Conflict != server.ApplyConflictWarningsNotAcknowledged ||
		p.Warnings == nil || !slices.Contains(*p.Warnings, server.ApplyWarningReturnsToDefault) {
		t.Errorf("a request without the word acknowledged: %#v", resp)
	} else {
		// Acknowledged, the request is made, names the word, and its
		// offer carries it to the agent.
		key2 := key + "-ack"
		resp, err = h.s.CreateApplyRequest(h.ctx, server.CreateApplyRequestRequestObject{ClusterId: "cl-1",
			Body:   &server.ApplyRequestCreate{IntentVersion: set.Version, AcknowledgedWarnings: p.Warnings},
			Params: server.CreateApplyRequestParams{IdempotencyKey: &key2}})
		if err != nil {
			t.Fatal(err)
		}
		made := h.made(resp)
		if !slices.Contains(made.AcknowledgedWarnings, server.ApplyWarningReturnsToDefault) {
			t.Errorf("the request made acknowledges %v; want returnsToDefault among them", made.AcknowledgedWarnings)
		}
		h.write(func(q store.Queries) error {
			r, err := q.GetApplyRequest(h.ctx, made.Id)
			if err != nil {
				return err
			}
			c, err := q.GetCluster(h.ctx, "cl-1")
			if err != nil {
				return err
			}
			o, why, err := h.link.offerOf(h.ctx, q, c, r, epoch)
			if err != nil {
				return err
			}
			if o == nil || !slices.Contains(o.GetAcknowledgedWarnings(), string(server.ApplyWarningReturnsToDefault)) {
				t.Errorf("the offer: %v %q; want returnsToDefault among its acknowledged words", o, why)
			}
			return nil
		})
	}

	// Deleting the description keeps the intent over the machines matched
	// then: it is still Talos's base and the layers, and says so.
	row := h.intentRow()
	ids, err := json.Marshal(h.ids)
	if err != nil {
		t.Fatal(err)
	}
	row.CoversBy, row.Members, row.MachineIds = store.CoversImport, "[]", sql.NullString{String: string(ids), Valid: true}
	h.write(func(q store.Queries) error { return q.PutClusterIntent(h.ctx, row) })
	if paths, word := named(reportAll()); !word || !slices.Equal(paths, []string{"machine.sysctls.a", "machine.time.servers"}) {
		t.Errorf("the intent kept after the delete: %v (the word %v)", paths, word)
	}
	// An intent of the whole form is the machines' configuration, not
	// Talos's base: no path of it goes back to a default.
	row.Patches, row.Form, row.Contract = "", string(server.IntentFormWhole), ""
	h.write(func(q store.Queries) error { return q.PutClusterIntent(h.ctx, row) })
	if paths, word := named(reportAll()); word || len(paths) > 0 {
		t.Errorf("an intent of the whole form says returnsToDefault: %v", paths)
	}
}

// pushText pushes genDescribed with the workers' layer given as cl-1's first
// description: whether it was saved, or why not.
func (h *chosenHub) pushText(layer string) (saved bool, problems []server.DescriptionProblemPart) {
	h.t.Helper()
	body := genDescription()
	body.Files[1].Text = &layer
	resp, err := h.s.CreateClusterDescription(h.ctx, server.CreateClusterDescriptionRequestObject{ClusterId: "cl-1", Body: &body})
	if err != nil {
		h.t.Fatal(err)
	}
	switch r := resp.(type) {
	case server.CreateClusterDescription201JSONResponse:
		return true, nil
	case server.CreateClusterDescription422ApplicationProblemPlusJSONResponse:
		return false, *r.Problems
	}
	h.t.Fatalf("the push: %#v", resp)
	return false, nil
}

// A description of base generated is saved only when the hub then gives
// the agent the intent it renders: what settings never carry is refused
// with the layer's file, and nothing is saved.
func TestAKeptDescriptionOfBaseGeneratedIsGivenToTheAgent(t *testing.T) {
	for layer, want := range map[string]string{
		"machine:\n  sysctls:\n    net.core.somaxconn: \"2048\"\n":                "",
		"machine:\n  install:\n    image: ghcr.io/siderolabs/installer:v1.14.7\n": "machine.install.image",
		"cluster:\n  controlPlane:\n    endpoint: https://10.9.0.10:6443\n":       "identity",
		"machine:\n  nodeLabels:\n    example.com/old:\n      $patch: delete\n":   "",
		"machine:\n  kubelet:\n    nodeIP:\n      validSubnets: [10.0.0.0/8]\n":   "",
	} {
		h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
		h.agentBuildsMembers(true)
		before := h.intentRow().Version
		saved, ps := h.pushText(layer)
		if want == "" {
			if in, _ := h.linkIntent(); !saved || in == nil {
				t.Errorf("saved %v, given to the agent %v (%v):\n%s", saved, in != nil, ps, layer)
			}
			continue
		}
		if saved || len(ps) != 1 || ps[0].Where == nil || !strings.Contains(*ps[0].Where, "(w.yaml)") || !strings.Contains(ps[0].What, want) {
			t.Errorf("saved %v, problems %+v, want one of w.yaml that says %q", saved, ps, want)
		}
		if got := h.intentRow().Version; got != before {
			t.Errorf("a refused push left version %d of the intent, was %d", got, before)
		}
	}
}

// An intent this hub refuses, kept by an earlier one, is given to no
// agent, so its machines are never matched: an apply says that the hub
// refuses it and where to correct it, not that the agent has yet to match.
func TestAnApplyOfARefusedDescribedIntentDoesNotSayToWait(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	h.agentBuildsMembers(true)
	if r, ok := h.describeGenerated().(server.CreateClusterDescription201JSONResponse); !ok {
		t.Fatalf("the push: %#v", r)
	}
	// As an earlier hub kept it.
	h.write(func(q store.Queries) error {
		ls, err := q.ListIntentLayers(h.ctx, "cl-1")
		if err != nil {
			return err
		}
		for _, l := range ls {
			l.Patches = "machine:\n  install:\n    image: ghcr.io/siderolabs/installer:v1.14.7\n"
			if err := q.PutIntentLayer(h.ctx, l); err != nil {
				return err
			}
		}
		return nil
	})
	if in, _ := h.linkIntent(); in != nil {
		t.Fatal("the agent is given an intent the hub refuses")
	}
	p, ok := h.createVersion(h.intentRow().Version).(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse)
	if !ok || p.Conflict != server.ApplyConflictIntentRefused || p.Detail == nil || !strings.Contains(*p.Detail, "correct that file and push it") {
		t.Errorf("the apply: %#v, want 409 %s that names the description", p, server.ApplyConflictIntentRefused)
	}
}

// The lead moves to a writer only on a version that gives the same
// intent: one of another base, or with a generated base of other machines,
// is refused with the difference named, and nothing is saved.
func TestTheLeadStaysOnAVersionOfAnotherBaseOrOtherMachines(t *testing.T) {
	base := func(from string) server.ClusterDescriptionWrite {
		body := genDescription()
		*body.Files[0].Text = strings.Replace(*body.Files[0].Text, "base: generated", "base: "+from, 1)
		return body
	}
	more := genDescription()
	*more.Files[0].Text = strings.Replace(*more.Files[0].Text, "  layers:", "    - {name: wk-2, match: {hostname: node-2}, role: worker}\n  layers:", 1)
	for _, c := range []struct {
		name      string
		hub, sent server.ClusterDescriptionWrite
		want      string
	}{
		{"another base", base("imported"), base("generated"), "base is imported in the hub, generated in the version sent"},
		{"a machine more", base("generated"), more, "machine hostname node-2 (worker) is described in the version sent and not in the hub"},
		{"the same", base("generated"), base("generated"), ""},
	} {
		h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3", "10.5.0.4")
		h.agentBuildsMembers(true)
		made, err := h.s.CreateClusterDescription(h.ctx, server.CreateClusterDescriptionRequestObject{ClusterId: "cl-1", Body: &c.hub})
		if err != nil {
			t.Fatal(err)
		}
		kept, ok := made.(server.CreateClusterDescription201JSONResponse)
		if !ok {
			t.Fatalf("%s: the hub's description: %#v", c.name, made)
		}
		h.write(func(q store.Queries) error {
			return q.PutClusterLead(h.ctx, store.ClusterLead{ClusterID: "cl-1", LeadBy: store.LeadExternal, State: store.LeadPending, Source: "git", TokenID: "tk-1",
				ChangedByKind: "anonymous", ChangedAt: store.Micros(h.clock), OfferDifferences: "[]", Etag: "l1"})
		})
		before := h.intentRow()
		writer := auth.WithPrincipal(h.ctx, &auth.Principal{Kind: auth.KindToken, UserID: "us-1", TokenID: "tk-1", Grants: []auth.Grant{{Role: auth.Operator, Clusters: []string{"cl-1"}}}})
		resp, err := h.s.ReplaceClusterDescription(writer, server.ReplaceClusterDescriptionRequestObject{ClusterId: "cl-1",
			Params: server.ReplaceClusterDescriptionParams{IfMatch: quoteETag(kept.Body.Etag)}, Body: &c.sent})
		if err != nil {
			t.Fatal(err)
		}
		var l store.ClusterLead
		h.write(func(q store.Queries) (err error) { l, err = leadOf(h.ctx, q, "cl-1"); return err })
		if c.want == "" {
			if _, ok := resp.(server.ReplaceClusterDescription200JSONResponse); !ok || l.State != store.LeadActive {
				t.Errorf("%s: %T, lead %s, want 200 and active", c.name, resp, l.State)
			}
			continue
		}
		p, ok := resp.(server.ReplaceClusterDescription409ApplicationProblemPlusJSONResponse)
		if !ok || p.Type == nil || *p.Type != leadNotEqualType || !strings.Contains(*p.Detail, c.want) || !strings.Contains(l.OfferDifferences, c.want) {
			t.Errorf("%s: %T, lead %s, offer %s, want 409 and an offer that say %q", c.name, resp, l.State, l.OfferDifferences, c.want)
		}
		if after := h.intentRow(); l.State != store.LeadPending || after.Version != before.Version || after.Form != before.Form {
			t.Errorf("%s: lead %s, intent version %d of form %q, was %d of %q", c.name, l.State, after.Version, after.Form, before.Version, before.Form)
		}
	}
}

// Fields only a machine holds that its agent counts and does not name
// refuse an apply, since nobody can be shown what it would remove. The
// refusal says which machines and how many fields, why they are not named,
// and to wait only where a later comparison may name them: not while the
// owner forbids config imports, nor when the report was full (it names some
// such fields and leaves others out).
func TestAnApplyOverUnnamedFieldsSaysWhyAndWhatToDo(t *testing.T) {
	const setting, full, wait = "forbids config imports", "names at most 1000 paths", "its next comparison may name them. Wait for it"
	const none, some = `[]`, `[{"document":"v1alpha1","path":"machine.sysctls.\"vm.x\"","state":"extra"}]`
	for _, c := range []struct {
		name, said, paths, want string
	}{
		{"forbidden", store.ConfigImportForbidden, none, setting},
		{"forbidden since a report that named some", store.ConfigImportForbidden, some, setting},
		{"allowed, the report full", store.ConfigImportAllowed, some, full},
		{"allowed, the report full of others", store.ConfigImportAllowed, differing(1000), full},
		{"allowed since a report that named none", store.ConfigImportAllowed, none, wait},
		{"not said", "", none, wait},
	} {
		h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
		digest := h.putSettings(settingsText, "1.14")
		epoch := h.agentBuildsMembers(true)
		if c.said != "" {
			h.write(func(q store.Queries) error {
				_, err := q.SetClusterAgentConfigImport(h.ctx, "cl-1", epoch, c.said)
				return err
			})
		}
		// Not compared yet: that is what waiting is for.
		if why := h.notCompared(); !strings.Contains(why, "wait for the agent's next comparison") {
			t.Errorf("%s: before a comparison: %s", c.name, why)
		}
		h.unnamed(h.ids[0], digest, none, 0)
		h.unnamed(h.ids[1], digest, c.paths, 3)
		why := h.notCompared()
		for _, w := range []string{"node-1 (3)", c.want, "neither the intent nor Talos's base states", "escribe those fields, remove them with talosctl"} {
			if !strings.Contains(why, w) {
				t.Errorf("%s: %s\nwant %q in it", c.name, why, w)
			}
		}
		for _, w := range []string{"node-0", setting, full, wait} {
			if w != c.want && strings.Contains(why, w) {
				t.Errorf("%s: %s\nwant no %q in it", c.name, why, w)
			}
		}
		// The machine left out, the other one is applied.
		h.made(h.create(h.ids[0]))
	}
}

// differing is a report's paths, n of them, none only the machine's.
func differing(n int) string {
	paths := make([]string, n)
	for i := range paths {
		paths[i] = fmt.Sprintf(`{"document":"v1alpha1","path":"machine.sysctls.\"vm.x%d\"","state":"differs"}`, i)
	}
	return "[" + strings.Join(paths, ",") + "]"
}

// The refusal names ten machines and counts the rest.
func TestAnApplyOverUnnamedFieldsNamesTenMachines(t *testing.T) {
	var addrs []string
	for i := range 12 {
		addrs = append(addrs, fmt.Sprintf("10.5.0.%d", i+2))
	}
	h := newChosenHub(t, true, addrs...)
	digest := h.putSettings(settingsText, "1.14")
	h.agentBuildsMembers(true)
	for i, id := range h.ids {
		h.unnamed(id, digest, "[]", int64(i+1))
		why := h.notComparedOf(h.ids[:i+1])
		if named, more := strings.Count(why, "node-"), strings.Contains(why, fmt.Sprintf("and %d more", i+1-10)); named != min(i+1, 10) || more != (i+1 > 10) {
			t.Errorf("%d machines: %d named, the rest counted %v: %s", i+1, named, more, why)
		}
	}
}

// unnamed keeps a machine's current comparison of version 1 that named
// paths and counted extra fields it did not name.
func (h *chosenHub) unnamed(id, digest, paths string, extra int64) {
	h.t.Helper()
	h.write(func(q store.Queries) error {
		return q.PutIntentReport(h.ctx, store.IntentReport{MachineID: id, ClusterID: "cl-1", IntentVersion: 1, IntentDigest: digest,
			TalosVersion: "v1.14.5", ReportedAt: store.Micros(h.clock), Paths: paths, UnnamedExtra: extra})
	})
}

// notCompared is the detail of the refusal, for want of a comparison that
// names everything, of an apply of every machine; notComparedOf of ids.
func (h *chosenHub) notCompared() string { h.t.Helper(); return h.notComparedOf(nil) }

func (h *chosenHub) notComparedOf(ids []string) string {
	h.t.Helper()
	p, ok := h.create(ids...).(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse)
	if !ok || p.Conflict != server.ApplyConflictIntentNotCompared || p.Detail == nil {
		h.t.Fatalf("%#v, want 409 %s", p, server.ApplyConflictIntentNotCompared)
	}
	return *p.Detail
}
