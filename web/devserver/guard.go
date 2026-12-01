//go:build devserver

package main

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
)

// The server accepts every request without a credential, so three things
// keep it to the developer's own browser: it listens on a loopback address
// only, it answers only requests addressed to that address by name, and it
// refuses requests a browser makes on behalf of another site.

// netListen is net.Listen; a test replaces it to see what would be bound.
var netListen = net.Listen

// listenLoopback opens the listener of the server. The address must be a
// loopback IP address in so many digits: a name, "localhost" included, is
// resolved by the machine's configuration and is not trusted to stay on the
// loopback interface. After binding, the address the listener really has is
// checked again, and a listener anywhere else is closed before it is used.
func listenLoopback(addr string) (net.Listener, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("listen address %q: %w", addr, err)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || ip.Zone() != "" || !ip.IsLoopback() {
		return nil, fmt.Errorf("listen address %q is not a loopback IP address (use 127.0.0.1 or [::1], not a name): the development server checks no credential", addr)
	}
	ln, err := netListen("tcp", addr)
	if err != nil {
		return nil, err
	}
	if err := requireLoopback(ln.Addr()); err != nil {
		_ = ln.Close()
		return nil, err
	}
	return ln, nil
}

// requireLoopback refuses any bound address that is not a TCP address on
// the loopback interface, including one it cannot read.
func requireLoopback(bound net.Addr) error {
	tcp, ok := bound.(*net.TCPAddr)
	if !ok || tcp == nil || !tcp.IP.IsLoopback() {
		return fmt.Errorf("the listener is bound to %v, which is not a loopback address: the development server checks no credential", bound)
	}
	return nil
}

// localOnly wraps the whole server, pages and API alike.
//
// The Host header must name the loopback interface and the port the server
// listens on. A page of another site whose name was re-pointed at 127.0.0.1
// (DNS rebinding) still sends its own name there, and is refused.
//
// A request a browser sends for another site is refused whatever its
// method: Sec-Fetch-Site, which every current browser sets and a page
// cannot change, must be "same-origin" or "none" (an address typed or
// opened by the user). "same-site" is refused too: every port of localhost
// is the same site. A browser that sends no Sec-Fetch-Site is judged by
// Origin, which must be this server. A request with neither header does not
// come from a browser acting for a page, and passes.
//
// A refusal repeats nothing of the request.
func localOnly(port int, next http.Handler) http.Handler {
	hosts := map[string]bool{}
	for _, name := range []string{"localhost", "127.0.0.1", "[::1]"} {
		hosts[name+":"+strconv.Itoa(port)] = true
		if port == 80 {
			hosts[name] = true
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.ToLower(r.Host)
		if !hosts[host] {
			refuse(w, "the Host header does not name this server's loopback address and port")
			return
		}
		site, origin := r.Header.Values("Sec-Fetch-Site"), r.Header.Values("Origin")
		switch {
		case len(site) > 1 || len(origin) > 1:
			refuse(w, "a Sec-Fetch-Site or Origin header is repeated")
			return
		case len(site) == 1:
			if site[0] != "same-origin" && site[0] != "none" {
				refuse(w, "the request comes from another site")
				return
			}
		case len(origin) == 1:
			if strings.ToLower(origin[0]) != "http://"+host {
				refuse(w, "the request comes from another origin")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func refuse(w http.ResponseWriter, why string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusForbidden)
	_, _ = fmt.Fprintf(w, "devserver: refused: %s\n", why)
}
