package signature

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	intoto "github.com/in-toto/attestation/go/v1"
	"github.com/sigstore/sigstore-go/pkg/fulcio/certificate"
	"google.golang.org/protobuf/types/known/structpb"
)

// The real signatures of the v0.2.0-alpha.4 release, as the release
// workflow made them and the registry serves them (the referrers of each
// image, under its sha256-<hex> tag), read on 2026-12-03.
const (
	manageDigest  = "sha256:2118311df9c6d50a445eb8d939632b1aca6256670d415485c2d193341da32e0f"
	observeDigest = "sha256:ad56a971a241a0d472df164aa0acf408209eebe3de2338fc0917483cef4c14fa"
	manageBundle  = "testdata/manage-v0.2.0-alpha.4.sigstore.json"
	observeBundle = "testdata/observe-v0.2.0-alpha.4.sigstore.json"
	// The SBOM attestation of the manage image's amd64 manifest: signed by
	// the same workflow, for the same image index digest.
	sbomBundle = "testdata/manage-v0.2.0-alpha.4-sbom.sigstore.json.gz"
)

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasSuffix(path, ".gz") {
		r, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		if b, err = io.ReadAll(r); err != nil {
			t.Fatal(err)
		}
	}
	return b
}

func checker(t *testing.T) *Checker {
	t.Helper()
	c, err := New()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// The manage image's signature passes for an agent of a lower version, and
// says the signed version.
func TestTheReleasedManageSignaturePasses(t *testing.T) {
	v, refused := checker(t).Check(read(t, manageBundle), manageDigest, "v0.2.0-alpha.3")
	if refused != "" || v != "v0.2.0-alpha.4" {
		t.Fatalf("the manage image's signature: %q, refused %q", v, refused)
	}
}

// Every refusal of a real bundle, with the word it gets.
func TestTheRefusalsOfRealBundles(t *testing.T) {
	c := checker(t)
	manage, observe, sbom := read(t, manageBundle), read(t, observeBundle), read(t, sbomBundle)
	if len(sbom) <= 1<<20 {
		t.Fatalf("the SBOM bundle is %d bytes: not the attestation it should be", len(sbom))
	}
	for _, tc := range []struct {
		name, digest, own, want string
		bundle                  []byte
	}{
		{"the same version runs", manageDigest, "v0.2.0-alpha.4", NotNewer, manage},
		{"a higher version runs", manageDigest, "v0.2.0-alpha.5", NotNewer, manage},
		{"the release runs", manageDigest, "v0.2.0", NotNewer, manage},
		{"a build after the tag runs", manageDigest, "v0.2.0-alpha.4-3-gabcdef0", NotNewer, manage},
		{"a build of no version runs", manageDigest, "(devel)", OwnVersionUnknown, manage},
		{"an empty version", manageDigest, "", OwnVersionUnknown, manage},
		{"the SBOM attestation of the manage image", manageDigest, "v0.2.0-alpha.3", NotSignature, sbom},
		{"the observe image's signature for the manage digest", manageDigest, "v0.2.0-alpha.3", OtherDigest, observe},
		{"the observe image's signature for its own digest", observeDigest, "v0.2.0-alpha.3", OtherAgentImage, observe},
		{"the manage signature for the observe digest", observeDigest, "v0.2.0-alpha.3", OtherDigest, manage},
		{"no bundle", manageDigest, "v0.2.0-alpha.3", SignatureMissing, nil},
		{"not JSON", manageDigest, "v0.2.0-alpha.3", SignatureInvalid, []byte("{")},
		{"not a bundle", manageDigest, "v0.2.0-alpha.3", SignatureInvalid, []byte(`{"mediaType":"application/json"}`)},
		{"over the size bound", manageDigest, "v0.2.0-alpha.3", SignatureInvalid, append(bytes.Clone(manage), bytes.Repeat([]byte(" "), MaxBundle)...)},
		{"a digest in upper case", strings.ToUpper(manageDigest[:7]) + manageDigest[7:], "v0.2.0-alpha.3", OtherDigest, manage},
		{"a digest of another form", "sha512:" + manageDigest[7:], "v0.2.0-alpha.3", OtherDigest, manage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, refused := c.Check(tc.bundle, tc.digest, tc.own)
			if refused != tc.want {
				t.Errorf("refused %q, want %q", refused, tc.want)
			}
		})
	}
}

// editPayload changes the signed statement of a bundle and leaves its
// signature as it was.
func editPayload(t *testing.T, b []byte, edit func(st map[string]any)) []byte {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	env := doc["dsseEnvelope"].(map[string]any)
	payload, err := base64.StdEncoding.DecodeString(env["payload"].(string))
	if err != nil {
		t.Fatal(err)
	}
	var st map[string]any
	if err := json.Unmarshal(payload, &st); err != nil {
		t.Fatal(err)
	}
	edit(st)
	payload, err = json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	env["payload"] = base64.StdEncoding.EncodeToString(payload)
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func annotations(st map[string]any) map[string]any {
	return st["subject"].([]any)[0].(map[string]any)["annotations"].(map[string]any)
}

// A signed annotation edited after signing breaks the signature.
func TestAnEditedAnnotationIsRefused(t *testing.T) {
	c := checker(t)
	manage := read(t, manageBundle)
	for name, edit := range map[string]func(map[string]any){
		"version": func(st map[string]any) { annotations(st)["version"] = "v9.9.9" },
		"image":   func(st map[string]any) { annotations(st)["image"] = "minosd-agent" },
		"digest": func(st map[string]any) {
			st["subject"].([]any)[0].(map[string]any)["digest"] = map[string]any{"sha256": strings.Repeat("0", 64)}
		},
		"predicate type": func(st map[string]any) { st["predicateType"] = "https://example.com/other" },
	} {
		t.Run(name, func(t *testing.T) {
			edited := editPayload(t, manage, edit)
			if bytes.Equal(edited, manage) {
				t.Fatal("nothing was edited")
			}
			digest := manageDigest
			if name == "digest" {
				digest = "sha256:" + strings.Repeat("0", 64)
			}
			if _, refused := c.Check(edited, digest, "v0.2.0-alpha.3"); refused != SignatureInvalid {
				t.Errorf("refused %q, want %q", refused, SignatureInvalid)
			}
		})
	}
}

// rootWithout is the built-in root with one of its lists emptied.
func rootWithout(t *testing.T, key string) []byte {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(TrustedRoot(), &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc[key]; !ok {
		t.Fatalf("the trusted root has no %s", key)
	}
	doc[key] = []any{}
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A root that lacks the keys the signature needs refuses it: an agent built
// before Sigstore adds a key fails closed on a signature made with it.
func TestARootWithoutTheKeysRefuses(t *testing.T) {
	manage := read(t, manageBundle)
	for _, key := range []string{"tlogs", "timestampAuthorities", "certificateAuthorities", "ctlogs"} {
		t.Run(key, func(t *testing.T) {
			c, err := NewWithRoot(rootWithout(t, key))
			if err != nil {
				// A root the verifier cannot be made of refuses too: the
				// agent then takes no update at all.
				return
			}
			if _, refused := c.Check(manage, manageDigest, "v0.2.0-alpha.3"); refused != SignatureInvalid {
				t.Errorf("refused %q, want %q", refused, SignatureInvalid)
			}
		})
	}
	if _, err := NewWithRoot([]byte("{")); err == nil {
		t.Error("a root that does not read gives a checker")
	}
}

// A bundle that verifies and was made by another workflow, or another
// repository, is refused as not the release's: a checker that looks for
// another workflow sees the real release bundle so.
func TestAnotherSignerIsRefused(t *testing.T) {
	other, err := NewWithRoot(TrustedRoot())
	if err != nil {
		t.Fatal(err)
	}
	if err := other.withIdentity(`^https://github\.com/minosfleet/minosd/\.github/workflows/other\.yml@refs/tags/.*$`); err != nil {
		t.Fatal(err)
	}
	if _, refused := other.Check(read(t, manageBundle), manageDigest, "v0.2.0-alpha.3"); refused != SignerNotRelease {
		t.Errorf("refused %q, want %q", refused, SignerNotRelease)
	}
}

// What judge holds, on statements no real bundle carries: they could
// only be signed by the release workflow, which signs none of them.
func TestTheStatementRules(t *testing.T) {
	hexDigest := strings.TrimPrefix(manageDigest, "sha256:")
	good := func() (*intoto.Statement, *certificate.Summary) {
		notes, err := structpb.NewStruct(map[string]any{"image": ManageImage, "version": "v0.2.0-alpha.4"})
		if err != nil {
			t.Fatal(err)
		}
		st := &intoto.Statement{Type: statementType, PredicateType: SignPredicate,
			Subject: []*intoto.ResourceDescriptor{{Digest: map[string]string{"sha256": hexDigest}, Annotations: notes}}}
		cert := &certificate.Summary{SubjectAlternativeName: Workflow + "v0.2.0-alpha.4"}
		cert.Issuer, cert.SourceRepositoryURI, cert.SourceRepositoryRef = Issuer, Repository, "refs/tags/v0.2.0-alpha.4"
		cert.SourceRepositoryIdentifier, cert.SourceRepositoryOwnerIdentifier = RepositoryID, OwnerID
		return st, cert
	}
	st0, cert0 := good()
	if v, refused := judge(st0, cert0, hexDigest, "v0.2.0-alpha.3"); refused != "" || v != "v0.2.0-alpha.4" {
		t.Fatalf("the good statement: %q %q", v, refused)
	}
	for _, tc := range []struct {
		name string
		edit func(*intoto.Statement, *certificate.Summary)
		want string
	}{
		{"no statement", nil, NotSignature},
		{"another statement type", func(st *intoto.Statement, _ *certificate.Summary) { st.Type = "https://in-toto.io/Statement/v0.1" }, NotSignature},
		{"an SBOM", func(st *intoto.Statement, _ *certificate.Summary) { st.PredicateType = "https://spdx.dev/Document" }, NotSignature},
		{"two subjects", func(st *intoto.Statement, _ *certificate.Summary) { st.Subject = append(st.Subject, st.Subject[0]) }, OtherDigest},
		{"no subject", func(st *intoto.Statement, _ *certificate.Summary) { st.Subject = nil }, OtherDigest},
		{"two digests", func(st *intoto.Statement, _ *certificate.Summary) { st.Subject[0].Digest["sha512"] = "00" }, OtherDigest},
		{"another digest", func(st *intoto.Statement, _ *certificate.Summary) {
			st.Subject[0].Digest["sha256"] = strings.Repeat("0", 64)
		}, OtherDigest},
		{"no image", func(st *intoto.Statement, _ *certificate.Summary) { delete(st.Subject[0].Annotations.Fields, "image") }, OtherAgentImage},
		{"the observe image", func(st *intoto.Statement, _ *certificate.Summary) {
			st.Subject[0].Annotations.Fields["image"] = structpb.NewStringValue("minosd-agent")
		}, OtherAgentImage},
		{"a registry path", func(st *intoto.Statement, _ *certificate.Summary) {
			st.Subject[0].Annotations.Fields["image"] = structpb.NewStringValue("ghcr.io/minosfleet/" + ManageImage)
		}, OtherAgentImage},
		{"no certificate", func(_ *intoto.Statement, c *certificate.Summary) { *c = certificate.Summary{} }, SignerNotRelease},
		{"a branch", func(_ *intoto.Statement, c *certificate.Summary) {
			c.SubjectAlternativeName = strings.TrimSuffix(Workflow, "tags/") + "heads/main"
		}, SignerNotRelease},
		{"a tag that is no release", func(_ *intoto.Statement, c *certificate.Summary) {
			c.SubjectAlternativeName, c.SourceRepositoryRef = Workflow+"latest", "refs/tags/latest"
		}, SignerNotRelease},
		{"another issuer", func(_ *intoto.Statement, c *certificate.Summary) { c.Issuer = "https://accounts.example.com" }, SignerNotRelease},
		{"another source repository", func(_ *intoto.Statement, c *certificate.Summary) {
			c.SourceRepositoryURI = "https://github.com/someone/minosd"
		}, SignerNotRelease},
		{"another source ref", func(_ *intoto.Statement, c *certificate.Summary) { c.SourceRepositoryRef = "refs/tags/v9.0.0" }, SignerNotRelease},
		// The same names under another repository, after a rename or a
		// transfer of the name.
		{"another repository behind the name", func(_ *intoto.Statement, c *certificate.Summary) {
			c.SourceRepositoryIdentifier = "1"
		}, SignerNotRelease},
		{"another owner behind the name", func(_ *intoto.Statement, c *certificate.Summary) {
			c.SourceRepositoryOwnerIdentifier = "1"
		}, SignerNotRelease},
		{"a signed tag that is no semantic version", func(st *intoto.Statement, c *certificate.Summary) {
			c.SubjectAlternativeName, c.SourceRepositoryRef = Workflow+"v9.0.0-rc.01", "refs/tags/v9.0.0-rc.01"
			st.Subject[0].Annotations.Fields["version"] = structpb.NewStringValue("v9.0.0-rc.01")
		}, SignerNotRelease},
		{"no signed version", func(st *intoto.Statement, _ *certificate.Summary) {
			delete(st.Subject[0].Annotations.Fields, "version")
		}, VersionNotSigned},
		{"a signed version that is not the tag", func(st *intoto.Statement, _ *certificate.Summary) {
			st.Subject[0].Annotations.Fields["version"] = structpb.NewStringValue("v9.9.9")
		}, VersionNotSigned},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, cert := good()
			if tc.edit == nil {
				st = nil
			} else {
				tc.edit(st, cert)
			}
			if _, refused := judge(st, cert, hexDigest, "v0.2.0-alpha.3"); refused != tc.want {
				t.Errorf("refused %q, want %q", refused, tc.want)
			}
		})
	}
	// No downgrade and no sideways move, in the order of semantic versions.
	for own, want := range map[string]string{
		"v0.2.0-alpha.3": "", "v0.1.9": "", "v0.2.0-alpha.10": NotNewer, "v0.2.0-beta.1": NotNewer,
		"v0.2.0-alpha.4": NotNewer, "v1.0.0": NotNewer, "0.2.0-alpha.3": OwnVersionUnknown, "v0.2.0-alpha.3+build": OwnVersionUnknown,
		// Not a semantic version (a leading zero in a numeric
		// identifier), which sorts below every valid one: never a pass.
		"v9.0.0-rc.01": OwnVersionUnknown,
	} {
		st, cert := good()
		if _, refused := judge(st, cert, hexDigest, own); refused != want {
			t.Errorf("own version %s: refused %q, want %q", own, refused, want)
		}
	}
}

// The built-in root is the file recorded with its SHA-256, which make
// agent-trusted-root writes together.
func TestTheBuiltInRootIsTheRecordedOne(t *testing.T) {
	line, err := os.ReadFile("trusted_root.json.sha256")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(TrustedRoot())
	if want := hex.EncodeToString(sum[:]) + "  trusted_root.json\n"; string(line) != want {
		t.Fatalf("trusted_root.json.sha256 says %q; the built-in root is %q", line, want)
	}
}

// failing refuses every request and every dial and counts them.
type failing struct{ calls *int }

func (f failing) RoundTrip(*http.Request) (*http.Response, error) {
	*f.calls++
	return nil, errors.New("no network in this test")
}

// The check makes no network call: sigstore-go links an HTTP client (its
// TUF and Rekor clients), and the verify path does not use it.
func TestTheCheckMakesNoNetworkCall(t *testing.T) {
	calls := 0
	transport, client, resolver := http.DefaultTransport, http.DefaultClient, net.DefaultResolver
	t.Cleanup(func() { http.DefaultTransport, http.DefaultClient, net.DefaultResolver = transport, client, resolver })
	http.DefaultTransport = failing{&calls}
	http.DefaultClient = &http.Client{Transport: failing{&calls}}
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		calls++
		return nil, errors.New("no network in this test")
	}}
	c := checker(t)
	if _, refused := c.Check(read(t, manageBundle), manageDigest, "v0.2.0-alpha.3"); refused != "" {
		t.Fatalf("refused %q", refused)
	}
	if _, refused := c.Check(read(t, observeBundle), manageDigest, "v0.2.0-alpha.3"); refused == "" {
		t.Fatal("the observe bundle passed")
	}
	if calls != 0 {
		t.Errorf("the check made %d network calls", calls)
	}
}

// The list of words is closed, and each is a word the hub takes.
func TestTheRefusalsAreWords(t *testing.T) {
	seen := map[string]bool{}
	for _, w := range Refusals {
		if seen[w] || w == "" || strings.ContainsAny(w, " .-_") {
			t.Errorf("refusal %q", w)
		}
		seen[w] = true
	}
	if !slices.Contains(Refusals, NotNewer) || len(Refusals) != 9 {
		t.Errorf("the refusals: %v", Refusals)
	}
}
