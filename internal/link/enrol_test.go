package link

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1/linkv1alpha1connect"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

func (s *stand) now() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.clock
}

func (s *stand) advance(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clock = s.clock.Add(d)
}

// cluster records a cluster, as the owner's first step of an attach does.
func (s *stand) cluster(id string) {
	s.t.Helper()
	s.write(func(ctx context.Context, q store.Queries) error {
		return q.InsertCluster(ctx, store.Cluster{ID: id, Name: "name-of-" + id, Etag: "e", AttachmentState: "pending"})
	})
}

// token is a join token of the stand: its id, its value and the file that
// holds the value, as the agent's pod has it.
type token struct{ id, value, file string }

var tokens int

// joinToken issues a join token for the cluster that ends after ttl.
func (s *stand) joinToken(clusterID string, ttl time.Duration) token {
	s.t.Helper()
	value, hash := auth.NewSecret(auth.JoinTokenPrefix)
	tokens++
	tk := token{id: fmt.Sprintf("jt-%d", tokens), value: value, file: filepath.Join(s.t.TempDir(), "token")}
	now := s.now()
	s.write(func(ctx context.Context, q store.Queries) error {
		return q.InsertJoinToken(ctx, store.JoinToken{ID: tk.id, ClusterID: clusterID, SecretHash: hash, State: "active",
			ExpiresAt: store.Micros(now.Add(ttl)), CreatedAt: store.Micros(now)})
	})
	if err := os.WriteFile(tk.file, []byte(value+"\n"), 0o600); err != nil {
		s.t.Fatal(err)
	}
	return tk
}

// fileWith returns a file that holds the text, for a token the hub never
// issued.
func (s *stand) fileWith(text string) string {
	s.t.Helper()
	path := filepath.Join(s.t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		s.t.Fatal(err)
	}
	return path
}

// agentClient returns the agent's end of the link for the cluster, with
// its identity kept in memory.
func (s *stand) agentClient(clusterID string) (*linkclient.Client, *linkclient.MemoryStore) {
	s.t.Helper()
	mem := &linkclient.MemoryStore{}
	c, err := linkclient.New(linkclient.Config{HubURL: "https://" + s.addr, HubCAPEM: s.ca.CertificatePEM(), ClusterID: clusterID, Store: mem})
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(c.Close)
	return c, mem
}

// enrolled returns an agent of the cluster that has enrolled with a new
// join token.
func (s *stand) enrolledAgent(clusterID string) (*linkclient.Client, *linkclient.MemoryStore) {
	s.t.Helper()
	c, mem := s.agentClient(clusterID)
	if err := c.Enrol(context.Background(), s.joinToken(clusterID, time.Hour).file); err != nil {
		s.t.Fatalf("enrol: %v", err)
	}
	s.watchKey(mem)
	return c, mem
}

// identityOf reads the identity out of what an agent keeps, by the CA's own
// reading of the certificate.
func (s *stand) identityOf(mem *linkclient.MemoryStore) (pki.AgentIdentity, tls.Certificate) {
	s.t.Helper()
	saved, err := mem.Load(context.Background())
	if err != nil || saved == nil {
		s.t.Fatalf("the agent keeps no identity: %v", err)
	}
	cert, err := x509.ParseCertificate(saved.Certificate)
	if err != nil {
		s.t.Fatal(err)
	}
	id, err := s.ca.Identify(cert)
	if err != nil {
		s.t.Fatalf("the agent's certificate is not one of the CA: %v", err)
	}
	return id, tls.Certificate{Certificate: [][]byte{saved.Certificate}, PrivateKey: saved.Key}
}

func (s *stand) binding(clusterID string) (b store.LinkBinding, found bool) {
	s.t.Helper()
	if err := s.store.Read(context.Background(), func(q store.Queries) error {
		var err error
		b, err = q.GetCurrentLinkBinding(context.Background(), clusterID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		found = err == nil
		return err
	}); err != nil {
		s.t.Fatal(err)
	}
	return b, found
}

func (s *stand) tokenState(id string) string {
	s.t.Helper()
	state := "gone"
	if err := s.store.Read(context.Background(), func(q store.Queries) error {
		t, err := q.GetJoinToken(context.Background(), id)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		state = t.State
		return err
	}); err != nil {
		s.t.Fatal(err)
	}
	return state
}

// An agent that holds a join token and a key of its own gets a certificate
// of a new, active binding of the token's cluster, and is served with it.
// The token is spent, and nothing secret is in the hub's log.
func TestAnAgentEnrolsAndIsServed(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	tk := s.joinToken("cl-1", time.Hour)
	c, mem := s.agentClient("cl-1")
	if _, err := c.Hello(context.Background(), linkclient.Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1}); !errors.Is(err, linkclient.ErrNoIdentity) {
		t.Errorf("Hello before the enrolment: %v, want ErrNoIdentity", err)
	}
	if err := c.Enrol(context.Background(), tk.file); err != nil {
		t.Fatalf("enrol: %v", err)
	}
	id, _ := s.identityOf(mem)
	b, found := s.binding("cl-1")
	if !found || b.State != store.LinkBindingActive || b.Binding != string(id.Binding) || id.ClusterID != "cl-1" {
		t.Errorf("the record after the enrolment: %+v (found %v); the certificate speaks for %+v", b, found, id)
	}
	if got := s.tokenState(tk.id); got != "used" {
		t.Errorf("the join token is %q after the enrolment, want used", got)
	}
	s.mu.Lock()
	enrolled := slices.Clone(s.enrolled)
	s.mu.Unlock()
	if !slices.Equal(enrolled, []string{"cl-1 " + tk.id}) {
		t.Errorf("the enrolments reported: %v", enrolled)
	}
	if err := s.store.Read(context.Background(), func(q store.Queries) error {
		cl, err := q.GetCluster(context.Background(), "cl-1")
		if err == nil && (cl.AttachmentState != "connected" || !cl.AttachedAt.Valid) {
			t.Errorf("the cluster after the enrolment: %+v", cl)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	sess, err := c.Hello(context.Background(), linkclient.Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1})
	if err != nil || sess.Epoch != 1 || !sess.Snapshot || sess.HasPosition {
		t.Errorf("the first Hello: %+v, %v; want epoch 1, a snapshot and no position", sess, err)
	}
	// Nothing of the token, the key or the certificate is in the log.
	saved, _ := mem.Load(context.Background())
	keyDER, err := x509.MarshalPKCS8PrivateKey(saved.Key)
	if err != nil {
		t.Fatal(err)
	}
	logs := s.logs.String()
	for what, secret := range map[string]string{
		"the join token":           tk.value,
		"the join token's random":  strings.TrimPrefix(tk.value, auth.JoinTokenPrefix),
		"the join token's hash":    auth.HashSecret(tk.value),
		"the certificate (base64)": base64.StdEncoding.EncodeToString(saved.Certificate)[:40],
		"the key (base64)":         base64.StdEncoding.EncodeToString(keyDER)[:40],
	} {
		if strings.Contains(logs, secret) {
			t.Errorf("%s is in the hub's log", what)
		}
	}
	if !strings.Contains(logs, "an agent enrolled") || !strings.Contains(logs, string(id.Binding)) {
		t.Errorf("the enrolment is not in the log with its binding:\n%s", logs)
	}
}

// A join token that does not count is refused, whatever is wrong with it,
// with one answer for all, and nothing in the record changes.
func TestAJoinTokenThatDoesNotCountIsRefused(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	s.cluster("cl-gone")
	expired := s.joinToken("cl-1", time.Minute)
	deleted := s.joinToken("cl-1", time.Hour)
	orphan := s.joinToken("cl-gone", time.Hour)
	used := s.joinToken("cl-1", time.Hour)
	unknown, _ := auth.NewSecret(auth.JoinTokenPrefix)
	s.write(func(ctx context.Context, q store.Queries) error {
		if _, err := q.DeleteJoinToken(ctx, deleted.id); err != nil {
			return err
		}
		if _, err := q.UseJoinToken(ctx, used.id, 1); err != nil {
			return err
		}
		_, err := q.DeleteCluster(ctx, "cl-gone")
		return err
	})
	s.advance(2 * time.Minute)
	n := 0
	// A token of the hub's form goes through the agent's client; one of
	// another form the agent refuses itself and never sends, so the hub's
	// own refusal of it is shown with a raw enrolment.
	for name, tk := range map[string]struct{ file, raw string }{
		"a token that ended":                    {file: expired.file},
		"a token the owner revoked":             {file: deleted.file},
		"a token of a cluster that is gone":     {file: orphan.file},
		"a token that was used":                 {file: used.file},
		"a token the hub never issued":          {file: s.fileWith(unknown)},
		"something that is not a token":         {raw: "minosd_join_short"},
		"a hub token in a join token's place":   {raw: strings.Replace(unknown, auth.JoinTokenPrefix, auth.TokenPrefix, 1)},
		"a token with something after it":       {raw: used.value + "x"},
		"a token of 1000 characters of nothing": {raw: strings.Repeat("A", 1000)},
	} {
		clusterID := "cl-1"
		if tk.file == orphan.file {
			clusterID = "cl-gone"
		}
		c, mem := s.agentClient(clusterID)
		if tk.raw == "" {
			if err := c.Enrol(context.Background(), tk.file); !errors.Is(err, linkclient.ErrJoinRefused) {
				t.Errorf("%s: %v, want ErrJoinRefused", name, err)
			}
		} else {
			if err := c.Enrol(context.Background(), s.fileWith(tk.raw)); !errors.Is(err, linkclient.ErrJoinTokenForm) {
				t.Errorf("%s: the agent's client gave %v, want its own refusal before anything is sent", name, err)
			}
			if got := s.count(RefusedJoin); got != n {
				t.Errorf("%s: the agent's client sent it: %d refusals counted, want %d", name, got, n)
			}
			if _, err := s.rawEnrol(tk.raw, csrFor(t, clusterID)); connect.CodeOf(err) != connect.CodePermissionDenied {
				t.Errorf("%s sent as it is: %v, want permission denied", name, err)
			}
		}
		if saved, _ := mem.Load(context.Background()); saved != nil {
			t.Errorf("%s: the agent kept an identity", name)
		}
		n++
		if got := s.count(RefusedJoin); got != n {
			t.Errorf("%s: %d refusals %q were counted, want %d", name, got, RefusedJoin, n)
		}
	}
	if b, found := s.binding("cl-1"); found {
		t.Errorf("a refused enrolment left a binding: %+v", b)
	}
	if got := s.tokenState(expired.id); got != "active" {
		t.Errorf("the token that ended is recorded %q: a refusal wrote to it", got)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.enrolled) != 0 {
		t.Errorf("enrolments were reported: %v", s.enrolled)
	}
}

// rawEnrol sends an enrolment as it is given, without the agent's client.
func (s *stand) rawEnrol(token string, csr []byte) (*linkv1alpha1.EnrolResponse, error) {
	c := linkv1alpha1connect.NewAgentEnrolmentClient(s.client(), "https://"+s.addr)
	resp, err := c.Enrol(context.Background(), connect.NewRequest(&linkv1alpha1.EnrolRequest{JoinToken: token, CertificateRequest: csr}))
	if err != nil {
		return nil, err
	}
	return resp.Msg, nil
}

func csrFor(t *testing.T, clusterID string) []byte {
	t.Helper()
	key, err := pki.NewAgentKey()
	if err != nil {
		t.Fatal(err)
	}
	csr, err := pki.NewAgentCSR(key, clusterID)
	if err != nil {
		t.Fatal(err)
	}
	return csr
}

// The certificate request decides nothing: a token of one cluster gets no
// certificate for a request written for another, and such a request does
// not spend the token.
func TestEnrolmentSignsOnlyTheRequestOfTheTokensCluster(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	s.cluster("cl-2")
	tk := s.joinToken("cl-1", time.Hour)
	for name, csr := range map[string][]byte{
		"a request for another cluster": csrFor(t, "cl-2"),
		"no request":                    nil,
		"bytes that are no request":     []byte("not a certificate request"),
	} {
		resp, err := s.rawEnrol(tk.value, csr)
		if err == nil || connect.CodeOf(err) != connect.CodeInvalidArgument || resp != nil {
			t.Errorf("%s: %v, %v; want an invalid argument and no certificate", name, resp, err)
		}
		var cerr *connect.Error
		if errors.As(err, &cerr) && cerr.Meta().Get(RefusedHeader) != string(RefusedRequest) {
			t.Errorf("%s: the reason is %q, want %q", name, cerr.Meta().Get(RefusedHeader), RefusedRequest)
		}
	}
	if got := s.tokenState(tk.id); got != "active" {
		t.Errorf("the token is %q after refused certificate requests, want active", got)
	}
	if b, found := s.binding("cl-1"); found {
		t.Errorf("a refused certificate request left a binding: %+v", b)
	}
	if b, found := s.binding("cl-2"); found {
		t.Errorf("a binding of the cluster the request named: %+v", b)
	}
	// The token still enrols its own cluster, once.
	resp, err := s.rawEnrol(tk.value, csrFor(t, "cl-1"))
	if err != nil {
		t.Fatalf("the token's own cluster: %v", err)
	}
	cert, err := x509.ParseCertificate(resp.GetCertificate())
	if err != nil {
		t.Fatal(err)
	}
	if id, err := s.ca.Identify(cert); err != nil || id.ClusterID != "cl-1" {
		t.Errorf("the certificate speaks for %+v, %v", id, err)
	}
	if _, err := s.rawEnrol(tk.value, csrFor(t, "cl-1")); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Errorf("the same token a second time: %v, want permission denied", err)
	}
}

// post sends one request of the link's wire form, with the headers given
// over the defaults, and returns the status, the refusal named in the
// header and the body.
func (s *stand) post(c *http.Client, method, path string, body []byte, headers map[string]string) (int, string, string) {
	s.t.Helper()
	req, err := http.NewRequest(method, "https://"+s.addr+path, bytes.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
	}
	req.Header.Set("Content-Type", callContentType)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		s.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get(RefusedHeader), string(raw)
}

func helloBody(t *testing.T, stream string) []byte {
	t.Helper()
	b, err := proto.Marshal(helloOf(stream))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A connection that shows no certificate reaches the enrolment and nothing
// else, whatever it asks for; a connection that shows one does not reach
// the enrolment.
func TestAConnectionWithoutACertificateReachesOnlyTheEnrolment(t *testing.T) {
	s := newStand(t)
	a := s.attach("cl-1")
	s.join(a)
	none := s.client()
	hello := helloBody(t, "s1")
	n := 0
	for _, path := range []string{
		linkv1alpha1connect.AgentLinkHelloProcedure,
		linkv1alpha1connect.AgentLinkRenewProcedure,
		WhoAmIPath, "/", "/minosd.link.v1alpha1.AgentLink/", EnrolPath + "/", "/" + strings.ToUpper(EnrolPath[1:]),
		"/minosd.link.v1alpha1.AgentEnrolment/Renew",
	} {
		for _, method := range []string{http.MethodPost, http.MethodGet} {
			status, reason, body := s.post(none, method, path, hello, nil)
			if status != http.StatusUnauthorized || reason != string(RefusedCertificate) || !strings.Contains(body, `"refused":"certificate"`) {
				t.Errorf("%s %s without a certificate: %d, reason %q, %s", method, path, status, reason, body)
			}
			n++
		}
	}
	if got := s.count(RefusedCertificate); got != n {
		t.Errorf("%d refusals %q were counted, want %d", got, RefusedCertificate, n)
	}
	// No session was granted to any of them.
	if got := s.sessionState("cl-1"); got != "no record; heard nothing" {
		t.Errorf("requests without a certificate changed the session: %s", got)
	}
	// The enrolment answers such a connection: here with its own refusal.
	status, reason, _ := s.post(none, http.MethodPost, EnrolPath, nil, nil)
	if status == http.StatusUnauthorized || reason != string(RefusedJoin) {
		t.Errorf("the enrolment without a certificate: %d, reason %q; want the enrolment's own refusal %q", status, reason, RefusedJoin)
	}
	// With a certificate there is no enrolment: a certificate never stands
	// in for a join token.
	s.cluster("cl-2")
	tk := s.joinToken("cl-2", time.Hour)
	body, err := proto.Marshal(&linkv1alpha1.EnrolRequest{JoinToken: tk.value, CertificateRequest: csrFor(t, "cl-2")})
	if err != nil {
		t.Fatal(err)
	}
	status, _, answer := s.post(s.client(a.cert), http.MethodPost, EnrolPath, body, nil)
	if status != http.StatusNotFound {
		t.Errorf("the enrolment on a connection with a certificate: %d %s, want 404", status, answer)
	}
	if got := s.tokenState(tk.id); got != "active" {
		t.Errorf("the token is %q: an enrolment over a certificate spent it", got)
	}
}

// The check of a request's certificate stands without the rule for
// connections that show none: handed such a request, it refuses by itself
// and serves nothing.
func TestTheCertificateCheckDoesNotRelyOnTheRouting(t *testing.T) {
	s := newStand(t)
	served := false
	h := s.server.authenticated(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { served = true }))
	for name, state := range map[string]*tls.ConnectionState{"no TLS": nil, "TLS without a certificate": {}} {
		r := httptest.NewRequest(http.MethodPost, linkv1alpha1connect.AgentLinkHelloProcedure, nil)
		r.TLS = state
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized || w.Header().Get(RefusedHeader) != string(RefusedCertificate) || served {
			t.Errorf("%s: %d, reason %q, served %v", name, w.Code, w.Header().Get(RefusedHeader), served)
		}
	}
	// And a call that is reached without a verified identity refuses too.
	_, err := linkService{s.server}.Hello(context.Background(), connect.NewRequest(helloOf("s1")))
	var cerr *connect.Error
	if !errors.As(err, &cerr) || cerr.Meta().Get(RefusedHeader) != string(RefusedCertificate) {
		t.Errorf("Hello without a verified identity: %v", err)
	}
	_, err = linkService{s.server}.Renew(context.Background(), connect.NewRequest(&linkv1alpha1.RenewRequest{CertificateRequest: csrFor(t, "cl-1")}))
	if !errors.As(err, &cerr) || cerr.Meta().Get(RefusedHeader) != string(RefusedCertificate) {
		t.Errorf("Renew without a verified identity: %v", err)
	}
}

// The link takes a request in one form: POST, application/proto, not
// compressed, at most MaxCallBytes. Anything else is refused before it is
// decoded, and changes nothing.
func TestTheLinkTakesOneFormOfRequest(t *testing.T) {
	s := newStand(t)
	a := s.attach("cl-1")
	s.join(a)
	c := s.client(a.cert)
	hello := helloBody(t, "s1")
	path := linkv1alpha1connect.AgentLinkHelloProcedure
	n := 0
	for name, try := range map[string]struct {
		method  string
		body    []byte
		headers map[string]string
	}{
		"GET":                           {http.MethodGet, nil, nil},
		"PUT":                           {http.MethodPut, hello, nil},
		"JSON":                          {http.MethodPost, []byte(`{"stream":"s1","keyGeneration":"k1","bufferedLow":"1"}`), map[string]string{"Content-Type": "application/json"}},
		"gRPC":                          {http.MethodPost, hello, map[string]string{"Content-Type": "application/grpc"}},
		"gRPC-Web":                      {http.MethodPost, hello, map[string]string{"Content-Type": "application/grpc-web+proto"}},
		"a streaming call":              {http.MethodPost, hello, map[string]string{"Content-Type": "application/connect+proto"}},
		"proto with a parameter":        {http.MethodPost, hello, map[string]string{"Content-Type": "application/proto; charset=utf-8"}},
		"a compressed body":             {http.MethodPost, hello, map[string]string{"Content-Encoding": "gzip"}},
		"a compressed message":          {http.MethodPost, hello, map[string]string{"Connect-Content-Encoding": "gzip"}},
		"a compressed gRPC message":     {http.MethodPost, hello, map[string]string{"Grpc-Encoding": "gzip"}},
		"a body above the cap":          {http.MethodPost, bytes.Repeat([]byte{0}, MaxCallBytes+1), nil},
		"an encoding the hub never had": {http.MethodPost, hello, map[string]string{"Content-Encoding": "br"}},
	} {
		status, reason, body := s.post(c, try.method, path, try.body, try.headers)
		if status != http.StatusBadRequest || reason != string(RefusedRequest) {
			t.Errorf("%s: %d, reason %q, %s; want 400 and %q", name, status, reason, body, RefusedRequest)
		}
		n++
	}
	if got := s.count(RefusedRequest); got != n {
		t.Errorf("%d refusals %q were counted, want %d", got, RefusedRequest, n)
	}
	if got := s.sessionState("cl-1"); got != "no record; heard nothing" {
		t.Errorf("refused requests changed the session: %s", got)
	}
	// A body that does not say how long it is and goes past the cap is cut
	// there: no session comes of it.
	req, err := http.NewRequest(http.MethodPost, "https://"+s.addr+path, io.MultiReader(bytes.NewReader(hello), bytes.NewReader(bytes.Repeat([]byte{0}, 4*MaxCallBytes))))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", callContentType)
	resp, err := c.Do(req)
	if err == nil {
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Errorf("a body of unknown length above the cap was answered: %d %s", resp.StatusCode, raw)
		}
	}
	if got := s.sessionState("cl-1"); got != "no record; heard nothing" {
		t.Errorf("a body above the cap changed the session: %s", got)
	}
	// The one form is served.
	status, reason, body := s.post(c, http.MethodPost, path, hello, nil)
	if status != http.StatusOK || reason != "" {
		t.Errorf("a Hello in the link's form: %d, reason %q, %s", status, reason, body)
	}
}

// Attaching again replaces the binding (H5): the binding before is revoked
// for good, its epoch and its session end with it, the new binding is
// another one, and the epochs of the cluster go on.
//
// Model traces: H5-detach (S11, H5.1), H5-detach-epoch (S11, H5.2),
// H5-new-binding (S11, H5.3), H5-epoch-restart (S1, H5.4).
func TestEnrollingAgainReplacesTheBinding(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	first, firstMem := s.enrolledAgent("cl-1")
	firstID, _ := s.identityOf(firstMem)
	sess, err := first.Hello(context.Background(), linkclient.Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1})
	if err != nil || sess.Epoch != 1 {
		t.Fatalf("the first agent's Hello: %+v, %v", sess, err)
	}
	second, secondMem := s.enrolledAgent("cl-1")
	secondID, _ := s.identityOf(secondMem)
	// H5.3: a new binding, not the old one again.
	if secondID.Binding == firstID.Binding || secondID.ClusterID != "cl-1" {
		t.Errorf("the second enrolment has the identity %+v; the first had %+v", secondID, firstID)
	}
	// H5.2: the epoch of the old binding is ended and its session is
	// nobody's, in the same transaction as the new binding.
	if got := s.sessionState("cl-1"); got != "epoch 2, nobody's; heard epoch 1" {
		t.Errorf("the session after the second enrolment: %s", got)
	}
	// H5.1, S11: the old binding gets nothing but "revoked", from the check
	// of its certificate and from Hello's own transaction.
	if _, err := first.Hello(context.Background(), linkclient.Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1}); !errors.Is(err, linkclient.ErrRevoked) {
		t.Errorf("the replaced agent's Hello: %v, want ErrRevoked", err)
	}
	if err := first.Renew(context.Background()); !errors.Is(err, linkclient.ErrRevoked) {
		t.Errorf("the replaced agent's renewal: %v, want ErrRevoked", err)
	}
	if _, reason := s.hello(firstID, "s1"); reason != RefusedRevoked {
		t.Errorf("Hello's own check of the replaced binding: %q, want %q", reason, RefusedRevoked)
	}
	if got := s.sessionState("cl-1"); got != "epoch 2, nobody's; heard epoch 1" {
		t.Errorf("the refused requests of the replaced binding changed the session: %s", got)
	}
	// H5.4: the new binding's first session has an epoch above every epoch
	// the cluster had, and it does not wait for the session of the old
	// binding to time out: that session ended with its binding.
	sess, err = second.Hello(context.Background(), linkclient.Hello{Stream: "s2", KeyGeneration: "k1", BufferedLow: 1})
	if err != nil || sess.Epoch != 3 {
		t.Errorf("the new agent's first Hello: %+v, %v; want epoch 3 at once", sess, err)
	}
}

// Renewal gives a certificate of the same cluster and the same binding for
// a new key, and of nothing else.
func TestRenewKeepsTheClusterAndTheBinding(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	s.cluster("cl-2")
	c, mem := s.enrolledAgent("cl-1")
	before, beforeCert := s.identityOf(mem)
	if c.RenewalDue() {
		t.Error("a renewal is due for a certificate that was just issued")
	}
	if err := c.Renew(context.Background()); err != nil {
		t.Fatalf("renew: %v", err)
	}
	after, afterCert := s.identityOf(mem)
	if after != before {
		t.Errorf("the renewed certificate speaks for %+v, the one before for %+v", after, before)
	}
	if bytes.Equal(afterCert.Certificate[0], beforeCert.Certificate[0]) {
		t.Error("the renewal gave the same certificate")
	}
	if _, err := c.Hello(context.Background(), linkclient.Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1}); err != nil {
		t.Errorf("Hello with the renewed certificate: %v", err)
	}
	// A request written for another cluster is refused: the identity is
	// the certificate's, and the request must be that cluster's.
	raw := linkv1alpha1connect.NewAgentLinkClient(s.client(afterCert), "https://"+s.addr)
	_, err := raw.Renew(context.Background(), connect.NewRequest(&linkv1alpha1.RenewRequest{CertificateRequest: csrFor(t, "cl-2")}))
	var cerr *connect.Error
	if !errors.As(err, &cerr) || cerr.Code() != connect.CodeInvalidArgument || cerr.Meta().Get(RefusedHeader) != string(RefusedRequest) {
		t.Errorf("a renewal with a request for another cluster: %v", err)
	}
	// The hub's own reading of what it renews: the request's key, the
	// caller's identity.
	resp, err := raw.Renew(context.Background(), connect.NewRequest(&linkv1alpha1.RenewRequest{CertificateRequest: csrFor(t, "cl-1")}))
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(resp.Msg.GetCertificate())
	if err != nil {
		t.Fatal(err)
	}
	if id, err := s.ca.Identify(cert); err != nil || id != before {
		t.Errorf("a raw renewal gave a certificate for %+v, %v; want %+v", id, err, before)
	}
}

// The words the agent's client understands are the hub's words.
func TestTheClientKnowsTheHubsRefusals(t *testing.T) {
	if linkclient.RefusedHeader != RefusedHeader {
		t.Errorf("the client reads %q, the hub writes %q", linkclient.RefusedHeader, RefusedHeader)
	}
	hub := map[string]bool{}
	for _, r := range Refusals {
		hub[string(r)] = true
	}
	for _, r := range linkclient.Reasons() {
		if !hub[r] {
			t.Errorf("the client knows a refusal %q that the hub does not have", r)
		}
		delete(hub, r)
	}
	// What the client does not read from the header: a refused handshake
	// has no answer, and Busy is an answer of Hello.
	delete(hub, string(RefusedHandshake))
	delete(hub, string(RefusedBusy))
	for r := range hub {
		t.Errorf("the hub refuses with %q, which the client does not know", r)
	}
}

// A join token is spent once, also when several enrolments present it at
// the same moment: one gets a certificate, and the binding of the record
// is that certificate's.
func TestAJoinTokenIsSpentOnceAlsoAtTheSameMoment(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	tk := s.joinToken("cl-1", time.Hour)
	const callers = 8
	certs := make(chan []byte, callers)
	start := make(chan struct{})
	for range callers {
		csr := csrFor(t, "cl-1")
		go func() {
			<-start
			cert, err := s.server.enrol(context.Background(), tk.value, csr, nil, "test")
			var cerr *connect.Error
			if err != nil && (!errors.As(err, &cerr) || cerr.Meta().Get(RefusedHeader) != string(RefusedJoin)) {
				t.Errorf("an enrolment that lost: %v, want the refusal %q", err, RefusedJoin)
			}
			certs <- cert
		}()
	}
	close(start)
	var won [][]byte
	for range callers {
		if cert := <-certs; cert != nil {
			won = append(won, cert)
		}
	}
	if len(won) != 1 {
		t.Fatalf("%d enrolments got a certificate for one join token, want 1", len(won))
	}
	cert, err := x509.ParseCertificate(won[0])
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.ca.Identify(cert)
	if err != nil {
		t.Fatal(err)
	}
	if b, found := s.binding("cl-1"); !found || b.State != store.LinkBindingActive || b.Binding != string(id.Binding) {
		t.Errorf("the record holds %+v (found %v); the one certificate is of binding %s", b, found, id.Binding)
	}
}

// The hub takes a bounded number of enrolments at once. One beyond that is
// refused at once and spends nothing; it is served when there is room.
func TestEnrolmentsInProgressAreBounded(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	tk := s.joinToken("cl-1", time.Hour)
	for range enrolments {
		s.server.enrolSlots <- struct{}{}
	}
	c, _ := s.agentClient("cl-1")
	if err := c.Enrol(context.Background(), tk.file); !errors.Is(err, linkclient.ErrUnavailable) {
		t.Errorf("an enrolment beyond the bound: %v, want ErrUnavailable", err)
	}
	if n := s.count(RefusedOverload); n != 1 {
		t.Errorf("%d refusals %q were counted, want 1", n, RefusedOverload)
	}
	if got := s.tokenState(tk.id); got != "active" {
		t.Errorf("the token is %q after a refusal for overload", got)
	}
	<-s.server.enrolSlots
	if err := c.Enrol(context.Background(), tk.file); err != nil {
		t.Errorf("an enrolment when there is room: %v", err)
	}
	if len(s.server.enrolSlots) != enrolments-1 {
		t.Errorf("%d slots are taken after the enrolment, want %d: it did not give its slot back", len(s.server.enrolSlots), enrolments-1)
	}
}

// Strangers that open the enrolment and send nothing take no room from an
// agent: a request whose body has not arrived holds no enrolment slot.
func TestSilentStrangersDoNotKeepAnAgentOut(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	tk := s.joinToken("cl-1", time.Hour)
	for range 2 * enrolments {
		conn, err := tls.Dial("tcp", s.addr, &tls.Config{RootCAs: s.ca.Pool(), ServerName: "hub.example.test", NextProtos: []string{"http/1.1"}})
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		// The head of an enrolment that promises a body and sends none.
		if _, err := fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: hub.example.test\r\nContent-Type: %s\r\nContent-Length: 50\r\n\r\n", EnrolPath, callContentType); err != nil {
			t.Fatal(err)
		}
	}
	// The strangers' requests have reached the hub when it is waiting for
	// their bodies; give them a moment to.
	time.Sleep(300 * time.Millisecond)
	c, _ := s.agentClient("cl-1")
	if err := c.Enrol(context.Background(), tk.file); err != nil {
		t.Errorf("an agent's enrolment beside %d silent strangers: %v", 2*enrolments, err)
	}
	if n := s.count(RefusedOverload); n != 0 {
		t.Errorf("%d refusals %q were counted", n, RefusedOverload)
	}
}

// An enrolment ends the other unused join tokens of its cluster, in its
// own transaction: a token that was issued and left lying cannot replace
// the agent later. Used tokens and the tokens of other clusters stay.
func TestAnEnrolmentRevokesTheClustersOtherUnusedJoinTokens(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	s.cluster("cl-2")
	spent := s.joinToken("cl-1", time.Hour)
	lying := s.joinToken("cl-1", time.Hour)
	ended := s.joinToken("cl-1", time.Minute)
	usedBefore := s.joinToken("cl-1", time.Hour)
	elsewhere := s.joinToken("cl-2", time.Hour)
	s.write(func(ctx context.Context, q store.Queries) error {
		_, err := q.UseJoinToken(ctx, usedBefore.id, 1)
		return err
	})
	s.advance(2 * time.Minute)
	// A refused enrolment revokes nothing.
	stranger, _ := s.agentClient("cl-1")
	if err := stranger.Enrol(context.Background(), usedBefore.file); !errors.Is(err, linkclient.ErrJoinRefused) {
		t.Fatalf("a used token: %v", err)
	}
	if got := s.tokenState(lying.id); got != "active" {
		t.Fatalf("a refused enrolment changed another token: %q", got)
	}
	agent, _ := s.agentClient("cl-1")
	if err := agent.Enrol(context.Background(), spent.file); err != nil {
		t.Fatalf("enrol: %v", err)
	}
	for name, want := range map[string]struct{ id, state string }{
		"the token that was spent":             {spent.id, "used"},
		"an unused token of the cluster":       {lying.id, "gone"},
		"an unused token of it that had ended": {ended.id, "gone"},
		"a token of the cluster used before":   {usedBefore.id, "used"},
		"an unused token of another cluster":   {elsewhere.id, "active"},
	} {
		if got := s.tokenState(want.id); got != want.state {
			t.Errorf("%s is %q after the enrolment, want %q", name, got, want.state)
		}
	}
	s.mu.Lock()
	reported := slices.Clone(s.enrolled)
	s.mu.Unlock()
	if len(reported) != 1 || !strings.HasPrefix(reported[0], "cl-1 "+spent.id+" ") ||
		!strings.Contains(reported[0], lying.id) || !strings.Contains(reported[0], ended.id) || strings.Contains(reported[0], elsewhere.id) {
		t.Errorf("the enrolment was reported as %v", reported)
	}
	// Whoever holds the token that was left lying is refused, and the agent
	// goes on.
	late, _ := s.agentClient("cl-1")
	if err := late.Enrol(context.Background(), lying.file); !errors.Is(err, linkclient.ErrJoinRefused) {
		t.Errorf("an enrolment with the token that was left lying: %v, want ErrJoinRefused", err)
	}
	if _, err := agent.Hello(context.Background(), linkclient.Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1}); err != nil {
		t.Errorf("the agent after it: %v", err)
	}
}

// TestAnEnrolmentRevokesTheClustersUnfetchedAttachLinks: an attach link that
// was not fetched would issue a join token whose enrolment replaces the agent
// that just enrolled; the enrolment ends it. A fetched link stays as the
// record of its fetch, and a link of another cluster is not touched.
func TestAnEnrolmentRevokesTheClustersUnfetchedAttachLinks(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	s.cluster("cl-2")
	now := s.now()
	link := func(id, clusterID, state string, ttl time.Duration) {
		s.write(func(ctx context.Context, q store.Queries) error {
			return q.InsertAttachLink(ctx, store.AttachLink{ID: id, ClusterID: clusterID, SecretHash: "h-" + id, State: state,
				ExpiresAt: store.Micros(now.Add(ttl)), CreatedAt: store.Micros(now), CreatedByKind: "user"})
		})
	}
	link("al-lying", "cl-1", "active", time.Hour)
	link("al-ended", "cl-1", "active", -time.Minute)
	link("al-fetched", "cl-1", "used", time.Hour)
	link("al-elsewhere", "cl-2", "active", time.Hour)
	agent, _ := s.agentClient("cl-1")
	if err := agent.Enrol(context.Background(), s.joinToken("cl-1", time.Hour).file); err != nil {
		t.Fatalf("enrol: %v", err)
	}
	for id, want := range map[string]bool{"al-lying": false, "al-ended": false, "al-fetched": true, "al-elsewhere": true} {
		var found bool
		if err := s.store.Read(context.Background(), func(q store.Queries) error {
			_, err := q.GetAttachLink(context.Background(), id)
			found = err == nil
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if found != want {
			t.Errorf("attach link %s after the enrolment: there %v, want %v", id, found, want)
		}
	}
}

// The link's own cap cuts a body, whatever the library that decodes a call
// would have done with it: behind the guard nothing reads more than
// MaxCallBytes of a body that does not say how long it is.
func TestABodyIsCutAtTheCapByTheLinkItself(t *testing.T) {
	s := newStand(t)
	type result struct {
		n   int64
		err error
	}
	read := make(chan result, 1)
	srv := httptest.NewServer(s.server.guarded(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		n, err := io.Copy(io.Discard, r.Body)
		read <- result{n, err}
	})))
	defer srv.Close()
	// A reader of no declared length, far above the cap.
	req, err := http.NewRequest(http.MethodPost, srv.URL, io.LimitReader(neverEnds{}, 64*MaxCallBytes))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", callContentType)
	if resp, err := srv.Client().Do(req); err == nil {
		resp.Body.Close()
	}
	select {
	case got := <-read:
		var tooLarge *http.MaxBytesError
		if got.n > MaxCallBytes || !errors.As(got.err, &tooLarge) {
			t.Errorf("behind the guard %d bytes were read, error %v; want at most %d and the cap's error", got.n, got.err, MaxCallBytes)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the handler behind the guard was not reached")
	}
}

type neverEnds struct{}

func (neverEnds) Read(p []byte) (int, error) { return len(p), nil }

// What a stranger makes the hub refuse is logged at debug level only, and
// counted; a refusal of a certificate's holder is logged for the operator.
func TestAStrangersRefusalsAreLoggedAtDebugOnly(t *testing.T) {
	s := newStand(t)
	a := s.attach("cl-1")
	s.join(a)
	none := s.client()
	s.post(none, http.MethodGet, WhoAmIPath, nil, nil)
	s.post(none, http.MethodPost, linkv1alpha1connect.AgentLinkHelloProcedure, helloBody(t, "s1"), nil)
	s.post(none, http.MethodPost, EnrolPath, nil, nil)
	s.post(none, http.MethodGet, EnrolPath, nil, nil)
	s.post(none, http.MethodPost, EnrolPath, nil, map[string]string{"Content-Encoding": "gzip"})
	if s.count(RefusedCertificate) != 2 || s.count(RefusedJoin) != 1 || s.count(RefusedRequest) != 2 {
		t.Errorf("the refusals counted: certificate %d, join %d, request %d; want 2, 1, 2", s.count(RefusedCertificate), s.count(RefusedJoin), s.count(RefusedRequest))
	}
	for _, line := range strings.Split(s.logs.String(), "\n") {
		if strings.Contains(line, "refused") && !strings.Contains(line, `"level":"DEBUG"`) {
			t.Errorf("a stranger's refusal is in the log above debug level: %s", line)
		}
	}
	if n := strings.Count(s.logs.String(), "was refused"); n != 5 {
		t.Errorf("%d refusals are in the log at debug level, want 5", n)
	}
	// A holder of a certificate that is refused is told to the operator.
	s.revokeBinding("cl-1")
	if got, err := s.whoami(s.client(a.cert)); err != nil || got.status != http.StatusForbidden {
		t.Fatalf("the agent whose binding was revoked: %d, %v", got.status, err)
	}
	found := false
	for _, line := range strings.Split(s.logs.String(), "\n") {
		found = found || (strings.Contains(line, `"reason":"revoked"`) && strings.Contains(line, `"level":"INFO"`))
	}
	if !found {
		t.Errorf("the refusal of a certificate's holder is not in the log at info level:\n%s", s.logs)
	}
}

// endingStore is a store whose caller is told to end at the moment the
// identity is to be kept, and which honours the context it is given, as a
// Kubernetes client does.
type endingStore struct {
	linkclient.MemoryStore
	end func()
}

func (e *endingStore) Save(ctx context.Context, id *linkclient.Identity) error {
	if e.end != nil {
		e.end()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return e.MemoryStore.Save(ctx, id)
}

// A pod told to end, or a Lease lost, between the hub's answer and the
// write of the identity does not lose the join token, nor a renewal: once
// the hub has answered, the identity is kept apart from the caller's
// context. The caller ending while the answer is still on its way is
// TestAnEnrolmentTheHubSignedIsCarriedToItsEnd.
func TestAnIdentityTheHubSignedIsKeptThoughTheCallerEnds(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	store := &endingStore{}
	c, err := linkclient.New(linkclient.Config{HubURL: "https://" + s.addr, HubCAPEM: s.ca.CertificatePEM(), ClusterID: "cl-1", Store: store})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	ctx, end := context.WithCancel(context.Background())
	store.end = end
	if err := c.Enrol(ctx, s.joinToken("cl-1", time.Hour).file); err != nil {
		t.Fatalf("the enrolment of a caller that ended while the identity was kept: %v", err)
	}
	enrolled, err := store.Load(context.Background())
	if err != nil || enrolled == nil {
		t.Fatalf("the join token is spent and the identity was not kept: %v", err)
	}
	ctx, end = context.WithCancel(context.Background())
	store.end = end
	if err := c.Renew(ctx); err != nil {
		t.Fatalf("the renewal of a caller that ended while the identity was kept: %v", err)
	}
	renewed, _ := store.Load(context.Background())
	if renewed == nil || bytes.Equal(renewed.Certificate, enrolled.Certificate) {
		t.Error("the renewed certificate was not kept")
	}
	if c.Binding() == "" {
		t.Error("the client names no binding")
	}
}

// slowAnswers is a TCP proxy to the hub that holds back everything the hub
// sends by the delay: an answer that is on its way.
func slowAnswers(t *testing.T, hub string, delay time.Duration) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			agent, err := ln.Accept()
			if err != nil {
				return
			}
			up, err := net.Dial("tcp", hub)
			if err != nil {
				_ = agent.Close()
				continue
			}
			go func() { _, _ = io.Copy(up, agent); _ = up.Close() }()
			go func() {
				defer agent.Close()
				buf := make([]byte, 32<<10)
				for {
					n, err := up.Read(buf)
					if n > 0 {
						time.Sleep(delay)
						if _, werr := agent.Write(buf[:n]); werr != nil {
							return
						}
					}
					if err != nil {
						return
					}
				}
			}()
		}
	}()
	return ln.Addr().String()
}

// The caller ends while the hub's answer to an enrolment is on its way:
// the hub has signed and the join token is spent. The call is carried to
// its end and the identity is kept; the token is not lost.
func TestAnEnrolmentTheHubSignedIsCarriedToItsEnd(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	mem := &linkclient.MemoryStore{}
	c, err := linkclient.New(linkclient.Config{HubURL: "https://" + slowAnswers(t, s.addr, 300*time.Millisecond), HubCAPEM: s.ca.CertificatePEM(), ClusterID: "cl-1", Store: mem})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	ctx, end := context.WithCancel(context.Background())
	defer end()
	// The caller ends at the moment the hub has committed the enrolment:
	// its answer is then held back by the proxy.
	go func() {
		for {
			s.mu.Lock()
			signed := len(s.enrolled) > 0
			s.mu.Unlock()
			if signed {
				end()
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	err = c.Enrol(ctx, s.joinToken("cl-1", time.Hour).file)
	if ctx.Err() == nil {
		t.Fatal("the caller did not end during the call: the test saw nothing")
	}
	if err != nil {
		t.Fatalf("the hub signed, the caller ended, and the enrolment was given up: %v", err)
	}
	if saved, _ := mem.Load(context.Background()); saved == nil {
		t.Fatal("the join token is spent and no identity was kept")
	}
	if _, err := c.Hello(context.Background(), linkclient.Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1}); err != nil {
		t.Errorf("Hello with the identity that was kept: %v", err)
	}
	// A caller that had ended before the call sends nothing.
	fresh, _ := s.agentClient("cl-1")
	tk := s.joinToken("cl-1", time.Hour)
	if err := fresh.Enrol(ctx, tk.file); err == nil {
		t.Error("an enrolment was begun for a caller that had ended")
	}
	if got := s.tokenState(tk.id); got != "active" {
		t.Errorf("the token of a call that was not begun is %q", got)
	}
}

// With the hub's attach handler, a connection without a certificate also
// reaches the attach paths, as sent, and nothing else; without it those
// paths are refused like any other; a connection with a certificate never
// reaches them.
func TestTheAttachPathsWithoutACertificate(t *testing.T) {
	s := newStand(t)
	a := s.attach("cl-1")
	s.join(a)
	none := s.client()
	attachPaths := []string{"/attach/minosd_attach_" + strings.Repeat("A", 43), "/attach/minosd_attach_x/claim", "/attach.sh", "/clients/checksums.txt", "/link-ca.pem"}
	others := []string{"/", "/attach", "/attach/", "/clients/", "/attach.sh/", "/link-ca.pem/x", "//attach/x", "/a/../attach.sh", "/attach%2Fx", "/api/v1alpha1/clusters", WhoAmIPath, linkv1alpha1connect.AgentLinkHelloProcedure}

	// Not given: refused as before.
	for _, p := range attachPaths {
		if status, reason, _ := s.post(none, http.MethodGet, p, nil, nil); status != http.StatusUnauthorized || reason != string(RefusedCertificate) {
			t.Errorf("GET %s with no attach handler: %d %q", p, status, reason)
		}
	}

	var got []string
	s.server.ServeAttach(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.Path)
		w.WriteHeader(http.StatusTeapot)
	}))
	for _, p := range attachPaths {
		if status, _, _ := s.post(none, http.MethodGet, p, nil, nil); status != http.StatusTeapot {
			t.Errorf("GET %s without a certificate: %d, want the attach handler", p, status)
		}
	}
	for _, p := range others {
		if status, reason, _ := s.post(none, http.MethodGet, p, nil, nil); status == http.StatusTeapot || (status != http.StatusUnauthorized && status != http.StatusBadRequest && status != http.StatusMovedPermanently && status != http.StatusNotFound) || (status == http.StatusUnauthorized && reason != string(RefusedCertificate)) {
			t.Errorf("GET %s without a certificate: %d %q, want refused", p, status, reason)
		}
	}
	// With a certificate the attach paths are no calls of the link.
	for _, p := range attachPaths {
		if status, _, _ := s.post(s.client(a.cert), http.MethodGet, p, nil, nil); status == http.StatusTeapot {
			t.Errorf("GET %s with a certificate reached the attach handler", p)
		}
	}
	if len(got) != len(attachPaths) {
		t.Errorf("the attach handler was given %v", got)
	}
	// The enrolment still answers.
	if status, reason, _ := s.post(none, http.MethodPost, EnrolPath, nil, nil); status == http.StatusTeapot || reason != string(RefusedJoin) {
		t.Errorf("the enrolment with an attach handler: %d %q", status, reason)
	}
}
