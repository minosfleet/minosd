package apiserver

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/attach"
	"github.com/minosfleet/minosd/internal/audit"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/jointoken"
	"github.com/minosfleet/minosd/internal/link/clusterca"
	"github.com/minosfleet/minosd/internal/store"
)

// A run of the attach line claims its link first, with a key of its own;
// the link then serves that run only (attach.Run). What the run reports
// is kept on the link for the console's panel: steps of a closed list,
// counts and versions, nothing of a file or a path.

// RunRequest is a request of a run as it reached the hub: what its
// signature covers.
type RunRequest struct {
	Method string
	// Path is the path as the client sent it, escapes kept.
	Path   string
	Header http.Header
	Body   []byte
}

// ClaimedError is a request on a link that another run claimed, or that
// its run did not sign: the one answer to every such request. The claim
// itself was signed in time, so a run whose clock drifts after it is rare.
type ClaimedError struct {
	At   time.Time
	Host string
}

func (e *ClaimedError) Error() string {
	return fmt.Sprintf("the attach link is claimed by another run of the attach line, or this request is not signed by it in time: claimed at %s from %q; create a new link in the hub's Attach panel",
		e.At.UTC().Format(time.RFC3339), e.Host)
}

// ErrBadAttachRequest is a claim or a report of a form the hub does not
// take.
var ErrBadAttachRequest = errors.New("not a claim or a report of the attach line")

// ErrRunSignature is a claim not signed by its own key within five minutes
// of the hub's clock: a machine whose clock is off, most often.
var ErrRunSignature = errors.New("the claim is not signed in time by its own key: check this machine's clock against the hub's")

// AttachClaimed is the hub's answer to a claim.
type AttachClaimed struct {
	LinkID      string `json:"linkId"`
	ClusterID   string `json:"clusterId"`
	ClusterName string `json:"clusterName"`
	HubVersion  string `json:"hubVersion"`
	// AgentManageImage is the hub's manage image, for a run whose owner
	// chooses the manage mode in the terminal; minosctl checks it as it
	// checks any image a hub names before it applies it. Empty when the
	// hub has none.
	AgentManageImage string `json:"agentManageImage,omitempty"`
	// KubernetesCA names the Kubernetes cluster the record's agent was in
	// (clusterca), so that the run stops before it changes another one;
	// empty when no agent said it.
	KubernetesCA []string `json:"kubernetesCa,omitempty"`
}

// attachReportWindow is how long after its fetch a link takes its run's
// reports: the run goes on after the fetch (the objects applied, the
// agent connected, the mode set).
const attachReportWindow = time.Hour

// hostRE is the form of a run's host name: what a host name is made of,
// and no more than 253 characters.
var hostRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]{0,251}[A-Za-z0-9])?$`)

// ClaimAttachLink binds an active link to the key of a run. The claim is
// signed by the key it carries, so a clock that is off shows here, with a
// true message, and not at the fetch. A claim of a link the same key
// claimed answers again; another key gets ClaimedError. Nothing is minted
// and nothing reaches the cluster.
func (s *Server) ClaimAttachLink(ctx context.Context, value string, run RunRequest, who Fetcher) (AttachClaimed, error) {
	var req struct {
		PublicKey string `json:"publicKey"`
		Host      string `json:"host"`
	}
	if err := strictJSON(run.Body, &req); err != nil {
		return AttachClaimed{}, ErrBadAttachRequest
	}
	key, err := attach.ParseRunKey(req.PublicKey)
	if err != nil || !hostRE.MatchString(req.Host) {
		return AttachClaimed{}, ErrBadAttachRequest
	}
	if !auth.WellFormed(value, auth.AttachLinkPrefix) {
		return AttachClaimed{}, ErrAttachLinkRefused
	}
	if attach.VerifyRun(key, run.Method, run.Path, run.Header, run.Body, s.now()) != nil {
		return AttachClaimed{}, ErrRunSignature
	}
	// A hub that could not serve the fetch claims nothing: the run would
	// ask its questions for a link it cannot have.
	if why := s.attach.missing(s.attach.images()); why != "" || s.audit == nil {
		s.log.WarnContext(ctx, "an attach link was claimed and cannot be served; it is not claimed", "reason", why)
		return AttachClaimed{}, ErrAttachLinkUnavailable
	}
	if ca, err := s.attach.linkCA(ctx); err != nil || len(ca) == 0 {
		s.log.WarnContext(ctx, "an attach link was claimed and cannot be served; it is not claimed", "reason", noLinkCA)
		return AttachClaimed{}, ErrAttachLinkUnavailable
	}
	hash := auth.HashSecret(value)
	var (
		answer   AttachClaimed
		refused  bool
		claimed  *ClaimedError
		announce func()
	)
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		answer, refused, claimed, announce = AttachClaimed{}, false, nil, nil
		l, err := q.GetAttachLinkByHash(ctx, hash)
		if errors.Is(err, store.ErrNotFound) {
			refused = true
			return nil
		}
		if err != nil {
			return err
		}
		now := s.now()
		entry := audit.Entry{ActorKind: l.CreatedByKind, ActorID: l.CreatedByID.String, Action: "claimAttachLink",
			ResourceType: "attach-links", ResourceID: l.ID, SourceAddress: who.SourceAddress, UserAgent: who.UserAgent, RequestID: who.RequestID}
		deny := func(reason string, status int) (err error) {
			announce, err = s.denyRun(ctx, q, l.ID, entry, reason, status)
			return err
		}
		switch {
		case l.State != string(server.AttachLinkActive):
			refused = true
			return deny("the link was already used", http.StatusNotFound)
		case !now.Before(store.Time(l.ExpiresAt)):
			refused = true
			return deny("the link has expired", http.StatusNotFound)
		case l.ClaimKey.Valid && l.ClaimKey.String != req.PublicKey:
			claimed = &ClaimedError{At: store.Time(l.ClaimedAt.Int64), Host: l.ClaimHost.String}
			return deny("the link is claimed by another run", http.StatusConflict)
		}
		cluster, err := q.GetCluster(ctx, l.ClusterID)
		if errors.Is(err, store.ErrNotFound) {
			refused = true
			return nil
		}
		if err != nil {
			return err
		}
		answer = AttachClaimed{LinkID: l.ID, ClusterID: l.ClusterID, ClusterName: cluster.Name, HubVersion: s.version, AgentManageImage: s.attach.images().Manage,
			KubernetesCA: clusterca.Split(cluster.AgentKubeCa)}
		if l.ClaimKey.Valid {
			// The same run again: its answer was lost.
			return nil
		}
		// A link whose cluster has an agent bound to the hub cannot be
		// fetched; it is not claimed either.
		if bound, err := jointoken.AgentBound(ctx, q, l.ClusterID); err != nil {
			return err
		} else if bound {
			refused = true
			return deny("the cluster has an agent bound to the hub; detach it first", http.StatusNotFound)
		}
		ok, err := q.ClaimAttachLink(ctx, l.ID, store.AttachClaim{Key: req.PublicKey, ClaimedAt: store.Micros(now), Host: req.Host, Source: who.SourceAddress})
		if err != nil {
			return err
		}
		if !ok {
			refused = true
			return errAttachLinkRace
		}
		if s.audit != nil {
			entry.Outcome, entry.Status, entry.Reason = audit.OutcomeSuccess, 200, "claimed by a run on "+req.Host
			if announce, err = s.audit.Within(ctx, q, entry); err != nil {
				return err
			}
		}
		ev.Publish(server.ResourceKindAttachLink, l.ID, server.Updated, l.ClusterID)
		return nil
	})
	if errors.Is(err, errAttachLinkRace) {
		return AttachClaimed{}, ErrAttachLinkRefused
	}
	if err != nil {
		s.log.ErrorContext(ctx, "an attach link could not be claimed; nothing changed", "error", err.Error())
		return AttachClaimed{}, ErrAttachLinkUnavailable
	}
	if announce != nil {
		announce()
	}
	switch {
	case claimed != nil:
		return AttachClaimed{}, claimed
	case refused:
		return AttachClaimed{}, ErrAttachLinkRefused
	}
	return answer, nil
}

// denyRun records a refused request of a run in the audit log, counted
// with the link's refused fetches.
func (s *Server) denyRun(ctx context.Context, q store.Queries, linkID string, entry audit.Entry, reason string, status int) (func(), error) {
	if s.audit == nil {
		return nil, nil
	}
	if counted, err := q.NoteDeniedAttachLinkFetch(ctx, linkID, maxDeniedAudits); err != nil || !counted {
		return nil, err
	}
	entry.Outcome, entry.Status, entry.Reason = audit.OutcomeDenied, status, reason
	return s.audit.Within(ctx, q, entry)
}

// checkRun says whether a request on a claimed link was signed by the run
// that claimed it.
func checkRun(l store.AttachLink, run *RunRequest, now time.Time) error {
	if !l.ClaimKey.Valid {
		return nil
	}
	claimed := &ClaimedError{At: store.Time(l.ClaimedAt.Int64), Host: l.ClaimHost.String}
	key, err := attach.ParseRunKey(l.ClaimKey.String)
	if err != nil || run == nil {
		return claimed
	}
	if attach.VerifyRun(key, run.Method, run.Path, run.Header, run.Body, now) != nil {
		return claimed
	}
	return nil
}

// attachStep is a step as the link keeps it.
type attachStep struct {
	Step              string `json:"step"`
	At                int64  `json:"at"`
	Machines          int32  `json:"machines,omitempty"`
	TalosVersion      string `json:"talosVersion,omitempty"`
	KubernetesVersion string `json:"kubernetesVersion,omitempty"`
	Mode              string `json:"mode,omitempty"`
}

// versionRE is the contract's pattern; the contract bounds it at 64.
var versionRE = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.-]+)?$`)

// ReportAttachProgress keeps a step a run reports on its link: signed by the
// run that claimed it, while the link is active and for an hour after its
// fetch. A step reported again replaces the one before. A link out of that
// time, or never claimed, gets the one refusal; one whose run did not sign
// the report gets ClaimedError and an entry in the audit log.
func (s *Server) ReportAttachProgress(ctx context.Context, value string, run RunRequest, who Fetcher) error {
	var req struct {
		Step              string `json:"step"`
		Machines          *int32 `json:"machines"`
		TalosVersion      string `json:"talosVersion"`
		KubernetesVersion string `json:"kubernetesVersion"`
		Mode              string `json:"mode"`
	}
	if err := strictJSON(run.Body, &req); err != nil {
		return ErrBadAttachRequest
	}
	steps := []server.AttachStep{server.AttachStepClusterChecked, server.AttachStepAwaitingYes, server.AttachStepTalosAccessOn,
		server.AttachStepManifestApplied, server.AttachStepModeSet, server.AttachStepStopped}
	if !slices.Contains(steps, server.AttachStep(req.Step)) ||
		req.Machines != nil && (*req.Machines < 1 || *req.Machines > 10000) ||
		req.TalosVersion != "" && (len(req.TalosVersion) > 64 || !versionRE.MatchString(req.TalosVersion)) ||
		req.KubernetesVersion != "" && (len(req.KubernetesVersion) > 64 || !versionRE.MatchString(req.KubernetesVersion)) ||
		req.Mode != "" && req.Mode != string(server.Observe) && req.Mode != string(server.Manage) {
		return ErrBadAttachRequest
	}
	if !auth.WellFormed(value, auth.AttachLinkPrefix) {
		return ErrAttachLinkRefused
	}
	hash := auth.HashSecret(value)
	var (
		refused  bool
		claimed  error
		announce func()
	)
	err := s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		refused, claimed, announce = false, nil, nil
		l, err := q.GetAttachLinkByHash(ctx, hash)
		if errors.Is(err, store.ErrNotFound) {
			refused = true
			return nil
		}
		if err != nil {
			return err
		}
		now := s.now()
		switch {
		case !l.ClaimKey.Valid:
			refused = true
			return nil
		case l.State == string(server.AttachLinkActive) && now.Before(store.Time(l.ExpiresAt)):
		case l.State == string(server.AttachLinkUsed) && l.UsedAt.Valid && now.Before(store.Time(l.UsedAt.Int64).Add(attachReportWindow)):
		default:
			refused = true
			return nil
		}
		if claimed = checkRun(l, &run, now); claimed != nil {
			entry := audit.Entry{ActorKind: l.CreatedByKind, ActorID: l.CreatedByID.String, Action: "reportAttachProgress",
				ResourceType: "attach-links", ResourceID: l.ID, SourceAddress: who.SourceAddress, UserAgent: who.UserAgent, RequestID: who.RequestID}
			announce, err = s.denyRun(ctx, q, l.ID, entry, "the report is not signed by the run that claimed the link", http.StatusConflict)
			return err
		}
		var kept []attachStep
		if l.Progress.Valid {
			if err := json.Unmarshal([]byte(l.Progress.String), &kept); err != nil {
				kept = nil
			}
		}
		step := attachStep{Step: req.Step, At: store.Micros(now), TalosVersion: req.TalosVersion, KubernetesVersion: req.KubernetesVersion, Mode: req.Mode}
		if req.Machines != nil {
			step.Machines = *req.Machines
		}
		kept = slices.DeleteFunc(kept, func(k attachStep) bool { return k.Step == req.Step })
		kept = append(kept, step)
		b, err := json.Marshal(kept)
		if err != nil {
			return err
		}
		if ok, err := q.SetAttachLinkProgress(ctx, l.ID, string(b)); err != nil {
			return err
		} else if !ok {
			refused = true
			return nil
		}
		ev.Publish(server.ResourceKindAttachLink, l.ID, server.Updated, l.ClusterID)
		return nil
	})
	if err != nil {
		s.log.ErrorContext(ctx, "a report of the attach line could not be kept", "error", err.Error())
		return ErrAttachLinkUnavailable
	}
	if announce != nil {
		announce()
	}
	switch {
	case claimed != nil:
		return claimed
	case refused:
		return ErrAttachLinkRefused
	}
	return nil
}

// progressView is a link's progress as reads show it.
func progressView(p sql.NullString) *[]server.AttachProgress {
	if !p.Valid {
		return nil
	}
	var kept []attachStep
	if json.Unmarshal([]byte(p.String), &kept) != nil || len(kept) == 0 {
		return nil
	}
	out := make([]server.AttachProgress, 0, len(kept))
	for _, k := range kept {
		v := server.AttachProgress{Step: server.AttachStep(k.Step), At: store.Time(k.At)}
		if k.Machines > 0 {
			m := k.Machines
			v.Machines = &m
		}
		if k.TalosVersion != "" {
			t := k.TalosVersion
			v.TalosVersion = &t
		}
		if k.KubernetesVersion != "" {
			kv := k.KubernetesVersion
			v.KubernetesVersion = &kv
		}
		if k.Mode != "" {
			m := server.AgentMode(k.Mode)
			v.Mode = &m
		}
		out = append(out, v)
	}
	return &out
}

// strictJSON decodes one JSON object with no field it does not know.
func strictJSON(body []byte, into any) error {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("more than one JSON value")
	}
	return nil
}
