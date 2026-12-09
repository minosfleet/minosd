// Package readyz asks one control plane's API server whether it is ready:
// an HTTPS GET of /readyz at the machine's own address and port, as the
// agent's own service account, the server's certificate checked against
// the cluster's CA that the pod mounts. Only the status code is read; the
// body is never kept, logged or returned.
//
// It is in the manage build only: the gates of the upgrade and apply
// engines read it.
package readyz

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"

	"k8s.io/client-go/rest"
)

// Path is the one path asked. Kubernetes grants it to every authenticated
// account (the ClusterRole system:public-info-viewer), so no right is
// added for it.
const Path = "/readyz"

// MaxTimeout bounds one read when the caller's context gives a longer
// time, or none.
const MaxTimeout = 10 * time.Second

// maxBody is what is drained of an answer before the connection closes;
// none of it is looked at.
const maxBody = 4 << 10

// The classes of an answer that is not ready. They are all the reader
// says: never the body, never the error's text.
const (
	ClassRefused     = "refused"     // nothing listens at the address and port
	ClassTimeout     = "timeout"     // no answer in time
	ClassTLS         = "tls"         // the certificate did not verify, or the peer spoke no TLS
	ClassUnreachable = "unreachable" // any other failure to reach it
	ClassCanceled    = "canceled"    // the caller called the read off
	ClassAddress     = "address"     // the address or the port is not one the reader asks
	// ClassNotAPIServer is a certificate the cluster's CA signed for the
	// address whose subject is not the API server's: refused in the
	// handshake, before the request.
	ClassNotAPIServer = "notAPIServer"
)

// The subject of the API server's serving certificate as Talos issues it
// (KubernetesDynamicCertsController, the same in Talos 1.13 and 1.14):
// CommonName kube-apiserver, Organization kube-master. Another certificate
// the cluster's CA signs for a node's address, a kubelet's serving
// certificate (system:node:<name>, system:nodes) above all, does not carry
// it: the token goes only to a server that does.
const (
	APIServerCommonName   = "kube-apiserver"
	APIServerOrganization = "kube-master"
)

// errNotAPIServer is the handshake's refusal of such a certificate.
var errNotAPIServer = errors.New("readyz: the certificate is not the API server's")

// verifyAPIServer is the check of the subject, after the chain and the
// address were verified: exactly the API server's CommonName and only its
// Organization.
func verifyAPIServer(cs tls.ConnectionState) error {
	if len(cs.VerifiedChains) == 0 || len(cs.VerifiedChains[0]) == 0 {
		return errNotAPIServer
	}
	sub := cs.VerifiedChains[0][0].Subject
	if sub.CommonName != APIServerCommonName || len(sub.Organization) != 1 || sub.Organization[0] != APIServerOrganization {
		return errNotAPIServer
	}
	return nil
}

// transport is the one request's transport: straight to the machine,
// never through a proxy of the environment, no connection kept, the
// certificate held to the API server's subject.
func transport(tlsCfg *tls.Config) *http.Transport {
	tlsCfg.VerifyConnection = verifyAPIServer
	return &http.Transport{
		Proxy:                  nil,
		DialContext:            (&net.Dialer{}).DialContext,
		TLSClientConfig:        tlsCfg,
		DisableKeepAlives:      true,
		MaxResponseHeaderBytes: 64 << 10,
	}
}

// Error is a read that did not end in 200: its class, or the status code
// the server answered ("status 503").
type Error struct{ class string }

func (e *Error) Error() string { return "readyz: the API server did not answer ready: " + e.class }

// Class is the class of the failure, as the agent's log says it.
func (e *Error) Class() string { return e.class }

// StatusClass is the class of an answer with that status code.
func StatusClass(code int) string { return "status " + strconv.Itoa(code) }

// Reader asks the API servers. It holds the in-cluster configuration only
// for its token source and its CA; the configuration's host (the
// cluster's Service) is never asked.
type Reader struct {
	base *rest.Config
}

// ErrNotInPod is InCluster's answer outside a pod with a service account.
var ErrNotInPod = errors.New("readyz: this process does not run in a pod with a service account")

// InCluster is a reader with the pod's service account token and the
// cluster's CA, as Kubernetes mounts them into the pod.
func InCluster() (*Reader, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, ErrNotInPod
	}
	return New(cfg)
}

// New is a reader with cfg's bearer token (or token file) and CA (data or
// file). It refuses a configuration without a token, without a CA, or that
// skips the server's verification: a read that cannot be checked is never
// made.
func New(cfg *rest.Config) (*Reader, error) {
	if cfg == nil {
		return nil, errors.New("readyz: no configuration")
	}
	if cfg.BearerToken == "" && cfg.BearerTokenFile == "" {
		return nil, errors.New("readyz: the configuration has no service account token")
	}
	if cfg.Insecure || (len(cfg.CAData) == 0 && cfg.CAFile == "") {
		return nil, errors.New("readyz: the configuration has no cluster CA to check the API server by")
	}
	base := &rest.Config{
		BearerToken:     cfg.BearerToken,
		BearerTokenFile: cfg.BearerTokenFile,
		TLSClientConfig: rest.TLSClientConfig{CAData: cfg.CAData, CAFile: cfg.CAFile},
		UserAgent:       "minosd-agent",
	}
	return &Reader{base: base}, nil
}

// Ready asks https://<addr>:<port>/readyz once: nil only for an answer
// 200; an *Error with the class otherwise. addr is an IP address; the
// server's certificate must chain to the cluster's CA, name addr (Talos
// puts every node address in the API server's certificate) and carry the
// API server's subject, all checked in the handshake before anything of
// the request is sent. Redirects are not followed.
func (r *Reader) Ready(ctx context.Context, addr string, port int) error {
	a, err := netip.ParseAddr(addr)
	if err != nil || a.Zone() != "" || a.String() != addr || port < 1 || port > 65535 {
		return &Error{ClassAddress}
	}
	ctx, cancel := context.WithTimeout(ctx, MaxTimeout)
	defer cancel()
	cfg := rest.CopyConfig(r.base)
	cfg.TLSClientConfig.ServerName = addr
	tlsCfg, err := rest.TLSConfigFor(cfg)
	if err != nil || tlsCfg == nil || tlsCfg.RootCAs == nil || tlsCfg.InsecureSkipVerify {
		// The CA could not be read: nothing is asked without it.
		return &Error{ClassTLS}
	}
	tr := transport(tlsCfg)
	defer tr.CloseIdleConnections()
	rt, err := rest.HTTPWrappersForConfig(cfg, tr)
	if err != nil {
		return &Error{ClassUnreachable}
	}
	client := &http.Client{
		Transport: rt,
		// A redirect would carry the token elsewhere: it is an answer
		// that is not 200.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	u := url.URL{Scheme: "https", Host: net.JoinHostPort(addr, strconv.Itoa(port)), Path: Path}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return &Error{ClassAddress}
	}
	resp, err := client.Do(req)
	if err != nil {
		return &Error{classOf(ctx, err)}
	}
	_, _ = io.CopyN(io.Discard, resp.Body, maxBody)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return &Error{StatusClass(resp.StatusCode)}
	}
	return nil
}

// classOf is the class of a failed request.
func classOf(ctx context.Context, err error) string {
	var (
		verr  *tls.CertificateVerificationError
		uaerr x509.UnknownAuthorityError
		herr  x509.HostnameError
		cierr x509.CertificateInvalidError
		rherr tls.RecordHeaderError
		alert tls.AlertError
		nerr  net.Error
	)
	switch {
	case errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled):
		return ClassCanceled
	case errors.Is(err, errNotAPIServer):
		return ClassNotAPIServer
	case errors.Is(err, syscall.ECONNREFUSED):
		return ClassRefused
	case errors.As(err, &verr), errors.As(err, &uaerr), errors.As(err, &herr), errors.As(err, &cierr),
		errors.As(err, &rherr), errors.As(err, &alert),
		// net/http turns a peer that answers TLS with plain HTTP into an
		// error of its own, with this text and no type.
		strings.Contains(err.Error(), "server gave HTTP response to HTTPS client"):
		return ClassTLS
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded),
		errors.As(err, &nerr) && nerr.Timeout():
		return ClassTimeout
	}
	return ClassUnreachable
}

// Dial opens a TCP connection to a machine's port and closes it at once:
// nothing is written to it. The apply engine's gates ask it after a try,
// to tell that a firewall change still lets new connections in.
func Dial(ctx context.Context, addr string, port int) error {
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(addr, strconv.Itoa(port)))
	if err != nil {
		return err
	}
	return c.Close()
}
