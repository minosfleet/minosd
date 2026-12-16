package attach

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// A hub's one-time attach link, taken by minosctl: fetched once, checked
// against what this minosctl writes itself for the same values, and applied
// as "attach --apply" applies its own material. The hub's manifest is never
// applied as it came: it is read for its values, and refused unless it is
// byte for byte what this minosctl renders from them.

// LinkTrust is how the fetch checks the hub: by the pin of its key, by a
// CA file, or, with neither, by the authorities this machine trusts.
type LinkTrust struct {
	// Pin is the pin the console shows: sha256// and the base64 of the
	// SHA-256 of the public key of the hub's certificate, as curl's
	// --pinnedpubkey takes it.
	Pin string
	// CAFile holds the authority of the hub's public address (PEM).
	CAFile string
}

var (
	pinRE       = regexp.MustCompile(`^sha256//[A-Za-z0-9+/]{43}=$`)
	linkValueRE = regexp.MustCompile(`^minosd_attach_[A-Za-z0-9_-]{43}$`)
)

// maxServedBytes bounds the answer of a fetch.
const maxServedBytes = 1 << 20

// LinkSpent says what the owner needs to know once a link was fetched:
// it cannot be fetched again.
const LinkSpent = "The link was fetched and is spent: create a new one (the console's Add cluster, or POST .../attach-links), and run the command it gives"

// CheckLink refuses an address that is not a hub's attach link, without
// quoting it: the address is a secret until it is used.
// ErrNotServedNow is a fetch the hub put off (429, 503): the link is not
// spent.
var ErrNotServedNow = errors.New("the hub did not serve the link now")

func CheckLink(raw string) error {
	u, err := url.Parse(raw)
	bad := errors.New("--link is not an attach link of a hub (https://HOST[:PORT]/attach/minosd_attach_...)")
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Host == "" {
		return bad
	}
	value, ok := strings.CutPrefix(u.EscapedPath(), "/attach/")
	if !ok || !linkValueRE.MatchString(value) {
		return bad
	}
	return nil
}

// CheckLinkTrust refuses a pin of another form, or two ways of trust.
func CheckLinkTrust(t LinkTrust) error {
	if t.Pin != "" && t.CAFile != "" {
		return errors.New("give --pin or --link-ca-file, not both")
	}
	if t.Pin != "" && !pinRE.MatchString(t.Pin) {
		return errors.New("--pin is not a pin of the form sha256//BASE64 (the console shows it)")
	}
	return nil
}

// FetchLink fetches an attach link once and returns what the hub served. No
// redirect is followed; the address is in no error. A 404 is the hub's one
// answer for a link that was used, expired, revoked or never existed.
func FetchLink(ctx context.Context, raw string, t LinkTrust) ([]byte, error) {
	if err := CheckLink(raw); err != nil {
		return nil, err
	}
	client, err := linkClient(t)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, errors.New("the attach link cannot be fetched")
	}
	return fetchServed(client, req)
}

// linkClient is the HTTP client of a link's requests: the trust given, no
// redirect.
func linkClient(t LinkTrust) (*http.Client, error) {
	if err := CheckLinkTrust(t); err != nil {
		return nil, err
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	switch {
	case t.Pin != "":
		want, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(t.Pin, "sha256//"))
		// The pin replaces the authorities, as curl's -k with
		// --pinnedpubkey does: the key of the certificate the hub shows
		// must be the pinned one.
		cfg.InsecureSkipVerify = true
		cfg.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("the hub showed no certificate")
			}
			sum := sha256.Sum256(cs.PeerCertificates[0].RawSubjectPublicKeyInfo)
			if subtle.ConstantTimeCompare(sum[:], want) != 1 {
				return errors.New("the key of the hub's certificate is not the pinned one")
			}
			return nil
		}
	case t.CAFile != "":
		pem, err := os.ReadFile(t.CAFile)
		if err != nil {
			return nil, fmt.Errorf("--link-ca-file %s cannot be read", t.CAFile)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("--link-ca-file %s holds no certificate", t.CAFile)
		}
		cfg.RootCAs = pool
	}
	return &http.Client{
		Timeout: time.Minute,
		Transport: &http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			DialContext:         (&net.Dialer{Timeout: 15 * time.Second}).DialContext,
			TLSClientConfig:     cfg,
			TLSHandshakeTimeout: 15 * time.Second,
			ForceAttemptHTTP2:   true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, nil
}

// fetchServed sends the fetch of a link and reads what the hub served.
func fetchServed(client *http.Client, req *http.Request) ([]byte, error) {
	host := req.URL.Host
	req.Header.Set("User-Agent", "minosctl")
	resp, err := client.Do(req)
	if err != nil {
		// The error of the library names the address: only its cause is
		// said, with the host.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("fetching the attach link from %s: %s. Whether the hub served it is not known: if it did, the link is spent", host, clean(err.Error()))
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, errors.New("the hub answers that there is no such attach link: it was fetched already (by anything that opened it: a chat preview, a proxy), it expired, or it was revoked. Create a new one")
	case http.StatusConflict:
		return nil, errors.New(problemDetail(resp.Body, "the attach link is claimed by another run of the attach line; create a new link"))
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		return nil, fmt.Errorf("%w (%d); the link was not used: run the command again in a minute", ErrNotServedNow, resp.StatusCode)
	default:
		return nil, fmt.Errorf("the hub answered the fetch with %d. Whether the link is spent is not known: create a new one", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxServedBytes+1))
	if err != nil || len(body) > maxServedBytes {
		clear(body)
		return nil, errors.New("the hub's answer could not be read whole. " + LinkSpent)
	}
	return body, nil
}

// servedDoc is what is read of one document of a served manifest.
type servedDoc struct {
	APIVersion string `yaml:"apiVersion"`
	Kind       string `yaml:"kind"`
	Metadata   struct {
		Name      string `yaml:"name"`
		Namespace string `yaml:"namespace"`
	} `yaml:"metadata"`
	Data map[string]string `yaml:"data"`
	Spec struct {
		Template struct {
			Spec struct {
				Containers []struct {
					Image string   `yaml:"image"`
					Args  []string `yaml:"args"`
				} `yaml:"containers"`
			} `yaml:"spec"`
		} `yaml:"template"`
	} `yaml:"spec"`
}

// errServed is the refusal of a served manifest that is not what this
// minosctl writes. It quotes nothing of it.
var errServed = errors.New("the hub served a manifest that is not exactly what this minosctl writes for the same cluster, address, CA and image: nothing of it is applied. A hub of another version than this minosctl serves another manifest: use the minosctl the hub offers for download. A hub that serves more than the attach inventory is not to be trusted. " + LinkSpent)

// ReadServed reads the values of a served manifest (the cluster, the hub's
// address, its link CA, the agent's image and the join token) and checks
// that the manifest is byte for byte the one RenderServed writes for them.
// The join token is the one secret in it; the caller clears body.
func ReadServed(body []byte) (Served, *JoinToken, error) {
	var s Served
	var token []byte
	defer func() { clear(token) }()
	dec := yaml.NewDecoder(bytes.NewReader(body))
	for {
		var d servedDoc
		if err := dec.Decode(&d); err == io.EOF {
			break
		} else if err != nil {
			return Served{}, nil, errServed
		}
		switch {
		case d.Kind == "Secret" && d.Metadata.Name == JoinTokenSecret && d.Metadata.Namespace == Namespace:
			if token != nil {
				return Served{}, nil, errServed
			}
			v, err := base64.StdEncoding.DecodeString(d.Data["token"])
			if err != nil {
				return Served{}, nil, errServed
			}
			token = v
			clear(d.Data)
		case d.Kind == "ConfigMap" && d.Metadata.Name == HubConfigMap && d.Metadata.Namespace == Namespace:
			s.HubCAPEM = []byte(d.Data["ca.crt"])
		case d.Kind == "Deployment" && d.Metadata.Name == AgentName && d.Metadata.Namespace == Namespace:
			if len(d.Spec.Template.Spec.Containers) != 1 {
				return Served{}, nil, errServed
			}
			c := d.Spec.Template.Spec.Containers[0]
			s.AgentImage = c.Image
			for _, a := range c.Args {
				if v, ok := strings.CutPrefix(a, "--hub-url="); ok {
					s.HubURL = v
				}
				if v, ok := strings.CutPrefix(a, "--cluster-id="); ok {
					s.ClusterID = v
				}
				if v, ok := strings.CutPrefix(a, "--config-import="); ok && v == ConfigImportForbidden {
					s.ConfigImport = v
				}
			}
		}
	}
	if token == nil || s.ClusterID == "" || s.HubURL == "" || s.AgentImage == "" || len(s.HubCAPEM) == 0 {
		return Served{}, nil, errServed
	}
	tok, err := NewJoinToken(token)
	if err != nil {
		return Served{}, nil, errServed
	}
	s.JoinToken = string(token)
	again, err := RenderServed(s)
	s.JoinToken = ""
	if err != nil || subtle.ConstantTimeCompare(again, body) != 1 {
		clear(again)
		return Served{}, nil, errServed
	}
	clear(again)
	return s, tok, nil
}
