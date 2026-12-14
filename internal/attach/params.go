package attach

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/agentimage"
)

// Params is what the owner gives to attach one cluster.
type Params struct {
	// ClusterID is the hub's identifier of the cluster.
	ClusterID string
	// HubURL is the address the agent dials, https://host[:port].
	HubURL string
	// HubCAFile holds the hub's link CA certificate (PEM, one or more). The
	// agent trusts this and nothing else for the hub. It is public.
	HubCAFile string
	// HubCAPEM is the same certificate given as its content, instead of a
	// file: what a hub's one-time link serves. One of the two is given.
	HubCAPEM []byte
	// JoinTokenFile holds the join token. Rendering only names it; an
	// attach that changes the cluster reads the value it applies in one
	// open and checks its form (readTokenFile) before anything changes.
	JoinTokenFile string
	// JoinToken is the join token given by value, instead of a file: only
	// "attach --apply" can take it, and only through the runner's Feed.
	// Exactly one of JoinTokenFile and JoinToken is given.
	JoinToken *JoinToken
	// AgentImage is the agent's image, pinned by digest.
	AgentImage string
	// AgentManageImage is the image of the agent's manage mode, pinned by
	// digest. Optional: given, attach also writes manage.yaml, the switch
	// to the manage mode, which it never applies.
	AgentManageImage string
	// Line is the Talos line of the cluster's control plane.
	Line Line
	// ConfigImport is the owner's setting of config imports written into
	// agent.yaml: ConfigImportAllowed, ConfigImportForbidden, or empty
	// for allowed.
	ConfigImport string
}

const (
	maxCAFileBytes    = 64 << 10
	maxCACertificates = 8
	// The agent refuses a token file above this size.
	maxTokenFileBytes = 1024
)

var (
	// The form the agent link accepts for a cluster identifier.
	clusterIDRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	hubHostRE   = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`)
	hubIPv6RE   = regexp.MustCompile(`^[0-9A-Fa-f:.]{2,45}$`)
	hubPortRE   = regexp.MustCompile(`^[1-9][0-9]{0,4}$`)
	// registry[:port]/path[/path...][:tag]@sha256:<64 hex>. The tag is
	// allowed for the reader; the digest is what is pulled. The one form
	// of the agent's image, which the agent holds an update to as well.
	imageRE = agentimage.RE
)

// material is a validated Params: every value in it is safe to place in a
// manifest as it is.
type material struct {
	ClusterID     string
	HubURL        string
	HubCAPEM      string
	JoinTokenFile string // absolute path; empty when the token is given by value
	AgentImage    string
	Line          Line
	// AgentManageImage is the manage mode's image; empty: no manage.yaml.
	AgentManageImage string
	// ManageMode is true only while manage.yaml's Deployment is written.
	ManageMode bool
	// ConfigImport is the owner's setting of config imports the agent's
	// Deployment says, ConfigImportAllowed or ConfigImportForbidden;
	// empty: allowed, as a Deployment of an earlier attach without it.
	ConfigImport string
}

// The owner's setting of config imports, an argument of the agent's
// Deployment: the agent reads the machines' configurations for an
// operator's import, or the owner forbade it.
const (
	ConfigImportAllowed   = "allowed"
	ConfigImportForbidden = "forbidden"
)

// ImportSetting is the setting the Deployment is written with.
func (m *material) ImportSetting() string {
	if m.ConfigImport == "" {
		return ConfigImportAllowed
	}
	return m.ConfigImport
}

// manage is the material of manage.yaml: the same, with the manage image
// and the manage mode.
func (m *material) manage() *material {
	c := *m
	c.AgentImage, c.ManageMode = m.AgentManageImage, true
	return &c
}

// validate checks every value of p and reads the CA file. It refuses what it
// cannot place in a manifest without a doubt; no error quotes a file's
// content.
func (p Params) validate(now time.Time) (*material, error) {
	if !clusterIDRE.MatchString(p.ClusterID) {
		return nil, errors.New("the cluster id must be 1 to 64 characters of A-Z a-z 0-9 . _ -")
	}
	hubURL, err := normaliseHubURL(p.HubURL)
	if err != nil {
		return nil, err
	}
	if len(p.AgentImage) > 512 || !imageRE.MatchString(p.AgentImage) {
		return nil, errors.New("the agent image must be pinned by digest: registry/name[:tag]@sha256:<64 hex digits>, in lower case")
	}
	if p.AgentManageImage != "" && (len(p.AgentManageImage) > 512 || !imageRE.MatchString(p.AgentManageImage)) {
		return nil, errors.New("the agent's manage image must be pinned by digest: registry/name[:tag]@sha256:<64 hex digits>, in lower case")
	}
	if p.AgentManageImage != "" && p.AgentManageImage == p.AgentImage {
		return nil, errors.New("the agent's manage image is the agent's image: the image of the observe mode holds no manage mode")
	}
	if _, err := ParseLine(string(p.Line)); err != nil {
		return nil, err
	}
	var ca string
	var err2 error
	switch {
	case p.HubCAPEM != nil && p.HubCAFile != "":
		return nil, errors.New("give the hub's CA certificate one way: a file or its content, not both")
	case p.HubCAPEM != nil:
		ca, err2 = caPEM(p.HubCAPEM, now, "the hub's link CA certificate")
	default:
		ca, err2 = readCAFile(p.HubCAFile, now)
	}
	if err2 != nil {
		return nil, err2
	}
	if p.ConfigImport != "" && p.ConfigImport != ConfigImportAllowed && p.ConfigImport != ConfigImportForbidden {
		return nil, fmt.Errorf("%q is not a setting of config imports (%s or %s)", p.ConfigImport, ConfigImportAllowed, ConfigImportForbidden)
	}
	token := ""
	switch {
	case p.JoinToken != nil && p.JoinTokenFile != "":
		return nil, errors.New("give the join token one way: a file or its value, not both")
	case p.JoinToken != nil:
		if len(p.JoinToken.v) == 0 {
			return nil, errors.New("the join token given by value is empty")
		}
	default:
		if token, err = checkTokenFile(p.JoinTokenFile); err != nil {
			return nil, err
		}
	}
	return &material{
		ClusterID: p.ClusterID, HubURL: hubURL, HubCAPEM: ca,
		JoinTokenFile: token, AgentImage: p.AgentImage, Line: p.Line,
		AgentManageImage: p.AgentManageImage, ConfigImport: p.ConfigImport,
	}, nil
}

// normaliseHubURL accepts https://host[:port] and nothing more: no path, no
// query, no user. The agent refuses anything that is not https.
func normaliseHubURL(s string) (string, error) {
	bad := errors.New("the hub address must be https://host[:port], with nothing after it")
	if len(s) > 300 {
		return "", bad
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", bad
	}
	if u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || u.RawFragment != "" || (u.Path != "" && u.Path != "/") {
		return "", bad
	}
	host, port := u.Hostname(), u.Port()
	if port != "" {
		if n, err := strconv.Atoi(port); err != nil || !hubPortRE.MatchString(port) || n > 65535 {
			return "", bad
		}
	}
	if port == "" && strings.HasSuffix(u.Host, ":") {
		return "", bad
	}
	switch {
	case strings.HasPrefix(u.Host, "["):
		if !hubIPv6RE.MatchString(host) {
			return "", bad
		}
		host = "[" + host + "]"
	case len(host) > 253 || !hubHostRE.MatchString(host):
		return "", bad
	}
	if port != "" {
		host += ":" + port
	}
	return "https://" + host, nil
}

// readCAFile returns the certificates of the file, encoded again by us. It
// refuses anything that is not a certificate of a CA that is valid now, so
// that a key given by mistake never reaches a manifest.
func readCAFile(path string, now time.Time) (string, error) {
	if path == "" {
		return "", errors.New("a file with the hub's CA certificate is required")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("the hub CA file %s cannot be opened", path)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxCAFileBytes+1))
	if err != nil || len(data) > maxCAFileBytes {
		return "", fmt.Errorf("the hub CA file %s cannot be read or is larger than %d bytes", path, maxCAFileBytes)
	}
	return caPEM(data, now, "the hub CA file "+path)
}

// caPEM returns the certificates of data, encoded again by us. It refuses
// anything that is not a certificate of a CA that is valid now, so that a
// key given by mistake never reaches a manifest. what names the source in
// the errors; no error quotes the content.
func caPEM(data []byte, now time.Time, what string) (string, error) {
	var out strings.Builder
	n := 0
	for {
		block, rest := pem.Decode(data)
		if block == nil {
			if strings.TrimSpace(string(data)) != "" {
				return "", fmt.Errorf("%s holds something that is not a PEM certificate", what)
			}
			break
		}
		data = rest
		if block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			return "", fmt.Errorf("%s holds a PEM block that is not a plain certificate; it must hold CA certificates only, never a key", what)
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return "", fmt.Errorf("%s holds a certificate that cannot be parsed", what)
		}
		if !cert.BasicConstraintsValid || !cert.IsCA {
			return "", fmt.Errorf("%s holds a certificate that is not a CA", what)
		}
		if now.Before(cert.NotBefore) || now.After(cert.NotAfter) {
			return "", fmt.Errorf("%s holds a certificate that is not valid now (valid %s to %s)", what,
				cert.NotBefore.UTC().Format(time.RFC3339), cert.NotAfter.UTC().Format(time.RFC3339))
		}
		n++
		if n > maxCACertificates {
			return "", fmt.Errorf("%s holds more than %d certificates", what, maxCACertificates)
		}
		out.Write(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: block.Bytes}))
	}
	if n == 0 {
		return "", fmt.Errorf("%s holds no certificate", what)
	}
	return out.String(), nil
}

// checkTokenFile looks at the join token file from the outside (it is not
// opened) and returns its absolute path.
func checkTokenFile(path string) (string, error) {
	if path == "" {
		return "", errors.New("a file with the join token is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("the join token file %s: its path cannot be resolved", path)
	}
	// kubectl splits key=path at "="; a control character would break the
	// written steps.
	for _, r := range abs {
		if r == '=' || r < 0x20 || r == 0x7f {
			return "", errors.New("the path of the join token file must not contain '=' or control characters")
		}
	}
	fi, err := os.Lstat(abs)
	if err != nil {
		return "", fmt.Errorf("the join token file %s does not exist or cannot be examined", abs)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("the join token file %s must be a regular file, not a link or a directory", abs)
	}
	// Group or others may read nothing of it: it is a secret, and a group
	// on a shared machine is more people than the owner.
	if fi.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("the join token file %s has mode %04o: others than you may read or change it, and it holds a secret. Run: chmod 600 %s (or, with --apply, pass the token on standard input with --join-token -)",
			abs, fi.Mode().Perm(), shellQuote(abs))
	}
	if fi.Size() == 0 || fi.Size() > maxTokenFileBytes {
		return "", fmt.Errorf("the join token file %s must hold 1 to %d bytes", abs, maxTokenFileBytes)
	}
	return abs, nil
}
