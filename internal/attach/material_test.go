package attach

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"flag"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// The day the fixtures are rendered on: inside the validity of
// testdata/hub-ca.pem.
var testNow = time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)

// tokenMarker stands in for a join token, in a join token's form. No output
// may ever carry it.
const tokenMarker = "minosd_join_MARKERjoinTOKENmustNEVERappear0123456789abc"

const (
	testImage  = "registry.example/minosd/minosd-agent:v0.1.0@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	tokenAlias = "/path/to/join-token"
)

// writeToken makes the join token file of an attach: the owner's alone,
// holding tokenMarker.
func writeToken(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "join-token")
	if err := os.WriteFile(path, []byte(tokenMarker+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// writeUnreadableToken makes a join token file that cannot be opened:
// whatever passes with it has not read it.
func writeUnreadableToken(t *testing.T) string {
	t.Helper()
	path := writeToken(t)
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 {
		if _, err := os.ReadFile(path); err == nil {
			t.Fatal("the token file can be read; the test would prove nothing")
		}
	}
	return path
}

// Rendering the material, written steps included, never reads the join
// token file: only an attach that changes the cluster does. A file of
// another form, or one that cannot be opened, renders.
func TestRenderingNeverReadsTheTokenFile(t *testing.T) {
	for _, line := range Lines {
		p := testParams(t, line)
		if err := os.WriteFile(p.JoinTokenFile, []byte("not a join token\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := render(p, testNow); err != nil {
			t.Errorf("%s, a file of another form: %v", line, err)
		}
		if os.Geteuid() != 0 {
			p.JoinTokenFile = writeUnreadableToken(t)
			if _, err := render(p, testNow); err != nil {
				t.Errorf("%s, a file that cannot be opened: %v", line, err)
			}
		}
	}
}

func testParams(t *testing.T, line Line) Params {
	t.Helper()
	return Params{
		ClusterID: "c-7f3a9d2e", HubURL: "https://hub.example:8443", HubCAFile: "testdata/hub-ca.pem",
		JoinTokenFile: writeToken(t), AgentImage: testImage, Line: line,
	}
}

// TestGolden pins every byte of the attach material of both lines.
func TestGolden(t *testing.T) {
	for _, line := range Lines {
		t.Run(string(line), func(t *testing.T) {
			p := testParams(t, line)
			m, err := render(p, testNow)
			if err != nil {
				t.Fatal(err)
			}
			if len(m.Files) != 5 {
				t.Fatalf("%d files, want 5", len(m.Files))
			}
			for _, f := range m.Files {
				// The token's path differs on every run; its place is pinned.
				got := bytes.ReplaceAll(f.Content, []byte(m.JoinTokenFile), []byte(tokenAlias))
				golden := filepath.Join("testdata", "golden", string(line), f.Name)
				if *update {
					if err := os.MkdirAll(filepath.Dir(golden), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(golden, got, 0o644); err != nil {
						t.Fatal(err)
					}
					continue
				}
				want, err := os.ReadFile(golden)
				if err != nil {
					t.Fatalf("%v (run go test ./internal/attach -update to create it)", err)
				}
				if !bytes.Equal(got, want) {
					t.Errorf("%s differs from %s; if the change is meant, run go test ./internal/attach -update and review the difference", f.Name, golden)
				}
			}
		})
	}
}

// documents parses a YAML file into its documents.
func documents(t *testing.T, content []byte) []map[string]any {
	t.Helper()
	var docs []map[string]any
	dec := yaml.NewDecoder(bytes.NewReader(content))
	for {
		var d map[string]any
		err := dec.Decode(&d)
		if err == io.EOF {
			return docs
		}
		if err != nil {
			t.Fatalf("not YAML: %v", err)
		}
		if d != nil {
			docs = append(docs, d)
		}
	}
}

// at walks a parsed document.
func at(t *testing.T, v any, path ...any) any {
	t.Helper()
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m, ok := v.(map[string]any)
			if !ok || m[k] == nil {
				t.Fatalf("no %v in the document (path %v)", k, path)
			}
			v = m[k]
		case int:
			l, ok := v.([]any)
			if !ok || k >= len(l) {
				t.Fatalf("no element %d (path %v)", k, path)
			}
			v = l[k]
		}
	}
	return v
}

func manifestObjects(t *testing.T, m *Material) []map[string]any {
	t.Helper()
	return append(documents(t, m.file(FileNamespace)), documents(t, m.file(FileAgent))...)
}

// TestManifestsCarryTheValuesGiven reads every value back from the parsed
// manifests: nothing given by the caller can change the shape of a file.
func TestManifestsCarryTheValuesGiven(t *testing.T) {
	p := testParams(t, Line114)
	m, err := render(p, testNow)
	if err != nil {
		t.Fatal(err)
	}
	var deployment, configMap map[string]any
	for _, d := range manifestObjects(t, m) {
		switch d["kind"] {
		case "Deployment":
			deployment = d
		case "ConfigMap":
			configMap = d
		}
	}
	container := at(t, deployment, "spec", "template", "spec", "containers", 0)
	if got := at(t, container, "image"); got != testImage {
		t.Errorf("image %v", got)
	}
	args := at(t, container, "args").([]any)
	want := []string{
		"--hub-url=https://hub.example:8443", "--hub-ca-file=/etc/minosd-agent/hub/ca.crt", "--cluster-id=c-7f3a9d2e",
		"--join-token-file=/var/run/secrets/minosd.io/join/token", "--config-import=allowed",
	}
	if len(args) != len(want) {
		t.Fatalf("args %v", args)
	}
	for i := range want {
		if args[i] != want[i] {
			t.Errorf("arg %d is %v, want %s", i, args[i], want[i])
		}
	}
	ca, _ := os.ReadFile("testdata/hub-ca.pem")
	if got := at(t, configMap, "data", "ca.crt"); got != string(ca) {
		t.Errorf("the CA in the ConfigMap is not the CA given:\n%v", got)
	}
}

// TestAgentPodIsRestricted holds the pod to the Pod Security Standard
// "restricted" and to what the agent must not have.
func TestAgentPodIsRestricted(t *testing.T) {
	m, err := render(testParams(t, Line114), testNow)
	if err != nil {
		t.Fatal(err)
	}
	var pod, ns map[string]any
	for _, d := range manifestObjects(t, m) {
		switch d["kind"] {
		case "Deployment":
			pod = at(t, d, "spec", "template", "spec").(map[string]any)
		case "Namespace":
			ns = d
		}
	}
	if got := at(t, ns, "metadata", "labels", "pod-security.kubernetes.io/enforce"); got != "restricted" {
		t.Errorf("the namespace enforces %v", got)
	}
	for _, key := range []string{"hostNetwork", "hostPID", "hostIPC", "initContainers", "ephemeralContainers"} {
		if _, ok := pod[key]; ok {
			t.Errorf("the pod sets %s", key)
		}
	}
	if at(t, pod, "securityContext", "runAsNonRoot") != true || at(t, pod, "securityContext", "seccompProfile", "type") != "RuntimeDefault" {
		t.Error("the pod is not non-root with the default seccomp profile")
	}
	if uid := at(t, pod, "securityContext", "runAsUser"); uid == 0 {
		t.Error("the pod runs as root")
	}
	containers := at(t, pod, "containers").([]any)
	if len(containers) != 1 {
		t.Fatalf("%d containers", len(containers))
	}
	sc := at(t, containers[0], "securityContext").(map[string]any)
	if sc["allowPrivilegeEscalation"] != false || sc["readOnlyRootFilesystem"] != true {
		t.Errorf("container security context %v", sc)
	}
	if _, ok := sc["privileged"]; ok {
		t.Error("the container sets privileged")
	}
	drop := at(t, sc, "capabilities", "drop").([]any)
	if len(drop) != 1 || drop[0] != "ALL" {
		t.Errorf("capabilities dropped: %v", drop)
	}
	if _, ok := at(t, sc, "capabilities").(map[string]any)["add"]; ok {
		t.Error("the container adds capabilities")
	}
	for _, v := range at(t, pod, "volumes").([]any) {
		vol := v.(map[string]any)
		for kind := range vol {
			switch kind {
			// No volume the agent can write: its key for the hub is in
			// its Secret and in memory.
			case "name", "secret", "configMap":
			default:
				t.Errorf("volume %v is of a kind the restricted standard or this agent does not allow", vol["name"])
			}
		}
	}
}

// TestPatches pins what the two forms of the Talos change say.
func TestPatches(t *testing.T) {
	for _, line := range Lines {
		m, err := render(testParams(t, line), testNow)
		if err != nil {
			t.Fatal(err)
		}
		attach := documents(t, m.file(FileAttachPatch))
		detach := documents(t, m.file(FileDetachPatch))
		if len(attach) != 1 || len(detach) != 1 {
			t.Fatalf("%s: %d and %d documents", line, len(attach), len(detach))
		}
		var feature, removed map[string]any
		switch line {
		case Line113:
			feature = at(t, attach[0], "machine", "features", "kubernetesTalosAPIAccess").(map[string]any)
			if feature["enabled"] != true {
				t.Errorf("1.13: enabled is %v", feature["enabled"])
			}
			removed = at(t, detach[0], "machine", "features", "kubernetesTalosAPIAccess").(map[string]any)
		case Line114:
			feature, removed = attach[0], detach[0]
			if feature["kind"] != "KubeTalosAPIAccessConfig" || removed["kind"] != "KubeTalosAPIAccessConfig" {
				t.Errorf("1.14: kinds %v and %v", feature["kind"], removed["kind"])
			}
			if _, ok := feature["enabled"]; ok {
				t.Error("1.14: the document has no field enabled")
			}
		}
		roles, namespaces := feature["allowedRoles"].([]any), feature["allowedKubernetesNamespaces"].([]any)
		if len(roles) != 1 || roles[0] != TalosRole || len(namespaces) != 1 || namespaces[0] != Namespace {
			t.Errorf("%s: roles %v, namespaces %v", line, roles, namespaces)
		}
		if removed["$patch"] != "delete" {
			t.Errorf("%s: the detach patch does not delete", line)
		}
		embedded, err := DetachPatch(line)
		if err != nil || !bytes.Equal(embedded, m.file(FileDetachPatch)) {
			t.Errorf("%s: detach would apply another patch than the one attach writes", line)
		}
	}
}

// TestTheTokenIsNeverRead renders and writes the material with a token file
// that cannot be opened, and looks for its content everywhere.
func TestTheTokenIsNeverRead(t *testing.T) {
	p := testParams(t, Line113)
	m, err := Render(p)
	if err != nil {
		t.Fatalf("the material needs to read the token file: %v", err)
	}
	dir := filepath.Join(t.TempDir(), "out")
	if err := m.Write(dir); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 5 {
		t.Fatalf("%d files written", len(entries))
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte(tokenMarker)) {
			t.Errorf("%s carries the join token", e.Name())
		}
	}
	if !bytes.Contains(m.file(FileSteps), []byte("--from-file=token='"+m.JoinTokenFile+"'")) {
		t.Error("the steps do not name the token file by its path")
	}
}

func TestWriteOverwritesNothing(t *testing.T) {
	m, err := render(testParams(t, Line114), testNow)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mine.txt"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.Write(dir); err == nil {
		t.Fatal("wrote into a directory that is not empty")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("the directory now holds %d entries", len(entries))
	}
}

// selfSigned makes a certificate for the refusals below. Its key is thrown
// away.
func selfSigned(t *testing.T, isCA bool, notBefore, notAfter time.Time) (cert, key []byte) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "test"},
		NotBefore: notBefore, NotAfter: notAfter, IsCA: isCA, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})
}

// TestRefusals: every value that cannot be placed in a manifest without a
// doubt is refused, and a refusal repeats nothing of a file's content.
func TestRefusals(t *testing.T) {
	good, _ := os.ReadFile("testdata/hub-ca.pem")
	year := 365 * 24 * time.Hour
	notCA, _ := selfSigned(t, false, testNow.Add(-year), testNow.Add(year))
	expired, _ := selfSigned(t, true, testNow.Add(-2*year), testNow.Add(-year))
	future, _ := selfSigned(t, true, testNow.Add(year), testNow.Add(2*year))
	valid, key := selfSigned(t, true, testNow.Add(-year), testNow.Add(year))
	keyBody := strings.Split(string(key), "\n")[1]

	caFile := func(content []byte) func(*testing.T, *Params) {
		return func(t *testing.T, p *Params) {
			p.HubCAFile = filepath.Join(t.TempDir(), "ca.pem")
			if err := os.WriteFile(p.HubCAFile, content, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	tokenFile := func(content string, mode os.FileMode) func(*testing.T, *Params) {
		return func(t *testing.T, p *Params) {
			p.JoinTokenFile = filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(p.JoinTokenFile, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(p.JoinTokenFile, mode); err != nil {
				t.Fatal(err)
			}
		}
	}
	set := func(f func(*Params)) func(*testing.T, *Params) {
		return func(_ *testing.T, p *Params) { f(p) }
	}
	cases := []struct {
		name   string
		change func(*testing.T, *Params)
	}{
		{"cluster id empty", set(func(p *Params) { p.ClusterID = "" })},
		{"cluster id with a quote", set(func(p *Params) { p.ClusterID = `a"b` })},
		{"cluster id with a newline", set(func(p *Params) { p.ClusterID = "a\nkind: Pod" })},
		{"cluster id too long", set(func(p *Params) { p.ClusterID = strings.Repeat("a", 65) })},
		{"hub over http", set(func(p *Params) { p.HubURL = "http://hub.example" })},
		{"hub with a path", set(func(p *Params) { p.HubURL = "https://hub.example/api" })},
		{"hub with a user", set(func(p *Params) { p.HubURL = "https://user:pw@hub.example" })},
		{"hub with a query", set(func(p *Params) { p.HubURL = "https://hub.example?x=1" })},
		{"hub with a quote", set(func(p *Params) { p.HubURL = `https://hub.example"` })},
		{"hub with a space", set(func(p *Params) { p.HubURL = "https://hub.example --protocol=x" })},
		{"hub with a bad port", set(func(p *Params) { p.HubURL = "https://hub.example:0x50" })},
		{"hub with a port that does not exist", set(func(p *Params) { p.HubURL = "https://hub.example:70000" })},
		{"hub without a host", set(func(p *Params) { p.HubURL = "https://" })},
		{"image by tag", set(func(p *Params) { p.AgentImage = "registry.example/minosd-agent:v0.1.0" })},
		{"image with a short digest", set(func(p *Params) { p.AgentImage = "registry.example/minosd-agent@sha256:0123" })},
		{"image with a quote", set(func(p *Params) { p.AgentImage = `registry.example/a"b@sha256:` + strings.Repeat("0", 64) })},
		{"image without a registry", set(func(p *Params) { p.AgentImage = "minosd-agent@sha256:" + strings.Repeat("0", 64) })},
		{"line 1.12", set(func(p *Params) { p.Line = "1.12" })},
		{"line empty", set(func(p *Params) { p.Line = "" })},
		{"CA file missing", set(func(p *Params) { p.HubCAFile = "testdata/none.pem" })},
		{"CA file empty", caFile(nil)},
		{"CA file with a key after the certificate", caFile(append(append([]byte{}, valid...), key...))},
		{"CA file with a key only", caFile(key)},
		{"CA file with text after the certificate", caFile(append(append([]byte{}, good...), "password: hunter2\n"...))},
		{"CA file with a certificate that is not a CA", caFile(notCA)},
		{"CA file expired", caFile(expired)},
		{"CA file not valid yet", caFile(future)},
		{"CA file with nine certificates", caFile(bytes.Repeat(good, 9))},
		{"token file missing", set(func(p *Params) { p.JoinTokenFile = "testdata/none" })},
		{"token file empty", tokenFile("", 0o600)},
		{"token file too large", tokenFile(strings.Repeat("a", 1025), 0o600)},
		{"token file readable by others", tokenFile("t", 0o644)},
		{"token file readable by the group", tokenFile("t", 0o640)},
		{"token file is a directory", func(t *testing.T, p *Params) { p.JoinTokenFile = t.TempDir() }},
		{"token file is a link", func(t *testing.T, p *Params) {
			target := p.JoinTokenFile
			p.JoinTokenFile = filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(target, p.JoinTokenFile); err != nil {
				t.Fatal(err)
			}
		}},
		{"token path with an equals sign", func(t *testing.T, p *Params) {
			p.JoinTokenFile = filepath.Join(t.TempDir(), "a=b")
			if err := os.WriteFile(p.JoinTokenFile, []byte("t"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := testParams(t, Line114)
			c.change(t, &p)
			m, err := render(p, testNow)
			if err == nil {
				t.Fatalf("accepted; wrote %d files", len(m.Files))
			}
			for _, secret := range []string{keyBody, "hunter2", tokenMarker} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("the refusal repeats the content of a file: %v", err)
				}
			}
		})
	}
	// The same parameters unchanged are accepted: the refusals above are
	// caused by the one change each makes.
	if _, err := render(testParams(t, Line114), testNow); err != nil {
		t.Fatal(err)
	}
}

func TestHubAddressForms(t *testing.T) {
	for in, want := range map[string]string{
		"https://hub.example":        "https://hub.example",
		"https://hub.example/":       "https://hub.example",
		"https://hub.example:8443":   "https://hub.example:8443",
		"https://192.0.2.10:443":     "https://192.0.2.10:443",
		"https://[2001:db8::1]:8443": "https://[2001:db8::1]:8443",
	} {
		got, err := normaliseHubURL(in)
		if err != nil || got != want {
			t.Errorf("%s: %q, %v", in, got, err)
		}
	}
}

func TestLineOf(t *testing.T) {
	for v, want := range map[string]Line{"v1.13.10": Line113, "v1.13.12": Line113, "v1.14.0": Line114, "v1.14.5": Line114} {
		if got, err := LineOf(v); err != nil || got != want {
			t.Errorf("%s: %q, %v", v, got, err)
		}
	}
	for _, v := range []string{"v1.13.9", "v1.13.0", "v1.12.12", "v1.15.0", "v1.14.0-beta.0", "v1.15.0-beta.0", "1.14.5", "", "v1.14", "Talos (v1.14.5)", "v2.14.5"} {
		if got, err := LineOf(v); err == nil {
			t.Errorf("%q accepted as %s", v, got)
		}
	}
	if _, err := LineOf("v1.13.9"); err == nil || !strings.Contains(err.Error(), "GHSA-rjwj-368c-f82r") {
		t.Errorf("the refusal of 1.13.9 does not name the advisory: %v", err)
	}
}
