package hub

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/attach"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub/agentimages"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/upgradetargets"
)

// Role is a part of the hub that a process can run.
type Role string

const (
	// RoleAPI serves the public API and sign-in.
	RoleAPI Role = "api"
	// RoleGateway is where agents connect.
	RoleGateway Role = "gateway"
	// RoleWorker runs the background jobs.
	RoleWorker Role = "worker"
	// RoleAll is all of them in one process, and the default.
	RoleAll Role = "all"
)

// Config is the configuration of one hub process.
//
// Every setting can be given as a flag (--oidc-issuer), as an environment
// variable (MINOSD_OIDC_ISSUER) or in a JSON file named by --config
// ({"oidc-issuer": "..."}). A flag wins over the environment, which wins
// over the file. No setting takes a secret: a secret is always the path of
// a file that holds it.
type Config struct {
	Role Role

	// Listen is the address of the public API and of sign-in; OpsListen
	// the address of health, readiness and metrics, which are not for the
	// public.
	Listen    string
	OpsListen string

	// TLSCertFile and TLSKeyFile make the public listener serve TLS. Both
	// or neither: without them something in front of the hub must.
	TLSCertFile string
	TLSKeyFile  string

	// LinkListen is the address agents connect to; LinkPublicAddress the
	// host and port they reach it at from their clusters, which the hub's
	// link certificate is issued for.
	LinkListen        string
	LinkPublicAddress string

	// LinkCACertFile and LinkCAKeyFile hold the hub's link CA. The hub
	// creates both at its first start, when neither exists; in every other
	// state it loads them or does not start.
	LinkCACertFile string
	LinkCAKeyFile  string

	// StorePath is the SQLite file. StoreDSNFile, when set, is the path of a
	// file that holds the connection string of a PostgreSQL database, which
	// the hub then uses instead.
	StorePath    string
	StoreDSNFile string

	// StorePasswordFile and StoreUserFile, with StoreDSNFile only, are files
	// that hold the password and the user name of the database and nothing
	// else, as a Kubernetes Secret mounted as files gives them. Each is read
	// once, at the start.
	StorePasswordFile string
	StoreUserFile     string

	// storePathGiven is true when store-path was set rather than defaulted.
	storePathGiven bool

	// PublicURL is the https address people reach the hub at.
	PublicURL string

	// AgentImage overrides the agent's image, pinned by digest, that the
	// manifest behind an attach link runs. Empty: the hub's own, the image
	// of its release (internal/hub/agentimages).
	AgentImage string

	// AgentManageImage overrides the agent's image of the manage mode,
	// pinned by digest, that the console names in the owner's command to
	// switch an agent to that mode, and that an agent update moves a manage
	// agent to. Empty: the hub's own.
	AgentManageImage string

	// AgentRegistry is where the hub looks for the images of its release,
	// a mirror of the release's registry; empty: the release's.
	AgentRegistry string

	// AgentManageImageBundleFile is the path of the Sigstore bundle of the
	// manage image's signature, for a registry that serves no referrers or
	// a hub with no way to it; empty: the hub reads the bundle from the
	// image's registry.
	AgentManageImageBundleFile string

	// ClientsDir is the directory of the minosctl archives of the hub's
	// release and their checksums.txt, served under /clients/; empty: the
	// hub's image's own, when it runs from it; "none": no files.
	ClientsDir string

	// koDataPath is where the hub's image keeps its files (ko's
	// KO_DATA_PATH); empty outside the image. No flag sets it.
	koDataPath string

	// PublicTLSPin is the SHA-256 of the public key of the certificate at
	// PublicURL, in curl's form, for a hub whose TLS ends in front of it.
	// Without it, a hub with TLSCertFile reads it from that certificate; with
	// both, this one counts (an ingress that encrypts again shows its own).
	PublicTLSPin string

	// PublicTLSTrusted says that the certificate at PublicURL is one a
	// system's default authorities trust.
	PublicTLSTrusted bool

	// TrustedProxies are the reverse proxies in front of the public
	// listener whose X-Forwarded-For header names the client; empty: none.
	TrustedProxies auth.TrustedProxies

	OIDCIssuer           string
	OIDCClientID         string
	OIDCClientSecretFile string
	OIDCScopes           []string
	OIDCGroupsClaim      string
	OIDCOfflineAccess    bool
	OIDCCAFile           string

	// BootstrapAdminSubject is the subject, at the issuer, of the one
	// person who is admin without a role binding.
	BootstrapAdminSubject string

	SessionLifetime time.Duration
	SessionIdle     time.Duration
	GroupsMaxAge    time.Duration
	GroupsRefresh   time.Duration

	// TalosFactoryURL is the image factory whose list of versions the
	// upgrade targets offer; TalosVersionsFile, when set, is a file of the
	// same shape read instead, for a hub with no way to the factory.
	TalosFactoryURL   string
	TalosVersionsFile string
	// KubernetesReleaseURL is where the Kubernetes project's release
	// markers are (stable-<major>.<minor>.txt under it), whose newest
	// patches the upgrade targets of kind kubernetes offer. A
	// TalosVersionsFile is read instead, for its kubernetes list.
	KubernetesReleaseURL string

	// talosTransport, when set, is how the hub reaches the factory and the
	// release markers; no flag sets it. Tests set it, so that no test can reach a real factory
	// whatever the URL.
	talosTransport http.RoundTripper

	// AgentStale and AgentSilence are how long an agent that has joined
	// may go without a report before its cluster is shown as stale, and as
	// disconnected.
	AgentStale   time.Duration
	AgentSilence time.Duration

	LogLevel string

	// OTLPEndpoint switches traces on when set.
	OTLPEndpoint string

	// DrainDelay is how long the hub reports "not ready" before it stops
	// accepting requests; ShutdownGrace how long requests in flight get to
	// finish after that.
	DrainDelay    time.Duration
	ShutdownGrace time.Duration

	// Listeners, when a member is set, is what Run serves on instead of
	// binding the address above; no flag sets it. Tests set it: a port a
	// test bound itself cannot be taken by another process before the hub
	// binds it, and nothing else can answer on it.
	Listeners Listeners
}

// Listeners are listeners already bound for the hub, one per address. Run
// closes every one it is given when it returns, whether or not it served
// it.
type Listeners struct {
	Public, Ops, Link net.Listener
}

// close closes the listeners that are set.
func (l Listeners) close() {
	for _, ln := range []net.Listener{l.Public, l.Ops, l.Link} {
		if ln != nil {
			_ = ln.Close()
		}
	}
}

// ErrHelp is returned when the arguments asked for the usage.
var ErrHelp = flag.ErrHelp

// setting is one setting: its name, its default and how it is stored.
type setting struct {
	name, def, usage string
	set              func(c *Config, v string) error
}

func str(dst func(*Config) *string) func(*Config, string) error {
	return func(c *Config, v string) error { *dst(c) = v; return nil }
}

func boolean(dst func(*Config) *bool) func(*Config, string) error {
	return func(c *Config, v string) error {
		switch v {
		case "true":
			*dst(c) = true
		case "false":
			*dst(c) = false
		default:
			return errors.New("not true or false")
		}
		return nil
	}
}

func dur(dst func(*Config) *time.Duration) func(*Config, string) error {
	return func(c *Config, v string) error {
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 {
			return errors.New("not a duration such as 30s or 12h")
		}
		*dst(c) = d
		return nil
	}
}

// settings is every setting of the hub. A test fails when one of them looks
// like it takes a secret and is not the path of a file.
var settings = []setting{
	{"role", "all", "what this process runs: api, gateway, worker or all", func(c *Config, v string) error {
		if !slices.Contains([]Role{RoleAPI, RoleGateway, RoleWorker, RoleAll}, Role(v)) {
			return errors.New("use api, gateway, worker or all")
		}
		c.Role = Role(v)
		return nil
	}},
	{"listen", ":8080", "address of the public API and of sign-in", str(func(c *Config) *string { return &c.Listen })},
	{"ops-listen", ":9090", "address of /healthz, /readyz and /metrics", str(func(c *Config) *string { return &c.OpsListen })},
	{"tls-cert-file", "", "path of the TLS certificate of the public listener", str(func(c *Config) *string { return &c.TLSCertFile })},
	{"tls-key-file", "", "path of the TLS key of the public listener", str(func(c *Config) *string { return &c.TLSKeyFile })},
	{"link-listen", ":8443", "address agents connect to", str(func(c *Config) *string { return &c.LinkListen })},
	{"link-public-address", "", "host and port agents reach the link at; the hub's link certificate is issued for the host", str(func(c *Config) *string { return &c.LinkPublicAddress })},
	{"link-ca-cert-file", "link-ca.crt", "path of the certificate of the hub's link CA; created with the key at the first start, when neither file exists", str(func(c *Config) *string { return &c.LinkCACertFile })},
	{"link-ca-key-file", "link-ca.key", "path of the key of the hub's link CA, a file of the hub's own user with mode 0600", str(func(c *Config) *string { return &c.LinkCAKeyFile })},
	{"store-path", "minosd.db", "path of the SQLite database file", str(func(c *Config) *string { return &c.StorePath })},
	{"store-dsn-file", "", "path of a file with the connection string of a PostgreSQL database, used instead of SQLite", str(func(c *Config) *string { return &c.StoreDSNFile })},
	{"store-password-file", "", "path of a file with only the password of the PostgreSQL user, read once at the start; with store-dsn-file only, whose string then gives no password", str(func(c *Config) *string { return &c.StorePasswordFile })},
	{"store-user-file", "", "path of a file with only the PostgreSQL user name, read once at the start; with store-dsn-file only, and it counts over a user in that string", str(func(c *Config) *string { return &c.StoreUserFile })},
	{"public-url", "", "https address people reach the hub at, without a path", str(func(c *Config) *string { return &c.PublicURL })},
	{"agent-image", "", "overrides the agent's image that attach links serve, pinned by digest (registry/name[:tag]@sha256:<64 hex>); empty: the image of the hub's own release, whose signature the hub checks", str(func(c *Config) *string { return &c.AgentImage })},
	{"agent-manage-image", "", "overrides the agent's image of the manage mode, pinned by digest (registry/name[:tag]@sha256:<64 hex>), that the console names in the owner's command to switch an agent to manage and agent updates move an agent to; empty: the image of the hub's own release, whose signature the hub checks", str(func(c *Config) *string { return &c.AgentManageImage })},
	{"agent-registry", "", "registry and path of a mirror that holds the release's agent images under their names (minosd-agent, minosd-agent-manage) and tags; empty: " + agentimages.DefaultRegistry, str(func(c *Config) *string { return &c.AgentRegistry })},
	{"agent-manage-image-bundle-file", "", "path of the Sigstore bundle of the manage image's cosign signature (the .sigstore.json of its referrer), read instead of the bundle in the image's registry; for registries without OCI referrers and hubs without a way to the registry", str(func(c *Config) *string { return &c.AgentManageImageBundleFile })},
	{"clients-dir", "", "path of a directory with the minosctl archives of the hub's own release and the release's checksums.txt, served at /clients/ for the attach line; empty: the files the hub's image carries, when it runs from its image; none: no files (they name the hub's version)", str(func(c *Config) *string { return &c.ClientsDir })},
	{"public-tls-pin", "", "sha256//<base64> of the public key of the certificate at public-url, when TLS ends in front of the hub; a fetch of an attach link checks it; counts over the pin of tls-cert-file", str(func(c *Config) *string { return &c.PublicTLSPin })},
	{"public-tls-trusted", "false", "true when the certificate at public-url is trusted by the default authorities of the systems that fetch attach links", boolean(func(c *Config) *bool { return &c.PublicTLSTrusted })},
	{"trusted-proxies", "", "addresses and CIDR ranges, separated by commas, of the reverse proxies in front of the public listener (no range wider than /8, or /32 for IPv6; every address in a range is believed) whose X-Forwarded-For header names the client in the audit log and in the limits per address; empty: no header is believed, and the client is the address that connected", func(c *Config, v string) error {
		p, err := auth.ParseTrustedProxies(v)
		if err != nil {
			return err
		}
		c.TrustedProxies = p
		return nil
	}},
	{"oidc-issuer", "", "issuer URL of the identity provider", str(func(c *Config) *string { return &c.OIDCIssuer })},
	{"oidc-client-id", "", "client id of the hub at the identity provider", str(func(c *Config) *string { return &c.OIDCClientID })},
	{"oidc-client-secret-file", "", "path of a file with the client secret; empty for a public client", str(func(c *Config) *string { return &c.OIDCClientSecretFile })},
	{"oidc-scopes", "profile,email", "scopes to request besides openid, separated by commas; add the one your provider needs for groups", func(c *Config, v string) error {
		c.OIDCScopes = nil
		for _, s := range strings.Split(v, ",") {
			if s = strings.TrimSpace(s); s != "" {
				c.OIDCScopes = append(c.OIDCScopes, s)
			}
		}
		return nil
	}},
	{"oidc-groups-claim", "groups", "claim of the ID token that lists a person's groups", str(func(c *Config) *string { return &c.OIDCGroupsClaim })},
	{"oidc-offline-access", "true", "ask the identity provider for offline_access when it lists it, so that a refusal to renew means the person lost access; false keeps the provider's own sessions intact (see the docs for Keycloak)", boolean(func(c *Config) *bool { return &c.OIDCOfflineAccess })},
	{"oidc-ca-file", "", "path of a PEM file with the certificate authorities of the identity provider", str(func(c *Config) *string { return &c.OIDCCAFile })},
	{"bootstrap-admin-subject", "", "subject, at the issuer, of the one person who is admin without a role binding", str(func(c *Config) *string { return &c.BootstrapAdminSubject })},
	{"session-lifetime", "12h", "how long a browser session lasts at most", dur(func(c *Config) *time.Duration { return &c.SessionLifetime })},
	{"session-idle", "1h", "how long a browser session lasts without a request", dur(func(c *Config) *time.Duration { return &c.SessionIdle })},
	{"groups-max-age", "12h", "for how long after they were read from the identity provider a person's groups grant access, to sessions and to tokens", dur(func(c *Config) *time.Duration { return &c.GroupsMaxAge })},
	{"groups-refresh", "1h", "the age at which a person's groups are read again through the provider's refresh token, at their next request; below groups-max-age", dur(func(c *Config) *time.Duration { return &c.GroupsRefresh })},
	{"agent-stale", "2m", "how long an agent may go without a report before its cluster is shown as stale and what it reported as last known; above the agents' --snapshot-period and below agent-silence", dur(func(c *Config) *time.Duration { return &c.AgentStale })},
	{"agent-silence", "3m", "how long an agent may go without a report before its cluster is shown as disconnected; above agent-stale", dur(func(c *Config) *time.Duration { return &c.AgentSilence })},
	{"talos-factory-url", "https://factory.talos.dev", "https address of the image factory whose list of Talos versions (GET <url>/versions) the upgrade targets offer; read by the hub and kept for an hour; empty: no list, unless talos-versions-file", str(func(c *Config) *string { return &c.TalosFactoryURL })},
	{"talos-versions-file", "", "path of a file with a JSON list of Talos versions in the factory's shape ([\"v1.14.7\", ...]), or an object with that list and one of Kubernetes versions ({\"talos\": [...], \"kubernetes\": [\"v1.37.2\", ...]}), read instead of the factory and the Kubernetes release markers, for a hub with no way to them; read again when it changes", str(func(c *Config) *string { return &c.TalosVersionsFile })},
	{"kubernetes-release-url", upgradetargets.DefaultKubernetesReleaseURL, "https address of the Kubernetes project's release markers (GET <url>/stable-<major>.<minor>.txt) of a cluster's minor and of the " + strconv.Itoa(upgradetargets.MinorsAhead) + " after it: the upgrade targets of kind kubernetes offer every patch up to each marker's; each read by the hub when first needed and kept for an hour; not read when talos-versions-file is given; empty: no list, unless talos-versions-file has one", str(func(c *Config) *string { return &c.KubernetesReleaseURL })},
	{"log-level", "info", "debug, info, warn or error", str(func(c *Config) *string { return &c.LogLevel })},
	{"otlp-endpoint", "", "URL of an OTLP/HTTP collector for traces; empty for no traces", str(func(c *Config) *string { return &c.OTLPEndpoint })},
	{"drain-delay", "5s", "how long the hub reports not ready before it stops accepting requests", dur(func(c *Config) *time.Duration { return &c.DrainDelay })},
	{"shutdown-grace", "20s", "how long requests in flight get to finish at shutdown", dur(func(c *Config) *time.Duration { return &c.ShutdownGrace })},
}

// envName is the environment variable of a setting.
func envName(name string) string {
	return "MINOSD_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
}

// LoadConfig reads the configuration from the arguments, the environment
// and the file the arguments or the environment name, in that order of
// precedence, and checks it. usage is where the usage is written.
func LoadConfig(args []string, getenv func(string) string, usage io.Writer) (*Config, error) {
	fs := flag.NewFlagSet("minosd", flag.ContinueOnError)
	fs.SetOutput(usage)
	file := fs.String("config", "", "path of a JSON file with settings; also MINOSD_CONFIG")
	version := fs.Bool("version", false, "print the version and exit")
	given := map[string]*string{}
	for _, s := range settings {
		given[s.name] = fs.String(s.name, s.def, s.usage+"; also "+envName(s.name))
	}
	fs.Usage = func() {
		_, _ = fmt.Fprint(usage, "Usage of minosd:\n"+
			"An empty variable counts as not set: to empty a setting, give the flag or the file an empty value.\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if fs.NArg() > 0 {
		return nil, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *version {
		return nil, errVersion
	}
	onCommandLine := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { onCommandLine[f.Name] = true })

	path := *file
	if path == "" {
		path = getenv("MINOSD_CONFIG")
	}
	fromFile := map[string]string{}
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("config file: %w", err)
		}
		raw, err := oneObject(b)
		if err != nil {
			return nil, fmt.Errorf("config file %s is not one JSON object: %w", path, err)
		}
		for name, v := range raw {
			if _, ok := given[name]; !ok {
				return nil, fmt.Errorf("config file %s: unknown setting %q", path, name)
			}
			switch v := v.(type) {
			case string:
				fromFile[name] = v
			case []any:
				parts := make([]string, len(v))
				for i, p := range v {
					s, ok := p.(string)
					if !ok {
						return nil, fmt.Errorf("config file %s: %q must be a string or a list of strings", path, name)
					}
					parts[i] = s
				}
				fromFile[name] = strings.Join(parts, ",")
			default:
				return nil, fmt.Errorf("config file %s: %q must be a string or a list of strings", path, name)
			}
		}
	}

	c := &Config{koDataPath: getenv("KO_DATA_PATH")}
	for _, s := range settings {
		value, source := *given[s.name], "--"+s.name
		if !onCommandLine[s.name] {
			if v, ok := lookup(getenv, envName(s.name)); ok {
				value, source = v, envName(s.name)
			} else if v, ok := fromFile[s.name]; ok {
				value, source = v, fmt.Sprintf("%q in %s", s.name, path)
			}
		}
		if s.name == "store-path" {
			c.storePathGiven = onCommandLine[s.name] || source != "--"+s.name
		}
		if err := s.set(c, value); err != nil {
			// The value is not repeated: a mistyped setting may hold
			// what was meant for another.
			return nil, fmt.Errorf("%s: %w", source, err)
		}
	}
	return c, c.validate()
}

// oneObject reads b, which must hold one JSON object, each name once, and
// nothing after it: what a decoder would pass over is a setting the owner
// believes is in force.
func oneObject(b []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	if t, err := dec.Token(); err != nil {
		return nil, err
	} else if t != json.Delim('{') {
		return nil, errors.New("it does not begin with an object")
	}
	out := map[string]any{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		name, ok := t.(string)
		if !ok {
			return nil, errors.New("a name is not a string")
		}
		if _, twice := out[name]; twice {
			return nil, fmt.Errorf("%q is given twice", name)
		}
		var v any
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		out[name] = v
	}
	if _, err := dec.Token(); err != nil { // the closing brace
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("something follows the object")
	}
	return out, nil
}

// errVersion is returned when the arguments asked for the version.
var errVersion = errors.New("version requested")

// IsVersionRequest reports whether err is the request for the version.
func IsVersionRequest(err error) bool { return errors.Is(err, errVersion) }

// lookup reads a variable. An empty one counts as not set: a container or a
// chart often passes on variables nobody gave a value.
func lookup(getenv func(string) string, name string) (string, bool) {
	v := getenv(name)
	return v, v != ""
}

// Has reports whether the process runs the role.
func (c *Config) Has(r Role) bool { return c.Role == RoleAll || c.Role == r }

// validate refuses a configuration the hub cannot run safely. Nothing has a
// permissive fallback: a hub that serves the API always has sign-in.
func (c *Config) validate() error {
	if (c.TLSCertFile == "") != (c.TLSKeyFile == "") {
		return errors.New("tls-cert-file and tls-key-file go together")
	}
	if c.StorePath == "" {
		return errors.New("store-path is required")
	}
	if c.AgentImage != "" {
		if err := attach.ValidAgentImage(c.AgentImage); err != nil {
			return fmt.Errorf("agent-image: %w", err)
		}
	}
	if c.AgentManageImage != "" {
		if err := attach.ValidAgentImage(c.AgentManageImage); err != nil {
			return fmt.Errorf("agent-manage-image: %w", err)
		}
		// One mode's digest cannot be told from the other's: the same image for both is a mistake.
		if c.AgentManageImage == c.AgentImage {
			return errors.New("agent-manage-image is the same as agent-image: give the image of the manage mode")
		}
	}
	if err := agentimages.CheckRegistry(c.AgentRegistry); err != nil {
		return err
	}
	if c.AgentRegistry != "" && c.AgentImage != "" && c.AgentManageImage != "" {
		return errors.New("agent-registry is not used when agent-image and agent-manage-image are both given: leave it out, or one of them")
	}
	if c.AgentManageImageBundleFile != "" && c.AgentManageImage == "" && c.AgentRegistry == "" {
		return errors.New("agent-manage-image-bundle-file needs agent-manage-image or agent-registry: the release's own registry serves the signature")
	}
	if c.TalosFactoryURL != "" && c.TalosVersionsFile == "" {
		if !strings.HasPrefix(c.TalosFactoryURL, "https://") {
			return errors.New("talos-factory-url must be an https address")
		}
		if _, err := upgradetargets.NewFactory(c.TalosFactoryURL, nil); err != nil {
			return errors.New("talos-factory-url must be an https address without a query, a fragment or a user")
		}
	}
	if c.KubernetesReleaseURL != "" && c.TalosVersionsFile == "" {
		if !strings.HasPrefix(c.KubernetesReleaseURL, "https://") {
			return errors.New("kubernetes-release-url must be an https address")
		}
		if _, err := upgradetargets.NewRelease(c.KubernetesReleaseURL, nil); err != nil {
			return errors.New("kubernetes-release-url must be an https address without a query, a fragment or a user")
		}
	}
	if c.PublicTLSPin != "" {
		if !publicTLSPinRE.MatchString(c.PublicTLSPin) {
			return errors.New("public-tls-pin must be sha256// and the base64 of a SHA-256 (44 characters ending in =)")
		}
	}
	if c.StoreDSNFile != "" && c.storePathGiven {
		return errors.New("store-path and store-dsn-file exclude each other: the store is SQLite or PostgreSQL")
	}
	if c.StoreDSNFile == "" {
		for _, f := range []struct{ name, value string }{{"store-password-file", c.StorePasswordFile}, {"store-user-file", c.StoreUserFile}} {
			if f.value != "" {
				return fmt.Errorf("%s is given without store-dsn-file: it is the password or user of a PostgreSQL store, and the store is SQLite", f.name)
			}
		}
	}
	if c.GroupsMaxAge <= 0 {
		return errors.New("groups-max-age must be more than zero")
	}
	if c.GroupsRefresh <= 0 || c.GroupsRefresh >= c.GroupsMaxAge {
		return errors.New("groups-refresh must be more than zero and below groups-max-age: groups are read again before they are too old to be believed")
	}
	if c.SessionLifetime <= 0 || c.SessionIdle <= 0 {
		return errors.New("session-lifetime and session-idle must be more than zero")
	}
	if c.AgentSilence < MinAgentSilence || c.AgentSilence > MaxAgentSilence {
		return fmt.Errorf("agent-silence must be from %s to %s", MinAgentSilence, MaxAgentSilence)
	}
	if c.AgentStale < MinAgentStale {
		return fmt.Errorf("agent-stale must be at least %s", MinAgentStale)
	}
	if c.AgentStale >= c.AgentSilence {
		return fmt.Errorf("agent-stale (%s) must be below agent-silence (%s): a cluster is shown stale before it is shown disconnected; set both", c.AgentStale, c.AgentSilence)
	}
	if c.Has(RoleAPI) {
		for name, v := range map[string]string{"public-url": c.PublicURL, "oidc-issuer": c.OIDCIssuer, "oidc-client-id": c.OIDCClientID} {
			if v == "" {
				return fmt.Errorf("%s is required to serve the API: the hub does not run without sign-in", name)
			}
		}
	}
	// The form of link-public-address is checked whenever it is set, also
	// by a role that does not use it: a value that would stop the gateway
	// is not carried silently in the settings of another process.
	if c.LinkPublicAddress != "" {
		if _, _, err := c.linkNames(); err != nil {
			return err
		}
	}
	if c.Has(RoleGateway) {
		if c.LinkListen == "" {
			return errors.New("link-listen is required to run the agent gateway")
		}
		if c.LinkCACertFile == "" || c.LinkCAKeyFile == "" {
			return errors.New("link-ca-cert-file and link-ca-key-file are required to run the agent gateway")
		}
		if filepath.Clean(c.LinkCACertFile) == filepath.Clean(c.LinkCAKeyFile) {
			return errors.New("link-ca-cert-file and link-ca-key-file name the same file")
		}
		if c.LinkPublicAddress == "" {
			return errors.New("link-public-address is required to run the agent gateway: agents hold the hub's certificate against the address they dial")
		}
	}
	return nil
}

// publicTLSPinRE is the form of curl's --pinnedpubkey for one SHA-256.
var publicTLSPinRE = regexp.MustCompile(`^sha256//[A-Za-z0-9+/]{43}=$`)

// errLinkPublicAddress is the answer to a link-public-address that is not
// in the form linkNames describes. Every such refusal wraps it and adds
// what is wrong, in words that never repeat the value.
var errLinkPublicAddress = errors.New("link-public-address must be host:port, with a DNS name, an IPv4 address or an IPv6 address in brackets, and a port from 1 to 65535")

// badLinkAddress is a refusal of link-public-address for the given reason.
func badLinkAddress(reason string) error {
	return fmt.Errorf("%w: %s", errLinkPublicAddress, reason)
}

// linkNames returns what the hub's link certificate is issued for: the host
// of link-public-address, as a DNS name or as an address. The form is
// decided here, when the settings are read and whatever the role, and it
// is strict, because the host goes into a certificate and agents dial what
// is written:
//
//   - the host is a DNS name the link CA would put in a certificate
//     (pki.ValidDNSName), an IPv4 address in dotted decimal, or an IPv6
//     address in brackets. Brackets hold an IPv6 address and nothing else;
//     an IPv6 address has no zone and is not an IPv4 address in IPv6 form;
//     the unspecified addresses are refused, since no agent can dial them;
//   - the port is 1 to 65535 in decimal digits, with no sign and no leading
//     zero.
func (c *Config) linkNames() (dnsNames []string, ips []net.IP, err error) {
	if c.LinkPublicAddress == "" {
		return nil, nil, errors.New("link-public-address is not set")
	}
	const badPort = "the port is missing, or is not a number from 1 to 65535 in decimal digits without a sign or a leading zero"
	i := strings.LastIndexByte(c.LinkPublicAddress, ':')
	if i < 0 {
		return nil, nil, badLinkAddress(badPort)
	}
	host, port := c.LinkPublicAddress[:i], c.LinkPublicAddress[i+1:]
	if len(port) < 1 || len(port) > 5 || port[0] == '0' || strings.Trim(port, "0123456789") != "" {
		return nil, nil, badLinkAddress(badPort)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return nil, nil, badLinkAddress(badPort)
	}
	const unspecified = "the unspecified address is not one an agent can dial"
	switch {
	case host == "":
		return nil, nil, badLinkAddress("there is no host before the port")
	case strings.HasPrefix(host, "["):
		if !strings.HasSuffix(host, "]") {
			return nil, nil, badLinkAddress("brackets hold an IPv6 address and nothing else")
		}
		ip, err := netip.ParseAddr(host[1 : len(host)-1])
		switch {
		case err != nil:
			return nil, nil, badLinkAddress("brackets hold an IPv6 address and nothing else")
		case ip.Is4():
			return nil, nil, badLinkAddress("an IPv4 address is written without brackets")
		case ip.Zone() != "":
			return nil, nil, badLinkAddress("an IPv6 address with a zone cannot be in a certificate")
		case ip.Is4In6():
			return nil, nil, badLinkAddress("an IPv4 address in IPv6 form is written as the IPv4 address, without brackets")
		case !ip.Is6():
			return nil, nil, badLinkAddress("brackets hold an IPv6 address and nothing else")
		case ip.IsUnspecified():
			return nil, nil, badLinkAddress(unspecified)
		}
		return nil, []net.IP{ip.AsSlice()}, nil
	}
	if ip, err := netip.ParseAddr(host); err == nil {
		switch {
		case !ip.Is4():
			return nil, nil, badLinkAddress("an IPv6 address is written in brackets")
		case ip.IsUnspecified():
			return nil, nil, badLinkAddress(unspecified)
		}
		return nil, []net.IP{ip.AsSlice()}, nil
	}
	if !pki.ValidDNSName(host) {
		switch {
		case strings.HasSuffix(host, "."):
			return nil, nil, badLinkAddress("the name ends in a dot")
		case pki.EndsInNumber(host):
			return nil, nil, badLinkAddress("the last label of the name is a number, decimal or hexadecimal, which programs may read as an address")
		}
		return nil, nil, badLinkAddress("the host is not a name a certificate can carry: labels of letters, digits and hyphens, at most 63 characters each and 253 in all")
	}
	return []string{host}, nil, nil
}

// The bounds of agent-silence: below the shortest period of an agent a
// cluster would flicker; above a day nobody learns that an agent is gone.
// agent-stale is at least two of the shortest periods, and below
// agent-silence, which bounds it from above.
const (
	MinAgentStale   = 20 * time.Second
	MinAgentSilence = 30 * time.Second
	MaxAgentSilence = 24 * time.Hour
)

// attachmentWatchEvery is how often the hub looks for clusters whose agent
// went quiet: a tenth of agent-stale, the first of the two moves, at most
// ten seconds, so the event comes at most that late after the state the API
// already shows.
func attachmentWatchEvery(stale time.Duration) time.Duration {
	return min(stale/10, 10*time.Second)
}
