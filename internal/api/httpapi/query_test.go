package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3filter"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/memory"
)

func problemDetail(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var p struct{ Detail string }
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	return p.Detail
}

// TestAnUnknownQueryParameterIsRefused: a query parameter the operation does
// not declare is 400 naming what it takes, never what was sent; the ones it
// declares pass; a caller without a credential gets the one 401 first. Every
// operation of the contract is tried in the conformance suite
// (TestNoCredentialNoAccess).
func TestAnUnknownQueryParameterIsRefused(t *testing.T) {
	var refuse bool
	h, err := httpapi.NewHandler(memory.New(time.Second), httpapi.Options{
		Authenticate: func(context.Context, *openapi3filter.AuthenticationInput) error {
			if refuse {
				return errors.New("refused")
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	get := func(target string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		return rec
	}
	for _, q := range []string{"limit=2", "bogus=1", "PageSize=2", "pageSize=2&bogus=1"} {
		rec := get("/api/v1alpha1/clusters?" + q)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", q, rec.Code)
			continue
		}
		d := problemDetail(t, rec)
		if !strings.HasPrefix(d, "a query parameter this operation does not take; it takes ") || !strings.Contains(d, "pageSize") {
			t.Errorf("%s: %q", q, d)
		}
		for _, sent := range []string{"limit", "bogus", "PageSize"} {
			if strings.Contains(d, sent) {
				t.Errorf("%s: the answer repeats what was sent: %q", q, d)
			}
		}
	}
	if rec := get("/api/v1alpha1/clusters?pageSize=2&sort=-name&q=a"); rec.Code != http.StatusOK {
		t.Errorf("declared parameters: %d %s", rec.Code, rec.Body)
	}
	if rec := get("/api/v1alpha1/me?bogus=1"); rec.Code != http.StatusBadRequest || problemDetail(t, rec) != "this operation takes no query parameters" {
		t.Errorf("an operation without parameters: %d %s", rec.Code, rec.Body)
	}
	if rec := get("/api/v1alpha1/clusters?pageSize=%zz"); rec.Code != http.StatusBadRequest {
		t.Errorf("an unreadable query: %d", rec.Code)
	}
	if rec := get("/api/v1alpha1/no-such-thing?bogus=1"); rec.Code != http.StatusNotFound {
		t.Errorf("no such path: %d", rec.Code)
	}
	refuse = true
	if rec := get("/api/v1alpha1/clusters?bogus=1"); rec.Code != http.StatusUnauthorized {
		t.Errorf("without a credential: %d, want the 401 first", rec.Code)
	}
}
