package httpapi_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3filter"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/memory"
)

// failing is an auditor that cannot write.
type failing struct{ calls int }

func (f *failing) Audit(context.Context, httpapi.Call) error {
	f.calls++
	return errors.New("the audit log cannot be written")
}

// TestACallThatCannotBeAuditedIsAnError: when the entry of a call cannot be
// written, the caller is not told the call succeeded, and gets nothing of
// what the handler answered.
func TestACallThatCannotBeAuditedIsAnError(t *testing.T) {
	auditor := &failing{}
	h, err := httpapi.NewHandler(memory.New(time.Second), httpapi.Options{
		Authenticate: func(context.Context, *openapi3filter.AuthenticationInput) error { return nil },
		Auditor:      auditor,
	})
	if err != nil {
		t.Fatal(err)
	}
	const name = "not-to-be-answered"
	req := httptest.NewRequest(http.MethodPost, "/api/v1alpha1/clusters", strings.NewReader(`{"name":"`+name+`"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	body, _ := io.ReadAll(rec.Body)
	if auditor.calls != 1 {
		t.Fatalf("the auditor was told of %d calls", auditor.calls)
	}
	if rec.Code != http.StatusInternalServerError || rec.Header().Get("Content-Type") != "application/problem+json" {
		t.Errorf("a call that could not be audited is answered %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	if strings.Contains(string(body), name) || !strings.Contains(string(body), "audit log") {
		t.Errorf("the body is %s", body)
	}
	for _, header := range []string{"Location", "ETag"} {
		if v := rec.Header().Get(header); v != "" {
			t.Errorf("the answer carries the handler's %s: %s", header, v)
		}
	}

	// A read is not audited and is answered as before.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1alpha1/clusters", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("a read: %d", rec.Code)
	}
}

// counting is an auditor that records how many calls it was told of.
type counting struct{ calls int }

func (c *counting) Audit(context.Context, httpapi.Call) error {
	c.calls++
	return nil
}

// TestACredentialThatCouldNotBeCheckedIs503: an authenticator that could not
// decide (ErrUnavailable, wrapped) gets 503 in the problem form, also when
// another scheme refused; a refusal alone stays 401. Neither reaches the
// handler or the audit log, and neither says why.
func TestACredentialThatCouldNotBeCheckedIs503(t *testing.T) {
	refused := errors.New("credential refused: unknown token tk-secret-detail")
	unavailable := fmt.Errorf("auth: %w: database is locked", httpapi.ErrUnavailable)
	for name, c := range map[string]struct {
		bearer, session error
		want            int
	}{
		"the store failed":                      {unavailable, refused, http.StatusServiceUnavailable},
		"the store failed for the other scheme": {refused, unavailable, http.StatusServiceUnavailable},
		"refused":                               {refused, refused, http.StatusUnauthorized},
		"accepted by the other scheme":          {unavailable, nil, http.StatusCreated},
	} {
		t.Run(name, func(t *testing.T) {
			auditor := &counting{}
			h, err := httpapi.NewHandler(memory.New(time.Second), httpapi.Options{
				Authenticate: func(_ context.Context, in *openapi3filter.AuthenticationInput) error {
					if in.SecuritySchemeName == "BearerAuth" {
						return c.bearer
					}
					return c.session
				},
				Auditor: auditor,
			})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/v1alpha1/clusters", strings.NewReader(`{"name":"one"}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			body := rec.Body.String()
			if rec.Code != c.want {
				t.Fatalf("answered %d %s, want %d", rec.Code, body, c.want)
			}
			if c.want == http.StatusCreated {
				return
			}
			if rec.Header().Get("Content-Type") != "application/problem+json" || !strings.Contains(body, fmt.Sprintf(`"status":%d`, c.want)) {
				t.Errorf("not the problem form: %s %s", rec.Header().Get("Content-Type"), body)
			}
			if strings.Contains(body, "locked") || strings.Contains(body, "tk-secret-detail") {
				t.Errorf("the answer says why: %s", body)
			}
			if auditor.calls != 0 {
				t.Errorf("the audit log was told of %d calls by a caller the hub does not know", auditor.calls)
			}
		})
	}
}

// TestACheckCutShortByTheClientIsNot503: when the request's own context has
// ended while its credential could not be checked, the answer is 499, not
// the hub's 503, and nothing is let through.
func TestACheckCutShortByTheClientIsNot503(t *testing.T) {
	h, err := httpapi.NewHandler(memory.New(time.Second), httpapi.Options{
		Authenticate: func(context.Context, *openapi3filter.AuthenticationInput) error {
			return fmt.Errorf("auth: %w", httpapi.ErrUnavailable)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodPost, "/api/v1alpha1/clusters", strings.NewReader(`{"name":"one"}`)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != httpapi.StatusClientClosedRequest {
		t.Errorf("answered %d %s, want %d", rec.Code, rec.Body.String(), httpapi.StatusClientClosedRequest)
	}
}
