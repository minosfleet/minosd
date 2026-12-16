package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/obs"
)

const testClientsVersion = "v0.2.0-alpha.16"

// writeClients writes a clients directory as a release's files give it:
// an archive per platform named, and a checksums.txt that lists them, an
// SBOM and an archive of another command besides. It returns the archives'
// contents by name.
func writeClients(t *testing.T, dir, version string, platforms ...string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	var list strings.Builder
	line := func(name string, b []byte) {
		sum := sha256.Sum256(b)
		fmt.Fprintf(&list, "%s  %s\n", hex.EncodeToString(sum[:]), name)
	}
	for _, p := range platforms {
		name := clientArchive(version, p)
		b := []byte("archive of minosctl for " + p)
		files[name] = b
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
		line(name, b)
	}
	line("minosd_0.2.0-alpha.16_linux_amd64.tar.gz", []byte("the hub"))
	line("minosctl_0.2.0-alpha.16_linux_amd64.tar.gz.sbom.json", []byte("an sbom"))
	if err := os.WriteFile(filepath.Join(dir, clientsChecksums), []byte(list.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return files
}

// TestClientsDirOf: the setting counts; "none" switches the image's files
// off; without a setting the image's directory is used when there is one.
func TestClientsDirOf(t *testing.T) {
	for _, c := range []struct {
		setting, koData, dir string
		given                bool
	}{
		{"", "", "", false},
		{"", "/var/run/ko", "/var/run/ko/clients", false},
		{"/srv/minosd/clients", "/var/run/ko", "/srv/minosd/clients", true},
		{ClientsNone, "/var/run/ko", "", false},
	} {
		dir, given := clientsDirOf(c.setting, c.koData)
		if dir != c.dir || given != c.given {
			t.Errorf("clientsDirOf(%q, %q) = %q, %v; want %q, %v", c.setting, c.koData, dir, given, c.dir, c.given)
		}
	}
}

// TestOpenClients: a hub starts only with a directory whose every listed
// archive of its version is there and equal to its sum; a directory of the
// image that is not there is no files and no error, a given one is an
// error.
func TestOpenClients(t *testing.T) {
	t.Run("all three", func(t *testing.T) {
		dir := t.TempDir()
		writeClients(t, dir, testClientsVersion, clientPlatforms...)
		c, err := openClients(dir, true, testClientsVersion)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(c.names(), " "); got != "minosctl_0.2.0-alpha.16_linux_amd64.tar.gz minosctl_0.2.0-alpha.16_linux_arm64.tar.gz minosctl_0.2.0-alpha.16_darwin_arm64.tar.gz" {
			t.Errorf("names: %s", got)
		}
		// The served list names those three only, in the release's form.
		if n := strings.Count(string(c.list), "\n"); n != 3 || strings.Contains(string(c.list), "sbom") || strings.Contains(string(c.list), "minosd_") {
			t.Errorf("list:\n%s", c.list)
		}
	})
	t.Run("one platform", func(t *testing.T) {
		dir := t.TempDir()
		writeClients(t, dir, testClientsVersion, "linux_arm64")
		c, err := openClients(dir, true, testClientsVersion)
		if err != nil || len(c.sums) != 1 {
			t.Fatalf("%v %v", c, err)
		}
	})
	refused := func(t *testing.T, dir string, given bool, version, want string) {
		t.Helper()
		c, err := openClients(dir, given, version)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("openClients: %v, %v; want an error with %q", c, err, want)
		}
	}
	t.Run("a changed archive", func(t *testing.T) {
		// Not errClientsOtherVersion: a directory the hub cannot trust
		// stops it.
		dir := t.TempDir()
		writeClients(t, dir, testClientsVersion, clientPlatforms...)
		if err := os.WriteFile(filepath.Join(dir, clientArchive(testClientsVersion, "darwin_arm64")), []byte("another"), 0o644); err != nil {
			t.Fatal(err)
		}
		refused(t, dir, false, testClientsVersion, "is not the file checksums.txt names")
		if _, err := openClients(dir, false, testClientsVersion); errors.Is(err, errClientsOtherVersion) {
			t.Errorf("a changed archive is errClientsOtherVersion: %v", err)
		}
	})
	t.Run("a listed archive missing", func(t *testing.T) {
		dir := t.TempDir()
		writeClients(t, dir, testClientsVersion, clientPlatforms...)
		if err := os.Remove(filepath.Join(dir, clientArchive(testClientsVersion, "linux_amd64"))); err != nil {
			t.Fatal(err)
		}
		refused(t, dir, false, testClientsVersion, "no such file")
	})
	t.Run("another version", func(t *testing.T) {
		// Left from before an upgrade: the hub starts without files.
		dir := t.TempDir()
		writeClients(t, dir, "v0.2.0-alpha.15", clientPlatforms...)
		refused(t, dir, true, testClientsVersion, "names no minosctl archive of this hub's version v0.2.0-alpha.16")
		if _, err := openClients(dir, true, testClientsVersion); !errors.Is(err, errClientsOtherVersion) {
			t.Errorf("not errClientsOtherVersion: %v", err)
		}
	})
	t.Run("a sum that is not one", func(t *testing.T) {
		dir := t.TempDir()
		name := clientArchive(testClientsVersion, "linux_amd64")
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, clientsChecksums), []byte("ABC  "+name+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		refused(t, dir, true, testClientsVersion, "not 64 lower-case hex digits")
	})
	t.Run("a given directory missing", func(t *testing.T) {
		refused(t, filepath.Join(t.TempDir(), "nope"), true, testClientsVersion, "no such file")
	})
	t.Run("the image's directory missing", func(t *testing.T) {
		c, err := openClients(filepath.Join(t.TempDir(), "nope"), false, testClientsVersion)
		if c != nil || err != nil {
			t.Fatalf("%v %v", c, err)
		}
	})
	t.Run("the image's directory without a list", func(t *testing.T) {
		refused(t, t.TempDir(), false, testClientsVersion, "checksums.txt")
	})
}

// TestClientsThroughTheHub fetches the client files through the hub's whole
// handler: each archive and the list by their exact names, with their
// headers; every other name, method or form of path is refused and never
// redirected; a hub without files says so.
func TestClientsThroughTheHub(t *testing.T) {
	dir := t.TempDir()
	files := writeClients(t, dir, testClientsVersion, clientPlatforms...)
	c, err := openClients(dir, true, testClientsVersion)
	if err != nil {
		t.Fatal(err)
	}
	h := newClientsTestAPI(t, c)

	for name, body := range files {
		rec := serve(h, http.MethodGet, ClientsPath+name)
		if rec.Code != http.StatusOK || rec.Body.String() != string(body) {
			t.Fatalf("GET %s: %d %q", name, rec.Code, rec.Body.String())
		}
		sum := sha256.Sum256(body)
		for k, v := range map[string]string{
			"Content-Type":           "application/gzip",
			"Cache-Control":          "public, max-age=31536000, immutable",
			"ETag":                   `"` + hex.EncodeToString(sum[:]) + `"`,
			"X-Content-Type-Options": "nosniff",
		} {
			if got := rec.Header().Get(k); got != v {
				t.Errorf("GET %s: %s %q, want %q", name, k, got, v)
			}
		}
		if rec := serve(h, http.MethodHead, ClientsPath+name); rec.Code != http.StatusOK || rec.Body.Len() != 0 {
			t.Errorf("HEAD %s: %d, %d bytes", name, rec.Code, rec.Body.Len())
		}
	}
	rec := serve(h, http.MethodGet, ClientsPath+clientsChecksums)
	if rec.Code != http.StatusOK || rec.Body.String() != string(c.list) || rec.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("GET checksums.txt: %d %q %q", rec.Code, rec.Header().Get("Cache-Control"), rec.Body.String())
	}

	// The hub's copy of the attach line's script: the sums of what it
	// serves, and the word that they are the hub's.
	rec = serve(h, http.MethodGet, ScriptPath)
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-cache" || !strings.HasPrefix(rec.Body.String(), "#!/bin/sh\n") ||
		!strings.Contains(rec.Body.String(), "from_hub=1") || !strings.Contains(rec.Body.String(), "version='"+testClientsVersion+"'") {
		t.Errorf("GET %s: %d %q", ScriptPath, rec.Code, rec.Body.String())
	}
	for _, s := range c.sums {
		if !strings.Contains(rec.Body.String(), "\n"+s.platform+" "+s.sum+"\n") {
			t.Errorf("the script lacks the sum of %s", s.platform)
		}
	}
	if rec := serve(h, http.MethodGet, "/x/.."+ScriptPath); rec.Code != http.StatusNotFound || rec.Header().Get("Location") != "" {
		t.Errorf("a path cleaned to the script: %d %q", rec.Code, rec.Header().Get("Location"))
	}

	for _, p := range []string{
		ClientsPath,
		ClientsPath + "minosctl_0.2.0-alpha.15_linux_amd64.tar.gz",
		ClientsPath + "minosd_0.2.0-alpha.16_linux_amd64.tar.gz",
		ClientsPath + "minosctl_0.2.0-alpha.16_linux_amd64.tar.gz.sbom.json",
		ClientsPath + "../clients/" + clientsChecksums,
		ClientsPath + "x/../" + clientsChecksums,
		"//clients/" + clientsChecksums,
		ClientsPath + "%63hecksums.txt",
		ClientsPath + "sub%2F" + clientsChecksums,
		"/api/../clients/" + clientsChecksums,
	} {
		rec := serve(h, http.MethodGet, p)
		if rec.Code != http.StatusNotFound || rec.Header().Get("Location") != "" || !strings.Contains(rec.Body.String(), "serves minosctl v0.2.0-alpha.16 only") {
			t.Errorf("GET %s: %d %q %q", p, rec.Code, rec.Header().Get("Location"), rec.Body.String())
		}
	}
	if rec := serve(h, http.MethodPost, ClientsPath+clientsChecksums, "Content-Type", "application/json", "Sec-Fetch-Site", "same-origin"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d %q", rec.Code, rec.Body.String())
	}
	// "/clients" alone is no file: the interface's, as any other page.
	if rec := serve(h, http.MethodGet, "/clients"); rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), "minosctl") {
		t.Errorf("/clients: %d %q", rec.Code, rec.Body.String())
	}

	none := newClientsTestAPI(t, nil)
	for _, p := range []string{ClientsPath + clientsChecksums, ScriptPath} {
		if rec := serve(none, http.MethodGet, p); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "carries no minosctl") {
			t.Errorf("a hub without files, %s: %d %q", p, rec.Code, rec.Body.String())
		}
	}
}

// TestClientsServeWhatWasChecked: another file put in an archive's place
// after the start is not what the hub serves; it serves the file it
// checked. (A write into that same file is served: the script's own sums
// catch it.)
func TestClientsServeWhatWasChecked(t *testing.T) {
	dir := t.TempDir()
	files := writeClients(t, dir, testClientsVersion, "linux_amd64")
	c, err := openClients(dir, true, testClientsVersion)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.close)
	name := clientArchive(testClientsVersion, "linux_amd64")
	h := newClientsTestAPI(t, c)
	// Put in its place by a rename, as an upgrade or an attacker would.
	other := filepath.Join(dir, "other")
	if err := os.WriteFile(other, []byte("another minosctl"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(other, filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
	if rec := serve(h, http.MethodGet, ClientsPath+name); rec.Code != http.StatusOK || rec.Body.String() != string(files[name]) {
		t.Errorf("after a rename: %d %q", rec.Code, rec.Body.String())
	}
	// Range requests read the same bytes.
	if rec := serve(h, http.MethodGet, ClientsPath+name, "Range", "bytes=0-6"); rec.Code != http.StatusPartialContent || rec.Body.String() != string(files[name][:7]) {
		t.Errorf("a range: %d %q", rec.Code, rec.Body.String())
	}
}

// TestStartClients: what a hub starts with. A directory left from another
// version starts it without files, with a word; a changed archive or a
// named directory that is not there stops it; no directory is no files.
func TestStartClients(t *testing.T) {
	old := t.TempDir()
	writeClients(t, old, "v0.2.0-alpha.15", clientPlatforms...)
	c, why, err := startClients(old, "", testClientsVersion)
	if c != nil || err != nil || !strings.Contains(why, "names no minosctl archive of this hub's version") {
		t.Errorf("another version: %v %q %v", c, why, err)
	}
	changed := t.TempDir()
	writeClients(t, changed, testClientsVersion, clientPlatforms...)
	if err := os.WriteFile(filepath.Join(changed, clientArchive(testClientsVersion, "linux_arm64")), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if c, _, err := startClients(changed, "", testClientsVersion); c != nil || err == nil {
		t.Errorf("a changed archive: %v %v", c, err)
	}
	if c, _, err := startClients(filepath.Join(t.TempDir(), "nope"), "", testClientsVersion); c != nil || err == nil {
		t.Errorf("a named directory that is not there: %v %v", c, err)
	}
	if c, why, err := startClients("", "", testClientsVersion); c != nil || err != nil || !strings.Contains(why, "carries no minosctl") {
		t.Errorf("no directory: %v %q %v", c, why, err)
	}
	good := t.TempDir()
	writeClients(t, good, testClientsVersion, clientPlatforms...)
	c, why, err = startClients(good, "", testClientsVersion)
	if c == nil || err != nil || why != "" {
		t.Fatalf("a good directory: %v %q %v", c, why, err)
	}
	c.close()
	// A hub built from git, not from a tag, with archives of that build.
	const snapshot = "v0.2.0-alpha.16-snapshot.abc1234-dirty"
	built := t.TempDir()
	writeClients(t, built, snapshot, clientPlatforms...)
	c, why, err = startClients(built, "", snapshot)
	if c == nil || err != nil || why != "" {
		t.Fatalf("a snapshot's directory: %v %q %v", c, why, err)
	}
	c.close()
}

// TestClientsAreLimitedPerAddress: an address gets its burst of fetches,
// then 429, while another address is still served.
func TestClientsAreLimitedPerAddress(t *testing.T) {
	limits := newSourceLimits(clientsBurst)
	at := time.Date(2026, 12, 16, 22, 0, 0, 0, time.UTC)
	limits.now = func() time.Time { return at }
	h := withPrincipalSlot(&clientsFetch{limits: limits, version: testClientsVersion}, nil)
	status := func(addr string) int {
		r := httptest.NewRequest(http.MethodGet, ClientsPath+clientsChecksums, nil)
		r.RemoteAddr = addr + ":40000"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	for i := range clientsBurst {
		if got := status("192.0.2.1"); got != http.StatusNotFound {
			t.Fatalf("fetch %d within the burst: %d", i+1, got)
		}
	}
	if got := status("192.0.2.1"); got != http.StatusTooManyRequests {
		t.Errorf("a fetch past the burst: %d, want 429", got)
	}
	if got := status("192.0.2.2"); got != http.StatusNotFound {
		t.Errorf("another address: %d", got)
	}
}

// TestClientsDirSetting: clients-dir comes from its setting, and the image's
// directory from KO_DATA_PATH.
func TestClientsDirSetting(t *testing.T) {
	env := map[string]string{"MINOSD_CLIENTS_DIR": "/srv/clients", "KO_DATA_PATH": "/var/run/ko"}
	cfg, err := LoadConfig([]string{"--role", "api", "--public-url", "https://hub.example.test", "--oidc-issuer", "https://idp.example.test",
		"--oidc-client-id", "minosd", "--bootstrap-admin-subject", "the-admin"}, func(k string) string { return env[k] }, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ClientsDir != "/srv/clients" || cfg.koDataPath != "/var/run/ko" {
		t.Errorf("ClientsDir %q, koDataPath %q", cfg.ClientsDir, cfg.koDataPath)
	}
}

// newClientsTestAPI is the hub's whole public handler with client files.
func newClientsTestAPI(t *testing.T, c *clientFiles) http.Handler {
	t.Helper()
	tracing, err := obs.NewTracing(context.Background(), "", "test")
	if err != nil {
		t.Fatal(err)
	}
	api, err := NewAPI(APIOptions{
		Store: openStore(t), Log: quiet(), Metrics: obs.NewMetrics("test"), Tracing: tracing,
		Auth:    auth.Config{Issuer: "https://idp.example.test", SessionLifetime: time.Hour, SessionIdle: time.Hour, GroupsMaxAge: time.Hour},
		OIDC:    auth.OIDCConfig{Issuer: "https://idp.example.test", ClientID: "minosd", PublicURL: "https://hub.example.test"},
		Version: testClientsVersion,
		Clients: c, ClientsFetchBurst: 1000,
	})
	if err != nil {
		t.Fatal(err)
	}
	return api.Handler
}
