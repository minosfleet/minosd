package talos

import (
	"errors"
	"net/http"
	"net/url"
	"os"
)

// ErrProxy is a proxy of the container's environment that is not taken.
// It names the variable's kind, never its value.
var ErrProxy = errors.New("talos form: a proxy in the container's environment is not an address without a user or password; the agent does not start")

// ErrProxyHTTPS is a proxy given as an https:// address. Go's client
// opens TLS to such a proxy with the transport's own settings, which are
// the hub's pin and the hub's name: the proxy's certificate would never
// be taken, and every call would fail. It is refused at the start.
var ErrProxyHTTPS = errors.New("talos form: the proxy in the container's environment is an https:// address, which the agent cannot use (its TLS to the proxy would be checked against the hub's pinned CA); give the proxy as an http:// address: the connection to the hub through it is TLS still; the agent does not start")

// proxyVars are the variables Go's HTTP client takes a proxy from. Talos
// gives a container only its document's own environment, not the
// machine's: a proxy to the hub is there only when attach wrote it.
var proxyVars = []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"}

// getenv is the system's, as Proxy reads it; a test replaces it.
var (
	osGetenv = os.Getenv
	getenv   = osGetenv
)

// Proxy is how the agent reaches the hub: through the proxy the
// container's own environment names, or straight when it names none. An
// https:// proxy is refused (ErrProxyHTTPS): the agent could not use it. A
// proxy address that holds a user or a password is refused: it would be a
// secret in a document that whoever reads the machine's configuration
// sees, and attach refuses one too. The hub's certificate is checked
// through the proxy as without it: the proxy carries the TLS connection
// and cannot read it. The machine's own apid and API servers, at loopback
// addresses, are never reached through it (Go's rule for loopback). Go
// also reads NO_PROXY: a hub named there is dialled straight.
func Proxy() (func(*http.Request) (*url.URL, error), error) {
	for _, name := range proxyVars {
		v := getenv(name)
		if v == "" {
			continue
		}
		u, err := url.Parse(v)
		if err != nil || u.User != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return nil, ErrProxy
		}
		if u.Scheme == "https" {
			return nil, ErrProxyHTTPS
		}
	}
	return http.ProxyFromEnvironment, nil
}
