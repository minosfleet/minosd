package attachscript

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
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
				{"a link with a range", release(sumOf(good)), "Linux", "x86_64", []string{"https://127.0.0.[1-2]/attach/" + h.link()[len(h.link())-57:], "--pin", h.pin}, "could not fetch minosctl"},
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
