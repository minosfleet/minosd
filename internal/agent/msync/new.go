package msync

import (
	"context"
	"errors"
	"io"
	"log"
	"log/slog"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/fluxcd/cli-utils/pkg/kstatus/polling"
	fluxobj "github.com/fluxcd/cli-utils/pkg/object"
	fluxssa "github.com/fluxcd/pkg/ssa"
	"github.com/go-logr/logr"
	"github.com/siderolabs/go-kubernetes/kubernetes/manifests"
	"github.com/siderolabs/go-kubernetes/kubernetes/ssa"
	"github.com/siderolabs/go-kubernetes/kubernetes/upgrade"
	"github.com/siderolabs/talos/pkg/machinery/client"
	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"k8s.io/klog/v2"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/minosfleet/minosd/internal/agent/observe"
)

// Config is what New needs.
type Config struct {
	// TalosConfig is the path of the Talos credential the cluster mounts
	// into the agent's pod.
	TalosConfig string
	// TalosEndpoints are the API servers' addresses the agent learned,
	// dialled beside the credential's own endpoints; nil for none.
	TalosEndpoints *observe.TalosEndpoints
	// Kube is the agent's in-cluster configuration of the Kubernetes API.
	Kube *rest.Config
	Log  *slog.Logger
	// Wide asks the API server whether the agent's account has WideRights.
	Wide func(ctx context.Context) error
}

// InCluster is the agent's in-cluster configuration of the Kubernetes API
// for the sync: its account, each request bounded to 30 seconds.
func InCluster() (*rest.Config, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, errors.New("msync: this process does not run in a pod with a service account")
	}
	cfg.Timeout = 30 * time.Second
	return cfg, nil
}

// New is the Syncer on the Talos API through the mounted credential and on
// the Kubernetes API as the agent's account. It silences the library's
// loggers first (Quiet).
func New(cfg Config) (*Syncer, error) {
	if cfg.TalosConfig == "" || cfg.Kube == nil || cfg.Log == nil || cfg.Wide == nil {
		return nil, errors.New("msync: a configuration without its parts")
	}
	Quiet()
	kube := rest.CopyConfig(cfg.Kube)
	// The API server's warnings name objects: none is printed.
	kube.WarningHandler = rest.NoWarnings{}
	cs, err := kubernetes.NewForConfig(kube)
	if err != nil {
		return nil, errors.New("msync: no Kubernetes client can be made from the agent's account")
	}
	s := &Syncer{log: cfg.Log, wide: cfg.Wide}
	s.read = func(ctx context.Context, node string) ([]*unstructured.Unstructured, error) {
		c, err := openTalos(ctx, cfg.TalosConfig, cfg.TalosEndpoints)
		if err != nil {
			return nil, err
		}
		defer c.Close() //nolint:errcheck
		ms, err := manifests.GetBootstrapManifests(client.WithNode(ctx, node), c.COSI, nil)
		if err != nil {
			return nil, err
		}
		out := make([]*unstructured.Unstructured, 0, len(ms))
		for _, m := range ms {
			out = append(out, m)
		}
		return out, nil
	}
	s.inventory = func(ctx context.Context) ([]fluxobj.ObjMetadata, error) {
		cm, err := cs.CoreV1().ConfigMaps(InventoryNamespace).Get(ctx, InventoryName, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		out := make([]fluxobj.ObjMetadata, 0, len(cm.Data))
		for k := range cm.Data {
			m, err := fluxobj.ParseObjMetadata(k)
			if err != nil {
				return nil, errors.New("msync: an entry of the inventory is not an object's")
			}
			out = append(out, m)
		}
		return out, nil
	}
	s.manager = func(context.Context) (Manager, error) { return newManager(kube, cfg.Log, talosInventory) }
	s.preview = func(context.Context) (Manager, error) {
		return newManager(kube, cfg.Log, func(ctx context.Context, _ *kubernetes.Clientset) (ssa.Inventory, error) {
			held, err := s.inventory(ctx)
			return readInventory(held), err
		})
	}
	s.checks = func(ctx context.Context, path *upgrade.Path, cps, workers []string) error {
		c, err := openTalos(ctx, cfg.TalosConfig, cfg.TalosEndpoints)
		if err != nil {
			return err
		}
		defer c.Close() //nolint:errcheck
		checks, err := upgrade.NewChecks(path, c.COSI, kube, cps, workers, func(string, ...any) {})
		if err != nil {
			return err
		}
		return checks.Run(ctx)
	}
	return s, nil
}

// newManager is go-kubernetes's ssa.Manager made as its NewManager makes
// it (the same discovery, mapper, clients, status poller, flux resource
// manager as Talos's field manager, and Talos's inventory ConfigMap), but
// with the resource manager held by guarded, which NewManager does not let
// a caller do.
func newManager(kube *rest.Config, log *slog.Logger, inventoryOf func(context.Context, *kubernetes.Clientset) (ssa.Inventory, error)) (*ssa.Manager, error) {
	httpClient, err := rest.HTTPClientFor(kube)
	if err != nil {
		return nil, errors.New("msync: no HTTP client can be made from the agent's account")
	}
	dc, err := discovery.NewDiscoveryClientForConfigAndClient(kube, httpClient)
	if err != nil {
		return nil, errors.New("msync: no discovery client can be made from the agent's account")
	}
	mapper := restmapper.NewDeferredDiscoveryRESTMapper(memory.NewMemCacheClient(dc))
	kc, err := crclient.New(kube, crclient.Options{HTTPClient: httpClient, Mapper: mapper})
	if err != nil {
		return nil, errors.New("msync: no Kubernetes client can be made from the agent's account")
	}
	cs, err := kubernetes.NewForConfigAndClient(kube, httpClient)
	if err != nil {
		return nil, errors.New("msync: no Kubernetes client can be made from the agent's account")
	}
	rm := withGet{
		ResourceManager: fluxssa.NewResourceManager(kc, polling.NewStatusPoller(kc, mapper, polling.Options{}), fluxssa.Owner{Field: FieldManager}),
		client:          kc,
		mapper:          mapper,
	}
	inventory := func(ctx context.Context) (ssa.Inventory, error) {
		return inventoryOf(ctx, cs)
	}
	return ssa.NewCustomManager(holdDeletes(rm, log), inventory, httpClient, mapper), nil
}

// talosInventory is Talos's inventory for a sync: the library creates the
// ConfigMap where there is none.
func talosInventory(ctx context.Context, cs *kubernetes.Clientset) (ssa.Inventory, error) {
	return ssa.GetInventory(ctx, cs, InventoryNamespace, InventoryName)
}

// readInventory is what Talos's inventory holds, for a dry run: nothing of
// it is written.
type readInventory fluxobj.ObjMetadataSet

var errDryRun = errors.New("msync: a dry run writes no inventory")

func (readInventory) ID() string                    { return InventoryName }
func (i readInventory) Get() fluxobj.ObjMetadataSet { return slices.Clone(fluxobj.ObjMetadataSet(i)) }
func (readInventory) Update(fluxobj.ObjMetadataSet) {}
func (readInventory) Write(context.Context) error   { return errDryRun }
func (readInventory) Delete(context.Context) error  { return errDryRun }

// withGet is flux's resource manager with the Get by an object's identity
// that go-kubernetes's manager asks of it (before it prunes an object).
type withGet struct {
	*fluxssa.ResourceManager
	client crclient.Client
	mapper meta.RESTMapper
}

func (r withGet) Get(ctx context.Context, m fluxobj.ObjMetadata) (*unstructured.Unstructured, error) {
	mapping, err := r.mapper.RESTMapping(m.GroupKind)
	if err != nil {
		return nil, err
	}
	o := &unstructured.Unstructured{}
	o.SetGroupVersionKind(mapping.GroupVersionKind)
	if err := r.client.Get(ctx, crclient.ObjectKey{Namespace: m.Namespace, Name: m.Name}, o); err != nil {
		return nil, err
	}
	return o, nil
}

// openTalos is a Talos client of the mounted credential, through the
// endpoints every Talos client of the agent uses (observe.ClientOptions);
// its errors say nothing of the file.
func openTalos(ctx context.Context, path string, learned *observe.TalosEndpoints) (*client.Client, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("msync: the Talos credential cannot be read")
	}
	tc, err := clientconfig.FromBytes(raw)
	if err != nil {
		return nil, errors.New("msync: the Talos credential file is not a talosconfig")
	}
	c, err := client.New(ctx, observe.ClientOptions(tc, "", learned)...)
	if err != nil {
		return nil, errors.New("msync: no Talos client can be made from the credential file")
	}
	return c, nil
}

var quiet sync.Once

// Quiet silences, for the whole process, the loggers the libraries of the
// sync write to on their own: the standard logger (go-retry's "retrying
// error: ..." quotes an error that may quote an object), klog (client-go's
// request lines name objects by their path) and controller-runtime's. The
// agent logs through its own slog logger only.
func Quiet() { quiet.Do(silence) }

func silence() {
	log.SetOutput(io.Discard)
	klog.SetLogger(logr.Discard())
	ctrllog.SetLogger(logr.Discard())
}
