// Package livelist says how the manage mode treats a change of a running
// machine, per Talos line: the engine (internal/agent/apply) applies a
// change by its class (Classify), refused or with the words it carries, and
// the agent reports the fields of the line's lists to the hub as the
// cluster's settings (Settable, internal/agent/observe). It is data and
// holds no call to Talos, so that the observe agent can link it without any
// write code.
package livelist

import (
	"slices"
	"strconv"
	"strings"
)

// The lists of each Talos line: the fields the agent reports as settings
// (Settable), the arguments Talos denies and those that lock the owner or
// the agent out. What the engine applies is decided by Classify
// (classify.go), which refuses the same arguments.
//
// Talos 1.13 decides by itself which changes of the machine configuration
// (the v1alpha1 document) it can make without a reboot: CanApplyImmediate in
// internal/app/machined/pkg/runtime/v1alpha1/v1alpha1_runtime.go of Talos
// v1.13.12 keeps a fixed list of fields, and refuses any other change in the
// modes TRY and NO_REBOOT. It checks no other document.
//
// Talos 1.14 has no such list: every apply that is not staged is made
// without a reboot, and Talos answers "applied without a reboot" also for
// fields that act only at the next boot (machine.env and machine.files were
// seen doing so on a stand). Nothing on the node says a reboot is pending.
//
// The list of both lines is Talos's, with "cluster" narrowed to the extra
// arguments of the API server, the controller manager and the scheduler
// (clusterAllowed), less what is not a setting of a running machine:
//
//   - the certificate authorities of the machine and of the cluster, the
//     cluster's tokens, keys and identity, and the Talos API access of
//     Kubernetes (the authority the agent itself holds): minosd never
//     rotates or takes over a cluster's authorities;
//   - machine.install: it acts at an installation or an upgrade, never on a
//     running machine;
//   - cluster.etcd: etcd takes its arguments when it starts, and a stand saw
//     an applied change wait for that start;
//   - cluster.network: the cluster's addresses and network plugin cannot
//     change under a running cluster;
//   - cluster.controlPlane and cluster.clusterName: the address and the name
//     every machine and client of the cluster knows it by;
//   - cluster.extraManifestHeaders: request headers, where credentials live;
//   - the fields of the owner's free text (ownerText), stored and compared
//     but not reported as settings.
//
// On 1.14 machine.env and machine.files are refused by name as well (they
// are not on Talos 1.13's list either), and the documents the lists name
// besides are KubeNodeConfig's labels, annotations and taints, the 1.14
// form of machine.nodeLabels, nodeAnnotations and nodeTaints (a label set
// through it was seen to reach the node at once), and a CRI fragment's
// content (CRICustomizationConfig), tried on a stand. Every other document
// of either line is left out of the lists.
//
// Kept in step: TestTheListsWereReadForThePinnedMachinery fails when the
// Talos machinery of go.mod is another version than ReviewedMachinery, and
// TestEveryListedFieldExists when a listed v1alpha1 field or document kind
// is not in the machinery. Moving the pin means reading the 1.13 list and
// the 1.14 apply path of the new versions again, then changing both
// constants. v1.14.6 was read against v1.14.5 on 2026-12-02: the
// control-plane and kubelet renderers, the configuration patcher and the
// configuration types did not change, and Talos's API server gained only a
// logger for the console; the line numbers below hold for both. v1.14.7
// was read against v1.14.6 on 2026-12-23: the machinery's change is the
// default versions of the kernel, etcd and Flannel, and no commit of the
// release touches a renderer or the API server. v1.15.0, the machinery of a
// line not supported yet, was read against v1.14.7 on 2026-12-29 for what it
// changes on machines of 1.13 and 1.14, whose renderers and apply paths are
// their own: the configuration patcher is the same; the configuration types
// only gain fields and kinds (no field name of v1.14.7 is gone), and none of
// them is in a list, so a change there is refused; a copy of a
// configuration now copies its untyped fields too, and fails on a YAML
// timestamp in one, which the engine takes as a configuration it cannot
// build.
const (
	ReviewedMachinery = "v1.15.0"
	Reviewed113Source = "v1.13.12"
)

// Field names a field of a document: its kind ("v1alpha1" for the machine
// configuration) and the field names from the document's root.
type Field struct {
	Kind string
	Path []string
}

// live is the list of one line: a change at a path is allowed when the path
// is under an allowed field and under no refused one. denied are the
// arguments Talos itself refuses to render for that line.
type live struct {
	allow  []Field
	refuse []Field
	denied []Field
	// creates are the kinds of document the lists let be added to a
	// machine that has none (creatable114).
	creates map[string]bool
	// v113 is the 1.13 line, whose Talos refuses in TRY and NO_REBOOT every
	// v1alpha1 change outside its own list (Classify).
	v113 bool
}

func f(kind string, path ...string) Field { return Field{Kind: kind, Path: path} }

const legacy = "v1alpha1"

// talos113Immediate is the list of CanApplyImmediate in Talos v1.13.12, in
// its order, as YAML names. The engine's lists are built from it.
var talos113Immediate = []Field{
	f(legacy, "debug"),
	f(legacy, "cluster"),
	f(legacy, "machine", "ca"),
	f(legacy, "machine", "acceptedCAs"),
	f(legacy, "machine", "time"),
	f(legacy, "machine", "certSANs"),
	f(legacy, "machine", "install"),
	f(legacy, "machine", "network"),
	f(legacy, "machine", "sysfs"),
	f(legacy, "machine", "sysctls"),
	f(legacy, "machine", "logging"),
	f(legacy, "machine", "controlPlane"),
	f(legacy, "machine", "kubelet"),
	f(legacy, "machine", "kernel"),
	f(legacy, "machine", "registries"),
	f(legacy, "machine", "pods"),
	f(legacy, "machine", "seccompProfiles"),
	f(legacy, "machine", "nodeAnnotations"),
	f(legacy, "machine", "nodeLabels"),
	f(legacy, "machine", "nodeTaints"),
	f(legacy, "machine", "features", "kubernetesTalosAPIAccess"),
	f(legacy, "machine", "features", "kubePrism"),
	f(legacy, "machine", "features", "hostDNS"),
	f(legacy, "machine", "features", "imageCache"),
	f(legacy, "machine", "features", "nodeAddressSortAlgorithm"),
}

// neverChanged are the fields of Talos's list the engine refuses on every
// line (above).
var neverChanged = []Field{
	f(legacy, "machine", "ca"),
	f(legacy, "machine", "acceptedCAs"),
	f(legacy, "machine", "install"),
	f(legacy, "machine", "features", "kubernetesTalosAPIAccess"),
	f(legacy, "cluster", "id"),
	f(legacy, "cluster", "secret"),
	f(legacy, "cluster", "controlPlane"),
	f(legacy, "cluster", "clusterName"),
	f(legacy, "cluster", "network"),
	f(legacy, "cluster", "token"),
	f(legacy, "cluster", "aescbcEncryptionSecret"),
	f(legacy, "cluster", "secretboxEncryptionSecret"),
	f(legacy, "cluster", "ca"),
	f(legacy, "cluster", "acceptedCAs"),
	f(legacy, "cluster", "aggregatorCA"),
	f(legacy, "cluster", "serviceAccount"),
	f(legacy, "cluster", "etcd"),
	f(legacy, "cluster", "extraManifestHeaders"),
}

// ownerText are the fields that hold the owner's free text (files,
// environments, pods, manifests, registry credentials and client keys,
// credential providers, untyped configuration, log destinations). The hub
// stores them as the owner wrote them and the agent compares them, but the
// lists refuse them on every line, so they are not reported as settings:
// they act at boot, carry credentials, or start code. Talos's list holds some
// of them (machine.pods, machine.registries, machine.logging,
// machine.kubelet); the rest are listed so that a wider list later does not
// let them through unseen.
var ownerText = []Field{
	f(legacy, "machine", "files"),
	f(legacy, "machine", "env"),
	f(legacy, "machine", "pods"),
	f(legacy, "machine", "registries", "config"),
	f(legacy, "machine", "logging"),
	f(legacy, "machine", "kubelet", "credentialProviderConfig"),
	f(legacy, "machine", "kubelet", "extraConfig"),
	f(legacy, "machine", "baseRuntimeSpecOverrides"),
	f(legacy, "cluster", "inlineManifests"),
	f(legacy, "cluster", "extraManifests"),
	f(legacy, "cluster", "apiServer", "env"),
	f(legacy, "cluster", "apiServer", "authorizationConfig"),
	f(legacy, "cluster", "controllerManager", "env"),
	f(legacy, "cluster", "scheduler", "env"),
	f(legacy, "cluster", "scheduler", "config"),
}

// bootOnly114 are fields a Talos 1.14 stand applied "without a reboot" and
// acted on only at the next boot.
var bootOnly114 = []Field{
	f(legacy, "machine", "env"),
	f(legacy, "machine", "files"),
}

// clusterAllowed replaces Talos's whole "cluster" in the lists: under it
// they hold only the extra arguments of the control plane's three
// components, whose change Talos makes by rewriting their static pods.
// Everything else under "cluster", and anything Talos adds there later, is
// left out.
var clusterAllowed = []Field{
	f(legacy, "cluster", "apiServer", "extraArgs"),
	f(legacy, "cluster", "controllerManager", "extraArgs"),
	f(legacy, "cluster", "scheduler", "extraArgs"),
}

// restartedBy says which static pod a change under a field restarts: the
// gates count that pod only once its status changed after the try.
var restartedBy = map[string]string{
	"apiServer":         "kube-system/kube-apiserver-",
	"controllerManager": "kube-system/kube-controller-manager-",
	"scheduler":         "kube-system/kube-scheduler-",
}

// engineList is Talos's list with "cluster" narrowed to clusterAllowed.
func engineList() []Field {
	var out []Field
	for _, x := range talos113Immediate {
		if x.Kind == legacy && len(x.Path) == 1 && x.Path[0] == "cluster" {
			out = append(out, clusterAllowed...)
			continue
		}
		out = append(out, x)
	}
	return out
}

// nodeMeta114 are the node labels, annotations and taints of Talos 1.14:
// the KubeNodeConfig document.
var nodeMeta114 = []Field{
	f("KubeNodeConfig", "labels"),
	f("KubeNodeConfig", "annotations"),
	f("KubeNodeConfig", "taints"),
}

// criFragment114 is a CRI fragment's content: Talos merges it into
// containerd's configuration and restarts containerd without a reboot; the
// running containers stayed (a fragment applied with talosctl on a 1.14
// stand, 2026-12-03; the engine's own try and gates were not run there).
// The hub stores any fragment as the owner's text, except one that names a
// registry credential, and the engine applies it.
var criFragment114 = []Field{f("CRICustomizationConfig", "content")}

// creatable114 are the kinds of document the lists let be added to a 1.14
// machine that has none of them (Creatable). The engine judges an added
// document by the class of its kind (Classify). 1.13 has none.
var creatable114 = map[string]bool{"CRICustomizationConfig": true}

var lines = map[string]live{
	"1.13": {allow: engineList(), refuse: append(slices.Clone(neverChanged), ownerText...), denied: deniedByTalos("1.13"), v113: true},
	"1.14": {
		allow:   append(append(engineList(), nodeMeta114...), criFragment114...),
		creates: creatable114,
		refuse:  append(append(slices.Clone(neverChanged), ownerText...), bootOnly114...),
		denied:  deniedByTalos("1.14"),
	},
}

// talosDenied are the extra arguments Talos refuses to merge into what it
// renders (argsbuilder.MergeDenied), per component, as the sources of the
// versions the lists were read against say: Talos v1.13.12
// internal/app/machined/pkg/controllers/k8s/control_plane_static_pod.go
// (API server :421-436, controller manager :612-617, scheduler :774-777)
// and kubelet_spec.go:180-185; Talos v1.14.5 (unchanged in v1.14.6) control_plane_final.go (API
// server :158-174 and :181, controller manager :331-336, scheduler
// :402-405) and kubelet_spec.go:182-187. Talos fails to render a static pod
// that names one, and keeps the one it ran: the gates would pass on the
// old pod. On 1.14, authentication-config is denied only when Talos
// renders its own; the engine refuses it whenever.
var talosDenied = map[string]map[string][]string{
	"1.13": {
		"apiServer": {"etcd-servers", "client-ca-file", "requestheader-client-ca-file", "proxy-client-cert-file",
			"proxy-client-key-file", "encryption-provider-config", "etcd-cafile", "etcd-certfile", "etcd-keyfile",
			"kubelet-client-certificate", "kubelet-client-key", "service-account-key-file",
			"service-account-signing-key-file", "tls-cert-file", "tls-private-key-file", "authorization-config"},
		"controllerManager": {"cluster-signing-cert-file", "cluster-signing-key-file", "authentication-kubeconfig",
			"authorization-kubeconfig", "root-ca-file", "service-account-private-key-file"},
		"scheduler": {"kubeconfig", "authentication-kubeconfig", "authorization-kubeconfig", "config"},
		"kubelet":   {"bootstrap-kubeconfig", "kubeconfig", "container-runtime", "container-runtime-endpoint", "config", "cert-dir"},
	},
}

// deniedByTalos are the fields of talosDenied of a line: the extra
// arguments of cluster.apiServer, controllerManager and scheduler, and of
// machine.kubelet.
func deniedByTalos(line string) []Field {
	if talosDenied["1.14"] == nil {
		c := map[string][]string{}
		for comp, flags := range talosDenied["1.13"] {
			c[comp] = slices.Clone(flags)
		}
		c["apiServer"] = append(c["apiServer"], "tls-min-version", "authentication-config")
		talosDenied["1.14"] = c
	}
	var out []Field
	for comp, flags := range talosDenied[line] {
		for _, fl := range flags {
			if comp == "kubelet" {
				out = append(out, f(legacy, "machine", "kubelet", "extraArgs", fl))
			} else {
				out = append(out, f(legacy, "cluster", comp, "extraArgs", fl))
			}
		}
	}
	return out
}

// deniedBy says whether a change at path of a document of kind is one of
// the arguments Talos denies on the line.
func (l live) deniedBy(kind string, path []string) bool {
	for _, x := range l.denied {
		if x.Kind == kind && len(path) >= len(x.Path) && slices.Equal(path[:len(x.Path)], x.Path) {
			return true
		}
	}
	return false
}

// lockOut are the arguments of the control plane's components, besides
// those Talos itself denies (talosDenied: the service accounts' keys and
// etcd-servers among them), that the engine refuses to change, for the
// cluster's sake rather than its security, which in the manage mode is the
// owner's (fieldLocksOut): a
// change of one of them cuts the owner or the agent off, or breaks the
// cluster's identity, as the service accounts' issuer and keys, the place
// of etcd and of its data, and where each component listens.
var lockOut = []Field{
	f(legacy, "cluster", "apiServer", "extraArgs", "service-account-issuer"),
	f(legacy, "cluster", "apiServer", "extraArgs", "api-audiences"),
	f(legacy, "cluster", "apiServer", "extraArgs", "etcd-prefix"),
	f(legacy, "cluster", "apiServer", "extraArgs", "etcd-servers-overrides"),
	f(legacy, "cluster", "apiServer", "extraArgs", "service-cluster-ip-range"),
	f(legacy, "cluster", "apiServer", "extraArgs", "bind-address"),
	f(legacy, "cluster", "apiServer", "extraArgs", "secure-port"),
	f(legacy, "cluster", "apiServer", "extraArgs", "advertise-address"),
	f(legacy, "cluster", "controllerManager", "extraArgs", "bind-address"),
	f(legacy, "cluster", "controllerManager", "extraArgs", "secure-port"),
	f(legacy, "cluster", "scheduler", "extraArgs", "bind-address"),
	f(legacy, "cluster", "scheduler", "extraArgs", "secure-port"),
}

// locksOut says whether a change at path of a document of kind is one of
// lockOut.
func locksOut(kind string, path []string) bool {
	for _, x := range lockOut {
		if x.Kind == kind && len(path) >= len(x.Path) && slices.Equal(path[:len(x.Path)], x.Path) {
			return true
		}
	}
	return false
}

// liveFor is the list of the line of a Talos version tag; ok is false for a
// line the engine does not manage.
func liveFor(tag string) (live, bool) {
	major, minor, ok := talosLine(tag)
	if !ok || major != 1 {
		return live{}, false
	}
	switch minor {
	case 13:
		return lines["1.13"], true
	case 14:
		return lines["1.14"], true
	}
	return live{}, false
}

// allows says whether a change at path of a document of kind may be made.
func (l live) allows(kind string, path []string) bool {
	under := func(fs []Field) bool {
		for _, x := range fs {
			if x.Kind == kind && len(path) >= len(x.Path) && slices.Equal(path[:len(x.Path)], x.Path) {
				return true
			}
		}
		return false
	}
	return under(l.allow) && !under(l.refuse)
}

// The lists as the engine reads them. They are the values themselves, not
// copies: the engine's tests widen them.
var (
	// ClusterAllowed is what the lists keep of "cluster".
	ClusterAllowed = clusterAllowed
	// LockOut are the arguments refused for the cluster's sake.
	LockOut = lockOut
	// TalosDenied are the arguments Talos refuses to render, per line and
	// component.
	TalosDenied = talosDenied
	// RestartedBy says which static pod a change under a field restarts.
	RestartedBy = restartedBy
)

// Line is the list of one line.
type Line struct{ l live }

// Allow, Refuse and Denied are the line's three lists.
func (l Line) Allow() []Field  { return l.l.allow }
func (l Line) Refuse() []Field { return l.l.refuse }
func (l Line) Denied() []Field { return l.l.denied }

// Named is the list of a line by its name ("1.13", "1.14").
func Named(line string) (Line, bool) {
	l, ok := lines[line]
	return Line{l: l}, ok
}

// LineNames are the lines the manage mode manages, oldest first.
var LineNames = []string{"1.13", "1.14"}

// For is the list of the line of a Talos version tag; ok is false for a
// line the manage mode does not manage.
func For(tag string) (Line, bool) {
	l, ok := liveFor(tag)
	return Line{l: l}, ok
}

// Creatable says whether the lists of this line let a document of kind be
// added to a machine that has none.
func (l Line) Creatable(kind string) bool { return l.l.creates[kind] }

// Settable says whether the manage mode may change the value at path of a
// document of kind on this line: the path is under an allowed field and
// under no refused one, and it is neither an argument Talos denies nor one
// that locks the owner or the agent out. Path holds field names and map
// keys from the document's root, without list positions.
func (l Line) Settable(kind string, path []string) bool {
	return l.l.allows(kind, path) && !l.l.deniedBy(kind, path) && !locksOut(kind, path)
}

// ReportedByEarlierAgents says whether an agent of a release before the
// owner's text was kept (whose engine did not refuse ownerText) may report
// the value at path of a document of kind as a setting on this line. The
// hub takes such settings so that a released agent's snapshot is not
// refused; this release's agent leaves them out (Settable).
func (l Line) ReportedByEarlierAgents(kind string, path []string) bool {
	earlier := l.l
	earlier.refuse = slices.DeleteFunc(slices.Clone(l.l.refuse), func(x Field) bool {
		return slices.ContainsFunc(ownerText, func(y Field) bool { return x.Kind == y.Kind && slices.Equal(x.Path, y.Path) }) &&
			!slices.ContainsFunc(bootOnly114, func(y Field) bool { return x.Kind == y.Kind && slices.Equal(x.Path, y.Path) })
	})
	return earlier.allows(kind, path) && !earlier.deniedBy(kind, path) && !locksOut(kind, path)
}

// talosLine is the major and minor number of a Talos version tag
// ("v1.14.5"), read as intent.Line reads it (a test holds the two
// together); the intent's package cannot be imported here, as it imports
// the link's checks, which import this list.
func talosLine(tag string) (major, minor int, ok bool) {
	t, found := strings.CutPrefix(tag, "v")
	if !found {
		return 0, 0, false
	}
	parts := strings.SplitN(t, ".", 3)
	if len(parts) != 3 {
		return 0, 0, false
	}
	for _, p := range parts[:2] {
		if len(p) == 0 || len(p) > 3 || strings.Trim(p, "0123456789") != "" {
			return 0, 0, false
		}
	}
	var err1, err2 error
	major, err1 = strconv.Atoi(parts[0])
	minor, err2 = strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || major < 0 || minor < 0 || parts[2] == "" {
		return 0, 0, false
	}
	return major, minor, true
}
