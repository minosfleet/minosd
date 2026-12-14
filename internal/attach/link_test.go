package attach

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const testLinkValue = "minosd_attach_ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopq"

// TestReadServedTakesOnlyWhatMinosctlWrites: the values of a served manifest
// are taken only when the manifest is byte for byte what this minosctl
// renders for them; one object more, a field changed or a document left out
// is refused, and the refusal quotes nothing of it.
func TestReadServedTakesOnlyWhatMinosctlWrites(t *testing.T) {
	s := servedParams(t)
	body, err := RenderServed(s)
	if err != nil {
		t.Fatal(err)
	}
	got, tok, err := ReadServed(body)
	if err != nil {
		t.Fatalf("the hub's own manifest: %v", err)
	}
	if got.ClusterID != s.ClusterID || got.HubURL != s.HubURL || got.AgentImage != s.AgentImage || got.JoinToken != "" || string(tok.v) != servedToken {
		t.Errorf("read %+v", got)
	}
	for name, change := range map[string]func(string) string{
		"one object more": func(m string) string {
			return m + "---\napiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRoleBinding\nmetadata:\n  name: x\nroleRef: {kind: ClusterRole, name: cluster-admin, apiGroup: rbac.authorization.k8s.io}\n"
		},
		"a wider Role": func(m string) string { return strings.Replace(m, `verbs: ["get", "update"]`, `verbs: ["*"]`, 1) },
		"no NetworkPolicy": func(m string) string {
			i := strings.Index(m, "kind: NetworkPolicy")
			return m[:i] + "kind: ConfigMap" + m[i+len("kind: NetworkPolicy"):]
		},
		"a comment changed": func(m string) string { return strings.Replace(m, "# Served once", "# Served twice", 1) },
		"no join token":     func(m string) string { return strings.Replace(m, "name: "+JoinTokenSecret, "name: other", 1) },
	} {
		t.Run(name, func(t *testing.T) {
			bad := change(string(body))
			if bad == string(body) {
				t.Fatal("the change changed nothing")
			}
			_, _, err := ReadServed([]byte(bad))
			if err == nil || strings.Contains(err.Error(), servedToken) || !strings.Contains(err.Error(), "spent") {
				t.Errorf("%v", err)
			}
		})
	}
}

// TestFetchLinkChecksThePinAndFollowsNoRedirect: the fetch goes to the
// pinned key only, takes no redirect, and no error names the link.
func TestFetchLinkChecksThePinAndFollowsNoRedirect(t *testing.T) {
	var fetches atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetches.Add(1)
		switch r.URL.Path {
		case "/attach/" + testLinkValue:
			w.Write([]byte("served"))
		case "/attach/" + strings.Replace(testLinkValue, "A", "R", 1):
			http.Redirect(w, r, "/attach/"+testLinkValue, http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	sum := sha256.Sum256(srv.Certificate().RawSubjectPublicKeyInfo)
	pin := "sha256//" + base64.StdEncoding.EncodeToString(sum[:])
	link := srv.URL + "/attach/" + testLinkValue
	ctx := context.Background()

	body, err := FetchLink(ctx, link, LinkTrust{Pin: pin})
	if err != nil || string(body) != "served" {
		t.Fatalf("with the pin: %q %v", body, err)
	}
	wrong := sha256.Sum256([]byte("another key"))
	_, err = FetchLink(ctx, link, LinkTrust{Pin: "sha256//" + base64.StdEncoding.EncodeToString(wrong[:])})
	if err == nil || strings.Contains(err.Error(), testLinkValue) || !strings.Contains(err.Error(), "not the pinned one") {
		t.Errorf("a wrong pin: %v", err)
	}
	// Without a pin and without a CA the machine's authorities are asked,
	// which do not know the test's certificate.
	if _, err := FetchLink(ctx, link, LinkTrust{}); err == nil || strings.Contains(err.Error(), testLinkValue) {
		t.Errorf("no trust given: %v", err)
	}
	n := fetches.Load()
	_, err = FetchLink(ctx, srv.URL+"/attach/"+strings.Replace(testLinkValue, "A", "R", 1), LinkTrust{Pin: pin})
	if err == nil || fetches.Load() != n+1 {
		t.Errorf("a redirect: %v, %d fetches", err, fetches.Load()-n)
	}
	_, err = FetchLink(ctx, srv.URL+"/attach/"+strings.Replace(testLinkValue, "A", "Z", 1), LinkTrust{Pin: pin})
	if err == nil || !strings.Contains(err.Error(), "no such attach link") {
		t.Errorf("a 404: %v", err)
	}
	for _, bad := range []string{"http://h/attach/" + testLinkValue, "https://h/attach/x", "https://h/attach/" + testLinkValue + "?a=1", "https://u@h/attach/" + testLinkValue, "https://h/other/" + testLinkValue} {
		if err := CheckLink(bad); err == nil || strings.Contains(err.Error(), testLinkValue) {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

// A served manifest of an agent whose owner forbids config imports says
// so, and reads back with the setting; a setting the hub does not write
// is refused.
func TestAServedManifestKeepsAForbiddenImport(t *testing.T) {
	s := servedParams(t)
	s.ConfigImport = ConfigImportForbidden
	body, err := RenderServed(s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"--config-import=forbidden"`) {
		t.Fatal("the served manifest does not say forbidden")
	}
	got, _, err := ReadServed(body)
	if err != nil || got.ConfigImport != ConfigImportForbidden {
		t.Errorf("read %q, %v", got.ConfigImport, err)
	}
	bad := strings.Replace(string(body), `"--config-import=forbidden"`, `"--config-import=sometimes"`, 1)
	if _, _, err := ReadServed([]byte(bad)); err == nil {
		t.Error("a setting the hub does not write was taken")
	}
	s.ConfigImport = "sometimes"
	if _, err := RenderServed(s); err == nil {
		t.Error("a setting attach does not write was rendered")
	}
}
