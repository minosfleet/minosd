package httpapi_test

import (
	"context"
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

// TestARequestWithANULIsRefused: a NUL in the path, the query or any string
// or key of a JSON body is answered 400 before the request reaches the
// handler or the audit log; the text \\u0000 (an escaped backslash, then
// "u0000") is no NUL and passes.
func TestARequestWithANULIsRefused(t *testing.T) {
	auditor := &counting{}
	h, err := httpapi.NewHandler(memory.New(time.Second), httpapi.Options{
		Authenticate: func(context.Context, *openapi3filter.AuthenticationInput) error { return nil },
		Auditor:      auditor,
	})
	if err != nil {
		t.Fatal(err)
	}
	send := func(method, target, body string) (int, string) {
		t.Helper()
		var r io.Reader
		if body != "" {
			r = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, target, r)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		b, _ := io.ReadAll(rec.Body)
		return rec.Code, string(b)
	}
	for what, c := range map[string]struct{ method, target, body string }{
		"in a string of the body":        {http.MethodPost, "/api/v1alpha1/clusters", `{"name":"a\u0000b"}`},
		"in free text of the body":       {http.MethodPost, "/api/v1alpha1/clusters", `{"name":"ok","description":"a\u0000b"}`},
		"in a nested string of the body": {http.MethodPost, "/api/v1alpha1/clusters", `{"name":"ok","labels":{"k":"v\u0000"}}`},
		"in a key of the body":           {http.MethodPost, "/api/v1alpha1/clusters", `{"name":"ok","labels":{"k\u0000":"v"}}`},
		"in the path":                    {http.MethodGet, "/api/v1alpha1/clusters/a%00b", ""},
		"in the query":                   {http.MethodGet, "/api/v1alpha1/clusters?name=a%00b", ""},
	} {
		code, body := send(c.method, c.target, c.body)
		if code != http.StatusBadRequest || !strings.Contains(body, "NUL") {
			t.Errorf("a NUL %s: %d %s", what, code, body)
		}
	}
	if auditor.calls != 0 {
		t.Errorf("refused requests reached the audit log: %d", auditor.calls)
	}

	// An escaped backslash before "u0000" is text, not a NUL: the request
	// goes on to the handler and is audited.
	code, body := send(http.MethodPost, "/api/v1alpha1/clusters", `{"name":"ok","description":"\\u0000"}`)
	if code != http.StatusCreated || auditor.calls != 1 {
		t.Errorf(`a body with the text \\u0000: %d %s, audited %d times`, code, body, auditor.calls)
	}
}

// TestTextThatIsNotUTF8IsRefused: PostgreSQL refuses such text wherever a
// query compares or stores it, and the caller would be told of a failure of
// the hub.
func TestTextThatIsNotUTF8IsRefused(t *testing.T) {
	h, err := httpapi.NewHandler(memory.New(time.Second), httpapi.Options{
		Authenticate: func(context.Context, *openapi3filter.AuthenticationInput) error { return nil },
		Auditor:      &counting{},
	})
	if err != nil {
		t.Fatal(err)
	}
	for what, c := range map[string]struct {
		method, target, key string
		want                int
	}{
		"in the path":               {http.MethodGet, "/api/v1alpha1/clusters/a%ffb", "", http.StatusBadRequest},
		"in the query":              {http.MethodGet, "/api/v1alpha1/clusters?name=a%ffb", "", http.StatusBadRequest},
		"in the Idempotency-Key":    {http.MethodPost, "/api/v1alpha1/clusters", "\u00e9\xff", http.StatusBadRequest},
		"a UTF-8 name and key pass": {http.MethodPost, "/api/v1alpha1/clusters", "\u00e9", http.StatusCreated},
		"a UTF-8 query passes":      {http.MethodGet, "/api/v1alpha1/clusters?name=%C3%A9", "", http.StatusOK},
	} {
		var body io.Reader
		if c.method == http.MethodPost {
			body = strings.NewReader(`{"name":"ok"}`)
		}
		req := httptest.NewRequest(c.method, c.target, body)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if c.key != "" {
			req.Header.Set("Idempotency-Key", c.key)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.want || c.want == http.StatusBadRequest && !strings.Contains(rec.Body.String(), "not UTF-8 text") {
			t.Errorf("%s: %d %s, want %d", what, rec.Code, rec.Body, c.want)
		}
	}
}
