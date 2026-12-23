// Package apiserver implements the minosd API (api/openapi.yaml) on the
// hub's store. A handler keeps nothing between requests: what it answers
// comes from the store, and what it changes goes there in one transaction,
// so any replica can serve any request.
//
// Every handler acts for the principal of the request (package auth). The
// permission table has already let the call through when a handler runs;
// the handler narrows what it shows to what the principal's grants cover,
// and treats a request without a principal as one that may see nothing.
//
// Lists are filtered, sorted and cut into pages here, after the rows of the
// collection were read from the store. That is enough for the fleets of the
// first release and is a known limit (see the README of the API).
package apiserver

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/ids"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/audit"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub/events"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/upgradetargets"
)

// Limits the contract states.
const (
	idempotencyTTL  = 24 * time.Hour
	joinTokenMinTTL = time.Minute
	joinTokenMaxTTL = 24 * time.Hour
	tokenMaxTTL     = 366 * 24 * time.Hour
	defaultPageSize = 50
)

// IdempotencyTTL is how long the answer to a create is kept for a retry.
const IdempotencyTTL = idempotencyTTL

const apiPrefix = "/api/v1alpha1"

// Revalidator establishes again what a principal is allowed, and fails when
// its credential no longer works.
type Revalidator interface {
	Revalidate(ctx context.Context, p *auth.Principal) (*auth.Principal, error)
}

// Server implements server.StrictServerInterface on a store.
type Server struct {
	// patchesStart is Options.PatchesStart.
	patchesStart bool

	version string
	store   store.Store
	events  *events.Log
	auth    Revalidator
	log     *slog.Logger
	now     func() time.Time

	// stale and silence are how long a joined agent may go without a
	// report before its cluster is shown as stale, and as disconnected.
	stale, silence time.Duration

	// login exchanges the codes of `minosctl login`; nil refuses them all.
	login LoginExchanger

	// keepAlive is how often an event stream sends a comment line while
	// nothing happens, and checks that its credential still works.
	keepAlive time.Duration

	// wake is told when an operation was created, so that the jobs of the
	// same process pick it up at once.
	wake func()

	// done ends the event streams when the hub shuts down.
	done <-chan struct{}

	// groupsMaxAge is for how long after a sign-in its groups count: the
	// credential check's setting, so that what the API shows of groups is
	// what they grant.
	groupsMaxAge time.Duration

	// bootstrap is the hub's configured bootstrap admin, whose user is
	// never disabled through the API.
	bootstrap auth.BootstrapAdmin

	// attach is what the hub needs to serve attach links.
	attach AttachLinks

	// audit records the fetches of attach links, which are not calls of
	// the API, and the ends of apply requests; nil refuses every fetch.
	audit *audit.Recorder

	// applyLost overrides ApplyLost.
	applyLost time.Duration

	// importLost overrides ConfigImportLost.
	importLost time.Duration

	// applyWord tells the agent link of this process that an apply request
	// of a cluster was made, or asked to stop; nil tells nobody.
	applyWord func(clusterID string)

	// versions is the list of Talos versions the upgrade targets offer;
	// nil answers that the hub has none.
	versions upgradetargets.Source
	// kubeVersions is where the Kubernetes versions come from; nil for
	// none.
	kubeVersions upgradetargets.KubeSource
}

var _ server.StrictServerInterface = (*Server)(nil)

// KeepAlive is how often the event stream sends a comment line while nothing
// happens.
const KeepAlive = 15 * time.Second

// Options configure a Server.
type Options struct {
	// Version is the hub's own version, which getHub reads.
	Version string

	Store  store.Store
	Events *events.Log
	Auth   Revalidator
	Log    *slog.Logger

	// KeepAlive overrides KeepAlive; tests set it.
	KeepAlive time.Duration

	// AgentSilence overrides DefaultAgentSilence.
	AgentSilence time.Duration

	// AgentStale overrides DefaultAgentStale. When it is not set and the
	// silence is, it is two thirds of the silence, as the defaults are.
	AgentStale time.Duration

	// GroupsMaxAge is the credential check's setting of the same name. It
	// has no default: a server that guessed it could show a group as
	// granting what it does not.
	GroupsMaxAge time.Duration

	// Login exchanges the codes of `minosctl login`; without it every code
	// is refused.
	Login LoginExchanger

	// Wake, when set, is called after an operation was created.
	Wake func()

	// BootstrapAdmin is the credential check's bootstrap admin, the way
	// back into a hub where nobody can manage access: the API refuses to
	// disable their user.
	BootstrapAdmin auth.BootstrapAdmin

	// Done, when set, ends every event stream once it is closed: a stream
	// would otherwise keep a hub that shuts down waiting for its client.
	Done <-chan struct{}

	// AttachLinks is what the hub needs to serve attach links; without it
	// the hub refuses to create them, and says what is missing.
	AttachLinks AttachLinks

	// Audit records the fetches of attach links; without it every fetch
	// is refused.
	Audit *audit.Recorder

	// ApplyLost overrides ApplyLost; tests set it.
	ApplyLost time.Duration

	// ApplyWord, when set, is told after a commit that made an apply
	// request of a cluster or asked a sent or running one to stop: the
	// agent link of the same process tells the cluster's agent at once
	// (link.Server.ApplyWord). The agent's poll stays without it.
	ApplyWord func(clusterID string)

	// TalosVersions is where the upgrade targets read the Talos versions
	// (the image factory, or the operator's file); without it the read
	// answers that the hub has no list.
	TalosVersions upgradetargets.Source

	// KubernetesVersions is where the upgrade targets of kind kubernetes
	// read the Kubernetes versions (the release markers, or the operator's
	// file); without it the read answers that the hub has no list.
	KubernetesVersions upgradetargets.KubeSource

	// PatchesStart lets an intent start in the patches form, as releases
	// before the settings form was the only start did. The binary never
	// sets it: tests do, for the intents those releases left in a store.
	PatchesStart bool
}

// New returns a server.
func New(o Options) (*Server, error) {
	if o.Store == nil || o.Events == nil || o.Auth == nil || o.Log == nil {
		return nil, errors.New("apiserver: the store, the events, the revalidator and the log are required")
	}
	// The first validation of a text would otherwise generate Talos
	// configurations, keys included, inside its own time limit.
	go intent.WarmValidation()
	if o.GroupsMaxAge <= 0 {
		return nil, errors.New("apiserver: for how long the groups of a sign-in are believed must be set")
	}
	if o.KeepAlive <= 0 {
		o.KeepAlive = KeepAlive
	}
	if o.Wake == nil {
		o.Wake = func() {}
	}
	switch {
	case o.AgentSilence <= 0 && o.AgentStale <= 0:
		o.AgentSilence, o.AgentStale = DefaultAgentSilence, DefaultAgentStale
	case o.AgentSilence <= 0:
		o.AgentSilence = DefaultAgentSilence
	case o.AgentStale <= 0:
		o.AgentStale = o.AgentSilence * 2 / 3
	}
	if o.AgentStale >= o.AgentSilence {
		return nil, fmt.Errorf("apiserver: an agent is shown stale after %s, which is not before it is shown disconnected (%s)", o.AgentStale, o.AgentSilence)
	}
	return &Server{
		version: o.Version, store: o.Store, events: o.Events, auth: o.Auth, log: o.Log, keepAlive: o.KeepAlive, wake: o.Wake, done: o.Done, stale: o.AgentStale, silence: o.AgentSilence,
		groupsMaxAge: o.GroupsMaxAge, login: o.Login, bootstrap: o.BootstrapAdmin, attach: o.AttachLinks, audit: o.Audit, applyLost: o.ApplyLost, applyWord: o.ApplyWord,
		versions: o.TalosVersions, kubeVersions: o.KubernetesVersions, patchesStart: o.PatchesStart,
		now: func() time.Time { return time.Now().UTC().Truncate(time.Microsecond) },
	}, nil
}

// write runs fn in one transaction and publishes the events it made only
// when the transaction was committed.
func (s *Server) write(ctx context.Context, fn func(q store.Queries, ev *events.Batch) error) error {
	var batch events.Batch
	err := s.store.Write(ctx, func(q store.Queries) error {
		batch = events.Batch{}
		return fn(q, &batch)
	})
	if err != nil {
		return err
	}
	batch.Flush(s.events)
	return nil
}

// newID returns a new identifier with the given prefix. It is random, so it
// is never given to another object.
func newID(prefix string) string {
	return ids.New(prefix)
}

// newETag returns a new version tag. Tags are random, so a tag is never used
// again, also after a change and its reversal.
func newETag() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // generated models always marshal
	}
	return string(b)
}

func sameJSON(a, b any) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(x) == string(y)
}

func hashOf(parts ...any) string {
	h := sha256.New()
	for _, p := range parts {
		b, err := json.Marshal(p)
		if err != nil {
			panic(err)
		}
		h.Write(b)
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// quoteETag renders a tag as an HTTP entity tag.
func quoteETag(tag string) string { return `"` + tag + `"` }

// matchesIfMatch reports whether an If-Match header value matches the tag.
// If-Match uses strong comparison (RFC 9110, section 13.1.1): only "*" or the
// tag exactly as the ETag header carries it, in double quotes, matches; a
// weak tag (W/"...") or a bare tag without quotes never does.
func matchesIfMatch(header, tag string) bool {
	if strings.TrimSpace(header) == "*" {
		return true
	}
	want := quoteETag(tag)
	for _, v := range strings.Split(header, ",") {
		if strings.TrimSpace(v) == want {
			return true
		}
	}
	return false
}

// problem returns problem details. A detail does not repeat an id from the
// path of the request: what was typed there may be a secret value typed in
// the place of an id, and an answer is logged in more places than a request.
func problem(status int, detail string) server.Problem { return httpapi.Problem(status, detail) }

func ptr[T any](v T) *T { return &v }

func nonNil[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

func nullJSON(v any, present bool) sql.NullString {
	if !present {
		return sql.NullString{}
	}
	return sql.NullString{String: mustJSON(v), Valid: true}
}

// ---------------------------------------------------------------------------
// Idempotency

// idemScope names where an Idempotency-Key counts: the caller, the
// operation and, for a sub-resource, its parent. A key belongs to the caller
// that sent it: another caller's request with the same key is another
// request.
//
// The scope is stored as the lower-case hexadecimal SHA-256 of the caller
// and the operation, separated by a NUL byte (the operation holds none, so
// the pair is unambiguous). The caller's name may hold any byte, and
// PostgreSQL refuses a NUL in text: the digest is text either dialect
// stores.
func idemScope(ctx context.Context, operation string) string {
	caller := "nobody"
	if p := auth.From(ctx); p != nil {
		caller = p.Caller()
	}
	return idemScopeOf(caller, operation)
}

// idemScopeOf is the scope of a caller's Idempotency-Keys for an operation.
func idemScopeOf(caller, operation string) string {
	sum := sha256.Sum256([]byte(caller + "\x00" + operation))
	return hex.EncodeToString(sum[:])
}

// replay looks up an Idempotency-Key. It returns the record of the first
// request with this key, or nil; mismatch is true when the key was used with
// another request.
func (s *Server) replay(ctx context.Context, q store.Queries, scope string, key *string, request ...any) (prev *store.IdempotencyKey, requestHash string, mismatch bool, err error) {
	requestHash = hashOf(request...)
	if key == nil {
		return nil, requestHash, false, nil
	}
	rec, err := q.GetIdempotencyKey(ctx, scope, *key)
	if errors.Is(err, store.ErrNotFound) {
		return nil, requestHash, false, nil
	}
	if err != nil {
		return nil, "", false, err
	}
	if s.now().Sub(store.Time(rec.CreatedAt)) > idempotencyTTL {
		return nil, requestHash, false, nil
	}
	if rec.RequestHash != requestHash {
		return nil, requestHash, true, nil
	}
	return &rec, requestHash, false, nil
}

// remember records the answer to a create. response is the body of the
// answer, or nil for an answer that carried a secret: then only the id of
// what was created is kept.
func (s *Server) remember(ctx context.Context, q store.Queries, scope string, key *string, requestHash string, response any, createdID string) error {
	if key == nil {
		return nil
	}
	body := ""
	if response != nil {
		body = mustJSON(response)
	}
	return q.PutIdempotencyKey(ctx, store.IdempotencyKey{Scope: scope, Key: *key, RequestHash: requestHash, CreatedAt: store.Micros(s.now()), CreatedID: createdID, Response: body})
}

const idempotencyMismatch = "this Idempotency-Key was used with a different request"

// ---------------------------------------------------------------------------
// Paging

var errBadCursor = errors.New("cursor is not valid for this list, its sort and its filters")

type cursor struct {
	Sig string `json:"s"`
	Key string `json:"k"`
	ID  string `json:"i"`
}

// bad says whether a cursor is not one of a request of the signature sig. No
// key or id holds a NUL, and PostgreSQL refuses one in the text it is asked
// to compare.
func (c cursor) bad(sig string) bool {
	return c.Sig != sig || strings.ContainsRune(c.Key+c.ID, 0)
}

// signature identifies a list request without its paging parameters, so that
// a cursor is used only with the list (by the type of its parameters), the
// sort and the filters it was made with.
func signature(params any, parents ...string) string {
	b, err := json.Marshal(params)
	if err != nil {
		panic(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		panic(err)
	}
	delete(m, "cursor")
	delete(m, "pageSize")
	return hashOf(fmt.Sprintf("%T", params), m, parents)[:16]
}

// timeKey renders a time so that the order of the strings is the order of the
// times.
func timeKey(t time.Time) string { return t.UTC().Format(timeKeyLayout) }

const timeKeyLayout = "2006-01-02T15:04:05.000000000Z"

// sortSpec is how one sort value orders items: by key, then by id ascending.
type sortSpec[T any] struct {
	key  func(T) string
	desc bool
}

// less says whether an item of key ak and id aid comes before one of bk and
// bid.
func (s sortSpec[T]) less(ak, aid, bk, bid string) bool {
	if ak != bk {
		return (ak < bk) != s.desc
	}
	return aid < bid
}

// readCursor reads the cursor of a list request of the signature sig.
func readCursor(after, sig string) (cursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(after)
	var c cursor
	if err != nil || json.Unmarshal(raw, &c) != nil || c.bad(sig) {
		return cursor{}, errBadCursor
	}
	return c, nil
}

// paginate sorts items, starts after the cursor, and cuts one page.
func paginate[T any](items []T, id func(T) string, spec sortSpec[T], sig string, after *string, size *int32) ([]T, *string, error) {
	if spec.key == nil {
		// A sort the contract has and this code does not: refuse, rather
		// than answer in some order.
		return nil, nil, errors.New("this sort is not supported")
	}
	slices.SortFunc(items, func(a, b T) int {
		ak, aid, bk, bid := spec.key(a), id(a), spec.key(b), id(b)
		switch {
		case ak == bk && aid == bid:
			return 0
		case spec.less(ak, aid, bk, bid):
			return -1
		default:
			return 1
		}
	})

	start := 0
	if after != nil {
		c, err := readCursor(*after, sig)
		if err != nil {
			return nil, nil, err
		}
		for start < len(items) && !spec.less(c.Key, c.ID, spec.key(items[start]), id(items[start])) {
			start++
		}
	}
	n := defaultPageSize
	if size != nil {
		n = int(*size)
	}
	end := min(start+n, len(items))
	page := items[start:end]
	if end == len(items) {
		return page, nil, nil
	}
	last := items[end-1]
	b, _ := json.Marshal(cursor{Sig: sig, Key: spec.key(last), ID: id(last)})
	next := base64.RawURLEncoding.EncodeToString(b)
	return page, &next, nil
}

// anyOf reports whether a repeated filter allows v: an absent or empty filter
// allows everything.
func anyOf[T comparable](filter *[]T, v T) bool {
	return filter == nil || len(*filter) == 0 || slices.Contains(*filter, v)
}

// anyOfList reports whether a repeated filter allows at least one of values.
func anyOfList(filter *[]string, values []string) bool {
	if filter == nil || len(*filter) == 0 {
		return true
	}
	for _, v := range values {
		if slices.Contains(*filter, v) {
			return true
		}
	}
	return false
}

// matchLabels reports whether labels satisfy a selector of comma-separated
// requirements, all of which must hold.
func matchLabels(selector *server.LabelSelector, labels *server.Labels) bool {
	if selector == nil || *selector == "" {
		return true
	}
	var have map[string]string
	if labels != nil {
		have = *labels
	}
	for _, req := range strings.Split(string(*selector), ",") {
		k, v, withValue := strings.Cut(req, "=")
		got, ok := have[k]
		if !ok || (withValue && got != v) {
			return false
		}
	}
	return true
}

// labelKey is what a label key looks like: the key of a requirement of a
// label selector, so that every label that is stored can be selected.
var labelKey = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._/-]{0,251}[A-Za-z0-9])?$`)

// badLabelKey reports whether labels have a key the contract refuses. The
// contract bounds the number of labels and their values in the schema; the
// rule for keys it can only state, so it is checked here.
func badLabelKey(labels *server.Labels) bool {
	if labels == nil {
		return false
	}
	for k := range *labels {
		if !labelKey.MatchString(k) {
			return true
		}
	}
	return false
}

const labelKeyProblem = "a label key must be 1 to 253 letters, digits, dots, dashes, underscores and slashes, and start and end with a letter or a digit"

func inWindow(t time.Time, since, until *time.Time) bool {
	return (since == nil || !t.Before(*since)) && (until == nil || t.Before(*until))
}

// ---------------------------------------------------------------------------
// Who may see what

// canSee reports whether the principal of the request may read a cluster.
func canSee(ctx context.Context, clusterID string) bool {
	return auth.From(ctx).RoleOn(clusterID) >= auth.Viewer
}

// isFleetAdmin reports whether the principal of the request manages access.
func isFleetAdmin(ctx context.Context) bool {
	return auth.From(ctx).FleetRole() >= auth.Admin
}
