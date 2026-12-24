package attach

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// The inventory: everything attach adds to a cluster, and what becomes of
// it on detach. docs/attach.md publishes it, and a test fails when the two
// differ. Detach removes the objects of Objects, the record, the namespace,
// the objects of Outside and of ClusterWide, and nothing else.

// Object is one Kubernetes object of the inventory.
type Object struct {
	APIVersion string
	Kind       string
	Namespace  string // empty for an object of the whole cluster
	Name       string
	// By says who creates it: "attach", "Talos" or "Kubernetes". None is
	// created by the agent: in its namespace its Kubernetes account may
	// create nothing but Events, in the manage mode, and what it keeps,
	// attach creates empty. That is a bound on the
	// account, which the cluster enforces. The agent's pod also holds a
	// Talos certificate with the role os:admin, and what is done with that
	// is held by the agent's code alone (docs/attach.md, "Limits").
	By string
	// Why says what it is for.
	Why string
}

// ref is how an object is written in a listing.
func (o Object) ref() string {
	kind := o.Kind
	if g := groupOf(o.APIVersion); g != "" {
		kind += "." + g
	}
	if o.Namespace == "" {
		return kind + " " + o.Name
	}
	return kind + " " + o.Namespace + "/" + o.Name
}

func groupOf(apiVersion string) string {
	if i := strings.IndexByte(apiVersion, '/'); i >= 0 {
		return apiVersion[:i]
	}
	return ""
}

// TheNamespace is the namespace attach creates. Detach deletes it last, and
// only when it carries the label of attach and holds nothing foreign.
var TheNamespace = Object{
	APIVersion: "v1", Kind: "Namespace", Name: Namespace, By: "attach",
	Why: "holds everything else attach creates; enforces the Pod Security Standard \"restricted\"",
}

// Objects are the objects in the namespace that detach deletes by name, in
// the order in which it deletes them.
var Objects = []Object{
	{"apps/v1", "Deployment", Namespace, AgentName, "attach",
		"the agent: two pods, non-root, read-only root filesystem, no capabilities; the one that holds the agent's Lease reports and the other stands by. Rolling update, the new pod before an old one goes; the two placed on different machines and on control planes first when the scheduler can (preferences, read only when a pod is placed: nothing spreads them again later); both modes tolerate a control plane's taint `node-role.kubernetes.io/control-plane`. No PodDisruptionBudget. In the manage mode `manage.yaml` writes it again with the manage image and `--mode=manage`, and the agent may change the image of its own container, and nothing else of it, to the hub's manage image of the same repository, pinned by digest, when the owner asks through the hub, and only to a release of the manage agent newer than its own, by a signature the agent checks itself. In the manage mode its pod also tolerates a cordoned node (`node.kubernetes.io/unschedulable`, `NoSchedule`, as a DaemonSet pod does), so that after the upgrade of the machine it runs on, which goes last with its node cordoned when no standby pod is ready, it can come back to that machine and the request is finished; the observe Deployment tolerates no cordon. Its argument `--config-import=allowed` lets the agent, in either mode, read each machine's configuration when an operator asks the hub for a config import, and send it after Talos's own redaction, with the values Talos redacts and the cluster's identity left out; `--config-import=forbidden` stops it: `minosctl attach --config-import=forbidden` writes it, or you write it there yourself; `minosctl attach` again and a switch of the mode keep the setting the Deployment has, and write it into the files of the attach directory; `kubectl apply` of an attach link writes the one the hub last heard from the agent. The agent refuses a machine whose configuration holds a private key, or a value Talos redacts also written where Talos does not redact it, within the limits the documentation states"},
	{"rbac.authorization.k8s.io/v1", "RoleBinding", Namespace, ManageRBAC, "attach",
		"in the manage mode, from `manage.yaml`, which the owner applies (`manage-off.yaml` writes it empty, granting nothing, also where it was not, until `minosctl manage off` or detach deletes it): gives the Role below to the agent's service account"},
	{"rbac.authorization.k8s.io/v1", "Role", Namespace, ManageRBAC, "attach",
		"in the manage mode, from `manage.yaml`, which the owner applies (`manage-off.yaml` writes it empty, granting nothing, also where it was not, until `minosctl manage off` or detach deletes it): lets the agent create Events in this namespace, its record of each step of an apply on a machine and of an agent update, and get and patch its own Deployment, by its name: the rule covers the whole Deployment, and the agent's code changes only the image of its container, to the hub's manage image, a signed release newer than its own; nothing else"},
	{"networking.k8s.io/v1", "NetworkPolicy", Namespace, AgentName, "attach",
		"allows no connection into the agent's pod: its list of rules is written out empty, and attach reads it back. It does not limit connections out"},
	{"talos.dev/v1alpha1", "ServiceAccount", Namespace, TalosServiceAccount, "attach",
		"asks Talos for a Talos API certificate with the role `os:admin`"},
	{"v1", "Secret", Namespace, TalosServiceAccount, "Talos",
		"the Talos API certificate and key of the agent, issued for six hours and renewed by Talos; goes when the object above is deleted"},
	{"v1", "Secret", Namespace, LinkSecret, "attach",
		"for the agent's own key and its certificate for the hub. Attach creates it empty; the agent's account may read and update it, by its name, and has no right to create or delete it"},
	{"v1", "Secret", Namespace, DigestKeySecret, "attach",
		"the digest key of the cluster. Attach creates it empty; the agent fills it once with the key under which it digests every value it does not send in clear. The key never leaves the cluster"},
	{"v1", "Secret", Namespace, JoinTokenSecret, "attach",
		"the join token, created from the owner's file; single use"},
	{"coordination.k8s.io/v1", "Lease", Namespace, AgentName, "attach",
		"makes sure one agent pod works at a time. Attach creates it held by nobody; the agent's account may read and update it, by its name, and has no right to create or delete it"},
	{"v1", "ConfigMap", Namespace, HubConfigMap, "attach",
		"the hub's CA certificate, the only authority the agent trusts for the hub"},
	{"rbac.authorization.k8s.io/v1", "RoleBinding", Namespace, DigestKeyRole, "attach",
		"gives the Role below to the agent's service account"},
	{"rbac.authorization.k8s.io/v1", "Role", Namespace, DigestKeyRole, "attach",
		"lets the agent read and fill the digest key Secret, by its name, and nothing else"},
	{"rbac.authorization.k8s.io/v1", "RoleBinding", Namespace, AgentName, "attach",
		"gives the Role below to the agent's service account"},
	{"rbac.authorization.k8s.io/v1", "Role", Namespace, AgentName, "attach",
		"lets the agent's account read and update the Secret for its key for the hub and its Lease, by their names, and read its own Deployment, by its name, to say goodbye to the hub when the Deployment is being deleted; nothing else: no create, no list, no delete"},
	{"v1", "ServiceAccount", Namespace, AgentName, "attach",
		"the Kubernetes identity of the agent"},
}

// TheRecord holds what the Talos feature was on every control plane machine
// before attach (record.go). Attach --apply writes it before it changes a
// machine. Detach deletes it after the last machine is back as it was, and
// keeps it, with the namespace, while a machine is not.
var TheRecord = Object{
	APIVersion: "v1", Kind: "ConfigMap", Namespace: Namespace, Name: RecordConfigMap, By: "attach",
	Why: "the record of `minosctl attach --apply`: the form in which the configuration of every control plane machine held the Talos feature before attach. Detach puts each machine back to it, then removes it; it stays, with the namespace, while a machine could not be put back. It holds no key, certificate or token",
}

// Followers are objects Kubernetes makes on its own in the namespace, and
// they do not count as foreign. The ReplicaSets and pods of the agent are
// known by the shape of their names together with the labels of the agent's
// pods (Entry.agentsOwn) and deleted by detach itself; the others go with
// the namespace.
var Followers = []Object{
	{"apps/v1", "ReplicaSet", Namespace, "minosd-agent-*", "Kubernetes", "made for the Deployment, as `minosd-agent-<hash>`. Detach knows it by that generated name together with the labels attach's Deployment gives the agent's pods and `pod-template-hash` equal to the hash in the name. It deletes it after the Deployment and waits until it is gone, also when nothing owns it any more. Any other ReplicaSet whose name begins with `minosd-agent-` is not attach's and is left"},
	{"v1", "Pod", Namespace, "minosd-agent-*", "Kubernetes", "the agent's pods (two; three for a moment during a rollout), made for the Deployment, as `minosd-agent-<hash>-<5 characters>`. Detach knows them as it knows the ReplicaSet, deletes them after the Deployment and waits until they are gone, also when nothing owns them any more. Any other pod whose name begins with `minosd-agent-` is not attach's and is left"},
	{"v1", "ConfigMap", Namespace, "kube-root-ca.crt", "Kubernetes", "made in every namespace; goes with the namespace"},
	{"v1", "ServiceAccount", Namespace, "default", "Kubernetes", "made in every namespace; goes with the namespace"},
	{"v1", "Event", Namespace, "*", "Kubernetes", "records about the objects above, and in the manage mode the agent's record of each step of an apply on a machine (its reason is the state, its message the machine, the state and the reason) and of each agent update (its message the image before and after); expire after the cluster's time to live for Events, an hour by default, and go with the namespace"},
}

// Remain is something Talos creates when the feature is switched on and
// never removes, or that a Kubernetes upgrade request of the manage mode
// leaves as talosctl upgrade-k8s would. Detach leaves it and says so.
type Remain struct {
	// What names it for a reader.
	What string
	// Note says what it is.
	Note string
}

// Fixed names of what Talos leaves.
const (
	RemainCRD          = "serviceaccounts.talos.dev"
	RemainAPIService   = "v1alpha1.talos.dev"
	RemainServiceNS    = "default"
	RemainService      = "talos"
	RemainInventoryNS  = "kube-system"
	RemainInventory    = "talos-bootstrap-manifests-inventory"
	RemainInventoryKey = "_serviceaccounts.talos.dev_apiextensions.k8s.io_CustomResourceDefinition"
)

// Remains is what stays in the cluster after detach.
var Remains = []Remain{
	{"CustomResourceDefinition `serviceaccounts.talos.dev`", "the kind of the Talos ServiceAccount"},
	{"APIService `v1alpha1.talos.dev`", "registered by the API server itself for that kind"},
	{"Service `default/talos`", "the address of the Talos API inside the cluster"},
	{"EndpointSlices of the Service `default/talos` (seen: `default/talos-ipv4`)", "the control plane machines behind that Service"},
	{"IPAddress of the Service `default/talos`", "the cluster address Kubernetes allocated for it"},
	{"key `" + RemainInventoryKey + "` in ConfigMap `kube-system/talos-bootstrap-manifests-inventory`", "Talos's own record that it created the kind; the ConfigMap is Talos's"},
	{"bootstrap manifests, your inline and extra ones included: annotation `config.k8s.io/owning-inventory`, inventory entries, field manager `talos`",
		"left by a Kubernetes upgrade in the manage mode, as `talosctl upgrade-k8s` leaves them, so that its next run takes the objects as its own"},
	{"the stored configuration file of each control plane machine, rewritten", "any change through the Talos API rewrites the file: its comments are gone, and empty lists may be added or dropped. The configuration itself is the same as before attach"},
}

// configChange says, for a line, the one change attach makes to the Talos
// configuration and how detach undoes it.
func configChange(line Line) (what, undo string) {
	const (
		prior = " A field `machine.features.kubernetesTalosAPIAccess` that is there and switched off is replaced, not merged into; a feature that is on already and lets the agent in is not changed at all. `minosctl attach --apply` records what it found, per machine, in the ConfigMap `minosd-system/minosd-attach-record` before it changes a machine"
		back  = "`minosctl detach`, given `--record-file` once for every `attach-record.yaml` that `attach --apply` wrote on your machine, puts every machine back to exactly what the record says, where the record in the cluster and those files say the same: the form attach wrote is removed, and a field that was there before is written back as it was (an empty field, `enabled: false`, its lists), in one apply of the whole configuration through the Talos API without a reboot. A machine that is no longer as attach left it is not changed. Without the files, or where they and the record differ, no machine is changed and the patch is printed. Without a record (attach by hand) detach does not change the Talos configuration: it never switches off a feature it cannot prove it switched on, and prints the patch to apply by hand"
	)
	switch line {
	case Line113:
		return "the field `machine.features.kubernetesTalosAPIAccess` (enabled, role `os:admin`, namespace `minosd-system`) in the configuration of every control plane machine, applied without a reboot." + prior,
			back + ". An upgrade to Talos 1.14 keeps the field; detach finds it there"
	case Line114:
		return "the document `KubeTalosAPIAccessConfig` (role `os:admin`, namespace `minosd-system`) in the configuration of every control plane machine, applied without a reboot." + prior,
			back + ". On a cluster that was attached on Talos 1.13 and upgraded since, the change is still the field of Talos 1.13, and that is what detach removes"
	}
	return "", ""
}

// InventoryMarkdown returns the inventory of a line as the Markdown that
// docs/attach.md carries between its markers.
func InventoryMarkdown(line Line) string {
	var b strings.Builder
	what, undo := configChange(line)
	fmt.Fprintf(&b, "**The Talos configuration (Talos %s).** One change: %s. Detach: %s.\n\n", line, what, undo)

	b.WriteString("**Kubernetes objects, removed by detach.**\n\n")
	b.WriteString("| Object | Created by | What it is for |\n|---|---|---|\n")
	row := func(o Object) {
		fmt.Fprintf(&b, "| `%s` | %s | %s |\n", o.ref(), o.By, o.Why)
	}
	row(TheNamespace)
	for _, o := range Objects {
		row(o)
	}
	row(TheRecord)
	for _, o := range Followers {
		row(o)
	}
	for _, o := range Outside {
		row(o)
	}
	for _, o := range ClusterWide {
		row(o)
	}

	b.WriteString("\n**Created by Talos when the feature is on, or left by a Kubernetes upgrade as `talosctl upgrade-k8s` leaves it; stays after detach.**\n\n")
	b.WriteString("| What stays | What it is |\n|---|---|\n")
	for _, r := range Remains {
		fmt.Fprintf(&b, "| %s | %s |\n", r.What, r.Note)
	}
	b.WriteString("\n" + CordonLeft + "\n")
	return b.String()
}

// CordonLeft is what an upgrade of the manage mode may leave on a node,
// which detach does not undo.
const CordonLeft = "**Left by a stopped upgrade, in the manage mode only; stays after detach.** A node's cordon " +
	"(`spec.unschedulable`), when an upgrade request with a drain stopped and the node could not be uncordoned " +
	"(the agent's log says so), when the cordon's answer was not heard (`cordonFailed`, and the agent's log says so; where the agent's session ended first the step says `cordoning`: " +
	"a takeover does not know who cordoned it, and leaves it), when the agent lost its rights during the drain " +
	"(`minosctl manage off`), or when a run lost its session or Lease and no later session took the request over " +
	"(the request then ends `agentLost`). After a Talos upgrade, the node of a machine whose reboot Talos did not refuse stays cordoned " +
	"when the machine did not end done (`rolledBackByTalos`, `rebootNotSeen`, `machineNotBack`, `versionUnexpected`, " +
	"`gatesFailed`, or a request stopped after the reboot): what it booted is not known to be healthy, and the agent's " +
	"log says so with the command. After an upgrade request of kind kubernetes, the node of a machine whose " +
	"kubelet was tried stays cordoned when the machine did not end done (`tryRolledBack`, `rolledBackEarly`, `rollbackUnconfirmed`, `rollbackNotSeen`, or a request " +
	"stopped after the try): the kubelet is not known to be healthy, and the agent's log says so with the command. A node an agent of an earlier release cordoned in a run that an agent of " +
	"this release took over also stays cordoned, whatever the request's end: the step says `cordonKept` when the " +
	"machine went on, otherwise only the agent's log says so. A node cordoned before the request stays cordoned by " +
	"design. Detach does not " +
	"uncordon nodes: `kubectl uncordon NODE` does. And the new version on a machine's other boot slot, when the " +
	"request stopped after its install and before its reboot (`installedNotRebooted`): the installer made that slot the " +
	"one to boot, so the machine boots the new version at its next reboot, whoever reboots it. To stay on the version " +
	"it runs, `talosctl rollback --nodes NODE` sets the running slot back as the one to boot and reboots the machine " +
	"at once (Talos's rollback flips the boot default, with GRUB and systemd-boot alike: read in the source of Talos " +
	"1.13.12 and 1.14.6), with no cordon, no drain and no etcd check: on a control plane, pick the moment and drain " +
	"it yourself first; or upgrade it with `talosctl upgrade` to the version you want."

// How detach removes an object of the inventory, as the web interface
// names it.
const (
	RemovalLast      = "last"        // the namespace: deleted last, when it holds nothing foreign
	RemovalByName    = "by-name"     // deleted by its kind and name
	RemovalAfterConf = "after-talos" // the record: deleted after the Talos configuration is back
	RemovalWithOwner = "with-owner"  // made by Kubernetes for the Deployment: known by its generated name and attach's labels, deleted after the Deployment
)

// WebInventory is the inventory as the web interface reads it: the same
// content as InventoryMarkdown, as data. web/src/lib/attach-inventory.gen.json
// is written from it (make web-inventory-gen) and a test fails when the
// committed file differs.
type WebInventory struct {
	Generated string       `json:"generated"`
	Namespace string       `json:"namespace"`
	Lines     []WebLine    `json:"lines"`
	Objects   []WebObject  `json:"objects"`
	Remains   []WebRemains `json:"remains"`
}

// WebLine is the one change attach makes to the Talos configuration on a
// line, and how detach undoes it.
type WebLine struct {
	Line   string `json:"line"`
	Change string `json:"change"`
	Undo   string `json:"undo"`
	// Forms are the forms of attach's change that detach can find on a
	// machine of this line: the one attach writes on it, and the ones
	// attach wrote on an older line, which an upgrade keeps. Newest first.
	Forms []WebForm `json:"forms"`
}

// WebForm is one form of attach's change to the Talos configuration.
type WebForm struct {
	Form string `json:"form"` // FormField or FormDocument
	Name string `json:"name"`
	// AttachedOn is the line on which attach writes this form.
	AttachedOn string `json:"attachedOn"`
}

// formNames name the forms for a reader, as the published inventory does.
var formNames = map[string]string{
	FormField:    "the field `machine.features.kubernetesTalosAPIAccess`",
	FormDocument: "the document `KubeTalosAPIAccessConfig`",
}

// formsOn are the forms of attach's change a machine of a line can hold:
// the form of that line and of every older supported line, newest first.
func formsOn(line Line) []WebForm {
	var forms []WebForm
	newer := true // Lines are oldest first: skip those after line
	for i := len(Lines) - 1; i >= 0; i-- {
		l := Lines[i]
		newer = newer && l != line
		if newer {
			continue
		}
		form := ours(l).Form
		seen := false
		for _, f := range forms {
			seen = seen || f.Form == form
		}
		if !seen {
			forms = append(forms, WebForm{Form: form, Name: formNames[form], AttachedOn: string(l)})
		}
	}
	return forms
}

// WebObject is one Kubernetes object of the inventory, in the order of the
// published table.
type WebObject struct {
	Ref        string `json:"ref"`
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Namespace  string `json:"namespace"`
	Name       string `json:"name"`
	By         string `json:"by"`
	Why        string `json:"why"`
	Removal    string `json:"removal"`
}

// WebRemains is one thing Talos creates and detach leaves.
type WebRemains struct {
	What string `json:"what"`
	Note string `json:"note"`
}

// Web returns the inventory of every supported line as data.
func Web() WebInventory {
	inv := WebInventory{
		Generated: "from internal/attach/inventory.go by make web-inventory-gen; do not edit",
		Namespace: Namespace,
	}
	for _, line := range Lines {
		what, undo := configChange(line)
		inv.Lines = append(inv.Lines, WebLine{Line: string(line), Change: what, Undo: undo, Forms: formsOn(line)})
	}
	add := func(o Object, removal string) {
		inv.Objects = append(inv.Objects, WebObject{
			Ref: o.ref(), APIVersion: o.APIVersion, Kind: o.Kind, Namespace: o.Namespace, Name: o.Name,
			By: o.By, Why: o.Why, Removal: removal,
		})
	}
	add(TheNamespace, RemovalLast)
	for _, o := range Objects {
		add(o, RemovalByName)
	}
	add(TheRecord, RemovalAfterConf)
	for _, o := range Followers {
		add(o, RemovalWithOwner)
	}
	for _, o := range Outside {
		add(o, RemovalByName)
	}
	for _, o := range ClusterWide {
		add(o, RemovalByName)
	}
	for _, r := range Remains {
		inv.Remains = append(inv.Remains, WebRemains{What: r.What, Note: r.Note})
	}
	return inv
}

// WebJSON returns Web as the bytes of the committed file: indented, with
// the text as written (no HTML escaping), and a final newline.
func WebJSON() ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(Web()); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
