package conformance_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/store"
)

// lockedBuffer is a log destination that tests read while the hub writes.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

const (
	intentV1 = "# the owner's intent\nmachine:\n  sysctls:\n    net.ipv4.ip_forward: \"1\"\n  certSANs: [a.example]\n"
	intentV2 = "machine:\n  sysctls:\n    net.ipv4.ip_forward: \"0\"\n"
)

func testIntent(t *testing.T, h *harness) {
	ctx := context.Background()
	cl := attach(t, h, "intended")
	booted := time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)
	if err := h.srv.Observe(cl.Id, observation(cl.Id, booted)); err != nil {
		t.Fatal(err)
	}

	t.Run("a cluster without an intent", func(t *testing.T) {
		got, err := h.c.GetClusterIntentWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read", got.StatusCode(), http.StatusNotFound, got.Body)
		paths, err := h.c.ListIntentPathsWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "paths", paths.StatusCode(), http.StatusOK, paths.Body)
		if len(paths.JSON200.Items) != 0 {
			t.Errorf("paths of no intent: %s", paths.Body)
		}
	})

	var created client.ClusterIntent
	t.Run("created then read gives back the text exactly", func(t *testing.T) {
		resp, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, &client.CreateClusterIntentParams{IdempotencyKey: ptr("intent-1")}, client.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr(intentV1)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create", resp.StatusCode(), http.StatusCreated, resp.Body)
		created = *resp.JSON201
		if created.Patches == nil || *created.Patches != intentV1 || created.Version != 1 || created.ClusterId != cl.Id ||
			created.Digest == nil || *created.Digest != "sha256:"+sha256Hex(intentV1) {
			t.Errorf("created: %s", resp.Body)
		}
		if got := resp.HTTPResponse.Header.Get("Location"); got != "/api/v1alpha1/clusters/"+cl.Id+"/intent" {
			t.Errorf("Location = %q", got)
		}
		read, err := h.c.GetClusterIntentWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read", read.StatusCode(), http.StatusOK, read.Body)
		// The warnings of an apply are computed at each read from the
		// machines the hub knows (read only): the rest is what was sent.
		got, _ := asJSON(t, read.Body).(map[string]any)
		delete(got, "applyWarnings")
		wantSame(t, "read after create", got, asJSON(t, resp.Body))

		again, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, &client.CreateClusterIntentParams{IdempotencyKey: ptr("intent-1")}, client.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr(intentV1)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "the same create again", again.StatusCode(), http.StatusCreated, again.Body)
		wantSame(t, "replay", again.Body, asJSON(t, resp.Body))
		other, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, &client.CreateClusterIntentParams{IdempotencyKey: ptr("intent-1")}, client.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr(intentV2)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "the key with another body", other.StatusCode(), http.StatusUnprocessableEntity, other.Body)
		if other.ApplicationproblemJSON422.Refused != nil {
			t.Errorf("an Idempotency-Key refusal lists refused parts: %s", other.Body)
		}
		second, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr(intentV2)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "a second intent", second.StatusCode(), http.StatusConflict, second.Body)
	})

	t.Run("the paths and the reports, before any comparison", func(t *testing.T) {
		paths, err := h.c.ListIntentPathsWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "paths", paths.StatusCode(), http.StatusOK, paths.Body)
		var got []string
		for _, p := range paths.JSON200.Items {
			got = append(got, p.Document+" "+p.Path)
			if p.NotCompared != 3 || p.Matches+p.Differs+p.Absent+p.Invalid != 0 {
				t.Errorf("path %s: %+v, want 3 machines not compared", p.Path, p)
			}
		}
		if want := `v1alpha1 machine.sysctls."net.ipv4.ip_forward"|v1alpha1 machine.certSANs`; strings.Join(got, "|") != want {
			t.Errorf("paths %q, want %q", strings.Join(got, "|"), want)
		}
		reports, err := h.c.ListIntentReportsWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "reports", reports.StatusCode(), http.StatusOK, reports.Body)
		if len(reports.JSON200.Items) != 3 {
			t.Errorf("%d reports, want one per machine: %s", len(reports.JSON200.Items), reports.Body)
		}
		for _, r := range reports.JSON200.Items {
			if r.Comparison != client.None || len(r.Paths) != 0 || r.IntentVersion != nil || r.ClusterId != cl.Id {
				t.Errorf("report %+v", r)
			}
		}
		one, err := h.c.GetMachineIntentReportWithResponse(ctx, memory.MachineID(cl.Id, "uuid-w-1"))
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "a machine's report", one.StatusCode(), http.StatusOK, one.Body)
		if one.JSON200.Hostname != "w-1" || one.JSON200.Comparison != client.None {
			t.Errorf("report: %s", one.Body)
		}
		none, err := h.c.GetMachineIntentReportWithResponse(ctx, "mc-none")
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "no such machine", none.StatusCode(), http.StatusNotFound, none.Body)
	})

	t.Run("replace: the same text keeps the version, another needs the etag", func(t *testing.T) {
		same, err := h.c.ReplaceClusterIntentWithResponse(ctx, cl.Id, &client.ReplaceClusterIntentParams{IfMatch: `"stale"`}, client.ClusterIntentReplace{Patches: ptr(intentV1)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "the same text", same.StatusCode(), http.StatusOK, same.Body)
		if same.JSON200.Version != 1 || same.JSON200.Etag != created.Etag {
			t.Errorf("the same text changed the intent: %s", same.Body)
		}
		stale, err := h.c.ReplaceClusterIntentWithResponse(ctx, cl.Id, &client.ReplaceClusterIntentParams{IfMatch: `"stale"`}, client.ClusterIntentReplace{Patches: ptr(intentV2)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "a stale etag", stale.StatusCode(), http.StatusPreconditionFailed, stale.Body)
		done, err := h.c.ReplaceClusterIntentWithResponse(ctx, cl.Id, &client.ReplaceClusterIntentParams{IfMatch: quoted(created.Etag)}, client.ClusterIntentReplace{Patches: ptr(intentV2)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "replace", done.StatusCode(), http.StatusOK, done.Body)
		if done.JSON200.Version != 2 || done.JSON200.Id != created.Id || done.JSON200.Patches == nil || *done.JSON200.Patches != intentV2 || done.JSON200.Etag == created.Etag ||
			!done.JSON200.CreatedAt.Equal(created.CreatedAt) {
			t.Errorf("replaced: %s", done.Body)
		}
	})

	t.Run("a refused text is not kept and its parts are named", func(t *testing.T) {
		current, err := h.c.GetClusterIntentWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		text := "cluster:\n  secret: c2VjcmV0LXZhbHVl\nmachine:\n  sysctls:\n    kept.one: \"1\"\n"
		resp, err := h.c.ReplaceClusterIntentWithResponse(ctx, cl.Id, &client.ReplaceClusterIntentParams{IfMatch: quoted(current.JSON200.Etag)}, client.ClusterIntentReplace{Patches: ptr(text)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "refused", resp.StatusCode(), http.StatusUnprocessableEntity, resp.Body)
		var got []string
		for _, p := range *resp.ApplicationproblemJSON422.Refused {
			got = append(got, string(p.Reason)+" "+str(p.Path))
		}
		if want := "redactedPath cluster.secret"; strings.Join(got, "|") != want {
			t.Errorf("refused %q, want %q", strings.Join(got, "|"), want)
		}
		if strings.Contains(string(resp.Body), "c2VjcmV0LXZhbHVl") {
			t.Errorf("the refusal repeats the value: %s", resp.Body)
		}
		after, err := h.c.GetClusterIntentWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantSame(t, "after the refusal", after.Body, asJSON(t, current.Body))
	})

	w1 := memory.MachineID(cl.Id, "uuid-w-1")
	coverObserved(t, h, cl.Id)
	t.Run("the reports after a comparison", func(t *testing.T) {
		paths, err := h.c.ListIntentPathsWithResponse(ctx, cl.Id, nil)
		if err != nil || paths.JSON200 == nil || len(paths.JSON200.Items) == 0 {
			t.Fatalf("paths: %v", err)
		}
		// A report names the paths that differ, and no path that matches.
		first := paths.JSON200.Items[0]
		entries := []server.IntentPathResult{{Document: first.Document, Path: first.Path, State: server.IntentDiffers}}
		report := func(es []server.IntentPathResult) server.IntentReport {
			return server.IntentReport{Comparison: server.Current, IntentVersion: ptr(int64(2)), TalosVersion: ptr("v1.14.5"),
				ReportedAt: ptr(time.Now()), Paths: es}
		}
		if err := h.srv.ReportIntent(w1, report(entries)); err != nil {
			t.Fatalf("a report against the current version: %v", err)
		}
		earlier := report(entries)
		earlier.IntentVersion = ptr(int64(1))
		if err := h.srv.ReportIntent(w1, earlier); err == nil {
			t.Error("a report against an earlier version was taken; want the intent changed, nothing kept")
		}
		reports, err := h.c.ListIntentReportsWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range reports.JSON200.Items {
			switch {
			case r.MachineId == w1:
				if r.Comparison != client.Current || r.IntentVersion == nil || *r.IntentVersion != 2 || r.TalosVersion == nil || *r.TalosVersion != "v1.14.5" ||
					r.ReportedAt == nil || len(r.Paths) != len(entries) || r.Paths[0].State != client.IntentDiffers {
					t.Errorf("the compared machine: %+v", r)
				}
			case r.Comparison != client.Current || len(r.Paths) != 0:
				t.Errorf("a machine that holds the version: %+v", r)
			}
		}
		after, err := h.c.ListIntentPathsWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		for i, p := range after.JSON200.Items {
			want := [2]int32{1, 2}
			if i > 0 {
				want = [2]int32{0, 3}
			}
			if p.Differs != want[0] || p.Matches != want[1] || p.NotCompared != 0 {
				t.Errorf("path %s after one comparison: %+v", p.Path, p)
			}
		}
		one, err := h.c.GetMachineIntentReportWithResponse(ctx, w1)
		if err != nil || one.JSON200 == nil || one.JSON200.Comparison != client.Current {
			t.Errorf("the machine's report: %v %s", err, one.Body)
		} // A machine the agent then could not compare shows not compared.
		cp1 := memory.MachineID(cl.Id, "uuid-cp-1")
		if err := h.srv.ReportIntent(cp1, report(entries)); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.ReportIntent(cp1, server.IntentReport{Comparison: server.None, IntentVersion: ptr(int64(2)), ReportedAt: ptr(time.Now())}); err != nil {
			t.Fatalf("a machine not compared: %v", err)
		}
		if r, err := h.c.GetMachineIntentReportWithResponse(ctx, cp1); err != nil || r.JSON200 == nil || r.JSON200.Comparison != client.None {
			t.Errorf("a machine not compared after a report: %v %s", err, r.Body)
		}

		// Replaced, the report is outdated and shows none of its states:
		// the text it was made against is no longer held.
		cur, err := h.c.GetClusterIntentWithResponse(ctx, cl.Id)
		if err != nil || cur.JSON200 == nil {
			t.Fatalf("read: %v", err)
		}
		next, err := h.c.ReplaceClusterIntentWithResponse(ctx, cl.Id, &client.ReplaceClusterIntentParams{IfMatch: `"` + cur.JSON200.Etag + `"`},
			client.ClusterIntentReplace{Patches: ptr(intentV1)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "replace", next.StatusCode(), http.StatusOK, next.Body)
		if r, err := h.c.GetMachineIntentReportWithResponse(ctx, w1); err != nil || r.JSON200 == nil || r.JSON200.Comparison != client.Outdated || len(r.JSON200.Paths) != 0 || r.JSON200.IntentDigest != nil {
			t.Errorf("an outdated report on its own: %v %s", err, r.Body)
		}
		list, err := h.c.ListIntentReportsWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range list.JSON200.Items {
			if len(r.Paths) != 0 || (r.MachineId == w1 && r.Comparison != client.Outdated) {
				t.Errorf("a report after the replace: %+v", r)
			}
		}
	})

	t.Run("a delete bound to a version that is no longer current deletes nothing", func(t *testing.T) {
		before, err := h.c.GetClusterIntentWithResponse(ctx, cl.Id)
		if err != nil || before.JSON200 == nil {
			t.Fatalf("the intent before: %v", err)
		}
		stale := client.IfMatchOptionalHeader(`"not-` + before.JSON200.Etag + `"`)
		del, err := h.c.DeleteClusterIntentWithResponse(ctx, cl.Id, &client.DeleteClusterIntentParams{IfMatch: &stale})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "a delete with a stale tag", del.StatusCode(), http.StatusPreconditionFailed, del.Body)
		after, err := h.c.GetClusterIntentWithResponse(ctx, cl.Id)
		if err != nil || after.JSON200 == nil || after.JSON200.Version != before.JSON200.Version || after.JSON200.Etag != before.JSON200.Etag {
			t.Errorf("the intent after a refused delete: %v %s", err, after.Body)
		}
	})

	t.Run("deleted, and a new intent takes the next version", func(t *testing.T) {
		cur, err := h.c.GetClusterIntentWithResponse(ctx, cl.Id)
		if err != nil || cur.JSON200 == nil {
			t.Fatalf("the intent before its delete: %v", err)
		}
		tag := client.IfMatchOptionalHeader(quoted(cur.JSON200.Etag))
		del, err := h.c.DeleteClusterIntentWithResponse(ctx, cl.Id, &client.DeleteClusterIntentParams{IfMatch: &tag})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "delete", del.StatusCode(), http.StatusNoContent, del.Body)
		again, err := h.c.DeleteClusterIntentWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "delete again", again.StatusCode(), http.StatusNotFound, again.Body)
		read, err := h.c.GetClusterIntentWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read after delete", read.StatusCode(), http.StatusNotFound, read.Body)
		resp, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr(intentV1)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create after delete", resp.StatusCode(), http.StatusCreated, resp.Body)
		if resp.JSON201.Version != 4 || resp.JSON201.Id == created.Id {
			t.Errorf("after a delete the version was given again or the id kept: %s", resp.Body)
		}
	})

	t.Run("a deleted intent takes its reports with it", func(t *testing.T) {
		one, err := h.c.GetMachineIntentReportWithResponse(ctx, w1)
		if err != nil || one.JSON200 == nil {
			t.Fatal(err)
		}
		if one.JSON200.Comparison != client.None || len(one.JSON200.Paths) != 0 {
			t.Errorf("after the intent was deleted and saved again the machine shows %s", one.Body)
		}
	})

	t.Run("every saved version is kept, also past the intent's delete, and read with its text", func(t *testing.T) {
		// Saved so far: 1 intentV1 (create), 2 intentV2, 3 intentV1
		// (replaces), the intent deleted, 4 intentV1 (create again). The
		// same text sent again and the refused text gave no version.
		texts := map[int64]string{1: intentV1, 2: intentV2, 3: intentV1, 4: intentV1}
		list, err := h.c.ListClusterIntentVersionsWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "versions", list.StatusCode(), http.StatusOK, list.Body)
		var got []int64
		for _, v := range list.JSON200.Items {
			got = append(got, v.Version)
			if v.Id != fmt.Sprintf("%s@%d", cl.Id, v.Version) || v.Patches != nil || v.Refused != nil || v.ClusterId != cl.Id || v.Digest == nil || *v.Digest != "sha256:"+sha256Hex(texts[v.Version]) || v.SavedAt.IsZero() {
				t.Errorf("listed version %d: %+v", v.Version, v)
			}
		}
		if !slices.Equal(got, []int64{4, 3, 2, 1}) || list.JSON200.NextCursor != nil {
			t.Errorf("versions %v (next %v), want 4, 3, 2, 1 on one page", got, list.JSON200.NextCursor)
		}
		if strings.Contains(string(list.Body), `"patches":`) {
			t.Errorf("the list carries a text: %s", list.Body)
		}
		current, err := h.c.GetClusterIntentWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		for v, text := range texts {
			one, err := h.c.GetClusterIntentVersionWithResponse(ctx, cl.Id, v)
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, fmt.Sprint("version ", v), one.StatusCode(), http.StatusOK, one.Body)
			if one.JSON200.Id != fmt.Sprintf("%s@%d", cl.Id, v) || one.JSON200.Version != v || one.JSON200.Patches == nil || *one.JSON200.Patches != text || one.JSON200.Digest == nil ||
				*one.JSON200.Digest != "sha256:"+sha256Hex(text) || one.JSON200.Refused != nil {
				t.Errorf("version %d: %s", v, one.Body)
			}
			if v == current.JSON200.Version && (!one.JSON200.SavedAt.Equal(current.JSON200.SavedAt) || one.JSON200.SavedBy.Kind != current.JSON200.SavedBy.Kind ||
				str(one.JSON200.SavedBy.Id) != str(current.JSON200.SavedBy.Id)) {
				t.Errorf("the current version %s, the intent %s", one.Body, current.Body)
			}
		}
		for what, call := range map[string]func() (int, []byte, error){
			"a version never saved": func() (int, []byte, error) {
				r, err := h.c.GetClusterIntentVersionWithResponse(ctx, cl.Id, 5)
				return code(r, err)
			},
			"a version of no cluster": func() (int, []byte, error) {
				r, err := h.c.GetClusterIntentVersionWithResponse(ctx, "cl-none", 1)
				return code(r, err)
			},
			"the versions of no cluster": func() (int, []byte, error) {
				r, err := h.c.ListClusterIntentVersionsWithResponse(ctx, "cl-none", nil)
				return code(r, err)
			},
		} {
			status, body, err := call()
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, what, status, http.StatusNotFound, body)
		}
	})
}

// TestTheNewestHundredVersionsAreKept: the 101st save drops the oldest
// version, which is then not found; the current one is always kept.
func TestTheNewestHundredVersionsAreKept(t *testing.T) {
	eachBackend(t, func(t *testing.T, kind string) {
		ctx := context.Background()
		h := newHarnessOf(t, kind)
		cl := createCluster(t, h, "hundred")
		text := func(n int) string { return fmt.Sprintf("# save %d\n%s", n, intentV1) }
		resp, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr(text(1))})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create", resp.StatusCode(), http.StatusCreated, resp.Body)
		etag := resp.JSON201.Etag
		save := func(n int) {
			t.Helper()
			r, err := h.c.ReplaceClusterIntentWithResponse(ctx, cl.Id, &client.ReplaceClusterIntentParams{IfMatch: quoted(etag)}, client.ClusterIntentReplace{Patches: ptr(text(n))})
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, fmt.Sprint("save ", n), r.StatusCode(), http.StatusOK, r.Body)
			etag = r.JSON200.Etag
		}
		versions := func() []int64 {
			t.Helper()
			var out []int64
			var cursor *string
			for {
				r, err := h.c.ListClusterIntentVersionsWithResponse(ctx, cl.Id, &client.ListClusterIntentVersionsParams{Sort: ptr(client.IntentVersionAscending), Cursor: cursor, PageSize: ptr(int32(200))})
				if err != nil {
					t.Fatal(err)
				}
				wantStatus(t, "versions", r.StatusCode(), http.StatusOK, r.Body)
				for _, v := range r.JSON200.Items {
					out = append(out, v.Version)
				}
				if cursor = r.JSON200.NextCursor; cursor == nil {
					return out
				}
			}
		}
		for n := 2; n <= 100; n++ {
			save(n)
		}
		if got := versions(); len(got) != 100 || got[0] != 1 || got[99] != 100 {
			t.Fatalf("after 100 saves: %d versions, %v", len(got), got)
		}
		save(101)
		if got := versions(); len(got) != 100 || got[0] != 2 || got[99] != 101 {
			t.Errorf("after 101 saves: %d versions, want 2 to 101: %v", len(got), got)
		}
		gone, err := h.c.GetClusterIntentVersionWithResponse(ctx, cl.Id, 1)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "the version trimmed away", gone.StatusCode(), http.StatusNotFound, gone.Body)
		last, err := h.c.GetClusterIntentVersionWithResponse(ctx, cl.Id, 101)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "the current version", last.StatusCode(), http.StatusOK, last.Body)
		if last.JSON200.Patches == nil || *last.JSON200.Patches != text(101) {
			t.Errorf("the current version: %s", last.Body)
		}
	})
}

// TestARefusedIntentLeavesNoTrace: the text of a refused intent, which may
// carry key material, is in no answer, no audit entry, no log line and not
// in the store; the call itself is audited.
func TestARefusedIntentLeavesNoTrace(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := attach(t, h, "refused-intent")
	const marker = "PLANTEDintentVALUE"
	texts := []string{
		"machine:\n  env:\n    X: \"-----BEGIN " + "EC PRIVATE KEY----- " + marker + "\"\n",
		"cluster:\n  secret: " + marker + "\n",
		"machine:\n  token: " + marker + "\n",
		"# " + marker + " -----BEGIN " + "EC PRIVATE KEY-----\nmachine:\n  sysctls: {a: \"1\"}\n",
		"machine:\n  sysctls: {a: \"1\"}\n...\n" + marker + " LS0tLS1CRUdJTiBFQyBQUklWQVRF\n",
		"machine:\n  " + marker + ": [unclosed\n",
		"machine:\n  noSuchField: " + marker + "\n",
	}
	for _, text := range texts {
		resp, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr(text)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "refused", resp.StatusCode(), http.StatusUnprocessableEntity, resp.Body)
		if strings.Contains(string(resp.Body), marker) {
			t.Errorf("the answer holds the value: %s", resp.Body)
		}
	}
	var refusedCalls int
	for _, e := range auditLog(t, h) {
		b, _ := json.Marshal(e)
		if strings.Contains(string(b), marker) {
			t.Errorf("an audit entry holds the value: %s", b)
		}
		if e.Action == "createClusterIntent" && e.Status == http.StatusUnprocessableEntity {
			refusedCalls++
		}
	}
	if refusedCalls != len(texts) {
		t.Errorf("%d refused calls in the audit log, want %d", refusedCalls, len(texts))
	}
	if strings.Contains(h.hub.logs.String(), marker) {
		t.Error("the hub's log holds the value")
	}
	if storeHolds(t, h, marker) {
		t.Error("the files of the store hold the value")
	}

	// The checks see what is there: an accepted text is in the store, and
	// a refused call is in the log.
	const kept = "KEPTintentVALUE"
	ok, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr("machine:\n  nodeLabels:\n    a: " + kept + "\n")})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "accepted", ok.StatusCode(), http.StatusCreated, ok.Body)
	// The entry of a create names the cluster, as its other calls do.
	var named bool
	for _, e := range auditLog(t, h) {
		if e.Action == "createClusterIntent" && e.Status == http.StatusCreated {
			named = e.Resource != nil && e.Resource.Type == "clusters" && str(e.Resource.Id) == cl.Id
		}
	}
	if !named {
		t.Error("the audit entry of the create does not name the cluster")
	}
	if !storeHolds(t, h, kept) {
		t.Error("the scan of the store does not find a text that was stored")
	}
	nobody := h.hub.session(t, h.hub.user(t, "refused-intent-nobody"))
	if got, _ := status(t, h, nobody, http.MethodPost, "/api/v1alpha1/clusters/"+cl.Id+"/intent", `{"patches":"x"}`); got != http.StatusForbidden {
		t.Errorf("a caller with no role: %d", got)
	}
	if !strings.Contains(h.hub.logs.String(), "createClusterIntent") {
		t.Error("the hub's log does not hold the refused call, so its scan proves nothing")
	}
}

// TestAStoredIntentRefusedNowIsShown: a text kept before the hub learned to
// refuse it is listed as its refused parts, not as an empty list.
func TestAStoredIntentRefusedNowIsShown(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := attach(t, h, "refused-later")
	if err := h.srv.Observe(cl.Id, observation(cl.Id, time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC))); err != nil {
		t.Fatal(err)
	}
	if err := h.hub.store.Write(ctx, func(q store.Queries) error {
		// The version is given as the hub gives it, so that the replace
		// below takes the next one.
		if _, err := q.NextClusterIntentVersion(ctx, cl.Id); err != nil {
			return err
		}
		return q.PutClusterIntent(ctx, store.ClusterIntent{ClusterID: cl.Id, ID: "in-old", Form: intent.FormSettings, Contract: "1.14", CoversBy: store.CoversImport, MachineIds: store.NullString(ptr("[]")), Patches: "machine:\n  token: \"\"\n", Version: 1,
			Digest: "sha256:" + sha256Hex("machine:\n  token: \"\"\n"), SavedByKind: "user", Etag: "old"})
	}); err != nil {
		t.Fatal(err)
	}
	resp, err := h.c.ListIntentPathsWithResponse(ctx, cl.Id, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "paths", resp.StatusCode(), http.StatusOK, resp.Body)
	items := resp.JSON200.Items
	if len(items) != 1 || items[0].Refused == nil || *items[0].Refused != client.RedactedPath || items[0].Path != "" || items[0].Document != "v1alpha1" {
		t.Errorf("paths of a text refused now: %s", resp.Body)
	}

	// A report an agent made against it before is not shown: no report
	// stands against a text the hub refuses.
	w1 := memory.MachineID(cl.Id, "uuid-w-1")
	if err := h.hub.store.Write(ctx, func(q store.Queries) error {
		return q.PutIntentReport(ctx, store.IntentReport{MachineID: w1, ClusterID: cl.Id, IntentVersion: 1, IntentDigest: "sha256:" + sha256Hex("machine:\n  token: \"\"\n"),
			TalosVersion: "v1.14.5", ReportedAt: time.Now().UnixMicro(), Paths: `[{"document":"v1alpha1","path":"machine.token","state":"matches"}]`})
	}); err != nil {
		t.Fatal(err)
	}
	one, err := h.c.GetMachineIntentReportWithResponse(ctx, w1)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "a machine's report", one.StatusCode(), http.StatusOK, one.Body)
	if one.JSON200.Comparison != client.None || len(one.JSON200.Paths) != 0 {
		t.Errorf("a report against a text refused now: %s", one.Body)
	}
	reports, err := h.c.ListIntentReportsWithResponse(ctx, cl.Id, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "reports", reports.StatusCode(), http.StatusOK, reports.Body)
	if len(reports.JSON200.Items) == 0 {
		t.Error("no machine listed, so the check of the reports proves nothing")
	}
	for _, r := range reports.JSON200.Items {
		if r.Comparison != client.None || len(r.Paths) != 0 {
			t.Errorf("a report against a text refused now: %+v", r)
		}
	}
	paths, err := h.c.ListIntentPathsWithResponse(ctx, cl.Id, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p := paths.JSON200.Items; len(p) != 1 || p[0].Matches != 0 {
		t.Errorf("a refused part was counted: %s", paths.Body)
	}

	// The read of the intent carries no text, only the refused parts.
	read, err := h.c.GetClusterIntentWithResponse(ctx, cl.Id)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "read", read.StatusCode(), http.StatusOK, read.Body)
	if read.JSON200.Patches != nil || read.JSON200.Digest != nil || read.JSON200.Refused == nil || strings.Contains(string(read.Body), `"patches":`) ||
		strings.Contains(string(read.Body), sha256Hex("machine:\n  token: \"\"\n")) {
		t.Errorf("the read of a refused text: %s", read.Body)
	}
	// Its kept version is read the same way: no text and no digest, in the
	// list and in the read of the version.
	kept, err := h.c.GetClusterIntentVersionWithResponse(ctx, cl.Id, 1)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "the kept version", kept.StatusCode(), http.StatusOK, kept.Body)
	if kept.JSON200.Patches != nil || kept.JSON200.Digest != nil || kept.JSON200.Refused == nil || len(*kept.JSON200.Refused) != 1 ||
		(*kept.JSON200.Refused)[0].Reason != client.RedactedPath || strings.Contains(string(kept.Body), `"patches":`) ||
		strings.Contains(string(kept.Body), sha256Hex("machine:\n  token: \"\"\n")) {
		t.Errorf("the kept version of a refused text: %s", kept.Body)
	}
	versions, err := h.c.ListClusterIntentVersionsWithResponse(ctx, cl.Id, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "the versions", versions.StatusCode(), http.StatusOK, versions.Body)
	if v := versions.JSON200.Items; len(v) != 1 || v[0].Digest != nil || v[0].Refused == nil || v[0].Patches != nil ||
		strings.Contains(string(versions.Body), sha256Hex("machine:\n  token: \"\"\n")) {
		t.Errorf("the versions of a refused text: %s", versions.Body)
	}
	// Replaced, the report against it is gone from both reads, not outdated.
	next, err := h.c.ReplaceClusterIntentWithResponse(ctx, cl.Id, &client.ReplaceClusterIntentParams{IfMatch: `"old"`}, client.ClusterIntentReplace{Patches: ptr(intentV2)})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "replace", next.StatusCode(), http.StatusOK, next.Body)
	versions, err = h.c.ListClusterIntentVersionsWithResponse(ctx, cl.Id, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v := versions.JSON200.Items; len(v) != 2 || v[0].Version != 2 || v[0].Digest == nil || *v[0].Digest != "sha256:"+sha256Hex(intentV2) || v[0].Refused != nil ||
		v[1].Version != 1 || v[1].Digest != nil || v[1].Refused == nil {
		t.Errorf("the versions after the replace: %s", versions.Body)
	}
	one, err = h.c.GetMachineIntentReportWithResponse(ctx, w1)
	if err != nil {
		t.Fatal(err)
	}
	if one.JSON200 == nil || one.JSON200.Comparison != client.None || len(one.JSON200.Paths) != 0 {
		t.Errorf("a report after the refused text was replaced: %s", one.Body)
	}
	reports, err = h.c.ListIntentReportsWithResponse(ctx, cl.Id, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range reports.JSON200.Items {
		if r.Comparison != client.None || len(r.Paths) != 0 {
			t.Errorf("a report after the refused text was replaced: %+v", r)
		}
	}
}
