//go:build manage

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/minosfleet/minosd/internal/agent/form/pod"
	"github.com/minosfleet/minosd/internal/agent/kube"
	"github.com/minosfleet/minosd/internal/agent/msync"
	"github.com/minosfleet/minosd/internal/agent/nodes"
	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/agent/readyz"
	"github.com/minosfleet/minosd/internal/agent/run"
	"github.com/minosfleet/minosd/internal/agent/signature"
	"github.com/minosfleet/minosd/internal/agent/upgrade"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// newUpgrader is what runs upgrade requests as the command runs it, in the
// manage mode only: the engine of package upgrade, on the Talos API
// through the credential the form gives, the image factory's registry
// read anonymously, the factory's signature checked offline, the
// Kubernetes images' signatures checked offline, and the nodes
// cordoned and drained on the rights of the manage mode's ClusterRole, a
// Kubernetes upgrade ended by the sync of the bootstrap manifests on the
// rights of the same ClusterRole. The agent says that it runs upgrade
// requests only while Ready says so.
func newUpgrader(log *slog.Logger) (run.Upgrader, error) {
	// The gates' read of a control plane's API server, first: a test holds
	// the command to it.
	api, err := apiServerOf()
	if err != nil {
		return nil, err
	}
	client, err := nodes.InClusterClient()
	if err != nil {
		return nil, err
	}
	kubeCfg, err := msync.InCluster()
	if err != nil {
		return nil, err
	}
	syncer, err := msync.New(msync.Config{TalosConfig: here.Talos(), TalosEndpoints: talosEndpoints, Kube: kubeCfg, Log: log,
		Wide: func(ctx context.Context) error { return nodes.AllowedOf(ctx, client, msync.WideRights) }})
	if err != nil {
		return nil, err
	}
	own, err := here.Open()
	if err != nil {
		return nil, err
	}
	leases, err := pod.LeasesOf(own)
	if err != nil {
		return nil, err
	}
	checker, err := signature.NewInstaller()
	if err != nil {
		return nil, err
	}
	u := &upgrader{log: log, allowed: func(ctx context.Context) error { return nodes.Allowed(ctx, client) },
		syncAllowed:  func(ctx context.Context) error { return nodes.AllowedOf(ctx, client, msync.Rights) },
		holdsAllowed: func(ctx context.Context) error { return nodes.AllowedOf(ctx, client, nodes.HoldRights) }}
	u.own, u.ownErr = podFromEnv(os.Getenv)
	var n upgrade.Nodes
	if u.ownErr == nil {
		if n, err = nodes.New(nodes.Config{Client: client, Own: u.own, Log: log}); err != nil {
			return nil, err
		}
	}
	u.cfg, err = upgradeConfig(n, checker, api, func(ctx context.Context) error {
		// One authenticated request as the agent's account: its own Lease,
		// which its Role lets it read.
		_, err := leases.Get(ctx, kube.Lease, metav1.GetOptions{})
		return err
	}, syncer, log)
	if err != nil {
		return nil, err
	}
	if u.ownErr == nil {
		// A step on the machine the agent runs on is handed to a ready
		// standby pod when there is one.
		u.cfg.Standby = &nodes.Standby{Client: client, Own: u.own}
	}
	u.address = func(ctx context.Context) (string, error) { return nodes.OwnAddress(ctx, client, u.own) }
	if u.ownErr == nil {
		u.holds = n.(*nodes.Nodes)
	}
	return u, nil
}

// ClusterHolds reads the pods disruption budgets hold now on every machine,
// for the snapshot (observe.Collector.Holds); the observe build has no
// such reader.
func (u *upgrader) ClusterHolds(ctx context.Context) ([]observe.HeldNode, error) {
	if u.holds == nil {
		return nil, u.ownErr
	}
	by, err := u.holds.ClusterHolds(ctx)
	if errors.Is(err, nodes.ErrBudgetsForbidden) {
		return nil, observe.ErrHoldsDenied
	}
	if err != nil {
		return nil, err
	}
	out := make([]observe.HeldNode, 0, len(by))
	for _, n := range by {
		o := observe.HeldNode{Addresses: n.Addresses}
		for _, h := range n.Holds {
			o.Holds = append(o.Holds, observe.DrainHold{Namespace: h.Namespace, Pod: h.Name, UID: h.UID, Budgets: h.Budgets,
				Allowed: h.Allowed, CurrentHealthy: h.CurrentHealthy, DesiredHealthy: h.DesiredHealthy, Expected: h.Expected,
				Always: h.Always, ControllerKind: h.ControllerKind, ControllerName: h.ControllerName})
		}
		out = append(out, o)
	}
	return out, nil
}

// ClusterPinned reads the pods a drain cannot move on every machine, for
// the snapshot (observe.Collector.Pinned); the observe build has no such
// reader.
func (u *upgrader) ClusterPinned(ctx context.Context) ([]observe.PinnedNode, error) {
	if u.holds == nil {
		return nil, u.ownErr
	}
	by, err := u.holds.ClusterPinned(ctx)
	if errors.Is(err, nodes.ErrVolumesForbidden) {
		return nil, observe.ErrPinnedDenied
	}
	if err != nil {
		return nil, err
	}
	out := make([]observe.PinnedNode, 0, len(by))
	for _, n := range by {
		o := observe.PinnedNode{Addresses: n.Addresses}
		for _, p := range n.Pins {
			o.Pods = append(o.Pods, observe.PinnedPod{Namespace: p.Namespace, Pod: p.Name, UID: p.UID, Claim: p.Claim,
				ControllerKind: p.ControllerKind, ControllerName: p.ControllerName})
		}
		out = append(out, o)
	}
	return out, nil
}

// apiServerOf is the read of a control plane's API server the command
// gives the engine: the pod's token and the cluster's CA
// (TestTheUpgraderAsksTheAPIServersThroughReadyz).
var apiServerOf = func() (upgrade.APIServer, error) { return readyz.InCluster() }

// upgradeConfig is the engine's configuration as the command makes it,
// from what only a pod has: the nodes, the installer's signature checker,
// the read of a control plane's API server and the Kubernetes API's
// answer. The Kubernetes images' checker is made here, of the built-in
// root, so that what the command runs is what its tests read.
func upgradeConfig(n upgrade.Nodes, checker upgrade.Verifier, api upgrade.APIServer, answers func(context.Context) error, manifests upgrade.Manifests, log *slog.Logger) (upgrade.Config, error) {
	kubeChecker, err := signature.NewKube()
	if err != nil {
		return upgrade.Config{}, err
	}
	return upgrade.Config{
		Open: func(ctx context.Context) (upgrade.Talos, error) {
			return upgrade.OpenTalos(ctx, here.Talos(), "", talosEndpoints, mountedNodes())
		},
		Nodes:      n,
		Registry:   upgrade.NewRegistry(nil),
		Verifier:   checker,
		APIAnswers: answers,
		// A control plane's API server is asked at its machine's address
		// (readyz, the gates).
		APIServer:   api,
		Log:         log,
		MaxMachines: run.MaxMachines,
		// A Kubernetes upgrade changes a machine's configuration through
		// the apply engine's client and builder.
		OpenConfigs: openConfigs,
		Images:      images{},
		// It ends with the sync of the bootstrap manifests.
		Manifests: manifests,
		// Every image it sets is signed by its repository's identity,
		// checked before any machine changes; the registries read
		// anonymously.
		KubeImages: upgrade.NewKubeImages(nil, kubeChecker),
	}, nil
}

// podFromEnv is the agent's own pod as the Downward API gives it to the
// container (internal/attach/templates/deployment.tmpl): nodes.ErrNoOwnPod
// when any part is missing.
func podFromEnv(getenv func(string) string) (nodes.Pod, error) {
	p := nodes.Pod{Namespace: getenv(nodes.EnvPodNamespace), Name: getenv(nodes.EnvPodName), UID: getenv(nodes.EnvPodUID)}
	if p.Namespace == "" || p.Name == "" || p.UID == "" {
		return nodes.Pod{}, nodes.ErrNoOwnPod
	}
	return p, nil
}

// rightsRead bounds one question of the rights at the start of a run,
// and rightsEach adds to it for every review the question asks: the
// reviews go one at a time through a client that sends at most five
// requests a second after its first ten (client-go's default), so the
// fifty reviews of the sync and its checks take about eight seconds by
// themselves.
// rightsTries is how many times one that got no answer is asked.
const (
	rightsRead  = 10 * time.Second
	rightsEach  = 250 * time.Millisecond
	rightsTries = 3
)

// rightsBound bounds one question of n reviews.
func rightsBound(n int) time.Duration { return rightsRead + time.Duration(n)*rightsEach }

// upgrader is the manage build's run.Upgrader.
type upgrader struct {
	cfg    upgrade.Config
	own    nodes.Pod
	ownErr error
	log    *slog.Logger
	// address reads the address of the node the agent's pod runs on.
	address func(ctx context.Context) (string, error)
	// allowed asks the API server whether the agent's account has the
	// rights of the manage mode's ClusterRole (nodes.Allowed).
	allowed func(ctx context.Context) error
	// syncAllowed asks it whether the account has the rights of the
	// manifests sync (msync.Rights): asked at the start of a Kubernetes
	// upgrade only, so that a Talos upgrade does not need them.
	syncAllowed func(ctx context.Context) error
	// holdsAllowed asks whether the account may list disruption budgets
	// and delete pods (nodes.HoldRights): a held drain then pauses the run
	// with the pods named, and a resume's picks are deleted.
	holdsAllowed func(ctx context.Context) error
	// rightsPause is the pause between two questions of the rights that
	// got no answer; zero for 10 s.
	rightsPause time.Duration

	// engine is made at the first request, with the address of the node
	// the agent's pod runs on, which does not change for the pod's life:
	// one engine, which runs one request at a time.
	mu     sync.Mutex
	engine *upgrade.Engine

	// holds reads the holds of the whole cluster for the snapshot; nil
	// without the agent's own pod.
	holds *nodes.Nodes
}

// Ready says whether the agent may say that it runs upgrade requests: its
// own pod is named to it, and its account has every right of the manage
// mode's ClusterRole, as the API server answers now.
func (u *upgrader) Ready(ctx context.Context) error {
	if u.ownErr != nil {
		return u.ownErr
	}
	err := u.allowed(ctx)
	if errors.Is(err, nodes.ErrRightUnread) {
		// Not a no: the loop asks again before its Hello says anything.
		return fmt.Errorf("%w: %w", run.ErrNotDecided, err)
	}
	return err
}

// DrainHolds says whether the agent may say that a held drain pauses its
// runs: its account has the rights of nodes.HoldRights now. A review that
// got no answer is a no for this Hello.
func (u *upgrader) DrainHolds(ctx context.Context) bool {
	return u.holdsAllowed != nil && u.holdsAllowed(ctx) == nil
}

// refusedNow is the word the request, or a check of one, is refused with
// before the engine is asked, "" for none, and the engine otherwise. The
// rights are asked again: the ClusterRole may have gone since the Hello. A
// review that got no answer is asked again, at most rightsTries times; a
// refusal is a no at once.
func (u *upgrader) refusedNow(ctx context.Context, kubernetes bool) (*upgrade.Engine, upgrade.Reason) {
	e, why := u.engineOf(ctx)
	if why != "" {
		return nil, why
	}
	if u.rightsNow(ctx, u.allowed, rightsBound(len(nodes.Rights))) != nil {
		return nil, upgrade.ReasonRights
	}
	if kubernetes && (u.syncAllowed == nil || u.rightsNow(ctx, u.syncAllowed, rightsBound(len(msync.Rights))) != nil) {
		return nil, upgrade.ReasonRights
	}
	return e, ""
}

// Check looks at what a request for the offer's version would find, on the
// engine that runs a request, and changes nothing.
func (u *upgrader) Check(ctx context.Context, offer linkclient.UpgradeCheckOffer) linkclient.UpgradeCheckAnswer {
	e, why := u.refusedNow(ctx, offer.Kubernetes)
	if why != "" {
		return upgrade.CheckAnswer(offer.Request, upgrade.CheckReport{Refused: why})
	}
	return upgrade.CheckAnswer(offer.Request, e.Check(ctx, upgrade.CheckOf(offer)))
}

// Upgrade runs the request of the offer on the one engine.
func (u *upgrader) Upgrade(ctx context.Context, offer linkclient.UpgradeOffer, ctl run.UpgradeControl) linkclient.UpgradeProgress {
	e, why := u.refusedNow(ctx, offer.Kubernetes)
	if why == "" && offer.DrainHolds && (u.holdsAllowed == nil || u.rightsNow(ctx, u.holdsAllowed, rightsBound(len(nodes.HoldRights))) != nil) {
		// The rights went since the Hello: a held drain ends the machine
		// drainBlocked, as an agent without them does.
		u.log.Warn("agent: upgrade: the agent's account may no longer list disruption budgets or delete pods; a held drain ends its machine drainBlocked")
		offer.DrainHolds = false
	}
	if why != "" {
		u.log.Warn("agent: upgrade: the request is refused before any machine changed", "reason", string(why))
		return upgrade.ProgressOf(offer.Request, upgrade.Report{Phase: upgrade.PhaseEnded, End: upgrade.EndRefused, Refused: why})
	}
	rep := e.Run(ctx, upgrade.RequestOf(offer), controlOf(offer.Request, ctl))
	return upgrade.ProgressOf(offer.Request, rep)
}

// controlOf is the engine's control of the loop's, for the request named.
func controlOf(request string, ctl run.UpgradeControl) upgrade.Control {
	return upgrade.Control{
		Report:  func(r upgrade.Report) { ctl.Report(upgrade.ProgressOf(request, r)) },
		Proceed: ctl.Proceed,
		Resume:  ctl.Resume,
		Pauses:  pausesOf(ctl.Pauses),
		Taken:   ctl.Taken,
		// The pods callers picked to delete past their budgets.
		Picks:     picksOf(ctl.Picks),
		WaitPicks: waitPicksOf(ctl.WaitPicks),
		Fence:     ctl.Fence,
		Live:      ctl.Live,
		// The run is handed over to a standby only where the loop can end
		// its term for it.
		HandOver: ctl.HandOver,
	}
}

// rightsNow asks for the rights, again after a pause while the review gets
// no answer, at most rightsTries times, each ask bounded by bound.
func (u *upgrader) rightsNow(ctx context.Context, allowed func(context.Context) error, bound time.Duration) error {
	pause := u.rightsPause
	if pause <= 0 {
		pause = 10 * time.Second
	}
	var err error
	for try := 0; try < rightsTries; try++ {
		if try > 0 {
			t := time.NewTimer(pause)
			select {
			case <-ctx.Done():
				t.Stop()
				return ctx.Err()
			case <-t.C:
			}
		}
		actx, cancel := context.WithTimeout(ctx, bound)
		err = allowed(actx)
		cancel()
		if !errors.Is(err, nodes.ErrRightUnread) {
			return err
		}
	}
	return err
}

// engineOf is the engine, made once the address of the agent's own
// machine was read: a reason of the engine's when it cannot be.
func (u *upgrader) engineOf(ctx context.Context) (*upgrade.Engine, upgrade.Reason) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.engine != nil {
		return u.engine, ""
	}
	if u.ownErr != nil {
		return nil, upgrade.ReasonOwnUnknown
	}
	own, err := u.address(ctx)
	if err != nil {
		return nil, upgrade.ReasonOwnUnknown
	}
	cfg := u.cfg
	cfg.Own = own
	e, err := upgrade.New(cfg)
	if err != nil {
		return nil, upgrade.ReasonOwnUnknown
	}
	u.engine = e
	return e, ""
}

// picksOf is the engine's reading of the picks the loop holds; nil when
// the loop gives none.
func picksOf(read func() []linkclient.PodPick) func() []upgrade.PodPick {
	if read == nil {
		return nil
	}
	return func() []upgrade.PodPick { return upgrade.PicksOf(read()) }
}

// waitPicksOf is the engine's reading of the picks made during a wait; nil
// when the loop gives none.
func waitPicksOf(read func(string) []linkclient.PodPick) func(string) []upgrade.PodPick {
	if read == nil {
		return nil
	}
	return func(machine string) []upgrade.PodPick { return upgrade.PicksOf(read(machine)) }
}

// pausesOf is the engine's reading of where the hub says the run pauses;
// nil when the loop gives no word.
func pausesOf(read func() linkclient.UpgradePauses) func() upgrade.Pauses {
	if read == nil {
		return nil
	}
	return func() upgrade.Pauses { return upgrade.PausesOf(read()) }
}
