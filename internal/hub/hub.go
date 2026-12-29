// Package hub puts the parts of minosd together into one process and runs
// the ones its role asks for.
//
// The parts are modules behind interfaces: the public API with sign-in and
// permissions, the agent gateway, the background jobs and the store. One
// binary runs all of them (--role=all, the default) or one of them, so that
// splitting the hub into a deployment per role is a matter of packaging.
package hub

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/audit"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub/agentimages"
	"github.com/minosfleet/minosd/internal/hub/apiserver"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/link"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/obs"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/postgres"
	"github.com/minosfleet/minosd/internal/store/sqlite"
	"github.com/minosfleet/minosd/internal/upgradetargets"
	"github.com/minosfleet/minosd/web"
)

// eventsKept is how many recent events a resuming stream can catch up on.
const eventsKept = 1000

// API is the public side of the hub, assembled: the handler to serve, and
// the parts other modules and tests reach.
type API struct {
	Handler http.Handler
	// AgentsAttach is what the agents' address serves to a connection
	// without a client certificate (link.Server.ServeAttach): the same
	// attach link fetch and minosctl files as Handler, and the link CA
	// certificate at apiserver.LinkCAPath. nil when the link CA is not
	// held by this process.
	AgentsAttach http.Handler
	Server       *apiserver.Server
	Auth         *auth.Service
	SignIn       *auth.SignIn
	Audit        *audit.Recorder
	Events       *events.Log
}

// APIOptions is what the public side is built from.
type APIOptions struct {
	Store   store.Store
	Log     *slog.Logger
	Metrics *obs.Metrics
	Tracing *obs.Tracing

	Auth auth.Config
	OIDC auth.OIDCConfig

	// Version is the hub's own version, which getHub reads.
	Version string

	// Wake and Done are passed to the API server; KeepAlive overrides the
	// interval of the event stream.
	Wake      func()
	Done      <-chan struct{}
	KeepAlive time.Duration

	// AgentStale and AgentSilence are passed to the API server; zero for
	// its defaults.
	AgentStale   time.Duration
	AgentSilence time.Duration

	// Interface, when set, serves every path outside /api/ and /auth/: the
	// web interface (package web). Without it those paths are "no such
	// path", as under /api/.
	Interface http.Handler

	// AttachLinks is what the hub needs to serve attach links at
	// /attach/<value>; a setting left empty makes it refuse to create them.
	AttachLinks apiserver.AttachLinks

	// TrustedProxies are the reverse proxies whose X-Forwarded-For names a
	// request's client, for the audit log and the limits per address;
	// empty: none, and the client is the address that connected.
	TrustedProxies auth.TrustedProxies

	// Clients are the minosctl archives served at /clients/; nil: none.
	// ClientsFetchBurst overrides how many fetches of them one source
	// address may make at once; tests set it.
	Clients           *clientFiles
	ClientsFetchBurst int

	// AttachFetchBurst overrides how many fetches of attach links one
	// source address may make at once; tests set it.
	AttachFetchBurst int

	// ApplyWord is passed to the API server: the agent link of the same
	// process, which tells a cluster's agent at once of a request made or
	// asked to stop. nil when this process has no link.
	ApplyWord func(clusterID string)

	// TalosVersions is passed to the API server: where the upgrade targets
	// read the Talos versions. nil answers that the hub has no list.
	TalosVersions upgradetargets.Source
	// KubernetesVersions likewise, for the Kubernetes versions.
	KubernetesVersions upgradetargets.KubeSource
}

// NewAPI assembles the public side: every request gets an id, a log line
// and a metric; a cross-site request that would change something is
// refused, and so is a body that is not JSON; the API is served behind the
// authenticator and the permission table; sign-in has its four paths; any
// other path under /api/ or /auth/ is "no such path"; a path under /attach/
// is the fetch of an attach link; the rest is the interface, when there is
// one.
func NewAPI(o APIOptions) (*API, error) {
	log := events.NewLog(eventsKept)
	rec := audit.NewRecorder(o.Store, log, o.Log)
	rec.OnFailure = o.Metrics.AuditFailure
	svc, err := auth.NewService(o.Auth, o.Store, o.Log)
	if err != nil {
		return nil, err
	}
	svc.OnRefused, svc.OnDenied = o.Metrics.AuthRefused, o.Metrics.AuthDenied
	signIn, err := auth.NewSignIn(svc, o.OIDC, rec, log)
	if err != nil {
		return nil, err
	}
	srv, err := apiserver.New(apiserver.Options{Version: o.Version, Store: o.Store, Events: log, Auth: svc, Log: o.Log, Wake: o.Wake, ApplyWord: o.ApplyWord, Done: o.Done, KeepAlive: o.KeepAlive, AgentStale: o.AgentStale, AgentSilence: o.AgentSilence, GroupsMaxAge: o.Auth.GroupsMaxAge, Login: signIn,
		BootstrapAdmin: o.Auth.BootstrapAdmin(), AttachLinks: o.AttachLinks, Audit: rec, TalosVersions: o.TalosVersions,
		KubernetesVersions: o.KubernetesVersions})
	if err != nil {
		return nil, err
	}

	// named tells the logs and the metrics which operation a request is,
	// and logs why a handler failed: the caller is told only "internal
	// error".
	named := func(next server.StrictHandlerFunc, operationID string) server.StrictHandlerFunc {
		id := lowerFirst(operationID)
		return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
			obs.SetOperation(ctx, id)
			resp, err := next(ctx, w, r, request)
			if err != nil {
				o.Log.ErrorContext(ctx, "handler failed", "operation", id, "error", err.Error())
			}
			return resp, err
		}
	}
	api, err := httpapi.NewHandler(srv, httpapi.Options{
		Authenticate: svc.Authenticate,
		Auditor:      apiserver.Auditor{Recorder: rec, Log: o.Log},
		// The last is the outermost: a call is named, then checked
		// against the permission table, then handled.
		Middlewares: []server.StrictMiddlewareFunc{svc.Authorize, named},
		// The address withPrincipalSlot read, through the trusted proxies.
		ClientAddress: func(r *http.Request) string {
			source, _ := auth.RequestClient(r.Context())
			return source
		},
	})
	if err != nil {
		return nil, err
	}

	mux := http.NewServeMux()
	auths := http.NewServeMux()
	signIn.Register(auths)
	for path, name := range map[string]string{auth.LoginPath: "signIn", auth.CLILoginPath: "signInCLI", auth.CallbackPath: "signInCallback", auth.LogoutPath: "signOut"} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			obs.SetOperation(r.Context(), name)
			if _, pattern := auths.Handler(r); pattern == "" {
				httpapi.WriteProblem(w, http.StatusMethodNotAllowed, "method not allowed")
				return
			}
			auths.ServeHTTP(w, r)
		})
	}
	if o.Interface == nil {
		mux.Handle("/", api)
	} else {
		// The API answers its own paths, and "no such path" as problem
		// details for every other path under /api and /auth, as it does
		// without the interface: a client of the API never gets a page.
		for _, prefix := range []string{"/api", "/api/", "/auth", "/auth/"} {
			mux.Handle(prefix, api)
		}
		ui := o.Interface
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			// The mux routes on the path as sent, so /api%2Fv1alpha1 or
			// /auth%2Flogin arrive here. Their decoded first segment is
			// still api or auth: they get what they got before the
			// interface, the API's answer, never a page.
			if first, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/"); first == "api" || first == "auth" {
				api.ServeHTTP(w, r)
				return
			}
			obs.SetOperation(r.Context(), "interface")
			ui.ServeHTTP(w, r)
		})
	}

	// The fetch of an attach link is outside the API and its credentials:
	// the link is the credential. It is answered before the paths of the
	// mux, which would redirect a path that is not clean.
	fetch := &attachFetch{srv: srv, log: o.Log, limits: newSourceLimits(o.AttachFetchBurst), reports: newSourceLimits(reportsBurst)}
	var h http.Handler = withAttachLinks(mux, fetch)
	// The minosctl of the hub's release, likewise outside the API: the
	// files of a public release, for the attach line.
	clients := &clientsFetch{files: o.Clients, version: o.Version, limits: newSourceLimits(cmp.Or(o.ClientsFetchBurst, clientsBurst))}
	h = withClients(h, clients)
	h = outsideChain(h, o, o.TrustedProxies)
	a := &API{Handler: h, Server: srv, Auth: svc, SignIn: signIn, Audit: rec, Events: log}
	// Without the script's sum (Run sets it only when the hub carries
	// minosctl) no line names the agents' address, so it serves nothing
	// of the attach either.
	if o.AttachLinks.AgentsServeAttach && len(o.AttachLinks.LinkCAPEM) > 0 && o.AttachLinks.ScriptSHA256 != "" {
		// The agents' address: the same fetch and files, with the same
		// limits per source, and the link CA; nothing of the API. Its
		// clients connect to it directly: no proxy names them.
		var ah http.Handler = withAttachLinks(linkCAOnly(o.AttachLinks.LinkCAPEM, newSourceLimits(cmp.Or(o.ClientsFetchBurst, clientsBurst))), fetch)
		ah = withClients(ah, clients)
		a.AgentsAttach = outsideChain(ah, o, nil)
	}
	return a, nil
}

// outsideChain wraps a handler of the public side with what every request
// of it gets: the request's client and id, the refusal of bodies that are
// not JSON and of cross-site writes, the log line and the metric, and
// nosniff.
func outsideChain(h http.Handler, o APIOptions, proxies auth.TrustedProxies) http.Handler {
	h = withPrincipalSlot(h, proxies)
	h = auth.JSONBodiesOnly(h)
	h = auth.CrossSiteProtection(h)
	h = obs.Middleware(o.Log, o.Metrics, o.Tracing, h)
	return withNoSniff(h)
}

// linkCAOperation names a read of the link CA on the agents' address.
const linkCAOperation = "linkCA"

// linkCAOnly serves GET and HEAD of apiserver.LinkCAPath, the bytes of pem
// as they are, whose SHA-256 an attach link on the agents' address names,
// within limits per source as the client files are; any other path is "no
// such path".
func linkCAOnly(pem []byte, limits *sourceLimits) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		obs.SetOperation(r.Context(), linkCAOperation)
		if source, _ := auth.RequestClient(r.Context()); !limits.allow(source) {
			w.Header().Set("Retry-After", "60")
			httpapi.WriteProblem(w, http.StatusTooManyRequests, "too many reads from this address; wait a minute")
			return
		}
		if r.URL.EscapedPath() != apiserver.LinkCAPath {
			httpapi.WriteProblem(w, http.StatusNotFound, "no such path")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			httpapi.WriteProblem(w, http.StatusMethodNotAllowed, "the link CA is only read")
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Type", "application/x-pem-file")
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(pem))
	})
}

// withNoSniff marks every response of the public listener, the API's,
// sign-in's and the interface's alike, as only what its Content-Type says:
// the same origin serves script, so no answer of it may be read as one.
func withNoSniff(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

// withPrincipalSlot gives each request the place where the authenticator
// records who it comes from, and carries the request's id and its client's
// address, read through the trusted proxies, to where audit entries are made.
func withPrincipalSlot(next http.Handler, proxies auth.TrustedProxies) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := auth.WithRequestID(auth.WithSlot(r.Context()), obs.RequestID(r.Context()))
		ctx = auth.WithRequestClient(ctx, r, proxies)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func lowerFirst(s string) string {
	if s == "" || s[0] < 'A' || s[0] > 'Z' {
		return s
	}
	return string(s[0]+'a'-'A') + s[1:]
}

// replicaID names this process among the replicas of the hub.
func replicaID() string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand does not fail on supported platforms
	}
	host, _ := os.Hostname()
	return host + "-" + hex.EncodeToString(b)
}

// Run runs the hub until ctx ends, then shuts it down in order: it reports
// "not ready", waits for the load balancer to notice, ends the event
// streams, lets requests in flight finish, stops the jobs and closes the
// store. logs is where the log lines go.
func Run(ctx context.Context, cfg *Config, version string, logs io.Writer) error {
	defer cfg.Listeners.close()
	log, err := obs.NewLogger(logs, cfg.LogLevel)
	if err != nil {
		return err
	}
	metrics := obs.NewMetrics(version)
	tracing, err := obs.NewTracing(ctx, cfg.OTLPEndpoint, version)
	if err != nil {
		return err
	}
	replica := replicaID()
	log.InfoContext(ctx, "minosd starts", "version", version, "role", string(cfg.Role), "replica", replica)

	// Everything below runs until the first of them fails or ctx ends.
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	// The agent link goes on through the drain, as the public listener does.
	linkCtx, stopLink := context.WithCancel(context.WithoutCancel(ctx))
	defer stopLink()
	var wg sync.WaitGroup
	failed := make(chan error, 8)
	goRun := func(name string, fn func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := fn(); err != nil && !errors.Is(err, http.ErrServerClosed) && runCtx.Err() == nil {
				failed <- fmt.Errorf("%s: %w", name, err)
			}
		}()
	}

	// The listeners Run binds itself; each server closes its own when it
	// stops, and these are closed too when the start fails before that.
	var owned []net.Listener
	defer func() {
		for _, ln := range owned {
			_ = ln.Close()
		}
	}()
	// Health is served before the store is opened: a store that is slow to
	// answer or to migrate is a start that is waited for, not a hub that is
	// dead. /readyz answers "starting", and nothing asks the store, until
	// health.Serving is called below.
	var st observedStore
	health := obs.NewHealth(func(ctx context.Context) error { return st.Ping(ctx) }, metrics, log)
	opsMux := http.NewServeMux()
	health.Register(opsMux)
	opsServer := newServer(cfg.OpsListen, opsMux)
	opsListener, err := bindOwned(cfg.Listeners.Ops, cfg.OpsListen, &owned)
	if err != nil {
		return fmt.Errorf("ops listener: %w", err)
	}
	goRun("ops listener", func() error { return opsServer.Serve(opsListener) })
	defer opsServer.Close()

	log.InfoContext(ctx, "opening the store")
	slow := time.AfterFunc(startStepSlow, func() {
		log.WarnContext(ctx, "the start waits for the store: it has not answered, or its schema is being brought up to date, here or by another replica; the hub is not ready until that is done")
	})
	st, err = openConfigured(ctx, cfg)
	slow.Stop()
	if err != nil {
		return err
	}
	defer st.Close()
	st.Observe(metrics)

	// The agent's images the hub hands out: those of its own release,
	// resolved and their signatures checked in the background, or the
	// settings' overrides. An operator's bundle file is read now, and
	// refused now when it is not one.
	images, err := agentimages.New(agentimages.Config{
		Version: version, Registry: cfg.AgentRegistry,
		Observe: cfg.AgentImage, Manage: cfg.AgentManageImage, ManageBundleFile: cfg.AgentManageImageBundleFile,
		Log: log,
	})
	if err != nil {
		return err
	}
	if cfg.Has(RoleAPI) || cfg.Has(RoleGateway) {
		go images.Run(ctx)
	}

	// The list of Talos versions the upgrade targets offer, for a process
	// that serves the API: an operator's file is read now, and refused now
	// when it is not a list; the factory is first asked at the first read
	// of the upgrade targets.
	versions, kubeVersions, err := versionsOf(cfg, log)
	if err != nil {
		return err
	}

	// The agent link is made ready before anything but health listens: a hub
	// whose link CA cannot be loaded does not start half.
	var agents *link.Server
	// linkCAPEM is the link CA's certificate, for the manifests of attach
	// links.
	var linkCAPEM []byte
	// enrolled tells the event streams of this process of an enrolment. It
	// is set below, before the link serves, when this process has streams.
	var enrolled func(clusterID, joinTokenID string, revoked []string)
	// left tells them of an agent's goodbye; set with enrolled.
	var left func(clusterID string)
	// linkEvents is where the link announces a published snapshot: the
	// event streams of this process when it has any. Set below, before the
	// link serves.
	var linkEvents events.Publisher = noEvents{}
	if cfg.Has(RoleGateway) {
		var ca *pki.CA
		var created bool
		if err := startStep(ctx, log, "loading the link CA", func(ctx context.Context) error {
			var err error
			ca, created, err = recordedLinkCA(ctx, log, st, cfg.LinkCACertFile, cfg.LinkCAKeyFile)
			return err
		}); err != nil {
			return err
		}
		if created {
			log.WarnContext(ctx, linkCACreated+": neither of its files existed and the store recorded no CA. Its fingerprint is now recorded in the store, and the hub will not start without these two files; back them up as carefully as the key is kept",
				"certificate", cfg.LinkCACertFile, "key", cfg.LinkCAKeyFile, "fingerprint", ca.Fingerprint())
		} else {
			log.InfoContext(ctx, linkCALoaded, "certificate", cfg.LinkCACertFile, "fingerprint", ca.Fingerprint())
		}
		linkCAPEM = ca.CertificatePEM()
		dnsNames, ips, err := cfg.linkNames()
		if err != nil {
			return err
		}
		reasons := make([]string, len(link.Refusals))
		for i, r := range link.Refusals {
			reasons[i] = string(r)
		}
		metrics.LinkRefusals(reasons...)
		agents, err = link.New(link.Options{CA: ca, Store: st, DNSNames: dnsNames, IPs: ips, Log: log,
			OnRefused:    func(r link.Refusal) { metrics.LinkRefused(string(r)) },
			OnGateWaited: metrics.LinkGateWaited,
			OnGateHeld:   metrics.LinkGateHeld,
			OnEnrolled: func(clusterID, joinTokenID string, revoked []string) {
				if enrolled != nil {
					enrolled(clusterID, joinTokenID, revoked)
				}
			},
			// An agent's goodbye, and a Hello after it, change how its
			// cluster is shown.
			OnAttachment: func(clusterID string) {
				if left != nil {
					left(clusterID)
				}
			},
			// A goodbye is a notification of the bell, written with it.
			Goodbye: apiserver.Goodbye(func() events.Publisher { return linkEvents }),
			// An agent revoked because two processes renewed its identity
			// goes to the audit log, written with the revocation.
			AgentRevoked: agentRevoked(audit.NewRecorder(st, lazyEvents(func() events.Publisher { return linkEvents }), log)),
			OldKeyUsed:   oldKeyUsed(audit.NewRecorder(st, lazyEvents(func() events.Publisher { return linkEvents }), log)),
			// An agent's word that it cannot read its cluster is kept
			// beside its last view, until its next snapshot.
			ReadFailure: apiserver.ReadFailure(func() events.Publisher { return linkEvents }),
			IntentMatch: apiserver.IntentMatch(func() events.Publisher { return linkEvents }),
			// A published snapshot becomes what the API shows of its
			// cluster, in the transaction that publishes it.
			Publish: ViewPublisher(log, func() events.Publisher { return linkEvents }),
			// An agent's comparison of a machine with its cluster's
			// intent is kept as the machine's newest report.
			IntentReport: (&apiserver.IntentReports{Store: st, Events: func() events.Publisher { return linkEvents }}).Prepare,
			IntentSet:    apiserver.LinkIntent,
			// The agent's mode from its Hello, and the apply requests the
			// API recorded; the end of a request goes to the audit log.
			Apply: &apiserver.ApplyLink{
				Audit:  audit.NewRecorder(st, lazyEvents(func() events.Publisher { return linkEvents }), log),
				Events: func() events.Publisher { return linkEvents },
			},
			// The image the agent says in its Hello, and the agent updates
			// the API recorded, to the hub's own manage image only.
			Update: &apiserver.UpdateLink{
				Audit:  audit.NewRecorder(st, lazyEvents(func() events.Publisher { return linkEvents }), log),
				Events: func() events.Publisher { return linkEvents },
				Images: images,
			},
			// What the agent says of config imports, in either mode, and
			// the imports the API recorded.
			ConfigImport: &apiserver.ImportLink{
				Events: func() events.Publisher { return linkEvents },
				Log:    log,
			},
			// Whether the agent says in its Hello that it runs upgrade
			// requests, and the upgrade requests the API recorded.
			Upgrade: &apiserver.UpgradeLink{
				Audit:  audit.NewRecorder(st, lazyEvents(func() events.Publisher { return linkEvents }), log),
				Events: func() events.Publisher { return linkEvents },
			},
			// The API of this process tells the link of requests made and
			// canceled; a link alone in its process says nothing of it.
			ApplyWords: linkHearsWords(cfg),
		})
		if err != nil {
			return fmt.Errorf("agent link: %w", err)
		}
	}

	wake := make(chan struct{}, 1)
	streamsDone := make(chan struct{})
	// No agent can be asked for a report yet: the link has no such call.
	gateway := noRefresh{}
	registry := NewLocalRegistry()
	_ = registry // the agent link will register agents here

	// The events of the jobs reach the event streams of the same process. A
	// worker in a process of its own has no stream to tell.
	var published events.Publisher = noEvents{}
	var apiServer *http.Server
	if cfg.Has(RoleAPI) {
		// The sign-out form may lead to the identity provider's sign-out.
		idp, err := auth.FormOrigin(cfg.OIDCIssuer)
		if err != nil {
			return err
		}
		ui, err := web.NewHandler(web.Files(), idp)
		if err != nil {
			return err
		}
		if web.Built() {
			log.InfoContext(ctx, "the web interface is built in and served on the public listener")
		} else {
			log.WarnContext(ctx, "this binary was built without the web interface: the public listener serves a page that says so; release binaries and the image carry it")
		}
		// Read here, before anything says ready: a certificate that cannot
		// be loaded stops the start.
		var ownCert *certFiles
		if cfg.TLSCertFile != "" {
			if ownCert, err = openCertFiles(cfg.TLSCertFile, cfg.TLSKeyFile, log, time.Now); err != nil {
				return fmt.Errorf("the public listener's certificate: %w", err)
			}
		}
		links := attachLinksOf(cfg, linkCAPEM, ownCert)
		if err != nil {
			return err
		}
		// The agent link of this process serves the attach too, so a
		// link names the agents' address beside the public one.
		links.AgentsServeAttach = agents != nil && len(linkCAPEM) > 0
		// Only with minosctl to serve: set off below when there is none.
		links.Images = images
		if linkCAPEM == nil {
			// No agent link in this process: the link CA certificate is
			// read from the store at each use, or from a file checked
			// against the store at each use.
			var recorded bool
			if err := startStep(ctx, log, "reading the link CA certificate", func(ctx context.Context) error {
				var err error
				links.LoadLinkCA, recorded, err = apiLinkCA(ctx, st, cfg.LinkCACertFile)
				return err
			}); err != nil {
				return err
			}
			if !recorded {
				log.InfoContext(ctx, "the store records no link CA certificate yet: attach links and the read of the link CA wait until the process that runs the agent link records it")
			}
		}
		if why := links.MissingSettings(); why != "" {
			log.WarnContext(ctx, "attach links are off: "+why)
		}
		clients, why, err := startClients(cfg.ClientsDir, cfg.koDataPath, version)
		switch {
		case err != nil:
			return err
		case clients == nil:
			log.WarnContext(ctx, why)
			links.AgentsServeAttach = false
		default:
			defer clients.close()
			log.InfoContext(ctx, "the hub serves minosctl at "+ClientsPath, "dir", clients.dir, "archives", clients.names())
			// A line on the agents' address fetches this script there
			// and runs it only when its sum is this one.
			sum := sha256.Sum256(clients.script)
			links.ScriptSHA256 = hex.EncodeToString(sum[:])
		}
		api, err := NewAPI(APIOptions{
			Clients: clients,
			Version: version, Store: st, Log: log, Metrics: metrics, Tracing: tracing,
			Auth: auth.Config{Issuer: cfg.OIDCIssuer, BootstrapAdminSubject: cfg.BootstrapAdminSubject, SessionLifetime: cfg.SessionLifetime, SessionIdle: cfg.SessionIdle, GroupsMaxAge: cfg.GroupsMaxAge, GroupsRefresh: cfg.GroupsRefresh},
			OIDC: auth.OIDCConfig{Issuer: cfg.OIDCIssuer, ClientID: cfg.OIDCClientID, ClientSecretFile: cfg.OIDCClientSecretFile, PublicURL: cfg.PublicURL,
				Scopes: cfg.OIDCScopes, GroupsClaim: cfg.OIDCGroupsClaim, CAFile: cfg.OIDCCAFile, OfflineAccess: cfg.OIDCOfflineAccess},
			Wake: func() {
				select {
				case wake <- struct{}{}:
				default:
				}
			},
			Done:               streamsDone,
			Interface:          ui,
			AgentStale:         cfg.AgentStale,
			AgentSilence:       cfg.AgentSilence,
			AttachLinks:        links,
			TrustedProxies:     cfg.TrustedProxies,
			ApplyWord:          applyWordOf(agents),
			TalosVersions:      versions,
			KubernetesVersions: kubeVersions,
		})
		if err != nil {
			return err
		}
		// The way back into a hub where nobody can manage access: a
		// bootstrap admin whose user was disabled is enabled before the
		// hub serves anyone.
		if err := startStep(ctx, log, "enabling the bootstrap admin", func(ctx context.Context) error {
			_, err := api.Auth.EnableBootstrapAdmin(ctx, api.Audit, api.Events)
			return err
		}); err != nil {
			return err
		}
		// A role binding that grants nothing (admin on chosen clusters,
		// made before the hub refused it) is said once at start, so that an
		// upgrade that ends what it gave is seen at once.
		if err := startStep(ctx, log, "reading the role bindings that grant nothing", api.Auth.WarnIgnoredBindings); err != nil {
			return err
		}
		published = api.Events
		linkEvents = api.Events
		// An enrolment spends a join token and attaches its cluster: the
		// same two events as when the API's own code does.
		enrolled = func(clusterID, joinTokenID string, revoked []string) {
			api.Events.Publish(server.ResourceKindJoinToken, joinTokenID, server.Updated, clusterID)
			for _, id := range revoked {
				api.Events.Publish(server.ResourceKindJoinToken, id, server.Deleted, clusterID)
			}
			api.Events.Publish(server.ResourceKindCluster, clusterID, server.Updated, clusterID)
		}
		left = func(clusterID string) {
			api.Events.Publish(server.ResourceKindCluster, clusterID, server.Updated, clusterID)
		}
		goRun("sign-in memory sweep", func() error { api.SignIn.Run(runCtx); return nil })
		// A cluster whose agent went quiet changes state with no write:
		// the streams of this process are told here.
		goRun("attachment watch", func() error { api.Server.WatchAttachments(runCtx, attachmentWatchEvery(cfg.AgentStale)); return nil })
		if agents != nil && api.AgentsAttach != nil {
			agents.ServeAttach(api.AgentsAttach)
			log.InfoContext(ctx, "the agent link also serves the attach (attach links, attach.sh, minosctl, the link CA) to connections without a client certificate")
		}
		apiServer = newServer(cfg.Listen, api.Handler)
		// The listener is bound here, not in the server's goroutine: the
		// hub is ready only once it is (health.Serving below), and a port
		// that is taken stops the start before anything says ready.
		pub, err := bindOwned(cfg.Listeners.Public, cfg.Listen, &owned)
		if err != nil {
			return fmt.Errorf("public listener: %w", err)
		}
		if ownCert != nil {
			// With the certificate in the configuration, ServeTLS reads no
			// file (its file arguments are empty).
			apiServer.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: ownCert.get}
			goRun("public listener", func() error { return apiServer.ServeTLS(pub, "", "") })
		} else {
			log.WarnContext(ctx, "the public listener serves plain HTTP: TLS must end in front of the hub, or the session cookie will not be accepted by a browser")
			goRun("public listener", func() error { return apiServer.Serve(pub) })
		}
		log.InfoContext(ctx, "the public listener listens", "address", pub.Addr().String())
	}
	if agents != nil {
		ln, err := bindOwned(cfg.Listeners.Link, cfg.LinkListen, &owned)
		if err != nil {
			return fmt.Errorf("agent link: %w", err)
		}
		log.InfoContext(ctx, "the agent link listens", "address", ln.Addr().String(), "publicAddress", cfg.LinkPublicAddress)
		goRun("agent link", func() error { return agents.Serve(linkCtx, ln, cfg.ShutdownGrace) })
	}
	if cfg.Has(RoleWorker) {
		jobs := &Jobs{Store: st, Events: published, Refresher: gateway, Log: log, Poll: time.Second, Wake: wake,
			Sweep: time.Minute, SessionIdle: cfg.SessionIdle, IdempotencyTTL: apiserver.IdempotencyTTL, OnFinished: metrics.OperationFinished,
			Audit: audit.NewRecorder(st, published, log), EmptyLog: st.EmptyLog}
		elector := &LeaseElector{Store: st, Holder: replica, Log: log, TTL: 15 * time.Second, Renew: 5 * time.Second, OnChange: metrics.Leader}
		goRun("jobs", func() error { elector.Lead(runCtx, "jobs", jobs.Run); return nil })
	}
	// Every listener of this process is bound and handed to its server: a
	// connection made now is answered. Only from here does /readyz say so.
	health.Serving()
	log.InfoContext(ctx, "minosd serves: ready")

	var runErr error
	select {
	case <-ctx.Done():
		log.InfoContext(ctx, "minosd stops")
	case runErr = <-failed:
		log.ErrorContext(ctx, "minosd stops: a part of it failed", "error", runErr.Error())
	}

	health.Drain()
	if runErr == nil && cfg.DrainDelay > 0 {
		time.Sleep(cfg.DrainDelay)
	}
	close(streamsDone)
	stopLink()
	grace, cancel := context.WithTimeout(context.Background(), cfg.ShutdownGrace)
	defer cancel()
	if apiServer != nil {
		if err := apiServer.Shutdown(grace); err != nil {
			log.WarnContext(ctx, "requests were still in flight when the grace period ended", "error", err.Error())
			_ = apiServer.Close()
		}
	}
	stop()
	_ = opsServer.Shutdown(grace)
	wg.Wait()
	if err := tracing.Shutdown(grace); err != nil {
		log.WarnContext(ctx, "traces could not be flushed", "error", err.Error())
	}
	return runErr
}

// attachLinksOf is what the hub serves attach links with. caPEM is the link
// CA's certificate when this process runs the gateway; otherwise it is nil,
// and Run sets LoadLinkCA from apiLinkCA. own is the certificate the hub
// serves itself, nil when it serves none: its pin is given to a fetch when
// the configuration gives no pin.
func attachLinksOf(cfg *Config, caPEM []byte, own *certFiles) apiserver.AttachLinks {
	a := apiserver.AttachLinks{PublicURL: strings.TrimSuffix(cfg.PublicURL, "/"),
		PubliclyTrusted: cfg.PublicTLSTrusted, Pin: cfg.PublicTLSPin, LinkCAPEM: caPEM}
	if cfg.LinkPublicAddress != "" {
		a.LinkURL = "https://" + cfg.LinkPublicAddress
	}
	if own != nil && cfg.PublicTLSPin == "" {
		a.OwnPin = own.pin
	}
	return a
}

// observedStore is a store whose writes can be timed for the metrics and
// whose log the sweep empties: both dialects are.
type observedStore interface {
	store.Store
	Observe(store.WriteObserver)
	EmptyLog(context.Context) error
}

// openConfigured opens the store the configuration names: PostgreSQL when it
// gives a connection string file, the SQLite file otherwise.
func openConfigured(ctx context.Context, cfg *Config) (observedStore, error) {
	if cfg.StoreDSNFile != "" {
		return postgres.OpenFiles(ctx, postgres.Files{DSN: cfg.StoreDSNFile, Password: cfg.StorePasswordFile, User: cfg.StoreUserFile})
	}
	return sqlite.Open(ctx, cfg.StorePath)
}

// noEvents is the event publisher of a process that serves no event stream.
type noEvents struct{}

func (noEvents) Publish(server.ResourceKind, string, server.ResourceAction, string) {}

// lazyEvents publishes to what get returns at the time of the event: the
// event streams of the process are set up after the link.
type lazyEvents func() events.Publisher

func (l lazyEvents) Publish(kind server.ResourceKind, id string, action server.ResourceAction, clusterID string) {
	l().Publish(kind, id, action, clusterID)
}

// bindOwned returns given when it is set (a listener the caller bound), and
// otherwise a listener bound on addr, which it adds to owned.
func bindOwned(given net.Listener, addr string, owned *[]net.Listener) (net.Listener, error) {
	if given != nil {
		return given, nil
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	*owned = append(*owned, ln)
	return ln, nil
}

// The bounds of one step of the start that waits for the store (the link
// CA's record, the bootstrap admin): after startStepSlow the hub logs that
// it waits, and after startStepBound the start fails. A write waits for the
// store's one writer with no bound of its own; a hub that cannot write at
// its start says so and stops rather than wait unseen. Variables, so that a
// test can shorten them.
var (
	startStepSlow  = 5 * time.Second
	startStepBound = time.Minute
)

// startStep runs one step of the start that waits for the store, within the
// bounds above. Its error says when the step was cut short by the stop of
// the hub (ctx ended: a signal) or by the bound.
func startStep(ctx context.Context, log *slog.Logger, what string, fn func(context.Context) error) error {
	stepCtx, cancel := context.WithTimeout(ctx, startStepBound)
	defer cancel()
	began := time.Now()
	slow := time.AfterFunc(startStepSlow, func() {
		log.WarnContext(ctx, "the start waits for the store: "+what+" has not finished; the hub is not ready and stops at the bound",
			"waited", time.Since(began).Round(time.Millisecond).String(), "bound", startStepBound.String())
	})
	err := fn(stepCtx)
	slow.Stop()
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return fmt.Errorf("the hub was stopped during its start, while %s: %w", what, err)
	case errors.Is(stepCtx.Err(), context.DeadlineExceeded):
		return fmt.Errorf("%s did not finish within %s, the bound of a step of the start: %w", what, startStepBound, err)
	}
	return err
}

// newServer returns an HTTP server with the limits every listener of the hub
// has. There is no write timeout: the event stream is one long response.
func newServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		BaseContext:       func(net.Listener) context.Context { return context.Background() },
	}
}

// ViewPublisher returns what the agent link calls when it publishes a
// snapshot (link.Options.Publish). Outside any transaction it derives what
// the API shows of the cluster and checks it; the function it returns
// writes that in the link's own transaction, and the change is announced on
// the events of to once that transaction is committed. A snapshot the view
// does not take is refused for what it carries, or for its size.
func ViewPublisher(log *slog.Logger, to func() events.Publisher) func(ctx context.Context, p link.Publication) (func(context.Context, store.Queries) (func(), error), error) {
	return func(ctx context.Context, p link.Publication) (func(context.Context, store.Queries) (func(), error), error) {
		// The link's clock is the host's, in its local zone: what the API
		// returns is in UTC, so the instant is taken in UTC here, before it
		// stamps the observation and its changes.
		p.At = p.At.UTC()
		o, notes, err := apiserver.ObservationOf(ctx, p.ClusterID, apiserver.View{Objects: p.Objects, Problems: p.Problems, Compared: p.Compared, Previous: p.Previous}, p.At)
		// The agent's version is what the Hello of the session said; a
		// hub that started again since does not know it and keeps the one
		// shown before.
		o.AgentVersion, o.AgentVersionSaid = p.AgentVersion, p.AgentVersionKnown
		// The holds count only for the session that sent them: a view of
		// an earlier session says nothing of the budgets (none sent is not
		// none held).
		if o.Holds != nil {
			o.Holds.Epoch = p.Epoch
		}
		if o.Pinned != nil {
			o.Pinned.Epoch = p.Epoch
		}
		if err == nil {
			err = apiserver.CheckObservation(o)
		}
		switch {
		case errors.Is(err, apiserver.ErrViewTooLarge):
			return nil, fmt.Errorf("%w: %v", content.ErrTooLarge, err)
		case errors.Is(err, apiserver.ErrReportRefused):
			// The words of the refusal name a rule and a place.
			return nil, fmt.Errorf("%w: %v", content.ErrRefused, err)
		case err != nil:
			return nil, err
		}
		return func(ctx context.Context, q store.Queries) (func(), error) {
			batch, err := apiserver.WriteObservation(ctx, q, p.ClusterID, o, p.At)
			if err != nil {
				return nil, err
			}
			return func() {
				for _, note := range notes {
					log.WarnContext(ctx, "the view of a cluster is not whole", "cluster", p.ClusterID, "note", note)
				}
				batch.Flush(to())
			}, nil
		}, nil
	}
}

// linkHearsWords says whether the agent link of a process with this
// configuration is told of apply requests: only when the API runs in the
// same process (applyWordOf).
func linkHearsWords(cfg *Config) bool { return cfg.Has(RoleAPI) }

// applyWordOf is the word of the agent link of this process, or nil when it
// has none (the API in a process of its own: its agents poll).
func applyWordOf(agents *link.Server) func(string) {
	if agents == nil {
		return nil
	}
	return agents.ApplyWord
}

// versionsOf returns the sources of Talos and of Kubernetes versions the
// configuration names, for a process that serves the API: the file for
// both when one is given (its Kubernetes list may be missing: the read of
// that kind then says so), else the factory and the release markers, each
// when its address is set; else none.
func versionsOf(cfg *Config, log *slog.Logger) (upgradetargets.Source, upgradetargets.KubeSource, error) {
	switch {
	case !cfg.Has(RoleAPI):
		return nil, nil, nil
	case cfg.TalosVersionsFile != "":
		f, err := upgradetargets.NewFile(cfg.TalosVersionsFile)
		if err != nil {
			return nil, nil, err
		}
		f.Log = log
		return f, f, nil
	}
	var talos upgradetargets.Source
	var kube upgradetargets.KubeSource
	if cfg.TalosFactoryURL != "" {
		f, err := upgradetargets.NewFactory(cfg.TalosFactoryURL, cfg.talosTransport)
		if err != nil {
			return nil, nil, err
		}
		f.Log = log
		talos = f
	}
	if cfg.KubernetesReleaseURL != "" {
		r, err := upgradetargets.NewRelease(cfg.KubernetesReleaseURL, cfg.talosTransport)
		if err != nil {
			return nil, nil, err
		}
		r.Log = log
		kube = r
	}
	return talos, kube, nil
}

// agentRevoked writes, in the transaction of a renewal that revoked an
// agent's binding, why: two processes renewed the identity of one agent, a
// copy of its directory. The entry names the cluster and the binding and no
// key.
func agentRevoked(rec *audit.Recorder) func(ctx context.Context, q store.Queries, clusterID, binding string, now time.Time) (func(), error) {
	return func(ctx context.Context, q store.Queries, clusterID, binding string, _ time.Time) (func(), error) {
		return rec.Within(ctx, q, audit.Entry{ActorKind: audit.ActorSystem, Action: auditAgentCopied, ResourceType: "clusters", ResourceID: clusterID,
			Outcome: audit.OutcomeSuccess, Status: 200,
			Reason: "binding " + binding + ": two processes renewed the certificate of one agent (a copy of its directory); the binding is revoked, and the agent is bound again with minosctl"})
	}
}

// auditAgentCopied is the action of agentRevoked's entry.
const auditAgentCopied = "revokeCopiedAgent"

// oldKeyUsed writes, once per key, that a call of an agent came under a
// key its binding no longer serves and was refused. The entry names the
// cluster, the binding and the date of the refused certificate, and no
// key.
func oldKeyUsed(rec *audit.Recorder) func(ctx context.Context, q store.Queries, clusterID, binding string, notBefore, now time.Time) (func(), error) {
	return func(ctx context.Context, q store.Queries, clusterID, binding string, notBefore, _ time.Time) (func(), error) {
		return rec.Within(ctx, q, audit.Entry{ActorKind: audit.ActorSystem, Action: auditOldAgentKey, ResourceType: "clusters", ResourceID: clusterID,
			Outcome: audit.OutcomeDenied, Status: 401,
			Reason: "binding " + binding + ": refused a call under the agent's certificate of " + notBefore.UTC().Format(time.RFC3339) +
				", replaced twice since; the binding stays. If it repeats, a copy of the agent's directory exists: bind the agent again with minosctl"})
	}
}

// auditOldAgentKey is the action of oldKeyUsed's entry.
const auditOldAgentKey = "refuseReplacedAgentKey"
