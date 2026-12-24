package memory

import (
	"context"
	"fmt"
	"slices"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/describe"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
)

// A cluster's description: the owner's files, held to package describe
// before they are kept, as the hub holds them.

func descriptionLocation(clusterID string) string {
	return apiPrefix + "/clusters/" + clusterID + "/description"
}

// uploadOf is a request's description as the check reads it.
func uploadOf(w server.ClusterDescriptionWrite) describe.Upload {
	u := describe.Upload{File: w.File}
	for _, f := range w.Files {
		t := ""
		if f.Text != nil {
			t = *f.Text
		}
		u.Files = append(u.Files, describe.UploadFile{Path: f.Path, Text: t})
	}
	return u
}

// descriptionRefused is the 422 of a description with problems.
func descriptionRefused(ps describe.Problems) server.DescriptionProblem {
	p := problem(422, "the description was not saved: see problems")
	parts := []server.DescriptionProblemPart{}
	for _, x := range ps[:min(len(ps), 100)] {
		part := server.DescriptionProblemPart{What: x.What}
		if x.Where != "" {
			part.Where = ptr(x.Where)
		}
		parts = append(parts, part)
	}
	return server.DescriptionProblem{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail, Problems: &parts}
}

// saveDescription keeps the next version of a cluster's description.
func (s *Server) saveDescription(clusterID string, w server.ClusterDescriptionWrite, d *describe.Description, prev *server.ClusterDescription) *server.ClusterDescription {
	s.descriptionVersions[clusterID]++
	now := s.now()
	v := &server.ClusterDescription{
		Id:        s.nextID("ds"),
		ClusterId: clusterID,
		File:      w.File,
		Files:     textsOf(w.Files),
		Name:      d.Name,
		Versions:  server.DescriptionVersions{Talos: d.Versions.Talos, Kubernetes: d.Versions.Kubernetes, Contract: d.Versions.Contract},
		Version:   s.descriptionVersions[clusterID],
		SavedBy:   server.Actor{Kind: server.ActorKindAnonymous},
		SavedAt:   now,
		CreatedAt: now,
		Etag:      s.nextETag(),
	}
	v.Machines, v.Layers = intent.DescriptionParts(d)
	if prev != nil {
		v.Id, v.CreatedAt = prev.Id, prev.CreatedAt
	}
	s.descriptions[clusterID] = v
	return v
}

// OldDescription leaves a cluster a description over an imported base with
// the intent rendered from it, as a release before 0.2.0-alpha.23 saved
// both: the stand-in for a store such a release wrote. No API call makes
// one.
func (s *Server) OldDescription(clusterID string, w server.ClusterDescriptionWrite, name string, v server.DescriptionVersions, rendered string) error {
	if err := s.OldIntent(clusterID, "patches", rendered); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saveDescription(clusterID, w, &describe.Description{Name: name, Versions: describe.Versions{Talos: v.Talos, Kubernetes: v.Kubernetes, Contract: v.Contract}}, nil)
	return nil
}

// textsOf are a write's files as kept: an absent text is an empty one, as
// the hub keeps it.
func textsOf(fs []server.DescriptionFile) []server.DescriptionFile {
	out := make([]server.DescriptionFile, len(fs))
	for i, f := range fs {
		t := ""
		if f.Text != nil {
			t = *f.Text
		}
		out[i] = server.DescriptionFile{Path: f.Path, Text: ptr(t)}
	}
	return out
}

// sameFiles says whether a write sends the files kept, path, text and
// order.
func sameFiles(kept *server.ClusterDescription, w server.ClusterDescriptionWrite) bool {
	return kept.File == w.File && slices.EqualFunc(kept.Files, textsOf(w.Files), func(a, b server.DescriptionFile) bool {
		return a.Path == b.Path && *a.Text == *b.Text
	})
}

// CreateClusterDescription saves a cluster's first description.
func (s *Server) CreateClusterDescription(ctx context.Context, req server.CreateClusterDescriptionRequestObject) (server.CreateClusterDescriptionResponseObject, error) {
	d, problems, err := checkDescription(ctx, uploadOf(*req.Body))
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.CreateClusterDescription404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	scope := "createClusterDescription/" + req.ClusterId
	prev, reqHash, mismatch := s.replay(scope, req.Params.IdempotencyKey, req.Body)
	if mismatch {
		return server.CreateClusterDescription422ApplicationProblemPlusJSONResponse(descriptionRefused(describe.Problems{{What: idempotencyMismatch}})), nil
	}
	if prev != nil {
		return prev.response.(server.CreateClusterDescription201JSONResponse), nil
	}
	if _, ok := s.descriptions[req.ClusterId]; ok {
		return server.CreateClusterDescription409ApplicationProblemPlusJSONResponse(problem(409,
			"the cluster has a description; read it and replace it with its etag")), nil
	}
	if problems != nil {
		return server.CreateClusterDescription422ApplicationProblemPlusJSONResponse(descriptionRefused(problems)), nil
	}
	if p := s.ledElsewhere(req.ClusterId); p != nil {
		return server.CreateClusterDescription409ApplicationProblemPlusJSONResponse(*p), nil
	}
	v := s.saveDescription(req.ClusterId, *req.Body, d, nil)
	if err := s.saveDescribed(req.ClusterId, d); err != nil {
		return nil, err
	}
	s.events.publish(server.ResourceKindClusterDescription, v.Id, server.Created, req.ClusterId)
	resp := server.CreateClusterDescription201JSONResponse{
		Body:    clone(*v),
		Headers: server.CreateClusterDescription201ResponseHeaders{ETag: quoteETag(v.Etag), Location: descriptionLocation(req.ClusterId)},
	}
	s.remember(scope, req.Params.IdempotencyKey, reqHash, resp, v.Id)
	return resp, nil
}

// GetClusterDescription reads a cluster's description.
func (s *Server) GetClusterDescription(_ context.Context, req server.GetClusterDescriptionRequestObject) (server.GetClusterDescriptionResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.GetClusterDescription404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	v, ok := s.descriptions[req.ClusterId]
	if !ok {
		return server.GetClusterDescription404ApplicationProblemPlusJSONResponse(problem(404, "the cluster has no description")), nil
	}
	body := clone(*v)
	if describe.Refuses(uploadOf(server.ClusterDescriptionWrite{File: v.File, Files: v.Files})) {
		for i := range body.Files {
			body.Files[i].Text = nil
		}
		body.Machines, body.Layers = []server.DescriptionMachine{}, []server.DescriptionLayer{}
	}
	return server.GetClusterDescription200JSONResponse{Body: body, Headers: server.GetClusterDescription200ResponseHeaders{ETag: quoteETag(v.Etag)}}, nil
}

// ReplaceClusterDescription replaces every file at once; the same files
// keep the version whatever If-Match says.
func (s *Server) ReplaceClusterDescription(ctx context.Context, req server.ReplaceClusterDescriptionRequestObject) (server.ReplaceClusterDescriptionResponseObject, error) {
	d, problems, err := checkDescription(ctx, uploadOf(*req.Body))
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.ReplaceClusterDescription404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	v, ok := s.descriptions[req.ClusterId]
	if !ok {
		return server.ReplaceClusterDescription404ApplicationProblemPlusJSONResponse(problem(404, "the cluster has no description")), nil
	}
	same := sameFiles(v, *req.Body)
	if !same && !matchesIfMatch(req.Params.IfMatch, v.Etag) {
		return server.ReplaceClusterDescription412ApplicationProblemPlusJSONResponse(problem(412,
			"If-Match does not match the current etag: the description changed since it was read; read it again")), nil
	}
	if problems != nil {
		return server.ReplaceClusterDescription422ApplicationProblemPlusJSONResponse(descriptionRefused(problems)), nil
	}
	if p := s.ledElsewhere(req.ClusterId); p != nil {
		return server.ReplaceClusterDescription409ApplicationProblemPlusJSONResponse(*p), nil
	}
	if !same {
		v = s.saveDescription(req.ClusterId, *req.Body, d, v)
		if err := s.saveDescribed(req.ClusterId, d); err != nil {
			return nil, err
		}
		s.events.publish(server.ResourceKindClusterDescription, v.Id, server.Updated, req.ClusterId)
	}
	return server.ReplaceClusterDescription200JSONResponse{Body: clone(*v), Headers: server.ReplaceClusterDescription200ResponseHeaders{ETag: quoteETag(v.Etag)}}, nil
}

// DeleteClusterDescription deletes a cluster's description.
func (s *Server) DeleteClusterDescription(_ context.Context, req server.DeleteClusterDescriptionRequestObject) (server.DeleteClusterDescriptionResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.DeleteClusterDescription404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	v, ok := s.descriptions[req.ClusterId]
	if !ok {
		return server.DeleteClusterDescription404ApplicationProblemPlusJSONResponse(problem(404, "the cluster has no description")), nil
	}
	if req.Params.IfMatch != nil && !matchesIfMatch(*req.Params.IfMatch, v.Etag) {
		return server.DeleteClusterDescription412ApplicationProblemPlusJSONResponse(problem(412,
			"If-Match does not match the current etag: the description changed since it was read; read it again")), nil
	}
	if p := s.ledElsewhere(req.ClusterId); p != nil {
		return server.DeleteClusterDescription409ApplicationProblemPlusJSONResponse(*p), nil
	}
	delete(s.descriptions, req.ClusterId)
	s.events.publish(server.ResourceKindClusterDescription, v.Id, server.Deleted, req.ClusterId)
	// As the hub: the intent stays, in a next version that covers the
	// machines matched now, as an import's list.
	if in := s.intents[req.ClusterId]; in != nil && !intent.OldForm(in) {
		s.saveIntent(req.ClusterId, textOf(in), in)
	}
	return server.DeleteClusterDescription204Response{}, nil
}

// describedCluster is the hub's answer to a write of a described
// cluster's intent.
const describedCluster = "the cluster has a description: its intent is written by the description only. Push the description, or delete it to write the intent here"

// checkDescription is the hub's check of a description it keeps and
// renders.
func checkDescription(ctx context.Context, u describe.Upload) (*describe.Description, describe.Problems, error) {
	d, ps, err := describe.CheckUpload(ctx, u)
	if err != nil || ps != nil {
		return nil, ps, err
	}
	if ps := intent.RenderProblems(d); ps != nil {
		for i := range ps {
			ps[i].Where = u.File + ": " + ps[i].Where
		}
		return nil, ps, nil
	}
	return d, nil, nil
}

// saveDescribed replaces the cluster's intent with the rendering of its
// description, as the hub does.
func (s *Server) saveDescribed(clusterID string, d *describe.Description) error {
	rendered, ps := d.IntentLayers()
	if ps != nil {
		return fmt.Errorf("memory: a kept description does not render: %v", ps)
	}
	for id := range s.intentLayers[clusterID] {
		s.events.publish(server.ResourceKindIntentLayer, id, server.Deleted, clusterID)
	}
	delete(s.intentLayers, clusterID)
	s.intentLayers[clusterID] = map[string]*server.IntentLayer{}
	for _, r := range rendered {
		target, err := intent.DescribedTarget(r)
		if err != nil {
			return err
		}
		// Kept as the hub keeps it: read, as a layer's target is.
		read, bad := intent.ReadTarget(target)
		if bad != "" {
			return fmt.Errorf("memory: a rendered layer's target: %s", bad)
		}
		t, _, err := intent.StoredTarget(read.JSON)
		if err != nil {
			return err
		}
		l := &server.IntentLayer{Id: s.nextID("ly"), ClusterId: clusterID, Target: t, Patches: ptr(r.Text), Position: int32(r.Position),
			SavedBy: server.Actor{Kind: server.ActorKindAnonymous}, SavedAt: s.now(), Etag: s.nextETag()}
		s.intentLayers[clusterID][l.Id] = l
		s.events.publish(server.ResourceKindIntentLayer, l.Id, server.Created, clusterID)
	}
	prev, has := s.intents[clusterID]
	action := server.Created
	if has {
		action = server.Updated
	} else {
		prev = nil
	}
	in := s.saveIntentOver(clusterID, "", prev, s.describedMachines(clusterID, d), d.Line())
	s.events.publish(server.ResourceKindClusterIntent, in.Id, action, clusterID)
	return nil
}

// describedMachines are the cluster's machines a description names, by the
// keys this server knows of a machine: its host name and its addresses. The
// hub has them from the agent, at each read.
func (s *Server) describedMachines(clusterID string, d *describe.Description) []string {
	ids := []string{}
	for _, m := range s.clusterMachines(clusterID) {
		if slices.ContainsFunc(d.Machines, func(x describe.Machine) bool {
			return x.Role == string(m.Role) && (x.Match.Key == "hostname" && m.Hostname == x.Match.Value ||
				x.Match.Key == "address" && slices.Contains(m.Addresses, x.Match.Value))
		}) {
			ids = append(ids, m.Id)
		}
	}
	slices.Sort(ids)
	return ids
}

// describedProblemType is the hub's type of the problem of a write of a
// described cluster's intent.
const describedProblemType = "https://minosd.io/problems/described-cluster"

func describedProblem() server.Problem {
	p := problem(409, describedCluster)
	p.Type = ptr(describedProblemType)
	return p
}

func describedConfigImportProblem() server.ConfigImportProblem {
	p := configImportProblem(describedCluster, server.ConfigImportConflictDescribedCluster)
	p.Type = ptr(describedProblemType)
	return p
}
