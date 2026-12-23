package memory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	intentcore "github.com/minosfleet/minosd/internal/intent"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// Config imports. There is no agent here: SayConfigImport stands in for
// what an agent's Hello says of imports, and ReadConfigImport for its read.
// An import nobody reads stays pending: this server does not fail one in
// time. Values are kept until the import is deleted or read again.

// configImportValuesFor is how long the values are kept after the read,
// as the hub keeps them (store.ConfigImportValuesFor).
const configImportValuesFor = time.Hour

// configImportsKept is how many imports a cluster keeps
// (store.ConfigImportsKept).
const configImportsKept = 20

type configImport struct {
	view    server.ConfigImport
	reading *intent.ImportReading
}

func configImportLocation(clusterID, id string) string {
	return apiPrefix + "/clusters/" + clusterID + "/config-imports/" + id
}

func configImportProblem(detail string, why server.ConfigImportConflict) server.ConfigImportProblem {
	p := problem(409, detail)
	return server.ConfigImportProblem{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail, Conflict: why}
}

// SayConfigImport records what the cluster's agent says of imports:
// "allowed" or "forbidden", or "" for an agent that does not read them.
func (s *Server) SayConfigImport(clusterID, setting string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.clusters[clusterID]
	if !ok {
		return errors.New("no cluster " + clusterID)
	}
	s.agentImports[clusterID] = setting
	c.Attachment.ConfigImport = nil
	if setting != "" {
		c.Attachment.ConfigImport = ptr(server.ConfigImportPermission(setting))
	}
	s.events.publish(server.ResourceKindCluster, c.Id, server.Updated, c.Id)
	return nil
}

// ReadConfigImport stands in for the agent's read of a pending import:
// machines are those read, unread those it could not read with why.
func (s *Server) ReadConfigImport(id string, machines []intent.ImportMachine, unread map[string]server.ConfigImportMachineReason) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ci, ok := s.configImports[id]
	if !ok {
		return errors.New("no config import " + id)
	}
	if ci.view.State != server.ConfigImportStatePending && ci.view.State != server.ConfigImportStateReading {
		return errors.New("config import " + id + " is not open")
	}
	now := s.now()
	ci.view.Machines = []server.ConfigImportMachine{}
	for _, m := range machines {
		ci.view.Machines = append(ci.view.Machines, server.ConfigImportMachine{MachineId: m.ID, Read: true})
	}
	for mid, why := range unread {
		ci.view.Machines = append(ci.view.Machines, server.ConfigImportMachine{MachineId: mid, Reason: ptr(why)})
	}
	ci.view.ReadAt = &now
	if len(machines) == 0 {
		ci.view.State, ci.view.Failure = server.ConfigImportStateFailed, ptr(server.ConfigImportFailureNoMachineRead)
	} else {
		ci.view.State, ci.view.ExpiresAt = server.ConfigImportStateReady, ptr(now.Add(configImportValuesFor))
		ci.reading = &intent.ImportReading{Machines: append([]intent.ImportMachine{}, machines...)}
	}
	s.events.publish(server.ResourceKindConfigImport, id, server.Updated, ci.view.ClusterId)
	return nil
}

// due is an import as it stands at now: ready past its expiry is expired.
func (s *Server) due(ci *configImport) {
	if ci.view.State == server.ConfigImportStateReady && ci.view.ExpiresAt != nil && !s.now().Before(*ci.view.ExpiresAt) {
		ci.view.State, ci.reading = server.ConfigImportStateExpired, nil
	}
}

// CreateConfigImport records an import, pending, or failed at once when
// the agent does not read imports or its owner forbade them.
func (s *Server) CreateConfigImport(_ context.Context, req server.CreateConfigImportRequestObject) (server.CreateConfigImportResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.CreateConfigImport404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	body := *req.Body
	scope := "createConfigImport/" + req.ClusterId
	prev, reqHash, mismatch := s.replay(scope, req.Params.IdempotencyKey, body)
	if mismatch {
		return server.CreateConfigImport422ApplicationProblemPlusJSONResponse(problem(422, idempotencyMismatch)), nil
	}
	if prev != nil {
		return prev.response.(server.CreateConfigImport201JSONResponse), nil
	}
	ci := &configImport{view: server.ConfigImport{
		Id: s.nextID("ci"), ClusterId: req.ClusterId, State: server.ConfigImportStatePending,
		Machines: []server.ConfigImportMachine{}, RequestedBy: server.Actor{Kind: server.ActorKindAnonymous}, CreatedAt: s.now(),
	}}
	if body.MachineIds != nil {
		ids := *body.MachineIds
		if len(ids) == 0 {
			return server.CreateConfigImport422ApplicationProblemPlusJSONResponse(problem(422, "machineIds is empty: leave it out to read every machine")), nil
		}
		seen := map[string]bool{}
		for _, id := range ids {
			if seen[id] {
				return server.CreateConfigImport422ApplicationProblemPlusJSONResponse(problem(422, "machineIds names a machine twice")), nil
			}
			seen[id] = true
			if m, ok := s.machines[id]; !ok || m.ClusterId != req.ClusterId {
				return server.CreateConfigImport422ApplicationProblemPlusJSONResponse(problem(422, "machineIds names a machine that is not of this cluster")), nil
			}
		}
		ci.view.MachineIds = ptr(append([]string{}, ids...))
	}
	if body.Contract != nil {
		if talosbase.ContractNamed(*body.Contract) == nil {
			return server.CreateConfigImport422ApplicationProblemPlusJSONResponse(problem(422, "contract names a Talos line this hub makes no defaults for")), nil
		}
		ci.view.Contract = ptr(*body.Contract)
	}
	switch s.agentImports[req.ClusterId] {
	case "":
		ci.view.State, ci.view.Failure = server.ConfigImportStateFailed, ptr(server.ConfigImportFailureAgentTooOld)
	case string(server.ConfigImportPermissionForbidden):
		ci.view.State, ci.view.Failure = server.ConfigImportStateFailed, ptr(server.ConfigImportFailureImportForbidden)
	}
	s.configImports[ci.view.Id] = ci
	s.trimConfigImports(req.ClusterId)
	s.events.publish(server.ResourceKindConfigImport, ci.view.Id, server.Created, req.ClusterId)
	resp := server.CreateConfigImport201JSONResponse{Body: clone(ci.view), Headers: server.CreateConfigImport201ResponseHeaders{Location: configImportLocation(req.ClusterId, ci.view.Id)}}
	s.remember(scope, req.Params.IdempotencyKey, reqHash, resp, ci.view.Id)
	return resp, nil
}

// trimConfigImports keeps a cluster's newest configImportsKept imports.
func (s *Server) trimConfigImports(clusterID string) {
	var mine []*configImport
	for _, ci := range s.configImports {
		if ci.view.ClusterId == clusterID {
			mine = append(mine, ci)
		}
	}
	if len(mine) <= configImportsKept {
		return
	}
	slices.SortFunc(mine, func(a, b *configImport) int {
		return strings.Compare(timeKey(a.view.CreatedAt)+a.view.Id, timeKey(b.view.CreatedAt)+b.view.Id)
	})
	for _, ci := range mine[:len(mine)-configImportsKept] {
		delete(s.configImports, ci.view.Id)
		s.events.publish(server.ResourceKindConfigImport, ci.view.Id, server.Deleted, clusterID)
	}
}

var configImportSorts = map[server.ConfigImportSort]sortSpec[server.ConfigImport]{
	server.ConfigImportSortCreatedAt:      {key: func(r server.ConfigImport) string { return timeKey(r.CreatedAt) }},
	server.ConfigImportSortMinusCreatedAt: {key: func(r server.ConfigImport) string { return timeKey(r.CreatedAt) }, desc: true},
}

// ListConfigImports lists a cluster's imports.
func (s *Server) ListConfigImports(_ context.Context, req server.ListConfigImportsRequestObject) (server.ListConfigImportsResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.ListConfigImports404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.ConfigImportSortMinusCreatedAt)
	}
	spec, ok := configImportSorts[*p.Sort]
	if !ok {
		return server.ListConfigImports400ApplicationProblemPlusJSONResponse(problem(400, "unknown sort")), nil
	}
	var items []server.ConfigImport
	for _, ci := range s.configImports {
		if ci.view.ClusterId == req.ClusterId {
			s.due(ci)
			items = append(items, clone(ci.view))
		}
	}
	page, next, err := paginate(items, func(r server.ConfigImport) string { return r.Id }, spec, signature(p, req.ClusterId), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListConfigImports400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListConfigImports200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

func (s *Server) configImportOf(clusterID, id string) (*configImport, bool) {
	ci, ok := s.configImports[id]
	if !ok || ci.view.ClusterId != clusterID {
		return nil, false
	}
	s.due(ci)
	return ci, true
}

// GetConfigImport reads one import.
func (s *Server) GetConfigImport(_ context.Context, req server.GetConfigImportRequestObject) (server.GetConfigImportResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ci, ok := s.configImportOf(req.ClusterId, req.Id)
	if !ok {
		return server.GetConfigImport404ApplicationProblemPlusJSONResponse(problem(404, "no such config import")), nil
	}
	return server.GetConfigImport200JSONResponse(clone(ci.view)), nil
}

// DeleteConfigImport drops an import and its values.
func (s *Server) DeleteConfigImport(_ context.Context, req server.DeleteConfigImportRequestObject) (server.DeleteConfigImportResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.configImportOf(req.ClusterId, req.Id); !ok {
		return server.DeleteConfigImport404ApplicationProblemPlusJSONResponse(problem(404, "no such config import")), nil
	}
	delete(s.configImports, req.Id)
	s.events.publish(server.ResourceKindConfigImport, req.Id, server.Deleted, req.ClusterId)
	return server.DeleteConfigImport204Response{}, nil
}

// conflictOf says why an import has no proposal; nil when it has one.
func conflictOf(ci *configImport) *server.ConfigImportProblem {
	switch ci.view.State {
	case server.ConfigImportStateReady:
		return nil
	case server.ConfigImportStatePending, server.ConfigImportStateReading:
		p := configImportProblem("the agent has not sent its read yet", server.ConfigImportConflictNotReady)
		return &p
	}
	p := configImportProblem("the import failed or its values were dropped: import again", server.ConfigImportConflictNotAvailable)
	return &p
}

// importForm is the hub's: the form asked for, "" for none, and whether an
// import proposes it.
func importForm(f *server.IntentForm) (server.IntentForm, bool) {
	if f == nil {
		return "", true
	}
	return *f, *f == server.IntentFormWhole || *f == server.IntentFormSettings
}

// GetConfigImportProposal reads the intent an import proposes.
func (s *Server) GetConfigImportProposal(_ context.Context, req server.GetConfigImportProposalRequestObject) (server.GetConfigImportProposalResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ci, ok := s.configImportOf(req.ClusterId, req.Id)
	if !ok {
		return server.GetConfigImportProposal404ApplicationProblemPlusJSONResponse(problem(404, "no such config import")), nil
	}
	if c := conflictOf(ci); c != nil {
		return server.GetConfigImportProposal409ApplicationProblemPlusJSONResponse(*c), nil
	}
	form, ok := importForm(req.Params.Form)
	if !ok {
		return server.GetConfigImportProposal409ApplicationProblemPlusJSONResponse(configImportProblem("an import proposes the whole form or the settings form: ask for form whole or settings", server.ConfigImportConflictNotThisForm)), nil
	}
	view, _, err := intent.ProposeImportAs(form, ci.view.Id, ci.view.ClusterId, *ci.view.ReadAt, *ci.reading)
	if err != nil {
		return nil, err
	}
	if in, has := s.intents[req.ClusterId]; has {
		view.ReplacesVersion = ptr(in.Version)
	}
	return server.GetConfigImportProposal200JSONResponse(view), nil
}

// GetConfigImportDescription gives the settings an import proposes as
// description files, as the hub does.
func (s *Server) GetConfigImportDescription(_ context.Context, req server.GetConfigImportDescriptionRequestObject) (server.GetConfigImportDescriptionResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ci, ok := s.configImportOf(req.ClusterId, req.Id)
	if !ok {
		return server.GetConfigImportDescription404ApplicationProblemPlusJSONResponse(problem(404, "no such config import")), nil
	}
	if c := conflictOf(ci); c != nil {
		return server.GetConfigImportDescription409ApplicationProblemPlusJSONResponse(*c), nil
	}
	view, _, err := intent.ProposeSettingsImport(ci.view.Id, ci.view.ClusterId, *ci.view.ReadAt, *ci.reading)
	if err != nil {
		return nil, err
	}
	var version int64
	if in, has := s.intents[req.ClusterId]; has {
		version = in.Version
	}
	ex, err := intent.ExportOfImport(s.clusters[req.ClusterId].Name, view, version, s.clusterMachines(req.ClusterId))
	switch {
	case errors.Is(err, intent.ErrNoVersions):
		return server.GetConfigImportDescription409ApplicationProblemPlusJSONResponse(configImportProblem(err.Error(), server.ConfigImportConflictNoVersions)), nil
	case errors.Is(err, intent.ErrNoSettings):
		return server.GetConfigImportDescription409ApplicationProblemPlusJSONResponse(configImportProblem(err.Error(), server.ConfigImportConflictSettingsNotReady)), nil
	case err != nil:
		return nil, err
	}
	return server.GetConfigImportDescription200JSONResponse(exportView(ex)), nil
}

// SaveConfigImport saves an import's proposal whole as the cluster's
// intent, in the proposal's form.
func (s *Server) SaveConfigImport(_ context.Context, req server.SaveConfigImportRequestObject) (server.SaveConfigImportResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.SaveConfigImport404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	// Only its description writes a described cluster's intent.
	if _, ok := s.descriptions[req.ClusterId]; ok {
		return server.SaveConfigImport409ApplicationProblemPlusJSONResponse(describedConfigImportProblem()), nil
	}
	body := *req.Body
	form, ok := importForm(body.Form)
	if !ok {
		return server.SaveConfigImport409ApplicationProblemPlusJSONResponse(configImportProblem("an import proposes the whole form or the settings form: ask for form whole or settings", server.ConfigImportConflictNotThisForm)), nil
	}
	scope := "saveConfigImport/" + req.ClusterId + "/" + req.Id
	prev, reqHash, mismatch := s.replay(scope, req.Params.IdempotencyKey, body)
	if mismatch {
		return server.SaveConfigImport422ApplicationProblemPlusJSONResponse(intentProblem(422, idempotencyMismatch)), nil
	}
	if prev != nil {
		return prev.response.(server.SaveConfigImport201JSONResponse), nil
	}
	ci, ok := s.configImportOf(req.ClusterId, req.Id)
	if !ok {
		return server.SaveConfigImport404ApplicationProblemPlusJSONResponse(problem(404, "no such config import")), nil
	}
	if c := conflictOf(ci); c != nil {
		return server.SaveConfigImport409ApplicationProblemPlusJSONResponse(*c), nil
	}
	view, parts, err := intent.ProposeImportAs(form, ci.view.Id, ci.view.ClusterId, *ci.view.ReadAt, *ci.reading)
	if err != nil {
		return nil, err
	}
	if view.Form == server.IntentFormSettings && view.Settings.State != server.ConfigImportSettingsReady {
		return server.SaveConfigImport409ApplicationProblemPlusJSONResponse(configImportProblem("the read gives no settings to propose: the proposal's settings says why", server.ConfigImportConflictSettingsNotReady)), nil
	}
	if len(view.RefusedParts) > 0 {
		return server.SaveConfigImport409ApplicationProblemPlusJSONResponse(configImportProblem("the proposal holds parts this hub refuses; refusedParts of the proposal lists them", server.ConfigImportConflictRefusedParts)), nil
	}
	cur, has := s.intents[req.ClusterId]
	if has != (body.IntentVersion != nil) || (has && *body.IntentVersion != cur.Version) {
		return server.SaveConfigImport409ApplicationProblemPlusJSONResponse(configImportProblem("intentVersion does not name the cluster's current intent", server.ConfigImportConflictIntentChanged)), nil
	}
	for id := range s.intentLayers[req.ClusterId] {
		s.events.publish(server.ResourceKindIntentLayer, id, server.Deleted, req.ClusterId)
	}
	delete(s.intentLayers, req.ClusterId)
	text := ""
	for _, p := range parts {
		target, err := intent.PartTarget(p.Target)
		if err != nil {
			return nil, err
		}
		if target == nil {
			text = p.Text
			continue
		}
		if s.intentLayers[req.ClusterId] == nil {
			s.intentLayers[req.ClusterId] = map[string]*server.IntentLayer{}
		}
		l := &server.IntentLayer{Id: s.nextID("ly"), ClusterId: req.ClusterId, Target: *target, Patches: ptr(p.Text),
			SavedBy: server.Actor{Kind: server.ActorKindAnonymous}, SavedAt: s.now(), Etag: s.nextETag()}
		s.intentLayers[req.ClusterId][l.Id] = l
		s.events.publish(server.ResourceKindIntentLayer, l.Id, server.Created, req.ClusterId)
	}
	var replaced *server.ClusterIntent
	action := server.Created
	if has {
		replaced, action = cur, server.Updated
	}
	covers := slices.Sorted(slices.Values(view.MachineIds))
	in := s.saveIntentCovering(req.ClusterId, text, view.Form, replaced, &covers)
	s.setContract(in, view.Contract)
	s.events.publish(server.ResourceKindClusterIntent, in.Id, action, req.ClusterId)
	resp := server.SaveConfigImport201JSONResponse{Body: clone(*in), Headers: server.SaveConfigImport201ResponseHeaders{Location: intentLocation(req.ClusterId)}}
	s.remember(scope, req.Params.IdempotencyKey, reqHash, resp, in.Id)
	return resp, nil
}

// GetConfigImportPreview diffs a machine's read against the intent's text.
// This server knows no label layers and no comparison: only the text is
// rendered, on line 1.14, and the read is not held to a report.
func (s *Server) GetConfigImportPreview(_ context.Context, req server.GetConfigImportPreviewRequestObject) (server.GetConfigImportPreviewResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ci, ok := s.configImportOf(req.ClusterId, req.Id)
	if !ok {
		return server.GetConfigImportPreview404ApplicationProblemPlusJSONResponse(problem(404, "no such config import")), nil
	}
	if c := conflictOf(ci); c != nil {
		return server.GetConfigImportPreview409ApplicationProblemPlusJSONResponse(*c), nil
	}
	in, has := s.intents[req.ClusterId]
	if !has || in.Form != server.IntentFormWhole || in.Patches == nil {
		return server.GetConfigImportPreview409ApplicationProblemPlusJSONResponse(configImportProblem("the cluster's intent is not of the whole form", server.ConfigImportConflictNotWhole)), nil
	}
	for _, m := range ci.reading.Machines {
		if m.ID != req.MachineId {
			continue
		}
		out, shown, err := intent.Preview([]wholeimport.Layer{{Text: *in.Patches}}, m.Text, "1.14")
		switch {
		case errors.Is(err, intent.ErrLineNotManaged):
			return server.GetConfigImportPreview409ApplicationProblemPlusJSONResponse(configImportProblem(err.Error(), server.ConfigImportConflictLineNotManaged)), nil
		case err != nil:
			return server.GetConfigImportPreview409ApplicationProblemPlusJSONResponse(configImportProblem(err.Error(), server.ConfigImportConflictNotPreviewed)), nil
		}
		out.ImportId, out.MachineId, out.IntentVersion, out.ReadAt = ci.view.Id, m.ID, in.Version, *ci.view.ReadAt
		out.PreviewDigest = previewDigest(ci.view.Id, in.Version, intentcore.ShownDigest(shown))
		return server.GetConfigImportPreview200JSONResponse(out), nil
	}
	return server.GetConfigImportPreview409ApplicationProblemPlusJSONResponse(configImportProblem("the import did not read this machine", server.ConfigImportConflictMachineNotRead)), nil
}

// GetConfigImportDifferences compares each covered machine's read with the
// intent's text alone (the stand-in keeps no layers' reach), values on
// both sides; unlike the hub it gives one entry per machine and path, no
// bound and no times.
func (s *Server) GetConfigImportDifferences(_ context.Context, req server.GetConfigImportDifferencesRequestObject) (server.GetConfigImportDifferencesResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ci, ok := s.configImportOf(req.ClusterId, req.Id)
	if !ok {
		return server.GetConfigImportDifferences404ApplicationProblemPlusJSONResponse(problem(404, "no such config import")), nil
	}
	if c := conflictOf(ci); c != nil {
		return server.GetConfigImportDifferences409ApplicationProblemPlusJSONResponse(*c), nil
	}
	in, has := s.intents[req.ClusterId]
	if !has || in.Form != server.IntentFormWhole || in.Patches == nil {
		return server.GetConfigImportDifferences409ApplicationProblemPlusJSONResponse(configImportProblem("the cluster's intent is not of the whole form", server.ConfigImportConflictNotWhole)), nil
	}
	covered := []string{}
	if in.MachineIds != nil {
		covered = *in.MachineIds
	}
	out := server.ConfigImportDifferences{ImportId: ci.view.Id, IntentVersion: in.Version, ReadAt: *ci.view.ReadAt,
		Differences: []server.ConfigImportDifference{}, NotCovered: []string{}, NotRead: []string{}, NotCompared: []string{}}
	r, err := wholeimport.Render([]wholeimport.Layer{{Text: *in.Patches}})
	if err != nil {
		return server.GetConfigImportDifferences409ApplicationProblemPlusJSONResponse(configImportProblem(err.Error(), server.ConfigImportConflictNotPreviewed)), nil
	}
	read := map[string]bool{}
	for _, m := range ci.reading.Machines {
		read[m.ID] = true
		if !slices.Contains(covered, m.ID) {
			out.NotCovered = append(out.NotCovered, m.ID)
			continue
		}
		vs, err := wholeimport.CompareValues(r, m.Text)
		if err != nil {
			out.NotCompared = append(out.NotCompared, m.ID)
			continue
		}
		for _, v := range vs {
			d := server.ConfigImportDifference{Document: v.Path.Document, Path: v.Path.Path, State: server.IntentPathState(v.State),
				Machines: []server.ConfigImportDifferenceMachine{{MachineId: m.ID}}}
			if v.Hub != "" {
				d.Hub = &v.Hub
			}
			if v.Cluster != "" {
				d.Cluster = &v.Cluster
			}
			if v.ClusterAt != "" {
				d.ClusterAt = &v.ClusterAt
			}
			out.Differences = append(out.Differences, d)
		}
	}
	for _, id := range covered {
		if !read[id] {
			out.NotRead = append(out.NotRead, id)
		}
	}
	return server.GetConfigImportDifferences200JSONResponse(out), nil
}

// PlanConfigImportResolution: the stand-in keeps no comparisons to judge
// a resolution by, so it makes none.
func (s *Server) PlanConfigImportResolution(_ context.Context, req server.PlanConfigImportResolutionRequestObject) (server.PlanConfigImportResolutionResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.configImportOf(req.ClusterId, req.Id); !ok {
		return server.PlanConfigImportResolution404ApplicationProblemPlusJSONResponse(problem(404, "no such config import")), nil
	}
	return server.PlanConfigImportResolution409ApplicationProblemPlusJSONResponse(configImportProblem("the in-memory server makes no resolution", server.ConfigImportConflictNotResolved)), nil
}

// ResolveConfigImport: as PlanConfigImportResolution.
func (s *Server) ResolveConfigImport(_ context.Context, req server.ResolveConfigImportRequestObject) (server.ResolveConfigImportResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.descriptions[req.ClusterId]; ok {
		return server.ResolveConfigImport409ApplicationProblemPlusJSONResponse(describedConfigImportProblem()), nil
	}
	if _, ok := s.configImportOf(req.ClusterId, req.Id); !ok {
		return server.ResolveConfigImport404ApplicationProblemPlusJSONResponse(problem(404, "no such config import")), nil
	}
	return server.ResolveConfigImport409ApplicationProblemPlusJSONResponse(configImportProblem("the in-memory server makes no resolution", server.ConfigImportConflictNotResolved)), nil
}

// previewDigest is what this server's preview was given on: the import,
// the intent's version and the differences of the read against the text.
func previewDigest(importID string, version int64, shown string) string {
	sum := sha256.Sum256([]byte(importID + "\x00" + strconv.FormatInt(version, 10) + "\x00" + shown))
	return hex.EncodeToString(sum[:])
}

// previewedHeld is the hub's previewed check on this server: each machine
// named must be one of the request, read by the import, and previewed as
// the import's read and the text give now. why is empty when all hold.
func (s *Server) previewedHeld(ci *configImport, in *server.ClusterIntent, chosen []string, previewed []server.ApplyPreviewed) string {
	for _, p := range previewed {
		if chosen != nil && !slices.Contains(chosen, p.MachineId) {
			return "machine " + p.MachineId + " of previewed is not a machine of the request: leave it out of previewed"
		}
		held := false
		for _, m := range ci.reading.Machines {
			if m.ID != p.MachineId || in.Patches == nil {
				continue
			}
			if _, shown, err := intent.Preview([]wholeimport.Layer{{Text: *in.Patches}}, m.Text, "1.14"); err == nil {
				held = previewDigest(ci.view.Id, in.Version, intentcore.ShownDigest(shown)) == p.PreviewDigest
			}
		}
		if !held {
			return "machine " + p.MachineId + " is now compared otherwise than its preview was given on: look at its preview again"
		}
	}
	return ""
}
