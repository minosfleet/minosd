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

// ValidateIntentText gives the advice on a text with the hub's own code:
// the same checks, on the server's machines. Nothing is kept.
func (s *Server) ValidateIntentText(ctx context.Context, req server.ValidateIntentTextRequestObject) (server.ValidateIntentTextResponseObject, error) {
	httpapi.ChangesNothing(ctx) // as the hub: a check leaves no audit entry
	body := *req.Body
	if refused := intent.CheckSettingsText(body.Patches); refused != nil {
		return server.ValidateIntentText422ApplicationProblemPlusJSONResponse(intent.Refused(refused)), nil
	}
	s.mu.Lock()
	_, found := s.clusters[req.ClusterId]
	var machines []server.Machine
	for _, m := range s.machines {
		if m.ClusterId == req.ClusterId {
			machines = append(machines, clone(*m))
		}
	}
	var cfg intent.Config
	if in := s.intents[req.ClusterId]; in != nil && in.Contract != nil {
		layers, held := s.setLayers(req.ClusterId)
		for i, l := range layers {
			if t, _, err := intent.StoredTarget(l.Target); err == nil {
				if kind, _ := t.Discriminator(); kind == string(server.IntentLayerTargetMatch) {
					layers[i].Keyed, layers[i].Machine = true, held[l.ID]
				}
			}
		}
		cfg = intent.Config{Contract: string(*in.Contract), Kept: true, Text: textOf(in), Layers: layers}
	}
	s.mu.Unlock()
	if !found {
		return server.ValidateIntentText404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	// The hub reads machines in the order of their ids; so does this.
	slices.SortFunc(machines, func(a, b server.Machine) int { return strings.Compare(a.Id, b.Id) })
	out, detail, err := intent.Validate(ctx, body, machines, nil, cfg)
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
