// Package memory is an in-memory implementation of the minosd API
// (api/openapi.yaml). It keeps everything in maps, checks no credential and
// loses everything when the process ends: it lets the contract be exercised
// end to end through the generated client without the hub's store and
// sign-in, for the conformance tests, client tests and the interface's
// development server. Observe and UseJoinToken stand in for the agent link.
package memory

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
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

// Server implements server.StrictServerInterface over maps.
type Server struct {
	// PatchesStart lets an intent start in the patches form, as the hub's
	// option of the same name; set before the server is used.
	PatchesStart bool

	mu  sync.Mutex
	now func() time.Time
	seq uint64

	clusters     map[string]*server.Cluster
	joinTokens   map[string]*joinToken
	attachLinks  map[string]*attachLink
	machines     map[string]*server.Machine
	health       map[string]*server.ClusterHealth
	components   map[string]*server.ClusterComponents
	settings     map[string]*server.ClusterSettings
	rewrite      map[string]*intent.RewriteFacts
	changes      map[string]*server.Change
	users        map[string]*server.User
	roleBindings map[string]*server.RoleBinding
	tokens       map[string]*token
	audit        map[string]*server.AuditEvent
	operations   map[string]*server.Operation
	idempotency  map[string]idempotent

	// intents are the intents by cluster; intentVersions the last version
	// given to an intent of each cluster, kept after the intent is deleted.
	intents        map[string]*server.ClusterIntent
	intentVersions map[string]int64
	// descriptions are the descriptions by cluster; descriptionVersions the
	// last version given to a description of each cluster, kept after the
	// description is deleted.
	descriptions map[string]*server.ClusterDescription
	// leads are who leads each cluster's configuration; a cluster without
	// one is led by the hub.
	leads               map[string]*server.ClusterLead
	descriptionVersions map[string]int64
	// intentHistory are the kept versions of each cluster's intent with
	// their text, the oldest first, at most intentVersionsKept; kept
	// after the intent is deleted, gone with the cluster.
	intentHistory map[string][]server.ClusterIntentVersion
	// intentLayers are the targeted layers of each cluster's intent, by
	// cluster and id; gone with the intent.
	intentLayers map[string]map[string]*server.IntentLayer
	// intentReports are the reports of the agent against the intent, by
	// cluster and machine (ReportIntent).
	intentReports map[string]map[string]server.IntentReport
	// applyRequests are the apply requests by id.
	applyRequests map[string]*server.ApplyRequest
	// agentUpdates are the agent updates by id; agentImages the image each
	// cluster's agent said it runs.
	agentUpdates map[string]*server.AgentUpdate
	agentImages  map[string]string
	// configImports are the config imports by id; agentImports what each
	// cluster's agent said of imports (SayConfigImport).
	configImports map[string]*configImport
	agentImports  map[string]string
	// upgradeRequests are the upgrade requests by id.
	upgradeRequests map[string]*server.UpgradeRequest
	// agentUpgrades are the clusters whose agent said it runs upgrade
	// requests (SetAgentUpgrades).
	agentUpgrades map[string]bool
	// agentSchematic are the clusters whose agent also said that it takes
	// a named schematic (SetAgentUpgrades; not SetAgentUpgradesNoSchematic).
	agentSchematic map[string]bool
	// agentKubernetes are the clusters whose agent also said that it runs
	// upgrades of Kubernetes (SetAgentUpgradesKubernetes and
	// SetAgentUpgradesSteps).
	agentKubernetes map[string]bool
	// agentSteps are the clusters whose agent also said that it runs
	// upgrade requests in steps (SetAgentUpgradesSteps).
	agentSteps map[string]bool
	// agentChecks are the clusters whose agent also said that it answers
	// checks of upgrades (SetAgentUpgradesChecks); upgradeChecks are the
	// checks by id.
	agentChecks   map[string]bool
	upgradeChecks map[string]*server.UpgradeCheckRequest
	// talosVersions is the list of Talos versions the upgrade targets
	// offer: TalosVersions, fixed.
	talosVersions upgradetargets.Source
	// kubeVersions is the list of Kubernetes versions the upgrade targets
	// of kind kubernetes offer: KubernetesVersions, fixed.
	kubeVersions upgradetargets.KubeSource
	// upgradeResumes are the upgrade requests a caller resumed whose agent
	// has not said yet that it went on.
	upgradeResumes map[string]bool
	// upgradeRuns is what the hub keeps of an upgrade request given to an
	// agent besides the request itself, by its id; upgradeSessions counts
	// the sessions of each cluster's agent (SetAgentUpgrades).
	upgradeRuns     map[string]*upgradeRun
	upgradeSessions map[string]int
	// upgradeLater is how far Advance moved the clock of takeovers on.
	upgradeLater time.Duration
	// agentChooses are the clusters whose agent said it takes a request
	// limited to chosen machines.
	agentChooses map[string]bool
	// agentLayers are the clusters whose agent said it takes an intent's
	// targeted layers: every agent that says its mode here (SetAgentMode)
	// is of a version that does.
	agentLayers map[string]bool

	// notifications are the bell's, the oldest first, at most
	// notificationsKept; noteSeq the last sequence number given, readMark
	// the one caller's read mark.
	notifications []server.Notification
	noteSeq       int64
	readMark      int64

	events *eventLog

	// refreshStep is how long each step of a refresh operation takes.
	refreshStep time.Duration

	// started is when the server was made: the caller's session, which
	// this server only pretends, ends a day after it.
	started time.Time
}

var (
	_ server.StrictServerInterface = (*Server)(nil)
	_ httpapi.Auditor              = (*Server)(nil)
)

type joinToken struct {
	server.JoinToken
	hash string
}

type token struct {
	server.Token
	hash string
}

// idempotent is what a create with an Idempotency-Key returned, so that the
// same request repeated returns the same result. For a create that issues a
// secret, only the id of the created object is kept, never the response.
type idempotent struct {
	requestHash string
	at          time.Time
	response    any
	createdID   string
}

// New returns an empty server. refreshStep sets the duration of each step of
// a refresh operation.
func New(refreshStep time.Duration) *Server {
	now := func() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }
	return &Server{
		now:                 now,
		started:             now().Truncate(time.Second),
		clusters:            map[string]*server.Cluster{},
		joinTokens:          map[string]*joinToken{},
		attachLinks:         map[string]*attachLink{},
		machines:            map[string]*server.Machine{},
		health:              map[string]*server.ClusterHealth{},
		components:          map[string]*server.ClusterComponents{},
		settings:            map[string]*server.ClusterSettings{},
		rewrite:             map[string]*intent.RewriteFacts{},
		changes:             map[string]*server.Change{},
		users:               map[string]*server.User{},
		roleBindings:        map[string]*server.RoleBinding{},
		tokens:              map[string]*token{},
		audit:               map[string]*server.AuditEvent{},
		operations:          map[string]*server.Operation{},
		idempotency:         map[string]idempotent{},
		intents:             map[string]*server.ClusterIntent{},
		descriptions:        map[string]*server.ClusterDescription{},
		descriptionVersions: map[string]int64{},
		leads:               map[string]*server.ClusterLead{},
		intentVersions:      map[string]int64{},
		intentHistory:       map[string][]server.ClusterIntentVersion{},
		intentLayers:        map[string]map[string]*server.IntentLayer{},
		intentReports:       map[string]map[string]server.IntentReport{},
		applyRequests:       map[string]*server.ApplyRequest{},
		agentUpdates:        map[string]*server.AgentUpdate{},
		configImports:       map[string]*configImport{},
		agentImports:        map[string]string{},
		agentImages:         map[string]string{},
		upgradeRequests:     map[string]*server.UpgradeRequest{},
		agentUpgrades:       map[string]bool{},
		agentSchematic:      map[string]bool{},
		agentKubernetes:     map[string]bool{},
		agentSteps:          map[string]bool{},
		agentChecks:         map[string]bool{},
		upgradeChecks:       map[string]*server.UpgradeCheckRequest{},
		upgradeResumes:      map[string]bool{},
		upgradeRuns:         map[string]*upgradeRun{},
		upgradeSessions:     map[string]int{},
		talosVersions:       upgradetargets.Fixed{List: TalosVersions},
		kubeVersions:        upgradetargets.FixedKube{List: KubernetesVersions},
		agentChooses:        map[string]bool{},
		agentLayers:         map[string]bool{},
		events:              newEventLog(1000),
		refreshStep:         refreshStep,
	}
}

// nextID returns a new identifier with the given prefix.
func (s *Server) nextID(prefix string) string {
	s.seq++
	return fmt.Sprintf("%s-%012x", prefix, s.seq)
}

// nextETag returns a new version tag. Tags come from one counter, so a tag is
// never reused, also after a change and its reversal.
func (s *Server) nextETag() string {
	s.seq++
	return strconv.FormatUint(s.seq, 36)
}

// clone returns a deep copy, so that what a handler returns never aliases
// what the server keeps.
func clone[T any](v T) T {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // generated models always marshal
	}
	var out T
	if err := json.Unmarshal(b, &out); err != nil {
		panic(err)
	}
	return out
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

// newSecret returns a value to show once, and its hash, which is all the
// server keeps. The prefix lets secret scanners recognise a leaked value.
func newSecret(prefix string) (value, hash string) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand does not fail on supported platforms
	}
	value = prefix + base64.RawURLEncoding.EncodeToString(b)
	return value, secretHash(value)
}

func secretHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// ---------------------------------------------------------------------------
// Idempotency

// replay looks up an Idempotency-Key. It returns the record of the first
// request with this key, or nil; mismatch is true when the key was used with
// another request. scope names the operation and, for a sub-resource, its
// parent.
func (s *Server) replay(scope string, key *string, request ...any) (prev *idempotent, requestHash string, mismatch bool) {
	requestHash = hashOf(request...)
	if key == nil {
		return nil, requestHash, false
	}
	k := scope + "\x00" + *key
	rec, ok := s.idempotency[k]
	if !ok {
		return nil, requestHash, false
	}
	if s.now().Sub(rec.at) > idempotencyTTL {
		delete(s.idempotency, k)
		return nil, requestHash, false
	}
	if rec.requestHash != requestHash {
		return nil, requestHash, true
	}
	return &rec, requestHash, false
}

func (s *Server) remember(scope string, key *string, requestHash string, response any, createdID string) {
	if key == nil {
		return
	}
	// Records past their time are of no use to anyone: drop them here, so
	// that the map holds at most what 24 hours of creates left in it.
	for k, rec := range s.idempotency {
		if s.now().Sub(rec.at) > idempotencyTTL {
			delete(s.idempotency, k)
		}
	}
	s.idempotency[scope+"\x00"+*key] = idempotent{requestHash: requestHash, at: s.now(), response: response, createdID: createdID}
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
func timeKey(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z") }

// sortSpec is how one sort value orders items: by key, then by id ascending.
type sortSpec[T any] struct {
	key  func(T) string
	desc bool
}

// paginate sorts items, starts after the cursor, and cuts one page.
func paginate[T any](items []T, id func(T) string, spec sortSpec[T], sig string, after *string, size *int32) ([]T, *string, error) {
	less := func(ak, aid, bk, bid string) bool {
		if ak != bk {
			return (ak < bk) != spec.desc
		}
		return aid < bid
	}
	slices.SortFunc(items, func(a, b T) int {
		ak, aid, bk, bid := spec.key(a), id(a), spec.key(b), id(b)
		switch {
		case ak == bk && aid == bid:
			return 0
		case less(ak, aid, bk, bid):
			return -1
		default:
			return 1
		}
	})

	start := 0
	if after != nil {
		raw, err := base64.RawURLEncoding.DecodeString(*after)
		var c cursor
		if err != nil || json.Unmarshal(raw, &c) != nil || c.bad(sig) {
			return nil, nil, errBadCursor
		}
		for start < len(items) && !less(c.Key, c.ID, spec.key(items[start]), id(items[start])) {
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
