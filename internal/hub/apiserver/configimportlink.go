package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/events"
	core "github.com/minosfleet/minosd/internal/intent"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/intentanswer"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// ImportLink is the hub's side of config imports on the agent link. It
// writes inside the link's transactions and gives back what to announce
// after the commit.
type ImportLink struct {
	// Events gives where the events go; nil for none.
	Events func() events.Publisher
	// Log is where a read the hub refuses is said; nil for none.
	Log *slog.Logger
	// Lost overrides ConfigImportLost.
	Lost time.Duration
}

func (l *ImportLink) lost() time.Duration {
	if l.Lost > 0 {
		return l.Lost
	}
	return ConfigImportLost
}

func (l *ImportLink) announce(b *events.Batch) func() {
	if b.Empty() {
		return nil
	}
	return func() {
		if l.Events != nil {
			b.Flush(l.Events())
		}
	}
}

// Addresses maps the ids of a cluster's machines to the addresses the link
// names them by.
func (l *ImportLink) Addresses(ctx context.Context, q store.Queries, clusterID string) (map[string]string, error) {
	return machineAddresses(ctx, q, clusterID)
}

// The bounds of a read the hub takes: a machine's configuration, and the
// read whole.
const (
	importTextMax = 1 << 20
	importReadMax = 16 << 20
)

// Hello records what a Hello said of config imports: reads says the agent
// reads them, setting is the owner's setting it said.
func (l *ImportLink) Hello(ctx context.Context, q store.Queries, clusterID string, epoch int64, reads bool, setting string, whole, settings, applyReads bool) (func(), error) {
	if setting != store.ConfigImportAllowed && setting != store.ConfigImportForbidden {
		setting = ""
	}
	said := epoch
	if !reads {
		said, setting = 0, ""
	}
	c, err := q.GetCluster(ctx, clusterID)
	if err != nil {
		return nil, err
	}
	// The whole form is taken in this session only, as layers are: a later
	// Hello that does not say it takes it back.
	var wholeEpoch int64
	if whole {
		wholeEpoch = epoch
	}
	if c.AgentIntentWholeEpoch != wholeEpoch {
		if _, err := q.SetClusterAgentIntentWhole(ctx, clusterID, wholeEpoch); err != nil {
			return nil, err
		}
	}
	// So is the settings form.
	var settingsEpoch int64
	if settings {
		settingsEpoch = epoch
	}
	if c.AgentIntentSettingsEpoch != settingsEpoch {
		if _, err := q.SetClusterAgentIntentSettings(ctx, clusterID, settingsEpoch); err != nil {
			return nil, err
		}
	}
	// So is checking a machine against its read before an apply.
	var readsEpoch int64
	if applyReads {
		readsEpoch = epoch
	}
	if c.AgentApplyReadsEpoch != readsEpoch {
		if _, err := q.SetClusterAgentApplyReads(ctx, clusterID, readsEpoch); err != nil {
			return nil, err
		}
	}
	b := &events.Batch{}
	if c.AgentConfigImportEpoch != said || c.AgentConfigImport != setting {
		if _, err := q.SetClusterAgentConfigImport(ctx, clusterID, said, setting); err != nil {
			return nil, err
		}
		if c.AgentConfigImport != setting {
			b.Publish(server.ResourceKindCluster, clusterID, server.Updated, clusterID)
		}
	}
	return l.announce(b), nil
}

// endLost fails the open imports of rows that waited too long, and
// returns the rest.
func endLost(ctx context.Context, q store.Queries, b *events.Batch, rows []store.ConfigImport, now time.Time, lost time.Duration) ([]store.ConfigImport, error) {
	var open []store.ConfigImport
	for _, r := range rows {
		if r.State != string(server.ConfigImportStatePending) && r.State != string(server.ConfigImportStateReading) {
			continue
		}
		state, failure, changed := configImportDue(r, now, lost)
		if !changed {
			open = append(open, r)
			continue
		}
		r.State, r.Failure = state, store.NullString(&failure)
		if _, err := q.UpdateConfigImport(ctx, r); err != nil {
			return nil, err
		}
		b.Publish(server.ResourceKindConfigImport, r.ID, server.Updated, r.ClusterID)
	}
	return open, nil
}

// Offer gives the agent the cluster's oldest open import it has not been
// given in this session, marked reading, when its Hello in this session
// said it reads imports and its owner allows them. With none of those, the
// oldest it was given and that is still reading is given again: the agent
// asks only when it reads nothing, so this answer or a part of the read
// was lost. An import the owner's setting now forbids fails.
func (l *ImportLink) Offer(ctx context.Context, q store.Queries, clusterID string, epoch int64, now time.Time) (*linkv1alpha1.ConfigImportOffer, func(), error) {
	c, err := q.GetCluster(ctx, clusterID)
	if err != nil {
		return nil, nil, err
	}
	b := &events.Batch{}
	rows, err := q.ListConfigImports(ctx, clusterID)
	if err != nil {
		return nil, nil, err
	}
	open, err := endLost(ctx, q, b, rows, now, l.lost())
	if err != nil || len(open) == 0 || c.AgentConfigImportEpoch != epoch || epoch == 0 {
		return nil, l.announce(b), err
	}
	if c.AgentConfigImport != store.ConfigImportAllowed {
		for _, r := range open {
			r.State, r.Failure = string(server.ConfigImportStateFailed), store.NullString(ptr(string(server.ConfigImportFailureImportForbidden)))
			if _, err := q.UpdateConfigImport(ctx, r); err != nil {
				return nil, nil, err
			}
			b.Publish(server.ResourceKindConfigImport, r.ID, server.Updated, clusterID)
		}
		return nil, l.announce(b), nil
	}
	i := slices.IndexFunc(open, func(r store.ConfigImport) bool {
		return r.State == string(server.ConfigImportStatePending) || r.SentEpoch != epoch
	})
	again := i < 0
	if again {
		i = 0
	}
	r := open[i]
	offer := &linkv1alpha1.ConfigImportOffer{Request: r.ID}
	// Only a contract this hub knows goes to the agent, whose poll refuses
	// a form it does not take. One it does not know (a row written by hand)
	// is left out: the read's settings, of the agent's choice, are then
	// not the contract asked for, and keepSettings drops them.
	if talosbase.ContractNamed(r.Contract) != nil {
		offer.Contract = r.Contract
	}
	if r.MachineIds.Valid {
		var ids []string
		if err := json.Unmarshal([]byte(r.MachineIds.String), &ids); err != nil {
			return nil, nil, fmt.Errorf("config import %s: machine ids: %w", r.ID, err)
		}
		addrs, err := machineAddresses(ctx, q, clusterID)
		if err != nil {
			return nil, nil, err
		}
		for _, id := range ids {
			if a, ok := addrs[id]; ok {
				offer.Machines = append(offer.Machines, a)
			}
		}
		if len(offer.Machines) == 0 {
			// None of the machines asked for can be named to the agent
			// now: an empty list would read every machine.
			r.State, r.Failure = string(server.ConfigImportStateFailed), store.NullString(ptr(string(server.ConfigImportFailureNoMachineRead)))
			if _, err := q.UpdateConfigImport(ctx, r); err != nil {
				return nil, nil, err
			}
			b.Publish(server.ResourceKindConfigImport, r.ID, server.Updated, clusterID)
			return nil, l.announce(b), nil
		}
	}
	if again {
		// Its record says already that this session reads it.
		return offer, l.announce(b), nil
	}
	r.State, r.SentEpoch = string(server.ConfigImportStateReading), epoch
	if _, err := q.UpdateConfigImport(ctx, r); err != nil {
		return nil, nil, err
	}
	b.Publish(server.ResourceKindConfigImport, r.ID, server.Updated, clusterID)
	return offer, l.announce(b), nil
}

// ErrImportRead refuses a read that does not fit the import it answers.
var ErrImportRead = fmt.Errorf("config import read: %w", content.ErrRefused)

// Result takes the agent's read of an import given to it in this session,
// in two steps: the texts are checked and the proposal is sized here, in a
// read transaction (q), so that the store's one writer is not held for the
// parse of up to 256 machines; the function it returns writes in the
// link's write transaction. The write reads the import and the cluster's
// machines again, and judges the read again there when the machines the
// import asks for changed since, or the import was not reading at the
// first step; nothing else the judging reads can change. known is false for an import that is not reading in this session
// (it ended, or another session has it): the read is dropped. A read that
// names a machine the import did not ask for, or one twice, is refused.
func (l *ImportLink) Result(ctx context.Context, q store.Queries, clusterID string, epoch int64, id string, reads []*linkv1alpha1.ConfigImportMachine, tooLarge bool, now time.Time) (
	write func(ctx context.Context, q store.Queries) (known bool, announce func(), err error), err error) {
	before, err := l.loadRead(ctx, q, clusterID, epoch, id, now)
	if err != nil {
		return nil, err
	}
	var judged *importJudged
	if before != nil {
		if judged, err = l.judgeRead(clusterID, before, reads, tooLarge, now); err != nil {
			return nil, err
		}
	}
	return func(ctx context.Context, q store.Queries) (bool, func(), error) {
		cur, err := l.loadRead(ctx, q, clusterID, epoch, id, now)
		if err != nil || cur == nil {
			return false, nil, err
		}
		j := judged
		if before == nil || !maps.Equal(before.asked, cur.asked) {
			// The import or the machines changed between the two steps.
			if j, err = l.judgeRead(clusterID, cur, reads, tooLarge, now); err != nil {
				return false, nil, err
			}
		}
		return l.keepRead(ctx, q, clusterID, cur.row, j, now)
	}, nil
}

// importRead is an import that is reading in the session, and the
// machines it asked for, by address.
type importRead struct {
	row   store.ConfigImport
	asked map[string]string // address -> machine id
}

// Reading says whether the cluster has the import id reading in the
// session of epoch: one read of the import's row, so that the link holds
// nothing of a read for an id that is not the cluster's, has ended or was
// not given to this session.
func (l *ImportLink) Reading(ctx context.Context, q store.Queries, clusterID string, epoch int64, id string, now time.Time) (bool, error) {
	r, err := l.readingRow(ctx, q, clusterID, epoch, id, now)
	return r != nil, err
}

// Refused ends the import id failed readRefused when it is reading in the
// session of epoch: the link refused its read as often as the agent sends
// one, so nothing more of it comes.
func (l *ImportLink) Refused(ctx context.Context, q store.Queries, clusterID string, epoch int64, id string, now time.Time) (func(), error) {
	b := &events.Batch{}
	r, err := l.readingRow(ctx, q, clusterID, epoch, id, now)
	if err != nil || r == nil {
		return l.announce(b), err
	}
	r.State, r.Failure = string(server.ConfigImportStateFailed), store.NullString(ptr(string(server.ConfigImportFailureReadRefused)))
	if _, err := q.UpdateConfigImport(ctx, *r); err != nil {
		return nil, err
	}
	b.Publish(server.ResourceKindConfigImport, r.ID, server.Updated, clusterID)
	return l.announce(b), nil
}

// readingRow reads the import id of the cluster when it is reading in the
// session of epoch, or nil.
func (l *ImportLink) readingRow(ctx context.Context, q store.Queries, clusterID string, epoch int64, id string, now time.Time) (*store.ConfigImport, error) {
	r, err := q.GetConfigImport(ctx, clusterID, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if state, _, _ := configImportDue(r, now, l.lost()); state != string(server.ConfigImportStateReading) || r.SentEpoch != epoch || epoch == 0 {
		return nil, nil
	}
	return &r, nil
}

// loadRead reads an import that is reading in the session of epoch, or
// nil for none.
func (l *ImportLink) loadRead(ctx context.Context, q store.Queries, clusterID string, epoch int64, id string, now time.Time) (*importRead, error) {
	rp, err := l.readingRow(ctx, q, clusterID, epoch, id, now)
	if rp == nil || err != nil {
		return nil, err
	}
	r := *rp
	addrs, err := machineAddresses(ctx, q, clusterID)
	if err != nil {
		return nil, err
	}
	asked := map[string]string{}
	if r.MachineIds.Valid {
		var ids []string
		if err := json.Unmarshal([]byte(r.MachineIds.String), &ids); err != nil {
			return nil, fmt.Errorf("config import %s: machine ids: %w", r.ID, err)
		}
		for _, mid := range ids {
			if a, ok := addrs[mid]; ok {
				asked[a] = mid
			}
		}
	} else {
		for mid, a := range addrs {
			asked[a] = mid
		}
	}
	return &importRead{row: r, asked: asked}, nil
}

// importJudged is what a read makes of an import: its machines, and the
// state it ends in with its failure or its reading.
type importJudged struct {
	machines string
	state    string
	failure  sql.NullString
	reading  sql.NullString
}

// judgeRead checks a read against the import it answers: every text by
// the whole form's check, and the proposal against the intent's bounds.
// It touches no store.
func (l *ImportLink) judgeRead(clusterID string, rd *importRead, reads []*linkv1alpha1.ConfigImportMachine, tooLarge bool, now time.Time) (*importJudged, error) {
	asked, r := rd.asked, rd.row
	var (
		machines []server.ConfigImportMachine
		reading  intent.ImportReading
		seen     = map[string]bool{}
		size     int
	)
	for _, m := range reads {
		if m == nil {
			return nil, fmt.Errorf("%w: a machine without its read", ErrImportRead)
		}
		mid, ok := asked[m.GetMachine()]
		if !ok || seen[m.GetMachine()] {
			return nil, fmt.Errorf("%w: a machine the import did not ask for, or one named twice", ErrImportRead)
		}
		seen[m.GetMachine()] = true
		if m.Reason != "" {
			switch server.ConfigImportMachineReason(m.Reason) {
			case server.ConfigImportMachineReasonUnreachable, server.ConfigImportMachineReasonUnreadable, server.ConfigImportMachineReasonPrivateKey, server.ConfigImportMachineReasonSecretCopied:
			default:
				return nil, fmt.Errorf("%w: a reason not of the closed list", ErrImportRead)
			}
			machines = append(machines, server.ConfigImportMachine{MachineId: mid, Reason: ptr(server.ConfigImportMachineReason(m.Reason))})
			continue
		}
		if m.Role != string(wholeimport.ControlPlane) && m.Role != string(wholeimport.Worker) {
			return nil, fmt.Errorf("%w: a role not of the closed list", ErrImportRead)
		}
		size += len(m.Text)
		if len(m.Text) > importTextMax || size > importReadMax {
			tooLarge = true
			break
		}
		// The agent sends only a text the whole form's check takes; the
		// hub holds it to that before it keeps anything, and keeps no
		// machine whose text the check refuses for any reason.
		if why := l.secretIn(clusterID, mid, m.Text, "machine"); why != "" {
			machines = append(machines, server.ConfigImportMachine{MachineId: mid, Reason: ptr(server.ConfigImportMachineReason(why))})
			continue
		}
		machines = append(machines, server.ConfigImportMachine{MachineId: mid, Read: true})
		var owned []intent.ImportPath
		for _, p := range m.GetOwnedByUpgrades() {
			owned = append(owned, intent.ImportPath{Document: p.GetDocument(), Path: p.GetPath()})
		}
		// The read's digest: the hub cannot make or check one, and only
		// carries it to a request. One not in its form is not kept, so no
		// request can be bound to that machine.
		read := m.GetRead()
		if !core.ReadDigestForm.MatchString(read) {
			read = ""
		}
		im := intent.ImportMachine{ID: mid, Role: m.Role, Text: m.Text, OwnedByUpgrades: owned, Read: read, Addr: m.GetMachine()}
		l.keepSettings(clusterID, mid, r.Contract, m, &im)
		size += l.keepRendered(clusterID, mid, m, &im, size)
		reading.Machines = append(reading.Machines, im)
	}
	// A machine asked for that the read does not name was not reached.
	for a, mid := range asked {
		if !seen[a] {
			machines = append(machines, server.ConfigImportMachine{MachineId: mid, Reason: ptr(server.ConfigImportMachineReasonUnreachable)})
		}
	}
	slices.SortFunc(machines, func(a, b server.ConfigImportMachine) int { return strings.Compare(a.MachineId, b.MachineId) })
	js, err := json.Marshal(nonNil(machines))
	if err != nil {
		return nil, err
	}
	j := &importJudged{machines: string(js)}
	switch {
	case tooLarge:
		j.state, j.failure = string(server.ConfigImportStateFailed), store.NullString(ptr(string(server.ConfigImportFailureTooLarge)))
	case len(reading.Machines) == 0:
		j.state, j.failure = string(server.ConfigImportStateFailed), store.NullString(ptr(string(server.ConfigImportFailureNoMachineRead)))
	default:
		if !fitsIntent(r.ID, clusterID, now, reading) {
			j.state, j.failure = string(server.ConfigImportStateFailed), store.NullString(ptr(string(server.ConfigImportFailureTooLarge)))
			break
		}
		rjs, err := json.Marshal(reading)
		if err != nil {
			return nil, err
		}
		j.state, j.reading = string(server.ConfigImportStateReady), store.NullString(ptr(string(rjs)))
	}
	return j, nil
}

// keepRead writes what a read made of the import.
func (l *ImportLink) keepRead(ctx context.Context, q store.Queries, clusterID string, r store.ConfigImport, j *importJudged, now time.Time) (bool, func(), error) {
	r.Machines, r.ReadAt = j.machines, sql.NullInt64{Int64: store.Micros(now), Valid: true}
	r.State, r.Failure = j.state, j.failure
	if j.reading.Valid {
		r.Reading = j.reading
		r.ExpiresAt = sql.NullInt64{Int64: store.Micros(now.Add(store.ConfigImportValuesFor * time.Second)), Valid: true}
	}
	if _, err := q.UpdateConfigImport(ctx, r); err != nil {
		return false, nil, err
	}
	b := &events.Batch{}
	b.Publish(server.ResourceKindConfigImport, r.ID, server.Updated, clusterID)
	return true, l.announce(b), nil
}

// secretIn says why a machine's text may not be kept: privateKey for key
// material, unreadable for any other refusal of the whole form's check (a
// value Talos redacts written in clear among them: a refusal found first
// must not hide it). "" when it may.
func (l *ImportLink) secretIn(clusterID, machineID, text, what string) string {
	_, refused := intent.CheckWhole(text)
	if refused == nil {
		return ""
	}
	why := string(server.ConfigImportMachineReasonUnreadable)
	for _, p := range refused {
		if p.Reason == server.KeyMaterial {
			why = string(server.ConfigImportMachineReasonPrivateKey)
		}
	}
	if l.Log != nil {
		l.Log.Warn("a config import's read is not a text the agent sends; it is not kept", "what", what, "cluster", clusterID, "machine", machineID, "reason", why)
	}
	return why
}

// renderedReasons are the reasons an agent gives for a machine read and
// not rendered.
var renderedReasons = map[string]bool{
	"noCluster": true, "unmerged": true, "keptAbsent": true, "talosKeeps": true, "notReached": true,
	"unknown": true, "privateKey": true, "tooLarge": true, "unreadable": true,
}

// keepRendered puts a machine's rendering from the cluster's intent of the
// settings form into what the hub keeps of it, once the whole form's check
// takes it as it takes the machine's text; a rendering the check refuses,
// or one past the bounds of the machine or of the read (size so far), is
// kept as the reason only. It gives the bytes it added to the read.
func (l *ImportLink) keepRendered(clusterID, machineID string, m *linkv1alpha1.ConfigImportMachine, im *intent.ImportMachine, size int) int {
	switch {
	case m.GetRenderedReason() != "":
		im.RenderedReason = m.GetRenderedReason()
		if !renderedReasons[im.RenderedReason] {
			im.RenderedReason = "unreadable"
		}
		return 0
	case m.GetRendered() == "":
		return 0
	case m.GetRenderedVersion() == 0 || m.GetRenderedVersion() > math.MaxInt64:
		im.RenderedReason = "unreadable"
		return 0
	case len(m.GetText())+len(m.GetRendered()) > importTextMax || size+len(m.GetRendered()) > importReadMax:
		im.RenderedReason = "tooLarge"
		return 0
	}
	if why := l.secretIn(clusterID, machineID, m.GetRendered(), "rendering"); why != "" {
		im.RenderedReason = why
		return 0
	}
	im.Rendered, im.RenderedVersion = m.GetRendered(), int64(m.GetRenderedVersion())
	return len(im.Rendered)
}

// settingsReasons are the reasons an agent gives for a machine read
// without settings.
var settingsReasons = map[string]bool{
	"noControlPlane": true, "noCleanContract": true, "unknownContract": true,
	"secretInSettings": true, "identityInSettings": true, "notFixpoint": true, "unreadable": true, "tooLarge": true,
}

// keepSettings puts a machine's settings into what the hub keeps of it,
// once the hub's own check of the settings takes them (as the agent's did
// before it sent them); settings the check refuses are kept as the reason,
// and their text is dropped. A reason not of the closed list is kept as
// "unreadable". Settings of another contract than the one the import
// asked for (asked, "" for the agent's choice) are not kept: they are a
// difference from another base than the owner chose.
func (l *ImportLink) keepSettings(clusterID, machineID, asked string, m *linkv1alpha1.ConfigImportMachine, im *intent.ImportMachine) {
	switch {
	case m.GetSettingsReason() != "":
		im.SettingsReason = m.GetSettingsReason()
		if !settingsReasons[im.SettingsReason] {
			im.SettingsReason = core.SettingsUnreadable
		}
		return
	case m.GetSettings() == "" && m.GetContract() == "":
		// No settings were read (an agent before settings).
		return
	}
	if talosbase.ContractNamed(m.GetContract()) == nil || (asked != "" && m.GetContract() != asked) {
		// A contract this hub makes no base for (an agent of a newer
		// machinery), or not the one the import asked for (a peer that
		// answers with another): the machine's text stays, its settings
		// go.
		im.SettingsReason = "unknownContract"
		return
	}
	// An empty text with a contract is a machine at its base: it has
	// settings, none of them.
	judged, why := "", ""
	if m.GetSettings() != "" {
		judged, why = core.CheckSettings(m.GetSettings(), core.TalosRedaction)
	}
	if why != "" {
		if l.Log != nil {
			l.Log.Warn("a config import's settings are not what the agent sends; they are not kept", "cluster", clusterID, "machine", machineID, "reason", why)
		}
		im.SettingsReason = why
		return
	}
	// What the check read, written again: nothing it did not judge.
	im.Settings, im.Contract = judged, m.GetContract()
	for _, c := range m.GetContracts() {
		if talosbase.ContractNamed(c.GetContract()) == nil {
			continue
		}
		im.Contracts = append(im.Contracts, intent.ContractSize{Contract: c.GetContract(), Lines: int(c.GetLines()), Secret: c.GetSecret()})
	}
}

// fitsIntent says whether the proposal of a read can be saved as an
// intent: its layers within store.IntentLayersKept, its texts within the
// bounds of the intent's text and of its layers together, and the whole
// within what an agent reads of one answer, as the save counts it.
func fitsIntent(id, clusterID string, readAt time.Time, reading intent.ImportReading) bool {
	_, parts, err := intent.ProposeImport(id, clusterID, readAt, reading)
	if err != nil {
		return false
	}
	layers, layerBytes := 0, 0
	for _, p := range parts {
		if p.Target.Kind == wholeimport.All {
			if len(p.Text) > intentTextMax {
				return false
			}
			continue
		}
		layers++
		layerBytes += len(p.Text)
	}
	return layers <= store.IntentLayersKept && layerBytes <= store.IntentLayerTextsMax &&
		intentanswer.Bound(proposalAnswer(parts)) <= intentanswer.MaxBytes
}

// proposalAnswer is the answer the link would give for an intent saved
// from the parts (saveWhole): the text, and a layer for each part with a
// target, with an id of the length the save gives it. Bound counts the
// digests at their length on the link.
func proposalAnswer(parts []wholeimport.Part) *linkv1alpha1.ClusterIntent {
	out := &linkv1alpha1.ClusterIntent{Form: string(server.IntentFormWhole)}
	for _, p := range parts {
		l := &linkv1alpha1.IntentLayer{Id: newID(layerPrefix), Patches: p.Text}
		switch p.Target.Kind {
		case wholeimport.All:
			out.Patches = p.Text
			continue
		case wholeimport.OfRole:
			l.Rank = 1
			l.Target = &linkv1alpha1.IntentLayer_Role{Role: &linkv1alpha1.IntentLayerRole{Role: string(p.Target.Role)}}
		default:
			l.Rank = 3
			l.Target = &linkv1alpha1.IntentLayer_Machine{Machine: &linkv1alpha1.IntentLayerMachine{}}
		}
		out.Layers = append(out.Layers, l)
	}
	return out
}

// intentTextMax is the contract's bound of the intent's text.
const intentTextMax = 262144

// SweepConfigImports fails the open imports that waited too long and drops
// the values of those past their expiry.
func SweepConfigImports(ctx context.Context, st store.Store, p events.Publisher, lost time.Duration, now time.Time) error {
	if lost <= 0 {
		lost = ConfigImportLost
	}
	b := &events.Batch{}
	err := st.Write(ctx, func(q store.Queries) error {
		b = &events.Batch{}
		rows, err := q.ListOpenConfigImports(ctx)
		if err != nil {
			return err
		}
		if _, err := endLost(ctx, q, b, rows, now, lost); err != nil {
			return err
		}
		_, err = q.ExpireConfigImports(ctx, store.Micros(now))
		return err
	})
	if err == nil && p != nil {
		b.Flush(p)
	}
	return err
}
