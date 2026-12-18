package attachscript

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

const version = "v0.2.0-alpha.16"

// TestRenderRefuses: nothing that could leave its place in the shell text
// is written.
func TestRenderRefuses(t *testing.T) {
	good := strings.Repeat("a", 64)
	for _, p := range []Params{
		{Version: "v1.2.3'; rm -rf ~; '", Sums: []Sum{{"linux_amd64", good}}},
		{Version: "1.2.3", Sums: []Sum{{"linux_amd64", good}}},
		{Version: "v1.2.3-a b", Sums: []Sum{{"linux_amd64", good}}},
		{Version: "v1.2.3-a/b", Sums: []Sum{{"linux_amd64", good}}},
		{Version: version},
		{Version: version, Sums: []Sum{{"windows_amd64", good}}},
		{Version: version, Sums: []Sum{{"linux_amd64", good}, {"linux_amd64", good}}},
		{Version: version, Sums: []Sum{{"linux_amd64", strings.Repeat("A", 64)}}},
		{Version: version, Sums: []Sum{{"linux_amd64", good + "\nlinux_arm64 " + good}}},
	} {
		if b, err := Render(p); err == nil {
			t.Errorf("Render(%+v) wrote %d bytes", p, len(b))
		}
	}
}

// TestRenderTakesBuildVersions: a hub built from git, not from a tag, still
// writes its script.
func TestRenderTakesBuildVersions(t *testing.T) {
	for _, v := range []string{"v0.2.0-alpha.16-snapshot.abc1234", "v0.2.0-alpha.16-snapshot.abc1234-dirty", "v0.2.0-alpha.15-12-gabcdef0", "v1.0.0+meta.1"} {
		if _, err := Render(Params{Version: v, Sums: []Sum{{"linux_amd64", strings.Repeat("a", 64)}}}); err != nil {
			t.Errorf("Render(%s): %v", v, err)
		}
	}
}

// TestSumsOf reads a release's list: the three archives of the version, in
// the order of Platforms; other lines passed over.
func TestSumsOf(t *testing.T) {
	a, b, c := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	list := c + "  minosctl_0.2.0-alpha.16_darwin_arm64.tar.gz\n" +
		a + "  minosctl_0.2.0-alpha.16_linux_amd64.tar.gz\n" +
		b + "  minosd_0.2.0-alpha.16_linux_amd64.tar.gz\n" +
		b + "  minosctl_0.2.0-alpha.15_linux_arm64.tar.gz\n"
	sums, err := SumsOf(version, []byte(list))
	if err != nil {
		t.Fatal(err)
	}
	if len(sums) != 2 || sums[0] != (Sum{"linux_amd64", a}) || sums[1] != (Sum{"darwin_arm64", c}) {
		t.Errorf("%+v", sums)
	}
	if _, err := SumsOf(version, []byte(a+" one-space\n")); err == nil {
		t.Error("a line of another form was taken")
	}
	if _, err := SumsOf(version, []byte(a+"  x\n"+b+"  x\n")); err == nil {
		t.Error("a name listed twice was taken")
	}
}

// hub is a fake hub on TLS that serves archives under /clients/.
type hub struct {
	srv      *httptest.Server
	pin      string
	files    map[string][]byte
	requests atomic.Int32
}

func newHub(t *testing.T, files map[string][]byte) *hub {
	t.Helper()
	h := &hub{files: files}
	h.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.requests.Add(1)
		b, ok := h.files[strings.TrimPrefix(r.URL.Path, "/clients/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(h.srv.Close)
	cert, err := x509.ParseCertificate(h.srv.TLS.Certificates[0].Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	h.pin = "sha256//" + base64.StdEncoding.EncodeToString(sum[:])
	return h
}

func (h *hub) link() string {
	return h.srv.URL + "/attach/minosd_attach_" + strings.Repeat("A", 43)
}

// archive is a minosctl archive whose minosctl writes its arguments and the
// link it was given to the file $MINOSCTL_RAN.
func archive(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	tw := tar.NewWriter(zw)
	body := []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" \"link=$" + LinkEnv + "\" > \"$MINOSCTL_RAN\"\n")
	for _, f := range []struct {
		name string
		body []byte
	}{{"minosctl", body}, {"LICENSE", []byte("licence")}, {"README.md", []byte("readme")}} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o755, Size: int64(len(f.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(f.body); err != nil {
			t.Fatal(err)
		}
	}
	if tw.Close() != nil || zw.Close() != nil {
		t.Fatal("the archive cannot be written")
	}
	return b.Bytes()
}

func sumOf(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// shells are the POSIX shells the script is run with: sh, and dash and
// bash in POSIX mode where there are.
func shells(t *testing.T) [][]string {
	t.Helper()
	var out [][]string
	for _, s := range [][]string{{"sh"}, {"dash"}, {"bash", "--posix"}} {
		if _, err := exec.LookPath(s[0]); err == nil {
			out = append(out, s)
		}
	}
	for _, need := range []string{"curl", "tar", "awk"} {
		if _, err := exec.LookPath(need); err != nil {
			t.Skipf("%s is not on this machine", need)
		}
	}
	return out
}

// run runs the script as the attach line does, sh -c "$(curl ...)" attach
// ARGS, on a machine whose uname says os and arch, with a home of its own;
// it returns what the script said, whether it failed, and what minosctl
// was run with ("" when it was not).
type run struct {
	out    string
	failed bool
	ran    string
	home   string
}

func runScript(t *testing.T, shell []string, script []byte, os_, arch, stdin string, args ...string) run {
	t.Helper()
	return runScriptEnv(t, shell, script, os_, arch, stdin, nil, args...)
}

func runScriptEnv(t *testing.T, shell []string, script []byte, os_, arch, stdin string, env []string, args ...string) run {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	uname := "#!/bin/sh\ncase $1 in -s) echo " + os_ + ";; -m) echo " + arch + ";; esac\n"
	if err := os.WriteFile(filepath.Join(bin, "uname"), []byte(uname), 0o755); err != nil {
		t.Fatal(err)
	}
	// curl as the script calls it, its arguments kept when CURL_LOG is
	// given.
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Skip("no curl")
	}
	wrap := "#!/bin/sh\n[ -z \"${CURL_LOG:-}\" ] || printf '%s\\n' \"$@\" >>\"$CURL_LOG\"\nexec " + curl + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "curl"), []byte(wrap), 0o755); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "home")
	ran := filepath.Join(dir, "ran")
	cmd := exec.Command(shell[0], append(append(shell[1:], "-c", string(script), "attach"), args...)...)
	cmd.Env = append([]string{"PATH=" + bin + ":" + os.Getenv("PATH"), "HOME=" + home, "MINOSCTL_RAN=" + ran}, env...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	r := run{out: string(out), failed: err != nil, home: home}
	if b, err := os.ReadFile(ran); err == nil {
		r.ran = string(b)
	}
	return r
}

// TestTheScriptRunsTheCheckedMinosctl runs the script against a fake hub:
// minosctl runs only when its archive is the one the script names, with the
// link in its environment; every other case stops with a word, before
// anything runs.
func TestTheScriptRunsTheCheckedMinosctl(t *testing.T) {
	good := archive(t)
	name := Archive(version, "linux_amd64")
	release := func(sum string) []byte {
		b, err := Render(Params{Version: version, Sums: []Sum{{"linux_amd64", sum}, {"darwin_arm64", strings.Repeat("0", 64)}}})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for _, sh := range shells(t) {
		t.Run(strings.Join(sh, " "), func(t *testing.T) {
			h := newHub(t, map[string][]byte{name: good})

			r := runScript(t, sh, release(sumOf(good)), "Linux", "x86_64", "", h.link(), "--pin", h.pin)
			want := "attach\n--wizard\n--pin\n" + h.pin + "\nlink=" + h.link() + "\n"
			if r.failed || r.ran != want {
				t.Fatalf("the checked minosctl: failed %v, ran %q, want %q\n%s", r.failed, r.ran, want, r.out)
			}
			if fi, err := os.Stat(filepath.Join(r.home, ".cache", "minosd", version)); err != nil || fi.Mode().Perm() != 0o700 {
				t.Errorf("the cache: %v %v", fi, err)
			}
			if !strings.Contains(r.out, "matches the sum of the release") {
				t.Errorf("said: %s", r.out)
			}
			// The link may come in the environment, kept out of the list
			// of processes.
			r = runScriptEnv(t, sh, release(sumOf(good)), "Linux", "x86_64", "", []string{"MINOSD_ATTACH_LINK=" + h.link()}, "--pin", h.pin)
			if r.failed || r.ran != want {
				t.Errorf("the link in the environment: failed %v, ran %q, want %q\n%s", r.failed, r.ran, want, r.out)
			}

			stops := []struct {
				name   string
				script []byte
				os     string
				arch   string
				args   []string
				said   string
			}{
				{"another archive", release(strings.Repeat("1", 64)), "Linux", "x86_64", []string{h.link(), "--pin", h.pin}, "is not the one this script names"},
				{"another version", func() []byte {
					b, _ := Render(Params{Version: "v0.2.0-alpha.15", Sums: []Sum{{"linux_amd64", sumOf(good)}}})
					return b
				}(), "Linux", "x86_64", []string{h.link(), "--pin", h.pin}, "does not serve minosctl v0.2.0-alpha.15"},
				{"another key", release(sumOf(good)), "Linux", "x86_64", []string{h.link(), "--pin", "sha256//" + base64.StdEncoding.EncodeToString(make([]byte, 32))}, "could not fetch minosctl"},
				{"no pin, no trusted certificate", release(sumOf(good)), "Linux", "x86_64", []string{h.link()}, "could not fetch minosctl"},
				{"a platform without a sum", release(sumOf(good)), "Linux", "aarch64", []string{h.link(), "--pin", h.pin}, "holds no sum of minosctl for linux_arm64"},
				{"an unsupported platform", release(sumOf(good)), "FreeBSD", "amd64", []string{h.link(), "--pin", h.pin}, "this machine is FreeBSD amd64"},
				{"no link", release(sumOf(good)), "Linux", "x86_64", nil, "usage:"},
				{"not a link", release(sumOf(good)), "Linux", "x86_64", []string{h.srv.URL + "/clusters", "--pin", h.pin}, "is not an attach link"},
				{"a link cut short", release(sumOf(good)), "Linux", "x86_64", []string{h.link()[:len(h.link())-3], "--pin", h.pin}, "cut short"},
				{"a link with a quote", release(sumOf(good)), "Linux", "x86_64", []string{h.srv.URL + "/attach/minosd_attach_'" + strings.Repeat("A", 42), "--pin", h.pin}, "holds a character"},
				{"a link with a line break", release(sumOf(good)), "Linux", "x86_64", []string{h.link() + "\n", "--pin", h.pin}, "holds a line break"},
				// Without -g curl would expand the port's range and fetch
				// from the hub.
				{"a link with a range", release(sumOf(good)), "Linux", "x86_64", []string{rangeLink(h), "--pin", h.pin}, "could not fetch minosctl"},
				{"a value with a dot", release(sumOf(good)), "Linux", "x86_64", []string{h.srv.URL + "/attach/minosd_attach_" + strings.Repeat("A", 42) + ".", "--pin", h.pin}, "holds a character"},
				{"a pin of another form", release(sumOf(good)), "Linux", "x86_64", []string{h.link(), "--pin", "abc"}, "--pin is sha256//BASE64"},
			}
			for _, s := range stops {
				r := runScript(t, sh, s.script, s.os, s.arch, "", s.args...)
				if !r.failed || r.ran != "" || !strings.Contains(r.out, s.said) {
					t.Errorf("%s: failed %v, ran %q; said:\n%s", s.name, r.failed, r.ran, r.out)
				}
				if _, err := os.Stat(filepath.Join(r.home, ".cache", "minosd", version, "minosctl")); err == nil {
					t.Errorf("%s: a minosctl was kept", s.name)
				}
			}
		})
	}
}

// rangeLink is the hub's link with its port written as a range of one.
func rangeLink(h *hub) string {
	port := h.srv.URL[strings.LastIndex(h.srv.URL, ":")+1:]
	return strings.TrimSuffix(h.srv.URL, port) + "[" + port + "-" + port + "]" + h.link()[len(h.srv.URL):]
}

// TestCurlAsCalled: curl reads no ~/.curlrc, globs nothing and is bounded
// in time and size; a minosctl directory left in the cache is replaced.
func TestCurlAsCalled(t *testing.T) {
	good := archive(t)
	script, err := Render(Params{Version: version, Sums: []Sum{{"linux_amd64", sumOf(good)}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, sh := range shells(t) {
		h := newHub(t, map[string][]byte{Archive(version, "linux_amd64"): good})
		dir := t.TempDir()
		cache := filepath.Join(dir, "cache")
		if err := os.MkdirAll(filepath.Join(cache, "minosd", version, "minosctl", "left"), 0o700); err != nil {
			t.Fatal(err)
		}
		log := filepath.Join(dir, "curl.log")
		r := runScriptEnv(t, sh, script, "Linux", "x86_64", "", []string{"CURL_LOG=" + log, "XDG_CACHE_HOME=" + cache}, h.link(), "--pin", h.pin)
		if r.failed || r.ran == "" {
			t.Fatalf("%s: failed %v ran %q\n%s", sh[0], r.failed, r.ran, r.out)
		}
		b, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		args := strings.Split(strings.TrimSpace(string(b)), "\n")
		if args[0] != "-q" {
			t.Errorf("%s: curl's first argument is %q, want -q", sh[0], args[0])
		}
		for _, want := range []string{"-g", "--max-time", "--max-filesize", "--proto"} {
			if !slices.Contains(args, want) {
				t.Errorf("%s: curl without %s: %v", sh[0], want, args)
			}
		}
		if entries, _ := os.ReadDir(filepath.Join(cache, "minosd", version)); len(entries) != 1 {
			t.Errorf("%s: the cache holds %d entries, want minosctl alone", sh[0], len(entries))
		}
	}
}

// TestACutDownloadRunsNothing: every prefix of the script that ends before
// its last line runs nothing and fetches nothing.
func TestACutDownloadRunsNothing(t *testing.T) {
	good := archive(t)
	name := Archive(version, "linux_amd64")
	full, err := Render(Params{Version: version, Sums: []Sum{{"linux_amd64", sumOf(good)}}})
	if err != nil {
		t.Fatal(err)
	}
	last := bytes.LastIndex(bytes.TrimRight(full, "\n"), []byte("\n"))
	for _, sh := range shells(t) {
		h := newHub(t, map[string][]byte{name: good})
		for cut := 0; cut < last; cut += 97 {
			r := runScript(t, sh, full[:cut], "Linux", "x86_64", "", h.link(), "--pin", h.pin)
			if r.ran != "" {
				t.Fatalf("%s: the script cut at %d ran minosctl", sh[0], cut)
			}
		}
		if n := h.requests.Load(); n != 0 {
			t.Errorf("%s: a cut script made %d requests", sh[0], n)
		}
	}
}

// TestTheHubsCopyAsks: the copy a hub serves says that it compares with the
// hub's list only, and fetches nothing without a yes.
func TestTheHubsCopyAsks(t *testing.T) {
	good := archive(t)
	name := Archive(version, "linux_amd64")
	script, err := Render(Params{Version: version, Sums: []Sum{{"linux_amd64", sumOf(good)}}, FromHub: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, sh := range shells(t) {
		h := newHub(t, map[string][]byte{name: good})
		for _, answer := range []string{"", "n\n", "no\n"} {
			r := runScript(t, sh, script, "Linux", "x86_64", answer, h.link(), "--pin", h.pin)
			if !r.failed || r.ran != "" || !strings.Contains(r.out, "compared with the hub's own list only") || !strings.Contains(r.out, "nothing was fetched") {
				t.Errorf("%s, answer %q: failed %v ran %q\n%s", sh[0], answer, r.failed, r.ran, r.out)
			}
		}
		if n := h.requests.Load(); n != 0 {
			t.Errorf("%s: %d requests before a yes", sh[0], n)
		}
		r := runScript(t, sh, script, "Linux", "x86_64", "y\n", h.link(), "--pin", h.pin)
		if r.failed || !strings.HasPrefix(r.ran, "attach\n--wizard\n") || !strings.Contains(r.out, "matches the hub's list") {
			t.Errorf("%s, yes: failed %v ran %q\n%s", sh[0], r.failed, r.ran, r.out)
		}
	}
}

// TestTheCASumIsTheTrust: with --ca-sha256 the script reads the link CA
// from the link's address without trust, goes on only when its sum is the
// line's, then fetches minosctl trusting that certificate alone and hands
// it to minosctl as --link-ca-file. A sum that differs fetches nothing
// more.
func TestTheCASumIsTheTrust(t *testing.T) {
	good := archive(t)
	name := Archive(version, "linux_amd64")
	script, err := Render(Params{Version: version, Sums: []Sum{{"linux_amd64", sumOf(good)}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, sh := range shells(t) {
		t.Run(strings.Join(sh, " "), func(t *testing.T) {
			h := newHub(t, map[string][]byte{name: good})
			caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: h.srv.TLS.Certificates[0].Certificate[0]})
			h.files["/link-ca.pem"] = caPEM
			sum := sumOf(caPEM)

			r := runScript(t, sh, script, "Linux", "x86_64", "", h.link(), "--ca-sha256", sum)
			cached := filepath.Join(r.home, ".cache", "minosd", version, "link-ca.pem")
			want := "attach\n--wizard\n--link-ca-file\n" + cached + "\nlink=" + h.link() + "\n"
			if r.failed || r.ran != want {
				t.Fatalf("the CA's sum: failed %v, ran %q, want %q\n%s", r.failed, r.ran, want, r.out)
			}
			if b, err := os.ReadFile(cached); err != nil || !bytes.Equal(b, caPEM) {
				t.Errorf("the kept link CA: %v", err)
			}

			stops := []struct {
				name string
				args []string
				said string
				max  int32
			}{
				{"another sum", []string{h.link(), "--ca-sha256", strings.Repeat("0", 64)}, "is not the one the line names", 1},
				{"a sum of another form", []string{h.link(), "--ca-sha256", strings.Repeat("A", 64)}, "64 lower-case hex digits", 0},
				{"a sum cut short", []string{h.link(), "--ca-sha256", sum[:63]}, "64 lower-case hex digits", 0},
				{"a pin as well", []string{h.link(), "--ca-sha256", sum, "--pin", h.pin}, "give one", 0},
			}
			for _, s := range stops {
				before := h.requests.Load()
				r := runScript(t, sh, script, "Linux", "x86_64", "", s.args...)
				if !r.failed || r.ran != "" || !strings.Contains(r.out, s.said) {
					t.Errorf("%s: failed %v, ran %q; said:\n%s", s.name, r.failed, r.ran, r.out)
				}
				if n := h.requests.Load() - before; n > s.max {
					t.Errorf("%s: %d requests reached the hub, want at most %d", s.name, n, s.max)
				}
				if _, err := os.Stat(filepath.Join(r.home, ".cache", "minosd", version, "minosctl")); err == nil {
					t.Errorf("%s: a minosctl was kept", s.name)
				}
			}

			// A hub that does not serve the CA on that address.
			delete(h.files, "/link-ca.pem")
			r = runScript(t, sh, script, "Linux", "x86_64", "", h.link(), "--ca-sha256", sum)
			if !r.failed || r.ran != "" || !strings.Contains(r.out, "does not serve the attach on this address") {
				t.Errorf("no CA served: failed %v, ran %q; said:\n%s", r.failed, r.ran, r.out)
			}
		})
	}
}
