package conformance_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/api/client"
)

// descriptionText is a description file of one worker and one layer, its
// comment and spacing kept by every read.
const descriptionText = `# The owner's comment stays.
apiVersion: minosd.io/v1alpha1
kind: Cluster
metadata:
  name: described
spec:
  endpoint: https://10.9.0.10:6443
  versions: {talos: v1.14.7, kubernetes: v1.36.3, contract: v1.14}
  base: imported
  machines:
    - {name: w-1, match: {hostname: w-1}, role: worker}
  layers:
    - {to: all, file: layers/all.yaml}
`

// aDescription is a description whose one layer sets a sysctl to value.
func aDescription(value string) client.ClusterDescriptionWrite {
	return client.ClusterDescriptionWrite{File: "cluster.yaml", Files: []client.DescriptionFile{
		{Path: "cluster.yaml", Text: ptr(descriptionText)},
		{Path: "layers/all.yaml", Text: ptr("machine:\n  sysctls:\n    net.core.somaxconn: \"" + value + "\"   # tuned\n")},
	}}
}

func testDescription(t *testing.T, h *harness) {
	ctx := context.Background()
	cl := attach(t, h, "described")

	t.Run("a cluster without one reads 404", func(t *testing.T) {
		r, err := h.c.GetClusterDescriptionWithResponse(ctx, cl.Id)
		if err != nil || r.StatusCode() != http.StatusNotFound || r.ApplicationproblemJSON404 == nil {
			t.Fatalf("%v, %d", err, r.StatusCode())
		}
	})

	var etag string
	t.Run("created, then read back byte for byte, with its name and versions", func(t *testing.T) {
		r, err := h.c.CreateClusterDescriptionWithResponse(ctx, cl.Id, nil, aDescription("1024"))
		if err != nil || r.StatusCode() != http.StatusCreated {
			t.Fatalf("%v, %d %s", err, r.StatusCode(), r.Body)
		}
		if loc := r.HTTPResponse.Header.Get("Location"); !strings.HasSuffix(loc, "/clusters/"+cl.Id+"/description") {
			t.Errorf("Location %q", loc)
		}
		etag = r.JSON201.Etag
		got, err := h.c.GetClusterDescriptionWithResponse(ctx, cl.Id)
		if err != nil || got.StatusCode() != http.StatusOK {
			t.Fatalf("%v, %d", err, got.StatusCode())
		}
		d := got.JSON200
		want := aDescription("1024")
		if d.File != want.File || len(d.Files) != 2 || *d.Files[0].Text != *want.Files[0].Text || *d.Files[1].Text != *want.Files[1].Text || d.Files[1].Path != "layers/all.yaml" {
			t.Errorf("read back %+v", d.Files)
		}
		if d.Name != "described" || d.Versions.Talos != "v1.14.7" || d.Versions.Contract != "v1.14" || d.Version != 1 || d.Etag != etag || d.Id != r.JSON201.Id {
			t.Errorf("read back %+v", d)
		}
		if tag := got.HTTPResponse.Header.Get("ETag"); tag != quoted(etag) {
			t.Errorf("ETag %q", tag)
		}
		again, err := h.c.CreateClusterDescriptionWithResponse(ctx, cl.Id, nil, aDescription("2048"))
		if err != nil || again.StatusCode() != http.StatusConflict {
			t.Errorf("a second create: %v, %d", err, again.StatusCode())
		}
	})

	t.Run("replaced only with the current etag; the same files keep the version", func(t *testing.T) {
		stale, err := h.c.ReplaceClusterDescriptionWithResponse(ctx, cl.Id, &client.ReplaceClusterDescriptionParams{IfMatch: `"stale"`}, aDescription("2048"))
		if err != nil || stale.StatusCode() != http.StatusPreconditionFailed {
			t.Fatalf("a stale etag: %v, %d", err, stale.StatusCode())
		}
		same, err := h.c.ReplaceClusterDescriptionWithResponse(ctx, cl.Id, &client.ReplaceClusterDescriptionParams{IfMatch: `"stale"`}, aDescription("1024"))
		if err != nil || same.StatusCode() != http.StatusOK || same.JSON200.Version != 1 || same.JSON200.Etag != etag {
			t.Fatalf("the same files: %v, %d", err, same.StatusCode())
		}
		done, err := h.c.ReplaceClusterDescriptionWithResponse(ctx, cl.Id, &client.ReplaceClusterDescriptionParams{IfMatch: quoted(etag)}, aDescription("2048"))
		if err != nil || done.StatusCode() != http.StatusOK || done.JSON200.Version != 2 || done.JSON200.Etag == etag || done.JSON200.CreatedAt != done.JSON200.CreatedAt {
			t.Fatalf("replace: %v, %d %s", err, done.StatusCode(), done.Body)
		}
		if !strings.Contains(*done.JSON200.Files[1].Text, "2048") {
			t.Errorf("replaced %+v", done.JSON200.Files)
		}
		etag = done.JSON200.Etag
	})

	t.Run("refused with every problem and nothing kept", func(t *testing.T) {
		bad := aDescription("4096")
		bad.Files[1].Text = ptr("machine:\n  token: abcdef.0123456789abcdef\n")
		bad.Files = append(bad.Files, client.DescriptionFile{Path: "secrets.yaml", Text: ptr("cluster: {}\n")})
		bad.Files[0].Text = ptr(strings.Replace(descriptionText, "{hostname: w-1}", "{uuid: 4c4c4544-0042-3510-8052-b4c04f4e3732}", 1) + "  secrets: {bundle: secrets.yaml}\n")
		r, err := h.c.ReplaceClusterDescriptionWithResponse(ctx, cl.Id, &client.ReplaceClusterDescriptionParams{IfMatch: quoted(etag)}, bad)
		if err != nil || r.StatusCode() != http.StatusUnprocessableEntity || r.ApplicationproblemJSON422 == nil || r.ApplicationproblemJSON422.Problems == nil {
			t.Fatalf("%v, %d %s", err, r.StatusCode(), r.Body)
		}
		var all []string
		for _, p := range *r.ApplicationproblemJSON422.Problems {
			w := ""
			if p.Where != nil {
				w = *p.Where
			}
			all = append(all, w+": "+p.What)
		}
		text := strings.Join(all, "\n")
		for _, want := range []string{"secrets bundle", "UUID", "machine.token: refused"} {
			if !strings.Contains(text, want) {
				t.Errorf("no %q in\n%s", want, text)
			}
		}
		if strings.Contains(string(r.Body), "0123456789abcdef") {
			t.Error("the refusal repeats the token")
		}
		got, _ := h.c.GetClusterDescriptionWithResponse(ctx, cl.Id)
		if got.JSON200 == nil || got.JSON200.Version != 2 || got.JSON200.Etag != etag {
			t.Errorf("after a refusal: %s", got.Body)
		}
	})

	t.Run("deleted with the etag read; its version is not given again", func(t *testing.T) {
		stale := client.IfMatchOptionalHeader(`"not-` + etag + `"`)
		if r, err := h.c.DeleteClusterDescriptionWithResponse(ctx, cl.Id, &client.DeleteClusterDescriptionParams{IfMatch: &stale}); err != nil || r.StatusCode() != http.StatusPreconditionFailed {
			t.Fatalf("a stale delete: %v, %d", err, r.StatusCode())
		}
		tag := client.IfMatchOptionalHeader(quoted(etag))
		if r, err := h.c.DeleteClusterDescriptionWithResponse(ctx, cl.Id, &client.DeleteClusterDescriptionParams{IfMatch: &tag}); err != nil || r.StatusCode() != http.StatusNoContent {
			t.Fatalf("delete: %v, %d", err, r.StatusCode())
		}
		if r, err := h.c.DeleteClusterDescriptionWithResponse(ctx, cl.Id, nil); err != nil || r.StatusCode() != http.StatusNotFound {
			t.Errorf("a second delete: %v, %d", err, r.StatusCode())
		}
		r, err := h.c.CreateClusterDescriptionWithResponse(ctx, cl.Id, nil, aDescription("1024"))
		if err != nil || r.StatusCode() != http.StatusCreated || r.JSON201.Version != 3 {
			t.Fatalf("created again: %v, %d %s", err, r.StatusCode(), r.Body)
		}
	})

	t.Run("an Idempotency-Key replays the first answer and refuses another body", func(t *testing.T) {
		other := attach(t, h, "described-twice")
		key := "describe-once"
		first, err := h.c.CreateClusterDescriptionWithResponse(ctx, other.Id, &client.CreateClusterDescriptionParams{IdempotencyKey: &key}, aDescription("1024"))
		if err != nil || first.StatusCode() != http.StatusCreated {
			t.Fatalf("%v, %d", err, first.StatusCode())
		}
		again, err := h.c.CreateClusterDescriptionWithResponse(ctx, other.Id, &client.CreateClusterDescriptionParams{IdempotencyKey: &key}, aDescription("1024"))
		if err != nil || again.StatusCode() != http.StatusCreated || again.JSON201.Id != first.JSON201.Id || *again.JSON201.Files[1].Text != *first.JSON201.Files[1].Text {
			t.Fatalf("replay: %v, %d %s", err, again.StatusCode(), again.Body)
		}
		mismatch, err := h.c.CreateClusterDescriptionWithResponse(ctx, other.Id, &client.CreateClusterDescriptionParams{IdempotencyKey: &key}, aDescription("2048"))
		if err != nil || mismatch.StatusCode() != http.StatusUnprocessableEntity {
			t.Fatalf("another body: %v, %d", err, mismatch.StatusCode())
		}
	})
}

// TestOnlyOperatorsReadTheDescriptionsText: a viewer reads a description's
// paths, name and versions, never a file's text; operators and admins read
// the files as saved.
func TestOnlyOperatorsReadTheDescriptionsText(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := attach(t, h, "description-readers")
	const planted = "PLANTEDdescribedTEXT"
	resp, err := h.c.CreateClusterDescriptionWithResponse(ctx, cl.Id, nil, aDescription(planted))
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "create", resp.StatusCode(), http.StatusCreated, resp.Body)
	for subject, role := range map[string]client.Role{"d-viewer": client.Viewer, "d-operator": client.Operator, "d-admin": client.Admin} {
		user := h.hub.user(t, subject)
		if role == client.Admin {
			bind(t, h, client.SubjectKindUser, user, role)
		} else {
			bind(t, h, client.SubjectKindUser, user, role, cl.Id)
		}
		got, err := as(t, h, h.hub.session(t, user)).GetClusterDescriptionWithResponse(ctx, cl.Id)
		if err != nil || got.JSON200 == nil {
			t.Fatalf("%s: %v %s", role, err, got.Body)
		}
		d := got.JSON200
		if d.Name != "described" || len(d.Files) != 2 || d.Files[1].Path != "layers/all.yaml" {
			t.Errorf("%s read %s", role, got.Body)
		}
		hidden := d.Files[0].Text == nil && d.Files[1].Text == nil && !strings.Contains(string(got.Body), planted)
		if (role == client.Viewer) != hidden {
			t.Errorf("%s read %s", role, got.Body)
		}
	}
}
