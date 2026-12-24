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

// FormatIntentText lays out, orders or rewrites a text. It reads the
// cluster's machines, the settings its agent last reported and its agent's
// state, and stores
// nothing: the text is held to the intent's rules first, and a refused text
// is answered as a save would answer it. A rewrite's validation runs after
// the read's transaction, bounded in time.
func (s *Server) FormatIntentText(ctx context.Context, req server.FormatIntentTextRequestObject) (server.FormatIntentTextResponseObject, error) {
	httpapi.ChangesNothing(ctx) // it only proposes a text
	body := *req.Body
	if refused := checkSettings(body.Patches); refused != nil {
		return server.FormatIntentText422ApplicationProblemPlusJSONResponse(intent.Refused(refused)), nil
	}
	var (
		found    bool
		cluster  server.Cluster
		machines []server.Machine
		settings *server.ClusterSettings
		facts    *intent.RewriteFacts
	)
	err := s.store.Read(ctx, func(q store.Queries) (err error) {
		// The cluster as the API shows it: its agent's state is computed at read.
		if cluster, _, found, err = s.getCluster(ctx, q, req.ClusterId); err != nil || !found {
			return err
		}
		if machines, err = clusterMachines(ctx, q, req.ClusterId); err != nil {
			return err
		}
		doc, err := q.GetClusterSettings(ctx, req.ClusterId)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		var c storedSettings
		if err := json.Unmarshal([]byte(doc.Doc), &c); err != nil {
			return fmt.Errorf("settings of cluster %s: %w", req.ClusterId, err)
		}
		settings, facts = &c.ClusterSettings, c.Rewrite
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !found {
		return server.FormatIntentText404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	agent := cluster.Attachment.State
	if cluster.Attachment.ReadFailure != nil {
		// Its last view is not current: a rewrite is not decided on it.
		agent = intent.CannotRead
	}
	out, detail, err := intent.Format(ctx, body, machines, settings, facts, agent)
	switch {
	case errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil:
		return server.FormatIntentText503ApplicationProblemPlusJSONResponse(problem(503, "the rewrite's validation took longer than the hub allows; try a shorter text")), nil
	case err != nil:
		return nil, err
	case detail != "":
		return server.FormatIntentText422ApplicationProblemPlusJSONResponse(intentProblem(422, detail)), nil
	}
	return server.FormatIntentText200JSONResponse(out), nil
}
