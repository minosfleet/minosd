//go:build devserver

package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fakeListener is bound nowhere and reports the address a test gives it.
type fakeListener struct {
	addr   net.Addr
	closed bool
}

func (l *fakeListener) Accept() (net.Conn, error) { return nil, errors.New("fake listener") }
func (l *fakeListener) Close() error              { l.closed = true; return nil }
func (l *fakeListener) Addr() net.Addr            { return l.addr }

// replaceListen makes listenLoopback bind through fn for the test.
func replaceListen(t *testing.T, fn func(network, addr string) (net.Listener, error)) {
	t.Helper()
	old := netListen
	netListen = fn
	t.Cleanup(func() { netListen = old })
}

// An address that is not a loopback IP address in digits is refused before
// anything is bound, "localhost" and every other name included.
func TestListenLoopbackRefusesBeforeBinding(t *testing.T) {
	bound := 0
	replaceListen(t, func(string, string) (net.Listener, error) {
		bound++
		return &fakeListener{addr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}}, nil
	})
	for _, bad := range []string{
		"0.0.0.0:8787", ":8787", "10.0.0.1:80", "[::]:80", "192.0.2.1:8787",
		"localhost:8787", "LOCALHOST:8787", "example.com:80", "localhost.:1",
		"[::1%lo0]:8787", "127.0.0.1", "nonsense", "",
	} {
		ln, err := listenLoopback(bad)
		if err == nil {
			t.Errorf("%q accepted", bad)
			_ = ln.Close()
		}
	}
	if bound != 0 {
		t.Errorf("%d addresses were bound before they were refused", bound)
	}
}

// What counts is the address the listener really has: a listener that ends
// up anywhere but on the loopback interface is closed and refused, whatever
// the text of -listen said.
func TestListenLoopbackChecksTheBoundAddress(t *testing.T) {
	for name, addr := range map[string]net.Addr{
		"every interface":   &net.TCPAddr{IP: net.IPv4zero, Port: 8787},
		"every interface 6": &net.TCPAddr{IP: net.IPv6unspecified, Port: 8787},
		"another interface": &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 8787},
		"no address":        &net.TCPAddr{Port: 8787},
		"not TCP":           &net.UnixAddr{Name: "/nowhere", Net: "unix"},
		"nil TCP":           (*net.TCPAddr)(nil),
	} {
		fake := &fakeListener{addr: addr}
		replaceListen(t, func(string, string) (net.Listener, error) { return fake, nil })
		ln, err := listenLoopback("127.0.0.1:8787")
		if err == nil || ln != nil {
			t.Errorf("%s: a listener bound to %v was accepted", name, addr)
		}
		if !fake.closed {
			t.Errorf("%s: the refused listener was left open", name)
		}
	}
}

func TestListenLoopbackBindsLoopback(t *testing.T) {
	ln, err := listenLoopback("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if !ln.Addr().(*net.TCPAddr).IP.IsLoopback() {
		t.Errorf("bound to %v", ln.Addr())
	}
}

// run itself must refuse: with the guard taken out of run, it would serve
// here until the context ends and return nil.
func TestRunRefusesAnythingButLoopback(t *testing.T) {
	for _, bad := range []string{"0.0.0.0:0", ":0", "[::]:0", "localhost:0"} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		served := false
		err := run(ctx, bad, "", "demo", func(net.Addr) { served = true; cancel() })
		cancel()
		if err == nil || !strings.Contains(err.Error(), "not a loopback") {
			t.Errorf("run on %q: %v, want a refusal", bad, err)
		}
		if served {
			t.Errorf("run on %q started serving", bad)
		}
	}
}

// run must not serve on a listener it did not get from listenLoopback: here
// every bind lands on another interface, and run has to refuse.
func TestRunUsesTheGuardedListener(t *testing.T) {
	fake := &fakeListener{addr: &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 8787}}
	replaceListen(t, func(string, string) (net.Listener, error) { return fake, nil })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	served := false
	err := run(ctx, "127.0.0.1:0", "", "demo", func(net.Addr) { served = true; cancel() })
	if err == nil || served || !fake.closed {
		t.Errorf("run on a listener bound elsewhere: err %v, served %v, closed %v", err, served, fake.closed)
	}
}

// The server run starts is the guarded one: it answers its own address and
// refuses another Host and another site.
func TestRunServesItsOwnOriginOnly(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan net.Addr, 1)
	done := make(chan error, 1)
	go func() { done <- run(ctx, "127.0.0.1:0", "", "demo", func(a net.Addr) { ready <- a }) }()
	var addr net.Addr
	select {
	case addr = <-ready:
	case err := <-done:
		t.Fatalf("run ended early: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("run did not start")
	}
	if err := requireLoopback(addr); err != nil {
		t.Fatal(err)
	}
	url := "http://" + addr.String() + "/api/v1alpha1/clusters"
	do := func(method string, change func(*http.Request)) int {
		t.Helper()
		req, err := http.NewRequest(method, url, strings.NewReader(`{"name":"from-a-test"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		change(req)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		_, _ = io.Copy(io.Discard, res.Body)
		return res.StatusCode
	}
	if got := do(http.MethodGet, func(*http.Request) {}); got != http.StatusOK {
		t.Errorf("its own address: %d", got)
	}
	if got := do(http.MethodGet, func(r *http.Request) { r.Host = "rebound.example:" + portOf(addr) }); got != http.StatusForbidden {
		t.Errorf("another Host: %d, want 403", got)
	}
	if got := do(http.MethodPost, func(r *http.Request) {
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		r.Header.Set("Origin", "https://other.example")
	}); got != http.StatusForbidden {
		t.Errorf("a POST from another site: %d, want 403", got)
	}
	if got := do(http.MethodPost, func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-origin") }); got != http.StatusCreated {
		t.Errorf("a POST from its own page: %d, want 201", got)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("run: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("run did not stop")
	}
}

func portOf(a net.Addr) string {
	_, port, _ := net.SplitHostPort(a.String())
	return port
}

func TestLocalOnly(t *testing.T) {
	const secret = "reached the server"
	h := localOnly(8787, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, secret) }))
	type request struct {
		name, method, host, site, origin string
		repeat                           string // a header sent twice
		ok                               bool
	}
	cases := []request{
		// The Host header: DNS rebinding sends the attacker's name.
		{name: "127.0.0.1", host: "127.0.0.1:8787", ok: true},
		{name: "localhost", host: "localhost:8787", ok: true},
		{name: "localhost in capitals", host: "LocalHost:8787", ok: true},
		{name: "::1", host: "[::1]:8787", ok: true},
		{name: "a rebound name", host: "rebound.example:8787"},
		{name: "a rebound name without a port", host: "rebound.example"},
		{name: "a name under localhost", host: "x.localhost:8787"},
		{name: "a name that ends like the address", host: "127.0.0.1.example:8787"},
		{name: "another port", host: "127.0.0.1:5173"},
		{name: "no port", host: "127.0.0.1"},
		{name: "another loopback address", host: "127.0.0.2:8787"},
		{name: "every interface", host: "0.0.0.0:8787"},
		{name: "a LAN address", host: "192.0.2.1:8787"},
		{name: "no Host", host: ""},
		{name: "a trailing dot", host: "localhost.:8787"},
		{name: "user information", host: "127.0.0.1:8787@rebound.example"},

		// Sec-Fetch-Site decides when the browser sends it, for any method.
		{name: "its own page", host: "127.0.0.1:8787", site: "same-origin", ok: true},
		{name: "typed by the user", host: "127.0.0.1:8787", site: "none", ok: true},
		{name: "its own page, POST", method: http.MethodPost, host: "127.0.0.1:8787", site: "same-origin", origin: "http://127.0.0.1:8787", ok: true},
		{name: "behind the proxy of the dev build, POST", method: http.MethodPost, host: "127.0.0.1:8787", site: "same-origin", origin: "http://127.0.0.1:5173", ok: true},
		{name: "another site, GET", host: "127.0.0.1:8787", site: "cross-site"},
		{name: "another site, POST", method: http.MethodPost, host: "127.0.0.1:8787", site: "cross-site", origin: "https://other.example"},
		{name: "another site that claims this origin", method: http.MethodPost, host: "127.0.0.1:8787", site: "cross-site", origin: "http://127.0.0.1:8787"},
		{name: "another port of localhost, POST", method: http.MethodPost, host: "localhost:8787", site: "same-site", origin: "http://localhost:3000"},
		{name: "another site, DELETE", method: http.MethodDelete, host: "127.0.0.1:8787", site: "cross-site"},
		{name: "an unknown value", host: "127.0.0.1:8787", site: "Same-Origin"},
		{name: "Sec-Fetch-Site twice", host: "127.0.0.1:8787", site: "same-origin", repeat: "Sec-Fetch-Site"},

		// Without Sec-Fetch-Site, Origin must be this server.
		{name: "this origin", method: http.MethodPost, host: "127.0.0.1:8787", origin: "http://127.0.0.1:8787", ok: true},
		{name: "this origin by name", method: http.MethodPost, host: "localhost:8787", origin: "http://localhost:8787", ok: true},
		{name: "another origin", method: http.MethodPost, host: "127.0.0.1:8787", origin: "https://other.example"},
		{name: "another origin, GET", host: "127.0.0.1:8787", origin: "https://other.example"},
		{name: "another port", method: http.MethodPost, host: "127.0.0.1:8787", origin: "http://127.0.0.1:5173"},
		{name: "another name of this server", method: http.MethodPost, host: "127.0.0.1:8787", origin: "http://localhost:8787"},
		{name: "another scheme", method: http.MethodPost, host: "127.0.0.1:8787", origin: "https://127.0.0.1:8787"},
		{name: "an opaque origin", method: http.MethodPost, host: "127.0.0.1:8787", origin: "null"},
		{name: "Origin twice", method: http.MethodPost, host: "127.0.0.1:8787", origin: "http://127.0.0.1:8787", repeat: "Origin"},

		// Neither header: not a browser acting for a page.
		{name: "a command-line client, POST", method: http.MethodPost, host: "127.0.0.1:8787", ok: true},
	}
	for _, c := range cases {
		method := c.method
		if method == "" {
			method = http.MethodGet
		}
		req := httptest.NewRequest(method, "/api/v1alpha1/clusters", nil)
		req.Host = c.host
		if c.site != "" {
			req.Header.Set("Sec-Fetch-Site", c.site)
		}
		if c.origin != "" {
			req.Header.Set("Origin", c.origin)
		}
		if c.repeat != "" {
			req.Header.Add(c.repeat, req.Header.Get(c.repeat))
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		reached := strings.Contains(rec.Body.String(), secret)
		switch {
		case c.ok && (!reached || rec.Code != http.StatusOK):
			t.Errorf("%s: refused (%d)", c.name, rec.Code)
		case !c.ok && (reached || rec.Code != http.StatusForbidden):
			t.Errorf("%s: %d, reached the server: %v; want 403", c.name, rec.Code, reached)
		}
		if !c.ok {
			for _, sent := range []string{"rebound.example", "other.example"} {
				if strings.Contains(rec.Body.String(), sent) {
					t.Errorf("%s: the refusal repeats the request", c.name)
				}
			}
		}
	}
}

// On port 80 a browser leaves the port out of Host.
func TestLocalOnlyOnPort80(t *testing.T) {
	h := localOnly(80, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for host, want := range map[string]int{"127.0.0.1": 200, "localhost:80": 200, "[::1]": 200, "rebound.example": 403} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Host = host
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s: %d, want %d", host, rec.Code, want)
		}
	}
}
