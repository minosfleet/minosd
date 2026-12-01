package auth_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/auth"
)

// TestARemovedRoleBindingEndsAccessAtOnce: the role bindings are read at
// every request, so removing one in the hub takes the access of open
// sessions at their next request, without a new sign-in.
func TestARemovedRoleBindingEndsAccessAtOnce(t *testing.T) {
	s := newStand(t)
	s.idp.set(func(p *idp) { p.subject = bootstrap })
	admin := s.signIn()
	s.idp.set(func(p *idp) { p.subject, p.extra = "alice", map[string]any{"groups": []string{"platform"}} })
	alice := s.signIn()
	if got := s.api_(http.MethodGet, "/api/v1alpha1/clusters", alice.session); got != http.StatusForbidden {
		t.Fatalf("before any role binding: %d", got)
	}

	send := func(method, path, body string, header ...string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(method, s.hub.URL+path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: admin.session.Value})
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		return resp
	}
	for _, subject := range []string{`{"kind":"group","id":"platform"}`, `{"kind":"user","id":"` + s.userOf("alice").ID + `"}`} {
		created := send(http.MethodPost, "/api/v1alpha1/role-bindings", `{"subject":`+subject+`,"role":"viewer","scope":"fleet","clusterIds":[]}`)
		var b bytes.Buffer
		_, _ = b.ReadFrom(created.Body)
		var rb struct{ Id string }
		if created.StatusCode != http.StatusCreated || json.Unmarshal(b.Bytes(), &rb) != nil || rb.Id == "" {
			t.Fatalf("create a role binding for %s: %d %s", subject, created.StatusCode, b.String())
		}
		if got := s.api_(http.MethodGet, "/api/v1alpha1/clusters", alice.session); got != http.StatusOK {
			t.Fatalf("with a role binding for %s: %d", subject, got)
		}
		if resp := send(http.MethodDelete, "/api/v1alpha1/role-bindings/"+rb.Id, "", "If-Match", created.Header.Get("ETag")); resp.StatusCode != http.StatusNoContent {
			t.Fatalf("delete the role binding: %d", resp.StatusCode)
		}
		if got := s.api_(http.MethodGet, "/api/v1alpha1/clusters", alice.session); got != http.StatusForbidden {
			t.Errorf("the open session after its role binding for %s was removed: %d, want 403", subject, got)
		}
	}
}
