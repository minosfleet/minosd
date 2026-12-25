package attach

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"runtime/debug"

	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	machineapi "github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/client"
	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	"github.com/siderolabs/talos/pkg/machinery/config/container"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/resources/config"
	"github.com/siderolabs/talos/pkg/machinery/resources/k8s"
	"github.com/siderolabs/talos/pkg/machinery/resources/kubeaccess"
	"github.com/siderolabs/talos/pkg/machinery/resources/runtime"
	"go.yaml.in/yaml/v3"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// talosAPI is what NativeRunner asks of the Talos API of one machine.
// Tests give a model of it; openTalos gives the real one.
type talosAPI interface {
	version(ctx context.Context, node string) (string, error)
	nodename(ctx context.Context, node string) (string, error)
	access(ctx context.Context, node string) (kubeaccess.ConfigSpec, error)
	// machineConfig is the machine's active configuration, secrets and all.
	machineConfig(ctx context.Context, node string) ([]byte, error)
	// storedConfig is the configuration the machine keeps; found is false
	// when Talos shows none, as after a boot until an apply that keeps: that
	// says nothing of what the machine keeps.
	storedConfig(ctx context.Context, node string) (raw []byte, found bool, err error)
	// activeVersion is the version of the active configuration's resource:
	// bootVersion after a boot; every apply raises it, a try's and its end
	// included.
	activeVersion(ctx context.Context, node string) (uint64, error)
	// applyNoReboot sends a whole configuration, to be applied without a
	// reboot. The error carries nothing Talos said: its message can quote
	// the configuration.
	applyNoReboot(ctx context.Context, node string, cfg []byte) error
	close() error
}

// run does what the command says, and prints what talosctl prints for it in
// the form this package reads: one JSON value per machine, with the machine
// that answered.
func (t *talosctlCmd) run(ctx context.Context, api talosAPI, stdin []byte) ([]byte, error) {
	if t.verb == "patch" {
		return nil, t.patch(ctx, api, stdin)
	}
	var vs []any
	for _, n := range t.nodes {
		var spec any
		md := map[string]any{}
		switch t.kind {
		case "version":
			v, err := api.version(ctx, n)
			if err != nil {
				return nil, talosRefused(n, err)
			}
			spec, md["type"], md["id"] = map[string]any{"version": v}, string(runtime.VersionType), "version"
		case "nodename":
			v, err := api.nodename(ctx, n)
			if err != nil {
				return nil, talosRefused(n, err)
			}
			spec, md["type"], md["id"] = map[string]any{"nodename": v}, string(k8s.NodenameType), string(k8s.NodenameID)
		case "kubernetesaccessconfig":
			s, err := api.access(ctx, n)
			if err != nil {
				return nil, talosRefused(n, err)
			}
			spec = map[string]any{"enabled": s.Enabled, "allowedAPIRoles": s.AllowedAPIRoles, "allowedKubernetesNamespaces": s.AllowedKubernetesNamespaces}
			md["type"], md["id"] = string(kubeaccess.ConfigType), string(kubeaccess.ConfigID)
		case "machineconfig":
			raw, err := api.machineConfig(ctx, n)
			if err != nil {
				// What Talos said is not passed on: it may quote the
				// configuration.
				return nil, fmt.Errorf("the machine configuration of %s could not be read", n)
			}
			spec, md["type"], md["id"] = string(raw), string(config.MachineConfigType), string(config.ActiveID)
			wipe(raw)
		default:
			return nil, errUnknownCommand
		}
		vs = append(vs, map[string]any{"node": n, "metadata": md, "spec": spec})
	}
	return joinJSON(vs)
}

// talosRefused says that a machine did not answer a read; Talos's own
// message is not repeated.
func talosRefused(node string, err error) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return fmt.Errorf("%s did not answer in time", node)
	}
	return fmt.Errorf("%s refused the read or could not be asked", node)
}

// patch does what "talosctl patch machineconfig --patch @FILE ...
// --mode=no-reboot" does on one machine: it reads the active configuration,
// patches it on this machine with Talos's own patcher, and sends the whole
// result back to be applied without a reboot. Before it sends anything it
// checks that the result differs from what the machine runs only in Talos
// API access from Kubernetes, the one thing attach and detach change: the
// patcher of this minosctl's Talos library re-encodes the whole
// configuration, and nothing else of it may change by that.
//
// found, when given, is the feature the patches were decided on, maybe
// minutes ago: the configuration read here must still hold it. Talos has no
// conditional apply, so only a change between this read and the send, with
// nothing but the patching between them, can still go unseen.
func (t *talosctlCmd) patch(ctx context.Context, api talosAPI, found []byte) error {
	node := t.nodes[0]
	var patches []configpatcher.Patch
	for _, f := range t.patches {
		b, err := os.ReadFile(f)
		if err != nil {
			return errors.New("a patch cannot be read")
		}
		p, err := configpatcher.LoadPatch(b)
		if err != nil {
			return errors.New("a patch cannot be read by the Talos library")
		}
		patches = append(patches, p)
	}
	raw, err := api.machineConfig(ctx, node)
	if err != nil {
		return fmt.Errorf("the machine configuration of %s could not be read", node)
	}
	defer wipe(raw)
	if found != nil {
		if err := stillAsFound(node, raw, found); err != nil {
			return err
		}
	}
	if err := keepsWhatItRuns(ctx, api, node, raw); err != nil {
		return err
	}
	out, err := patchQuiet(raw, patches)
	if err != nil {
		return err
	}
	defer wipe(out)
	if err := onlyTheFeatureChanged(raw, out); err != nil {
		return fmt.Errorf("%s: %w. Nothing was sent to the machine", node, err)
	}
	if err := api.applyNoReboot(ctx, node, out); err != nil {
		return fmt.Errorf("%s did not take the configuration (Talos's answer is not shown: it can quote the configuration)", node)
	}
	return nil
}

// bootVersion is the version of a machine's active configuration after a
// boot, before any apply (seen on Talos 1.13 and 1.14; the agent goes by the
// same, internal/agent/apply).
const bootVersion = 1

// NotKeptError is the refusal of a machine that runs, or may run, another
// configuration than it keeps. Its way out is never the patch by hand, which
// would do what is refused here.
type NotKeptError struct{ Node, Why string }

func (e *NotKeptError) Error() string {
	return e.Node + " " + e.Why + ". Nothing was sent to the machine: a configuration written now would keep for good what is only tried, or lose what waits for a reboot"
}

const (
	whyDiffers = "runs another configuration than it keeps: a change is being tried on it, which Talos takes back by itself within half an hour at the most when an apply or an upgrade of minosd made it, or one waits for its reboot. Run this again after that; if it is still so, reboot the machine first"
	whyUnknown = "does not say whether it keeps the configuration it runs: something was applied to it since its boot, and nothing kept. Reboot it and run this again. Or, half an hour after the last apply or upgrade of minosd and with no try of your own on it, keep what it runs: apply that configuration with talosctl in the no-reboot mode"
	whyUnread  = "did not say which configuration it keeps. Run this again"
)

// keepsWhatItRuns refuses a machine not known to keep the configuration it
// runs. Talos ends a try with any configuration applied for good: what the
// machine runs, the change on trial included, is then what it keeps,
// whatever became of its health, and nobody takes it back. A detach that has
// just deleted the agent would do that to the agent's own try.
//
// After a boot Talos shows no kept configuration until an apply that keeps,
// and a try does not make one: the machine keeps what it runs then only if
// nothing at all was applied since the boot.
func keepsWhatItRuns(ctx context.Context, api talosAPI, node string, runs []byte) error {
	stored, found, err := api.storedConfig(ctx, node)
	if err != nil {
		return &NotKeptError{node, whyUnread}
	}
	if !found {
		v, err := api.activeVersion(ctx, node)
		switch {
		case err != nil:
			return &NotKeptError{node, whyUnread}
		case v != bootVersion:
			return &NotKeptError{node, whyUnknown}
		}
		return nil
	}
	defer wipe(stored)
	same, err := sameConfig(stored, runs)
	if err != nil {
		return fmt.Errorf("the configuration %s keeps cannot be compared with the one it runs. Nothing was sent to the machine", node)
	}
	if !same {
		return &NotKeptError{node, whyDiffers}
	}
	return nil
}

// sameConfig compares two configurations by their documents, comments and
// order aside.
func sameConfig(one, other []byte) (same bool, err error) {
	defer func() {
		if recover() != nil {
			same, err = false, errors.New("the Talos library could not read a configuration")
		}
	}()
	if err := onlyTheFeatureChanged(one, other); err != nil {
		if errors.Is(err, errBeyondTheFeature) {
			return false, nil
		}
		return false, err
	}
	a, err := featureOf(one)
	if err != nil {
		return false, err
	}
	b, err := featureOf(other)
	if err != nil {
		return false, err
	}
	return a.equal(b), nil
}

// patchQuiet applies patches to a configuration; nothing the machinery says
// is kept, as it can quote the configuration.
func patchQuiet(raw []byte, patches []configpatcher.Patch) (out []byte, err error) {
	defer func() {
		if recover() != nil {
			out, err = nil, errors.New("the Talos library could not patch the configuration")
		}
	}()
	o, err := configpatcher.Apply(configpatcher.WithBytes(raw), patches)
	if err != nil {
		return nil, errors.New("the Talos library could not patch the configuration")
	}
	out, err = o.Bytes()
	if err != nil {
		return nil, errors.New("the Talos library could not write the patched configuration")
	}
	return out, nil
}

// errBeyondTheFeature is the refusal of a patched configuration that differs
// from the machine's in more than the feature.
var errBeyondTheFeature = errors.New("the Talos library of this minosctl would change more of the configuration than Talos API access from Kubernetes (it may not know every field of this machine's Talos)")

// onlyTheFeatureChanged compares two configurations, each read by the Talos
// library and written again without comments, with the feature taken out
// of both: the field machine.features.kubernetesTalosAPIAccess and the
// document KubeTalosAPIAccessConfig. What remains must be equal.
func onlyTheFeatureChanged(before, after []byte) (err error) {
	defer func() {
		if recover() != nil {
			err = errBeyondTheFeature
		}
	}()
	b, err := withoutFeature(before)
	if err != nil {
		return errors.New("the Talos library of this minosctl cannot read the machine's configuration")
	}
	a, err := withoutFeature(after)
	if err != nil || !reflect.DeepEqual(a, b) {
		return errBeyondTheFeature
	}
	return nil
}

// withoutFeature is a configuration as a map of its documents by kind and
// name, without the feature.
func withoutFeature(raw []byte) (map[string]any, error) {
	p, err := configloader.NewFromBytes(raw, configloader.WithNoValidation())
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	for _, d := range p.Documents() {
		kind := d.Kind()
		if kind == "" || d.APIVersion() == "" {
			kind = "v1alpha1"
		}
		if kind == "KubeTalosAPIAccessConfig" {
			continue
		}
		name := ""
		if nd, ok := d.(interface{ Name() string }); ok {
			name = nd.Name()
		}
		c, err := container.New(d)
		if err != nil {
			return nil, err
		}
		enc, err := c.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
		if err != nil {
			return nil, err
		}
		var m map[string]any
		if err := yaml.Unmarshal(enc, &m); err != nil {
			return nil, err
		}
		wipe(enc)
		if kind == "v1alpha1" {
			if machine, ok := m["machine"].(map[string]any); ok {
				if f, ok := machine["features"].(map[string]any); ok {
					delete(f, "kubernetesTalosAPIAccess")
				}
			}
		}
		key := kind + "\x00" + name
		if _, twice := out[key]; twice {
			return nil, errors.New("two documents of one kind and name")
		}
		out[key] = pruneEmpty(m)
	}
	return out, nil
}

// pruneEmpty drops empty maps, so that a field emptied by the feature's removal
// and an absent one are the same.
func pruneEmpty(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	for k, x := range m {
		x = pruneEmpty(x)
		if xm, ok := x.(map[string]any); ok && len(xm) == 0 {
			delete(m, k)
			continue
		}
		m[k] = x
	}
	return m
}

// talosLibraryVersion is the version of the Talos client library built into
// this minosctl: what reads and patches the configurations.
func talosLibraryVersion() (string, error) {
	bi, ok := debug.ReadBuildInfo()
	if ok {
		for _, d := range bi.Deps {
			if d.Path == "github.com/siderolabs/talos/pkg/machinery" {
				if d.Replace != nil {
					return d.Replace.Version, nil
				}
				return d.Version, nil
			}
		}
	}
	return "", errors.New("this minosctl cannot tell the version of its Talos library")
}

// ---- the real API ----

type liveTalos struct{ c *client.Client }

// openTalos opens the Talos API with one context of a talosconfig file. Only
// that file is read, never TALOSCONFIG or ~/.talos/config, and the context
// must be in it.
func openTalos(ctx context.Context, talosconfig, context string) (talosAPI, error) {
	raw, err := os.ReadFile(talosconfig)
	if err != nil {
		return nil, fmt.Errorf("the talosconfig %s cannot be read", talosconfig)
	}
	cfg, err := clientconfig.FromBytes(raw)
	clear(raw)
	if err != nil {
		return nil, fmt.Errorf("%s is not a talosconfig", talosconfig)
	}
	if _, ok := cfg.Contexts[context]; !ok || context == "" {
		return nil, fmt.Errorf("the talosconfig %s has no context %s", talosconfig, show(context))
	}
	c, err := client.New(ctx, client.WithConfig(cfg), client.WithContextName(context))
	if err != nil {
		return nil, fmt.Errorf("no Talos client can be made from the context %s of %s", show(context), talosconfig)
	}
	return &liveTalos{c: c}, nil
}

func (l *liveTalos) close() error { return l.c.Close() }

func (l *liveTalos) version(ctx context.Context, node string) (string, error) {
	r, err := safe.StateGetByID[*runtime.Version](client.WithNode(ctx, node), l.c.COSI, "version")
	if err != nil {
		return "", err
	}
	return r.TypedSpec().Version, nil
}

func (l *liveTalos) nodename(ctx context.Context, node string) (string, error) {
	r, err := safe.StateGetByID[*k8s.Nodename](client.WithNode(ctx, node), l.c.COSI, k8s.NodenameID)
	if err != nil {
		return "", err
	}
	return r.TypedSpec().Nodename, nil
}

func (l *liveTalos) access(ctx context.Context, node string) (kubeaccess.ConfigSpec, error) {
	r, err := safe.StateGetByID[*kubeaccess.Config](client.WithNode(ctx, node), l.c.COSI, kubeaccess.ConfigID)
	if err != nil {
		return kubeaccess.ConfigSpec{}, err
	}
	return *r.TypedSpec(), nil
}

func (l *liveTalos) machineConfig(ctx context.Context, node string) ([]byte, error) {
	mc, err := safe.StateGetByID[*config.MachineConfig](client.WithNode(ctx, node), l.c.COSI, config.ActiveID)
	if err != nil {
		return nil, err
	}
	raw, err := mc.Provider().Bytes()
	if err != nil {
		return nil, errors.New("the machine configuration has no bytes")
	}
	return raw, nil
}

func (l *liveTalos) storedConfig(ctx context.Context, node string) ([]byte, bool, error) {
	mc, err := safe.StateGetByID[*config.MachineConfig](client.WithNode(ctx, node), l.c.COSI, config.PersistentID)
	if err != nil {
		if state.IsNotFoundError(err) || status.Code(err) == codes.NotFound {
			return nil, false, nil
		}
		return nil, false, err
	}
	raw, err := mc.Provider().Bytes()
	if err != nil {
		return nil, false, errors.New("the stored machine configuration has no bytes")
	}
	return raw, true, nil
}

func (l *liveTalos) activeVersion(ctx context.Context, node string) (uint64, error) {
	mc, err := safe.StateGetByID[*config.MachineConfig](client.WithNode(ctx, node), l.c.COSI, config.ActiveID)
	if err != nil {
		return 0, err
	}
	return mc.Metadata().Version().Value(), nil
}

func (l *liveTalos) applyNoReboot(ctx context.Context, node string, cfg []byte) error {
	_, err := l.c.ApplyConfiguration(client.WithNode(ctx, node), noRebootRequest(cfg))
	if err != nil {
		return errors.New("apply refused")
	}
	return nil
}

// TalosLibraryVersion is the version of the Talos client library built into
// this program.
func TalosLibraryVersion() (string, error) { return talosLibraryVersion() }

// noRebootRequest is the one request of minosctl that changes a machine: the
// whole configuration, applied without a reboot, not staged, not tried, not
// a dry run.
func noRebootRequest(cfg []byte) *machineapi.ApplyConfigurationRequest {
	return &machineapi.ApplyConfigurationRequest{Data: cfg, Mode: machineapi.ApplyConfigurationRequest_NO_REBOOT}
}
