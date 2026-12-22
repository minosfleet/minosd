package conformance_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

// TestACursorIsOfItsListOnly: a cursor given to another list is answered
// 400, also where the two lists have the same sort and filters: taken, it
// would leave rows out of a list that says it is whole. A cursor of a hub
// from before the list was in it is a 400 too, in its own list as in
// another: a client that held one over the upgrade starts the list again. So
// is one whose key or id holds a NUL, which PostgreSQL text cannot.
func TestACursorIsOfItsListOnly(t *testing.T) {
	eachBackend(t, func(t *testing.T, kind string) {
		h := newHarnessOf(t, kind)
		cl := attach(t, h, "cursors")
		for i := range 3 {
			createCluster(t, h, fmt.Sprintf("cursors-%d", i))
			createUser(t, h, fmt.Sprintf("cursors-%d", i))
			bind(t, h, client.SubjectKindGroup, fmt.Sprintf("cursors-%d", i), client.Viewer)
			r, err := h.c.CreateJoinTokenWithResponse(t.Context(), cl.Id, nil, client.JoinTokenCreate{ExpiresAt: later(time.Hour)})
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, "join token", r.StatusCode(), http.StatusCreated, r.Body)
		}
		lists := []string{"/clusters", "/users", "/role-bindings", "/clusters/" + cl.Id + "/join-tokens"}
		read := func(list, query string) (int, []string, string) {
			t.Helper()
			sort := "createdAt"
			if list == "/audit-events" {
				sort = "time"
			}
			resp, err := h.raw.Get(h.base + "/api/v1alpha1" + list + "?sort=" + sort + query)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			b, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			var page struct {
				Items      []struct{ ID string }
				NextCursor string
			}
			if err := json.Unmarshal(b, &page); err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, i := range page.Items {
				ids = append(ids, i.ID)
			}
			return resp.StatusCode, ids, page.NextCursor
		}
		with := func(cur, k, v string) string {
			t.Helper()
			raw, err := base64.RawURLEncoding.DecodeString(cur)
			var c map[string]string
			if err != nil || json.Unmarshal(raw, &c) != nil {
				t.Fatalf("a cursor that does not read: %q", cur)
			}
			c[k] = v
			b, _ := json.Marshal(c)
			return base64.RawURLEncoding.EncodeToString(b)
		}
		// The log's cursor goes to the database as it is.
		_, _, cur := read("/audit-events", "&pageSize=2")
		if st, _, _ := read("/audit-events", "&cursor="+with(cur, "i", "a\x00")); st != http.StatusBadRequest {
			t.Errorf("a cursor of /audit-events with a NUL in i: %d, want 400", st)
		}
		for _, from := range lists {
			_, _, cur := read(from, "&pageSize=2")
			if cur == "" {
				t.Fatalf("%s has no second page", from)
			}
			_, all, _ := read(from, "")
			for _, to := range lists {
				st, ids, _ := read(to, "&cursor="+cur)
				switch {
				case to == from && (st != http.StatusOK || fmt.Sprint(ids) != fmt.Sprint(all[2:])):
					t.Errorf("%s goes on at %v (%d), want %v", from, ids, st, all[2:])
				case to != from && st != http.StatusBadRequest:
					t.Errorf("the cursor of %s in %s: %d with %d items, want 400", from, to, st, len(ids))
				}
			}

			// The signature of an earlier hub: the sort and the filters, and
			// the cluster of the path.
			parents := "null"
			if strings.HasSuffix(from, "/join-tokens") {
				parents = `["` + cl.Id + `"]`
			}
			old := sha256.Sum256([]byte("{\"sort\":\"createdAt\"}\x00" + parents + "\x00"))
			for _, to := range lists {
				if st, ids, _ := read(to, "&cursor="+with(cur, "s", hex.EncodeToString(old[:])[:16])); st != http.StatusBadRequest {
					t.Errorf("an earlier hub's cursor of %s in %s: %d with %d items, want 400", from, to, st, len(ids))
				}
			}
			for k, v := range map[string]string{"k": "2026-12-01T00:00:00.000000000Z\x00", "i": "a\x00"} {
				if st, _, _ := read(from, "&cursor="+with(cur, k, v)); st != http.StatusBadRequest {
					t.Errorf("a cursor of %s with a NUL in %s: %d, want 400", from, k, st)
				}
			}
		}
	})
}
