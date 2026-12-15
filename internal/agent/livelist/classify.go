package livelist

import (
	"slices"
	"strings"
)

// Word names one risk of applying a change to a running machine. The list
// is closed: the hub, the agent and the console know the same words, and a
// path the table does not name gets NotTried. The manage mode applies a
// change that carries words only when the apply request acknowledged every
// one of them.
type Word string

// The words, in the order they are shown.
const (
	// MayCutNetwork: the change can cut the machine off the network; Talos's
	// try brings it back by itself when it does. Seen on a stand: one link
	// document on a machine that took its address from Talos's default DHCP
	// cut it off for the whole try; a default ingress block kept every open
	// connection while new ones failed.
	MayCutNetwork Word = "mayCutNetwork"
	// RenamesNode: a new Node appears under the new name and the old one
	// stays NotReady, also after a rollback (seen on a stand).
	RenamesNode Word = "renamesNode"
	// RestartsKubelet: the kubelet restarts.
	RestartsKubelet Word = "restartsKubelet"
	// RestartsContainerd: containerd restarts; the pods stay.
	RestartsContainerd Word = "restartsContainerd"
	// RestartsControlPlanePods: the control plane's own pods restart.
	RestartsControlPlanePods Word = "restartsControlPlanePods"
	// NextBoot: Talos takes the change only at the next boot.
	NextBoot Word = "nextBoot"
	// NextUpgrade: the change acts at the next install or upgrade.
	NextUpgrade Word = "nextUpgrade"
	// NextEtcdStart: etcd takes the change when it starts; nothing restarts
	// it on a running machine.
	NextEtcdStart Word = "nextEtcdStart"
	// NotUndone: Talos's rollback does not undo what the change did (a
	// volume made, a module loaded, a device rebound).
	NotUndone Word = "notUndone"
	// RemovesDocument: a whole document of the machine's configuration
	// goes. Raised by a removal, not by a class: what the document did
	// stops (a link, a volume's settings, a static pod), and minosd does
	// not bring it back: the owner puts it in the text again and applies.
	RemovesDocument Word = "removesDocument"
	// MayBlockImages: the change can stop images from being pulled or
	// trusted.
	MayBlockImages Word = "mayBlockImages"
	// CreatedOnlyIfMissing: the manifests are created when missing and
	// never updated.
	CreatedOnlyIfMissing Word = "createdOnlyIfMissing"
	// NoEffect: Talos reads nothing from the field on this line.
	NoEffect Word = "noEffect"
	// NotTried: minosd has no class for the field.
	NotTried Word = "notTriedByMinosd"
)

// Words are every word, in the order they are shown.
var Words = []Word{
	MayCutNetwork, RenamesNode, RestartsKubelet, RestartsContainerd, RestartsControlPlanePods,
	NextBoot, NextUpgrade, NextEtcdStart, NotUndone, RemovesDocument, MayBlockImages, CreatedOnlyIfMissing, NoEffect, NotTried,
}

// rule classes a document kind, or a field and everything under it. The
// rule of the longest path that a change is under decides.
type rule struct {
	at      Field
	refused bool
	words   []Word
}

func r(kind string, path []string, words ...Word) rule {
	return rule{at: Field{Kind: kind, Path: path}, words: words}
}

func refusedAt(kind string, path ...string) rule {
	return rule{at: Field{Kind: kind, Path: path}, refused: true}
}

func p(s ...string) []string { return s }

// refusedAlways are the fields the manage mode never changes, besides
// neverChanged, the arguments Talos denies and those that lock the owner or
// the agent out: the machine's role and token, the documents that carry
// the cluster's authorities, keys and identity in the 1.14 form, the link
// to a hub, the discovery identity, registry credentials, the headers
// manifests are fetched with, and the arguments of etcd that Talos sets
// itself (a wrong one breaks etcd at its next start, after the try).
var refusedAlways = []rule{
	refusedAt(legacy, "machine", "type"),
	refusedAt(legacy, "machine", "token"),
	refusedAt(legacy, "cluster", "etcd", "ca"),
	refusedAt("KubeAPIServerCAConfig"),
	refusedAt("KubeAggregatorCAConfig"),
	refusedAt("KubeServiceAccountConfig"),
	refusedAt("KubeEtcdEncryptionConfig"),
	refusedAt("KubeTalosAPIAccessConfig"),
	refusedAt("KubeClusterConfig"),
	refusedAt("KubeNetworkConfig"),
	refusedAt("KubeAPIServerConfig", "apiPort"),
	refusedAt("KubeExternalManifestConfig", "headers"),
	refusedAt("SideroLinkConfig"),
	refusedAt("DiscoveryIdentityConfig"),
	refusedAt("RegistryAuthConfig"),
	// etcd's arguments Talos sets itself (the machinery's field comment;
	// its validation does not check them).
	refusedAt(legacy, "cluster", "etcd", "extraArgs", "name"),
	refusedAt(legacy, "cluster", "etcd", "extraArgs", "data-dir"),
	refusedAt(legacy, "cluster", "etcd", "extraArgs", "initial-cluster-state"),
	refusedAt(legacy, "cluster", "etcd", "extraArgs", "listen-peer-urls"),
	refusedAt(legacy, "cluster", "etcd", "extraArgs", "listen-client-urls"),
	refusedAt(legacy, "cluster", "etcd", "extraArgs", "cert-file"),
	refusedAt(legacy, "cluster", "etcd", "extraArgs", "key-file"),
	refusedAt(legacy, "cluster", "etcd", "extraArgs", "trusted-ca-file"),
	refusedAt(legacy, "cluster", "etcd", "extraArgs", "peer-cert-file"),
	refusedAt(legacy, "cluster", "etcd", "extraArgs", "peer-key-file"),
	refusedAt(legacy, "cluster", "etcd", "extraArgs", "peer-trusted-ca-file"),
	refusedAt(legacy, "cluster", "etcd", "extraArgs", "client-cert-auth"),
	refusedAt(legacy, "cluster", "etcd", "extraArgs", "peer-client-cert-auth"),
	refusedAt(legacy, "cluster", "etcd", "extraArgs", "auto-tls"),
	refusedAt(legacy, "cluster", "etcd", "extraArgs", "peer-auto-tls"),
	refusedAt(legacy, "cluster", "etcd", "extraArgs", "listen-client-http-urls"),
	refusedAt(legacy, "cluster", "etcd", "extraArgs", "feature-gates"),
	refusedAt(legacy, "cluster", "etcd", "extraArgs", "watch-progress-notify-interval"),
	refusedAt(legacy, "cluster", "etcd", "extraArgs", "tls-min-version"),
	refusedAt(legacy, "cluster", "etcd", "extraArgs", "experimental-initial-corrupt-check"),
	refusedAt(legacy, "cluster", "etcd", "extraArgs", "experimental-watch-progress-notify-interval"),
	refusedAt(legacy, "cluster", "etcd", "extraArgs", "experimental-compact-hash-check-enabled"),
}

// neverApplied is neverChanged less what the manage mode applies with a
// word: etcd's settings (at its next start; its CA and the arguments Talos
// sets stay refused, refusedAlways) and the installation (at the next
// upgrade). neverChanged itself still holds for what the agent reports as
// settings (Settable).
var neverApplied = slicesDeleteFields(neverChanged, f(legacy, "cluster", "etcd"), f(legacy, "machine", "install"))

func slicesDeleteFields(in []Field, out ...Field) []Field {
	return slices.DeleteFunc(slices.Clone(in), func(x Field) bool {
		return slices.ContainsFunc(out, func(y Field) bool { return x.Kind == y.Kind && slices.Equal(x.Path, y.Path) })
	})
}

// table is the class of each document and field. A path under no rule is
// NotTried; a rule without words is applied without a word.
var table = []rule{
	// The machine configuration.
	r(legacy, p("debug")),
	r(legacy, p("machine", "certSANs")),
	r(legacy, p("machine", "controlPlane"), RestartsControlPlanePods),
	r(legacy, p("machine", "kubelet"), RestartsKubelet),
	r(legacy, p("machine", "kubelet", "nodeIP"), RestartsKubelet, MayCutNetwork),
	r(legacy, p("machine", "network"), MayCutNetwork),
	r(legacy, p("machine", "network", "hostname"), RenamesNode),
	r(legacy, p("machine", "disks"), NextBoot, NotUndone),
	r(legacy, p("machine", "install"), NextUpgrade),
	r(legacy, p("machine", "files"), NextBoot),
	r(legacy, p("machine", "env"), NextBoot),
	r(legacy, p("machine", "time")),
	r(legacy, p("machine", "sysctls")),
	r(legacy, p("machine", "sysfs")),
	r(legacy, p("machine", "registries"), MayBlockImages),
	r(legacy, p("machine", "features", "kubePrism")),
	r(legacy, p("machine", "features", "hostDNS")),
	r(legacy, p("machine", "features", "imageCache")),
	r(legacy, p("machine", "features", "nodeAddressSortAlgorithm")),
	r(legacy, p("machine", "features", "rbac"), NoEffect),
	r(legacy, p("machine", "features", "stableHostname"), RenamesNode),
	r(legacy, p("machine", "features", "apidCheckExtKeyUsage"), NoEffect),
	r(legacy, p("machine", "udev"), NotUndone),
	r(legacy, p("machine", "kernel"), NotUndone),
	r(legacy, p("machine", "seccompProfiles")),
	r(legacy, p("machine", "baseRuntimeSpecOverrides"), RestartsContainerd),
	r(legacy, p("machine", "nodeLabels")),
	r(legacy, p("machine", "nodeAnnotations")),
	r(legacy, p("machine", "nodeTaints")),
	r(legacy, p("cluster", "apiServer"), RestartsControlPlanePods),
	r(legacy, p("cluster", "controllerManager"), RestartsControlPlanePods),
	r(legacy, p("cluster", "scheduler"), RestartsControlPlanePods),
	r(legacy, p("cluster", "apiServer", "extraArgs")),
	r(legacy, p("cluster", "controllerManager", "extraArgs")),
	r(legacy, p("cluster", "scheduler", "extraArgs")),
	r(legacy, p("cluster", "proxy"), CreatedOnlyIfMissing),
	r(legacy, p("cluster", "coreDNS"), CreatedOnlyIfMissing),
	r(legacy, p("cluster", "externalCloudProvider"), CreatedOnlyIfMissing),
	r(legacy, p("cluster", "extraManifests"), CreatedOnlyIfMissing),
	r(legacy, p("cluster", "inlineManifests"), CreatedOnlyIfMissing),
	r(legacy, p("cluster", "etcd"), NextEtcdStart),
	r(legacy, p("cluster", "allowSchedulingOnControlPlanes"), NotTried),
	r(legacy, p("machine", "kubelet", "registerWithFQDN"), RestartsKubelet, RenamesNode),
	r(legacy, p("machine", "kubelet", "extraArgs", "hostname-override"), RestartsKubelet, RenamesNode),
	r("KubeletConfig", p("extraArgs", "hostname-override"), RestartsKubelet, RenamesNode),

	// Network documents.
	r("BGPInstanceConfig", nil, MayCutNetwork),
	r("BlackholeRouteConfig", nil, MayCutNetwork),
	r("BondConfig", nil, MayCutNetwork),
	r("BridgeConfig", nil, MayCutNetwork),
	r("DHCPv4Config", nil, MayCutNetwork),
	r("DHCPv6Config", nil, MayCutNetwork),
	r("DummyLinkConfig", nil, MayCutNetwork),
	r("EthernetConfig", nil, MayCutNetwork),
	r("HCloudVIPConfig", nil, MayCutNetwork),
	r("Layer2VIPConfig", nil, MayCutNetwork),
	r("LinkAliasConfig", nil, MayCutNetwork),
	r("LinkConfig", nil, MayCutNetwork),
	r("NetworkDefaultActionConfig", nil, MayCutNetwork),
	r("NetworkRuleConfig", nil, MayCutNetwork),
	r("ResolverConfig", nil, MayCutNetwork),
	r("RoutingRuleConfig", nil, MayCutNetwork),
	r("StaticHostConfig", nil, MayCutNetwork),
	r("VLANConfig", nil, MayCutNetwork),
	r("VRFConfig", nil, MayCutNetwork),
	r("VethConfig", nil, MayCutNetwork),
	r("WireguardConfig", nil, MayCutNetwork),
	r("KubeSpanConfig", nil, MayCutNetwork),
	r("KubeSpanEndpointsConfig", nil, MayCutNetwork),
	r("HostnameConfig", nil, RenamesNode),
	r("TimeSyncConfig", nil, NotTried),

	// The runtime.
	r("CRIBaseRuntimeSpecConfig", nil, RestartsContainerd),
	r("CRICustomizationConfig", nil, RestartsContainerd),
	r("EnvironmentConfig", nil, NextBoot),
	r("SecurityProfileConfig", nil, NextBoot),
	r("UnattendedInstallConfig", nil, NextUpgrade),
	r("SysctlConfig", nil, NotTried),
	r("SysfsConfig", nil, NotTried),
	r("KernelModuleConfig", nil, NotUndone),
	r("UdevRulesConfig", nil, NotUndone),
	r("PCIDriverRebindConfig", nil, NotUndone, MayCutNetwork),
	r("WatchdogTimerConfig", nil, NotUndone),

	// Storage: what is made stays.
	r("VolumeConfig", nil, NotUndone),
	r("UserVolumeConfig", nil, NotUndone),
	r("RawVolumeConfig", nil, NotUndone),
	r("ExistingVolumeConfig", nil, NotUndone),
	r("ExternalVolumeConfig", nil, NotUndone),
	r("SwapVolumeConfig", nil, NotUndone),
	r("ZswapConfig", nil, NotUndone),
	r("LVMVolumeGroupConfig", nil, NotUndone),
	r("LVMLogicalVolumeConfig", nil, NotUndone),
	r("RAIDArrayConfig", nil, NotUndone),

	// Images.
	r("RegistryMirrorConfig", nil, MayBlockImages),
	r("RegistryTLSConfig", nil, MayBlockImages),
	r("ImageVerificationConfig", nil, MayBlockImages),
	r("TrustedRootsConfig", nil, MayBlockImages),

	// Kubernetes, in the documents of 1.14.
	r("KubeNodeConfig", nil, RestartsKubelet),
	r("KubeNodeConfig", p("labels")),
	r("KubeNodeConfig", p("annotations")),
	r("KubeNodeConfig", p("taints")),
	r("KubeNodeConfig", p("nodeIP"), RestartsKubelet, MayCutNetwork),
	r("KubeNodeConfig", p("registerWithFQDN"), RestartsKubelet, RenamesNode),
	r("KubeletConfig", nil, RestartsKubelet),
	r("KubeCredentialProviderConfig", nil, RestartsKubelet),
	r("KubePrismConfig", nil, NotTried),
	r("KubeAPIServerConfig", nil, RestartsControlPlanePods),
	r("KubeControllerManagerConfig", nil, RestartsControlPlanePods),
	r("KubeSchedulerConfig", nil, RestartsControlPlanePods),
	r("KubeAdmissionControlConfig", nil, RestartsControlPlanePods),
	r("KubeAuditPolicyConfig", nil, RestartsControlPlanePods),
	r("KubeAuthenticationConfig", nil, RestartsControlPlanePods),
	r("KubeAuthorizerConfig", nil, RestartsControlPlanePods),
	r("KubeCoreDNSConfig", nil, CreatedOnlyIfMissing),
	r("KubeFlannelCNIConfig", nil, CreatedOnlyIfMissing),
	r("KubeProxyConfig", nil, CreatedOnlyIfMissing),
	r("KubeExternalManifestConfig", nil, CreatedOnlyIfMissing),
	r("KubeInlineManifestConfig", nil, CreatedOnlyIfMissing),
}

// argsOf114 are the 1.14 documents whose extraArgs are the v1alpha1
// component's: Talos denies and minosd refuses the same arguments there.
var argsOf114 = map[string][]string{
	"KubeAPIServerConfig":         {"cluster", "apiServer"},
	"KubeControllerManagerConfig": {"cluster", "controllerManager"},
	"KubeSchedulerConfig":         {"cluster", "scheduler"},
	"KubeletConfig":               {"machine", "kubelet"},
}

// asLegacy is the v1alpha1 path a 1.14 component document's extra argument
// stands for, or nil.
func asLegacy(kind string, path []string) []string {
	base, ok := argsOf114[kind]
	if !ok || len(path) < 1 || path[0] != "extraArgs" {
		return nil
	}
	return append(slices.Clone(base), path...)
}

// Class is how the manage mode treats a change at a path: Refused, with the
// rule that refuses it, or applied with Words (none for a change applied
// without a word).
type Class struct {
	Refused bool
	// Why names the rule of a refusal; empty when the change is applied.
	Why   Refusal
	Words []Word
}

// Refusal is the rule that refuses a change, for the words a person reads;
// its values are the API's ApplyRefusal.
type Refusal string

const (
	// RefusedKeys: the cluster's authorities, keys, identity, access or
	// network, or what would lock the owner or the agent out: only talosctl
	// changes it.
	RefusedKeys Refusal = "clusterKeys"
	// RefusedByTalos: an argument Talos sets itself, or refuses to take.
	RefusedByTalos Refusal = "talosDenies"
	// RefusedReboot: Talos 1.13 takes the change only with a reboot, and the
	// manage mode applies without one.
	RefusedReboot Refusal = "needsReboot"
	// RefusedArgument: an argument's name of other characters than Talos's own.
	RefusedArgument Refusal = "argumentName"
)

// Classify is the class of a change at path of a document of kind ("v1alpha1"
// for the machine configuration) on this line. Path holds field names and
// map keys from the document's root, without list positions; an empty path
// is the document's identity (a document added or taken away whole).
func (l Line) Classify(kind string, path []string) Class {
	path = dashed(path)
	refused := func() Refusal {
		for _, x := range refusedAlways {
			if x.at.Kind == kind && len(path) >= len(x.at.Path) && slices.Equal(path[:len(x.at.Path)], x.at.Path) {
				// etcd's arguments Talos sets itself.
				if len(x.at.Path) > 3 && slices.Equal(x.at.Path[:3], []string{"cluster", "etcd", "extraArgs"}) {
					return RefusedByTalos
				}
				return RefusedKeys
			}
		}
		if kind == legacy {
			if l.l.deniedBy(kind, path) {
				return RefusedByTalos
			}
			if locksOut(kind, path) || under(neverApplied, kind, path) {
				return RefusedKeys
			}
			// Talos 1.13 refuses in TRY and NO_REBOOT every v1alpha1 change
			// outside its list (a stand saw machine.env refused).
			if l.l.v113 && !under(talos113Immediate, kind, path) {
				return RefusedReboot
			}
		}
		if lp := asLegacy(kind, path); lp != nil {
			if l.l.deniedBy(legacy, lp) {
				return RefusedByTalos
			}
			if locksOut(legacy, lp) || under(fieldsOf(refusedAlways), legacy, lp) {
				return RefusedKeys
			}
		}
		// An argument's name of other characters than Talos's own (one
		// with "=" would pass every rule by name).
		for i := 0; i+1 < len(path); i++ {
			if path[i] == "extraArgs" && !argName(path[i+1]) {
				return RefusedArgument
			}
		}
		return ""
	}
	if why := refused(); why != "" {
		return Class{Refused: true, Why: why}
	}
	best := -1
	for i, x := range table {
		if x.at.Kind != kind || len(path) < len(x.at.Path) || !slices.Equal(path[:len(x.at.Path)], x.at.Path) {
			continue
		}
		if best < 0 || len(x.at.Path) > len(table[best].at.Path) {
			best = i
		}
	}
	if best < 0 {
		return Class{Words: []Word{NotTried}}
	}
	return Class{Words: slices.Clone(table[best].words)}
}

// under says whether a change at path of a document of kind is under one of
// fs.
func under(fs []Field, kind string, path []string) bool {
	for _, x := range fs {
		if x.Kind == kind && len(path) >= len(x.Path) && slices.Equal(path[:len(x.Path)], x.Path) {
			return true
		}
	}
	return false
}

// Union is the words of several classes, each once, in the order of Words.
func Union(classes ...Class) []Word {
	seen := map[Word]bool{}
	for _, c := range classes {
		for _, w := range c.Words {
			seen[w] = true
		}
	}
	var out []Word
	for _, w := range Words {
		if seen[w] {
			out = append(out, w)
		}
	}
	return out
}

// IsWord says whether s is a word of the closed list.
func IsWord(s string) bool { return slices.Contains(Words, Word(s)) }

// Known are the words of ws this list holds, each once, in the list's
// order; any other is passed over (no change of this agent carries it).
func Known(ws []string) []Word {
	var cs []Class
	for _, w := range ws {
		if IsWord(w) {
			cs = append(cs, Class{Words: []Word{Word(w)}})
		}
	}
	return Union(cs...)
}

// dashed is path with the name of an extra argument written with dashes:
// the components take "_" as "-", so etcd_servers is etcd-servers.
func dashed(path []string) []string {
	for i := 0; i+1 < len(path); i++ {
		if path[i] == "extraArgs" && strings.Contains(path[i+1], "_") {
			out := slices.Clone(path)
			out[i+1] = strings.ReplaceAll(out[i+1], "_", "-")
			return out
		}
	}
	return path
}

// fieldsOf are the fields of rules.
func fieldsOf(rs []rule) []Field {
	out := make([]Field, 0, len(rs))
	for _, x := range rs {
		out = append(out, x.at)
	}
	return out
}

// argName says whether an extra argument's name is of lower-case letters,
// digits and dashes (after dashed).
func argName(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}
