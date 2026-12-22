package apiserver

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/describe"
	"github.com/minosfleet/minosd/internal/hub/events"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/machinekeys"
	"github.com/minosfleet/minosd/internal/store"
)

// A cluster's description: the owner's files as written, kept, read back
// and deleted. A save makes the cluster's intent its rendering
// (describedintent.go).

const descriptionPrefix = "ds"

func descriptionLocation(clusterID string) string {
	return apiPrefix + "/clusters/" + clusterID + "/description"
}

// storedFile is one file as the store keeps it (store.ClusterDescription.Files).
type storedFile struct {
	Path string `json:"path"`
	Text string `json:"text"`
}

// uploadOf is a request's description as the check reads it.
func uploadOf(w server.ClusterDescriptionWrite) describe.Upload {
	u := describe.Upload{File: w.File, Files: make([]describe.UploadFile, len(w.Files))}
	for i, f := range w.Files {
		u.Files[i] = describe.UploadFile{Path: f.Path}
		if f.Text != nil {
			u.Files[i].Text = *f.Text
		}
	}
	return u
}

// storedFiles is an upload's files as the store keeps them.
func storedFiles(u describe.Upload) (string, error) {
	fs := make([]storedFile, len(u.Files))
	for i, f := range u.Files {
		fs[i] = storedFile(f)
	}
	b, err := json.Marshal(fs)
	return string(b), err
}

// uploadOfRow is a kept description as the check reads it.
func uploadOfRow(r store.ClusterDescription) (describe.Upload, error) {
	var fs []storedFile
	if err := json.Unmarshal([]byte(r.Files), &fs); err != nil {
		return describe.Upload{}, err
	}
	u := describe.Upload{File: r.File, Files: make([]describe.UploadFile, len(fs))}
	for i, f := range fs {
		u.Files[i] = describe.UploadFile(f)
	}
	return u, nil
}

// descriptionView is a kept description as the API shows it, with its
// files' text; the caller takes the text out where it is not read.
func descriptionView(r store.ClusterDescription, u describe.Upload) server.ClusterDescription {
	v := server.ClusterDescription{
		Id:        r.ID,
		ClusterId: r.ClusterID,
		File:      r.File,
		Files:     make([]server.DescriptionFile, len(u.Files)),
		Version:   r.Version,
		SavedBy:   server.Actor{Kind: server.ActorKind(r.SavedByKind), Id: store.StringPtr(r.SavedByID)},
		SavedAt:   store.Time(r.SavedAt),
		CreatedAt: store.Time(r.CreatedAt),
		Etag:      r.Etag,
		Machines:  []server.DescriptionMachine{},
		Layers:    []server.DescriptionLayer{},
	}
	for i, f := range u.Files {
		v.Files[i] = server.DescriptionFile{Path: f.Path, Text: ptr(f.Text)}
	}
	// The name and versions are read from the files at each read: a
	// description this hub can no longer read shows them empty.
	set := make(map[string][]byte, len(u.Files))
	for _, f := range u.Files {
		set[f.Path] = []byte(f.Text)
	}
	if d, err := describe.ParseWith(set[u.File], describe.Files(set), nil); err == nil {
		v.Name = d.Name
		v.Versions = server.DescriptionVersions{Talos: d.Versions.Talos, Kubernetes: d.Versions.Kubernetes, Contract: d.Versions.Contract}
		v.Machines, v.Layers = intent.DescriptionParts(d)
	}
	return v
}

// descriptionWithoutText takes the files' text out of a read.
func descriptionWithoutText(v *server.ClusterDescription) {
	for i := range v.Files {
		v.Files[i].Text = nil
	}
}

// descriptionRefused is the 422 of a description with problems: the first
// 100 of them.
func descriptionRefused(ps describe.Problems) server.DescriptionProblem {
	p := problem(422, "the description was not saved: see problems")
	parts := make([]server.DescriptionProblemPart, 0, min(len(ps), 100))
	for _, x := range ps[:min(len(ps), 100)] {
		part := server.DescriptionProblemPart{What: x.What}
		if x.Where != "" {
			part.Where = ptr(x.Where)
		}
		parts = append(parts, part)
	}
	return server.DescriptionProblem{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail, Problems: &parts}
}

func getDescription(ctx context.Context, q store.Queries, clusterID string) (row store.ClusterDescription, found bool, err error) {
	row, err = q.GetClusterDescription(ctx, clusterID)
	if errors.Is(err, store.ErrNotFound) {
		return row, false, nil
	}
	return row, err == nil, err
}

// saveDescription writes the next version of a cluster's description,
// saved by the caller. prev is the description it replaces, or nil.
func (s *Server) saveDescription(ctx context.Context, q store.Queries, clusterID string, u describe.Upload, prev *store.ClusterDescription) (store.ClusterDescription, error) {
	files, err := storedFiles(u)
	if err != nil {
		return store.ClusterDescription{}, err
	}
	version, err := q.NextClusterDescriptionVersion(ctx, clusterID)
	if err != nil {
		return store.ClusterDescription{}, err
	}
	now := store.Micros(s.now())
	row := store.ClusterDescription{
		ClusterID: clusterID,
		ID:        newID(descriptionPrefix),
		File:      u.File,
		Files:     files,
		Version:   version,
		SavedAt:   now,
		CreatedAt: now,
		Etag:      newETag(),
	}
	row.SavedByKind, row.SavedByID = savedBy(ctx)
	if prev != nil {
		row.ID, row.CreatedAt = prev.ID, prev.CreatedAt
	}
	return row, q.PutClusterDescription(ctx, row)
}

// CreateClusterDescription saves a cluster's first description.
func (s *Server) CreateClusterDescription(ctx context.Context, req server.CreateClusterDescriptionRequestObject) (resp server.CreateClusterDescriptionResponseObject, err error) {
	body := *req.Body
	scope := idemScope(ctx, "createClusterDescription/"+req.ClusterId)
	// The files are judged before the transaction: Talos's validation of
	// every layer takes time, and the store has one writer. Its answer is
	// given where it was, after the cluster, the replay and the conflict.
	u := uploadOf(body)
	// The cheap answer first: the check costs Talos's validation of every
	// layer, and a caller of another cluster's id should not get it.
	if found, err := s.clusterFound(ctx, req.ClusterId); err != nil || !found {
		return server.CreateClusterDescription404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), err
	}
	d, problems, err := checkDescription(ctx, u)
	if err != nil {
		return nil, err
	}
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		if found, err := clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			resp = server.CreateClusterDescription404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return err
		}
		prev, reqHash, mismatch, err := s.replay(ctx, q, scope, req.Params.IdempotencyKey, body)
		if err != nil {
			return err
		}
		if mismatch {
			resp = server.CreateClusterDescription422ApplicationProblemPlusJSONResponse(descriptionRefused(describe.Problems{{What: idempotencyMismatch}}))
			return nil
		}
		if prev != nil {
			// The record keeps no text: the request that replays it carries
			// the same files (its hash matched). Files this hub refuses now
			// are not echoed as kept.
			if problems != nil {
				resp = server.CreateClusterDescription422ApplicationProblemPlusJSONResponse(descriptionRefused(problems))
				return nil
			}
			var first server.ClusterDescription
			if err := json.Unmarshal([]byte(prev.Response), &first); err != nil {
				return err
			}
			first.Files = descriptionView(store.ClusterDescription{}, u).Files
			if err := nameActors(ctx, q, &first.SavedBy); err != nil {
				return err
			}
			resp = server.CreateClusterDescription201JSONResponse{Body: first, Headers: server.CreateClusterDescription201ResponseHeaders{ETag: quoteETag(first.Etag), Location: descriptionLocation(first.ClusterId)}}
			return nil
		}
		if _, found, err := getDescription(ctx, q, req.ClusterId); err != nil {
			return err
		} else if found {
			resp = server.CreateClusterDescription409ApplicationProblemPlusJSONResponse(problem(409, "the cluster has a description; read it and replace it with its etag"))
			return nil
		}
		if problems != nil {
			resp = server.CreateClusterDescription422ApplicationProblemPlusJSONResponse(descriptionRefused(problems))
			return nil
		}
		refusal, activate, err := s.leadGate(ctx, q, ev, req.ClusterId, d)
		if err != nil {
			return err
		}
		if refusal != nil {
			resp = server.CreateClusterDescription409ApplicationProblemPlusJSONResponse(*refusal)
			return nil
		}
		prevIntent, conflict, err := describedIntentPrev(ctx, q, req.ClusterId, d)
		if err != nil {
			return err
		}
		if conflict {
			resp = server.CreateClusterDescription409ApplicationProblemPlusJSONResponse(wholeIntentProblem())
			return nil
		}
		if refuse, err := settingsNotBuilt(ctx, q, req.ClusterId, d); err != nil {
			return err
		} else if refuse {
			resp = server.CreateClusterDescription409ApplicationProblemPlusJSONResponse(settingsNotBuiltProblem())
			return nil
		}
		row, err := s.saveDescription(ctx, q, req.ClusterId, u, nil)
		if err != nil {
			return err
		}
		if err := ringUpgradeWaits(ctx, q, ev, req.ClusterId, d, row.Version, row.SavedAt); err != nil {
			return err
		}
		if _, err := s.saveDescribed(ctx, q, ev, req.ClusterId, d, prevIntent); err != nil {
			return err
		}
		if activate {
			if err := s.activateLead(ctx, q, ev, req.ClusterId); err != nil {
				return err
			}
		}
		view := descriptionView(row, u)
		// The idempotency record keeps the answer without the text and
		// without names.
		kept := view
		kept.Files = append([]server.DescriptionFile(nil), view.Files...)
		descriptionWithoutText(&kept)
		if err := nameActors(ctx, q, &view.SavedBy); err != nil {
			return err
		}
		ev.Publish(server.ResourceKindClusterDescription, row.ID, server.Created, req.ClusterId)
		resp = server.CreateClusterDescription201JSONResponse{Body: view, Headers: server.CreateClusterDescription201ResponseHeaders{ETag: quoteETag(view.Etag), Location: descriptionLocation(req.ClusterId)}}
		return s.remember(ctx, q, scope, req.Params.IdempotencyKey, reqHash, kept, row.ID)
	})
	if e, ok := intentTooLarge(err); ok {
		return server.CreateClusterDescription409ApplicationProblemPlusJSONResponse(e.problem()), nil
	}
	return resp, err
}

// GetClusterDescription reads a cluster's description. Files this hub
// refuses now are read without their text.
func (s *Server) GetClusterDescription(ctx context.Context, req server.GetClusterDescriptionRequestObject) (resp server.GetClusterDescriptionResponseObject, err error) {
	var row store.ClusterDescription
	var found bool
	err = s.store.Read(ctx, func(q store.Queries) error {
		if ok, err := clusterExists(ctx, q, req.ClusterId); err != nil || !ok {
			resp = server.GetClusterDescription404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return err
		}
		if row, found, err = getDescription(ctx, q, req.ClusterId); err != nil || !found {
			resp = server.GetClusterDescription404ApplicationProblemPlusJSONResponse(problem(404, "the cluster has no description"))
			return err
		}
		return nil
	})
	if err != nil || !found {
		return resp, err
	}
	u, err := uploadOfRow(row)
	if err != nil {
		return nil, err
	}
	view := descriptionView(row, u)
	if err := s.store.Read(ctx, func(q store.Queries) error { return nameActors(ctx, q, &view.SavedBy) }); err != nil {
		return nil, err
	}
	if describe.Refuses(u) {
		// Nothing read from files this hub now refuses is shown.
		view.Machines, view.Layers = []server.DescriptionMachine{}, []server.DescriptionLayer{}
	}
	mismatches := []server.DescriptionRoleMismatch{}
	if !describe.Refuses(u) {
		// Nor what the kept layers say of machines of files it refuses.
		if err := s.store.Read(ctx, func(q store.Queries) (err error) {
			if mismatches, err = roleMismatches(ctx, q, req.ClusterId, view.Machines); err != nil {
				return err
			}
			view.Unmatched, err = unmatchedMembers(ctx, q, req.ClusterId)
			return err
		}); err != nil {
			return nil, err
		}
	}
	view.RoleMismatches = &mismatches
	if !readsText(ctx, req.ClusterId) || describe.Refuses(u) {
		descriptionWithoutText(&view)
	}
	return server.GetClusterDescription200JSONResponse{Body: view, Headers: server.GetClusterDescription200ResponseHeaders{ETag: quoteETag(view.Etag)}}, nil
}

// ReplaceClusterDescription replaces every file at once. The same files
// keep the version and answer 200 whatever If-Match says (RFC 9110,
// section 13.1.1).
func (s *Server) ReplaceClusterDescription(ctx context.Context, req server.ReplaceClusterDescriptionRequestObject) (resp server.ReplaceClusterDescriptionResponseObject, err error) {
	u := uploadOf(*req.Body)
	files, err := storedFiles(u)
	if err != nil {
		return nil, err
	}
	// The cheap answers first (404, 412), as the transaction gives them:
	// the check costs Talos's validation of every layer.
	var early server.ReplaceClusterDescriptionResponseObject
	if err := s.store.Read(ctx, func(q store.Queries) error {
		if found, err := clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			early = server.ReplaceClusterDescription404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return err
		}
		row, found, err := getDescription(ctx, q, req.ClusterId)
		switch {
		case err != nil:
			return err
		case !found:
			early = server.ReplaceClusterDescription404ApplicationProblemPlusJSONResponse(problem(404, "the cluster has no description"))
		case !(row.File == u.File && row.Files == files) && !matchesIfMatch(req.Params.IfMatch, row.Etag):
			early = server.ReplaceClusterDescription412ApplicationProblemPlusJSONResponse(problem(412, "If-Match does not match the current etag: the description changed since it was read; read it again"))
		}
		return nil
	}); err != nil || early != nil {
		return early, err
	}
	d, problems, err := checkDescription(ctx, u)
	if err != nil {
		return nil, err
	}
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		if found, err := clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			resp = server.ReplaceClusterDescription404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return err
		}
		row, found, err := getDescription(ctx, q, req.ClusterId)
		if err != nil {
			return err
		}
		if !found {
			resp = server.ReplaceClusterDescription404ApplicationProblemPlusJSONResponse(problem(404, "the cluster has no description"))
			return nil
		}
		same := row.File == u.File && row.Files == files
		if !same && !matchesIfMatch(req.Params.IfMatch, row.Etag) {
			resp = server.ReplaceClusterDescription412ApplicationProblemPlusJSONResponse(problem(412, "If-Match does not match the current etag: the description changed since it was read; read it again"))
			return nil
		}
		// Files this hub refuses get 422, also when they are the ones kept.
		if problems != nil {
			resp = server.ReplaceClusterDescription422ApplicationProblemPlusJSONResponse(descriptionRefused(problems))
			return nil
		}
		refusal, activate, err := s.leadGate(ctx, q, ev, req.ClusterId, d)
		if err != nil {
			return err
		}
		if refusal != nil {
			resp = server.ReplaceClusterDescription409ApplicationProblemPlusJSONResponse(*refusal)
			return nil
		}
		// The same files whose rendering this hub would give otherwise (one
		// kept before it rendered a machine's role) are rendered again,
		// under the same version of the description.
		rerender := false
		if same {
			kept, err := renderingKept(ctx, q, req.ClusterId, d)
			if err != nil {
				return err
			}
			rerender = !kept
		}
		if rerender {
			prevIntent, conflict, err := describedIntentPrev(ctx, q, req.ClusterId, d)
			if err != nil {
				return err
			}
			if conflict {
				resp = server.ReplaceClusterDescription409ApplicationProblemPlusJSONResponse(wholeIntentProblem())
				return nil
			}
			if refuse, err := settingsNotBuilt(ctx, q, req.ClusterId, d); err != nil {
				return err
			} else if refuse {
				resp = server.ReplaceClusterDescription409ApplicationProblemPlusJSONResponse(settingsNotBuiltProblem())
				return nil
			}
			if _, err := s.saveDescribed(ctx, q, ev, req.ClusterId, d, prevIntent); err != nil {
				return err
			}
		}
		if !same {
			prevIntent, conflict, err := describedIntentPrev(ctx, q, req.ClusterId, d)
			if err != nil {
				return err
			}
			if conflict {
				resp = server.ReplaceClusterDescription409ApplicationProblemPlusJSONResponse(wholeIntentProblem())
				return nil
			}
			if refuse, err := settingsNotBuilt(ctx, q, req.ClusterId, d); err != nil {
				return err
			} else if refuse {
				resp = server.ReplaceClusterDescription409ApplicationProblemPlusJSONResponse(settingsNotBuiltProblem())
				return nil
			}
			if row, err = s.saveDescription(ctx, q, req.ClusterId, u, &row); err != nil {
				return err
			}
			if err := ringUpgradeWaits(ctx, q, ev, req.ClusterId, d, row.Version, row.SavedAt); err != nil {
				return err
			}
			if _, err := s.saveDescribed(ctx, q, ev, req.ClusterId, d, prevIntent); err != nil {
				return err
			}
			ev.Publish(server.ResourceKindClusterDescription, row.ID, server.Updated, req.ClusterId)
		}
		// The lead moves only once the version it was judged on is saved.
		if activate {
			if err := s.activateLead(ctx, q, ev, req.ClusterId); err != nil {
				return err
			}
		}
		view := descriptionView(row, u)
		if err := nameActors(ctx, q, &view.SavedBy); err != nil {
			return err
		}
		resp = server.ReplaceClusterDescription200JSONResponse{Body: view, Headers: server.ReplaceClusterDescription200ResponseHeaders{ETag: quoteETag(row.Etag)}}
		return nil
	})
	if e, ok := intentTooLarge(err); ok {
		return server.ReplaceClusterDescription409ApplicationProblemPlusJSONResponse(e.problem()), nil
	}
	return resp, err
}

// DeleteClusterDescription deletes a cluster's description; its version
// numbers stay given.
func (s *Server) DeleteClusterDescription(ctx context.Context, req server.DeleteClusterDescriptionRequestObject) (resp server.DeleteClusterDescriptionResponseObject, err error) {
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		if found, err := clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			resp = server.DeleteClusterDescription404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return err
		}
		row, found, err := getDescription(ctx, q, req.ClusterId)
		if err != nil {
			return err
		}
		if !found {
			resp = server.DeleteClusterDescription404ApplicationProblemPlusJSONResponse(problem(404, "the cluster has no description"))
			return nil
		}
		if req.Params.IfMatch != nil && !matchesIfMatch(*req.Params.IfMatch, row.Etag) {
			resp = server.DeleteClusterDescription412ApplicationProblemPlusJSONResponse(problem(412, "If-Match does not match the current etag: the description changed since it was read; read it again"))
			return nil
		}
		if refusal, _, err := s.leadGate(ctx, q, ev, req.ClusterId, nil); err != nil {
			return err
		} else if refusal != nil {
			resp = server.DeleteClusterDescription409ApplicationProblemPlusJSONResponse(*refusal)
			return nil
		}
		if _, err := q.DeleteClusterDescription(ctx, req.ClusterId); err != nil {
			return err
		}
		// The intent stays, as the description left it; the machines it
		// covers are no longer read from the described machines.
		if err := s.freezeCovered(ctx, q, ev, req.ClusterId); err != nil {
			return err
		}
		ev.Publish(server.ResourceKindClusterDescription, row.ID, server.Deleted, req.ClusterId)
		resp = server.DeleteClusterDescription204Response{}
		return nil
	})
	return resp, err
}

// clusterFound says whether a cluster exists, in a read of its own.
func (s *Server) clusterFound(ctx context.Context, id string) (found bool, err error) {
	err = s.store.Read(ctx, func(q store.Queries) error {
		found, err = clusterExists(ctx, q, id)
		return err
	})
	return found, err
}

// roleMismatches are the machines of the cluster's intent that the agent
// said are of the other role than the layer that names them by keys
// gives, each once, named as machines (the description's) names the one
// with those keys; a machine it names none gets an empty name and its keys.
// The read is the description's, which a token limited to the description
// may make: `minosctl describe plan` says them from it.
func roleMismatches(ctx context.Context, q store.Queries, clusterID string, machines []server.DescriptionMachine) ([]server.DescriptionRoleMismatch, error) {
	out := []server.DescriptionRoleMismatch{}
	set, found, err := readIntentSet(ctx, q, clusterID)
	if err != nil || !found {
		return out, err
	}
	seen := map[machinekeys.Keys]bool{}
	for _, l := range set.layers {
		keys, ok := intent.MatchOf(l.Target)
		if !ok || keys.Role == "" || set.matched[l.ID].State != store.IntentMatchOtherRole {
			continue
		}
		described := keys.Role
		keys.Role = ""
		if seen[keys] {
			continue
		}
		seen[keys] = true
		actual := machinekeys.RoleWorker
		if described == machinekeys.RoleWorker {
			actual = machinekeys.RoleControlPlane
		}
		m := server.DescriptionRoleMismatch{Match: intent.MatchView(keys), Described: server.MachineRole(described), Actual: server.MachineRole(actual)}
		for _, dm := range machines {
			if k, ok := describedKeys(dm); ok && k == keys {
				m.Name = dm.Name
				break
			}
		}
		out = append(out, m)
	}
	return out, nil
}

// unmatchedMembers are the machines the cluster's intent covers by match
// that no one machine of the cluster is matched to, in the description's
// order, with what the agent last said of their keys; nil for an intent that
// does not cover by match (a description of base imported, or none).
func unmatchedMembers(ctx context.Context, q store.Queries, clusterID string) (*[]server.DescriptionUnmatched, error) {
	set, found, err := readIntentSet(ctx, q, clusterID)
	if err != nil || !found || set.CoversBy != store.CoversMatch {
		return nil, err
	}
	out := []server.DescriptionUnmatched{}
	for _, m := range set.members {
		got, said := set.memberMatched[m.ID]
		if memberAddress(got, said) != "" {
			continue
		}
		u := server.DescriptionUnmatched{Name: m.ID, State: server.IntentMatchUnknown}
		if said && got.State != store.IntentMatchMatched {
			u.State = server.IntentMatchState(got.State)
		}
		out = append(out, u)
	}
	return &out, nil
}

// describedKeys is the keys of a described machine in the form the hub
// keeps them.
func describedKeys(m server.DescriptionMachine) (machinekeys.Keys, bool) {
	var k machinekeys.Keys
	switch m.MatchedBy {
	case "hostname":
		k.Hostname = m.Value
	case "address":
		k.Address = m.Value
	case "mac":
		k.MAC = m.Value
	case "serial":
		k.Serial = m.Value
	default:
		return k, false
	}
	checked, problem := machinekeys.Check(k)
	return checked, problem == ""
}
