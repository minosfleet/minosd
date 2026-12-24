package conformance_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
)

// contractPath is the committed contract, relative to this package.
const contractPath = "../../../api/openapi.yaml"

// secretName matches property names that look like a secret or like cluster
// credentials. The pattern is the one of api/lint/minosd-rules.js;
// TestSecretNameIsTheLintPattern fails when the two differ.
var secretName = regexp.MustCompile(`(?i)` + secretNamePattern)

const secretNamePattern = `secret|password|passphrase|token|credential|kubeconfig|talosconfig|privatekey|cert|ca(crt|key)|bundle|hash|jwt|session|cookie|pem|psk|bearer|signature|key$`

// lintRulesPath is the lint ruleset, relative to this package.
const lintRulesPath = "../../../api/lint/minosd-rules.js"

// TestSecretNameIsTheLintPattern keeps the two checks on names in step: the
// lint reads the document, this package reads what a server answers, and both
// must look for the same names.
func TestSecretNameIsTheLintPattern(t *testing.T) {
	rules, err := os.ReadFile(lintRulesPath)
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^const SECRET_NAME = /(.+)/i;$`).FindSubmatch(rules)
	if m == nil {
		t.Fatalf("no line \"const SECRET_NAME = /.../i;\" in %s", lintRulesPath)
	}
	if string(m[1]) != secretNamePattern {
		t.Errorf("the pattern of secret-like names differs:\n lint %s\n test %s", m[1], secretNamePattern)
	}
	for _, name := range []string{"secret", "tokenHash", "sessionId", "caKey", "apiKey", "jwt", "clientCert", "signature"} {
		if !secretName.MatchString(name) {
			t.Errorf("%q is not seen as a name like a secret", name)
		}
	}
	for _, name := range []string{"id", "name", "nextCursor", "keyboard", "etag", "hex"} {
		if secretName.MatchString(name) {
			t.Errorf("%q is seen as a name like a secret", name)
		}
	}
}

// shownOnce lists the only responses allowed to carry a secret: the
// operation, the status and the top-level property. The same list, with
// the reasons, is in api/lint/minosd-rules.js.
var shownOnce = map[string]struct {
	status   int
	property string
}{
	"createJoinToken":   {http.StatusCreated, "secret"},
	"createToken":       {http.StatusCreated, "secret"},
	"exchangeLoginCode": {http.StatusOK, "secret"},
	"createAttachLink":  {http.StatusCreated, "secretUrl"},
}

// shownOnceWithin lists, per operation of shownOnce, the deeper properties
// that carry the same value in the same response (api/lint/minosd-rules.js
// lists them with a depth): the attach link on the agents' address.
var shownOnceWithin = map[string][]string{
	"createAttachLink": {".viaAgents.secretUrl"},
}

// noCredential lists the operations the contract leaves without a
// credential. The same list, with the reasons, is NO_CREDENTIAL in
// api/lint/minosd-rules.js.
var noCredential = []string{"exchangeLoginCode"}

// takesNoCredential reports whether an operation says plainly that it takes
// no credential: an empty security list, or one entry that names no scheme.
func takesNoCredential(o *openapi3.Operation) bool {
	if o.Security == nil {
		return false
	}
	sec := *o.Security
	return len(sec) == 0 || len(sec) == 1 && len(sec[0]) == 0
}

// responseHeaders lists the response headers of the contract, each reviewed
// as one that never carries a secret. The same list, with what each header
// carries, is in api/lint/minosd-rules.js.
var responseHeaders = []string{"ETag", "Location", "Cache-Control"}

// transportHeaders are the headers the HTTP server sets on every response:
// they describe the message, not the object, and the contract does not
// declare them.
var transportHeaders = []string{"Content-Type", "Content-Length", "Date"}

// hubHeaders are the headers the hub itself sets on every response of the
// public listener, each with the one value it may have: a constant carries
// nothing about the object.
var hubHeaders = map[string]string{"X-Content-Type-Options": "nosniff"}

// exchange is one request and its response as the client saw it.
type exchange struct {
	operationID string
	status      int
	header      http.Header
	body        *bytes.Buffer
	// issued is the secret value this response issued, when it is a
	// shown-once response.
	issued string
}

// undeclaredHeaders returns the headers of a response that neither the
// contract declares for this operation and status nor the HTTP server sets
// on every response, and the declared ones that are not on the reviewed
// list. A header is where a value could leave outside the body, so one the
// contract does not name is a failure.
func undeclaredHeaders(op *openapi3.Operation, status int, got http.Header) []string {
	declared := map[string]bool{}
	if ref := op.Responses.Status(status); ref != nil && ref.Value != nil {
		for name := range ref.Value.Headers {
			declared[http.CanonicalHeaderKey(name)] = true
		}
	}
	reviewed := map[string]bool{}
	for _, name := range responseHeaders {
		reviewed[http.CanonicalHeaderKey(name)] = true
	}
	var out []string
	for name := range got {
		name = http.CanonicalHeaderKey(name)
		transport := slices.ContainsFunc(transportHeaders, func(h string) bool { return http.CanonicalHeaderKey(h) == name })
		if transport {
			continue
		}
		if want, ok := hubHeaders[name]; ok {
			if v := got.Values(name); len(v) != 1 || v[0] != want {
				out = append(out, fmt.Sprintf("%s (set by the hub to %q, not %q)", name, want, v))
			}
			continue
		}
		if !declared[name] {
			out = append(out, name+" (not declared in the contract for this response)")
		} else if !reviewed[name] {
			out = append(out, name+" (not in responseHeaders)")
		}
	}
	sort.Strings(out)
	return out
}

// contractDoer sends requests, validates every response against the
// contract, and keeps what it saw for the checks that span the whole run.
type contractDoer struct {
	t      *testing.T
	router routers.Router
	http   *http.Client

	mu        sync.Mutex
	exchanges []*exchange
	seen      map[string]bool
	// issued holds the secret values returned by shown-once responses;
	// seenAfter the operations called since startSweep.
	issued    []string
	sweeping  bool
	seenAfter map[string]bool
}

// startSweep starts recording which operations are called from now on.
func (d *contractDoer) startSweep() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sweeping = true
	d.seenAfter = map[string]bool{}
}

func (d *contractDoer) Do(req *http.Request) (*http.Response, error) {
	resp, err := d.http.Do(req)
	if err != nil {
		return nil, err
	}
	where := fmt.Sprintf("%s %s -> %d", req.Method, req.URL.RequestURI(), resp.StatusCode)
	route, pathParams, err := d.router.FindRoute(req)
	if err != nil {
		d.t.Errorf("%s: no operation in the contract: %v", where, err)
		return resp, nil
	}
	op := route.Operation.OperationID
	ex := &exchange{operationID: op, status: resp.StatusCode, header: resp.Header.Clone(), body: &bytes.Buffer{}}
	for _, name := range undeclaredHeaders(route.Operation, resp.StatusCode, resp.Header) {
		d.t.Errorf("%s: response header %s", where, name)
	}
	d.mu.Lock()
	d.exchanges = append(d.exchanges, ex)
	d.seen[op] = true
	if d.sweeping {
		d.seenAfter[op] = true
	}
	d.mu.Unlock()

	input := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{
			Request:    req,
			PathParams: pathParams,
			Route:      route,
		},
		Status: resp.StatusCode,
		Header: resp.Header,
		Options: &openapi3filter.Options{
			// A status the contract does not list is a failure too.
			IncludeResponseStatus: true,
			MultiError:            true,
		},
	}

	// A stream is validated by its status and headers here; its events are
	// read by the test, recorded as they pass, and validated there.
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		input.Options.ExcludeResponseBody = true
		input.Body = io.NopCloser(&bytes.Buffer{})
		if err := openapi3filter.ValidateResponse(req.Context(), input); err != nil {
			d.t.Errorf("%s: response does not match %s: %v", where, contractPath, err)
		}
		resp.Body = &recordingBody{ReadCloser: resp.Body, d: d, to: ex.body}
		return resp, nil
	}

	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	ex.body.Write(body)
	input.Body = io.NopCloser(bytes.NewReader(body))
	if err := openapi3filter.ValidateResponse(req.Context(), input); err != nil {
		d.t.Errorf("%s: response does not match %s: %v", where, contractPath, err)
	}

	if len(body) > 0 && strings.Contains(resp.Header.Get("Content-Type"), "json") {
		var v any
		if err := json.Unmarshal(body, &v); err != nil {
			d.t.Errorf("%s: body is not JSON: %v", where, err)
			return resp, nil
		}
		exempt := ""
		if e, ok := shownOnce[op]; ok && e.status == resp.StatusCode {
			exempt = e.property
			// The one response that carries the value tells every cache on
			// the way not to keep it.
			if got := resp.Header.Get("Cache-Control"); got != "no-store" {
				d.t.Errorf("%s: a shown-once response with Cache-Control %q, want no-store", where, got)
			}
			if m, ok := v.(map[string]any); ok {
				if s, ok := m[exempt].(string); ok && s != "" {
					// An attach link's secret is the last part of its
					// address: that is the value searched for.
					if exempt == "secretUrl" {
						s = s[strings.LastIndex(s, "/")+1:]
					}
					d.mu.Lock()
					d.issued = append(d.issued, s)
					ex.issued = s
					d.mu.Unlock()
				} else {
					d.t.Errorf("%s: a shown-once response without its %q", where, exempt)
				}
			}
		}
		for _, name := range secretLikeNames(v, "", exempt) {
			if exempt != "" && slices.Contains(shownOnceWithin[op], name) {
				continue
			}
			d.t.Errorf("%s: response has a field named like a secret: %s", where, name)
		}
	}
	return resp, nil
}

// recordingBody keeps what is read from a stream.
type recordingBody struct {
	io.ReadCloser
	d  *contractDoer
	to *bytes.Buffer
}

func (r *recordingBody) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	r.d.mu.Lock()
	r.to.Write(p[:n])
	r.d.mu.Unlock()
	return n, err
}

// matchSchema validates a JSON value against a schema of the contract the way
// the validator of responses does: with the keywords of JSON Schema 2020-12,
// which an OpenAPI 3.1 document uses. Without them the library skips
// "unevaluatedProperties", the keyword that seals every object of the
// contract, and a value with members the schema does not name would pass.
func matchSchema(ref *openapi3.SchemaRef, v any) error {
	return ref.Value.VisitJSON(v, openapi3.EnableJSONSchema2020())
}

// TestMatchSchemaRefusesUndeclaredMembers proves that matchSchema applies the
// seal: every check that validates a value by hand rests on it.
func TestMatchSchemaRefusesUndeclaredMembers(t *testing.T) {
	h := newHarness(t)
	for schema, value := range map[string]string{
		"ResourceEvent": `{"kind":"cluster","id":"x","action":"created","extra":"anything"}`,
		"ResetEvent":    `{"reason":"x","extra":"anything"}`,
	} {
		var v any
		if err := json.Unmarshal([]byte(value), &v); err != nil {
			t.Fatal(err)
		}
		if err := matchSchema(h.doc.Components.Schemas[schema], v); err == nil {
			t.Errorf("%s accepts a member it does not name: %s", schema, value)
		}
		delete(v.(map[string]any), "extra")
		if err := matchSchema(h.doc.Components.Schemas[schema], v); err != nil {
			t.Errorf("%s refuses a value it describes: %v", schema, err)
		}
	}
}

// secretLikeNames returns the paths of object members whose names look like a
// secret. The values of "labels" are the owner's data, not field names.
// exempt is a top-level member allowed in a shown-once response.
func secretLikeNames(v any, path, exempt string) []string {
	var out []string
	switch v := v.(type) {
	case map[string]any:
		for k, sub := range v {
			p := path + "." + k
			if path == "" && k == exempt {
				continue
			}
			if secretName.MatchString(k) {
				out = append(out, p)
			}
			if k == "labels" {
				continue
			}
			out = append(out, secretLikeNames(sub, p, "")...)
		}
	case []any:
		for i, sub := range v {
			out = append(out, secretLikeNames(sub, fmt.Sprintf("%s[%d]", path, i), "")...)
		}
	}
	return out
}

// backend is what the tests need of an implementation besides the API: the
// two calls that stand in for the agent link, and the id that resumes the
// event stream from its start.
type backend interface {
	Observe(clusterID string, o memory.Observation) error
	UseJoinToken(secret string) (string, error)
	// FetchAttachLink spends an attach link by the last part of its
	// address, as its fetch does; the manifest is not looked at.
	FetchAttachLink(value string) error
	FirstEventID() string
	// SignIn records a user's sign-in with the groups of its claim.
	SignIn(userID string, groups []string, at time.Time) error
	// ReportIntent keeps a machine's comparison with its cluster's
	// intent, as the agent link brings it.
	ReportIntent(machineID string, r server.IntentReport) error
	// OldIntent leaves a cluster an intent of an old form, as a release
	// before it saved it.
	OldIntent(clusterID, form, text string) error
	// CoverMachines makes the cluster's intent cover the machines at the
	// addresses, as a saved import of them does, each compared with the
	// version now and holding it.
	CoverMachines(clusterID string, addrs ...string) error
	// SetAgentMode records the mode the cluster's agent says in its Hello.
	SetAgentMode(clusterID string, manage, chooses bool) error
	// ReportApply stands in for the agent's report of an apply request:
	// the request comes to state with its machines.
	ReportApply(id string, state server.ApplyRequestState, reason *server.ApplyRequestReason, machines []server.MachineApplyProgress) error
	// SayAgentImage records the image the cluster's agent says in its
	// Hello, in the mode it said last, taking agent updates.
	SayAgentImage(clusterID, image string) error
	// ReportAgentUpdate stands in for the agent: the update is given to it,
	// and it refuses with refused, or changed its image ("").
	ReportAgentUpdate(id, refused string) error
	// ReportUpgrade stands in for the agent's report of an upgrade
	// request: a pending one is given to the agent first, as the poll
	// would, and the report of phase (running, paused, ended; reason only
	// at the end) is held to the hub's rules. An error says the request
	// was not given, or the report was refused or not known.
	ReportUpgrade(id string, phase memory.UpgradePhase, reason server.UpgradeRequestReason, machines []server.MachineUpgradeProgress) error
	// ReportUpgradeStep is ReportUpgrade with the step a pause waits
	// before, which the agent names only with a pause.
	ReportUpgradeStep(id string, phase memory.UpgradePhase, reason server.UpgradeRequestReason, machines []server.MachineUpgradeProgress, next *server.UpgradeStep) error
	// ReportUpgradeManifests stands in for the agent's report of the
	// manifests sync of a running Kubernetes request: a report that names
	// no machine, with the sync step as given.
	ReportUpgradeManifests(id string, step server.UpgradeManifestsStep) error
	// SetAgentUpgrades stands in for the Hello of a new session of the
	// agent saying, in the mode it said last, whether it runs upgrade
	// requests.
	SetAgentUpgrades(clusterID string, upgrades bool) error
	// SetAgentUpgradesNoSchematic is SetAgentUpgrades(clusterID, true)
	// for an agent of an earlier release: it runs upgrade requests and
	// does not say that it takes a named schematic.
	SetAgentUpgradesNoSchematic(clusterID string) error
	// SetAgentUpgradesKubernetes is SetAgentUpgrades(clusterID, true)
	// for an agent that also says it runs upgrades of Kubernetes, as the
	// manage agent of this release does.
	SetAgentUpgradesKubernetes(clusterID string) error
	// SetAgentUpgradesSteps is SetAgentUpgradesKubernetes for an agent
	// that also says it runs upgrade requests in steps, as the manage agent
	// of this release does.
	SetAgentUpgradesSteps(clusterID string) error
	// SetAgentUpgradesChecks is SetAgentUpgradesSteps for an agent that
	// also says it answers checks of upgrades, as the manage agent of this
	// release does.
	SetAgentUpgradesChecks(clusterID string) error
	// AnswerUpgradeCheck stands in for the agent's answer to a pending
	// check: what an answer has is taken from answer.
	AnswerUpgradeCheck(id string, answer server.UpgradeCheckRequest) error
	// Advance moves on by d the clock the agent link's upgrade calls are
	// judged by (in memory: the server's clock).
	Advance(d time.Duration)
	// SayConfigImport stands in for a Hello of a new session of the
	// agent saying what it says of config imports: "allowed" or
	// "forbidden", or "" for an agent that does not read them.
	SayConfigImport(clusterID, setting string) error
	// ReadConfigImport stands in for the agent's read of an import: it is
	// given to the agent in the poll of its session, and the agent sends
	// machines (by the hub's ids) and the ones it could not read, with why.
	ReadConfigImport(id string, machines []intent.ImportMachine, unread map[string]server.ConfigImportMachineReason) error
}

// The implementations the contract is tested against.
const (
	// inMemory keeps everything in maps and checks no credential.
	inMemory = "in memory"
	// stored is the hub as it runs: the store, sign-in and permissions.
	stored = "store, sign-in and permissions"
)

// eachBackend runs a test against every implementation, the two side by
// side: each run builds its own server and client, and the package keeps no
// state a run changes.
func eachBackend(t *testing.T, test func(t *testing.T, kind string)) {
	for _, kind := range []string{inMemory, stored} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			test(t, kind)
		})
	}
}

// harness is one server and one client over a real HTTP connection.
type harness struct {
	t      *testing.T
	kind   string
	doc    *openapi3.T
	router routers.Router
	srv    backend
	c      *client.ClientWithResponses
	d      *contractDoer

	// base and raw reach the server without the generated client, for
	// requests that match no operation of the contract.
	base string
	raw  *http.Client

	// closedBase and closedHTTP reach the same implementation as a caller
	// whose credential is not accepted: for the in-memory one a second
	// server whose authenticator refuses everything, for the hub the same
	// server through a client that presents nothing.
	closedBase string
	closedHTTP *http.Client

	// actorKind and actorID are who the audit log names for the calls of
	// this harness; userID is that user, when the implementation has users.
	actorKind client.ActorKind
	actorID   string
	userID    string

	// hub is the assembled hub, when kind is stored.
	hub *storedHub
}

// acceptAnyCredential stands in for authentication, which the in-memory
// server does not have. Test only.
func acceptAnyCredential(context.Context, *openapi3filter.AuthenticationInput) error { return nil }

// newHarness returns a harness on the in-memory implementation.
func newHarness(t *testing.T) *harness { return newHarnessOf(t, inMemory) }

func newHarnessOf(t *testing.T, kind string) *harness {
	t.Helper()
	return newHarnessOfHub(t, kind, nil)
}

// newHarnessOfHub is newHarnessOf with the hub's options changed by change
// (for kind stored).
func newHarnessOfHub(t *testing.T, kind string, change func(*hub.APIOptions)) *harness {
	t.Helper()
	ctx := context.Background()

	doc, err := openapi3.NewLoader().LoadFromFile(contractPath)
	if err != nil {
		t.Fatalf("load %s: %v", contractPath, err)
	}
	if err := doc.Validate(ctx); err != nil {
		t.Fatalf("%s is not a valid OpenAPI document: %v", contractPath, err)
	}
	router, err := gorillamux.NewRouter(doc)
	if err != nil {
		t.Fatalf("router for %s: %v", contractPath, err)
	}
	h := &harness{t: t, kind: kind, doc: doc, router: router}

	switch kind {
	case inMemory:
		srv := memory.New(5 * time.Millisecond)
		open, err := httpapi.NewHandler(srv, httpapi.Options{Authenticate: acceptAnyCredential, Auditor: srv})
		if err != nil {
			t.Fatal(err)
		}
		ts := httptest.NewServer(open)
		t.Cleanup(ts.Close)
		// The same server behind an authenticator that refuses everything.
		closedHandler, err := httpapi.NewHandler(srv, httpapi.Options{Authenticate: refuseEveryCredential, Auditor: srv})
		if err != nil {
			t.Fatal(err)
		}
		closed := httptest.NewServer(closedHandler)
		t.Cleanup(closed.Close)
		h.srv, h.base, h.raw = srv, ts.URL, ts.Client()
		h.closedBase, h.closedHTTP = closed.URL, closed.Client()
		h.actorKind = client.ActorKindAnonymous
	case stored:
		hub := newStoredHub(t, change)
		// The harness acts as the bootstrap admin, in a browser session:
		// what the conformance test does needs every permission, and only
		// a session may create tokens.
		admin := hub.user(t, bootstrapSubject)
		h.hub, h.srv, h.base = hub, hub, hub.url
		h.raw = hub.client(t, hub.session(t, admin))
		h.closedBase, h.closedHTTP = hub.url, hub.client(t, nil)
		h.actorKind, h.actorID, h.userID = client.ActorKindUser, admin, admin
	default:
		t.Fatalf("no implementation %q", kind)
	}

	h.d = &contractDoer{t: t, router: router, http: h.raw, seen: map[string]bool{}, seenAfter: map[string]bool{}}
	h.c, err = client.NewClientWithResponses(h.base, client.WithHTTPClient(h.d))
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// operations returns the operationIds of the contract, by method.
func (h *harness) operations(methods ...string) []string {
	var out []string
	for _, item := range h.doc.Paths.Map() {
		for method, op := range item.Operations() {
			if len(methods) == 0 || slices.Contains(methods, method) {
				out = append(out, op.OperationID)
			}
		}
	}
	sort.Strings(out)
	return out
}

func ptr[T any](v T) *T { return &v }

func wantStatus(t *testing.T, what string, got, want int, body []byte) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: status %d, want %d; body: %s", what, got, want, body)
	}
}

// asJSON decodes a body or a value into generic JSON.
func asJSON(t *testing.T, v any) any {
	t.Helper()
	b, ok := v.([]byte)
	if !ok {
		var err error
		if b, err = json.Marshal(v); err != nil {
			t.Fatal(err)
		}
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("not JSON: %v: %s", err, b)
	}
	return out
}

// wantSubset fails unless every member of sent is in got with the same
// value: what was created or replaced reads back as it was sent.
func wantSubset(t *testing.T, what string, sent, got any) {
	t.Helper()
	s, g := asJSON(t, sent), asJSON(t, got)
	sm, ok := s.(map[string]any)
	gm, ok2 := g.(map[string]any)
	if !ok || !ok2 {
		t.Fatalf("%s: not objects: %v, %v", what, s, g)
	}
	for k, v := range sm {
		if !reflect.DeepEqual(gm[k], v) {
			t.Errorf("%s: %s sent %v, read %v", what, k, v, gm[k])
		}
	}
}

// wantSame fails unless a and b are the same JSON.
func wantSame(t *testing.T, what string, a, b any) {
	t.Helper()
	if x, y := asJSON(t, a), asJSON(t, b); !reflect.DeepEqual(x, y) {
		t.Errorf("%s:\n got %v\nwant %v", what, x, y)
	}
}

// quoted renders an etag field as the If-Match header takes it.
func quoted(etag string) string { return `"` + etag + `"` }

// wantETag fails unless the ETag header of a response is the etag field of
// its body in double quotes, and returns the header. A client takes If-Match
// from the header (RFC 9110, section 13.1.1), so a header that differs from
// the field would make every replace fail.
func wantETag(t *testing.T, what string, resp *http.Response, etag string) string {
	t.Helper()
	got := resp.Header.Get("ETag")
	if got != quoted(etag) {
		t.Errorf("%s: ETag header %q, but the etag field is %q", what, got, etag)
	}
	return got
}

// later returns a time in the future, in whole seconds, so that it reads back
// exactly as it was sent.
func later(d time.Duration) time.Time { return time.Now().UTC().Add(d).Truncate(time.Second) }
