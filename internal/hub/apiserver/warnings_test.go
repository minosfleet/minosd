package apiserver

import (
	"slices"
	"strconv"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
)

// putVersion stores text as the cluster's intent of version v, compared with
// every machine: each differs at every path the text sets.
func (h *chosenHub) putVersion(v int64, text string) {
	h.t.Helper()
	h.write(func(q store.Queries) error {
		return q.PutClusterIntent(h.ctx, h.settingsRow(text, v))
	})
	leaves, err := core.Leaves(text)
	if err != nil {
		h.t.Fatal(err)
	}
	var differs []server.IntentPathResult
	for _, l := range leaves {
		differs = append(differs, server.IntentPathResult{Document: l.Path.Document, Path: l.Path.Path, State: server.IntentDiffers})
	}
	h.comparedWith(v, differs, h.ids...)
}

func (h *chosenHub) createAck(v int64, ack ...server.ApplyWarning) server.CreateApplyRequestResponseObject {
	h.t.Helper()
	body := &server.ApplyRequestCreate{IntentVersion: v}
	if ack != nil {
		body.AcknowledgedWarnings = &ack
	}
	resp, err := h.s.CreateApplyRequest(h.ctx, server.CreateApplyRequestRequestObject{ClusterId: "cl-1", Body: body})
	if err != nil {
		h.t.Fatal(err)
	}
	return resp
}

// A version that carries warnings on the cluster's machines is asked only
// with exactly those acknowledged; the request keeps them and the agent is
// offered them.
func TestARequestAcknowledgesExactlyTheWarnings(t *testing.T) {
	h := newChosenHub(t, true, "10.0.0.1", "10.0.0.2")
	h.putVersion(2, "machine:\n  registries:\n    mirrors:\n      example.com:\n        endpoints:\n          - https://mirror.example.com\n")
	for _, ack := range [][]server.ApplyWarning{nil, {server.ApplyWarningMayCutNetwork}, {server.ApplyWarningMayBlockImages, server.ApplyWarningMayCutNetwork}, {server.ApplyWarningMayBlockImages, server.ApplyWarningMayBlockImages}} {
		p, ok := h.createAck(2, ack...).(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse)
		if !ok || p.Conflict != server.ApplyConflictWarningsNotAcknowledged || p.Warnings == nil || !slices.Equal(*p.Warnings, []server.ApplyWarning{server.ApplyWarningMayBlockImages}) {
			t.Errorf("acknowledged %v: %#v", ack, p)
		}
	}
	r := h.made(h.createAck(2, server.ApplyWarningMayBlockImages))
	if !slices.Equal(r.AcknowledgedWarnings, []server.ApplyWarning{server.ApplyWarningMayBlockImages}) {
		t.Errorf("the request keeps %v", r.AcknowledgedWarnings)
	}
	if got := h.read(r.Id).AcknowledgedWarnings; !slices.Equal(got, []server.ApplyWarning{server.ApplyWarningMayBlockImages}) {
		t.Errorf("the request reads back %v", got)
	}
	if o := h.offer(); o == nil || !slices.Equal(o.GetAcknowledgedWarnings(), []string{"mayBlockImages"}) {
		t.Errorf("the agent is offered %v", o.GetAcknowledgedWarnings())
	}
}

// A version of no warning needs no acknowledgement, and a request that
// acknowledges one it does not carry is refused; the request says none.
func TestAVersionOfNoWarningNeedsNone(t *testing.T) {
	h := newChosenHub(t, true, "10.0.0.1")
	if p, ok := h.createAck(1, server.ApplyWarningMayCutNetwork).(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse); !ok || p.Conflict != server.ApplyConflictWarningsNotAcknowledged {
		t.Errorf("an acknowledgement of nothing: %#v", p)
	}
	r := h.made(h.createAck(1))
	if r.AcknowledgedWarnings == nil || len(r.AcknowledgedWarnings) != 0 {
		t.Errorf("the request says %v, want an empty list", r.AcknowledgedWarnings)
	}
	if o := h.offer(); o == nil || len(o.GetAcknowledgedWarnings()) != 0 {
		t.Errorf("the agent is offered %v", o.GetAcknowledgedWarnings())
	}
}

// A version that changes what the manage mode never changes is refused,
// naming the path, whatever is acknowledged.
func TestAVersionOfAPathNeverAppliedIsRefused(t *testing.T) {
	h := newChosenHub(t, true, "10.0.0.1")
	h.putVersion(2, "cluster:\n  etcd:\n    extraArgs:\n      name: other\n")
	p, ok := h.createAck(2, server.ApplyWarningNotTriedByMinosd).(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse)
	if !ok || p.Conflict != server.ApplyConflictIntentNotApplied || p.NotApplied == nil || len(*p.NotApplied) != 1 {
		t.Fatalf("got %#v", p)
	}
	if got := (*p.NotApplied)[0]; got.Path == nil || *got.Path != "cluster.etcd.extraArgs.name" || !got.NotApplied {
		t.Errorf("the path named: %#v", got)
	}
}

// A path never applied is named however many warned paths come before it.
func TestAPathNeverAppliedIsNotHiddenByTheCap(t *testing.T) {
	h := newChosenHub(t, true, "10.0.0.1")
	text := "machine:\n  sysctls:\n"
	for i := range intent.MaxWarningPaths + 1 {
		text += "    net.minosd.k" + strconv.Itoa(i) + ": \"1\"\n"
	}
	text += "  kubelet:\n    extraArgs:\n"
	for i := range intent.MaxWarningPaths + 1 {
		text += "      minosd-k" + strconv.Itoa(i) + ": \"1\"\n"
	}
	text += "cluster:\n  etcd:\n    extraArgs:\n      name: other\n"
	h.putVersion(2, text)
	p, ok := h.createAck(2, server.ApplyWarningRestartsKubelet).(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse)
	if !ok || p.Conflict != server.ApplyConflictIntentNotApplied || p.NotApplied == nil || len(*p.NotApplied) != 1 {
		t.Fatalf("got %#v", p)
	}
}
