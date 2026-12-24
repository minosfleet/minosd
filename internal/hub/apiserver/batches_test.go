package apiserver

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// createBatched is a create with workersAtOnce.
func (h *chosenHub) createBatched(w string) server.CreateApplyRequestResponseObject {
	h.t.Helper()
	body := &server.ApplyRequestCreate{IntentVersion: 1, WorkersAtOnce: &w}
	key := "k-" + time.Now().Format("150405.000000000")
	resp, err := h.s.CreateApplyRequest(h.ctx, server.CreateApplyRequestRequestObject{ClusterId: "cl-1", Body: body,
		Params: server.CreateApplyRequestParams{IdempotencyKey: &key}})
	if err != nil {
		h.t.Fatal(err)
	}
	return resp
}

// agentBatches is a Hello of the cluster's agent in the manage mode: a new
// session, in which the agent says whether it takes batches.
func (h *chosenHub) agentBatches(batches bool) int64 {
	h.t.Helper()
	var epoch int64
	h.write(func(q store.Queries) (err error) {
		if _, err := q.GetLinkBinding(h.ctx, "b0000000000000000000000000000001"); errors.Is(err, store.ErrNotFound) {
			if err := q.InsertLinkBinding(h.ctx, "b0000000000000000000000000000001", "cl-1", store.Micros(h.clock)); err != nil {
				return err
			}
			if _, err := q.ActivateLinkBinding(h.ctx, "b0000000000000000000000000000001"); err != nil {
				return err
			}
		}
		if epoch, err = q.OpenLinkSession(h.ctx, "cl-1", "b0000000000000000000000000000001", "s1"); err != nil {
			return err
		}
		var said int64
		if batches {
			said = epoch
		}
		if _, err = h.link.Mode(h.ctx, q, "cl-1", true, true, 0, said, h.clock); err != nil {
			return err
		}
		_, err = q.SetClusterAgentIntentSettings(h.ctx, "cl-1", epoch)
		return err
	})
	return epoch
}

// workersAtOnce is refused out of its form, and read back as it was sent.
func TestWorkersAtOnceIsReadBackAsSent(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	h.agentBatches(true)
	for _, bad := range []string{"0", "51", "05", "5 ", "-1", "%", "10%%", "1.5", "50.0%", "", "51%", "0%"} {
		resp := h.createBatched(bad)
		if p, ok := resp.(server.CreateApplyRequest422ApplicationProblemPlusJSONResponse); !ok || p.Rule != nil {
			t.Errorf("workersAtOnce %q: want 422 without a rule, got %#v", bad, resp)
		}
	}
	r := h.made(h.createBatched("10%"))
	if r.WorkersAtOnce == nil || *r.WorkersAtOnce != "10%" {
		t.Fatalf("created: workersAtOnce %v", r.WorkersAtOnce)
	}
	if got := h.read(r.Id); got.WorkersAtOnce == nil || *got.WorkersAtOnce != "10%" {
		t.Errorf("read: workersAtOnce %v", got.WorkersAtOnce)
	}
}

// A request with batches reaches only an agent that said in its session
// that it takes them; another is refused at create and fails at the offer.
func TestNoBatchedRequestReachesAnAgentThatDoesNotTakeBatches(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	offerIn := func(epoch int64) *linkv1alpha1.ApplyOffer {
		t.Helper()
		var o *linkv1alpha1.ApplyOffer
		h.write(func(q store.Queries) (err error) {
			o, _, err = h.link.Offer(h.ctx, q, "cl-1", epoch, h.clock)
			return err
		})
		return o
	}
	end := func(id string) store.ApplyRequest {
		t.Helper()
		var row store.ApplyRequest
		if err := h.db.Read(h.ctx, func(q store.Queries) (err error) {
			row, err = q.GetApplyRequest(h.ctx, id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return row
	}

	// An agent of an earlier version: no word of batches.
	old := h.agentBatches(false)
	resp := h.createBatched("5")
	if p, ok := resp.(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse); !ok || p.Conflict != server.ApplyConflictAgentCannotBatch {
		t.Fatalf("a batched request for an agent that does not take batches: %#v", resp)
	}
	// "1" is one at a time: no word of the agent is needed, and it is read
	// back as sent.
	one := h.made(h.createBatched("1"))
	if one.WorkersAtOnce == nil || *one.WorkersAtOnce != "1" {
		t.Errorf("workersAtOnce 1 read back as %v", one.WorkersAtOnce)
	}
	if o := offerIn(old); o == nil || o.GetRequest() != one.Id {
		t.Fatalf("the offer of a request of one at a time to an agent without the word: %v", o)
	}
	h.write(func(q store.Queries) error {
		row, err := q.GetApplyRequest(h.ctx, one.Id)
		if err != nil {
			return err
		}
		row.State, row.Reason = string(server.ApplyCanceled), sql.NullString{String: string(server.ApplyReasonCanceled), Valid: true}
		_, err = q.UpdateApplyRequest(h.ctx, row)
		return err
	})
	// One at a time is made and offered as before, with no batch.
	r := h.made(h.create())
	if o := offerIn(old); o == nil || o.GetBatchCount() != 0 || o.GetBatchPercent() != 0 {
		t.Fatalf("the offer of a request one at a time: %v", o)
	}
	h.write(func(q store.Queries) error {
		row, err := q.GetApplyRequest(h.ctx, r.Id)
		if err != nil {
			return err
		}
		row.State, row.Reason = string(server.ApplyCanceled), sql.NullString{String: string(server.ApplyReasonCanceled), Valid: true}
		_, err = q.UpdateApplyRequest(h.ctx, row)
		return err
	})

	// An agent that takes batches: made and offered with its batch.
	e1 := h.agentBatches(true)
	r = h.made(h.createBatched("5"))
	if o := offerIn(e1); o == nil || o.GetBatchCount() != 5 || o.GetBatchPercent() != 0 {
		t.Fatalf("the offer of a batched request: %v", o)
	}

	// The same request asked for in a later session whose Hello did not say
	// batches: failed, never offered as one at a time.
	h.write(func(q store.Queries) error {
		row, err := q.GetApplyRequest(h.ctx, r.Id)
		if err != nil {
			return err
		}
		row.State, row.SentAt, row.SentEpoch = string(server.ApplyPending), sql.NullInt64{}, sql.NullInt64{}
		_, err = q.UpdateApplyRequest(h.ctx, row)
		return err
	})
	e2 := h.agentBatches(false)
	if o := offerIn(e2); o != nil {
		t.Fatalf("a batched request was offered to a session that does not take batches: %v", o)
	}
	if row := end(r.Id); row.State != string(server.ApplyFailed) || row.Reason.String != string(server.ApplyReasonAgentCannotBatch) {
		t.Errorf("the request after the offer: %s %s, want failed agentCannotBatch", row.State, row.Reason.String)
	}

	// A session opened through a hub that does not write the word (no Mode
	// call): the word of the session before does not count.
	h.agentBatches(true)
	r = h.made(h.createBatched("2"))
	var e2b int64
	h.write(func(q store.Queries) (err error) {
		if e2b, err = q.OpenLinkSession(h.ctx, "cl-1", "b0000000000000000000000000000001", "s1"); err != nil {
			return err
		}
		_, err = q.SetClusterAgentIntentSettings(h.ctx, "cl-1", e2b)
		return err
	})
	if o := offerIn(e2b); o != nil {
		t.Fatalf("a batched request was offered to a session whose Hello was not heard: %v", o)
	}
	if row := end(r.Id); row.Reason.String != string(server.ApplyReasonAgentCannotBatch) {
		t.Errorf("the request after the offer to an unheard session: %s %s, want failed agentCannotBatch", row.State, row.Reason.String)
	}

	// A percentage travels as a percentage.
	e3 := h.agentBatches(true)
	r = h.made(h.createBatched("10%"))
	if o := offerIn(e3); o == nil || o.GetBatchCount() != 0 || o.GetBatchPercent() != 10 {
		t.Fatalf("the offer of a request by percentage: %v", o)
	}
}
