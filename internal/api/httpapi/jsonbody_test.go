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

// TestABodyIsKeptAsSentOrRefused: a body whose text the hub would change
// (a byte that is not UTF-8, half a surrogate pair) or read in part
// (something after the JSON value) is answered 400, on an operation with a
// body and on one without, before the handler and the audit log, and the
// answer repeats nothing of it. White space around the value is no part of
// it, and a character of any plane passes, written or escaped.
func TestABodyIsKeptAsSentOrRefused(t *testing.T) {
	auditor := &counting{}
	h, err := httpapi.NewHandler(memory.New(time.Second), httpapi.Options{
		Authenticate: func(context.Context, *openapi3filter.AuthenticationInput) error { return nil },
		Auditor:      auditor,
	})
	if err != nil {
		t.Fatal(err)
	}
	send := func(method, path, body string) (int, string) {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1alpha1"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		b, _ := io.ReadAll(rec.Body)
		return rec.Code, string(b)
	}
	for what, c := range map[string]struct{ body, says string }{
		"a byte that is not UTF-8 in a value":  {"{\"name\":\"ok\",\"description\":\"hush \xe9\"}", "not UTF-8"},
		"a byte that is not UTF-8 in a key":    {"{\"name\":\"ok\",\"labels\":{\"hush\xe9\":\"v\"}}", "not UTF-8"},
		"the first half of a pair":             {`{"name":"ok","description":"hush \ud83d"}`, "half of a character"},
		"the first half and another escape":    {`{"name":"ok","description":"hush \ud83d\u0041"}`, "half of a character"},
		"the second half of a pair":            {`{"name":"ok","description":"hush \ude00"}`, "half of a character"},
		"two halves in the wrong order":        {`{"name":"ok","description":"hush \ude00\ud83d"}`, "half of a character"},
		"a second object":                      {`{"name":"ok"}{"name":"hush"}`, "after its JSON value"},
		"a second object after a line break":   {"{\"name\":\"ok\"}\n{\"name\":\"hush\"}\n", "after its JSON value"},
		"a brace too many":                     {`{"name":"ok"}}`, "after its JSON value"},
		"a word":                               {`{"name":"ok"} hush`, "after its JSON value"},
		"a white space character JSON has not": {"{\"name\":\"ok\"}\u00a0", "after its JSON value"},
	} {
		for op, at := range map[string][2]string{"with a body": {http.MethodPost, "/clusters"}, "without one": {http.MethodPost, "/clusters/cl-none/refresh"}} {
			code, body := send(at[0], at[1], c.body)
			if code != http.StatusBadRequest || !strings.Contains(body, c.says) || strings.Contains(body, "hush") {
				t.Errorf("%s, to an operation %s: %d %s", what, op, code, body)
			}
		}
	}
	if auditor.calls != 0 {
		t.Errorf("refused requests reached the audit log: %d", auditor.calls)
	}

	for body, want := range map[string]string{
		" \t\r\n{\"name\":\"spaced\"}\r\n\t ":                           `"name":"spaced"`,
		"{\"name\":\"plain\",\"description\":\"caf\u00e9 \U0001F600\"}": "caf\u00e9 \U0001F600",
		`{"name":"escaped","description":"\ud83d\ude00"}`:               "\U0001F600",
		`{"name":"backslash","description":"\\ud83d"}`:                  `\\ud83d`,
	} {
		if code, got := send(http.MethodPost, "/clusters", body); code != http.StatusCreated || !strings.Contains(got, want) {
			t.Errorf("%q: %d %s, want 201 and %q", body, code, got, want)
		}
	}
	// What is no JSON at all is still the validator's to name.
	if code, got := send(http.MethodPost, "/clusters", `{"name":`); code != http.StatusBadRequest || !strings.Contains(got, "does not match the contract") {
		t.Errorf("half an object: %d %s", code, got)
	}
}
