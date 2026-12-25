package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
)

// ValidateIntentText gives the hub's advice on a text for the cluster's
// Talos lines. It reads the cluster's machines and stores nothing: the
// text is held to the intent's rules first, and a refused text is answered
// as a save would answer it, never validated. The validation runs after
// the read's transaction, bounded in time.
func (s *Server) ValidateIntentText(ctx context.Context, req server.ValidateIntentTextRequestObject) (server.ValidateIntentTextResponseObject, error) {
	// A check stores nothing: the console sends one per pause in typing,
	// and the audit log is for what changed.
	httpapi.ChangesNothing(ctx)
	body := *req.Body
	if refused := checkSettings(body.Patches); refused != nil {
		return server.ValidateIntentText422ApplicationProblemPlusJSONResponse(intent.Refused(refused)), nil
	}
	var (
		found     bool
		machines  []server.Machine
		documents map[string][]string
		cfg       intent.Config
	)
	err := s.store.Read(ctx, func(q store.Queries) (err error) {
		if found, err = clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			return err
		}
		if machines, err = clusterMachines(ctx, q, req.ClusterId); err != nil {
			return err
		}
		if documents, err = documentKinds(ctx, q, req.ClusterId); err != nil {
			return err
		}
		set, found, err := readIntentSet(ctx, q, req.ClusterId)
		if err != nil || !found || isOld(&set.ClusterIntent) {
			return err
		}
		// Nor is a text this hub refuses quoted to anyone: its reads hide it.
		cfg = intent.Config{Contract: set.Contract, Kept: true, Text: set.Patches, Layers: set.heldKept(), Alone: !readsText(ctx, req.ClusterId) || !set.served()}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !found {
		return server.ValidateIntentText404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	out, detail, err := intent.Validate(ctx, body, machines, documents, cfg)
	switch {
	case errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil:
		return server.ValidateIntentText503ApplicationProblemPlusJSONResponse(problem(503, "the validation took longer than the hub allows; try a shorter text")), nil
	case err != nil:
		return nil, err
	case detail != "":
		return server.ValidateIntentText422ApplicationProblemPlusJSONResponse(intentProblem(422, detail)), nil
	}
	return server.ValidateIntentText200JSONResponse(out), nil
}

// documentKinds are the kinds of the documents each machine's configuration
// holds, by machine id, kept with the cluster's settings: what proves a
// conflict of Talos on this cluster's machines. nil when none is known.
func documentKinds(ctx context.Context, q store.Queries, clusterID string) (map[string][]string, error) {
	doc, err := q.GetClusterSettings(ctx, clusterID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var c storedSettings
	if err := json.Unmarshal([]byte(doc.Doc), &c); err != nil {
		return nil, fmt.Errorf("settings of cluster %s: %w", clusterID, err)
	}
	if c.Rewrite == nil {
		return nil, nil
	}
	return c.Rewrite.Documents, nil
}
