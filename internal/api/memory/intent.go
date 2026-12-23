package memory

import (
	"context"
	"fmt"
	"slices"

	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// A cluster's intent and the agent's reports against it. The text is held
// to package intent before it is kept, as the hub holds it. A machine has a
// report only when one was given with ReportIntent; every other machine's
// report is "not compared".

func intentProblem(status int, detail string) server.IntentProblem {
	p := problem(status, detail)
	return server.IntentProblem{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail}
}

// intentVersionsKept is how many versions of a cluster's intent are kept,
// as the hub's store keeps them (store.IntentVersionsKept); the conformance
// test trims both at the same number.
const intentVersionsKept = 100

// intentVersionsHeldKept is how many versions are kept beside those, the
// last an apply left a machine holding (store.IntentVersionsHeldKept).
const intentVersionsHeldKept = 2

func intentLocation(clusterID string) string { return apiPrefix + "/clusters/" + clusterID + "/intent" }

// saveIntent makes the next version of a cluster's intent from an accepted
// text. The version is one more than the last one given to the cluster,
// also when that intent was deleted.
// wholeHeld is the hub's answer to the revert of an apply over an intent of
// the whole form, which does not have it yet.
const wholeHeld = "the intent is the machines' whole configuration, saved from a config import: an apply is not reverted in it. Convert it to settings, or edit the text or a layer, or save a new import"

// wholeIntent says whether the cluster's intent is of the whole form.
func (s *Server) wholeIntent(clusterID string) bool {
	in, ok := s.intents[clusterID]
	return ok && in.Form == server.IntentFormWhole
}

func (s *Server) saveIntent(clusterID, text string, prev *server.ClusterIntent) *server.ClusterIntent {
	form := server.IntentFormPatches
	if prev != nil && prev.Form != "" {
		form = prev.Form
	}
	return s.saveIntentForm(clusterID, text, form, prev)
}

// saveIntentForm is saveIntent with the form given: only the save of a
// config import writes the whole form.
func (s *Server) saveIntentForm(clusterID, text string, form server.IntentForm, prev *server.ClusterIntent) *server.ClusterIntent {
	// A version of the whole or the settings form covers the machines the
	// one before it covered, as the hub keeps them.
	var covers *[]string
	if prev != nil && prev.Form == form && form != server.IntentFormPatches && prev.MachineIds != nil {
		ids := slices.Clone(*prev.MachineIds)
		covers = &ids
	}
	return s.saveIntentCovering(clusterID, text, form, prev, covers)
}

// saveIntentCovering is saveIntentForm with the machines a version of the
// whole or the settings form covers given.
func (s *Server) saveIntentCovering(clusterID, text string, form server.IntentForm, prev *server.ClusterIntent, covers *[]string) *server.ClusterIntent {
	if form != server.IntentFormPatches && covers == nil {
		covers = &[]string{}
	}
	if form == server.IntentFormPatches {
		covers = nil
	}
	var contract *server.TalosLine
	if prev != nil && prev.Form == form {
		contract = prev.Contract
	}
	s.intentVersions[clusterID]++
	now := s.now()
	in := &server.ClusterIntent{
		Id:         s.nextID("in"),
		ClusterId:  clusterID,
		Version:    s.intentVersions[clusterID],
		SavedBy:    server.Actor{Kind: server.ActorKindAnonymous},
		SavedAt:    now,
		CreatedAt:  now,
		Etag:       s.nextETag(),
		Form:       form,
		MachineIds: covers,
		Contract:   contract,
	}
	// An intent that holds only targeted layers has no text of its own.
	if text != "" {
		in.Patches, in.Digest = ptr(text), ptr(intent.Digest(text))
	}
	if prev != nil {
		in.Id, in.CreatedAt = prev.Id, prev.CreatedAt
		// The text's removals stay with the text, as the hub keeps them.
		if textOf(prev) == text {
			in.Removals = prev.Removals
		}
	}
	s.intents[clusterID] = in
	layers := s.versionLayers(clusterID)
	kept := append(s.intentHistory[clusterID], server.ClusterIntentVersion{
		Id: fmt.Sprintf("%s@%d", clusterID, in.Version), ClusterId: clusterID, Version: in.Version, Patches: in.Patches, Digest: in.Digest, SavedBy: in.SavedBy, SavedAt: in.SavedAt, Form: form,
		Layers: &layers, MachineIds: covers, Contract: contract,
	})
	if n := len(kept) - intentVersionsKept; n > 0 {
		held := s.lastHeldVersions(clusterID)
		newest := slices.Clone(kept[n:])
		kept = append(slices.DeleteFunc(kept[:n:n], func(v server.ClusterIntentVersion) bool { return !slices.Contains(held, v.Version) }), newest...)
	}
	s.intentHistory[clusterID] = kept
	return in
}

// lastHeldVersions are the last versions an apply left a machine of the
// cluster holding, the newest apply first.
func (s *Server) lastHeldVersions(clusterID string) []int64 {
	var of []*server.ApplyRequest
	for _, r := range s.applyRequests {
		if r.ClusterId == clusterID && (r.State == server.ApplyDone || slices.ContainsFunc(r.Machines, func(m server.MachineApplyProgress) bool { return m.State == server.MachineApplyConfirmed })) {
			of = append(of, r)
		}
	}
	slices.SortFunc(of, func(a, b *server.ApplyRequest) int { return b.CreatedAt.Compare(a.CreatedAt) })
	var out []int64
	for _, r := range of {
		if len(out) < intentVersionsHeldKept && !slices.Contains(out, r.IntentVersion) {
			out = append(out, r.IntentVersion)
		}
	}
	return out
}

// CreateClusterIntent declares a cluster's intent.
func (s *Server) CreateClusterIntent(_ context.Context, req server.CreateClusterIntentRequestObject) (server.CreateClusterIntentResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.CreateClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	// Only its description writes a described cluster's intent.
	if _, ok := s.descriptions[req.ClusterId]; ok {
		return server.CreateClusterIntent409ApplicationProblemPlusJSONResponse(describedProblem()), nil
	}
	scope := "createClusterIntent/" + req.ClusterId
	prev, reqHash, mismatch := s.replay(scope, req.Params.IdempotencyKey, req.Body)
	if mismatch {
		return server.CreateClusterIntent422ApplicationProblemPlusJSONResponse(intentProblem(422, idempotencyMismatch)), nil
	}
	if prev != nil {
		return prev.response.(server.CreateClusterIntent201JSONResponse), nil
	}
	if _, ok := s.intents[req.ClusterId]; ok {
		return server.CreateClusterIntent409ApplicationProblemPlusJSONResponse(problem(409,
			"the cluster has an intent; read it and replace it with its etag")), nil
	}
	if req.Body.Contract == nil && !s.PatchesStart {
		return server.CreateClusterIntent422ApplicationProblemPlusJSONResponse(intentProblem(422, intent.StartNeedsContract)), nil
	}
	form := server.IntentFormPatches
	if req.Body.Contract != nil {
		form = server.IntentFormSettings
	}
	if refused := checkTextAs(form, textOfBody(req.Body.Patches)); refused != nil {
		return server.CreateClusterIntent422ApplicationProblemPlusJSONResponse(intent.Refused(refused)), nil
	}
	if req.Body.Contract != nil && talosbase.ContractNamed(*req.Body.Contract) == nil {
		return server.CreateClusterIntent422ApplicationProblemPlusJSONResponse(intentProblem(422, "contract names a Talos line this hub makes no defaults for")), nil
	}
	in := s.saveIntentForm(req.ClusterId, textOfBody(req.Body.Patches), form, nil)
	s.setContract(in, req.Body.Contract)
	s.events.publish(server.ResourceKindClusterIntent, in.Id, server.Created, req.ClusterId)
	resp := server.CreateClusterIntent201JSONResponse{
		Body:    clone(*in),
		Headers: server.CreateClusterIntent201ResponseHeaders{ETag: quoteETag(in.Etag), Location: intentLocation(req.ClusterId)},
	}
	s.remember(scope, req.Params.IdempotencyKey, reqHash, resp, in.Id)
	return resp, nil
}

// setContract gives an intent just saved its contract, and its version in
// the history with it; nil for a form that has none.
func (s *Server) setContract(in *server.ClusterIntent, contract *server.TalosLine) {
	if contract == nil {
		return
	}
	in.Contract = ptr(*contract)
	kept := s.intentHistory[in.ClusterId]
	kept[len(kept)-1].Contract = in.Contract
}

// textOf is the stored text of an intent.
func textOf(in *server.ClusterIntent) string {
	if in == nil || in.Patches == nil {
		return ""
	}
	return *in.Patches
}

// textOfBody is the text a write sends: empty for none.
func textOfBody(patches *string) string {
	if patches == nil {
		return ""
	}
	return *patches
}

// checkText judges a text; no text is not refused.
func checkText(text string) []server.IntentRefusedPart {
	if text == "" {
		return nil
	}
	_, refused := intent.Check(text)
	return refused
}

// checkTextAs judges a stored text of the given form, as the hub does.
func checkTextAs(form server.IntentForm, text string) []server.IntentRefusedPart {
	switch form {
	case server.IntentFormSettings:
		return intent.CheckSettingsText(text)
	case server.IntentFormWhole:
	default:
		return checkText(text)
	}
	if text == "" {
		return nil
	}
	_, refused := intent.CheckWhole(text)
	return refused
}

// checkLayerAs is checkTextAs for a layer's text: a layer of the whole form
// may also remove what broader parts set.
func checkLayerAs(form server.IntentForm, text string) []server.IntentRefusedPart {
	if form != server.IntentFormWhole {
		return checkTextAs(form, text)
	}
	if text == "" {
		return nil
	}
	_, refused := intent.CheckWholeLayer(text)
	return refused
}

// formOf is the form of a cluster's intent: the patches form when it has
// none, as a layer creates it.
func (s *Server) formOf(clusterID string) server.IntentForm {
	if in, ok := s.intents[clusterID]; ok && in.Form != "" {
		return in.Form
	}
	return server.IntentFormPatches
}

// readable is an intent as a read shows it: a stored text this hub refuses
// is shown with its refused parts and without its text, as the hub does.
func readable(in *server.ClusterIntent) server.ClusterIntent {
	out := clone(*in)
	if refused := checkTextAs(in.Form, textOf(in)); refused != nil {
		out.Patches, out.Digest, out.Refused = nil, nil, &refused
	}
	return out
}

// GetClusterIntent reads a cluster's intent.
func (s *Server) GetClusterIntent(_ context.Context, req server.GetClusterIntentRequestObject) (server.GetClusterIntentResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.GetClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	in, ok := s.intents[req.ClusterId]
	if !ok {
		return server.GetClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "the cluster has no intent")), nil
	}
	body := readable(in)
	if d, ok := s.descriptions[req.ClusterId]; ok {
		v := d.Version
		body.DescriptionVersion = &v
	}
	return server.GetClusterIntent200JSONResponse{Body: body, Headers: server.GetClusterIntent200ResponseHeaders{ETag: quoteETag(in.Etag)}}, nil
}

// ReplaceClusterIntent replaces the text. The same text keeps the version
// and answers 200 whatever If-Match says (RFC 9110, section 13.1.1).
func (s *Server) ReplaceClusterIntent(_ context.Context, req server.ReplaceClusterIntentRequestObject) (server.ReplaceClusterIntentResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.ReplaceClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	// Only its description writes a described cluster's intent.
	if _, ok := s.descriptions[req.ClusterId]; ok {
		return server.ReplaceClusterIntent409ApplicationProblemPlusJSONResponse(describedProblem()), nil
	}
	in, ok := s.intents[req.ClusterId]
	if !ok {
		return server.ReplaceClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "the cluster has no intent")), nil
	}
	text := textOfBody(req.Body.Patches)
	refused := checkTextAs(s.formOf(req.ClusterId), text)
	if textOf(in) != text {
		if !matchesIfMatch(req.Params.IfMatch, in.Etag) {
			return server.ReplaceClusterIntent412ApplicationProblemPlusJSONResponse(problem(412,
				"If-Match does not match the current etag; read the intent again")), nil
		}
		if refused != nil {
			return server.ReplaceClusterIntent422ApplicationProblemPlusJSONResponse(intent.Refused(refused)), nil
		}
		if !answerFits(text, s.layerBytes(req.ClusterId), len(s.intentLayers[req.ClusterId])) {
			return server.ReplaceClusterIntent409ApplicationProblemPlusJSONResponse(problem(409, answerTooLarge)), nil
		}
		// Reports against a text this hub refuses go with it, as the hub's.
		if !intent.Serves(textOf(in)) {
			delete(s.intentReports, req.ClusterId)
		}
		in = s.saveIntent(req.ClusterId, text, in)
		s.events.publish(server.ResourceKindClusterIntent, in.Id, server.Updated, req.ClusterId)
	} else if refused != nil {
		// The same text, which this hub refuses: it is not kept as it is.
		return server.ReplaceClusterIntent422ApplicationProblemPlusJSONResponse(intent.Refused(refused)), nil
	}
	return server.ReplaceClusterIntent200JSONResponse{Body: clone(*in), Headers: server.ReplaceClusterIntent200ResponseHeaders{ETag: quoteETag(in.Etag)}}, nil
}

// DeleteClusterIntent deletes a cluster's intent; its version numbers stay
// given.
func (s *Server) DeleteClusterIntent(_ context.Context, req server.DeleteClusterIntentRequestObject) (server.DeleteClusterIntentResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.DeleteClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	// Only its description writes a described cluster's intent.
	if _, ok := s.descriptions[req.ClusterId]; ok {
		return server.DeleteClusterIntent409ApplicationProblemPlusJSONResponse(describedProblem()), nil
	}
	in, ok := s.intents[req.ClusterId]
	if !ok {
		return server.DeleteClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "the cluster has no intent")), nil
	}
	if req.Params.IfMatch != nil && !matchesIfMatch(*req.Params.IfMatch, in.Etag) {
		return server.DeleteClusterIntent412ApplicationProblemPlusJSONResponse(problem(412, "If-Match does not match the current etag; read the intent again")), nil
	}
	delete(s.intents, req.ClusterId)
	delete(s.intentReports, req.ClusterId)
	// The layers go with the intent.
	for id := range s.intentLayers[req.ClusterId] {
		s.events.publish(server.ResourceKindIntentLayer, id, server.Deleted, req.ClusterId)
	}
	delete(s.intentLayers, req.ClusterId)
	s.events.publish(server.ResourceKindClusterIntent, in.Id, server.Deleted, req.ClusterId)
	return server.DeleteClusterIntent204Response{}, nil
}

func (s *Server) clusterMachines(clusterID string) []server.Machine {
	var out []server.Machine
	for _, m := range s.machines {
		if m.ClusterId == clusterID {
			out = append(out, clone(*m))
		}
	}
	return out
}

// ListIntentPaths lists the paths of a cluster's intent with their counts.
func (s *Server) ListIntentPaths(_ context.Context, req server.ListIntentPathsRequestObject) (server.ListIntentPathsResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.ListIntentPaths404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.Position)
	}
	var items []server.IntentPathSummary
	if in, ok := s.intents[req.ClusterId]; ok && (textOf(in) != "" || len(s.intentLayers[req.ClusterId]) > 0) {
		for _, sum := range s.setSummaries(in) {
			if intent.KeepPath(sum, p) {
				items = append(items, sum)
			}
		}
	}
	key, desc := intent.PathSortKey(*p.Sort)
	page, next, err := paginate(items, intent.PathID, sortSpec[server.IntentPathSummary]{key: key, desc: desc}, signature(p, req.ClusterId), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListIntentPaths400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListIntentPaths200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// ListIntentReports lists every machine of a cluster with its report.
func (s *Server) ListIntentReports(_ context.Context, req server.ListIntentReportsRequestObject) (server.ListIntentReportsResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.ListIntentReports404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.IntentReportHostname)
	}
	var items []server.IntentReport
	for _, m := range s.clusterMachines(req.ClusterId) {
		if r := s.reportOf(m); intent.KeepReport(r, p) {
			items = append(items, r)
		}
	}
	key, desc := intent.ReportSortKey(*p.Sort)
	page, next, err := paginate(items, func(r server.IntentReport) string { return r.MachineId }, sortSpec[server.IntentReport]{key: key, desc: desc}, signature(p, req.ClusterId), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListIntentReports400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListIntentReports200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetMachineIntentReport reads one machine's report.
func (s *Server) GetMachineIntentReport(_ context.Context, req server.GetMachineIntentReportRequestObject) (server.GetMachineIntentReportResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	m, ok := s.machines[req.MachineId]
	if !ok {
		return server.GetMachineIntentReport404ApplicationProblemPlusJSONResponse(problem(404, "no such machine")), nil
	}
	return server.GetMachineIntentReport200JSONResponse(s.reportOf(clone(*m))), nil
}

// intentVersionKey orders versions by number as text.
func intentVersionKey(v server.ClusterIntentVersion) string { return fmt.Sprintf("%020d", v.Version) }

// readableVersion is a kept version as a read shows it: without its text in
// a list, and without text and digest, with the refused parts, when this
// hub refuses the text, as the hub does.
func readableVersion(v server.ClusterIntentVersion, withText bool) server.ClusterIntentVersion {
	out := clone(v)
	text := ""
	if v.Patches != nil {
		text = *v.Patches
	}
	if !withText {
		out.Patches, out.Layers = nil, nil
	}
	if refused := checkTextAs(v.Form, text); refused != nil {
		out.Patches, out.Digest, out.Refused = nil, nil, &refused
	}
	if out.Layers != nil {
		for i := range *out.Layers {
			l := &(*out.Layers)[i]
			if refused := checkLayerAs(v.Form, textOfBody(l.Patches)); refused != nil {
				l.Patches, l.Refused = nil, &refused
			}
		}
	}
	return out
}

// ListClusterIntentVersions lists the kept versions of a cluster's intent.
func (s *Server) ListClusterIntentVersions(_ context.Context, req server.ListClusterIntentVersionsRequestObject) (server.ListClusterIntentVersionsResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.ListClusterIntentVersions404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.IntentVersionDescending)
	}
	items := slices.Clone(s.intentHistory[req.ClusterId])
	spec := sortSpec[server.ClusterIntentVersion]{key: intentVersionKey, desc: *p.Sort == server.IntentVersionDescending}
	page, next, err := paginate(items, intentVersionKey, spec, signature(p, req.ClusterId), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListClusterIntentVersions400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	out := make([]server.ClusterIntentVersion, len(page))
	for i, v := range page {
		out[i] = readableVersion(v, false)
	}
	return server.ListClusterIntentVersions200JSONResponse{Items: out, NextCursor: next}, nil
}

// GetClusterIntentVersion reads one kept version with its text.
func (s *Server) GetClusterIntentVersion(_ context.Context, req server.GetClusterIntentVersionRequestObject) (server.GetClusterIntentVersionResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.GetClusterIntentVersion404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	for _, v := range s.intentHistory[req.ClusterId] {
		if v.Version == req.Version {
			return server.GetClusterIntentVersion200JSONResponse(readableVersion(v, true)), nil
		}
	}
	return server.GetClusterIntentVersion404ApplicationProblemPlusJSONResponse(problem(404, "the cluster has no such version of its intent, or it is no longer kept")), nil
}
