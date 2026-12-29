package livelist

import (
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/types/v1alpha1"

	"github.com/minosfleet/minosd/internal/agent/allowlist/gen"
)

// registeredKinds are the kinds of document the pinned machinery registers.
// When the machinery adds one, this list goes red: whoever moves the pin
// reads the new kind and names it in the table, or leaves it to NotTried
// on purpose and adds it here. The kinds first known to 1.15 are left to
// NotTried: the manage mode takes no document of a line not supported.
var registeredKinds = []string{
	"BGPInstanceConfig", "BlackholeRouteConfig", "BondConfig", "BridgeConfig", "CPUPartitionConfig",
	"CPUScalingConfig", "CRIBaseRuntimeSpecConfig", "CRICustomizationConfig", "ContainerConfig",
	"ContentLibraryConfig", "DHCPv4Config", "DHCPv6Config", "DiscoveryIdentityConfig", "DiscoveryServiceConfig",
	"DiskSMARTConfig", "DummyLinkConfig", "EnvironmentConfig", "EtcFileConfig", "EtcdCAConfig",
	"EtcdMemberConfig", "EthernetConfig", "EventSinkConfig", "ExistingVolumeConfig", "ExtensionServiceConfig",
	"ExternalVolumeConfig", "FilesystemScrubConfig", "FilesystemTrimConfig", "HCloudVIPConfig",
	"HTTPProbeConfig", "HostnameConfig", "ImageCacheConfig", "ImageVerificationConfig",
	"InlineDataVolumeConfig", "KernelModuleConfig", "KmsgLogConfig", "KubeAPIServerCAConfig",
	"KubeAPIServerConfig", "KubeAdmissionControlConfig", "KubeAggregatorCAConfig", "KubeAuditPolicyConfig",
	"KubeAuthenticationConfig", "KubeAuthenticationWebhookConfig", "KubeAuthorizerConfig", "KubeClusterConfig",
	"KubeControllerManagerConfig", "KubeCoreDNSConfig", "KubeCredentialProviderConfig",
	"KubeEtcdEncryptionConfig", "KubeExternalManifestConfig", "KubeFlannelCNIConfig",
	"KubeInlineManifestConfig", "KubeNetworkConfig", "KubeNodeConfig", "KubePrismConfig", "KubeProxyConfig",
	"KubeSchedulerConfig", "KubeServiceAccountConfig", "KubeSpanConfig", "KubeSpanEndpointsConfig",
	"KubeStaticPodConfig", "KubeTalosAPIAccessConfig", "KubeletConfig", "LVMLogicalVolumeConfig",
	"LVMVolumeGroupConfig", "Layer2VIPConfig", "LinkAliasConfig", "LinkConfig", "MacVLANConfig",
	"NetworkDefaultActionConfig", "NetworkLinkIngressConfig", "NetworkRuleConfig", "OOMConfig",
	"PCIDriverRebindConfig", "RAIDArrayConfig", "RawVolumeConfig", "RegistryAuthConfig", "RegistryMirrorConfig",
	"RegistryTLSConfig", "ResolverConfig", "RoutingRuleConfig", "SeccompProfileConfig", "SecurityProfileConfig",
	"SideroLinkConfig", "StaticEndpointsConfig", "StaticHostConfig", "StoragePoolConfig", "SwapVolumeConfig",
	"SysctlConfig", "SysfsConfig", "TCPProbeConfig", "TimeSyncConfig", "TrustedRootsConfig", "UdevRulesConfig",
	"UnattendedInstallConfig", "UserVolumeConfig", "VLANConfig", "VRFConfig", "VXLANConfig", "VethConfig",
	"VirtualMachineConfig", "VirtualMachineProfileConfig", "VolumeConfig", "WatchdogTimerConfig",
	"WireguardConfig", "WorkloadResourceConfig", "ZswapConfig", "v1alpha1",
}

func machineryDir(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/siderolabs/talos/pkg/machinery").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func TestTheKindsAreThePinnedMachinerys(t *testing.T) {
	got, err := gen.Kinds(machineryDir(t))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, registeredKinds) {
		t.Errorf("the machinery registers %v\nthe test knows %v", got, registeredKinds)
	}
}

// docType is the Go type of a document of kind, as the machinery decodes
// it.
func docType(t *testing.T, kind string) reflect.Type {
	t.Helper()
	if kind == legacy {
		return reflect.TypeOf(v1alpha1.Config{})
	}
	for _, text := range []string{
		"apiVersion: v1alpha1\nkind: " + kind + "\n",
		"apiVersion: v1alpha1\nkind: " + kind + "\nname: x\n",
	} {
		c, err := configloader.NewFromBytes([]byte(text), configloader.WithNoValidation())
		if err != nil {
			continue
		}
		docs := c.Documents()
		if len(docs) != 1 {
			continue
		}
		ty := reflect.TypeOf(docs[0])
		for ty.Kind() == reflect.Pointer {
			ty = ty.Elem()
		}
		return ty
	}
	t.Fatalf("the machinery does not decode a %s", kind)
	return nil
}

// fieldOf follows the YAML names of path through ty; a map stops the walk
// (its keys are the owner's).
func fieldOf(ty reflect.Type, path []string) bool {
	for _, name := range path {
		for ty.Kind() == reflect.Pointer || ty.Kind() == reflect.Slice {
			ty = ty.Elem()
		}
		if ty.Kind() == reflect.Map {
			return true
		}
		if ty.Kind() != reflect.Struct {
			return false
		}
		next, ok := yamlField(ty, name)
		if !ok {
			return false
		}
		ty = next
	}
	return true
}

func yamlField(ty reflect.Type, name string) (reflect.Type, bool) {
	for i := range ty.NumField() {
		f := ty.Field(i)
		tag := strings.Split(f.Tag.Get("yaml"), ",")
		if tag[0] == name {
			return f.Type, true
		}
		if tag[0] == "" && slices.Contains(tag[1:], "inline") {
			ft := f.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct {
				if got, ok := yamlField(ft, name); ok {
					return got, true
				}
			}
		}
	}
	return nil, false
}

// Every rule names a registered kind and a field the machinery has.
func TestEveryRuleNamesAFieldThatExists(t *testing.T) {
	for _, set := range [][]rule{table, refusedAlways} {
		for _, x := range set {
			if !slices.Contains(registeredKinds, x.at.Kind) {
				t.Errorf("%s: not a registered kind", x.at.Kind)
				continue
			}
			if !fieldOf(docType(t, x.at.Kind), x.at.Path) {
				t.Errorf("%s %v: no such field", x.at.Kind, x.at.Path)
			}
		}
	}
	for kind := range argsOf114 {
		if !fieldOf(docType(t, kind), []string{"extraArgs"}) {
			t.Errorf("%s has no extraArgs", kind)
		}
	}
}

// Every path the lists hold settable is applied, never refused: the table
// only widens what the lists allow, and adds words.
func TestWhatWasLiveStaysApplied(t *testing.T) {
	for _, name := range LineNames {
		l, _ := Named(name)
		for _, x := range l.Allow() {
			// Paths under the allowed fields that are not refused.
			for _, path := range [][]string{x.Path, append(slices.Clone(x.Path), "some")} {
				if !l.Settable(x.Kind, path) {
					continue
				}
				if c := l.Classify(x.Kind, path); c.Refused {
					t.Errorf("%s %s %v: settable before, refused now", name, x.Kind, path)
				}
			}
		}
	}
}

func TestClassify(t *testing.T) {
	l13, _ := Named("1.13")
	l14, _ := Named("1.14")
	refused := Class{Refused: true}
	none := Class{}
	w := func(ws ...Word) Class { return Class{Words: ws} }
	cases := []struct {
		line Line
		kind string
		path []string
		want Class
	}{
		// The paradigm's set, on both lines.
		{l14, legacy, p("machine", "ca", "crt"), refused},
		{l14, legacy, p("machine", "type"), refused},
		{l14, legacy, p("machine", "token"), refused},
		{l14, legacy, p("cluster", "network", "podSubnets"), refused},
		{l14, legacy, p("cluster", "controlPlane", "endpoint"), refused},
		{l14, legacy, p("machine", "features", "kubernetesTalosAPIAccess", "enabled"), refused},
		{l14, legacy, p("cluster", "extraManifestHeaders", "Authorization"), refused},
		{l14, legacy, p("machine", "kubelet", "extraArgs", "kubeconfig"), refused},
		{l14, legacy, p("cluster", "apiServer", "extraArgs", "service-account-issuer"), refused},
		{l14, "KubeletConfig", p("extraArgs", "kubeconfig"), refused},
		{l14, "KubeAPIServerConfig", p("extraArgs", "etcd-servers"), refused},
		{l14, "KubeAPIServerConfig", p("extraArgs", "bind-address"), refused},
		{l14, "KubeAPIServerConfig", p("apiPort"), refused},
		{l14, "KubeServiceAccountConfig", p("issuer"), refused},
		{l14, "KubeClusterConfig", p("endpoint"), refused},
		{l14, "KubeTalosAPIAccessConfig", nil, refused},
		{l14, "SideroLinkConfig", p("apiUrl"), refused},
		{l14, "RegistryAuthConfig", nil, refused},
		{l13, legacy, p("machine", "env", "A"), refused},
		{l13, legacy, p("machine", "files"), refused},
		{l13, legacy, p("machine", "disks"), refused},

		// Applied without a word.
		{l14, legacy, p("machine", "nodeLabels", "a"), none},
		{l14, "KubeNodeConfig", p("labels", "a"), none},
		{l14, legacy, p("cluster", "apiServer", "extraArgs", "feature-gates"), none},
		{l14, "KubeAPIServerConfig", p("extraArgs", "feature-gates"), w(RestartsControlPlanePods)},
		{l14, legacy, p("machine", "sysctls", "vm.max_map_count"), none},

		// Warned.
		{l14, "LinkConfig", p("mtu"), w(MayCutNetwork)},
		{l14, "LinkConfig", nil, w(MayCutNetwork)},
		{l13, legacy, p("machine", "network", "interfaces"), w(MayCutNetwork)},
		{l14, legacy, p("machine", "network", "hostname"), w(RenamesNode)},
		{l14, "HostnameConfig", p("hostname"), w(RenamesNode)},
		{l14, "KubeNodeConfig", p("nodeIP", "validSubnets"), w(RestartsKubelet, MayCutNetwork)},
		{l13, legacy, p("machine", "install", "image"), w(NextUpgrade)},
		{l14, legacy, p("machine", "kubelet", "extraArgs", "max-pods"), w(RestartsKubelet)},
		{l14, legacy, p("machine", "env", "A"), w(NextBoot)},
		{l14, legacy, p("machine", "install", "image"), w(NextUpgrade)},
		{l14, legacy, p("cluster", "etcd", "extraArgs", "x"), w(NextEtcdStart)},
		{l14, legacy, p("cluster", "etcd", "ca"), refused},
		{l14, "VolumeConfig", p("provisioning"), w(NotUndone)},
		// What chooses the code a machine runs is applied with its words.
		{l14, "ImageVerificationConfig", nil, w(MayBlockImages)},
		{l14, legacy, p("cluster", "inlineManifests"), w(CreatedOnlyIfMissing)},
		{l14, legacy, p("cluster", "apiServer", "image"), w(RestartsControlPlanePods)},
		{l14, "KubeletConfig", p("image"), w(RestartsKubelet)},
		{l13, legacy, p("machine", "kubelet", "image"), w(RestartsKubelet)},
		{l14, legacy, p("machine", "pods"), w(NotTried)},
		{l14, "KubeStaticPodConfig", p("pod"), w(NotTried)},
		{l14, "TrustedRootsConfig", nil, w(MayBlockImages)},
		// etcd's own arguments, and an argument written with "_".
		{l14, legacy, p("cluster", "etcd", "extraArgs", "listen-client-urls"), refused},
		{l14, legacy, p("cluster", "apiServer", "extraArgs", "etcd_servers"), refused},
		{l14, "KubeAPIServerConfig", p("extraArgs", "etcd_servers"), refused},
		{l14, legacy, p("cluster", "externalCloudProvider", "manifests"), w(CreatedOnlyIfMissing)},
		{l14, legacy, p("machine", "kubelet", "extraArgs", "manifest-url"), w(RestartsKubelet)},
		{l14, "KubeletConfig", p("extraArgs", "pod-manifest-path"), w(RestartsKubelet)},
		{l14, "ContainerConfig", p("args"), w(NotTried)},
		{l14, legacy, p("cluster", "etcd", "extraArgs", "auto-tls"), refused},
		{l14, legacy, p("cluster", "apiServer", "extraArgs", "etcd-servers=https://x:2379/?a"), refused},
		{l14, "KubeletConfig", p("extraArgs", "hostname-override"), w(RestartsKubelet, RenamesNode)},
		// A rename, whatever field asks for it.
		{l14, legacy, p("machine", "features", "stableHostname"), w(RenamesNode)},
		{l14, legacy, p("machine", "kubelet", "registerWithFQDN"), w(RestartsKubelet, RenamesNode)},
		{l14, legacy, p("machine", "features", "rbac"), w(NoEffect)},
		{l14, "ExtensionServiceConfig", p("container"), w(NotTried)},
		{l14, "AKindTalosAddsLater", p("x"), w(NotTried)},
		{l14, legacy, p("machine", "features", "somethingNew"), w(NotTried)},
	}
	for _, c := range cases {
		got := c.line.Classify(c.kind, c.path)
		if got.Refused != c.want.Refused || !slices.Equal(got.Words, c.want.Words) {
			t.Errorf("%s %v: %+v, want %+v", c.kind, c.path, got, c.want)
		}
	}
}

func TestUnionKeepsTheOrderOfTheWords(t *testing.T) {
	got := Union(Class{Words: []Word{NotTried, MayCutNetwork}}, Class{Words: []Word{RestartsKubelet, MayCutNetwork}})
	if !slices.Equal(got, []Word{MayCutNetwork, RestartsKubelet, NotTried}) {
		t.Errorf("%v", got)
	}
	if !IsWord("mayCutNetwork") || IsWord("cutsEverything") {
		t.Error("IsWord")
	}
}

// An acknowledgement is read as known words, each once, in the list's
// order; an unknown word is passed over.
func TestKnownWords(t *testing.T) {
	for _, c := range []struct {
		in   []string
		want []Word
	}{
		{nil, nil},
		{[]string{"notUndone", "mayCutNetwork"}, []Word{MayCutNetwork, NotUndone}},
		{[]string{"noEffect", "noEffect"}, []Word{NoEffect}},
		{[]string{"rebootsTheWorld", "nextBoot"}, []Word{NextBoot}},
	} {
		if got := Known(c.in); !slices.Equal(got, c.want) {
			t.Errorf("Known(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}

// A refusal names its rule: the words a person reads come from it.
func TestARefusalNamesItsRule(t *testing.T) {
	l13, _ := Named("1.13")
	l14, _ := Named("1.14")
	for _, c := range []struct {
		line Line
		kind string
		path []string
		want Refusal
	}{
		{l14, legacy, p("machine", "token"), RefusedKeys},
		{l14, "KubeServiceAccountConfig", nil, RefusedKeys},
		{l14, legacy, p("machine", "features", "kubernetesTalosAPIAccess"), RefusedKeys},
		{l14, legacy, p("cluster", "apiServer", "extraArgs", "etcd-servers"), RefusedByTalos},
		{l13, legacy, p("machine", "files"), RefusedReboot},
		{l13, legacy, p("machine", "env"), RefusedReboot},
		{l14, legacy, p("cluster", "apiServer", "extraArgs", "a=b"), RefusedArgument},
		{l14, legacy, p("machine", "nodeLabels", "team"), ""},
	} {
		got := c.line.Classify(c.kind, c.path)
		if got.Why != c.want || got.Refused != (c.want != "") {
			t.Errorf("%s %v: refused %v for %q, want %q", c.kind, c.path, got.Refused, got.Why, c.want)
		}
	}
}

// Where two rules hold a path, the label the person reads is the truer one.
func TestARefusalOfTwoRulesNamesTheFirst(t *testing.T) {
	l13, _ := Named("1.13")
	l14, _ := Named("1.14")
	for _, c := range []struct {
		line Line
		kind string
		path []string
		want Refusal
	}{
		{l13, legacy, p("machine", "token"), RefusedKeys},
		{l14, "KubeAPIServerConfig", p("extraArgs", "etcd-servers"), RefusedByTalos},
		{l14, legacy, p("cluster", "apiServer", "extraArgs", "bind-address"), RefusedKeys},
		{l14, legacy, p("cluster", "etcd", "extraArgs", "feature-gates"), RefusedByTalos},
		{l14, legacy, p("cluster", "etcd", "ca"), RefusedKeys},
	} {
		if got := c.line.Classify(c.kind, c.path); got.Why != c.want {
			t.Errorf("%s %v: %q, want %q", c.kind, c.path, got.Why, c.want)
		}
	}
}
