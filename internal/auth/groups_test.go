package auth_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/store"
)

// me reads GET /me with a session cookie.
func (s *stand) me(session *http.Cookie) client.Caller {
	s.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, s.hub.URL+"/api/v1alpha1/me", nil)
	req.AddCookie(&http.Cookie{Name: session.Name, Value: session.Value})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	var b bytes.Buffer
	_, _ = b.ReadFrom(resp.Body)
	var out client.Caller
	if resp.StatusCode != http.StatusOK || json.Unmarshal(b.Bytes(), &out) != nil || out.Person == nil {
		s.t.Fatalf("GET /me: %d", resp.StatusCode)
	}
	return out
}

// TestGroupsClaimStates: what the provider put in the groups claim is
// recorded at sign-in, told by GET /me and, unless the claim was plainly
// present, said in one line of the log that names no group and holds no
// token. Only a present claim gives groups; a distributed one is never
// fetched.
func TestGroupsClaimStates(t *testing.T) {
	// The endpoint a distributed claim points at; the hub must not call it.
	var fetched atomic.Int32
	elsewhere := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetched.Add(1)
		http.Error(w, "not here", http.StatusNotFound)
	}))
	t.Cleanup(elsewhere.Close)

	const hidden = "hidden-group-name-5e1d"
	long := strings.Repeat("g", 256)
	many := make([]any, 0, 205)
	for i := range 205 {
		many = append(many, "many-"+string(rune('a'+i%26))+strings.Repeat("x", i/26))
	}
	distributed := map[string]any{
		"_claim_names":   map[string]any{"groups": "src1"},
		"_claim_sources": map[string]any{"src1": map[string]any{"endpoint": elsewhere.URL + "/groups", "access_token": "not-a-real-token"}},
	}

	for _, c := range []struct {
		name    string
		extra   map[string]any
		state   client.GroupsClaimState
		kept    []string
		leftOut int32
		logged  string // a part of the log line; empty when nothing is logged
	}{
		{"a list of strings", map[string]any{"groups": []string{"ops", "dev"}}, client.Present, []string{"dev", "ops"}, 0, ""},
		{"one string", map[string]any{"groups": "ops"}, client.Present, []string{"ops"}, 0, ""},
		{"an empty list", map[string]any{"groups": []string{}}, client.Present, []string{}, 0, ""},
		{"values left out", map[string]any{"groups": []any{"ops", 7, "", long, map[string]any{"name": hidden}}}, client.Present, []string{"ops"}, 4,
			`"state":"present","kept":1,"leftOut":4`},
		{"past the limit of 200", map[string]any{"groups": many}, client.Present, nil, 5, `"kept":200,"leftOut":5`},
		{"no claim", nil, client.Absent, []string{}, 0, `"state":"absent","kept":0,"leftOut":0`},
		{"a null claim", map[string]any{"groups": nil}, client.Absent, []string{}, 0, `"state":"absent"`},
		{"a distributed claim", distributed, client.Distributed, []string{}, 0, `"state":"distributed"`},
		{"a distributed claim with a value in the token too", func() map[string]any {
			m := map[string]any{"groups": []string{hidden}}
			for k, v := range distributed {
				m[k] = v
			}
			return m
		}(), client.Distributed, []string{}, 0, `"state":"distributed"`},
		{"a distributed claim of another name", func() map[string]any {
			return map[string]any{"groups": []string{"ops"}, "_claim_names": map[string]any{"roles": "src1"},
				"_claim_sources": distributed["_claim_sources"]}
		}(), client.Present, []string{"ops"}, 0, ""},
		{"an object", map[string]any{"groups": map[string]any{"name": hidden}}, client.Malformed, []string{}, 0, `"state":"malformed"`},
		{"a number", map[string]any{"groups": 7}, client.Malformed, []string{}, 0, `"state":"malformed"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newStand(t)
			s.idp.set(func(p *idp) { p.extra = c.extra })
			f := s.signIn()

			got := s.me(f.session).Person
			if got.GroupsClaim == nil || *got.GroupsClaim != c.state || got.GroupsLeftOut == nil || *got.GroupsLeftOut != c.leftOut {
				t.Errorf("GET /me: groupsClaim %v, groupsLeftOut %v; want %s, %d", deref(got.GroupsClaim), deref(got.GroupsLeftOut), c.state, c.leftOut)
			}
			if c.kept != nil && !slices.Equal(got.Groups, c.kept) {
				t.Errorf("GET /me: groups %q, want %q", got.Groups, c.kept)
			}
			if c.kept == nil && len(got.Groups) != 200 {
				t.Errorf("GET /me: %d groups, want 200", len(got.Groups))
			}
			u := s.userOf("alice")
			if u.GroupsClaim.String != string(c.state) || u.GroupsDropped != int64(c.leftOut) {
				t.Errorf("stored: %v, %d", u.GroupsClaim, u.GroupsDropped)
			}

			var line string
			for _, l := range strings.Split(s.logs.String(), "\n") {
				if strings.Contains(l, "the groups claim gave") {
					if line != "" {
						t.Errorf("more than one line about the groups claim")
					}
					line = l
				}
			}
			switch {
			case c.logged == "" && line != "":
				t.Errorf("a plainly present claim is logged: %s", line)
			case c.logged != "" && !strings.Contains(line, c.logged):
				t.Errorf("the log line %q does not say %s", line, c.logged)
			case c.logged != "" && (!strings.Contains(line, `"level":"INFO"`) || !strings.Contains(line, `"claim":"groups"`)):
				t.Errorf("the log line is not at info or does not name the claim: %s", line)
			}
			s.idp.mu.Lock()
			secrets := append([]string{hidden, "not-a-real-token"}, s.idp.issued...)
			s.idp.mu.Unlock()
			for _, secret := range secrets {
				if strings.Contains(s.logs.String(), secret) {
					t.Errorf("the log holds %q", redacted(secret))
				}
			}
			if strings.Contains(line, `"ops"`) || strings.Contains(line, `"dev"`) {
				t.Errorf("the log line names a group: %s", line)
			}
		})
	}
	if n := fetched.Load(); n != 0 {
		t.Errorf("the endpoint of a distributed claim was called %d times", n)
	}
}

// TestGroupsClaimStateLasts: the state belongs to the last sign-in: a later
// sign-in replaces it, and it is kept when the groups stop counting.
func TestGroupsClaimStateLasts(t *testing.T) {
	s := newStand(t)
	s.idp.set(func(p *idp) { p.extra = nil })
	if got := s.me(s.signIn().session).Person; deref(got.GroupsClaim) != client.Absent {
		t.Fatalf("first sign-in: %v", deref(got.GroupsClaim))
	}
	s.idp.set(func(p *idp) { p.extra = map[string]any{"groups": []string{"ops"}} })
	f := s.signIn()
	if got := s.me(f.session).Person; deref(got.GroupsClaim) != client.Present || !slices.Equal(got.Groups, []string{"ops"}) {
		t.Errorf("second sign-in: %v, %q", deref(got.GroupsClaim), got.Groups)
	}
	// The groups of that sign-in stop counting; the state stays.
	ctx := context.Background()
	u := s.userOf("alice")
	if err := s.store.Write(ctx, func(q store.Queries) error {
		u.LastSignInAt.Int64 -= int64(2 * 3600 * 1_000_000)
		u.GroupsReadAt = u.LastSignInAt
		_, err := q.UpdateUserSignIn(ctx, u)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := s.me(f.session).Person; deref(got.GroupsClaim) != client.Present || len(got.Groups) != 0 {
		t.Errorf("groups that no longer count: %v, %q", deref(got.GroupsClaim), got.Groups)
	}
}

// TestGroupsTakenAwayAtTheNextSignIn: groups that a present claim gave are
// gone after a sign-in whose claim is distributed or absent, and so is the
// access a binding to one of them granted: the earlier sign-in's groups are
// not kept for want of new ones.
func TestGroupsTakenAwayAtTheNextSignIn(t *testing.T) {
	for _, c := range []struct {
		name  string
		extra map[string]any
		state client.GroupsClaimState
	}{
		{"distributed", map[string]any{
			"_claim_names":   map[string]any{"groups": "src1"},
			"_claim_sources": map[string]any{"src1": map[string]any{"endpoint": "https://graph.example.test/groups"}},
		}, client.Distributed},
		{"absent", nil, client.Absent},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			s := newStand(t)
			if err := s.store.Write(ctx, func(q store.Queries) error {
				return q.InsertRoleBinding(ctx, store.RoleBinding{ID: "rb-ops", SubjectKind: "group", SubjectID: "ops", Role: "viewer", Scope: "fleet", ClusterIds: "[]", Etag: "1"})
			}); err != nil {
				t.Fatal(err)
			}
			s.idp.set(func(p *idp) { p.extra = map[string]any{"groups": []string{"ops"}} })
			first := s.signIn()
			if got := s.me(first.session).Person; !slices.Equal(got.Groups, []string{"ops"}) {
				t.Fatalf("first sign-in: groups %q", got.Groups)
			}
			if got := s.api_(http.MethodGet, "/api/v1alpha1/clusters", first.session); got != http.StatusOK {
				t.Fatalf("a member of ops with a binding to ops: %d", got)
			}

			s.idp.set(func(p *idp) { p.extra = c.extra })
			next := s.signIn()
			if got := s.me(next.session).Person; len(got.Groups) != 0 || deref(got.GroupsClaim) != c.state {
				t.Errorf("after a sign-in with the claim %s: groups %q, state %v", c.state, got.Groups, deref(got.GroupsClaim))
			}
			for name, cookie := range map[string]*http.Cookie{"the new session": next.session, "the session from before": first.session} {
				if got := s.api_(http.MethodGet, "/api/v1alpha1/clusters", cookie); got != http.StatusForbidden {
					t.Errorf("%s, after a sign-in with the claim %s: %d, want 403", name, c.state, got)
				}
			}
		})
	}
}

func deref[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}
