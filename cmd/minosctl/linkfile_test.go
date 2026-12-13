package main

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// linkValue is the secret part of the attach links of these tests; it must
// never be printed.
var linkValue = "minosd_attach_" + strings.Repeat("L", 43)

func linkFileOf(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "link")
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestAttachLinkWays: the link is taken from a file, from standard input or
// from the command line, one way only; only the command line is warned
// about, and the link is printed by none.
func TestAttachLinkWays(t *testing.T) {
	const id = "cl-7f7f7f7f7f7f7f7f7f7f7f7f"
	link := "https://hub.example/attach/" + linkValue
	note := "an attach link on the command line is kept in your shell's history"
	cases := []struct {
		name  string
		args  []string
		stdin string
		code  int
		says  string
		noted bool
	}{
		{"both --link and --link-file", []string{"--link", link, "--link-file", linkFileOf(t, link, 0o600)}, "", 2, "given two ways (--link and --link-file)", false},
		{"--link-file empty", []string{"--link-file="}, "", 2, "--link-file names no file", false},
		{"--link-file others can read", []string{"--link-file", linkFileOf(t, link, 0o644)}, "", 2, "can be read by others", false},
		{"--link-file missing", []string{"--link-file", filepath.Join(t.TempDir(), "none")}, "", 2, "cannot open the link file", false},
		{"--link-file with two values", []string{"--link-file", linkFileOf(t, link+" "+link, 0o600)}, "", 2, "does not hold one link", false},
		{"--link-file that is not a link", []string{"--link-file", linkFileOf(t, "https://hub.example/x/"+linkValue, 0o600)}, "", 2, "is not an attach link", false},
		{"--link-file with a value of its own", []string{"--link-file", linkFileOf(t, link, 0o600), "--hub-url", "https://x"}, "", 2, "--hub-url is not given with --link", false},
		{"--link-file taken", []string{"--link-file", linkFileOf(t, link+"\n", 0o600)}, "", 2, "--kubeconfig and --kube-context are both required", false},
		{"--link - taken", []string{"--link", "-"}, link + "\n", 2, "--kubeconfig and --kube-context are both required", false},
		{"--link - with two values", []string{"--link", "-"}, link + "\n" + link + "\n", 2, "standard input does not hold one attach link", false},
		{"--link - empty", []string{"--link", "-"}, "", 2, "standard input does not hold one attach link", false},
		{"--link URL warned", []string{"--link", link}, "", 2, "--kubeconfig and --kube-context are both required", true},
		{"--pin without a link", []string{"--pin", "sha256//x", "--talos-line", "1.14"}, "", 2, "go with --link or --link-file", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			old := stdin
			stdin = strings.NewReader(c.stdin)
			t.Cleanup(func() { stdin = old })
			code, stdout, stderr := minosctl(append([]string{"attach", "--cluster-id", id}, c.args...)...)
			if code != c.code || !strings.Contains(stderr, c.says) {
				t.Errorf("exit %d, want %d; stderr %q, want it to say %q", code, c.code, stderr, c.says)
			}
			if got := strings.Contains(stderr, note); got != c.noted {
				t.Errorf("the command-line note shown: %v, want %v; stderr %q", got, c.noted, stderr)
			}
			if strings.Contains(stdout+stderr, strings.Repeat("L", 43)) {
				t.Error("the link was printed")
			}
		})
	}
}

// TestAttachByLinkFileFetchesTheLinkOfTheFile: a link from a file or from
// standard input is the one fetched, after the yes, as --link URL is.
func TestAttachByLinkFileFetchesTheLinkOfTheFile(t *testing.T) {
	var fetches atomic.Int32
	var path atomic.Value
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetches.Add(1)
		path.Store(r.URL.Path)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	sum := sha256.Sum256(srv.Certificate().RawSubjectPublicKeyInfo)
	pin := "sha256//" + base64.StdEncoding.EncodeToString(sum[:])
	link := srv.URL + "/attach/" + linkValue
	for _, way := range []string{"file", "stdin"} {
		t.Run(way, func(t *testing.T) {
			fetches.Store(0)
			_, detachArgs := withScript(t, "v1.14.5", false)
			files := withoutFlag(withoutFlag(detachArgs[1:], "--record-file"), "--yes")
			args := []string{"attach", "--cluster-id", "cl-7f7f7f7f7f7f7f7f7f7f7f7f", "--pin", pin}
			old := stdin
			t.Cleanup(func() { stdin = old })
			if way == "file" {
				args = append(args, "--link-file", linkFileOf(t, link+"\n", 0o600))
				stdin = strings.NewReader("")
			} else {
				args = append(args, "--link", "-")
				stdin = strings.NewReader(link + "\n")
			}
			code, stdout, stderr := minosctl(append(append(args, files...), "--yes")...)
			if code != 1 || fetches.Load() != 1 || !strings.Contains(stderr, "no such attach link") {
				t.Fatalf("exit %d, %d fetches\n%s\n%s", code, fetches.Load(), stdout, stderr)
			}
			if p, _ := path.Load().(string); p != "/attach/"+linkValue {
				t.Errorf("fetched %q, not the link of the %s", p, way)
			}
			if strings.Contains(stdout+stderr, strings.Repeat("L", 43)) || strings.Contains(stderr, "on the command line is kept") {
				t.Error("the link was printed, or warned about as if typed")
			}
		})
	}
}

// TestAttachLinkFromATerminal: "--link -" on a terminal asks for the link
// without showing it, and takes it as from a pipe.
func TestAttachLinkFromATerminal(t *testing.T) {
	link := "https://hub.example/attach/" + linkValue
	asPastedOnATerminal(t, link+"\n")
	code, stdout, stderr := minosctl("attach", "--cluster-id", "cl-7f7f7f7f7f7f7f7f7f7f7f7f", "--link", "-")
	if code != 2 || !strings.Contains(stderr, "Paste the attach link and press Enter (it is not shown)") || !strings.Contains(stderr, "--kubeconfig and --kube-context are both required") {
		t.Errorf("exit %d; stderr %q", code, stderr)
	}
	if strings.Contains(stdout+stderr, linkValue) {
		t.Errorf("the link was printed: %q %q", stdout, stderr)
	}
}
