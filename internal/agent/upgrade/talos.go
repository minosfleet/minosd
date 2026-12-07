package upgrade

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"

	"github.com/cosi-project/runtime/pkg/safe"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/siderolabs/talos/pkg/machinery/api/common"
	machineapi "github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/client"
	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	"github.com/siderolabs/talos/pkg/machinery/config/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/types/v1alpha1"
	"github.com/siderolabs/talos/pkg/machinery/constants"
	"github.com/siderolabs/talos/pkg/machinery/resources/runtime"
	"golang.org/x/mod/semver"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/minosfleet/minosd/internal/agent/observe"
)

// bootIDFile is the one file the engine reads through MachineService/Read,
// as talosctl reads it to tell a reboot.
const bootIDFile = "/proc/sys/kernel/random/boot_id"

// maxBootID bounds what is read of it: a UUID and a newline.
const maxBootID = 64

// systemContainerd is the containerd Talos runs its installer from: the
// system namespace through the CRI, talosctl's default.
func systemContainerd() *common.ContainerdInstance {
	return &common.ContainerdInstance{Driver: common.ContainerDriver_CRI, Namespace: common.ContainerdNamespace_NS_SYSTEM}
}

// talos reads through observe's reader and its own client, and changes a
// machine through the client: Pull, Install and Reboot, and nothing else.
type talos struct {
	observe.TalosReader
	c *client.Client
}

// OpenTalos opens the reader and the client of one step from the
// talosconfig at path. The file is never written.
func OpenTalos(ctx context.Context, path, contextName string) (Talos, error) {
	r, err := observe.OpenTalos(ctx, path, contextName)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		_ = r.Close()
		return nil, errors.New("upgrade: the Talos credential cannot be read")
	}
	cfg, err := clientconfig.FromBytes(raw)
	if err != nil {
		_ = r.Close()
		return nil, errors.New("upgrade: the Talos credential file is not a talosconfig")
	}
	opts := []client.OptionFunc{client.WithConfig(cfg)}
	if contextName != "" {
		opts = append(opts, client.WithContextName(contextName))
	}
	c, err := client.New(ctx, opts...)
	if err != nil {
		_ = r.Close()
		return nil, errors.New("upgrade: no Talos client can be made from the credential file")
	}
	return &talos{TalosReader: r, c: c}, nil
}

func (t *talos) Close() error {
	err := t.c.Close()
	if rerr := t.TalosReader.Close(); err == nil {
		err = rerr
	}
	return err
}

// EtcdMemberHealthy asks a control plane's etcd member for its own status
// and the cluster's alarms.
func (t *talos) EtcdMemberHealthy(ctx context.Context, node string) (bool, error) {
	ctx = client.WithNode(ctx, node)
	st, err := t.c.EtcdStatus(ctx)
	if err != nil {
		return false, errors.New("upgrade: etcd's status cannot be read")
	}
	msgs := st.GetMessages()
	if len(msgs) != 1 {
		return false, nil
	}
	ms := msgs[0].GetMemberStatus()
	if ms == nil || len(ms.GetErrors()) > 0 || ms.GetLeader() == 0 || ms.GetIsLearner() {
		return false, nil
	}
	al, err := t.c.EtcdAlarmList(ctx)
	if err != nil {
		return false, errors.New("upgrade: etcd's alarms cannot be read")
	}
	for _, a := range al.GetMessages() {
		if len(a.GetMemberAlarms()) > 0 {
			return false, nil
		}
	}
	return true, nil
}

// Source reads the machine's schematic, as the image factory put it in the
// machine's image: the resource ImageFactorySchematic on Talos 1.14 and
// later, the extension "schematic" of ExtensionStatus before (the 1.14
// resource is made from the same extension); its platform from
// PlatformMetadata; and whether it booted with secure boot from
// SecurityState. A machine with no schematic has its ExtensionStatus list
// counted (NoSchematic): one with none at all was installed without
// extensions, from Talos's own installer. On 1.14 a list that cannot be
// read leaves NoSchematic unset, which the engine refuses.
func (t *talos) Source(ctx context.Context, node, tag string) (Source, error) {
	ctx = client.WithNode(ctx, node)
	var src Source
	if semver.Compare(semver.MajorMinor(tag), "v1.14") >= 0 {
		s, err := safe.StateGetByID[*runtime.ImageFactorySchematic](ctx, t.c.COSI, runtime.ImageFactorySchematicID)
		switch {
		case state.IsNotFoundError(err) || status.Code(err) == codes.NotFound:
			// A machine whose image the factory did not make: no
			// schematic; its extensions decide.
			if list, err := safe.StateListAll[*runtime.ExtensionStatus](ctx, t.c.COSI); err == nil {
				src.NoSchematic, src.Extensions = true, list.Len()
			}
		case err != nil:
			return Source{}, errors.New("upgrade: the machine's schematic cannot be read")
		default:
			src.Schematic, src.Factory = s.TypedSpec().SchematicID, s.TypedSpec().APIURL
		}
	} else {
		list, err := safe.StateListAll[*runtime.ExtensionStatus](ctx, t.c.COSI)
		if err != nil {
			return Source{}, errors.New("upgrade: the machine's extensions cannot be read")
		}
		found := false
		for ext := range list.All() {
			md := ext.TypedSpec().Metadata
			if md.Name != constants.ImageFactorySchematicExtensionName {
				continue
			}
			src.Schematic, src.Factory, found = md.Version, factoryOfAuthor(md.Author), true
			break
		}
		if !found {
			src.NoSchematic, src.Extensions = true, list.Len()
		}
	}
	pm, err := safe.StateGetByID[*runtime.PlatformMetadata](ctx, t.c.COSI, runtime.PlatformMetadataID)
	if err != nil {
		return Source{}, errors.New("upgrade: the machine's platform cannot be read")
	}
	src.Platform = pm.TypedSpec().Platform
	ss, err := safe.StateGetByID[*runtime.SecurityState](ctx, t.c.COSI, runtime.SecurityStateID)
	if err != nil {
		return Source{}, errors.New("upgrade: the machine's security state cannot be read")
	}
	src.SecureBoot = ss.TypedSpec().SecureBoot
	if src.NoSchematic {
		// The machine's own architecture, never the agent's: a machine
		// with neither a schematic nor an extension is taken as stock only
		// on amd64. A version that cannot be read leaves it "".
		if v, err := t.Version(ctx, node); err == nil {
			src.Arch = v.Arch
		}
	}
	return src, nil
}

// KubeletImage is the image of the machine's kubelet: from KubeletStatus,
// which Talos 1.14 has; on a machine without it (1.13), the image the
// machine's configuration names for its kubelet, when it names one (talosctl
// gen config always does). The configuration is read, the one field taken,
// and nothing else of it kept.
func (t *talos) KubeletImage(ctx context.Context, node string) (string, error) {
	if image, err := t.TalosReader.KubeletImage(ctx, node); err == nil && image != "" {
		return image, nil
	}
	raw, err := t.MachineConfig(ctx, node)
	if err != nil || len(raw) > observe.MaxConfigBytes {
		return "", errors.New("upgrade: the kubelet's image cannot be read")
	}
	if image := configuredKubelet(raw); image != "" {
		return image, nil
	}
	return "", errors.New("upgrade: the machine's configuration names no kubelet image")
}

// configuredKubelet is the kubelet image a machine configuration names
// itself, "" for none or for a configuration that does not load; never
// Talos's default for it, which is the machinery's, not the machine's.
func configuredKubelet(raw []byte) (image string) {
	defer func() {
		if recover() != nil {
			image = ""
		}
	}()
	c, err := configloader.NewFromBytes(raw, configloader.WithNoValidation())
	if err != nil {
		return ""
	}
	for _, d := range c.Documents() {
		if v, ok := d.(*v1alpha1.Config); ok && v.MachineConfig != nil && v.MachineConfig.MachineKubelet != nil {
			return v.MachineConfig.MachineKubelet.KubeletImage
		}
	}
	return ""
}

// APIServerPort is the port the machine's configuration gives its API
// server: KubeAPIServerConfig's apiPort on Talos 1.14, or
// cluster.controlPlane.localAPIServerPort of the earlier contract, read
// through the machinery as Talos itself reads it, with Talos's default
// (6443) when the configuration gives none. The configuration is read, the
// one number taken, and nothing else of it kept.
func (t *talos) APIServerPort(ctx context.Context, node string) (int, error) {
	raw, err := t.MachineConfig(ctx, node)
	if err != nil || len(raw) > observe.MaxConfigBytes {
		return 0, errors.New("upgrade: the machine's configuration cannot be read")
	}
	if port := configuredAPIPort(raw); port > 0 {
		return port, nil
	}
	return 0, errors.New("upgrade: the machine's configuration gives its API server no port")
}

// configuredAPIPort is the API server's port of a machine configuration,
// as Talos reads it: 6443 when the configuration names none, whatever the
// machine's role (a worker's configuration gives 6443 too; the gates read
// it only for a control plane). 0 for a configuration that does not load,
// that holds neither a v1alpha1 configuration nor a KubeAPIServerConfig,
// or whose port is out of range.
func configuredAPIPort(raw []byte) (port int) {
	defer func() {
		if recover() != nil {
			port = 0
		}
	}()
	c, err := configloader.NewFromBytes(raw, configloader.WithNoValidation())
	if err != nil {
		return 0
	}
	// As Talos's container answers K8sAPIServerConfig (an unvalidated
	// container answers none of its accessors): the document of its own
	// first, else the one of the v1alpha1 configuration.
	var a, legacy config.K8sAPIServerConfig
	for _, d := range c.Documents() {
		switch v := d.(type) {
		case *v1alpha1.Config:
			legacy = v.K8sAPIServerConfig()
		case config.K8sAPIServerConfig:
			if a == nil {
				a = v
			}
		}
	}
	if a == nil {
		a = legacy
	}
	if a == nil {
		return 0
	}
	if p := a.APIPort(); p >= 1 && p <= 65535 {
		return p
	}
	return 0
}

// factoryOfAuthor is the factory's address in the author of the schematic
// extension, "<flavor> (<address>)", as Talos 1.14 parses it into
// ImageFactorySchematic; "" when it names none.
func factoryOfAuthor(author string) string {
	i := strings.LastIndex(author, " (")
	if i < 0 || !strings.HasSuffix(author, ")") {
		return ""
	}
	return author[i+2 : len(author)-1]
}

// BootID reads the machine's boot ID from the one file bootIDFile.
func (t *talos) BootID(ctx context.Context, node string) (string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := t.c.MachineClient.Read(client.WithNode(ctx, node), &machineapi.ReadRequest{Path: bootIDFile})
	if err != nil {
		return "", errors.New("upgrade: the boot ID cannot be read")
	}
	msg, err := stream.Recv()
	if err != nil || msg.GetMetadata().GetError() != "" {
		return "", errors.New("upgrade: the boot ID cannot be read")
	}
	b := msg.GetBytes()
	if len(b) > maxBootID {
		return "", errors.New("upgrade: the boot ID is longer than its bound")
	}
	return strings.TrimSpace(string(b)), nil
}

// Pull has Talos pull ref into its system containerd, or with cri into the
// CRI's (where the static pods of a control plane find their images, as
// talosctl upgrade-k8s pulls them), and waits for the pull's end: the
// image's name. Nothing Talos says is kept.
func (t *talos) Pull(ctx context.Context, node, ref string, cri bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	into := systemContainerd()
	if cri {
		into = &common.ContainerdInstance{Driver: common.ContainerDriver_CRI, Namespace: common.ContainerdNamespace_NS_CRI}
	}
	stream, err := t.c.ImageClient.Pull(client.WithNode(ctx, node), &machineapi.ImageServicePullRequest{Containerd: into, ImageRef: ref})
	if err != nil {
		return errors.New("upgrade: the pull was refused")
	}
	named := false
	for {
		msg, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return errors.New("upgrade: the pull failed")
		}
		if msg.GetName() != "" {
			named = true
		}
	}
	if !named {
		return errors.New("upgrade: the pull ended without the image")
	}
	return nil
}

// Install has Talos run the installer ref, pulled already, onto the
// machine's other boot slot without a reboot (LifecycleService.Upgrade).
// The stream ends with the installer's exit code: 0 is installed, any
// other ErrInstall; a stream that ends without one, ErrInstallLost.
func (t *talos) Install(ctx context.Context, node, ref string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := t.c.LifecycleClient.Upgrade(client.WithNode(ctx, node), &machineapi.LifecycleServiceUpgradeRequest{
		Containerd: systemContainerd(), Source: &machineapi.InstallArtifactsSource{ImageName: ref},
	})
	if err != nil {
		return ErrInstallLost
	}
	for {
		msg, err := stream.Recv()
		if err != nil {
			return ErrInstallLost
		}
		if code, ok := msg.GetProgress().GetResponse().(*machineapi.LifecycleServiceInstallProgress_ExitCode); ok {
			if code.ExitCode != 0 {
				return ErrInstall
			}
			return nil
		}
	}
}

// Reboot asks the machine to reboot, in Talos's default mode. The four
// statuses Talos gives for Reboot before it acts are a refusal: machined's
// FailedPrecondition (a mode without reboots), authorization's
// PermissionDenied, apid's InvalidArgument and PermissionDenied before it
// forwards, Unimplemented. Every other error (the connection cut, a
// deadline, Unavailable, Unknown, Internal, a stream reset read as
// ResourceExhausted) may follow a call Talos took.
func (t *talos) Reboot(ctx context.Context, node string) error {
	err := t.c.Reboot(client.WithNode(ctx, node))
	if err == nil {
		return nil
	}
	if rebootRefusal(status.Code(err)) {
		return ErrRebootRefused
	}
	return ErrRebootLost
}

// rebootRefusal says whether a gRPC status of a Reboot call says that
// Talos answered without taking the call.
func rebootRefusal(c codes.Code) bool {
	switch c {
	case codes.InvalidArgument, codes.FailedPrecondition, codes.PermissionDenied, codes.Unimplemented:
		return true
	}
	return false
}
