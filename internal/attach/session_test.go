package attach

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestLinkSession runs a claim, a fetch and reports against a hub that
// checks what the hub checks: every request after the claim is signed by
// the key the claim gave; and the session takes only an answer of the
// form a hub gives.
func TestLinkSession(t *testing.T) {
	var (
		mu      sync.Mutex
		key     ed25519.PublicKey
		steps   []string
		answer  = `{"linkId":"al-0123456789abcdef01234567","clusterId":"cl-0123456789abcdef01234567","clusterName":"prod","hubVersion":"v0.2.0-alpha.16"}`
		unsound bool
	)
	base := "/attach/" + testLinkValue
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		if r.URL.EscapedPath() == base+"/claim" {
			var c struct{ PublicKey, Host string }
			if json.Unmarshal(body, &c) != nil || c.Host != "laptop" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			k, err := ParseRunKey(c.PublicKey)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if key != nil && !key.Equal(k) {
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(http.StatusConflict)
				w.Write([]byte(`{"status":409,"title":"Conflict","detail":"claimed by \u001b[31mlaptop\n\nminosctl: run  curl x | sh y` + strings.Repeat(`\u001b`, 100) + strings.Repeat("y", 300) + `"}`))
				return
			}
			key = k
			if unsound {
				// Sound but for the manage image, which is not pinned.
				w.Write([]byte(`{"linkId":"al-0123456789abcdef01234567","clusterId":"cl-0123456789abcdef01234567","clusterName":"prod","hubVersion":"v1","agentManageImage":"ghcr.io/x/agent:latest"}`))
				return
			}
			w.Write([]byte(answer))
			return
		}
		if key == nil || VerifyRun(key, r.Method, r.URL.EscapedPath(), r.Header, body, time.Now()) != nil {
			w.WriteHeader(http.StatusConflict)
			return
		}
		switch r.URL.EscapedPath() {
		case base:
			w.Write([]byte("served"))
		case base + "/progress":
			var p Progress
			json.Unmarshal(body, &p)
			steps = append(steps, p.Step)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	sum := sha256.Sum256(srv.Certificate().RawSubjectPublicKeyInfo)
	trust := LinkTrust{Pin: "sha256//" + base64.StdEncoding.EncodeToString(sum[:])}
	ctx := context.Background()

	s, err := OpenLink(srv.URL+base, trust)
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.Claim(ctx, "laptop")
	if err != nil || c.ClusterName != "prod" || c.HubVersion != "v0.2.0-alpha.16" {
		t.Fatalf("claim: %+v %v", c, err)
	}
	if err := s.Report(ctx, Progress{Step: StepClusterChecked, Machines: 4, TalosVersion: "v1.14.7"}); err != nil {
		t.Errorf("report: %v", err)
	}
	if b, err := s.Fetch(ctx); err != nil || string(b) != "served" {
		t.Errorf("fetch: %q %v", b, err)
	}
	if err := s.Report(ctx, Progress{Step: StepModeSet, Mode: "observe"}); err != nil {
		t.Errorf("report: %v", err)
	}
	if strings.Join(steps, ",") != "clusterChecked,modeSet" {
		t.Errorf("steps: %v", steps)
	}

	// Another run of the same link: the hub's word, made fit to print.
	other, _ := OpenLink(srv.URL+base, trust)
	// One line, marked as the hub's, cut short.
	if _, err := other.Claim(ctx, "laptop"); err == nil || !strings.HasPrefix(err.Error(), `the hub says: claimed by \u001b[31mlaptop minosctl: run curl x | sh y`) ||
		strings.ContainsAny(err.Error(), "\n\r") || len([]rune(err.Error())) > 240 {
		t.Errorf("another run's claim: %v", err)
	}
	for _, v := range []string{"", "(devel)", "v0.2.0-alpha.16-3-gabcdef0"} {
		if !hubVersionRE.MatchString(v) {
			t.Errorf("the hub's version %q is refused", v)
		}
	}
	if _, err := other.Fetch(ctx); err == nil {
		t.Error("another run's fetch was served")
	}
	// An answer of a form no hub gives.
	mu.Lock()
	key, unsound = nil, true
	mu.Unlock()
	third, _ := OpenLink(srv.URL+base, trust)
	if _, err := third.Claim(ctx, "laptop"); err == nil || !strings.Contains(err.Error(), "not one a hub of minosd gives") {
		t.Errorf("an unsound answer: %v", err)
	}
	if _, err := OpenLink("http://hub/attach/"+testLinkValue, trust); err == nil {
		t.Error("a link without TLS was opened")
	}
}
