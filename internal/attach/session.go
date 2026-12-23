package attach

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// LinkEnv is where the attach line gives minosctl the link: an environment
// variable, not an argument, which every user of the machine could read.
const LinkEnv = "MINOSD_ATTACH_LINK"

// A LinkSession is one run's way to its link: the link is claimed for the
// run's key first, then fetched and reported on with requests signed by
// that key. Nothing of the key leaves the process.
type LinkSession struct {
	link   *url.URL
	client *http.Client
	run    *Run
	now    func() time.Time
}

// Claimed is the hub's answer to a claim: what the run attaches to.
type Claimed struct {
	LinkID      string `json:"linkId"`
	ClusterID   string `json:"clusterId"`
	ClusterName string `json:"clusterName"`
	HubVersion  string `json:"hubVersion"`
	// AgentManageImage is the hub's manage image, "" for none: checked
	// like any image the hub names before it is used.
	AgentManageImage string `json:"agentManageImage,omitempty"`
	// KubernetesCA names the cluster the record's agent was in
	// (clusterca); empty when the hub does not know it.
	KubernetesCA []string `json:"kubernetesCa,omitempty"`
}

// Steps a run reports, as the hub's contract names them.
const (
	StepClusterChecked   = "clusterChecked"
	StepAwaitingYes      = "awaitingYes"
	StepTalosAccessOn    = "talosAccessOn"
	StepManifestApplied  = "manifestApplied"
	StepModeSet          = "modeSet"
	StepStopped          = "stopped"
	maxClaimAnswerBytes  = 4 << 10
	maxProblemDetailRead = 4 << 10
)

// Progress is one step a run reports: counts and versions, nothing of a
// file, a path or a name in the cluster.
type Progress struct {
	Step              string `json:"step"`
	Machines          int    `json:"machines,omitempty"`
	TalosVersion      string `json:"talosVersion,omitempty"`
	KubernetesVersion string `json:"kubernetesVersion,omitempty"`
	Mode              string `json:"mode,omitempty"`
}

var (
	claimedIDRE   = regexp.MustCompile(`^[a-z]{1,8}-[0-9a-f]{8,64}$`)
	clusterNameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	// The hub's version is shown, not acted on: a build's own may be
	// anything git describes, "(devel)", or empty.
	hubVersionRE = regexp.MustCompile(`^[0-9A-Za-z.+()-]{0,64}$`)
)

// OpenLink checks a link and its trust and makes the run's key. It sends
// nothing.
func OpenLink(raw string, t LinkTrust) (*LinkSession, error) {
	if err := CheckLink(raw); err != nil {
		return nil, err
	}
	client, err := linkClient(t)
	if err != nil {
		return nil, err
	}
	run, err := NewRun()
	if err != nil {
		return nil, err
	}
	u, _ := url.Parse(raw)
	return &LinkSession{link: u, client: client, run: run, now: time.Now}, nil
}

// Hub is the host of the link's hub, as messages name it.
func (s *LinkSession) Hub() string { return s.link.Host }

func (s *LinkSession) request(ctx context.Context, method, suffix string, body []byte) (*http.Request, error) {
	u := *s.link
	u.Path += suffix
	u.RawPath = ""
	if s.link.RawPath != "" {
		u.RawPath = s.link.RawPath + suffix
	}
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), r)
	if err != nil {
		return nil, errors.New("the attach link cannot be fetched")
	}
	req.Header.Set("User-Agent", "minosctl")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	s.run.Sign(req, body, s.now())
	return req, nil
}

// Claim claims the link for this run. host is the name this machine gives
// itself, shown in the hub's panel. Nothing is spent: the link can still be
// fetched by this run only.
func (s *LinkSession) Claim(ctx context.Context, host string) (Claimed, error) {
	body, _ := json.Marshal(map[string]string{"publicKey": s.run.PublicKey(), "host": host})
	req, err := s.request(ctx, http.MethodPost, "/claim", body)
	if err != nil {
		return Claimed{}, err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return Claimed{}, fmt.Errorf("claiming the attach link at %s: %s; nothing was changed, run the line again", s.Hub(), clean(err.Error()))
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return Claimed{}, errors.New("the hub answers that there is no such attach link: it was used, it expired, or a newer link replaced it. Create a new one in the hub's Attach panel")
	case http.StatusConflict:
		return Claimed{}, errors.New(problemDetail(resp.Body, "the attach link is claimed by another run of the attach line; create a new link"))
	case http.StatusBadRequest:
		return Claimed{}, errors.New(problemDetail(resp.Body, "the hub did not take the claim (400); nothing was changed"))
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		return Claimed{}, fmt.Errorf("the hub did not take the claim now (%d); nothing was changed: run the line again in a minute", resp.StatusCode)
	default:
		return Claimed{}, fmt.Errorf("the hub answered the claim with %d; nothing was changed", resp.StatusCode)
	}
	var c Claimed
	dec := json.NewDecoder(io.LimitReader(resp.Body, maxClaimAnswerBytes))
	if err := dec.Decode(&c); err != nil ||
		!claimedIDRE.MatchString(c.LinkID) || !claimedIDRE.MatchString(c.ClusterID) ||
		!clusterNameRE.MatchString(c.ClusterName) || !hubVersionRE.MatchString(c.HubVersion) ||
		c.AgentManageImage != "" && ValidAgentImage(c.AgentManageImage) != nil {
		return Claimed{}, errors.New("the hub's answer to the claim is not one a hub of minosd gives; nothing was changed")
	}
	return c, nil
}

// Fetch fetches the claimed link once, signed by the run, and returns what
// the hub served (FetchLink says how).
func (s *LinkSession) Fetch(ctx context.Context) ([]byte, error) {
	req, err := s.request(ctx, http.MethodGet, "", nil)
	if err != nil {
		return nil, err
	}
	return fetchServed(s.client, req)
}

// Report tells the hub a step of the run, for its panel. A report that
// fails changes nothing of the attach: the caller says it and goes on.
func (s *LinkSession) Report(ctx context.Context, p Progress) error {
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := s.request(ctx, http.MethodPost, "/progress", body)
	if err != nil {
		return err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("the hub at %s did not take the step %s: %s", s.Hub(), p.Step, clean(err.Error()))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("the hub at %s answered the step %s with %d", s.Hub(), p.Step, resp.StatusCode)
	}
	return nil
}

// maxHubWords is the most of a hub's own text minosctl prints.
const maxHubWords = 200

// problemDetail reads the detail of a hub's problem answer, fit to print
// as one short line marked as the hub's words, or says fallback. A hub's
// text never reads as minosctl's own advice over several lines.
func problemDetail(body io.Reader, fallback string) string {
	var p struct {
		Detail string `json:"detail"`
	}
	if json.NewDecoder(io.LimitReader(body, maxProblemDetailRead)).Decode(&p) != nil || p.Detail == "" {
		return fallback
	}
	// Cut after the escapes, which write a control character as six.
	d := clean(strings.Join(strings.Fields(p.Detail), " "))
	if r := []rune(d); len(r) > maxHubWords {
		d = string(r[:maxHubWords]) + "…"
	}
	return "the hub says: " + d
}
