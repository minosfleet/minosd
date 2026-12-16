package attach

import (
	"net/http"
	"testing"
	"time"
)

// TestVerifyRun: a signature holds for its method, path, time and body
// only, and only within RunSkew.
func TestVerifyRun(t *testing.T) {
	run, err := NewRun()
	if err != nil {
		t.Fatal(err)
	}
	key, err := ParseRunKey(run.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	other, _ := NewRun()
	otherKey, _ := ParseRunKey(other.PublicKey())
	now := time.Unix(1_800_000_000, 0)
	req, _ := http.NewRequest(http.MethodPost, "https://hub/attach/minosd_attach_x%2Fy/progress", nil)
	body := []byte(`{"step":"modeSet"}`)
	run.Sign(req, body, now)
	path := req.URL.EscapedPath()

	if err := VerifyRun(key, http.MethodPost, path, req.Header, body, now.Add(RunSkew)); err != nil {
		t.Fatalf("the signed request: %v", err)
	}
	for name, err := range map[string]error{
		"another key":    VerifyRun(otherKey, http.MethodPost, path, req.Header, body, now),
		"another method": VerifyRun(key, http.MethodGet, path, req.Header, body, now),
		"another path":   VerifyRun(key, http.MethodPost, "/attach/minosd_attach_x/y/progress", req.Header, body, now),
		"another body":   VerifyRun(key, http.MethodPost, path, req.Header, []byte(`{"step":"stopped"}`), now),
		"no body":        VerifyRun(key, http.MethodPost, path, req.Header, nil, now),
		"too late":       VerifyRun(key, http.MethodPost, path, req.Header, body, now.Add(RunSkew+time.Second)),
		"too early":      VerifyRun(key, http.MethodPost, path, req.Header, body, now.Add(-RunSkew-time.Second)),
		"no headers":     VerifyRun(key, http.MethodPost, path, http.Header{}, body, now),
	} {
		if err == nil {
			t.Errorf("%s: verified", name)
		}
	}
	h := req.Header.Clone()
	h.Set(RunTimeHeader, "+"+h.Get(RunTimeHeader))
	if VerifyRun(key, http.MethodPost, path, h, body, now) == nil {
		t.Error("a time written another way: verified")
	}
	for _, bad := range []string{"", "AAAA", run.PublicKey() + "=", "not base64!"} {
		if _, err := ParseRunKey(bad); err == nil {
			t.Errorf("ParseRunKey(%q) took it", bad)
		}
	}
}
