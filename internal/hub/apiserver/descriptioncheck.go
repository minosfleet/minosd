package apiserver

import (
	"context"
	"errors"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/describe"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/machinekeys"
	"github.com/minosfleet/minosd/internal/store"
)

// CheckClusterDescription judges a description as a save would and then
// each described machine's layers with Talos, and saves nothing. The files
// are judged before the cluster is read, and the validation runs after the
// read's transaction, bounded in time.
func (s *Server) CheckClusterDescription(ctx context.Context, req server.CheckClusterDescriptionRequestObject) (server.CheckClusterDescriptionResponseObject, error) {
	// A check stores nothing: a pipeline asks it at every push of a branch.
	httpapi.ChangesNothing(ctx)
	u := uploadOf(*req.Body)
	d, problems, err := checkDescription(ctx, u)
	if err != nil {
		return nil, err
	}
	var (
		found     bool
		machines  []server.Machine
		documents map[string][]string
		matched   = map[machinekeys.Keys]string{}
	)
	err = s.store.Read(ctx, func(q store.Queries) (err error) {
		if found, err = clusterExists(ctx, q, req.ClusterId); err != nil || !found || problems != nil {
			return err
		}
		if machines, err = clusterMachines(ctx, q, req.ClusterId); err != nil {
			return err
		}
		if documents, err = documentKinds(ctx, q, req.ClusterId); err != nil {
			return err
		}
		// What the agent said of the keys the hub keeps now: a MAC address
		// and a serial are matched in the cluster alone.
		set, has, err := readIntentSet(ctx, q, req.ClusterId)
		if err != nil || !has {
			return err
		}
		for _, m := range set.members {
			got, said := set.memberMatched[m.ID]
			k, ok := intent.MatchOf(m.Target)
			if a := memberAddress(got, said); ok && a != "" {
				k.Role = ""
				matched[k] = MachineID(req.ClusterId, a)
			}
		}
		return nil
	})
	switch {
	case err != nil:
		return nil, err
	case !found:
		return server.CheckClusterDescription404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	case problems != nil:
		return server.CheckClusterDescription422ApplicationProblemPlusJSONResponse(descriptionRefused(problems)), nil
	}
	out, err := intent.CheckDescribed(ctx, u.File, d, intent.FindDescribed(machines, func(m describe.Machine) string {
		k, _ := describedKeys(server.DescriptionMachine{MatchedBy: m.Match.Key, Value: m.Match.Value})
		return matched[k]
	}), documents)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return server.CheckClusterDescription503ApplicationProblemPlusJSONResponse(problem(503, "the check took longer than the hub allows; try again")), nil
	}
	if err != nil {
		return nil, err
	}
	return server.CheckClusterDescription200JSONResponse(out), nil
}
