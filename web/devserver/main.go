//go:build devserver

// Command devserver serves the in-memory implementation of the minosd API
// with an invented fleet, and optionally the built web interface, for
// developing and testing the interface. It is not the hub: it checks no
// credential, keeps everything in memory, listens on a loopback address
// only and answers only its own origin (guard.go).
//
// It never ships. Every file of this package carries the build constraint
// "devserver", so a go command without that tag (go build ./..., go install
// ./..., go vet ./..., a release build) finds no Go files here; "make
// ship-check" fails if that stops being true.
//
//	go run -tags devserver ./web/devserver -listen 127.0.0.1:8787 -static web/dist
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/getkin/kin-openapi/openapi3filter"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/web"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8787", "loopback IP address and port to listen on (127.0.0.1 or [::1]; names are refused)")
	static := flag.String("static", "", "directory of the built interface to serve next to the API (empty: API only)")
	fleet := flag.String("fleet", "demo", "invented fleet to start with: demo (48 clusters) or large (1,000 pending clusters)")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ready := func(addr net.Addr) {
		fmt.Printf("devserver: http://%s (fleet %s, interface %q)\n", addr, *fleet, *static)
	}
	if err := run(ctx, *listen, *static, *fleet, ready); err != nil {
		log.Fatal(err)
	}
}

// run serves until ctx is done. The listener comes from listenLoopback and
// from nowhere else, and every request passes localOnly (see guard.go).
// ready is called once with the bound address, before the first request is
// accepted.
func run(ctx context.Context, listen, static, fleet string, ready func(net.Addr)) error {
	ln, err := listenLoopback(listen)
	if err != nil {
		return err
	}
	defer ln.Close()
	srv := memory.New(500 * time.Millisecond)
	// The demo's intents are of the patches form, as earlier releases left
	// them; what a person starts here starts as in the hub.
	srv.PatchesStart = true
	if err := seed(srv, fleet, time.Now().UTC()); err != nil {
		return err
	}
	srv.PatchesStart = false
	h, err := newHandler(srv, static)
	if err != nil {
		return err
	}
	port := ln.Addr().(*net.TCPAddr).Port // a TCP address: listenLoopback checked it
	hs := &http.Server{Handler: localOnly(port, h), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = hs.Shutdown(shutdown)
	}()
	ready(ln.Addr())
	if err := hs.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// acceptAnyCredential stands in for sign-in, which the in-memory server does
// not have. Development and tests only.
func acceptAnyCredential(context.Context, *openapi3filter.AuthenticationInput) error { return nil }

// newHandler serves the API under /api/ and, when static is set, the built
// interface everywhere else, through the hub's own handler of the interface
// (package web): the same addresses, caching and security headers, so the
// smoke test runs under the policy the hub sends.
func newHandler(srv *memory.Server, static string) (http.Handler, error) {
	api, err := httpapi.NewHandler(srv, httpapi.Options{Authenticate: acceptAnyCredential, Auditor: srv})
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.Handle("/api/", api)
	mux.Handle("/dev/", devHandler(srv))
	if static != "" {
		ui, err := web.NewHandler(os.DirFS(static))
		if err != nil {
			return nil, fmt.Errorf("static directory: %w", err)
		}
		mux.Handle("/", ui)
	}
	return mux, nil
}
