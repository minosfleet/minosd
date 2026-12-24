package memory

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
)

// FormatIntentText lays out, orders or rewrites a text with the hub's own
// code, on the server's machines and settings. Nothing is kept.
func (s *Server) FormatIntentText(ctx context.Context, req server.FormatIntentTextRequestObject) (server.FormatIntentTextResponseObject, error) {
	httpapi.ChangesNothing(ctx) // as the hub: a proposal leaves no audit entry
	body := *req.Body
	if refused := intent.CheckSettingsText(body.Patches); refused != nil {
		return server.FormatIntentText422ApplicationProblemPlusJSONResponse(intent.Refused(refused)), nil
	}
	s.mu.Lock()
	c, found := s.clusters[req.ClusterId]
	var agent server.AttachmentState
	if found {
		agent = c.Attachment.State
	}
	var machines []server.Machine
	for _, m := range s.machines {
		if m.ClusterId == req.ClusterId {
			machines = append(machines, clone(*m))
		}
	}
	var settings *server.ClusterSettings
	if c := s.settings[req.ClusterId]; c != nil {
		settings = new(clone(*c))
	}
	var facts *intent.RewriteFacts
	if f := s.rewrite[req.ClusterId]; f != nil {
		facts = new(clone(*f))
	}
	s.mu.Unlock()
	if !found {
		return server.FormatIntentText404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	// The hub reads machines in the order of their ids; so does this.
	slices.SortFunc(machines, func(a, b server.Machine) int { return strings.Compare(a.Id, b.Id) })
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
