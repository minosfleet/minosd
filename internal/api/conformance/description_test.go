package conformance_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/store"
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
  base: generated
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

	var etag, descID string
	var createdAt time.Time
	t.Run("created, then read back byte for byte, with its name and versions", func(t *testing.T) {
		r, err := h.c.CreateClusterDescriptionWithResponse(ctx, cl.Id, nil, aDescription("1024"))
		if err != nil || r.StatusCode() != http.StatusCreated {
			t.Fatalf("%v, %d %s", err, r.StatusCode(), r.Body)
		}
		if loc := r.HTTPResponse.Header.Get("Location"); !strings.HasSuffix(loc, "/clusters/"+cl.Id+"/description") {
			t.Errorf("Location %q", loc)
		}
		etag, descID, createdAt = r.JSON201.Etag, r.JSON201.Id, r.JSON201.CreatedAt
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
		// Its machines and layers, read from the files, in their order.
		if len(d.Machines) != 1 || (d.Machines[0].Name != "w-1" || d.Machines[0].MatchedBy != "hostname" || d.Machines[0].Value != "w-1" || d.Machines[0].Role != client.Worker) || len(d.Machines[0].Groups) != 0 ||
			len(d.Layers) != 1 || d.Layers[0].To != client.DescriptionLayerTargetAll || d.Layers[0].Name != nil || d.Layers[0].File != "layers/all.yaml" || len(d.Layers[0].Replace) != 0 {
			t.Errorf("machines %+v, layers %+v", d.Machines, d.Layers)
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
		if err != nil || done.StatusCode() != http.StatusOK || done.JSON200.Version != 2 || done.JSON200.Etag == etag || !done.JSON200.CreatedAt.Equal(createdAt) || done.JSON200.Id != descID {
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
		bad.Files[0].Text = ptr(descriptionText + "  secrets: {bundle: secrets.yaml}\n")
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
		for _, want := range []string{"secrets bundle", "machine.token: refused"} {
			if !strings.Contains(text, want) {
				t.Errorf("no %q in\n%s", want, text)
			}
		}
		if strings.Contains(string(r.Body), "0123456789abcdef") {
			t.Error("the refusal repeats the token")
		}
		// A UUID is refused before the file is read further, by its line.
		uuid := aDescription("4096")
		uuid.Files[0].Text = ptr(strings.Replace(descriptionText, "{hostname: w-1}", "{uuid: 4c4c4544-0042-3510-8052-b4c04f4e3732}", 1))
		r, err = h.c.ReplaceClusterDescriptionWithResponse(ctx, cl.Id, &client.ReplaceClusterDescriptionParams{IfMatch: quoted(etag)}, uuid)
		if err != nil || r.StatusCode() != http.StatusUnprocessableEntity || !strings.Contains(string(r.Body), "line 11: match.uuid: a hub never keeps") || strings.Contains(string(r.Body), "4c4c4544") {
			t.Errorf("a UUID: %v, %d %s", err, r.StatusCode(), r.Body)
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

// A kept description this hub would now refuse (written before the hub
// learned to refuse it; here, straight into the store) is read without any
// file's text, by an operator too.
func TestAKeptDescriptionTheHubRefusesIsReadWithoutText(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := attach(t, h, "described-before")
	const escaped = "-\\x2D---BEGIN EC PRIVATE KEY-\\x2D---\\nMHcCAQEEIBkg4LVWM9nuwNSk3yBxLzTLmVdW/TLrE07bv2s/i1YGoAoGCCqGSM49\\n-----END EC PRIVATE KEY-----\\n"
	text := strings.Replace(descriptionText, "spec:\n", "spec:\n  values: {k: \""+escaped+"\"}\n", 1)
	files, err := json.Marshal([]map[string]string{{"path": "cluster.yaml", "text": text}, {"path": "layers/all.yaml", "text": "machine:\n  sysctls:\n    a: \"1\"\n"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.hub.store.Write(ctx, func(q store.Queries) error {
		return q.PutClusterDescription(ctx, store.ClusterDescription{ClusterID: cl.Id, ID: "ds-old", File: "cluster.yaml", Files: string(files),
			Version: 1, SavedByKind: "anonymous", SavedAt: 1, CreatedAt: 1, Etag: "e-old"})
	}); err != nil {
		t.Fatal(err)
	}
	got, err := h.c.GetClusterDescriptionWithResponse(ctx, cl.Id)
	if err != nil || got.JSON200 == nil {
		t.Fatalf("%v %s", err, got.Body)
	}
	for _, f := range got.JSON200.Files {
		if f.Text != nil {
			t.Errorf("%s read with its text", f.Path)
		}
	}
	if strings.Contains(string(got.Body), "MHcCAQEE") {
		t.Error("the key was read")
	}
	if len(got.JSON200.Machines) != 0 || len(got.JSON200.Layers) != 0 {
		t.Errorf("read from refused files: %+v %+v", got.JSON200.Machines, got.JSON200.Layers)
	}
}
