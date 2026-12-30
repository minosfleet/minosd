package attach

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1/linkv1alpha1connect"
	"github.com/minosfleet/minosd/internal/pki"
)

// The first binding of the agents of a cluster whose agents Talos runs. The
// owner's minosctl reads each agent's certificate request with the owner's
// own talosconfig (ReadAgentRequest checks what it read), and sends them all
// to the hub's link in one call with a join token it holds in memory
// (EnrolMachines). The token is never written to the cluster. The hub binds
// each request and keeps its certificate for the agent to collect.

// maxAgentRequestBytes bounds the file of an agent's request as it is read:
// one request in PEM is under 1 KiB.
const maxAgentRequestBytes = 8 << 10

// errAgentRequestFile is all a refused request file says: it quotes
// nothing of what it read.
var errAgentRequestFile = errors.New("the agent's request file is not one certificate request in PEM and nothing else: nothing of it is sent")

// errAgentRequestForm: the request is not the one the hub signs for the
// cluster.
var errAgentRequestForm = errors.New("the agent's certificate request is not the one the hub signs for this cluster: nothing of it is sent")

// AgentRequest is an agent's certificate request as minosctl sends it, with
// the fingerprint of its key, which the owner may compare with the agent's.
type AgentRequest struct {
	DER            []byte
	KeyFingerprint string
}

// ReadAgentRequest checks the file an agent wrote for the owner (one PEM
// block "CERTIFICATE REQUEST" and nothing else around it) and the request
// in it (the one form the hub signs for the cluster). A file that holds
// anything else, a private key above all, is refused, and nothing of it is
// sent anywhere.
func ReadAgentRequest(clusterID string, file []byte) (AgentRequest, error) {
	if len(file) == 0 || len(file) > maxAgentRequestBytes {
		return AgentRequest{}, errAgentRequestFile
	}
	// The file is exactly the one block as the agent writes it: a block
	// the decoder skipped (a malformed one, a key among them) or any text
	// around it makes the file another.
	block, _ := pem.Decode(file)
	if block == nil || block.Type != "CERTIFICATE REQUEST" || len(block.Headers) != 0 ||
		!bytes.Equal(bytes.TrimSpace(file), bytes.TrimSpace(pem.EncodeToMemory(block))) {
		return AgentRequest{}, errAgentRequestFile
	}
	pub, err := pki.RequestKey(block.Bytes, clusterID)
	if err != nil {
		return AgentRequest{}, errAgentRequestForm
	}
	fp, err := pki.KeyFingerprint(pub)
	if err != nil {
		return AgentRequest{}, errAgentRequestForm
	}
	return AgentRequest{DER: block.Bytes, KeyFingerprint: fp}, nil
}

// EnrolledAgent is what the hub did with one request.
type EnrolledAgent struct {
	Binding        string
	KeyFingerprint string
	// BoundBefore: an earlier call bound the key; nothing was made now.
	BoundBefore bool
}

// The hub's words for a refused EnrolMachines, as minosctl tells them.
var (
	ErrEnrolJoin         = errors.New("the hub refused the join token: it is unknown, used, expired or revoked, or an attach link issued it and the cluster has an agent; create a join token for the cluster and run again")
	ErrEnrolForm         = errors.New("the hub's record of the cluster has an agent of today's form, in a Deployment; detach it first; the join token is not spent")
	ErrEnrolOtherCluster = errors.New("the hub's record is of another Kubernetes cluster; the join token is not spent")
	ErrEnrolRequest      = errors.New("the hub refused a request of the call; the join token is not spent")
	ErrEnrolSize         = errors.New("the hub takes one to 16 agents of a cluster; the join token is not spent")
	ErrEnrolUnavailable  = errors.New("the hub could not decide now; run again")
	ErrEnrolOverload     = errors.New("the hub is busy with other enrolments; run again in a minute")
	// ErrEnrolOlderHub: the hub asked for a certificate on this call. A
	// hub that has the call takes it without one, and minosctl shows none;
	// only a hub older than this minosctl, which does not have the call,
	// asks. The answer is the hub's own: its link is pinned to its CA.
	ErrEnrolOlderHub = errors.New("the hub is older than this minosctl and does not bind agents that Talos runs; upgrade the hub first; the join token is not spent")
)

// EnrolRequestError is a refusal "request" that names the request refused,
// by its place in the call, counted from 1 in the order the requests were
// given. It is ErrEnrolRequest.
type EnrolRequestError struct{ Request int }

func (e EnrolRequestError) Error() string {
	return fmt.Sprintf("the hub refused request %d of the call; the agent of that request makes a new key and writes a new request; the join token is not spent", e.Request)
}

func (e EnrolRequestError) Is(target error) bool { return target == ErrEnrolRequest }

var enrolRefusals = map[string]error{
	"join":         ErrEnrolJoin,
	"form":         ErrEnrolForm,
	"otherCluster": ErrEnrolOtherCluster,
	"request":      ErrEnrolRequest,
	"size":         ErrEnrolSize,
	"unavailable":  ErrEnrolUnavailable,
	"overload":     ErrEnrolOverload,
	"certificate":  ErrEnrolOlderHub,
}

// enrolRefusedHeader is the hub's header that names a refusal, and
// enrolRefusedRequestHeader the one that names, in a refusal "request", the
// place of the request refused: a decimal number and nothing else.
const (
	enrolRefusedHeader        = "Minosd-Link-Refused"
	enrolRefusedRequestHeader = "Minosd-Link-Refused-Request"
)

// refusedRequest is the place the hub named, when it is one of the n
// requests sent, written as a number is written; 0 otherwise. Nothing else
// of the hub's text is taken.
func refusedRequest(named string, n int) int {
	i, err := strconv.Atoi(named)
	if err != nil || i < 1 || i > n || strconv.Itoa(i) != named {
		return 0
	}
	return i
}

// EnrolMachines binds the agents of the requests at the hub's link, with the
// join token, in one call. The hub's link is trusted through its CA
// (hubCAPEM) alone. Nothing is sent when the requests are not each of the
// cluster's form, or a key is there twice.
func EnrolMachines(ctx context.Context, hubURL string, hubCAPEM []byte, clusterID string, token *JoinToken, reqs []AgentRequest, kubeCA []string) ([]EnrolledAgent, error) {
	if token == nil || len(reqs) == 0 {
		return nil, errors.New("a join token and at least one request are needed")
	}
	u, err := url.Parse(hubURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("the hub's link address must be https://host[:port] and nothing more")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(hubCAPEM) {
		return nil, errors.New("the hub's link CA holds no certificate")
	}
	seen := map[string]bool{}
	ders := make([][]byte, 0, len(reqs))
	for _, r := range reqs {
		pub, err := pki.RequestKey(r.DER, clusterID)
		if err != nil {
			return nil, errAgentRequestForm
		}
		fp, err := pki.KeyFingerprint(pub)
		if err != nil || fp != r.KeyFingerprint || seen[fp] {
			return nil, errors.New("two requests of the call have one key, or a request is not the one read: nothing is sent")
		}
		seen[fp] = true
		ders = append(ders, r.DER)
	}
	var reason, place string
	tr := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: 15 * time.Second}).DialContext,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: pool, ServerName: u.Hostname()},
		TLSHandshakeTimeout: 15 * time.Second,
		ForceAttemptHTTP2:   true,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Timeout:       time.Minute,
		Transport:     headerReader{next: tr, reason: &reason, place: &place},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	enrol := linkv1alpha1connect.NewAgentEnrolmentClient(client, "https://"+u.Host, connect.WithReadMaxBytes(64<<10))
	value := string(token.v)
	resp, err := enrol.EnrolMachines(ctx, connect.NewRequest(&linkv1alpha1.EnrolMachinesRequest{JoinToken: value, CertificateRequests: ders, KubernetesCa: kubeCA}))
	if err != nil {
		if reason == "request" {
			if i := refusedRequest(place, len(reqs)); i > 0 {
				return nil, EnrolRequestError{Request: i}
			}
		}
		if known, ok := enrolRefusals[reason]; ok {
			return nil, known
		}
		// The text of a transport error may quote what was sent.
		return nil, fmt.Errorf("the hub's link could not be reached or did not answer: %s", connect.CodeOf(err))
	}
	agents := resp.Msg.GetAgents()
	if len(agents) != len(reqs) {
		return nil, errors.New("the hub answered for another number of agents than were sent")
	}
	out := make([]EnrolledAgent, len(agents))
	named := map[string]bool{}
	for i, a := range agents {
		if a.GetKeyFingerprint() != reqs[i].KeyFingerprint || !pki.Binding(a.GetBinding()).Valid() || named[a.GetBinding()] {
			return nil, errors.New("the hub answered for another key than was sent, or one binding for two agents")
		}
		named[a.GetBinding()] = true
		out[i] = EnrolledAgent{Binding: a.GetBinding(), KeyFingerprint: a.GetKeyFingerprint(), BoundBefore: a.GetBoundBefore()}
	}
	return out, nil
}

// headerReader reads the hub's refusal word, and the place of a request
// refused, from an answer's headers.
type headerReader struct {
	next          http.RoundTripper
	reason, place *string
}

func (h headerReader) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := h.next.RoundTrip(r)
	if err == nil {
		*h.reason = resp.Header.Get(enrolRefusedHeader)
		*h.place = resp.Header.Get(enrolRefusedRequestHeader)
	}
	return resp, err
}
