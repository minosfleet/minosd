package attach

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"text/template"
	"time"
)

// Served is what the hub needs to serve the agent's manifest of one cluster
// once, behind a one-time link: the same objects `minosctl attach` writes
// into namespace.yaml and agent.yaml, from the same templates, and the join
// token Secret that minosctl's steps create from the owner's file, here with
// the value inside.
type Served struct {
	// ClusterID is the hub's identifier of the cluster.
	ClusterID string
	// HubURL is the address the agent dials, https://host[:port].
	HubURL string
	// HubCAPEM is the hub's link CA certificate (PEM, one or more). It is
	// public.
	HubCAPEM []byte
	// AgentImage is the agent's image, pinned by digest.
	AgentImage string
	// JoinToken is the value of a join token. It is a secret: it is placed
	// in the Secret of the manifest and nowhere else, and no error of this
	// file quotes it.
	JoinToken string
	// ConfigImport is the setting of config imports the Deployment says:
	// ConfigImportForbidden, or empty for allowed.
	ConfigImport string
}

// tokenValueRE is what a join token value may hold to be placed in a
// manifest: the characters the hub's values are made of, and at most as many
// as the agent reads from its file.
var tokenValueRE = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// ValidAgentImage reports whether image is pinned by digest in the form
// attach accepts, with the same rule minosctl applies.
func ValidAgentImage(image string) error {
	if len(image) > 512 || !imageRE.MatchString(image) {
		return errors.New("the agent image must be pinned by digest: registry/name[:tag]@sha256:<64 hex digits>, in lower case")
	}
	return nil
}

// CheckHubCA reports whether pem holds only certificates of CAs that are
// valid now, as a served manifest needs; the error never quotes it.
func CheckHubCA(pem []byte) error {
	_, err := caPEM(pem, time.Now(), "the hub's link CA certificate")
	return err
}

// AttachPatch returns the Talos patch that switches the feature on for a
// line: the file talos-attach-patch.yaml that `minosctl attach` writes for
// it. It holds no secret.
func AttachPatch(line Line) ([]byte, error) {
	if _, err := ParseLine(string(line)); err != nil {
		return nil, err
	}
	return templates.ReadFile("templates/talos-attach-patch-" + string(line) + ".yaml")
}

// RenderServed returns the manifest the hub serves behind a one-time link:
// one YAML stream with the namespace, the join token Secret and the objects
// of agent.yaml, in the order in which `kubectl apply --server-side -f -`
// can create them. The objects other than the Secret are byte for byte the
// ones Render writes for the same cluster, address, CA and image.
//
// The stream holds the join token's value. The caller writes it to the one
// response that delivers it and keeps no copy.
func RenderServed(s Served) ([]byte, error) {
	return renderServed(s, time.Now())
}

func renderServed(s Served, now time.Time) ([]byte, error) {
	if !clusterIDRE.MatchString(s.ClusterID) {
		return nil, errors.New("the cluster id must be 1 to 64 characters of A-Z a-z 0-9 . _ -")
	}
	hubURL, err := normaliseHubURL(s.HubURL)
	if err != nil {
		return nil, err
	}
	if err := ValidAgentImage(s.AgentImage); err != nil {
		return nil, err
	}
	ca, err := caPEM(s.HubCAPEM, now, "the hub's link CA certificate")
	if err != nil {
		return nil, err
	}
	if len(s.JoinToken) > maxTokenFileBytes || !tokenValueRE.MatchString(s.JoinToken) {
		return nil, errors.New("the join token is not of a form that can be placed in a manifest")
	}
	if s.ConfigImport != "" && s.ConfigImport != ConfigImportAllowed && s.ConfigImport != ConfigImportForbidden {
		return nil, errors.New("the setting of config imports is allowed or forbidden")
	}
	m := &material{ClusterID: s.ClusterID, HubURL: hubURL, HubCAPEM: ca, AgentImage: s.AgentImage, Line: Lines[len(Lines)-1], ConfigImport: s.ConfigImport}
	namespace, err := renderTemplate("namespace.yaml.tmpl", m)
	if err != nil {
		return nil, err
	}
	agent, err := renderTemplate("agent.yaml.tmpl", m)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "# Served once by the minosd hub for the cluster %s: the objects `minosctl attach`\n", s.ClusterID)
	b.WriteString("# writes for it, and the join token Secret with its value. Apply it with\n")
	b.WriteString("# kubectl apply --server-side --field-manager=minosctl -f -\n")
	b.Write(namespace)
	b.WriteString("---\n")
	b.Write(joinTokenSecret(s.JoinToken))
	b.WriteString("---\n")
	b.Write(agent)
	return b.Bytes(), nil
}

// joinTokenSecret is the Secret that minosctl's steps make with `kubectl
// create secret generic --from-file=token=<file>` and then label with
// attach's two labels: the same name, namespace, type, key and labels.
func joinTokenSecret(value string) []byte {
	var b bytes.Buffer
	b.WriteString("# The join token: single use, and spent by the agent's first enrolment.\n")
	b.WriteString("apiVersion: v1\n")
	b.WriteString("kind: Secret\n")
	b.WriteString("metadata:\n")
	b.WriteString("  name: " + JoinTokenSecret + "\n")
	b.WriteString("  namespace: " + Namespace + "\n")
	b.WriteString("  labels:\n")
	b.WriteString("    " + LabelPartOf + ": " + PartOf + "\n")
	b.WriteString("    " + LabelManagedBy + ": " + ManagedBy + "\n")
	b.WriteString("type: Opaque\n")
	b.WriteString("data:\n")
	b.WriteString("  token: " + base64.StdEncoding.EncodeToString([]byte(value)) + "\n")
	return b.Bytes()
}

// renderTemplate renders one template of the material.
func renderTemplate(source string, m *material) ([]byte, error) {
	src, err := templates.ReadFile("templates/" + source)
	if err != nil {
		return nil, fmt.Errorf("attach: no template %s", source)
	}
	t, err := newTemplate(source, src)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	if err := t.Execute(&b, m); err != nil {
		return nil, fmt.Errorf("attach: template %s: %w", source, err)
	}
	return b.Bytes(), nil
}

// newTemplate parses a template as Render does.
func newTemplate(name string, src []byte) (*template.Template, error) {
	t, err := template.New(name).Funcs(funcs).Option("missingkey=error").Parse(string(src))
	if err != nil {
		return nil, fmt.Errorf("attach: template %s: %w", name, err)
	}
	// The agent's Deployment, defined once for agent.yaml and manage.yaml.
	dep, err := templates.ReadFile("templates/deployment.tmpl")
	if err != nil {
		return nil, errors.New("attach: no template for the agent's Deployment")
	}
	if t, err = t.Parse(string(dep)); err != nil {
		return nil, fmt.Errorf("attach: template deployment.tmpl: %w", err)
	}
	return t, nil
}
