// Command minosd-agent is the agent that minosctl attach puts into a
// cluster. It connects outward to the hub, reads the cluster's machines
// through the Talos API and sends what it read as snapshots, in clear only
// what is on its allow-list and everything else as a keyed digest.
//
// By default it observes: no call of it changes a machine. In Kubernetes it
// reads and updates three objects that attach created, by their names (its
// Secret for the hub, its digest key Secret, its Lease), and creates
// nothing. It listens on nothing.
//
// The manage mode is in another image, built with the tag "manage"
// (manage_on.go): only that build holds the apply engine (package apply),
// the one part of the agent that changes a machine and that creates
// Kubernetes Events in its namespace, and it builds the engine only with
// --mode=manage, which the cluster's owner sets on the agent's Deployment.
// This build (manage_off.go) holds no code that writes to a machine, and
// refuses --mode=manage. In the manage mode the agent says so in every
// Hello and runs the apply requests the hub offers, one at a time; in the
// observe mode it says observe and never asks for one.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	"github.com/minosfleet/minosd/internal/agent/compare"
	"github.com/minosfleet/minosd/internal/agent/form"
	"github.com/minosfleet/minosd/internal/agent/form/pod"
	"github.com/minosfleet/minosd/internal/agent/form/talos"
	"github.com/minosfleet/minosd/internal/agent/kube"
	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/agent/run"
	"github.com/minosfleet/minosd/internal/agent/talosaccess"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// here is where this process runs, and everything the agent takes from
// its surroundings comes through it: a pod of the agent's Deployment, the
// form --form=pod names. The form talos (a container Talos runs) is put
// together in serveTalos and does not run yet.
var here form.Form = pod.Form{}

// version is set at release time with -ldflags; a build without it reports
// what the Go toolchain recorded.
var version = ""

func buildVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "(devel)"
}

// options is what the attach manifest passes, and what an owner may add.
type options struct {
	hubURL        string
	hubCAFile     string
	clusterID     string
	joinTokenFile string
	period        time.Duration
	logLevel      slog.Level
	mode          string
	configImport  string
	// form is where the agent runs (form.Pod or form.Talos); stateDir the
	// directory of the form talos.
	form     string
	stateDir string
	version  bool
}

// The agent's modes: observe, the default, and manage, which the owner
// sets in the cluster.
const (
	modeObserve = "observe"
	modeManage  = "manage"
)

const maxCABytes = 64 << 10

var errHelp = errors.New("help")

func parse(args []string, out io.Writer) (options, error) {
	var o options
	var level string
	fs := flag.NewFlagSet("minosd-agent", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.StringVar(&o.hubURL, "hub-url", "", "the address of the hub's agent link: https://host[:port]")
	fs.StringVar(&o.hubCAFile, "hub-ca-file", "", "the file with the certificate of the hub's link CA, the only authority trusted for the hub")
	fs.StringVar(&o.clusterID, "cluster-id", "", "the hub's identifier of this cluster")
	fs.StringVar(&o.joinTokenFile, "join-token-file", "", "the file with the join token; only its path is taken here")
	fs.DurationVar(&o.period, "snapshot-period", run.DefaultPeriod, "how often the cluster is read and a snapshot is sent, from 10s to 1h")
	fs.StringVar(&level, "log-level", "info", "debug, info, warn or error")
	fs.StringVar(&o.mode, "mode", modeObserve, "observe (the default: no call changes a machine) or manage (the owner allows the agent to apply the cluster's intent)")
	fs.StringVar(&o.configImport, "config-import", linkclient.ConfigImportAllowed, "allowed (the default: the agent reads the machines' configurations, redacted by Talos, when an operator asks the hub for an import) or forbidden (it reads none)")
	fs.StringVar(&o.form, "form", form.Pod, "pod (the default: a pod of the agent's Deployment, on Talos 1.13 and 1.14) or talos (a container that Talos runs on a control plane, on Talos 1.15)")
	fs.StringVar(&o.stateDir, "state-dir", "", "the agent's own directory, the volume of its document: only with --form=talos")
	fs.BoolVar(&o.version, "version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return o, errHelp
		}
		return o, err
	}
	if fs.NArg() != 0 {
		return o, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if o.version {
		return o, nil
	}
	required := [][2]string{{"hub-url", o.hubURL}, {"hub-ca-file", o.hubCAFile}, {"cluster-id", o.clusterID}}
	switch o.form {
	case form.Pod:
		required = append(required, [2]string{"join-token-file", o.joinTokenFile})
		if o.stateDir != "" {
			return o, errors.New("--state-dir is only for --form=talos: a pod keeps its identity in its Secret")
		}
	case form.Talos:
		required = append(required, [2]string{"state-dir", o.stateDir})
		if o.joinTokenFile != "" {
			return o, errors.New("--join-token-file is not taken with --form=talos: no join token enters a machine")
		}
	default:
		return o, errors.New("--form must be pod or talos")
	}
	for _, f := range required {
		if f[1] == "" {
			return o, fmt.Errorf("--%s is required", f[0])
		}
	}
	if o.period < run.MinPeriod || o.period > run.MaxPeriod {
		return o, fmt.Errorf("--snapshot-period must be from %s to %s", run.MinPeriod, run.MaxPeriod)
	}
	if o.mode != modeObserve && o.mode != modeManage {
		return o, errors.New("--mode must be observe or manage")
	}
	if o.configImport != linkclient.ConfigImportAllowed && o.configImport != linkclient.ConfigImportForbidden {
		return o, errors.New("--config-import must be allowed or forbidden")
	}
	if err := o.logLevel.UnmarshalText([]byte(level)); err != nil {
		return o, errors.New("--log-level must be debug, info, warn or error")
	}
	return o, nil
}

func main() {
	os.Exit(start(os.Args[1:], os.Stdout, os.Stderr))
}

func start(args []string, stdout, stderr io.Writer) int {
	o, err := parse(args, stderr)
	switch {
	case errors.Is(err, errHelp):
		return 0
	case err != nil:
		fmt.Fprintln(stderr, "minosd-agent:", err)
		return 2
	case o.version:
		fmt.Fprintln(stdout, buildVersion())
		return 0
	}
	// The form is checked against what is here before anything else, and
	// a container that Talos runs keeps its memory from core files and
	// /proc before any key exists in it.
	if err := form.Check(o.form); err != nil {
		fmt.Fprintln(stderr, "minosd-agent:", err)
		return 2
	}
	if o.form == form.Talos {
		if err := harden(); err != nil {
			fmt.Fprintln(stderr, "minosd-agent:", err)
			return 1
		}
	}
	log := slog.New(slog.NewJSONHandler(stdout, &slog.HandlerOptions{Level: o.logLevel}))

	// The first signal starts an orderly end; a second one ends the process
	// at once.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	go func() {
		<-ctx.Done()
		stop()
	}()
	run := serve
	if o.form == form.Talos {
		run = serveTalos
	}
	if err := run(ctx, o, log); err != nil {
		log.Error("agent: cannot start", "error", err.Error())
		return 1
	}
	log.Info("agent: ended")
	return 0
}

// linkConfig is the link's configuration: the hub, its CA, the cluster,
// where the identity is kept, the cluster's CA as the form reads it, and
// whether this build says that it runs upgrade requests of kind
// kubernetes, and in steps. The pod dials the hub itself, through no
// proxy.
func linkConfig(o options, pin []byte, store linkclient.IdentityStore) linkclient.Config {
	return linkclient.Config{HubURL: o.hubURL, HubCAPEM: pin, ClusterID: o.clusterID, Store: store,
		UpgradesKubernetes: upgradesKubernetes, UpgradeSteps: upgradeSteps, KubernetesCA: here.ClusterCA}
}

// harden is talos.Harden; a test replaces it.
var harden = talos.Harden

// errTalosNotBuilt is the end of serveTalos.
var errTalosNotBuilt = errors.New("--form=talos does not run in this release yet: its reads of the machines and its enrolment without a join token are not built. Nothing was read or sent")

// talosLinkConfig is the link's configuration in the form talos: as the
// pod's, with the form's cluster CA and the proxy of the container's own
// environment, which is refused when it holds a user or a password.
func talosLinkConfig(o options, pin []byte, f *talos.Form, own form.Own) (linkclient.Config, error) {
	proxy, err := talos.Proxy()
	if err != nil {
		return linkclient.Config{}, err
	}
	return linkclient.Config{HubURL: o.hubURL, HubCAPEM: pin, ClusterID: o.clusterID, Store: own.Identity(),
		UpgradesKubernetes: upgradesKubernetes, UpgradeSteps: upgradeSteps, KubernetesCA: f.ClusterCA, Proxy: proxy,
		// The hub pins the key of an agent that Talos runs: its renewals
		// are kept in its directory before they are sent.
		KeyPinned: true}, nil
}

// serveTalos puts together what the form talos has: the hub's pin, the
// agent's directory, the proxy of its environment; then it stops, and
// says why. It reads nothing of the machine: no key is minted.
func serveTalos(_ context.Context, o options, _ *slog.Logger) error {
	pin, err := readPin(o.hubCAFile)
	if err != nil {
		return err
	}
	access := talosaccess.New()
	defer access.Close()
	f, err := talos.New(access, o.clusterID, o.stateDir)
	if err != nil {
		return err
	}
	own, err := f.Open()
	if err != nil {
		return err
	}
	// The link's configuration is made, and its proxy checked, so that what
	// can be refused now is; the link itself is made once the form runs.
	if _, err := talosLinkConfig(o, pin, f, own); err != nil {
		return err
	}
	return errTalosNotBuilt
}

// serve puts the agent together and runs it until ctx ends.
func serve(ctx context.Context, o options, log *slog.Logger) error {
	pin, err := readPin(o.hubCAFile)
	if err != nil {
		return err
	}
	own, err := here.Open()
	if err != nil {
		return err
	}
	leases, err := pod.LeasesOf(own)
	if err != nil {
		return err
	}
	store := own.Identity()
	client, err := linkclient.New(linkConfig(o, pin, store))
	if err != nil {
		return err
	}
	defer client.Close()
	keys := own.DigestKey()
	workloads, err := here.Workloads()
	if err != nil {
		return err
	}
	collector := newCollector(keys, workloads, log)
	// What the comparisons saw of each machine, for the next one and for the
	// engine: a value another than then was changed on the machine.
	memory := &compare.Memory{}
	// The engine is built before the loop, and only in the manage mode.
	applier, err := engineFor(o.mode, func() (run.Applier, error) { return newEngine(log, namesExtraOf(o.configImport), memory) })
	if err != nil {
		return err
	}
	// So is the agent update: the change of the agent's own image.
	updater, err := updaterFor(o.mode, newUpdater)
	if err != nil {
		return err
	}
	// And what runs upgrade requests.
	upgrader, err := upgraderFor(o.mode, func() (run.Upgrader, error) { return newUpgrader(log) })
	if err != nil {
		return err
	}
	// The manage build's upgrader also reads, once a pass, the pods
	// disruption budgets hold now; the observe build reads none.
	collector.Holds = holdsOf(upgrader)
	collector.Pinned = pinnedOf(upgrader)
	// The comparison with the owner's intent reads as the collector does,
	// with the same credential, and writes nothing.
	// The paths only a machine holds are named in a comparison of the
	// whole form only where the owner allows config imports: they are
	// names of the machine's own configuration.
	// Each machine's read goes with its digest, keyed as the snapshot's
	// digests are: an apply request made after the read is bound to it.
	comparison := &compare.Pass{Open: collector.Open, Log: log, NamesExtra: namesExtraOf(o.configImport), Key: keys.Key, Memory: memory}
	agent, err := run.New(run.Config{
		Link:    client,
		Collect: collector.Collect,
		Compare: comparison.CompareAmong,
		Match:   comparison.Match,
		Memory:  memory,
		// A config import reads as the comparison does, and only when the
		// owner did not forbid it.
		ConfigImport: o.configImport, KubernetesCA: here.ClusterCA,
		ReadImport: comparison.ReadImport,
		KeyGeneration: func(ctx context.Context) (string, error) {
			key, err := keys.Key(ctx)
			if err != nil {
				return "", err
			}
			return key.Gen(), nil
		},
		Going:           own.Going,
		JoinTokenFile:   o.joinTokenFile,
		CanKeepIdentity: store.Writable,
		Version:         buildVersion(),
		Period:          o.period,
		Log:             log,
		Apply:           applier,
		Update:          updater,
		Template:        templateOf(updater),
		OwnTemplate:     ownTemplateOf(updater),
		Upgrade:         upgrader,
	})
	if err != nil {
		return err
	}
	identity, err := here.Self()
	if err != nil {
		return err
	}
	if applier == nil {
		log.Info("agent: started; it observes and changes no machine", "version", buildVersion(), "cluster", o.clusterID, "snapshotPeriod", o.period.String(), "mode", o.mode, "build", buildKind)
	} else {
		log.Info("agent: started in the manage mode; the apply engine is ready and the apply requests the hub offers are run one at a time", "version", buildVersion(), "cluster", o.clusterID, "snapshotPeriod", o.period.String(), "mode", o.mode, "build", buildKind)
	}
	holder := &kube.Holder{
		Client: leases, Name: kube.Lease, Identity: identity,
		OnWaiting: waitingLog(log),
		OnLost:    lostLog(log),
		// A pod that no longer runs what its Deployment says (the mode was
		// switched, or it took an agent update) gives the Lease up.
		Retired: agent.Retired,
		// It serves again when its Deployment is its own again (the mode
		// switched off and on, or the update undone, before the pod was
		// replaced).
		Rejoin: agent.Rejoin,
		// A pod that handed an upgrade request over before a step on its
		// own machine leaves the Lease to the standby for a while.
		Yielded: agent.Yielded,
		// A change this pod makes may take the API server away for longer
		// than the Lease is written for otherwise.
		Changing: agent.Changing,
	}
	learner := newLearner(agent.Status, log)
	return runPod(ctx, learner.Run, holder, func(leading context.Context) {
		log.Info("agent: this pod holds the agent's Lease and reports")
		term(ctx, leading, agent)
		log.Info("agent: this pod no longer reports")
	})
}

// talosEndpoints are the API servers' addresses this process learned from
// Talos, in its memory only: every Talos client of the agent dials them
// beside the credential's own endpoint, so that Talos is reached also
// while the cluster's DNS is down (observe.ClientOptions).
var talosEndpoints = &observe.TalosEndpoints{}

// newLearner is what keeps talosEndpoints current in this pod: it reads
// through the mounted credential, and reads nothing while the agent of
// this process is stopped (status says so).
func newLearner(status func() run.Status, log *slog.Logger) *observe.Learner {
	return &observe.Learner{
		Endpoints: talosEndpoints,
		Open:      openMounted,
		Stopped:   func() bool { return status().State == run.StateStopped },
		Log:       log,
	}
}

// mountedNodes is the lister of the cluster's Nodes the form gives, made
// once; nil where it cannot be made. Listing the machines asks it only
// when Talos discovery does not name every control plane
// (observe/sight.go).
var mountedNodes = sync.OnceValue(func() observe.NodeLister {
	n, err := here.Nodes()
	if err != nil {
		return nil
	}
	return n
})

// openMounted opens a reader of the credential the form gives.
func openMounted(ctx context.Context) (observe.TalosReader, error) {
	return observe.OpenTalos(ctx, here.Talos(), "", talosEndpoints, mountedNodes())
}

// leaseHolder is what runs the terms of the agent's Lease: *kube.Holder.
type leaseHolder interface {
	Run(ctx context.Context, work func(ctx context.Context)) error
}

// runPod is the life of one pod: it learns the API servers' addresses from
// its start and on its timer, whether or not it holds the Lease, and
// runs the Lease's terms. Learning only reads Talos; it opens no session
// with the hub and sends nothing.
func runPod(ctx context.Context, learn func(context.Context), holder leaseHolder, work func(context.Context)) error {
	learnCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		learn(learnCtx)
	}()
	defer func() {
		stop()
		<-done
	}()
	return holder.Run(ctx, work)
}

// engineFor builds the apply engine in the manage mode and nothing in any
// other: in the observe mode no code that writes to a machine is made. In
// the observe build (manage_off.go) build fails: that image has no engine.
func engineFor(mode string, build func() (run.Applier, error)) (run.Applier, error) {
	if mode != modeManage {
		return nil, nil
	}
	return build()
}

// updaterFor builds the agent update in the manage mode and nothing in any
// other: an agent that observes does not read its own image and changes
// nothing of its Deployment.
func updaterFor(mode string, build func() (run.Updater, error)) (run.Updater, error) {
	if mode != modeManage {
		return nil, nil
	}
	return build()
}

// upgraderFor builds what runs upgrade requests in the manage mode and
// nothing in any other: an agent that observes reads nothing of nodes and
// changes none.
func upgraderFor(mode string, build func() (run.Upgrader, error)) (run.Upgrader, error) {
	if mode != modeManage {
		return nil, nil
	}
	return build()
}

// templateOf is the agent's read of its own Deployment's mode: the
// manage build's updater reads it; nothing in the observe mode.
func templateOf(updater run.Updater) func(context.Context) (bool, error) {
	if m, ok := updater.(interface {
		RunsManage(context.Context) (bool, error)
	}); ok {
		return m.RunsManage
	}
	return nil
}

// ownTemplateOf is the agent's read of whether its own Deployment runs the
// image of this process's pod: the manage build's updater reads it; nothing
// in the observe mode, whose agent takes no update.
func ownTemplateOf(updater run.Updater) func(context.Context) (bool, error) {
	if m, ok := updater.(interface {
		RunsOwnImage(context.Context) (bool, error)
	}); ok {
		return m.RunsOwnImage
	}
	return nil
}

// holdsOf is the reader of the holds of the manage build's upgrader; nil
// in the observe mode.
func holdsOf(u run.Upgrader) observe.DrainHolds {
	if h, ok := u.(interface {
		ClusterHolds(context.Context) ([]observe.HeldNode, error)
	}); ok {
		return h.ClusterHolds
	}
	return nil
}

// pinnedOf is the reader of the pinned pods of the manage build's
// upgrader; nil in the observe mode.
func pinnedOf(u run.Upgrader) observe.PinnedPods {
	if h, ok := u.(interface {
		ClusterPinned(context.Context) ([]observe.PinnedNode, error)
	}); ok {
		return h.ClusterPinned
	}
	return nil
}

// reporter is what a term of the Lease runs: *run.Agent.
type reporter interface {
	Run(ctx context.Context)
	Goodbye(ctx context.Context) bool
	HandOver(ctx context.Context) bool
}

// term is one term of the Lease: the agent reports until leading ends.
// Only when the process itself is told to end (process is done), and not
// when the Lease alone was lost, does it ask for a goodbye: if the agent's
// Deployment is going, within two seconds, while the Lease is still held.
// Every other end of a term (the Deployment stays, or the Lease was lost)
// ends the session with a hand-over, which is not a goodbye, so that the
// next holder of the Lease is granted a session at once. Both come before
// the holder gives the Lease up: term returns first.
func term(process, leading context.Context, a reporter) {
	a.Run(leading)
	if process.Err() != nil && a.Goodbye(process) {
		return
	}
	a.HandOver(process)
}

// newCollector is the reader of the cluster as the command runs it.
func newCollector(keys observe.KeyStore, workloads observe.SystemWorkloads, log *slog.Logger) *observe.Collector {
	return &observe.Collector{
		Log: log,
		// The credential is the one the cluster issues to this pod and
		// renews; it is read for one pass and stays in this process.
		Open: openMounted,
		Keys: keys,
		// The hub takes no more machines of one cluster: the rest is not
		// read, and the snapshot says that there were more.
		MaxMachines: run.MaxMachines,
		// The Deployments and DaemonSets of kube-system, as Tables only.
		Workloads: workloads,
	}
}

// waitingLog says why this pod does not report, when that changes and
// every ten minutes while it lasts. That another pod holds the Lease is
// the usual thing; that the Lease is missing, or that the API server
// cannot be asked or refuses, is not, and is logged as such, with the
// class of the failure.
func waitingLog(log *slog.Logger) func(kube.Waiting) {
	var last string
	var at time.Time
	return func(w kube.Waiting) {
		level, msg := slog.LevelInfo, "agent: another pod holds the agent's Lease; this one waits and reports nothing"
		switch {
		case w.Missing:
			level, msg = slog.LevelError, "agent: the Lease minosd-agent is not in the cluster, and the agent cannot create it; this pod reports nothing. Apply agent.yaml again"
		case w.Failed != "":
			level, msg = slog.LevelWarn, "agent: the agent's Lease cannot be taken; this pod reports nothing and tries again: "+w.Failed
		case w.Holder == "":
			msg = "agent: the agent's Lease is not this pod's yet; it waits and reports nothing"
		}
		if msg == last && time.Since(at) < 10*time.Minute {
			return
		}
		last, at = msg, time.Now()
		log.Log(context.Background(), level, msg, "holder", w.Holder)
	}
}

// lostLog says that this pod held the Lease and lost it, and why.
func lostLog(log *slog.Logger) func(kube.Waiting) {
	return func(w kube.Waiting) {
		switch {
		case w.Missing:
			log.Error("agent: this pod lost the agent's Lease: it is no longer in the cluster. The pod stops reporting; apply agent.yaml again")
		case w.Failed != "":
			log.Warn("agent: this pod lost the agent's Lease: it could not renew it in time. The pod stops reporting and tries to take the Lease again", "why", w.Failed)
		default:
			log.Warn("agent: this pod lost the agent's Lease to another holder and stops reporting", "holder", w.Holder)
		}
	}
}

// readPin reads the hub's CA certificate. It is public.
func readPin(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("the hub's CA file cannot be read")
	}
	defer f.Close()
	pin, err := io.ReadAll(io.LimitReader(f, maxCABytes+1))
	if err != nil || len(pin) > maxCABytes {
		return nil, errors.New("the hub's CA file cannot be read, or is larger than a CA certificate")
	}
	return pin, nil
}

// namesExtraOf says whether the agent names to the hub the paths only a
// machine holds, in its comparisons and in an apply's log: only where the
// owner allows config imports. Both read it from here
// (TestNamesExtraFollowsConfigImport).
func namesExtraOf(configImport string) bool {
	return configImport == linkclient.ConfigImportAllowed
}
