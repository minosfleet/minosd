// Package talos is the agent's form in a container that Talos itself runs
// on a control plane (Talos 1.15 and later): no pod, no service account,
// nothing of the agent in the cluster's Kubernetes API.
//
// What it gives, and where each comes from:
//
//   - the machine it runs on is read through the agent's own access
//     (package talosaccess: a key minted over machined's socket, in memory),
//     on the machine's own apid, never a file;
//   - the cluster's CA certificates, as the digests a pod of the same
//     cluster would send: those the machine configuration says the API
//     servers accept (clusterca.OfMachine);
//   - the name of its process: the machine's node name, as Talos holds it
//     and as talosaccess signs it, and a random part;
//   - its identity for the hub, and a renewal of its pinned key while one
//     waits: files in its own directory, the volume its document mounts,
//     kept by the link client's FileStore (dir.go lists them);
//   - its digest key: derived from the cluster's secret, the same on every
//     control plane of the cluster, written nowhere (key.go);
//   - a proxy to the hub: from the container's own environment only
//     (proxy.go);
//   - its memory kept from core files and from /proc as far as Linux allows
//     (Harden), before any key exists.
//
// Not built here yet: the reads of the machines and of Kubernetes for a
// pass, and an enrolment without a join token. The command refuses to run
// this form until they are.
package talos

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/siderolabs/talos/pkg/machinery/client"
	"github.com/siderolabs/talos/pkg/machinery/config/config"
	configres "github.com/siderolabs/talos/pkg/machinery/resources/config"
	"github.com/siderolabs/talos/pkg/machinery/resources/k8s"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/link/clusterca"
)

// Machine is the agent's access to Talos: it runs fn with a client of the
// machine's own apid (talosaccess.Access).
type Machine interface {
	Talos(ctx context.Context, fn func(context.Context, *client.Client) error) error
}

// readTimeout bounds a read of the machine made where the caller gives no
// context.
const readTimeout = 20 * time.Second

// The classes of failure of a read of the machine. None carries Talos's
// text, which can quote the configuration.
var (
	ErrRead = errors.New("talos form: the machine's configuration cannot be read through Talos")
	// ErrConfigTooLarge and ErrConfigUnreadable: the configuration was
	// read, and the agent's common reader (observe.ReadConfig) gives
	// nothing of it: it is larger than any reader of the agent takes, or it
	// cannot be split into the owner's part and the agent's documents.
	ErrConfigTooLarge   = errors.New("talos form: the machine's configuration is larger than the agent reads")
	ErrConfigUnreadable = errors.New("talos form: the machine's configuration is not Talos documents the agent reads")
	ErrNodeName         = errors.New("talos form: the machine's node name cannot be read or is not a valid name")
	ErrNoCA             = errors.New("talos form: the machine configuration lists no CA certificate of the API servers")
	ErrNoIdentity       = errors.New("talos form: the machine configuration holds no cluster id and secret, so no digest key can be derived")
	ErrWeakSecret       = errors.New("talos form: the cluster's secret is too short to derive a digest key from")
	errNoRandom         = errors.New("talos form: no random bytes from the system")
	errNoClusterID      = errors.New("talos form: the hub's id of the cluster is required")
)

// Form is the container. It holds no key; New makes one.
type Form struct {
	machine Machine
	// cluster is the hub's id of the cluster (--cluster-id).
	cluster string
	// dir is the agent's own directory (--state-dir).
	dir string
}

// New returns the form on the machine's access, for the cluster the hub
// names cluster, with its directory at dir. It reads nothing yet.
func New(m Machine, cluster, dir string) (*Form, error) {
	if m == nil {
		return nil, errors.New("talos form: no access to the machine")
	}
	if cluster == "" {
		return nil, errNoClusterID
	}
	return &Form{machine: m, cluster: cluster, dir: dir}, nil
}

// readConfig reads the owner's part of the machine's own configuration:
// the agent holds os:admin, and only that reads it. It goes through the
// agent's common reader (observe.ReadConfig), as every reader of a
// machine's configuration in the agent does: the text bounded, then split,
// so that the agent's own documents never feed what is derived here. The
// caller takes what it needs and keeps nothing else.
func (f *Form) readConfig(ctx context.Context) (config.Config, error) {
	var cfg config.Config
	err := f.machine.Talos(ctx, func(ctx context.Context, c *client.Client) error {
		mc, err := safe.StateGetByID[*configres.MachineConfig](ctx, c.COSI, configres.ActiveID)
		if err != nil {
			return ErrRead
		}
		m, err := observe.ReadConfig(mc.Provider())
		if errors.Is(err, observe.ErrConfigTooLarge) {
			return ErrConfigTooLarge
		}
		if err != nil {
			return ErrConfigUnreadable
		}
		owner, err := m.Owner()
		if err != nil || owner == nil {
			return ErrConfigUnreadable
		}
		cfg = owner
		return nil
	})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		// Only the form's own words go on: an error of Talos or of the
		// access is a class, never its text.
		switch {
		case errors.Is(err, ErrConfigTooLarge):
			return nil, ErrConfigTooLarge
		case errors.Is(err, ErrConfigUnreadable):
			return nil, ErrConfigUnreadable
		}
		return nil, ErrRead
	}
	return cfg, nil
}

// NodeName is the machine's node name as Talos holds it: the name the
// agent's Kubernetes certificate is signed for (talosaccess).
func (f *Form) NodeName(ctx context.Context) (string, error) {
	var name string
	err := f.machine.Talos(ctx, func(ctx context.Context, c *client.Client) error {
		nn, err := safe.StateGetByID[*k8s.Nodename](ctx, c.COSI, k8s.NodenameID)
		if err != nil {
			return ErrNodeName
		}
		name = nn.TypedSpec().Nodename
		return nil
	})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}
		return "", ErrNodeName
	}
	if name == "" || len(validation.IsDNS1123Subdomain(name)) != 0 {
		return "", ErrNodeName
	}
	return name, nil
}

// random is the system's, as Self reads it; a test replaces it.
var random = rand.Read

// Self is the machine's node name and a random part: no two processes of
// the agent the same, also two on one machine.
func (f *Form) Self() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), readTimeout)
	defer cancel()
	name, err := f.NodeName(ctx)
	if err != nil {
		return "", err
	}
	var b [8]byte
	if _, err := random(b[:]); err != nil {
		return "", errNoRandom
	}
	return name + "_" + hex.EncodeToString(b[:]), nil
}

// ClusterCA is the digests of the CA certificates the machine
// configuration says the API servers accept, the same a pod of this
// cluster gives (clusterca.OfPod); none when they cannot be read.
func (f *Form) ClusterCA() []string {
	ctx, cancel := context.WithTimeout(context.Background(), readTimeout)
	defer cancel()
	cfg, err := f.readConfig(ctx)
	if err != nil {
		return nil
	}
	ds, err := caOf(cfg)
	if err != nil {
		return nil
	}
	return ds
}

// caOf is the digests of the API servers' accepted CA certificates of a
// machine configuration.
func caOf(cfg config.Config) ([]string, error) {
	cas := cfg.K8sAPIServerCAConfig()
	if cas == nil {
		return nil, ErrNoCA
	}
	var pems [][]byte
	for _, c := range cas.AcceptedCAs() {
		if c != nil && len(c.Crt) != 0 {
			pems = append(pems, c.Crt)
		}
	}
	if len(pems) == 0 {
		return nil, ErrNoCA
	}
	ds := clusterca.OfMachine(pems...)
	if ds == nil {
		return nil, ErrNoCA
	}
	return ds, nil
}
