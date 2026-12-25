// Package httpapi serves an implementation of the minosd API over HTTP: every
// request is checked against the embedded contract (api/openapi.yaml) before
// it reaches the typed handlers, every error is application/problem+json, and
// every call that changes something is reported to an auditor.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"
	nethttpmiddleware "github.com/oapi-codegen/nethttp-middleware"

	"github.com/minosfleet/minosd/api"
	"github.com/minosfleet/minosd/internal/api/server"
)

// Call describes one API call that changed something, or tried to.
type Call struct {
	// OperationID is the operationId of the call in the contract.
	OperationID string

	// ResourceType is the collection the call was about ("clusters",
	// "join-tokens", ...); ResourceID the object, when the call made or
	// found one.
	ResourceType string
	ResourceID   string

	// Status is the HTTP status of the response.
	Status int

	SourceAddress string
	UserAgent     string
}

// Auditor records calls that change something. It is told only of calls whose
// credential was accepted, and every string of a Call is bounded (see audit),
// so that what it stores cannot be grown or chosen by a caller the hub does
// not know.
//
// Audit returns an error when the call could not be recorded. The caller is
// then answered 500 instead of what the handler answered: a call that left
// no trail is not reported as a success.
type Auditor interface {
	Audit(ctx context.Context, call Call) error
}

// Options configure the handler.
type Options struct {
	// Authenticate checks the credential of a request against one security
	// scheme of the contract (a bearer token or the session cookie). It is
	// required: the handler refuses to start without one, so that no
	// deployment runs without authentication by omission. An error that
	// wraps ErrUnavailable says the credential could not be checked, and
	// the request is answered 503; any other error refuses the credential
	// with 401.
	Authenticate openapi3filter.AuthenticationFunc

	// Auditor, when set, is told of every call that is not a GET or a HEAD,
	// whose credential was accepted and whose handler did not say that it
	// changes nothing (ChangesNothing).
	Auditor Auditor

	// Middlewares run around every typed handler, after the request passed
	// the contract and its credential was accepted. The last one is the
	// outermost. The check of what a caller may do belongs here: a
	// middleware that answers by itself returns a nil response.
	Middlewares []server.StrictMiddlewareFunc

	// ClientAddress names the client of a request for the audit log; nil:
	// the address that connected.
	ClientAddress func(*http.Request) string
}

// NewHandler returns the HTTP handler of the API.
func NewHandler(s server.StrictServerInterface, opts Options) (http.Handler, error) {
	if opts.Authenticate == nil {
		return nil, errors.New("httpapi: Options.Authenticate is required")
	}
	spec, err := openapi3.NewLoader().LoadFromData(api.OpenAPI)
	if err != nil {
		return nil, fmt.Errorf("load embedded OpenAPI document: %w", err)
	}
	router, err := gorillamux.NewRouter(spec)
	if err != nil {
		return nil, fmt.Errorf("route the embedded OpenAPI document: %w", err)
	}

	strict := server.NewStrictHandlerWithOptions(s, opts.Middlewares, server.StrictHTTPServerOptions{
		// The body passed the contract and still could not be decoded. The
		// decoder's error quotes what it read, so it is not passed on.
		RequestErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, _ error) {
			WriteProblem(w, http.StatusBadRequest, "the request body cannot be read as this operation's JSON")
		},
		// An internal error is not described to the client: its text may
		// carry details of the server.
		ResponseErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, _ error) {
			WriteProblem(w, http.StatusInternalServerError, "internal error")
		},
	})

	mux := http.NewServeMux()
	h := server.HandlerWithOptions(strict, server.StdHTTPServerOptions{
		BaseRouter: mux,
		ErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			WriteProblem(w, http.StatusBadRequest, bindingProblem(err))
		},
	})

	validate := nethttpmiddleware.OapiRequestValidatorWithOptions(spec, &nethttpmiddleware.Options{
		Options: openapi3filter.Options{AuthenticationFunc: func(ctx context.Context, in *openapi3filter.AuthenticationInput) error {
			err := opts.Authenticate(ctx, in)
			if st := stateOf(in.RequestValidationInput.Request); st != nil {
				switch {
				case err == nil:
					st.credentialAccepted = true
				case errors.Is(err, ErrUnavailable):
					st.credentialUnchecked = true
				}
			}
			return err
		}},
		ErrorHandlerWithOpts: func(_ context.Context, err error, w http.ResponseWriter, r *http.Request, o nethttpmiddleware.ErrorHandlerOpts) {
			var tooLarge *http.MaxBytesError
			switch {
			// The middleware answers 404 to any request that matches no
			// operation. A path of the contract with a method it does not
			// have is 405, with the methods it has (RFC 9110, section 15.5.6).
			case errors.Is(err, routers.ErrMethodNotAllowed):
				w.Header().Set("Allow", strings.Join(allowedMethods(router, r), ", "))
				WriteProblem(w, http.StatusMethodNotAllowed, "method not allowed")
			case o.StatusCode == http.StatusNotFound:
				WriteProblem(w, http.StatusNotFound, "no such path")
			// The validator reads the whole body before it asks the
			// authenticator, so a body over the limit is refused here whoever
			// sent it, and the validator reports it as a failed credential.
			// The answer names only the limit, which is public.
			case errors.As(err, &tooLarge) || bodyTooLarge(r):
				WriteProblem(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("the request body is larger than %d bytes", MaxRequestBody))
			// Why a credential was refused stays on the server: the text of
			// the authenticator's error (which token, which user, expired or
			// unknown, a failure of the store) is not for a caller who has
			// shown no credential.
			//
			// A credential that could not be checked, because the store
			// failed, is neither refused nor accepted: 503, and the caller
			// keeps it. When a request's one credential is refused for a
			// scheme and could not be checked for another, the answer is
			// 503 too: it may still be good.
			//
			// When the request's own context has ended, its client is gone
			// and the hub did not fail: the answer, which nobody reads, is
			// 499 (the status proxies use for a closed request), so that
			// it is not counted as a 503 of the hub.
			case o.StatusCode == http.StatusUnauthorized && credentialUnchecked(r, err) && r.Context().Err() != nil:
				WriteProblem(w, StatusClientClosedRequest, "the request ended before its credential was checked")
			case o.StatusCode == http.StatusUnauthorized && credentialUnchecked(r, err):
				WriteProblem(w, http.StatusServiceUnavailable, unavailableDetail)
			case o.StatusCode == http.StatusUnauthorized:
				WriteProblem(w, http.StatusUnauthorized, unauthorizedDetail)
			case o.StatusCode == http.StatusBadRequest:
				WriteProblem(w, http.StatusBadRequest, requestProblem(err))
			// Anything else is a failure of the validator itself.
			default:
				WriteProblem(w, http.StatusInternalServerError, "internal error")
			}
		},
	})
	return withState(refuseUnkept(audit(router, opts.Auditor, opts.ClientAddress, validate(refuseUnknownQuery(router, h))))), nil
}

// ErrUnavailable is what an authenticator wraps when it could not decide
// whether a credential is valid: the store that holds credentials failed, or
// the hub is not able to record the caller. The request is answered 503, not
// 401: the credential may well be good, and a client told it is not would
// discard it or send a person to sign in again. Nothing is let through.
var ErrUnavailable = errors.New("the credential could not be checked")

// StatusClientClosedRequest is the answer to a request whose client went
// away before its credential was checked. It is not in the contract: no
// client receives it. It keeps such requests apart from the hub's own
// failures in its metrics and logs.
const StatusClientClosedRequest = 499

// unavailableDetail is all a caller is told when its credential could not
// be checked.
const unavailableDetail = "couldn't check the session or token; try again shortly"

// MaxRequestBody is the largest request body the API reads, in bytes. The
// largest request of the contract is far smaller; a larger body gets 413
// before it is parsed.
const MaxRequestBody = 1 << 20

// unauthorizedDetail is all a caller without an accepted credential is told.
const unauthorizedDetail = "the session or token is missing, invalid or expired; sign in again"

// requestState is what the layers of the handler tell each other about one
// request.
type requestState struct {
	// bodyTooLarge: reading the body hit MaxRequestBody.
	bodyTooLarge bool
	// credentialAccepted: the authenticator accepted a credential of the
	// request for at least one security scheme.
	credentialAccepted bool
	// credentialUnchecked: for at least one security scheme the
	// authenticator could not decide (ErrUnavailable).
	credentialUnchecked bool
	// rawQuery: the query string as the client sent it. The validator
	// writes the query again with the defaults it fills in, and drops a
	// pair it cannot read.
	rawQuery string
	// changesNothing: the operation's handler said that this call stores
	// and changes nothing (ChangesNothing), so it leaves no audit entry.
	changesNothing bool
}

// ChangesNothing tells the audit layer that the call being served stores
// nothing and changes nothing, whatever it answers: a check of a text, a
// layout of it, a dry run. Such a call leaves no audit entry. A handler
// says it only where that holds for every path through it, and only once
// it runs: a call the authorization layer refused never reaches it, so a
// refused check is still recorded. Without a request state (a handler
// called directly, in a test) it does nothing.
func ChangesNothing(ctx context.Context) {
	if st, _ := ctx.Value(stateKey{}).(*requestState); st != nil {
		st.changesNothing = true
	}
}

// credentialUnchecked reports whether the authenticator could not decide on
// a credential of r. The request's state says it; the error of the validator
// is read too, for a request that has no state.
func credentialUnchecked(r *http.Request, err error) bool {
	if st := stateOf(r); st != nil && st.credentialUnchecked {
		return true
	}
	return errors.Is(err, ErrUnavailable)
}

type stateKey struct{}

func stateOf(r *http.Request) *requestState {
	st, _ := r.Context().Value(stateKey{}).(*requestState)
	return st
}

// withState gives each request its state and stops reading its body after
// MaxRequestBody bytes. The limit is on what is read, not on Content-Length,
// so that it also holds for a body sent in chunks.
func withState(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st := &requestState{rawQuery: r.URL.RawQuery}
		if r.Body != nil && r.Body != http.NoBody {
			r.Body = &limitedBody{ReadCloser: http.MaxBytesReader(w, r.Body, MaxRequestBody), st: st}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), stateKey{}, st)))
	})
}

// limitedBody remembers that the limit was hit, for a validator that does
// not pass the reader's error on.
type limitedBody struct {
	io.ReadCloser
	st *requestState
}

func (b *limitedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		b.st.bodyTooLarge = true
	}
	return n, err
}

func bodyTooLarge(r *http.Request) bool {
	st := stateOf(r)
	return st != nil && st.bodyTooLarge
}

// requestProblem says where a request does not match the contract: the
// parameter or the body, the place in the body and the keyword of the schema
// it broke. It never repeats a value of the request: the validator's own
// message quotes the value, and a value may be something the caller must not
// see echoed into logs of responses (a first configuration carries keys).
func requestProblem(err error) string {
	where := "the request"
	var schema *openapi3.Schema
	var re *openapi3filter.RequestError
	if errors.As(err, &re) {
		switch {
		case re.Parameter != nil:
			where = fmt.Sprintf("the %s parameter %q", re.Parameter.In, re.Parameter.Name)
		case re.RequestBody != nil:
			where = "the request body"
			if media := re.RequestBody.Content.Get("application/json"); media != nil && media.Schema != nil {
				schema = media.Schema.Value
			}
		}
	}
	detail := where + " does not match the contract"
	var se *openapi3.SchemaError
	if errors.As(err, &se) {
		if at := declaredPointer(schema, se.JSONPointer()); at != "" {
			detail += " at " + at
		}
		if keyword := se.SchemaField; keyword != "" && schemaKeyword.MatchString(keyword) {
			detail += " (" + keyword + ")"
		}
		// Said with any keyword, and with none: a body wrong in two ways has
		// no one keyword.
		if missing := missingFields(se); len(missing) > 0 {
			detail += ": missing " + strings.Join(missing, ", ")
		}
	}
	var pe *openapi3filter.ParseError
	if errors.As(err, &pe) && pe.Kind == openapi3filter.KindInvalidFormat && re != nil && re.RequestBody != nil {
		detail += ": it is not JSON"
	}
	return detail
}

// missingFields are the fields the contract requires of the object an error
// is about and the object does not have. The names are the contract's, never
// the caller's.
func missingFields(se *openapi3.SchemaError) []string {
	object, ok := se.Value.(map[string]any)
	if !ok || se.Schema == nil {
		return nil
	}
	var out []string
	for _, name := range se.Schema.Required {
		if _, has := object[name]; !has {
			out = append(out, name)
		}
	}
	return out
}

// schemaKeyword is what the name of a JSON Schema keyword looks like.
var schemaKeyword = regexp.MustCompile(`^[A-Za-z$]{1,32}$`)

// declaredPointer renders the place of an error in a body as a JSON pointer,
// as far as the contract names it: a property of the schema or an index of an
// array. It stops at the first member the schema does not name, because that
// name was chosen by the caller and is a value like any other.
func declaredPointer(schema *openapi3.Schema, pointer []string) string {
	var out strings.Builder
	for _, part := range pointer {
		if schema == nil {
			break
		}
		if prop := schema.Properties[part]; prop != nil && prop.Value != nil {
			out.WriteString("/" + part)
			schema = prop.Value
			continue
		}
		if _, err := strconv.ParseUint(part, 10, 32); err == nil && schema.Items != nil && schema.Items.Value != nil {
			out.WriteString("/" + part)
			schema = schema.Items.Value
			continue
		}
		out.WriteString("/(a member the contract does not name)")
		break
	}
	return out.String()
}

// bindingProblem names the parameter the generated router could not read.
// The parameter's name comes from the contract; the router's own message
// quotes the value, so it is not passed on.
func bindingProblem(err error) string {
	name := ""
	var (
		format   *server.InvalidParamFormatError
		required *server.RequiredParamError
		header   *server.RequiredHeaderError
		many     *server.TooManyValuesForParamError
		decode   *server.UnmarshalingParamError
		cookie   *server.UnescapedCookieParamError
	)
	switch {
	case errors.As(err, &format):
		name = format.ParamName
	case errors.As(err, &required):
		name = required.ParamName
	case errors.As(err, &header):
		name = header.ParamName
	case errors.As(err, &many):
		name = many.ParamName
	case errors.As(err, &decode):
		name = decode.ParamName
	case errors.As(err, &cookie):
		name = cookie.ParamName
	}
	if name == "" {
		return "a parameter of the request does not match the contract"
	}
	return fmt.Sprintf("the parameter %q does not match the contract", name)
}

// The longest strings an audit entry holds, as the contract bounds them
// (AuditEvent in api/access.tsp). A value from the request is cut to its
// bound; an identifier over its bound is left out, because part of an
// identifier names nothing.
const (
	maxAuditUserAgent  = 256
	maxAuditAddress    = 64
	maxAuditResourceID = 128
)

// audit reports calls that are not a GET or a HEAD, and that their handler
// did not say change nothing (ChangesNothing), to the auditor. The entry is
// made when the status line is written, before the client can see the
// response, so a client that reads the log next finds its own call there. A
// call whose entry could not be made is answered 500.
//
// Nothing is reported for a caller the hub does not know: a call without an
// accepted credential (401), a request that matches no operation, or one
// refused before the credential was looked at leaves no entry, so that
// nobody can write to the audit log, or push events to its readers, without
// a credential. Whether a known caller who is granted nothing leaves entries
// is the auditor's decision. What is reported is bounded: the User-Agent and
// the client's address are cut to maxAuditUserAgent and maxAuditAddress
// bytes, and the object is named from the path only when the call found it
// (a success, a conflict or a failed precondition). The id in the path of a
// call that found nothing is something the caller typed, possibly a secret
// value typed in place of an id, and is not recorded.
func audit(router routers.Router, a Auditor, clientAddress func(*http.Request) string, next http.Handler) http.Handler {
	if a == nil {
		return next
	}
	if clientAddress == nil {
		clientAddress = func(r *http.Request) string {
			if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
				return host
			}
			return r.RemoteAddr
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		rec := &statusRecorder{ResponseWriter: w}
		rec.onHeader = func(status int) error {
			st := stateOf(r)
			if st == nil || !st.credentialAccepted || st.changesNothing || status == http.StatusUnauthorized {
				return nil
			}
			route, params, err := router.FindRoute(r)
			if err != nil {
				return nil
			}
			call := Call{
				OperationID:   contractOperationID(route.Operation.OperationID),
				Status:        status,
				UserAgent:     cut(r.UserAgent(), maxAuditUserAgent),
				SourceAddress: cut(clientAddress(r), maxAuditAddress),
			}
			found := status < 300 || status == http.StatusConflict || status == http.StatusPreconditionFailed
			var id string
			call.ResourceType, id = resourceOf(route.Path, params, w.Header().Get("Location"))
			if found && len(id) <= maxAuditResourceID {
				call.ResourceID = id
			}
			return a.Audit(r.Context(), call)
		}
		next.ServeHTTP(rec, r)
		rec.WriteHeader(http.StatusOK) // a handler that wrote nothing answered 200
	})
}

// refuseUnknownQuery answers 400 to a request whose query string names a
// parameter its operation does not declare, or cannot be read: a misspelt or
// guessed parameter ("limit" for pageSize) is never ignored in silence. The
// answer names what the operation takes, never what the caller wrote. It
// runs behind the contract's validator, so a caller without a credential
// gets the one 401 first, as for every other refusal; a caller with one
// leaves an audit entry for a refused change. A request that matches no
// operation does not get here.
func refuseUnknownQuery(router routers.Router, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := r.URL.RawQuery
		if st := stateOf(r); st != nil {
			raw = st.rawQuery
		}
		if raw == "" {
			next.ServeHTTP(w, r)
			return
		}
		route, _, err := router.FindRoute(r)
		if err != nil {
			next.ServeHTTP(w, r)
			return
		}
		values, err := url.ParseQuery(raw)
		if err != nil {
			WriteProblem(w, http.StatusBadRequest, "the query string cannot be read")
			return
		}
		declared := queryParameters(route)
		for name := range values {
			if !slices.Contains(declared, name) {
				WriteProblem(w, http.StatusBadRequest, unknownQueryProblem(declared))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// queryParameters returns the names of the query parameters the contract
// declares for the route's operation and its path, sorted.
func queryParameters(route *routers.Route) []string {
	var out []string
	for _, params := range []openapi3.Parameters{route.PathItem.Parameters, route.Operation.Parameters} {
		for _, p := range params {
			if p != nil && p.Value != nil && p.Value.In == openapi3.ParameterInQuery && !slices.Contains(out, p.Value.Name) {
				out = append(out, p.Value.Name)
			}
		}
	}
	slices.Sort(out)
	return out
}

func unknownQueryProblem(declared []string) string {
	if len(declared) == 0 {
		return "this operation takes no query parameters"
	}
	return "a query parameter this operation does not take; it takes " + strings.Join(declared, ", ")
}

// cut returns s as valid UTF-8 of at most max bytes, cut between characters.
func cut(s string, max int) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}

// allowedMethods returns the methods the contract has for the path of r.
func allowedMethods(router routers.Router, r *http.Request) []string {
	var out []string
	for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		probe := r.Clone(r.Context())
		probe.Method = m
		if _, _, err := router.FindRoute(probe); err == nil {
			out = append(out, m)
		}
	}
	return out
}

// contractOperationID turns an operationId of the embedded document back into
// the contract's. The generator embeds the document with each operationId
// renamed to its Go name, which only upper-cases the first letter of our
// lower camel case ids ("createCluster" becomes "CreateCluster").
func contractOperationID(id string) string {
	if id == "" {
		return id
	}
	return strings.ToLower(id[:1]) + id[1:]
}

// resourceOf names the object a call was about: the one in the Location
// header when the call created something, else the last parameter of the
// path, else the collection the path ends with.
func resourceOf(template string, params map[string]string, location string) (typ, id string) {
	tparts := strings.Split(strings.Trim(template, "/"), "/")
	if location != "" {
		if u, err := url.Parse(location); err == nil {
			parts := strings.Split(strings.Trim(u.Path, "/"), "/")
			// A Location that ends in the template's own last word names
			// a resource that is one per parent (a cluster's intent): the
			// object is the parent, as for its other calls.
			if len(parts) >= 2 && parts[len(parts)-1] != tparts[len(tparts)-1] {
				return parts[len(parts)-2], parts[len(parts)-1]
			}
		}
	}
	parts := tparts
	for i := len(parts) - 1; i >= 1; i-- {
		if p := parts[i]; strings.HasPrefix(p, "{") && strings.HasSuffix(p, "}") {
			return parts[i-1], params[strings.Trim(p, "{}")]
		}
	}
	return parts[len(parts)-1], ""
}

// auditFailedDetail is what a caller is told when their call could not be
// recorded. The call was handled before the entry was written, so it may
// have taken effect; the caller reads the object to find out.
const auditFailedDetail = "the call could not be recorded in the audit log; it may have taken effect"

// statusRecorder calls onHeader once, with the status, just before the status
// line is written. When onHeader fails, the caller gets 500 and nothing of
// what the handler answered: neither its headers nor its body. It passes
// flushes through, so that the event stream is not held back.
type statusRecorder struct {
	http.ResponseWriter
	onHeader func(status int) error
	wrote    bool
	// replaced: the answer of the handler was replaced by a 500.
	replaced bool
}

func (r *statusRecorder) WriteHeader(status int) {
	if r.wrote {
		return
	}
	r.wrote = true
	if err := r.onHeader(status); err != nil {
		r.replaced = true
		h := r.ResponseWriter.Header()
		for k := range h {
			delete(h, k)
		}
		WriteProblem(r.ResponseWriter, http.StatusInternalServerError, auditFailedDetail)
		return
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	r.WriteHeader(http.StatusOK)
	if r.replaced {
		return len(b), nil
	}
	return r.ResponseWriter.Write(b)
}

func (r *statusRecorder) Flush() {
	r.WriteHeader(http.StatusOK)
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// Problem returns RFC 9457 problem details for a status.
func Problem(status int, detail string) server.Problem {
	p := server.Problem{Status: int32(status), Title: http.StatusText(status)}
	if detail != "" {
		p.Detail = &detail
	}
	return p
}

// WriteProblem answers with problem details.
func WriteProblem(w http.ResponseWriter, status int, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(Problem(status, detail))
}
