package msync

import (
	"context"
	"errors"
	"io"
	"log"
	"log/slog"
	"os"
	"sync"
	"time"

	fluxobj "github.com/fluxcd/cli-utils/pkg/object"
	"github.com/go-logr/logr"
	"github.com/siderolabs/go-kubernetes/kubernetes/manifests"
	"github.com/siderolabs/go-kubernetes/kubernetes/ssa"
	"github.com/siderolabs/go-kubernetes/kubernetes/upgrade"
	"github.com/siderolabs/talos/pkg/machinery/client"
	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"
)

// Config is what New needs.
type Config struct {
	// TalosConfig is the path of the Talos credential the cluster mounts
	// into the agent's pod.
	TalosConfig string
	// Kube is the agent's in-cluster configuration of the Kubernetes API.
	Kube *rest.Config
	Log  *slog.Logger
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
	if cfg.TalosConfig == "" || cfg.Kube == nil || cfg.Log == nil {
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
	s := &Syncer{log: cfg.Log}
	s.read = func(ctx context.Context, node string) ([]*unstructured.Unstructured, error) {
		c, err := openTalos(ctx, cfg.TalosConfig)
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
	s.manager = func(ctx context.Context) (Manager, error) {
		return ssa.NewManager(ctx, kube, FieldManager, InventoryNamespace, InventoryName)
	}
	s.checks = func(ctx context.Context, path *upgrade.Path, cps, workers []string) error {
		c, err := openTalos(ctx, cfg.TalosConfig)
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

// openTalos is a Talos client of the mounted credential; its errors say
// nothing of the file.
func openTalos(ctx context.Context, path string) (*client.Client, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("msync: the Talos credential cannot be read")
	}
	tc, err := clientconfig.FromBytes(raw)
	if err != nil {
		return nil, errors.New("msync: the Talos credential file is not a talosconfig")
	}
	c, err := client.New(ctx, client.WithConfig(tc))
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
