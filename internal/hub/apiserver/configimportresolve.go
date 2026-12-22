package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/events"
	core "github.com/minosfleet/minosd/internal/intent"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
	"github.com/minosfleet/minosd/internal/store"
)

// A resolution takes values of an import's read into the intent. The hub
// edits the parts' texts and judges each edit by rendering the machines
// it reaches: an edit stands only where every machine read and compared
// then differs from its read exactly as before, less the paths taken for
// it. A value goes into the part that set it when that part reaches only
// machines that chose it alike and were read and compared (a part that
// may reach a machine the hub cannot render, as the text and the role and
// label layers do when a covered machine was not read or not compared, is
// never edited for others); else into each machine's own layer. The values
// are the read's: nothing more leaves a cluster.

// resolveMachine is a machine the resolution can render: read, and its
// parts known.
type resolveMachine struct {
	id    string
	read  string
	parts []string // the parts that reach it, broader first; "" is the text
}

type resolver struct {
	texts    map[string]string // part id to text; "" is the intent's text
	order    []string          // existing parts, broader first
	own      map[string]string // machine id to its layer's part id
	made     []string          // machines given a layer of their own
	machines map[string]*resolveMachine
	expect   map[string][]wholeimport.Valued
	// broadOK says whether the text and the role and label layers may be
	// edited: every covered machine is read and compared.
	broadOK bool
}

// madeID is the part id of a layer the resolution makes for a machine.
func madeID(machine string) string { return "+" + machine }

func (r *resolver) layersOf(m *resolveMachine) []wholeimport.Layer {
	out := make([]wholeimport.Layer, 0, len(m.parts))
	for _, p := range m.parts {
		out = append(out, wholeimport.Layer{Name: p, Text: r.texts[p]})
	}
	return out
}

func (r *resolver) diffsOf(m *resolveMachine) ([]wholeimport.Valued, wholeimport.Rendering, error) {
	rd, err := wholeimport.Render(r.layersOf(m))
	if err != nil {
		return nil, rd, err
	}
	vs, err := wholeimport.CompareValues(rd, m.read)
	return vs, rd, err
}

// valuedKey is what a difference is judged by, its part's name aside for
// a made layer (which has no id before it is saved).
func valuedKey(v wholeimport.Valued) string {
	return strings.Join([]string{v.Path.Document, v.Path.Path, v.State, v.Layer, v.Hub, v.Cluster, v.ClusterAt}, "\x00")
}

func sameDiffs(a, b []wholeimport.Valued) bool {
	if len(a) != len(b) {
		return false
	}
	ka, kb := make([]string, len(a)), make([]string, len(b))
	for i := range a {
		ka[i], kb[i] = valuedKey(a[i]), valuedKey(b[i])
	}
	sort.Strings(ka)
	sort.Strings(kb)
	return slices.Equal(ka, kb)
}

// reaching are the machines a part reaches.
func (r *resolver) reaching(part string) []*resolveMachine {
	var out []*resolveMachine
	for _, m := range r.machines {
		if slices.Contains(m.parts, part) {
			out = append(out, m)
		}
	}
	return out
}

// try makes edit on the part's text and keeps it when every machine the
// part reaches then differs as expected.
func (r *resolver) try(part string, edit func(text string) (string, bool, error)) (bool, error) {
	before := r.texts[part]
	after, ok, err := edit(before)
	if err != nil || !ok {
		return false, err
	}
	r.texts[part] = after
	for _, m := range r.reaching(part) {
		got, _, err := r.diffsOf(m)
		if err != nil || !sameDiffs(got, r.expect[m.id]) {
			r.texts[part] = before
			return false, nil
		}
	}
	return true, nil
}

// ownPart is the machine's own layer, made when it has none.
func (r *resolver) ownPart(m *resolveMachine) string {
	if p, ok := r.own[m.id]; ok {
		return p
	}
	p := madeID(m.id)
	r.own[m.id] = p
	r.texts[p] = ""
	r.made = append(r.made, m.id)
	m.parts = append(m.parts, p)
	return p
}

// under says whether a difference's path is at or under the field names
// of a document (all of it for none).
func under(v wholeimport.Valued, doc string, names []string) bool {
	if v.Path.Document != doc {
		return false
	}
	if len(names) == 0 {
		return true
	}
	return len(v.Names) >= len(names) && slices.Equal(v.Names[:len(names)], names)
}

// edits are the edits that give a machine the cluster's value of v: in
// the part that set it (broad), and in the machine's own layer (own).
func edits(v wholeimport.Valued, read, rendered string) (broad, own func(string) (string, bool, error)) {
	doc := v.Path.Document
	names := v.Names
	if len(v.AtNames) > 0 {
		names = v.AtNames
	}
	switch {
	case v.Path.Path == "" && v.Cluster != "":
		add := func(t string) (string, bool, error) {
			s, err := wholeimport.AddDocument(t, v.Cluster)
			return s, err == nil, err
		}
		return add, add
	case v.Path.Path == "":
		return func(t string) (string, bool, error) { return wholeimport.RemoveDocument(t, doc) },
			func(t string) (string, bool, error) {
				s, err := wholeimport.DeleteDocument(t, doc, rendered)
				return s, err == nil, err
			}
	case v.Cluster != "":
		set := func(t string) (string, bool, error) {
			s, err := wholeimport.SetField(t, doc, names, v.Cluster, read)
			return s, err == nil, err
		}
		return set, set
	default:
		return func(t string) (string, bool, error) { return wholeimport.RemoveField(t, doc, names) },
			func(t string) (string, bool, error) {
				s, err := wholeimport.DeleteField(t, doc, names, rendered)
				return s, err == nil, err
			}
	}
}

// errNotResolved carries the detail of a resolution the hub cannot make.
type errNotResolved struct{ detail string }

func (e errNotResolved) Error() string { return e.detail }

// errNotADifference carries the detail of a choice that is not one.
type errNotADifference struct{ detail string }

func (e errNotADifference) Error() string { return e.detail }

// take gives the machines named the cluster's value at one difference.
func (r *resolver) take(t server.ConfigImportTake) error {
	var (
		ms   []*resolveMachine
		v    wholeimport.Valued
		seen bool
	)
	if len(t.MachineIds) == 0 {
		return errNotADifference{"a choice names no machine"}
	}
	for _, id := range t.MachineIds {
		m := r.machines[id]
		if m == nil || slices.ContainsFunc(ms, func(x *resolveMachine) bool { return x.id == id }) {
			return errNotADifference{"machine " + id + " is not one the import read and the hub compared, or is named twice"}
		}
		found := false
		for _, d := range r.expect[id] {
			if d.Path.Document == t.Document && d.Path.Path == t.Path {
				if seen && valuedKey(d) != valuedKey(v) {
					return errNotADifference{"the machines differ unlike at " + t.Document + " " + t.Path}
				}
				v, seen, found = d, true, true
			}
		}
		if !found {
			return errNotADifference{"machine " + id + " does not differ at " + t.Document + " " + t.Path + " now"}
		}
		ms = append(ms, m)
	}
	// What the machines named are to differ by after: less the path, what
	// is under it, and what is under the value the cluster holds above it.
	names := v.Names
	if len(v.AtNames) > 0 {
		names = v.AtNames
	}
	for _, m := range ms {
		r.expect[m.id] = slices.DeleteFunc(slices.Clone(r.expect[m.id]), func(d wholeimport.Valued) bool { return under(d, v.Path.Document, names) })
	}
	// The part that set the path: the text for a document, an extra path
	// or the text's own value.
	part := v.Layer
	if v.Path.Path == "" || v.State == wholeimport.Extra {
		part = ""
	}
	reached := r.reaching(part)
	if r.broadOK || r.isOwn(part) {
		all := len(reached) > 0
		for _, m := range reached {
			if !slices.Contains(ms, m) {
				all = false
			}
		}
		if all {
			_, rendered, err := r.diffsOf(ms[0])
			if err != nil {
				return err
			}
			broad, _ := edits(v, ms[0].read, rendered.Text)
			ok, err := r.try(part, broad)
			if err != nil || ok {
				return err
			}
		}
	}
	for _, m := range ms {
		_, rendered, err := r.diffsOf(m)
		if err != nil {
			return err
		}
		_, own := edits(v, m.read, rendered.Text)
		ok, err := r.try(r.ownPart(m), own)
		if err != nil {
			return err
		}
		if !ok {
			return errNotResolved{"no edit gives machine " + m.id + " the cluster's value at " + v.Path.Document + " " + v.Path.Path + " and leaves the rest as it was"}
		}
	}
	return nil
}

func (r *resolver) isOwn(part string) bool {
	for _, p := range r.own {
		if p == part {
			return true
		}
	}
	return false
}

// add takes a machine into the configuration: each value of its read
// that differs from what reaches it goes into its own layer.
func (r *resolver) add(m *resolveMachine) error {
	r.machines[m.id] = m
	part := r.ownPart(m)
	for range 2 * intent.MaxPaths {
		vs, rendered, err := r.diffsOf(m)
		if err != nil {
			return errNotResolved{"machine " + m.id + ": its parts cannot be rendered"}
		}
		if len(vs) == 0 {
			return nil
		}
		v := vs[0]
		names := v.Names
		if len(v.AtNames) > 0 {
			names = v.AtNames
		}
		r.expect[m.id] = slices.DeleteFunc(slices.Clone(vs), func(d wholeimport.Valued) bool { return under(d, v.Path.Document, names) })
		_, own := edits(v, m.read, rendered.Text)
		ok, err := r.try(part, own)
		if err != nil {
			return err
		}
		if !ok {
			return errNotResolved{"machine " + m.id + ": no edit of its own layer gives it its value at " + v.Path.Document + " " + v.Path.Path}
		}
	}
	return errNotResolved{"machine " + m.id + ": its differences do not end"}
}

// resolution is a resolution computed against one version of the intent.
type resolution struct {
	version int64
	digest  string
	readAt  int64
	text    string // the intent's text as read
	r       *resolver
	added   []string
	covers  []string
	form    server.IntentForm
	// refused are the parts of a result the hub refuses (422).
	refused []server.IntentRefusedPart
	// layers are the version's layers as read, by id.
	layers map[string]store.IntentLayer
}

// planResolution computes a resolution from what the store holds; a
// problem is the answer to give instead.
func (s *Server) planResolution(ctx context.Context, clusterID, importID string, body server.ConfigImportResolution) (*resolution, *server.ConfigImportProblem, int, error) {
	var (
		found, importFound, hasIntent bool
		row                           store.ConfigImport
		conflict                      *server.ConfigImportProblem
		set                           intentSet
		reports                       []store.IntentReport
		machines                      []server.Machine
	)
	err := s.store.Read(ctx, func(q store.Queries) (err error) {
		if found, err = clusterExists(ctx, q, clusterID); err != nil || !found {
			return err
		}
		if row, importFound, conflict, err = s.readyImport(ctx, q, clusterID, importID); err != nil || !importFound || conflict != nil {
			return err
		}
		if set, hasIntent, err = readIntentSet(ctx, q, clusterID); err != nil || !hasIntent {
			return err
		}
		if isSettings(&set.ClusterIntent) {
			machines, err = clusterMachines(ctx, q, clusterID)
			return err
		}
		reports, err = q.ListIntentReports(ctx, clusterID)
		return err
	})
	refuse := func(detail string, why server.ConfigImportConflict) (*resolution, *server.ConfigImportProblem, int, error) {
		p := configImportProblem(detail, why)
		return nil, &p, 409, nil
	}
	switch {
	case err != nil:
		return nil, nil, 0, err
	case !found:
		return nil, nil, 404, nil
	case !importFound:
		return nil, nil, 404, nil
	case conflict != nil:
		return nil, conflict, 409, nil
	case !hasIntent || !heldForm(&set.ClusterIntent):
		return refuse("the cluster's intent is not of the whole or the settings form: save the import instead", server.ConfigImportConflictNotWhole)
	case set.Version != body.IntentVersion:
		return refuse("intentVersion does not name the cluster's current intent", server.ConfigImportConflictIntentChanged)
	}
	var reading intent.ImportReading
	if err := json.Unmarshal([]byte(row.Reading.String), &reading); err != nil {
		return nil, nil, 0, fmt.Errorf("config import %s: reading: %w", row.ID, err)
	}
	if isSettings(&set.ClusterIntent) {
		return planAdd(ctx, set, machines, reading, row.ReadAt.Int64, body)
	}
	parts, err := set.wholeParts()
	if err != nil {
		return nil, nil, 0, err
	}
	byMachine := map[string]store.IntentReport{}
	for _, rep := range reports {
		byMachine[rep.MachineID] = rep
	}
	covered := set.covered()
	r := &resolver{texts: map[string]string{}, own: map[string]string{}, machines: map[string]*resolveMachine{}, expect: map[string][]wholeimport.Valued{}, broadOK: true}
	out := &resolution{version: set.Version, digest: set.digest, text: set.Patches, readAt: row.ReadAt.Int64, form: server.IntentFormWhole, r: r, layers: map[string]store.IntentLayer{}}
	for _, l := range set.layers {
		out.layers[l.ID] = l
	}
	for _, p := range parts {
		r.texts[p.ID] = p.Text
		r.order = append(r.order, p.ID)
		if p.ForMachine {
			r.own[p.Machine] = p.ID
		}
	}
	now := s.now()
	readOf := map[string]intent.ImportMachine{}
	for _, m := range reading.Machines {
		readOf[m.ID] = m
	}
	// machineOf is a machine the resolution can render, or nil.
	machineOf := func(id string) *resolveMachine {
		m, ok := readOf[id]
		if !ok {
			return nil
		}
		rep, has := byMachine[id]
		reached, ok := currentReached(rep, has, clusterID, set, now)
		if !ok || rep.UnnamedExtra > 0 {
			return nil
		}
		layers, err := intent.ReachedLayers(parts, id, reached)
		if err != nil {
			return nil
		}
		rm := &resolveMachine{id: id, read: m.Text}
		for _, l := range layers {
			rm.parts = append(rm.parts, l.Name)
		}
		if !slices.Contains(rm.parts, "") {
			rm.parts = append([]string{""}, rm.parts...)
		}
		return rm
	}
	// held says whether the machine's current comparison names the
	// differences the read gives, as a preview asks (ADR 0161): one that
	// names others changed since the read, or was compared before it, and
	// a value taken from the read would not be what the machine holds.
	held := func(id string, vs []wholeimport.Valued) bool {
		now, ok := reportShown(byMachine[id])
		if !ok {
			return false
		}
		read := make([]core.Shown, 0, len(vs))
		for _, v := range vs {
			read = append(read, core.Shown{Document: v.Path.Document, Path: v.Path.Path, State: v.State, Layer: v.Layer})
		}
		return core.ShownDigest(now) == core.ShownDigest(read)
	}
	changed := map[string]bool{}
	for _, id := range covered {
		m := machineOf(id)
		if m == nil {
			r.broadOK = false
			continue
		}
		vs, _, err := r.diffsOf(m)
		if err != nil {
			r.broadOK = false
			continue
		}
		if !held(id, vs) {
			changed[id] = true
			r.broadOK = false
			continue
		}
		r.machines[id] = m
		r.expect[id] = vs
	}
	// A machine to add is held to its read against the texts as saved,
	// before any take edits them: its report was made against those.
	addHeld := map[string]bool{}
	for _, id := range listOf(body.AddMachines) {
		if m := machineOf(id); m != nil {
			vs, _, err := r.diffsOf(m)
			addHeld[id] = err == nil && held(id, vs)
		}
	}
	for _, t := range listOf(body.Take) {
		for _, id := range t.MachineIds {
			if changed[id] {
				return refuse(machineChangedWords(id), server.ConfigImportConflictMachineChanged)
			}
		}
	}
	for _, t := range listOf(body.Take) {
		if err := r.take(t); err != nil {
			var nd errNotADifference
			var nr errNotResolved
			switch {
			case errors.As(err, &nd):
				return refuse(nd.detail, server.ConfigImportConflictNotADifference)
			case errors.As(err, &nr):
				return refuse(nr.detail, server.ConfigImportConflictNotResolved)
			}
			return nil, nil, 0, err
		}
	}
	for _, id := range listOf(body.AddMachines) {
		if slices.Contains(covered, id) || slices.Contains(out.added, id) {
			return refuse("machine "+id+" is in the configuration already, or named twice", server.ConfigImportConflictMachineCovered)
		}
		if _, ok := readOf[id]; !ok {
			return refuse("the import did not read machine "+id, server.ConfigImportConflictMachineNotRead)
		}
		m := machineOf(id)
		if m == nil {
			return refuse("machine "+id+" has no comparison of the intent's current version: wait for the agent's next comparison", server.ConfigImportConflictNotCompared)
		}
		if !addHeld[id] {
			return refuse(machineChangedWords(id), server.ConfigImportConflictMachineChanged)
		}
		if err := r.add(m); err != nil {
			var nr errNotResolved
			if errors.As(err, &nr) {
				return refuse(nr.detail, server.ConfigImportConflictNotResolved)
			}
			return nil, nil, 0, err
		}
		out.added = append(out.added, id)
	}
	out.covers = slices.Sorted(slices.Values(append(slices.Clone(covered), out.added...)))
	// The result is checked as any saved text is.
	for _, p := range out.changed() {
		var bad []server.IntentRefusedPart
		if p.ID == "" {
			bad = checkTextAs(server.IntentFormWhole, p.Text)
		} else {
			bad = checkLayerAs(server.IntentFormWhole, p.Text)
		}
		if bad != nil {
			out.refused = bad
			return out, nil, 422, nil
		}
	}
	return out, nil, 0, nil
}

// changedPart is a part a resolution changes or makes.
type changedPart struct {
	ID      string // "" for the text; madeID for a layer made
	Machine string // for a layer made
	Text    string
}

func (res *resolution) changed() []changedPart {
	var out []changedPart
	for _, id := range res.r.order {
		if t := res.r.texts[id]; (id == "" && t != res.textBefore()) || (id != "" && t != res.layers[id].Patches) {
			out = append(out, changedPart{ID: id, Text: t})
		}
	}
	for _, m := range res.r.made {
		out = append(out, changedPart{ID: madeID(m), Machine: m, Text: res.r.texts[madeID(m)]})
	}
	return out
}

func (res *resolution) textBefore() string { return res.text }

func listOf[T any](l *[]T) []T {
	if l == nil {
		return nil
	}
	return *l
}

func (res *resolution) plan() server.ConfigImportResolutionPlan {
	out := server.ConfigImportResolutionPlan{IntentVersion: res.version, Parts: []server.ConfigImportResolutionPart{}}
	for _, p := range res.changed() {
		part := server.ConfigImportResolutionPart{Text: p.Text}
		switch {
		case p.Machine != "":
			part.MachineId = ptr(p.Machine)
		case p.ID != "":
			part.LayerId = ptr(p.ID)
		}
		out.Parts = append(out.Parts, part)
	}
	return out
}

// PlanConfigImportResolution computes a resolution and says what it
// would change.
func (s *Server) PlanConfigImportResolution(ctx context.Context, req server.PlanConfigImportResolutionRequestObject) (server.PlanConfigImportResolutionResponseObject, error) {
	if !readsText(ctx, req.ClusterId) {
		return server.PlanConfigImportResolution403ApplicationProblemPlusJSONResponse(problem(403, "only operators and admins of the cluster resolve the differences of an import")), nil
	}
	res, p, status, err := s.planResolution(ctx, req.ClusterId, req.Id, *req.Body)
	switch {
	case err != nil:
		return nil, err
	case status == 404:
		return server.PlanConfigImportResolution404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster or config import")), nil
	case p != nil:
		return server.PlanConfigImportResolution409ApplicationProblemPlusJSONResponse(*p), nil
	case status == 422:
		return server.PlanConfigImportResolution422ApplicationProblemPlusJSONResponse(intent.Refused(res.refused)), nil
	}
	return server.PlanConfigImportResolution200JSONResponse(res.plan()), nil
}

// ResolveConfigImport saves a resolution as the intent's next version.
func (s *Server) ResolveConfigImport(ctx context.Context, req server.ResolveConfigImportRequestObject) (resp server.ResolveConfigImportResponseObject, err error) {
	if !readsText(ctx, req.ClusterId) {
		return server.ResolveConfigImport403ApplicationProblemPlusJSONResponse(problem(403, "only operators and admins of the cluster resolve the differences of an import")), nil
	}
	body := *req.Body
	scope := idemScope(ctx, "resolveConfigImport/"+req.ClusterId+"/"+req.Id)
	res, p, status, err := s.planResolution(ctx, req.ClusterId, req.Id, body)
	if err != nil {
		return nil, err
	}
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		if found, err := clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			resp = server.ResolveConfigImport404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return err
		}
		// Only its description writes a described cluster's intent.
		if d, err := described(ctx, q, req.ClusterId); err != nil || d {
			if d {
				resp = server.ResolveConfigImport409ApplicationProblemPlusJSONResponse(describedConfigImportProblem())
			}
			return err
		}
		prev, reqHash, mismatch, err := s.replay(ctx, q, scope, req.Params.IdempotencyKey, body)
		if err != nil {
			return err
		}
		if mismatch {
			resp = server.ResolveConfigImport422ApplicationProblemPlusJSONResponse(intentProblem(422, idempotencyMismatch))
			return nil
		}
		if prev != nil {
			var first server.ClusterIntent
			if err := json.Unmarshal([]byte(prev.Response), &first); err != nil {
				return err
			}
			if err := nameActors(ctx, q, &first.SavedBy); err != nil {
				return err
			}
			if err := replayText(ctx, q, req.ClusterId, &first); err != nil {
				return err
			}
			resp = server.ResolveConfigImport201JSONResponse{Body: first, Headers: server.ResolveConfigImport201ResponseHeaders{Location: intentLocation(req.ClusterId)}}
			return nil
		}
		switch {
		case status == 404:
			resp = server.ResolveConfigImport404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster or config import"))
			return nil
		case p != nil:
			resp = server.ResolveConfigImport409ApplicationProblemPlusJSONResponse(*p)
			return nil
		case status == 422:
			resp = server.ResolveConfigImport422ApplicationProblemPlusJSONResponse(intent.Refused(res.refused))
			return nil
		}
		// What was computed holds only while the intent and the import
		// are those it was computed from.
		now, found, conflict, err := s.readyImport(ctx, q, req.ClusterId, req.Id)
		if err != nil {
			return err
		}
		cur, has, err := readIntentSet(ctx, q, req.ClusterId)
		if err != nil {
			return err
		}
		switch {
		case !found:
			resp = server.ResolveConfigImport404ApplicationProblemPlusJSONResponse(problem(404, "no such config import"))
			return nil
		case conflict != nil:
			resp = server.ResolveConfigImport409ApplicationProblemPlusJSONResponse(*conflict)
			return nil
		case now.ReadAt.Int64 != res.readAt || !has || cur.Version != res.version || cur.digest != res.digest:
			resp = server.ResolveConfigImport409ApplicationProblemPlusJSONResponse(configImportProblem("the intent or the import changed while the resolution was made: read the differences again", server.ConfigImportConflictIntentChanged))
			return nil
		}
		changed := res.changed()
		if len(changed) == 0 && len(res.added) == 0 {
			resp = server.ResolveConfigImport409ApplicationProblemPlusJSONResponse(configImportProblem("the resolution takes nothing: the intent stays as it is", server.ConfigImportConflictNotResolved))
			return nil
		}
		layers, err := q.ListIntentLayers(ctx, req.ClusterId)
		if err != nil {
			return err
		}
		size, count := 0, len(layers)
		for _, l := range layers {
			size += len(l.Patches)
		}
		text := cur.Patches
		kind, by := savedBy(ctx)
		var writes []store.IntentLayer
		// A layer the resolution leaves with nothing goes: an empty layer
		// is a text no save takes, and the version would hold a part the
		// hub itself refuses.
		var emptied []string
		for _, c := range changed {
			switch {
			case c.ID == "":
				text = c.Text
			case c.Machine != "" && strings.TrimSpace(c.Text) == "":
				// The machine holds what reaches it: it needs no layer.
			case c.Machine == "" && strings.TrimSpace(c.Text) == "":
				count--
				size -= len(res.layers[c.ID].Patches)
				emptied = append(emptied, c.ID)
			case c.Machine != "":
				target, bad := intent.ReadTarget(machineTarget(c.Machine))
				if bad != "" {
					return fmt.Errorf("a machine layer's target: %s", bad)
				}
				count++
				size += len(c.Text)
				writes = append(writes, store.IntentLayer{ID: newID(layerPrefix), ClusterID: req.ClusterId, Target: target.JSON, Patches: c.Text,
					SavedByKind: kind, SavedByID: by, SavedAt: store.Micros(s.now()), Etag: newETag()})
			default:
				l := res.layers[c.ID]
				size += len(c.Text) - len(l.Patches)
				l.Patches, l.SavedByKind, l.SavedByID, l.SavedAt, l.Etag = c.Text, kind, by, store.Micros(s.now()), newETag()
				writes = append(writes, l)
			}
		}
		switch {
		case count > store.IntentLayersKept:
			resp = server.ResolveConfigImport409ApplicationProblemPlusJSONResponse(configImportProblem(fmt.Sprintf("the intent would hold more than %d layers: take the values into fewer machines' layers", store.IntentLayersKept), server.ConfigImportConflictNotResolved))
			return nil
		case size > store.IntentLayerTextsMax:
			resp = server.ResolveConfigImport409ApplicationProblemPlusJSONResponse(configImportProblem("the texts of the intent's layers would pass 1 MiB together", server.ConfigImportConflictNotResolved))
			return nil
		}
		for _, l := range writes {
			action := server.Updated
			if _, old := res.layers[l.ID]; !old {
				action = server.Created
			}
			if err := q.PutIntentLayer(ctx, l); err != nil {
				return err
			}
			ev.Publish(server.ResourceKindIntentLayer, l.ID, action, req.ClusterId)
		}
		for _, id := range emptied {
			if _, err := q.DeleteIntentLayer(ctx, req.ClusterId, id); err != nil {
				return err
			}
			ev.Publish(server.ResourceKindIntentLayer, id, server.Deleted, req.ClusterId)
		}
		covers, err := json.Marshal(res.covers)
		if err != nil {
			return err
		}
		next, err := s.saveIntentCovering(ctx, q, req.ClusterId, text, "", string(res.form), &cur.ClusterIntent, imported(store.NullString(ptr(string(covers)))))
		if err != nil {
			return err
		}
		ev.Publish(server.ResourceKindClusterIntent, next.ID, server.Updated, req.ClusterId)
		view, err := intentViewIn(ctx, q, next)
		if err != nil {
			return err
		}
		// The record keeps no text: a replay reads it from the version.
		kept := view
		kept.Patches = nil
		if err := nameActors(ctx, q, &view.SavedBy); err != nil {
			return err
		}
		resp = server.ResolveConfigImport201JSONResponse{Body: view, Headers: server.ResolveConfigImport201ResponseHeaders{Location: intentLocation(req.ClusterId)}}
		return s.remember(ctx, q, scope, req.Params.IdempotencyKey, reqHash, kept, next.ID)
	})
	if e, ok := intentTooLarge(err); ok {
		p := configImportProblem(e.detail(), server.ConfigImportConflictNotResolved)
		p.Type = ptr(intentTooLargeType)
		return server.ResolveConfigImport409ApplicationProblemPlusJSONResponse(p), nil
	}
	return resp, err
}

func machineTarget(machine string) server.IntentLayerTarget {
	var t server.IntentLayerTarget
	_ = t.FromIntentLayerMachineTarget(server.IntentLayerMachineTarget{Kind: server.IntentLayerTargetMachine, MachineId: machine})
	return t
}

// machineChangedWords say why a machine named in a resolution is refused:
// its comparison and the read no longer agree.
func machineChangedWords(id string) string {
	return "machine " + id + "'s current comparison names other differences than the import's read: the machine changed since the read, or was compared before it; import again, or wait for the agent's next comparison"
}
