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
	"time"

	"github.com/cosi-project/runtime/pkg/safe"
	machineconfig "github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/config"
	configres "github.com/siderolabs/talos/pkg/machinery/resources/config"
	"github.com/siderolabs/talos/pkg/machinery/resources/k8s"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/minosfleet/minosd/internal/agent/observe"
)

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
// socket, signs a certificate and makes a client with it. The PEM slice of
// the CA key the configuration gives is cleared on every path once taken;
// the configuration itself is dropped when it returns.
func (a *Access) signKube(ctx context.Context) (*entry, error) {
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
	return a.signFor(mc.Provider(), nn.TypedSpec().Nodename)
}

// signFor is signKube once the configuration and the node name are read:
// it bounds the configuration, takes what the signing needs of it, signs
// and makes the client.
func (a *Access) signFor(cfg machineconfig.Provider, nodeName string) (*entry, error) {
	// The same bound as every reader of a machine's configuration in the
	// agent; a configuration whose length cannot be known is refused too,
	// since nothing after this judges it. The configuration is not split:
	// what is taken of it, the endpoint and the API servers' CA, is in
	// documents without a name, which no document of the agent's can be.
	if cfg == nil {
		return nil, ErrConfig
	}
	switch err := observe.WithinBound(cfg); {
	case errors.Is(err, observe.ErrConfigTooLarge):
		return nil, ErrConfigTooLarge
	case err != nil:
		return nil, ErrConfigNoText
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
	defer clear(issuing.Key)
	roots := x509.NewCertPool()
	for _, c := range cas.AcceptedCAs() {
		if c != nil {
			roots.AppendCertsFromPEM(c.Crt)
		}
	}
	s, err := sign(a.now(), issuing.Crt, issuing.Key, nodeName)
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
	return &entry{kube: cs, tr: tr, key: s.key, notBefore: s.notBefore, notAfter: s.notAfter}, nil
}

// kubeRefusal says whether the API server refused the certificate, or the
// agent the API server's: a response of 401, or a verification error of the
// transport by its type. Text is never read: an error of fn that only
// quotes such words, a webhook's for one, is not a refusal. A refusal of
// the agent's certificate in the handshake is not one either: crypto/tls
// hands the server's alert on inside a net.OpError with no exported type,
// so it reads as the API server away (kubeAway) and nothing is signed
// again; the API server refuses with a 401, not in the handshake.
func kubeRefusal(err error) bool {
	if err == nil {
		return false
	}
	var se *apierrors.StatusError
	if errors.As(err, &se) && se.Status().Code == http.StatusUnauthorized {
		return true
	}
	var verify *tls.CertificateVerificationError
	var unknown x509.UnknownAuthorityError
	var invalid x509.CertificateInvalidError
	var host x509.HostnameError
	if errors.As(err, &verify) || errors.As(err, &unknown) || errors.As(err, &invalid) || errors.As(err, &host) {
		return true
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
