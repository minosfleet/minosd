package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/upgradetargets"
)

// The hub's side of checks of upgrades on the agent link.

// endUpgradeCheck ends an open check without an answer.
func endUpgradeCheck(ctx context.Context, q store.Queries, b *events.Batch, c store.UpgradeCheck, why server.UpgradeCheckFailure) error {
	c.State, c.Failure = string(server.UpgradeCheckFailed), sql.NullString{String: string(why), Valid: true}
	if _, err := q.UpdateUpgradeCheck(ctx, c); err != nil {
		return err
	}
	b.Publish(server.ResourceKindUpgradeCheck, c.ID, server.Updated, c.ClusterID)
	return nil
}

// openUpgradeChecks ends the open checks of rows that waited too long and
// returns the rest, the oldest first.
func openUpgradeChecks(ctx context.Context, q store.Queries, b *events.Batch, rows []store.UpgradeCheck, now time.Time) ([]store.UpgradeCheck, error) {
	var open []store.UpgradeCheck
	for _, c := range rows {
		if c.State != string(server.UpgradeCheckPending) && c.State != string(server.UpgradeCheckChecking) {
			continue
		}
		if _, failure, changed := upgradeCheckDue(c, now); changed {
			if err := endUpgradeCheck(ctx, q, b, c, server.UpgradeCheckFailure(failure)); err != nil {
				return nil, err
			}
			continue
		}
		open = append(open, c)
	}
	return open, nil
}

// supersedeUpgradeChecks ends the cluster's open checks: an upgrade request was given to
// its agent, which looks at everything itself.
func supersedeUpgradeChecks(ctx context.Context, q store.Queries, b *events.Batch, clusterID string, now time.Time) error {
	rows, err := q.ListUpgradeChecks(ctx, clusterID)
	if err != nil {
		return err
	}
	open, err := openUpgradeChecks(ctx, q, b, rows, now)
	if err != nil {
		return err
	}
	for _, c := range open {
		if err := endUpgradeCheck(ctx, q, b, c, server.UpgradeCheckFailureSuperseded); err != nil {
			return err
		}
	}
	return nil
}

// OfferCheck gives the cluster's agent the newest open check, marked
// checking (the agent calls off the one it runs for it: whoever asks again,
// for another version, waits for the last answer), in a session whose Hello said that it answers them. It is given
// again until its answer came: the agent does not begin the one it runs a
// second time. The link asks for it only when no request is given.
func (u *UpgradeLink) OfferCheck(ctx context.Context, q store.Queries, clusterID string, epoch int64, now time.Time) (*linkv1alpha1.UpgradeCheckOffer, func(), error) {
	c, err := q.GetCluster(ctx, clusterID)
	if err != nil {
		return nil, nil, err
	}
	e := u.ender()
	rows, err := q.ListUpgradeChecks(ctx, clusterID)
	if err != nil {
		return nil, nil, err
	}
	open, err := openUpgradeChecks(ctx, q, e.batch, rows, now)
	if err != nil {
		return nil, nil, err
	}
	if len(open) == 0 || c.AgentMode != store.AgentManage || c.AgentUpgradesEpoch != epoch || !answersChecks(c) {
		return nil, u.announce(e), nil
	}
	r := open[len(open)-1]
	kind, ok := upgradeKinds[server.UpgradeKind(r.Kind)]
	if !ok {
		return nil, nil, fmt.Errorf("upgrade check %s: a kind this hub does not offer", r.ID)
	}
	offer := &linkv1alpha1.UpgradeCheckOffer{Request: r.ID, Kind: kind, ToVersion: r.ToVersion}
	if r.ChosenMachines.Valid {
		if err := json.Unmarshal([]byte(r.ChosenMachines.String), &offer.Machines); err != nil {
			return nil, nil, fmt.Errorf("machines of upgrade check %s: %w", r.ID, err)
		}
	}
	if r.State != string(server.UpgradeCheckChecking) || r.SentEpoch != epoch {
		r.State, r.SentEpoch = string(server.UpgradeCheckChecking), epoch
		if _, err := q.UpdateUpgradeCheck(ctx, r); err != nil {
			return nil, nil, err
		}
		e.batch.Publish(server.ResourceKindUpgradeCheck, r.ID, server.Updated, clusterID)
	}
	return offer, u.announce(e), nil
}

// AnswerCheck keeps the agent's answer to a check given in the report's
// session. known is false for one that is not open in it.
func (u *UpgradeLink) AnswerCheck(ctx context.Context, q store.Queries, clusterID string, req *linkv1alpha1.UpgradeCheckReportRequest, now time.Time) (known bool, announce func(), err error) {
	answer, err := upgradeCheckAnswerOf(req)
	if err != nil {
		return false, nil, err
	}
	e := u.ender()
	rows, err := q.ListUpgradeChecks(ctx, clusterID)
	if err != nil {
		return false, nil, err
	}
	open, err := openUpgradeChecks(ctx, q, e.batch, rows, now)
	if err != nil {
		return false, nil, err
	}
	i := slices.IndexFunc(open, func(c store.UpgradeCheck) bool {
		return c.ID == req.GetRequest() && c.State == string(server.UpgradeCheckChecking) && c.SentEpoch == int64(req.GetEpoch())
	})
	if i < 0 {
		return false, u.announce(e), nil
	}
	c := open[i]
	if req.GetTimedOut() {
		if err := endUpgradeCheck(ctx, q, e.batch, c, server.UpgradeCheckFailureTimedOut); err != nil {
			return false, nil, err
		}
		return true, u.announce(e), nil
	}
	if c.Kind != string(server.UpgradeKindKubernetes) && (len(answer.Findings) > 0 || len(answer.Manifests) > 0 || answer.ManifestsRead) {
		return false, nil, upgradeRefusedReport("a check of Talos that names findings or manifests")
	}
	b, err := json.Marshal(answer)
	if err != nil {
		return false, nil, err
	}
	c.State, c.Answer = string(server.UpgradeCheckReady), sql.NullString{String: string(b), Valid: true}
	c.CheckedAt = sql.NullInt64{Int64: store.Micros(now), Valid: true}
	c.ExpiresAt = sql.NullInt64{Int64: store.Micros(now.Add(store.UpgradeCheckValuesFor * time.Second)), Valid: true}
	if _, err := q.UpdateUpgradeCheck(ctx, c); err != nil {
		return false, nil, err
	}
	e.batch.Publish(server.ResourceKindUpgradeCheck, c.ID, server.Updated, clusterID)
	return true, u.announce(e), nil
}

// upgradeCheckAnswerOf holds an answer to its closed lists and forms, which
// the agent keeps by itself: a hub shows nothing of an agent it did not
// hold. A Secret's name is refused, not hidden: an agent that sends one has
// a fault.
func upgradeCheckAnswerOf(req *linkv1alpha1.UpgradeCheckReportRequest) (upgradeCheckAnswer, error) {
	a := upgradeCheckAnswer{Refused: req.GetRefused(), RefusedOn: req.GetMachine(), FindingsMore: req.GetFindingsMore(), ManifestsMore: req.GetManifestsMore(),
		ManifestsRead: req.GetManifestsRead()}
	address := func(s string) bool {
		p, err := netip.ParseAddr(s)
		return err == nil && p.Zone() == "" && p.String() == s
	}
	// A check is refused with the words a request is, or ended by a fault of
	// the agent's own.
	if a.Refused != "" && a.Refused != "unexpected" && upgradeRefusalWords[a.Refused] == "" {
		return a, upgradeRefusedReport("a refusal's word of a check that is not one of the agent's list")
	}
	if a.RefusedOn != "" && (a.Refused == "" || !address(a.RefusedOn)) {
		return a, upgradeRefusedReport("a machine of a check's answer that is not an address, or that nothing is refused on")
	}
	seen := map[string]bool{}
	for _, f := range req.GetFindings() {
		v := upgradeFinding{Kind: f.GetKind(), Component: f.GetComponent(), Value: f.GetValue(), Machines: f.GetMachines(), Objects: int32(min(f.GetObjects(), 1<<30))} //nolint:gosec // cut to 2^30
		api := v.Kind == string(server.UpgradeFindingApi)
		switch {
		case !upgradetargets.FindingName(v.name()) || seen[v.name()] || api != (v.Component == ""):
			return a, upgradeRefusedReport("a finding that is not of the closed lists, or named twice")
		case api != (v.Objects > 0) || (api && len(v.Machines) > 0) || len(v.Machines) > maxOfferMachines ||
			slices.ContainsFunc(v.Machines, func(m string) bool { return !address(m) }):
			return a, upgradeRefusedReport("a finding whose machines or objects are not of its kind")
		}
		seen[v.name()] = true
		a.Findings = append(a.Findings, v)
	}
	for _, m := range req.GetManifests() {
		v := server.ManifestChange{Action: server.ManifestChangeAction(m.GetAction()), Kind: m.GetKind()}
		if !v.Action.Valid() || !objectText(m.GetKind()) || !(m.GetGroup() == "" || objectText(m.GetGroup())) ||
			!(m.GetNamespace() == "" || objectText(m.GetNamespace())) || !(m.GetName() == "" || objectText(strings.ReplaceAll(m.GetName(), " ", "_")) && strings.TrimSpace(m.GetName()) == m.GetName()) {
			return a, upgradeRefusedReport("a manifest that is not of the closed list or of an object's name")
		}
		secret := m.GetKind() == "Secret" && m.GetGroup() == ""
		if secret != (m.GetName() == "") {
			return a, upgradeRefusedReport("a Secret named in a check's answer, or another object without a name")
		}
		if m.GetGroup() != "" {
			v.Group = ptr(m.GetGroup())
		}
		if m.GetNamespace() != "" {
			v.Namespace = ptr(m.GetNamespace())
		}
		if m.GetName() != "" {
			v.Name = ptr(m.GetName())
		}
		a.Manifests = append(a.Manifests, v)
	}
	return a, nil
}

// objectText says whether s may be a part of an object's name: printable
// ASCII without a space, within Kubernetes's bound. The name of an RBAC
// object may hold one: the caller takes it out.
func objectText(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	return !slices.ContainsFunc([]byte(s), func(c byte) bool { return c <= ' ' || c > '~' })
}

// SweepUpgradeChecks ends the checks nobody answered and drops the answers
// past their hour.
func SweepUpgradeChecks(ctx context.Context, st store.Store, p events.Publisher, now time.Time) error {
	b := &events.Batch{}
	err := st.Write(ctx, func(q store.Queries) error {
		b = &events.Batch{}
		rows, err := q.ListOpenUpgradeChecks(ctx)
		if err != nil {
			return err
		}
		if _, err := openUpgradeChecks(ctx, q, b, rows, now); err != nil {
			return err
		}
		_, err = q.ExpireUpgradeChecks(ctx, store.Micros(now))
		return err
	})
	if err == nil && p != nil {
		b.Flush(p)
	}
	return err
}
