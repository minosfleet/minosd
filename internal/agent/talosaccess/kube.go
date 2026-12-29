package talosaccess

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/siderolabs/talos/pkg/machinery/config/config"
	configres "github.com/siderolabs/talos/pkg/machinery/resources/config"
	"github.com/siderolabs/talos/pkg/machinery/resources/k8s"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// kubeConn is one signed certificate and the client made with it.
type kubeConn struct {
	cs        kubernetes.Interface
	tr        *http.Transport
	key       *held
	notBefore time.Time
	notAfter  time.Time
	refs      int
	retired   bool
}

func (k *kubeConn) close() {
	k.tr.CloseIdleConnections()
	k.key.drop()
}

// apiServerOf is where the agent reaches Kubernetes: KubePrism on the
// machine when it is on, else the cluster's endpoint.
func apiServerOf(cfg config.Config) (host, serverName string, ok bool) {
	if kp := cfg.K8sKubePrismConfig(); kp != nil && kp.Port() > 0 {
		return "https://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(kp.Port())), kp.TLSServerName(), true
	}
	if cc := cfg.K8sClusterConfig(); cc != nil {
		if u := cc.ClusterEndpoint(); u != nil && u.Scheme == "https" && u.Host != "" {
			return (&url.URL{Scheme: "https", Host: u.Host}).String(), "", true
		}
	}
	return "", "", false
}

// signKube reads the machine configuration and the node name over the
// socket, signs a certificate and makes a client with it. The parsed
// configuration is dropped when it returns.
func (a *Access) signKube(ctx context.Context) (*kubeConn, error) {
	sc, err := a.socketClient(ctx)
	if err != nil {
		return nil, ErrSocket
	}
	defer sc.Close() //nolint:errcheck
	cctx, cancel := socketContext(ctx)
	defer cancel()
	mc, err := safe.StateGetByID[*configres.MachineConfig](cctx, sc.COSI, configres.ActiveID)
	if err != nil {
		return nil, socketError(ctx, err, ErrConfig)
	}
	nn, err := safe.StateGetByID[*k8s.Nodename](cctx, sc.COSI, k8s.NodenameID)
	if err != nil {
		return nil, socketError(ctx, err, ErrNodeName)
	}
	cfg := mc.Provider()
	if cfg == nil {
		return nil, ErrConfig
	}
	host, serverName, ok := apiServerOf(cfg)
	if !ok {
		return nil, ErrConfig
	}
	if a.kubeAt != "" {
		host, serverName = a.kubeAt, ""
	}
	cas := cfg.K8sAPIServerCAConfig()
	if cas == nil {
		return nil, ErrNoIssuingCA
	}
	issuing := cas.IssuingCA()
	if issuing == nil || len(issuing.Key) == 0 {
		return nil, ErrNoIssuingCA
	}
	roots := x509.NewCertPool()
	for _, c := range cas.AcceptedCAs() {
		if c != nil {
			roots.AppendCertsFromPEM(c.Crt)
		}
	}
	s, err := sign(a.now(), issuing.Crt, issuing.Key, nn.TypedSpec().Nodename)
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{
		Proxy:               nil,
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:   true,
		TLSHandshakeTimeout: 10 * time.Second,
		IdleConnTimeout:     90 * time.Second,
		TLSClientConfig: &tls.Config{
			RootCAs:              roots,
			ServerName:           serverName,
			GetClientCertificate: s.key.get,
			MinVersion:           tls.VersionTLS12,
		},
	}
	cs, err := kubernetes.NewForConfig(&rest.Config{Host: host, Transport: tr, UserAgent: "minosd-agent"})
	if err != nil {
		s.key.drop()
		return nil, ErrSign
	}
	return &kubeConn{cs: cs, tr: tr, key: s.key, notBefore: s.notBefore, notAfter: s.notAfter}, nil
}

// kubeConn returns a held client for a call; stale, when set, is the one a
// call has just seen refused.
func (a *Access) kubeConn(ctx context.Context, stale *kubeConn) (*kubeConn, error) {
	if c, err, ok := a.heldKube(stale); ok {
		return c, err
	}
	if err := take(ctx, a.kubeTurn); err != nil {
		return nil, err
	}
	defer func() { <-a.kubeTurn }()
	if c, err, ok := a.heldKube(stale); ok {
		return c, err
	}
	n, err := a.signKube(ctx)

	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		if n != nil {
			n.close()
		}
		return nil, ErrClosed
	}
	if err != nil {
		if cur := a.kube; cur != nil && stale == nil {
			if valid, _ := lifeState(a.now(), cur.notBefore, cur.notAfter, kubeLife); valid {
				cur.refs++
				a.mu.Unlock()
				return cur, nil
			}
		}
		a.mu.Unlock()
		return nil, err
	}
	old := a.kube
	a.kube = n
	n.refs++
	closeOld := false
	if old != nil {
		old.retired = true
		closeOld = old.refs == 0
	}
	a.mu.Unlock()
	if closeOld {
		old.close()
	}
	return n, nil
}

func (a *Access) heldKube(stale *kubeConn) (c *kubeConn, err error, ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return nil, ErrClosed, true
	}
	cur := a.kube
	if cur == nil || cur == stale {
		return nil, nil, false
	}
	if _, fresh := lifeState(a.now(), cur.notBefore, cur.notAfter, kubeLife); !fresh {
		return nil, nil, false
	}
	cur.refs++
	return cur, nil, true
}

func (a *Access) releaseKube(c *kubeConn) {
	a.mu.Lock()
	c.refs--
	closeNow := c.retired && c.refs == 0
	a.mu.Unlock()
	if closeNow {
		c.close()
	}
}

// kubeRefusal says whether the API server refused the certificate: a 401,
// or a TLS refusal of the client or of the server's certificate.
func kubeRefusal(err error) bool {
	if err == nil {
		return false
	}
	if apierrors.IsUnauthorized(err) {
		return true
	}
	var unknown x509.UnknownAuthorityError
	var invalid x509.CertificateInvalidError
	if errors.As(err, &unknown) || errors.As(err, &invalid) {
		return true
	}
	var verify *tls.CertificateVerificationError
	if errors.As(err, &verify) {
		return true
	}
	msg := err.Error()
	for _, s := range tlsRefusals {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}

// kubeAway says whether the API server could not be reached at all.
func kubeAway(err error) bool {
	if err == nil || kubeRefusal(err) {
		return false
	}
	var op *net.OpError
	return errors.As(err, &op)
}
