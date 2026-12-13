package httpapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3filter"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/memory"
)

// recording is an auditor that keeps the calls it was told of.
type recording struct{ calls []httpapi.Call }

func (r *recording) Audit(_ context.Context, c httpapi.Call) error {
	r.calls = append(r.calls, c)
	return nil
}

// TestTheAuditNamesTheClientItIsGiven: the source of an audited call is what
// Options.ClientAddress says; without it, the address that connected.
func TestTheAuditNamesTheClientItIsGiven(t *testing.T) {
	for _, c := range []struct {
		name   string
		client func(*http.Request) string
		want   string
	}{
		{"the address that connected", nil, "127.0.0.1"},
		{"the address the hub read", func(*http.Request) string { return "198.51.100.7" }, "198.51.100.7"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := &recording{}
			h, err := httpapi.NewHandler(memory.New(time.Second), httpapi.Options{
				Authenticate:  func(context.Context, *openapi3filter.AuthenticationInput) error { return nil },
				Auditor:       a,
				ClientAddress: c.client,
			})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/v1alpha1/clusters", strings.NewReader(`{"name":"a"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Forwarded-For", "192.0.2.66")
			req.RemoteAddr = "127.0.0.1:40000"
			h.ServeHTTP(httptest.NewRecorder(), req)
			if len(a.calls) != 1 || a.calls[0].SourceAddress != c.want {
				t.Fatalf("%+v", a.calls)
			}
		})
	}
}
