package attach

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// servedToken stands in for a join token value in the served manifest.
const servedToken = "minosd_join_SERVEDservedSERVEDservedSERVEDserved0123456"

func servedParams(t *testing.T) Served {
	t.Helper()
	ca, err := os.ReadFile("testdata/hub-ca.pem")
	if err != nil {
		t.Fatal(err)
	}
	return Served{ClusterID: "c-7f3a9d2e", HubURL: "https://hub.example:8443", HubCAPEM: ca, AgentImage: testImage, JoinToken: servedToken}
}

// TestServedIsWhatMinosctlWrites holds the manifest behind a one-time link
// to what `minosctl attach` writes for the same cluster, address, CA and
// image: namespace.yaml and agent.yaml byte for byte, with the join token
// Secret between them in the form minosctl's steps give it.
func TestServedIsWhatMinosctlWrites(t *testing.T) {
	s := servedParams(t)
	got, err := renderServed(s, testNow)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range Lines {
		p := testParams(t, line)
		p.ClusterID, p.HubURL, p.AgentImage = s.ClusterID, s.HubURL, s.AgentImage
		m, err := render(p, testNow)
		if err != nil {
			t.Fatal(err)
		}
		// The three comment lines that say where the stream comes from.
		_, rest, ok := bytes.Cut(got, []byte("-f -\n"))
		if !ok {
			t.Fatalf("the served manifest does not start with its comment:\n%s", got)
		}
		ns, rest, ok := bytes.Cut(rest, []byte("---\n"))
		if !ok || !bytes.Equal(ns, m.file(FileNamespace)) {
			t.Errorf("Talos %s: the namespace differs from namespace.yaml:\n%s\n---- want\n%s", line, ns, m.file(FileNamespace))
		}
		secret, agent, ok := bytes.Cut(rest, []byte("---\n"))
		if !ok || !bytes.Equal(agent, m.file(FileAgent)) {
			t.Errorf("Talos %s: the agent's objects differ from agent.yaml", line)
		}
		checkServedSecret(t, secret)
	}

	// Every document of the stream is YAML, and the stream holds the
	// namespace, the Secret and every object of agent.yaml, in that order.
	dec := yaml.NewDecoder(bytes.NewReader(got))
	var kinds, outside []string
	for {
		var doc struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Name      string `yaml:"name"`
				Namespace string `yaml:"namespace"`
			} `yaml:"metadata"`
		}
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("the served manifest is not a YAML stream: %v", err)
		}
		kinds = append(kinds, doc.Kind+"/"+doc.Metadata.Name)
		if doc.Metadata.Namespace == OutsideNamespace || clusterScoped("rbac.authorization.k8s.io/v1", doc.Kind) {
			outside = append(outside, doc.Kind+"/"+doc.Metadata.Name)
		}
	}
	// The link creates what minosctl creates outside the namespace too: the
	// agent's Role and RoleBinding in kube-system and its ClusterRole and
	// ClusterRoleBinding, and nothing else outside.
	var wantOutside []string
	for _, o := range Outside {
		wantOutside = append(wantOutside, o.Kind+"/"+o.Name)
	}
	slices.Sort(outside)
	slices.Sort(wantOutside)
	if !slices.Equal(outside, wantOutside) {
		t.Errorf("the served manifest creates %v outside the namespace, want %v", outside, wantOutside)
	}
	if len(kinds) < 3 || kinds[0] != "Namespace/"+Namespace || kinds[1] != "Secret/"+JoinTokenSecret || kinds[len(kinds)-1] != "Deployment/"+AgentName {
		t.Errorf("the documents of the served manifest: %v", kinds)
	}
}

// checkServedSecret: the Secret is the one `kubectl create secret generic
// --from-file=token=<file>` and `kubectl label` make in minosctl's steps, to
// the byte: nothing more (no annotation, finalizer or immutable), nothing
// less.
func checkServedSecret(t *testing.T, doc []byte) {
	t.Helper()
	want := "# The join token: single use, and spent by the agent's first enrolment.\n" +
		"apiVersion: v1\n" +
		"kind: Secret\n" +
		"metadata:\n" +
		"  name: minosd-agent-join-token\n" +
		"  namespace: minosd-system\n" +
		"  labels:\n" +
		"    app.kubernetes.io/part-of: minosd\n" +
		"    app.kubernetes.io/managed-by: minosctl\n" +
		"type: Opaque\n" +
		"data:\n" +
		"  token: " + base64.StdEncoding.EncodeToString([]byte(servedToken)) + "\n"
	if string(doc) != want {
		t.Errorf("the join token Secret is not minosctl's:\n%s", strings.ReplaceAll(string(doc), base64.StdEncoding.EncodeToString([]byte(servedToken)), "<token>"))
	}
}

// TestServedRefusesWhatItCannotPlace: every value is checked as Render
// checks it, and no refusal quotes the join token.
func TestServedRefusesWhatItCannotPlace(t *testing.T) {
	for name, change := range map[string]func(s *Served){
		"an image without a digest":  func(s *Served) { s.AgentImage = "registry.example/minosd/minosd-agent:v0.1.0" },
		"an address with a path":     func(s *Served) { s.HubURL = "https://hub.example:8443/x" },
		"a cluster id with a slash":  func(s *Served) { s.ClusterID = "a/b" },
		"a key in the place of a CA": func(s *Served) { s.HubCAPEM = []byte("-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n") },
		"no CA":                      func(s *Served) { s.HubCAPEM = nil },
		"a token with a newline":     func(s *Served) { s.JoinToken = servedToken + "\nkind: Pod" },
		"a token with a quote":       func(s *Served) { s.JoinToken = servedToken + `"` },
		"an empty token":             func(s *Served) { s.JoinToken = "" },
		"a token longer than a file": func(s *Served) { s.JoinToken = strings.Repeat("a", 1025) },
	} {
		t.Run(name, func(t *testing.T) {
			s := servedParams(t)
			change(&s)
			out, err := renderServed(s, testNow)
			if err == nil {
				t.Fatalf("rendered:\n%s", out)
			}
			if strings.Contains(err.Error(), "SERVEDserved") {
				t.Errorf("the refusal quotes the token: %v", err)
			}
		})
	}
}

// TestAttachPatchIsTheWrittenFile: the patch the hub hands to the console is
// the file minosctl writes for the line.
func TestAttachPatchIsTheWrittenFile(t *testing.T) {
	for _, line := range Lines {
		m, err := render(testParams(t, line), testNow)
		if err != nil {
			t.Fatal(err)
		}
		got, err := AttachPatch(line)
		if err != nil || !bytes.Equal(got, m.file(FileAttachPatch)) {
			t.Errorf("Talos %s: %v\n%s", line, err, got)
		}
		// The console shows it inside single quotes on a command line.
		if bytes.ContainsRune(got, '\'') {
			t.Errorf("Talos %s: the patch holds a single quote", line)
		}
	}
	if _, err := AttachPatch("1.12"); err == nil {
		t.Error("a patch for a line that is not supported")
	}
}
