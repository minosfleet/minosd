package attach

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

// Detach removes what attach created, and nothing else. It works with the
// owner's files alone: no hub is asked.
//
// The Talos configuration of a machine is put back to what the record of
// attach says it was, and only where the machine still holds exactly what
// attach wrote. Without a record nothing proves that attach switched the
// feature on, and detach does not switch it off. The record in the cluster
// can be edited in the cluster: it counts for a machine only where the
// owner's own copy of it (Access.OwnersRecord) says the same.

// NodeConfig is the decision about the Talos configuration of one control
// plane machine.
type NodeConfig struct {
	Node    string // its address
	Name    string // its name as a node
	Version string // the Talos version it reports; empty when it did not answer
	Line    Line   // the supported line of that version; empty for any other
	State   AccessState
	// Feature is the form in which the configuration holds the feature now.
	Feature Feature
	// Recorded is what the record of attach says of this machine; nil when
	// there is no usable record of it.
	Recorded *MachineRecord
	// Remove says that detach puts the configuration back; Restore is how.
	Remove  bool
	Restore *change
	// Blocked says that the change may be attach's and detach does not, or
	// cannot, take it back: the owner has to look. It is never set together
	// with Remove.
	Blocked bool
	// OwnersOnly says that a record file of the owner's names this machine,
	// the record in the cluster does not, and the machine is not known to be
	// back as it was: the namespace stays, and the record if there is one.
	OwnersOnly bool
	// Reason says why the configuration is left as it is when Remove is
	// false.
	Reason string
	// Unverified says what could not be checked when Remove is true: the
	// machine is on a Talos line this version was not tried on.
	Unverified string
}

// label names the machine in a listing.
func (c NodeConfig) label() string {
	if c.Version == "" {
		return fmt.Sprintf("%s (%s)", c.Node, c.Name)
	}
	return fmt.Sprintf("%s (%s, Talos %s)", c.Node, c.Name, show(c.Version))
}

// byHand is the command that puts this machine back without detach, with its
// patches: to be printed where detach was to do it and did not.
func (c NodeConfig) byHand() string {
	var files, bodies strings.Builder
	for i, p := range c.Restore.Patches {
		fmt.Fprintf(&files, " --patch @%d.yaml", i+1)
		fmt.Fprintf(&bodies, "  %d.yaml:\n", i+1)
		for _, l := range strings.Split(strings.TrimSpace(string(p)), "\n") {
			fmt.Fprintf(&bodies, "    %s\n", l)
		}
	}
	return fmt.Sprintf("  by hand, once no change is tried on the machine or waits for its reboot: talosctl --talosconfig FILE -n %s patch machineconfig%s --mode=no-reboot\n%s", c.Node, files.String(), bodies.String())
}

// unproven reports whether the machine holds the feature exactly as attach
// writes it while the record says that attach wrote nothing: "attach
// --apply" found it so and could not know who had switched it on.
func (c NodeConfig) unproven() bool {
	return !c.Remove && !c.Blocked && c.Recorded != nil && c.Recorded.Wrote == WroteNothing && c.Recorded.Prior.isOurs() && c.Feature.isOurs()
}

// unprovenLeft is said of such a machine.
const unprovenLeft = "It is on exactly in the form attach writes. If an attach by hand switched it on before \"attach --apply\" ran, it is attach's, and no run of detach will switch it off: do it by hand, with the patch attach wrote as talos-detach-patch.yaml (the dry run of detach prints it too)"

// needsRecord reports whether the record must stay for this machine: the
// machine is on record and is not back as it was.
func (c NodeConfig) needsRecord() bool {
	return c.Blocked && (c.Recorded != nil || c.OwnersOnly)
}

// Plan is what detach found and what it would do. Building it changes
// nothing.
type Plan struct {
	Facts *Facts

	// Ours are the objects detach deletes: those of the inventory that
	// exist, known by kind and name, and by attach's mark. The record is
	// not among them: it goes after the Talos configuration.
	Ours []Entry
	// Followers go with them: the ReplicaSets and pods Kubernetes made for
	// the agent's Deployment, known by the shape of their names and the
	// labels of the agent's pods, which detach deletes itself after the
	// Deployment; the two
	// objects Kubernetes puts into every namespace, which go with it; and
	// objects of other kinds that name one of the above as their owner,
	// which Kubernetes removes and detach never deletes.
	Followers []Entry
	// Foreign are objects in the namespace that attach did not create,
	// whatever labels they carry, also under a name of the inventory or one
	// that begins like the agent's. They are never touched, and the
	// namespace stays while they exist.
	Foreign []Entry

	NamespaceExists bool
	// NamespaceTerminating says that the namespace is already being deleted.
	NamespaceTerminating bool
	// NamespaceRemove says whether the namespace is deleted; if not,
	// NamespaceReason says why.
	NamespaceRemove bool
	NamespaceReason string

	// RecordExists says that the record of attach is in the cluster,
	// RecordProblem why it cannot be used when it cannot, and RecordStays
	// that detach would leave it, with the namespace: a machine it names is
	// not back as it was.
	RecordExists  bool
	RecordProblem string
	RecordStays   bool
	// RecordEntry is the record as an object of the namespace, when it was
	// listed there: what holds it back from being deleted.
	RecordEntry *Entry
	// RecordOrphans are machines the record names that are not control
	// plane machines of the cluster now.
	RecordOrphans []string
	// Replaced says of each control plane Node left from before its machine
	// was installed again as a worker that nothing is done about it.
	Replaced []string

	// OtherTalosServiceAccounts use the feature besides the agent.
	OtherTalosServiceAccounts []string
	Config                    []NodeConfig

	Remains []RemainState

	// NotAttachs says that the namespace is in the cluster and does not
	// carry the label of attach: detach then changes nothing at all.
	NotAttachs bool

	// Outside are attach's objects outside its namespace (its Role and
	// RoleBinding in kube-system), by kind, name and attach's mark: detach
	// deletes them. OutsideForeign have their kinds and names and not
	// attach's mark: never touched.
	Outside        []Entry
	OutsideForeign []Entry

	// ClusterWide are the manage mode's ClusterRole and ClusterRoleBinding,
	// and its Role and RoleBinding in kube-system, by kind, name and
	// attach's mark: detach deletes them.
	// ClusterWideForeign have their kinds and names and not attach's mark:
	// never touched.
	ClusterWide        []Entry
	ClusterWideForeign []Entry

	access *Access // the files of this run, for the commands that are printed
}

// ConfigLeftError is what Detach returns when everything it could remove is
// removed and the Talos configuration of some control plane machine was not
// put back by it.
type ConfigLeftError struct {
	// Machines are the machines concerned, each with the reason.
	Machines []string
	// waiting is how many of them detach left because they may run a change
	// they do not keep.
	waiting int
}

// ByHand says what the owner can do about the machines: nothing by hand
// where all of them only have to be waited for.
func (e *ConfigLeftError) ByHand() string {
	if e.waiting > 0 && e.waiting == len(e.Machines) {
		return "Do not patch them by hand: that would keep a change that is only tried. Do what is said of each above, and run detach again.\n"
	}
	return ByHandPatches
}

func (e *ConfigLeftError) Error() string {
	return "the Talos configuration was not changed back on: " + strings.Join(e.Machines, "; ")
}

// ObjectsLeftError is what Detach returns when it went through all of its
// steps and objects of attach are still in the cluster: a delete did not
// end, or was refused. The Talos configuration was dealt with all the same.
type ObjectsLeftError struct {
	// Objects are what is still there, in the order of the inventory.
	Objects []Entry
	// AgentMayRun says that the agent's Deployment, or a ReplicaSet or pod
	// of the agent's own, is among them.
	AgentMayRun bool

	access *Access // the files of this run, for the commands of ByHand
}

func (e *ObjectsLeftError) Error() string {
	var names []string
	for _, o := range e.Objects {
		names = append(names, o.ref()+held(o))
	}
	msg := "still in the cluster: " + strings.Join(names, "; ")
	if e.AgentMayRun {
		msg += ". THE AGENT MAY STILL BE RUNNING"
	}
	return msg
}

// agentMayRunNote is said wherever the agent's Deployment, or a ReplicaSet
// or a pod of the agent's own, is still there, and nowhere else.
const agentMayRunNote = "THE AGENT MAY STILL BE RUNNING: its Deployment, or a ReplicaSet or a pod of its own, is still in the cluster."

// ByHand returns, for each object that is left, the commands that show what
// holds it and that let it go, with the files of this run and every word
// quoted for a shell. No command is printed for an object whose kind or
// name detach itself would not give to kubectl.
func (e *ObjectsLeftError) ByHand() string {
	var b strings.Builder
	a := e.access
	if a == nil {
		a = &Access{Kubeconfig: "FILE", KubeContext: "NAME"}
	}
	b.WriteString("By hand, for each object that is left. A finalizer is a name some program put on an object to be\n")
	b.WriteString("asked before the object goes; while one is there, a delete of the object does not end.\n")
	for _, o := range e.Objects {
		// Only for what detach itself deletes: an object the inventory
		// names, or a ReplicaSet or a pod of the agent's own.
		t, err := target(o)
		if err == nil && !o.named() && !o.agentsOwn() {
			err = errTarget
		}
		if err != nil {
			fmt.Fprintf(&b, "\n%s:\n  no command is printed for it: detach does not delete an object of this kind or of such a name.\n", o.ref())
			if len(o.Owners) > 0 {
				b.WriteString("  It names an object of attach's as its owner; Kubernetes removes it with that object. Look at it yourself.\n")
			}
			continue
		}
		fmt.Fprintf(&b, "\n%s:\n", o.ref())
		fmt.Fprintf(&b, "  shows whether it is being deleted, and its finalizers:\n    %s\n",
			a.command(append(append([]string{"get"}, t...), "-o", "jsonpath={.metadata.deletionTimestamp} {.metadata.finalizers}")...))
		unfinalize := a.command(append(append([]string{"patch"}, t...), "--type=merge", "-p", `{"metadata":{"finalizers":null}}`)...)
		remove := a.command(append([]string{"delete"}, t...)...)
		switch {
		case o.Kind == "Pod" && o.agentsOwn():
			fmt.Fprintf(&b, "  deletes it, and waits until its node says that its containers have stopped:\n    %s\n", remove)
			b.WriteString("  A pod that is being deleted and carries no finalizer waits for its node. If the node does not\n")
			b.WriteString("  answer, the pod stays like this, and so does detach's report that the agent may be running: nothing\n")
			b.WriteString("  in the cluster can tell whether the container still runs on that node. Bring the node back or\n")
			b.WriteString("  switch the machine off. Only then, if the pod is still listed, take it out of the API by force:\n")
			fmt.Fprintf(&b, "    %s\n", a.command(append(append([]string{"delete"}, t...), "--grace-period=0", "--force")...))
			b.WriteString("  That removes the entry, not the container: on a node that is only cut off, the agent keeps running\n")
			b.WriteString("  with the Talos certificate it holds, and detach will then report a clean cluster all the same.\n")
			b.WriteString("  That certificate can make credentials that last much longer, until it expires (at most six hours\n")
			b.WriteString("  after it was issued): treat such a cluster as compromised (SECURITY.md).\n")
			b.WriteString("  If a finalizer holds the pod, some program of yours put it there: detach does not remove it. Once it\n")
			fmt.Fprintf(&b, "  is removed the pod goes when its node has stopped the containers:\n    %s\n", unfinalize)
		case o.agentsOwn():
			fmt.Fprintf(&b, "  deletes it:\n    %s\n", remove)
			b.WriteString("  If a finalizer holds it, some program of yours put it there: detach does not remove it. Removing it\n")
			b.WriteString("  lets the ReplicaSet go, and its pods are then no longer its own: they keep running until they are\n")
			fmt.Fprintf(&b, "  deleted themselves, which the next run of detach does, by their names and their labels:\n    %s\n", unfinalize)
		default:
			// What is left besides the agent's ReplicaSets and pods is an
			// object the inventory names.
			fmt.Fprintf(&b, "  removes every finalizer from it; detach does this itself for this object, which attach owns:\n    %s\n", unfinalize)
			fmt.Fprintf(&b, "  deletes it:\n    %s\n", remove)
		}
	}
	b.WriteString("\nThen run \"minosctl detach\" again: it removes what is left and the namespace.\n")
	return b.String()
}

// ForeignNamespaceError is what Detach returns, before it changes anything,
// when the namespace of the agent is in the cluster and does not carry the
// label of attach.
type ForeignNamespaceError struct {
	access *Access
}

func (e *ForeignNamespaceError) Error() string {
	return "the namespace " + Namespace + " is in the cluster and does not carry the label " + LabelPartOf + "=" + PartOf +
		": attach did not create it, or the label was taken off it. Detach removes nothing from a namespace that is not attach's, and does not change the Talos configuration on the word of a record in it. Nothing was changed"
}

// WayOut says what the owner can do about it.
func (e *ForeignNamespaceError) WayOut() string {
	a := e.access
	if a == nil {
		a = &Access{Kubeconfig: "FILE", KubeContext: "NAME"}
	}
	return "If attach created this namespace and the label was taken off since, put the label back and run\n" +
		"\"minosctl detach\" again:\n\n  " +
		a.command("label", "namespaces.v1.", Namespace, LabelPartOf+"="+PartOf) + "\n\n" +
		"If the namespace is your own, detach has nothing to do in it: \"minosctl detach --dry-run\" lists what it\n" +
		"holds. If an attach by hand switched the Talos feature on, switch it off by hand.\n\n" + ByHandPatches
}

// NamespaceLeftError is what Detach returns when the namespace attach
// created is still in the cluster at the end and no other error says why:
// the cluster is not as it was before attach, and detach is not done.
type NamespaceLeftError struct {
	// LabelLost says that the namespace was seen without the label of
	// attach while detach was at work. Detach changed nothing after that.
	LabelLost bool
	// Dependents are objects that named an object of attach's as their
	// owner and are still there after detach waited for them.
	Dependents []Entry
	// Foreign are the other objects in it that attach did not create.
	Foreign []Entry
	// RecordStays says that the record of attach is still in it as well.
	RecordStays bool

	access *Access // the files of this run, for the commands of WayOut
}

// refs lists entries for one line, no more than maxShown of them.
func refs(entries []Entry) string {
	more := ""
	if len(entries) > maxShown {
		more = fmt.Sprintf(" and %d more", len(entries)-maxShown)
		entries = entries[:maxShown]
	}
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.ref() + held(e)
	}
	return strings.Join(out, "; ") + more
}

func (e *NamespaceLeftError) Error() string {
	if e.LabelLost {
		return "the namespace " + Namespace + " no longer carries the label " + LabelPartOf + "=" + PartOf +
			": it was taken off while detach was at work. Detach stopped there and changed nothing after it saw that. What it had not done yet is not done: objects of attach may still be in the namespace, and the Talos configuration of a machine may still hold what attach wrote"
	}
	var why []string
	if len(e.Dependents) > 0 {
		why = append(why, "an object that named one of attach's as its owner is still in it, after detach waited "+waitFor.String()+" for it ("+refs(e.Dependents)+")")
	}
	if len(e.Foreign) > 0 {
		why = append(why, "it holds objects that are not attach's ("+refs(e.Foreign)+")")
	}
	msg := "the namespace " + Namespace + ", which attach created, is kept: " + strings.Join(why, ", and ") +
		". It is still in the cluster, with attach's labels and the Pod Security label attach set: the cluster is not as it was before attach"
	if e.RecordStays {
		return msg + ". The record of attach is still in it as well"
	}
	return msg + ". Attach's own objects in it are removed"
}

// WayOut says what the owner can do about it.
func (e *NamespaceLeftError) WayOut() string {
	a := e.access
	if a == nil {
		a = &Access{Kubeconfig: "FILE", KubeContext: "NAME"}
	}
	relabel := a.command("label", "namespaces.v1.", Namespace, LabelPartOf+"="+PartOf)
	if e.LabelLost {
		return "If attach created this namespace, put the label back and run \"minosctl detach\" again: it goes on from\n" +
			"what is left.\n\n  " + relabel + "\n\n" +
			"If the namespace is to be your own from now on, \"minosctl detach --dry-run\" lists what is in it and what\n" +
			"each control plane machine holds; nothing more is removed while the label is off. If the Talos feature is\n" +
			"still on as attach wrote it, switch it off by hand. If the cluster was in the manage mode, its ClusterRole\n" +
			"and ClusterRoleBinding " + ManageRBAC + ", and its Role and RoleBinding in " + OutsideNamespace + ", are outside the namespace\n" +
			"and still there; delete them by hand, only where they carry attach's mark:\n\n  " + a.deleteManageRightsOutside() +
			"\n\n" + ByHandPatches
	}
	var b strings.Builder
	if len(e.Dependents) > 0 {
		b.WriteString("An object below named an object of attach's as its owner. Kubernetes removes such an object when its\n")
		b.WriteString("owner is gone; detach never deletes it and removes no finalizer from it. A finalizer is a name some\n")
		b.WriteString("program put on an object to be asked before the object goes; while one is there, the object stays.\n")
		for _, o := range e.Dependents {
			fmt.Fprintf(&b, "\n%s:\n", o.ref())
			t, err := target(o)
			if err != nil {
				b.WriteString("  no command is printed for it: detach gives no object of this kind or of such a name to kubectl. Look at it yourself.\n")
				continue
			}
			fmt.Fprintf(&b, "  shows whether it is being deleted, its finalizers and what it names as its owners:\n    %s\n",
				a.command(append(append([]string{"get"}, t...), "-o", "jsonpath={.metadata.deletionTimestamp} {.metadata.finalizers} {.metadata.ownerReferences}")...))
		}
		b.WriteString("\n")
	}
	if len(e.Foreign) > 0 {
		b.WriteString("Objects in the namespace that are not attach's are never touched by detach, whatever labels they carry:\n")
		b.WriteString("\"minosctl detach --dry-run\" lists them.\n\n")
		unmarked, likeAgents := false, false
		for _, o := range e.Foreign {
			for _, named := range Objects {
				// Of the Secret Talos makes, the listing says what is asked.
				unmarked = unmarked || (named.By == "attach" && o.is(named))
			}
			likeAgents = likeAgents || o.agentsNameOnly()
		}
		if unmarked {
			b.WriteString("One of them has a name of the attach inventory. A name is not enough: detach takes such an object for\n")
			b.WriteString("attach's only with attach's mark, the label " + LabelManagedBy + "=" + ManagedBy + ", and deletes nothing\n")
			b.WriteString("without it. If it is attach's own and lost the label, put the label back on it and run \"minosctl detach\"\n")
			b.WriteString("again. If it is yours, it is left to you.\n\n")
		}
		if likeAgents {
			b.WriteString("One of them is a ReplicaSet or a pod whose name begins with " + AgentName + "-. That is not enough either:\n")
			b.WriteString("the agent's own have the name Kubernetes generates for attach's Deployment and the labels of the agent's\n")
			b.WriteString("pods. Detach does not delete this one, and does not say of it that the agent may be running. If it was a\n")
			b.WriteString("pod of the agent's and its labels were taken off, it may still run the agent: detach cannot tell. Look at\n")
			b.WriteString("it, and delete it yourself if it is.\n\n")
		}
	}
	b.WriteString("Either take these objects out of the namespace (delete them, or move them to a namespace of your own) and\n")
	b.WriteString("run \"minosctl detach\" again: it then removes the namespace.\n\n")
	if e.RecordStays {
		b.WriteString("Or keep the namespace. The record of attach is still in it, and detach needs it and the label to put the\n")
		b.WriteString("Talos configuration back: leave the labels of the namespace as they are until that is done.\n")
		return b.String()
	}
	b.WriteString("Or keep the namespace as your own, and take attach's two labels off it by hand:\n\n  ")
	b.WriteString(a.command("label", "namespaces.v1.", Namespace, LabelPartOf+"-", LabelManagedBy+"-"))
	b.WriteString("\n\nAttach also made the namespace enforce the Pod Security Standard \"restricted\". That stays until you take\n")
	b.WriteString("it off as well, if you do not want it:\n\n  ")
	b.WriteString(a.command("label", "namespaces.v1.", Namespace, LabelPodSecurity+"-"))
	b.WriteString("\n\nWithout attach's label the namespace is yours: detach changes nothing in it any more, and attach refuses\n")
	b.WriteString("to use it while it exists.\n")
	return b.String()
}

// notAttachsNow is what a step of detach returns instead of changing
// anything, when the namespace does not carry the label of attach at that
// moment, or when that could not be read.
type notAttachsNow struct {
	unread error // why it could not be read; nil when the label is gone
}

func (e *notAttachsNow) Error() string {
	if e.unread != nil {
		return "whether the namespace " + Namespace + " still carries the label " + LabelPartOf + "=" + PartOf + " could not be read (" + e.unread.Error() + ")"
	}
	return "the namespace " + Namespace + " no longer carries the label " + LabelPartOf + "=" + PartOf
}

// stillAttachs reads the namespace object and returns a *notAttachsNow
// unless the namespace carries the label of attach now, or is gone. Every
// step of detach that changes something calls it immediately before the
// change: the label is the one thing that says the namespace is attach's,
// and whoever takes it off has said that it is not. Between this read and
// the change there is still a moment; it is as short as detach can make it.
func (a *Access) stillAttachs(ctx context.Context) error {
	st, err := a.readNamespaceItself(ctx)
	if err != nil {
		return &notAttachsNow{unread: err}
	}
	if st.Exists && !st.Labeled {
		return &notAttachsNow{}
	}
	return nil
}

// maxShown bounds how many finalizers of one object are printed: their
// number is in the hands of whoever may update the object.
const maxShown = 8

// shown writes names of a cluster for a reader: each as show writes it, and
// no more than maxShown of them.
func shown(names []string) string {
	more := ""
	if len(names) > maxShown {
		more = fmt.Sprintf(" and %d more", len(names)-maxShown)
		names = names[:maxShown]
	}
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = show(n)
	}
	return strings.Join(out, ", ") + more
}

// held says, for a listing, what keeps an object from going: nothing for an
// object at rest.
func held(e Entry) string {
	var parts []string
	if e.Terminating {
		parts = append(parts, "being deleted")
	}
	if len(e.Finalizers) > 0 {
		parts = append(parts, "finalizers: "+shown(e.Finalizers))
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, "; ") + ")"
}

// decide fills in what detach does with the Talos configuration of one
// machine: from what was read of it, from the record of attach, and from
// the line of the Talos client at hand. recordProblem says why there is no
// usable record, when the reason is not simply that there is none.
func decide(m machine, rec *MachineRecord, own *Record, recordProblem string, clientMinor, clientVersion string) NodeConfig {
	c := NodeConfig{Node: m.Node.Address, Name: m.Node.Name, Version: m.Version, Line: m.Line, State: m.State, Feature: m.Feature, Recorded: rec}
	f := m.Feature
	// Whether the owner's own copy of the record says of this machine what
	// the record in the cluster says. Where it does not, the record in the
	// cluster is one object's word, and neither changes a machine nor
	// excuses one.
	agreed, disagreement := false, ""
	if rec != nil {
		agreed, disagreement = ownersWord(own, rec)
	}
	switch {
	case rec != nil && rec.Wrote == WroteNothing && !agreed && !m.Known:
		// "Attach wrote nothing here" would let the record go while a
		// machine nobody could read may hold attach's change.
		c.Blocked = true
		c.Reason = "the record in the cluster says that attach changed nothing on this machine, and the machine could not be read now (" + m.Problem + "): whether it holds what attach writes is not known. " +
			needsOwnersWord + ": " + disagreement + ". " + withoutOwnersWord
	case rec != nil && rec.Wrote == WroteNothing && !agreed && f.isOurs():
		// The machine holds exactly what attach writes, and only the record
		// in the cluster says that attach did not write it.
		c.Blocked = true
		c.Reason = "the record in the cluster says that attach changed nothing on this machine, and the machine holds the feature exactly as attach writes it. If attach wrote it, it is still on. " +
			needsOwnersWord + ": " + disagreement + ". " + withoutOwnersWord
	case rec != nil && rec.Wrote == WroteNothing:
		// Attach changed nothing on this machine: the feature was on before
		// it, and let the agent in. Whatever the machine holds now is the
		// owner's, and nothing about it keeps the record in the cluster.
		c.Reason = "the record says that attach changed nothing on this machine: the feature was on before attach (" + rec.Prior.String() + ") and let the agent in"
		switch {
		case !m.Known:
			c.Reason += ". The machine could not be read now (" + m.Problem + "); there is nothing of attach's to take back from it"
		case !f.equal(rec.Prior):
			c.Reason += ". It is now " + f.String() + ": that change is not attach's, and it is left as it is"
		default:
			c.Reason += ". It is as it was"
		}
	case !m.Known:
		c.Blocked = true
		c.Reason = m.Problem + ". Whether attach's change is on this machine is not known; nothing was done to it"
	case m.State.Enabled != f.on():
		c.Blocked = true
		c.Reason = fmt.Sprintf("its configuration holds the feature as %s, and Talos reports it %s: the two do not agree, and nothing is decided on that", f, m.State)
	case rec == nil && !f.on():
		c.Reason = "the feature is off on this machine: there is nothing to remove"
	case rec == nil && f.isOurs():
		why := "there is no record of attach for this machine (attach by hand writes none)"
		if recordProblem != "" {
			why = "the record of attach cannot be used (" + recordProblem + ")"
		}
		c.Blocked = true
		c.Reason = "the feature is on exactly as attach writes it, and " + why + ": nothing proves that attach switched it on, and detach does not switch off what it cannot prove it switched on. If it is attach's, remove it by hand"
	case rec == nil && own.machine(m.Node.Name) != nil && own.machine(m.Node.Name).Wrote != WroteNothing:
		mine := own.machine(m.Node.Name)
		c.Reason = "the feature is on in a form attach does not write (it is " + f.String() + "). Your record file names this machine (before attach: " + mine.Prior.String() + "; attach wrote: " + fmt.Sprintf("%q", mine.Wrote) +
			") and the record in the cluster does not; the form is no longer attach's, so someone changed it since attach: left as it is"
	case rec == nil:
		c.Reason = "the feature is on in a form attach does not write (it is " + f.String() + "), and nothing says that attach had a part in it: left as it is"
	case f.equal(rec.Prior):
		c.Reason = "it is as it was before attach (" + f.String() + ")"
	case f.isOurs():
		restore, err := restoreChange(f, rec.Prior)
		switch {
		case err != nil:
			c.Blocked = true
			c.Reason = "the feature is on as attach writes it, and what the record says was there before cannot be written back (" + err.Error() + ")"
		case m.Minor == "" || !minorAtLeast(clientMinor, m.Minor):
			c.Blocked = true
			c.Reason = fmt.Sprintf("the feature is on as attach writes it, and the Talos client library at hand is version %q: the patch is made on your machine by that library, which must be of the line of this machine, Talos %s, or newer. Run detach again with a minosctl whose Talos library is of that line or newer (minosctl version says it); the record stays until then", clientVersion, m.Version)
		case !agreed:
			// Only the record in the cluster says that attach wrote this,
			// and what was there before. On that word alone detach deletes
			// nothing from a configuration and writes nothing into one.
			c.Blocked = true
			c.Reason = "the feature is on as attach writes it, and the record in the cluster says that attach wrote it over " + rec.Prior.String() + ". " +
				needsOwnersWord + ": " + disagreement + ". " + withoutOwnersWord
			if len(rec.Prior.Roles) > 0 || len(rec.Prior.Namespaces) > 0 {
				c.Reason += ". The roles and namespaces above are the word of the record in the cluster alone: write them into the configuration only if you know that the machine held them"
			}
		default:
			c.Remove, c.Restore = true, restore
			if m.Line == "" {
				c.Unverified = "Talos " + m.Version + " is not a line this minosctl was tried on (" + supportedLines() + "). Not verified: that this Talos holds the feature in a form known here, and that it accepts the patch. The form was read from the machine, and the result is read back after the patch"
			}
		}
	case !f.on():
		c.Reason = "the feature is off, though not as the record says it was before attach (it is " + f.String() + "; it was " + rec.Prior.String() + "): someone changed it since attach, and it is left as it is"
	default:
		c.Reason = "the feature is not as attach left it (it is " + f.String() + "): someone changed it since attach, and it is left as it is"
	}
	// The owner's file names the machine and a usable record in the cluster
	// does not: its entry was taken out, or the record is gone. Whoever
	// could do that must not get detach to clear away the rest.
	if mine := own.machine(m.Node.Name); rec == nil && recordProblem == "" && mine != nil && c.Blocked {
		c.OwnersOnly = true
		says := "Your record file names this machine (before attach: " + mine.Prior.String() + "; attach wrote: " + fmt.Sprintf("%q", mine.Wrote) +
			") and the record in the cluster does not: the machine was taken out of that record, or the record is gone. Detach changes a machine only where both say the same. Nothing was done to this machine, and the namespace " + Namespace +
			" stays. Look at the machine yourself, take the change back by hand if it is attach's, and run detach again"
		if m.Known && m.State.Enabled == f.on() && f.isOurs() {
			c.Reason = "the feature is on exactly as attach writes it. " + says
		} else {
			c.Reason += ". " + says
		}
	}
	return c
}

func supportedLines() string {
	var ls []string
	for _, l := range Lines {
		ls = append(ls, string(l))
	}
	return strings.Join(ls, " and ")
}

// unusableRecordStays is said where a record that cannot be used is left in
// the cluster: no run of detach will ever use it, so the way out is named.
func (a *Access) unusableRecordStays() string {
	return "it cannot be used, and a machine above may still hold what attach wrote. It may say what that machine was before attach: look at it and at the machine, then delete it yourself (" +
		a.command("delete", "configmaps.v1.", RecordConfigMap, "--namespace", Namespace) + ") and run detach again"
}

// ownersOnlyKeeps is why the namespace stays without a record in it.
const ownersOnlyKeeps = "a record file of yours names a machine that the record in the cluster does not, and that machine is not back as it was"

// stillLetsIn is said wherever the feature stays on and lets the agent's
// namespace in.
const stillLetsIn = "while it stays on, a Talos ServiceAccount in a namespace called " + Namespace + " is given " + TalosRole + ": whoever may create that namespace in this cluster can get it"

// recordFor returns what a record state says of a machine, and why there is
// nothing usable when the record is there and unusable.
func recordFor(st *recordState, name string) (*MachineRecord, string) {
	if st == nil {
		return nil, ""
	}
	return st.Record.machine(name), st.Problem
}

// BuildPlan reads the cluster and decides what detach would do. Only the
// control plane machines are asked through the Talos API, each on its own:
// a worker has no part in the feature (one that the record names as a control
// plane, or that shares a control plane's address, is asked too), and neither a node that is down nor
// a Talos line this version does not know keeps detach from removing its
// Kubernetes objects.
func (a *Access) BuildPlan(ctx context.Context) (*Plan, error) {
	if err := a.check(); err != nil {
		return nil, err
	}
	facts, err := a.readNodes(ctx, false)
	if err != nil {
		return nil, err
	}
	replaced, err := a.dropReplaced(ctx, facts)
	if err != nil {
		return nil, err
	}
	p := &Plan{Facts: facts, access: a, Replaced: replaced}

	ns, err := a.readNamespace(ctx)
	if err != nil {
		return nil, err
	}
	p.NamespaceExists, p.NamespaceTerminating = ns.Exists, ns.Terminating
	p.NotAttachs = ns.Exists && !ns.Labeled
	if p.NotAttachs {
		// Nothing in a namespace that is not attach's is attach's.
		p.Foreign = ns.Entries
	} else {
		p.Ours, p.Followers, p.Foreign = classify(ns.Entries)
		p.RecordEntry = recordEntry(ns.Entries)
	}

	st, err := a.readRecord(ctx)
	if err != nil {
		return nil, err
	}
	p.RecordExists, p.RecordProblem = st.Exists, st.Problem
	unlabeled := a.recordedWithoutLabel(ctx, facts, st)

	p.OtherTalosServiceAccounts, err = a.otherTalosServiceAccounts(ctx)
	if err != nil {
		return nil, err
	}
	clientMinor, clientVersion := a.clientMinor(ctx)
	present := map[string]bool{}
	ownersOnly := false
	for i := range facts.Nodes {
		n := &facts.Nodes[i]
		if !n.ControlPlane {
			continue
		}
		present[n.Name] = true
		m, err := a.readMachine(ctx, *n)
		if err != nil {
			return nil, err
		}
		n.Talos = m.Version
		if m.Line != "" && (facts.Line == "" || facts.Line == m.Line) {
			facts.Line = m.Line
		}
		facts.Access = append(facts.Access, m.State)
		facts.Features = append(facts.Features, m.Feature)
		rec, problem := recordFor(st, n.Name)
		c := decide(m, rec, a.OwnersRecord, problem, clientMinor, clientVersion)
		if p.NotAttachs && (c.Remove || c.Blocked) {
			c.Remove, c.Restore, c.Blocked = false, nil, true
			c.Reason = "the namespace " + Namespace + " is not attach's: detach changes nothing on the word of a record in it"
		}
		if c.Blocked && unlabeled[n.Name] {
			c.Reason += ". The Node has no control plane label, and the record names it. If the machine is no control plane of this cluster any more, remove its Node (kubectl delete node " + n.Name + ") and detach again"
		}
		p.Config = append(p.Config, c)
		p.RecordStays = p.RecordStays || (st.Exists && (c.needsRecord() || (c.Blocked && st.Record == nil)))
		ownersOnly = ownersOnly || c.OwnersOnly
	}
	if st.Record != nil {
		for _, m := range st.Record.Machines {
			if !present[m.Name] {
				p.RecordOrphans = append(p.RecordOrphans, m.Name)
			}
		}
	}

	switch {
	case !ns.Exists:
		p.NamespaceReason = "it does not exist"
	case !ns.Labeled:
		p.NamespaceReason = "it does not carry the label " + LabelPartOf + "=" + PartOf + ": attach did not create it, or the label was taken off it"
	case len(p.Foreign) > 0:
		p.NamespaceReason = "it holds objects that attach did not create"
	case p.RecordStays:
		p.NamespaceReason = "it holds the record of attach, which stays"
	case ownersOnly:
		p.NamespaceReason = ownersOnlyKeeps
	default:
		p.NamespaceRemove = true
	}

	outside, err := a.readOutside(ctx)
	if err != nil {
		return nil, err
	}
	p.Outside, p.OutsideForeign = classifyOutside(outside)

	clusterWide, err := a.readClusterWide(ctx)
	if err != nil {
		return nil, err
	}
	p.ClusterWide, p.ClusterWideForeign = classifyClusterWide(clusterWide)

	p.Remains, err = a.readRemains(ctx)
	if err != nil {
		return nil, err
	}
	return p, nil
}

// dropReplaced takes out of the facts a control plane Node whose machine was
// installed again under a worker's name, and returns what to say of each:
// a worker's Node has the same address, the machine there says that it is
// that worker, and its configuration does not hold the feature. A Node's
// label alone says nothing: a control plane that still lets the agent in is
// never dropped. Such a machine, one that does not answer, and one that gives
// any other name are left for readMachine.
func (a *Access) dropReplaced(ctx context.Context, f *Facts) ([]string, error) {
	workers := map[string]map[string]bool{}
	for _, n := range f.Nodes {
		if !n.ControlPlane && n.Address != "" {
			if workers[n.Address] == nil {
				workers[n.Address] = map[string]bool{}
			}
			workers[n.Address][n.Name] = true
		}
	}
	var kept []Node
	var said []string
	for _, n := range f.Nodes {
		if n.ControlPlane && len(workers[n.Address]) > 0 {
			name, _ := a.nodeName(ctx, n.Address)
			gone := workers[n.Address][name] && a.featureOff(ctx, n.Address)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if gone {
				said = append(said, fmt.Sprintf("The Node %s (%s) is of a machine that was installed again as %s: the machine says so, and the feature is off there. Nothing is done about it; kubectl delete node %s removes the old Node.", n.Name, n.Address, name, n.Name))
				continue
			}
		}
		kept = append(kept, n)
	}
	f.Nodes = kept
	if len(f.controlPlanes()) == 0 {
		return nil, errors.New("no control plane machine of this cluster answers under its own name: nothing says where the feature is. Nothing was changed")
	}
	return said, nil
}

// featureOff says that a machine's configuration was read and does not have
// the feature on.
func (a *Access) featureOff(ctx context.Context, address string) bool {
	ft, err := a.readFeature(ctx, address)
	return err == nil && !ft.on()
}

// recordedWithoutLabel makes a control plane of each Node that a record
// names, that has no control plane label now and whose machine is not known
// to have the feature off: whoever may change a Node can take the label off,
// and detach would leave that machine open without a word. It returns the
// names of those Nodes.
func (a *Access) recordedWithoutLabel(ctx context.Context, f *Facts, st *recordState) map[string]bool {
	put := map[string]bool{}
	for i := range f.Nodes {
		n := &f.Nodes[i]
		if n.ControlPlane || n.Address == "" || (st.Record.machine(n.Name) == nil && a.OwnersRecord.machine(n.Name) == nil) {
			continue
		}
		if !a.featureOff(ctx, n.Address) {
			n.ControlPlane, put[n.Name] = true, true
		}
	}
	return put
}

// clientMinor returns the minor line of the Talos client at hand, or
// nothing when it cannot be read, and its version as printed.
func (a *Access) clientMinor(ctx context.Context) (string, string) {
	v, err := a.clientVersion(ctx)
	if err != nil {
		return "", ""
	}
	return minorOf(v), v
}

// recordEntry returns the record of attach as it was listed among the
// objects of the namespace, or nil.
func recordEntry(entries []Entry) *Entry {
	for i := range entries {
		if entries[i].is(TheRecord) {
			return &entries[i]
		}
	}
	return nil
}

// classify sorts the objects of the namespace into ours, their followers
// and foreign ones. The record of attach is in none of the three: detach
// deals with it on its own, after the Talos configuration.
//
// Ours are the objects detach deletes, in the order in which it deletes
// them: those the inventory names, by kind and name, that are attach's by
// attach's mark as well (Entry.attachs), and no other. A name is necessary
// and not enough: once attach's own object is gone, anyone can create one
// under its name. A label is necessary and not enough either: anything in
// the cluster may carry the labels attach uses, and the hub's own chart
// carries one of them.
//
// Followers are, in this order: the ReplicaSets and pods Kubernetes made
// for the agent's Deployment (Entry.agentsOwn), whatever they say of their
// owner; the two objects of every namespace; and any other object that
// names an object of attach's, or one of these, as its owner. The last are
// waited for and never deleted: what an object says of its owner is the
// word of whoever wrote it.
//
// Everything else is foreign and never touched, whatever labels and
// whatever name it carries.
func classify(entries []Entry) (ours, followers, foreign []Entry) {
	taken := make([]bool, len(entries))
	for i, e := range entries {
		if e.is(TheRecord) {
			taken[i] = true
		}
	}
	talosAccount := talosAccountOf(entries)
	for _, o := range Objects {
		for i, e := range entries {
			if !taken[i] && e.attachs(o, talosAccount) {
				ours, taken[i] = append(ours, e), true
			}
		}
	}
	for _, kind := range []string{"ReplicaSet", "Pod"} {
		for i, e := range entries {
			if !taken[i] && e.agentsOwn() && e.Kind == kind {
				followers, taken[i] = append(followers, e), true
			}
		}
	}
	for i, e := range entries {
		if !taken[i] && e.everyNamespace() {
			followers, taken[i] = append(followers, e), true
		}
	}
	known := map[Owner]bool{}
	for _, e := range ours {
		known[Owner{e.Kind, e.Name}] = true
	}
	for _, e := range followers {
		if e.agentsOwn() {
			known[Owner{e.Kind, e.Name}] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for i, e := range entries {
			if taken[i] {
				continue
			}
			for _, o := range e.Owners {
				if known[o] {
					followers, taken[i] = append(followers, e), true
					known[Owner{e.Kind, e.Name}] = true
					changed = true
					break
				}
			}
		}
	}
	for i, e := range entries {
		if !taken[i] {
			foreign = append(foreign, e)
		}
	}
	return ours, followers, foreign
}

// dependent reports whether a follower is neither the agent's own nor one of
// every namespace: it is there because of what it says of its owner.
func dependent(e Entry) bool { return !e.agentsOwn() && !e.everyNamespace() }

// dependents returns the followers among entries that are there because of
// what they say of their owner.
func dependents(entries []Entry) []Entry {
	_, followers, _ := classify(entries)
	var out []Entry
	for _, f := range followers {
		if dependent(f) {
			out = append(out, f)
		}
	}
	return out
}

// FoundAttach says that the plan found something of attach's in the cluster:
// its namespace, its record, an object outside the namespace, or a machine
// whose configuration detach puts back. Without any, detach has nothing to
// do there.
func (p *Plan) FoundAttach() bool {
	return p.NamespaceExists || p.RecordExists || len(p.Outside) > 0 || len(p.ClusterWide) > 0 || slices.ContainsFunc(p.Config, func(c NodeConfig) bool { return c.Remove })
}

// Notices returns what a reader of a detach that ended well must still
// see, when the plan itself is not shown: a machine on a Talos line this
// version was not tried on, a machine that keeps the feature on with the
// agent's namespace let in, a machine the record names and the cluster no
// longer has.
func (p *Plan) Notices() []string {
	var out []string
	for _, c := range p.Config {
		if c.Remove && c.Unverified != "" {
			out = append(out, c.label()+": "+c.Unverified+".")
		}
		if !c.Remove && c.Feature.allowsUs() {
			out = append(out, c.label()+": the Talos configuration was left as it is ("+c.Reason+"); "+stillLetsIn+".")
		}
	}
	out = append(out, p.Replaced...)
	for _, name := range p.RecordOrphans {
		out = append(out, fmt.Sprintf("The record names %q, which is not a control plane machine of this cluster now: nothing was done about it.", name))
	}
	return out
}

// Print writes the plan for a reader. With dryRun it says "would".
func (p *Plan) Print(w io.Writer, dryRun bool) {
	will, put := "Removing", "putting it back"
	if dryRun {
		will, put = "Would remove", "would put it back"
	}
	cp := 0
	for _, n := range p.Facts.Nodes {
		if n.ControlPlane {
			cp++
		}
	}
	fmt.Fprintf(w, "Cluster: %d nodes, %d of them control plane.\n\n", len(p.Facts.Nodes), cp)

	if p.NotAttachs {
		fmt.Fprintf(w, "THE NAMESPACE %s IS NOT ATTACH'S: it does not carry the label %s=%s. Attach did not create it, or the\n", Namespace, LabelPartOf, PartOf)
		fmt.Fprintln(w, "label was taken off it. Detach removes nothing from it and changes no Talos configuration; without --dry-run")
		fmt.Fprintln(w, "it stops before it changes anything, and says what can be done.")
		fmt.Fprintln(w)
	}
	fmt.Fprintf(w, "%s (created by attach, or by Talos for the agent):\n", will)
	if len(p.Ours) == 0 {
		fmt.Fprintln(w, "  nothing: no object of the attach inventory is in the cluster")
	}
	removes, removed := "detach removes", "when it deletes the object"
	if dryRun {
		removes, removed = "detach would remove", "when it deleted the object"
	}
	// Everything in the namespace, by kind and name: "nothing owns it" is
	// said of a ReplicaSet or a pod only when no object it names as its
	// owner is there at all, attach's or not.
	present := map[Owner]bool{}
	for _, e := range append(append(append([]Entry{}, p.Ours...), p.Followers...), p.Foreign...) {
		present[Owner{e.Kind, e.Name}] = true
	}
	// What holds an object back is said under its line: a delete of an
	// object with a finalizer does not end until someone removes it.
	notes := func(e Entry) {
		holding, collector := e.heldBy()
		if e.Terminating {
			fmt.Fprintln(w, "      is already being deleted, and is still there")
		}
		if e.agentsOwn() {
			owned := false
			for _, o := range e.Owners {
				owned = owned || present[o]
			}
			if !owned {
				fmt.Fprintln(w, "      NOTHING IN THE NAMESPACE OWNS IT: it does not go with the agent's Deployment. It is the agent's all the")
				fmt.Fprintln(w, "      same, by its name and its labels; detach deletes it itself and waits until it is gone")
			}
		}
		switch {
		case len(holding) == 0:
		case e.named():
			fmt.Fprintf(w, "      CARRIES THE FINALIZER %s: %s it from this object %s. Attach did not put it there. The\n", shown(holding), removes, removed)
			fmt.Fprintln(w, "      inventory names this object and attach owns it; whoever may update it can put a finalizer on it,")
			fmt.Fprintln(w, "      and so can the agent on the two Secrets and the Lease it writes into")
		case e.agentsOwn():
			fmt.Fprintf(w, "      CARRIES THE FINALIZER %s: detach removes no finalizer from a ReplicaSet or a pod. While it is\n", shown(holding))
			fmt.Fprintln(w, "      there the object stays, detach reports that the agent may be running, and ends with an error")
		default:
			fmt.Fprintf(w, "      CARRIES THE FINALIZER %s: the inventory does not name this object, and detach removes no\n", shown(holding))
			fmt.Fprintf(w, "      finalizer from it. While the finalizer is there the object stays: detach waits %s for it, then keeps\n", waitFor)
			fmt.Fprintln(w, "      the namespace, says so and ends with an error")
		}
		if len(collector) > 0 {
			fmt.Fprintf(w, "      carries %s, which Kubernetes's garbage collector sets and removes itself: left to it\n", shown(collector))
		}
	}
	for _, e := range p.Ours {
		fmt.Fprintf(w, "  %s\n", e.ref())
		notes(e)
	}
	section := func(title string, is func(Entry) bool) {
		first := true
		for _, e := range p.Followers {
			if !is(e) {
				continue
			}
			if first {
				fmt.Fprintf(w, "\n%s\n", title)
				first = false
			}
			fmt.Fprintf(w, "  %s\n", e.ref())
			notes(e)
		}
	}
	section("Going with them (the ReplicaSets and pods of the agent, known by the names Kubernetes makes for attach's\nDeployment and by the labels of the agent's pods: deleted after the Deployment, and waited for):", Entry.agentsOwn)
	section("Going with the namespace (made by Kubernetes in every namespace):", Entry.everyNamespace)
	section(fmt.Sprintf("Not deleted by detach, and waited for, at most %s (each names an object above as its owner: Kubernetes\nremoves it with that object):", waitFor), dependent)
	if len(p.Foreign) > 0 {
		fmt.Fprintln(w, "\nNot created by attach, left alone:")
		for _, e := range p.Foreign {
			note := ""
			if !p.NotAttachs {
				note = e.notAttachsNote()
			}
			fmt.Fprintf(w, "  %s%s\n", e.ref(), note)
		}
	}
	if !p.NotAttachs {
		p.printOutside(w, dryRun)
		p.printClusterWide(w, dryRun)
	}

	fmt.Fprintln(w, "\nTalos configuration of the control plane machines (attach switches on \"Talos API access from")
	fmt.Fprintln(w, "Kubernetes\": on Talos 1.13 with the field machine.features.kubernetesTalosAPIAccess, on Talos 1.14")
	fmt.Fprintln(w, "with the document KubeTalosAPIAccessConfig; its record says what each machine held before):")
	switch {
	case !p.RecordExists:
		fmt.Fprintf(w, "  No record of attach (%s) is in the cluster: \"attach --apply\" did not run here, or the\n", TheRecord.ref())
		fmt.Fprintln(w, "  record is gone. Without it detach changes no Talos configuration.")
	case p.RecordProblem != "":
		fmt.Fprintf(w, "  The record of attach (%s) is in the cluster and cannot be used: %s.\n", TheRecord.ref(), p.RecordProblem)
		fmt.Fprintln(w, "  Without it detach changes no Talos configuration.")
	case p.access != nil && p.access.OwnersRecord != nil:
		fmt.Fprintf(w, "  The record of attach (%s) is in the cluster, and your own copy of it was given with --record-file:\n", TheRecord.ref())
		fmt.Fprintln(w, "  a machine is changed back only where the two say the same of it.")
	default:
		fmt.Fprintf(w, "  The record of attach (%s) is in the cluster. Your own copy of it was not given (--record-file,\n", TheRecord.ref())
		fmt.Fprintf(w, "  the file %s that \"attach --apply\" wrote): on the word of the record in the cluster alone,\n", FileRecord)
		fmt.Fprintln(w, "  detach changes no Talos configuration.")
	}
	for _, line := range p.Replaced {
		fmt.Fprintln(w, "  "+line)
	}
	for _, name := range p.RecordOrphans {
		fmt.Fprintf(w, "  The record names %q, which is not a control plane machine of this cluster now: nothing is done about it.\n", name)
	}
	blocked := false
	for _, c := range p.Config {
		switch {
		case c.Remove:
			fmt.Fprintf(w, "  %s: %s to what it was before attach, without a reboot\n", c.label(), put)
			fmt.Fprintf(w, "    now: %s\n    before attach: %s\n", c.Feature, c.Recorded.Prior)
			if c.Unverified != "" {
				fmt.Fprintf(w, "    %s\n", c.Unverified)
			}
		case c.Blocked:
			blocked = true
			fmt.Fprintf(w, "  %s: NOT CHANGED BACK by this command: %s\n", c.label(), c.Reason)
		default:
			fmt.Fprintf(w, "  %s: not changed: %s\n", c.label(), c.Reason)
		}
		if !c.Remove && c.Feature.allowsUs() {
			fmt.Fprintf(w, "    %s\n", stillLetsIn)
		}
		if c.unproven() {
			blocked = true // the patch is printed
			fmt.Fprintf(w, "    %s\n", unprovenLeft)
		}
	}
	if len(p.OtherTalosServiceAccounts) > 0 {
		fmt.Fprintf(w, "  Talos ServiceAccounts that are not attach's: %s. Talos serves one only where the feature\n", strings.Join(p.OtherTalosServiceAccounts, ", "))
		fmt.Fprintln(w, "  lets its namespace in; what attach writes lets in "+Namespace+" alone.")
	}
	if blocked {
		fmt.Fprintf(w, "\n%s", ByHandPatches)
	}

	fmt.Fprintln(w)
	switch {
	case !p.RecordExists:
	case p.RecordStays && p.RecordProblem != "":
		fmt.Fprintf(w, "The record of attach (%s) stays: %s\n", TheRecord.ref(), p.access.unusableRecordStays())
	case p.RecordStays:
		fmt.Fprintf(w, "The record of attach (%s) stays: a machine above is not back as it was, and a second run needs it.\n", TheRecord.ref())
	default:
		fmt.Fprintf(w, "%s the record of attach (%s), after the Talos configuration.\n", will, TheRecord.ref())
	}
	if p.RecordEntry != nil {
		notes(*p.RecordEntry)
	}
	if p.NamespaceTerminating {
		fmt.Fprintf(w, "The namespace %s is already being deleted, and is still there: something in it does not go.\n", Namespace)
	}
	switch {
	case p.NamespaceRemove:
		fmt.Fprintf(w, "%s the namespace %s.\n", will, Namespace)
	case !p.NamespaceExists:
		fmt.Fprintf(w, "The namespace %s does not exist.\n", Namespace)
	default:
		fmt.Fprintf(w, "The namespace %s stays: %s.\n", Namespace, p.NamespaceReason)
		if !p.NotAttachs && len(p.Foreign) > 0 {
			fmt.Fprintln(w, "While it stays, detach is not done: it removes what is attach's, ends with an error, and says what can be")
			fmt.Fprintln(w, "done about the namespace.")
		}
	}

	fmt.Fprintln(w, "\nStays after detach (created by Talos when the feature is on; Talos never removes it):")
	for _, r := range p.Remains {
		state := "not in the cluster"
		if r.Present {
			state = "in the cluster, stays"
		}
		fmt.Fprintf(w, "  %s: %s\n", r.What, state)
	}
	fmt.Fprintln(w, "  the stored configuration file of a control plane machine is rewritten by any change through")
	fmt.Fprintln(w, "  the Talos API: comments in it are gone. The configuration itself is unchanged.")
	fmt.Fprintln(w, "  A copy of the agent's Talos certificate can make credentials that last much longer, a year-long")
	fmt.Fprintln(w, "  Kubernetes admin certificate among them, until it expires (at most six hours after it was")
	fmt.Fprintln(w, "  issued): if a copy may have been taken, treat the cluster as compromised (SECURITY.md).")
	fmt.Fprintln(w, "  Do not delete the CustomResourceDefinition by hand: Talos creates it once and never again,")
	fmt.Fprintln(w, "  and without it the feature cannot be used, by attach or by anything else.")
}

// Timing of the waits; tests shorten it.
var (
	pollEvery = 2 * time.Second
	waitFor   = 2 * time.Minute
)

// unreadError is a read in a wait that gave nothing: the wait goes on.
type unreadError struct{ what string }

func (e *unreadError) Error() string { return e.what }

// poll calls done until it reports true, fails, or the wait is over. A read
// that failed (a tool's error, an unreadError) is made again until then: the
// wait follows a change, and one missed answer says nothing of it. Any other
// error is what done found, and ends the wait.
func poll(ctx context.Context, what string, done func() (bool, error)) error {
	deadline := time.Now().Add(waitFor)
	for {
		ok, err := done()
		var failed *ToolError
		var unread *unreadError
		if err != nil && (ctx.Err() != nil || !errors.As(err, &failed) && !errors.As(err, &unread)) {
			return err
		}
		if err == nil && ok {
			return nil
		}
		if time.Now().After(deadline) {
			if err != nil {
				return fmt.Errorf("gave up after %s waiting until %s: the last read failed: %w", waitFor, what, err)
			}
			return fmt.Errorf("gave up after %s waiting until %s", waitFor, what)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollEvery):
		}
	}
}

// askDelete asks the API server to delete one object, by its kind, its name
// and the namespace of attach, and does not wait for it. The agent's
// Deployment is deleted in the foreground: it goes only when its pods are
// gone. It asks for nothing when the namespace does not carry the label of
// attach at that moment (stillAttachs).
func (a *Access) askDelete(ctx context.Context, e Entry) error {
	t, err := target(e)
	if err != nil {
		return err
	}
	args := append(append([]string{"delete"}, t...), "--ignore-not-found", "--wait=false")
	if e.is(Objects[0]) {
		args = append(args, "--cascade=foreground")
	}
	if err := a.stillAttachs(ctx); err != nil {
		return err
	}
	_, err = a.kubectl(ctx, nil, args...)
	return err
}

// maxFollowerDeletes bounds how many ReplicaSets and pods of the agent one
// run of detach asks the cluster to delete. Attach's Deployment makes two
// pods (three for a moment while it rolls out), and Kubernetes keeps at most ten ReplicaSets of earlier revisions
// besides the current one: a run that has asked for this many deletes and
// still finds another is not removing what attach left, it is deleting what
// something makes again.
const maxFollowerDeletes = 32

// errFollowerBound ends the wait for the agent's ReplicaSets and pods when
// that bound is reached.
var errFollowerBound = fmt.Errorf("detach asked for the delete of %d ReplicaSets and pods of the agent in this run, which is its bound, and another is there that it did not ask for: something in the cluster makes them again, or more of them are there than attach's Deployment makes. Detach deletes no further one in this run", maxFollowerDeletes)

// unfinalizeTries bounds how often unhold takes finalizers off one object.
const unfinalizeTries = 3

// removeObject deletes one object of attach and waits until it is gone, in
// this order:
//
//  1. It asks for the delete, and does not wait.
//  2. From an object the inventory names it then removes the finalizers that
//     hold it, as the object carries them now, and says which. Attach owns
//     these objects outright; no program of the owner has a reason to be
//     asked before one of them goes, and the agent, which may update three
//     of them, can put a finalizer there. The API server lets nobody add a
//     finalizer to an object that is being deleted, so none comes back
//     after this. Nothing else of the object is read or changed, and no
//     finalizer is ever removed from any other object.
//  3. It waits until the object is gone. It does not wait for an object
//     that a finalizer holds which detach does not remove.
func (a *Access) removeObject(ctx context.Context, e Entry, w io.Writer) error {
	if err := a.askDelete(ctx, e); err != nil {
		return err
	}
	if err := a.unhold(ctx, e, w); err != nil {
		return err
	}
	return poll(ctx, "it is gone", func() (bool, error) {
		now, err := a.readObject(ctx, e)
		if err != nil || now == nil {
			return err == nil, err
		}
		if holding, _ := now.heldBy(); len(holding) > 0 {
			return false, fmt.Errorf("it carries the finalizer %s, which detach does not remove from an object the inventory does not name: its delete does not end while the finalizer is there", shown(holding))
		}
		return false, nil
	})
}

// agentLeft returns what is left of the running agent among the objects of
// the namespace: its Deployment, unless it is being deleted, and every
// ReplicaSet and pod of the agent's own (Entry.agentsOwn), whoever they say
// owns them. A
// Deployment that is being deleted starts no pod any more; it can stay for
// a while after its pods are gone, when it waits for another object that
// names it as its owner, and no agent runs then.
func agentLeft(entries []Entry) []Entry {
	ours, followers, _ := classify(entries)
	var left []Entry
	for _, e := range ours {
		if e.is(Objects[0]) && !e.Terminating {
			left = append(left, e)
		}
	}
	for _, f := range followers {
		if f.agentsOwn() {
			left = append(left, f)
		}
	}
	return left
}

// oursLeft returns every object of attach that is still in the namespace:
// the objects detach deletes, the ReplicaSets and pods of the agent, and
// the record when it was to go.
func oursLeft(entries []Entry, withRecord bool) []Entry {
	ours, followers, _ := classify(entries)
	left := append([]Entry(nil), ours...)
	for _, f := range followers {
		if f.agentsOwn() {
			left = append(left, f)
		}
	}
	if r := recordEntry(entries); r != nil && withRecord {
		left = append(left, *r)
	}
	return left
}

// whyThere says, for a ReplicaSet or a pod of the agent that did not go,
// what keeps it.
func whyThere(e Entry) string {
	holding, _ := e.heldBy()
	switch {
	case len(holding) > 0 && e.Terminating:
		return "it is being deleted, and the finalizer " + shown(holding) + " holds it: detach removes no finalizer from a ReplicaSet or a pod"
	case len(holding) > 0:
		return "it is not being deleted, and carries the finalizer " + shown(holding)
	case e.Terminating && e.Kind == "Pod":
		return "it is being deleted and no finalizer holds it: its node has not said that its containers have stopped. A node that does not answer never says so"
	case e.Terminating:
		return "it is being deleted, and is still there"
	}
	return "it is not being deleted"
}

// sameObject reports whether two entries are the same object by kind and
// name.
func sameObject(x, y Entry) bool {
	return x.APIVersion == y.APIVersion && x.Kind == y.Kind && x.Name == y.Name
}

// Detach carries out the plan built just before it, in this order:
//
//  0. The namespace is read again. If it does not carry the label of attach,
//     detach stops here and has changed nothing.
//  1. The agent's Deployment is deleted, then every ReplicaSet and pod that
//     Kubernetes made for it (Entry.agentsOwn), whether or not something
//     still owns it, and they are waited for: no agent runs while its
//     rights and the Talos feature are taken away. Detach asks for at most
//     maxFollowerDeletes such deletes in one run.
//  2. The manage mode's objects outside the namespace (ClusterWide) are
//     deleted, the bindings first. Then the other objects of attach are
//     deleted one by one, its Talos certificate first, its identity last;
//     the namespace is read again for this, after the agent is gone. Then
//     attach's Role and RoleBinding in kube-system (Outside). Only what the
//     inventory names is deleted, and only with attach's mark: an object
//     that merely carries the label attach uses, or merely has a name of
//     the inventory, is not attach's, and is left. The objects outside the
//     namespace are deleted also when the namespace is gone already.
//  3. The Talos configuration of every control plane machine is put back
//     to what the record says, where the machine still holds what attach
//     wrote.
//  4. The record is removed, and the namespace if nothing is left in it.
//     Objects that named one of attach's as their owner are waited for
//     first, for a bounded time: Kubernetes removes them, detach never does.
//
// The label of the namespace is read again immediately before every step
// that changes something: a delete, a finalizer taken off, a patch of a
// machine. Once it is seen gone, or cannot be read, detach changes nothing
// further, neither an object nor a machine, and ends with an error.
//
// Every object is deleted by its kind, out of a fixed list, its name and
// the namespace of attach; first the delete is asked for, then finalizers
// are removed from an object the inventory names, then it is waited for.
//
// It reports each step to w. A step that fails for one object does not stop
// the next: an object whose delete does not end is said, left, and listed
// at the end. Above all, step 3 is reached whatever happened before it:
// putting the configuration back is what ends the agent's Talos role, and
// it is the more urgent the less of the agent could be removed. If the
// agent itself could not be removed, detach says so in capitals and still
// takes away its Talos certificate, its Roles and the Talos feature: an
// agent left running with os:admin for good is the worse outcome, and what
// it holds then is a certificate that Talos stops renewing and that expires
// within six hours.
//
// A machine that refuses its patch, or does not hold the result, is named
// with the patch to apply by hand, and the next machine is dealt with all
// the same. The step ends early only when the namespace is no longer
// attach's, the record cannot be read, a machine turns out to be another
// cluster's or ctx ends; the machines it did not come to are named then.
//
// The record, and the namespace with it, stay while a machine the record
// names could not be put back: a second run needs them. The namespace also
// stays while an object of attach is still in it, and while anything that
// is not attach's is in it.
//
// It returns nil only when the namespace attach created is gone, or was
// not there, and every machine was dealt with. It returns a
// *ForeignNamespaceError when it stopped at step 0, a *ConfigLeftError when
// the configuration of some control plane machine was not put back, an
// *ObjectsLeftError when objects of attach are still there, a
// *NamespaceLeftError when the namespace stays for another reason (objects
// that are not attach's, a dependent object that did not go, the label
// taken off on the way), an *OutsideLeftError or a *ClusterWideLeftError
// when an object of attach outside the namespace is still there, and
// those that are true joined.
func (a *Access) Detach(ctx context.Context, p *Plan, w io.Writer) error {
	if err := a.check(); err != nil {
		return err
	}
	// 0. Whose namespace it is, now.
	start, err := a.readNamespace(ctx)
	if err != nil {
		return fmt.Errorf("the namespace %s could not be read, and nothing was changed: %w", Namespace, err)
	}
	if start.Exists && !start.Labeled {
		return &ForeignNamespaceError{access: a}
	}
	exists := start.Exists

	// What goes wrong with one object on the way is said and does not stop
	// the run; the end looks at what is still there.
	read := func() []Entry {
		now, err := a.readNamespace(ctx)
		if err != nil {
			fmt.Fprintf(w, "COULD NOT read what is in the namespace %s now (%v): going on with what was listed before\n", Namespace, err)
			return nil
		}
		return now.Entries
	}
	// halt is set once the namespace is seen without the label of attach,
	// or the label cannot be read: every step after that is skipped.
	var halt *notAttachsNow
	halted := func(err error) bool {
		var n *notAttachsNow
		if !errors.As(err, &n) {
			return false
		}
		if halt == nil {
			halt = n
			fmt.Fprintf(w, "STOPPED: %v. Nothing further is changed: no object, and no Talos configuration\n", n)
		}
		return true
	}
	// Objects that name one of attach's as their owner, as they are seen
	// while that owner is still there: Kubernetes removes them after it,
	// and the end waits for them.
	var awaited []Entry
	await := func(entries []Entry) {
		for _, d := range dependents(entries) {
			seen := false
			for _, x := range awaited {
				seen = seen || sameObject(x, d)
			}
			if !seen {
				awaited = append(awaited, d)
			}
		}
	}
	await(start.Entries)

	// 1. The agent first.
	if exists {
		ours, _, _ := classify(start.Entries)
		var deployment *Entry // the Deployment, when its delete was asked for
		for _, e := range ours {
			e := e
			if !e.is(Objects[0]) {
				continue
			}
			// A Deployment that is already being deleted, with nothing of
			// someone's holding it, waits for an object that names it as
			// its owner: asking again would change nothing. Step 2 deals
			// with that object.
			if holding, _ := e.heldBy(); e.Terminating && len(holding) == 0 {
				fmt.Fprintf(w, "%s is already being deleted\n", e.ref())
				continue
			}
			// Not waited for here: it goes when its pods are gone, and they
			// are waited for below.
			if err := a.askDelete(ctx, e); halted(err) {
				break
			} else if err != nil {
				fmt.Fprintf(w, "COULD NOT remove %s: %v. Going on\n", e.ref(), err)
				continue
			}
			if err := a.unhold(ctx, e, w); halted(err) {
				break
			} else if err != nil {
				fmt.Fprintf(w, "COULD NOT remove %s: %v. Going on\n", e.ref(), err)
				continue
			}
			deployment = &e
		}
		// The ReplicaSets and pods of the agent are known by the shape of
		// their names and by their labels. Kubernetes deletes them with the
		// Deployment; detach asks for each itself as well, so that one that
		// nothing owns any more goes too. Each is asked for once, and no
		// more than maxFollowerDeletes of them in a run.
		asked := map[Owner]bool{}
		var left, last []Entry
		var err error
		if halt == nil {
			err = poll(ctx, "the agent's Deployment is gone or going, and its ReplicaSets and pods are gone", func() (bool, error) {
				now, err := a.readNamespace(ctx)
				if err != nil {
					return false, err
				}
				if now.Exists && !now.Labeled {
					return false, &notAttachsNow{}
				}
				await(now.Entries)
				left, last = agentLeft(now.Entries), now.Entries
				live := false // a Deployment that is not going makes new pods
				for _, e := range left {
					live = live || e.is(Objects[0])
				}
				for _, e := range left {
					if key := (Owner{e.Kind, e.Name}); e.agentsOwn() && !live && !e.Terminating && !asked[key] {
						if len(asked) >= maxFollowerDeletes {
							return false, errFollowerBound
						}
						asked[key] = true
						var n *notAttachsNow
						if err := a.askDelete(ctx, e); errors.As(err, &n) {
							return false, err
						} else if err != nil {
							fmt.Fprintf(w, "COULD NOT remove %s: %v. Going on\n", e.ref(), err)
						}
					}
				}
				return len(left) == 0, nil
			})
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if halted(err) || halt != nil {
			// Said once, above; what is left of the agent is said at the end.
		} else if err != nil {
			// Said where it is read also when the rest is not shown: it is
			// true after a detach that ends well.
			n := a.notices(w)
			fmt.Fprintf(n, "THE AGENT MAY STILL BE RUNNING: %v.\n", err)
			for _, e := range left {
				if e.agentsOwn() {
					fmt.Fprintf(n, "  still there: %s: %s\n", e.ref(), whyThere(e))
				} else {
					fmt.Fprintf(n, "  still there: %s%s\n", e.ref(), held(e))
				}
			}
			fmt.Fprintln(n, "  Detach goes on all the same and takes away what the agent works with: its Talos certificate, its")
			fmt.Fprintln(n, "  Roles, and the Talos feature that issues the certificate. A copy of the certificate that a pod still")
			fmt.Fprintln(n, "  holds can make credentials that last much longer, until it expires (at most six hours after it was")
			fmt.Fprintln(n, "  issued): treat the cluster as compromised (SECURITY.md).")
		} else if deployment != nil {
			gone := true
			for _, e := range last {
				gone = gone && !e.is(Objects[0])
			}
			if gone {
				fmt.Fprintf(w, "removed %s\n", deployment.ref())
			} else {
				fmt.Fprintf(w, "%s is being deleted, and its ReplicaSets and pods are gone\n", deployment.ref())
			}
		}
	}

	// 2a. The manage mode's ClusterRole and ClusterRoleBinding, and its Role
	// and RoleBinding in kube-system, by kind and name and with attach's
	// mark, the bindings first. They are not in attach's namespace, and are
	// removed also when the namespace is gone already. They go before the
	// namespace's objects: no binding of theirs outlives the ServiceAccount
	// it names, for an account of that name made later to inherit.
	var clusterWideLeft *ClusterWideLeftError
	var clusterWideUnread error
	if halt == nil && !(start.Exists && !start.Labeled) {
		var err error
		if clusterWideLeft, err = a.detachClusterWide(ctx, w, halted); err != nil {
			clusterWideUnread = errClusterWideUnread
		}
	}

	// 2. The rest, as the namespace holds it now: what the inventory names,
	// and nothing else.
	if exists && halt == nil {
		now := read()
		if now == nil {
			now = start.Entries
		}
		await(now)
		rest, _, _ := classify(now)
		for _, e := range rest {
			if e.is(Objects[0]) {
				continue // dealt with above; what is left of it is said at the end
			}
			if err := a.removeObject(ctx, e, w); halted(err) {
				break
			} else if err != nil {
				fmt.Fprintf(w, "COULD NOT remove %s: %v. Going on\n", e.ref(), err)
				continue
			}
			fmt.Fprintf(w, "removed %s\n", e.ref())
		}
	}

	// 2b. Attach's Role and RoleBinding in kube-system, by kind and name and
	// with attach's mark. They do not go with the namespace, and are
	// removed also when the namespace is gone already.
	var outsideLeft *OutsideLeftError
	var outsideUnread error
	if halt == nil && !(start.Exists && !start.Labeled) {
		var err error
		if outsideLeft, err = a.detachOutside(ctx, w, halted); err != nil {
			outsideUnread = errOutsideUnread
		}
	}

	// 3. The Talos configuration. Objects were deleted and minutes may have
	// passed since the plan was built: the record and each machine are read
	// again immediately before the machine's configuration is changed. What
	// is there now decides.
	var left []string
	waiting := 0      // how many of left may run a change they do not keep
	var stopped error // what ended this step early; the record stays then
	recordStays := false
	keepNamespace := false // a machine only the owner's file names is left
	st := &recordState{}
	if halt == nil {
		var err error
		if st, err = a.readRecord(ctx); err != nil {
			stopped = fmt.Errorf("the record of attach could not be read, and no Talos configuration was changed: %w", err)
			st = &recordState{}
			recordStays = true
		}
	}
	clientMinor, clientVersion := a.clientMinor(ctx)
	// putBack deals with one machine, and reports whether nothing may be done
	// about the machines after it either: the namespace is not attach's any
	// more, or the machine belongs to another cluster. A machine that
	// refuses its patch does not keep detach from the next one.
	wrong := false // a machine turned out to be another cluster's: no patch is printed
	putBack := func(planned NodeConfig) (stop bool) {
		node := Node{Name: planned.Name, Address: planned.Node, ControlPlane: true}
		m, err := a.readMachine(ctx, node)
		if err != nil {
			stopped, recordStays, wrong = err, true, true
			return true
		}
		rec, problem := recordFor(st, node.Name)
		c := decide(m, rec, a.OwnersRecord, problem, clientMinor, clientVersion)
		if !c.Remove {
			if c.Blocked {
				left = append(left, c.label()+": "+c.Reason)
				recordStays = recordStays || (st.Exists && (c.needsRecord() || st.Record == nil))
				keepNamespace = keepNamespace || c.OwnersOnly
				fmt.Fprintf(w, "DID NOT change back the Talos configuration of %s: %s\n", c.label(), c.Reason)
			} else {
				fmt.Fprintf(w, "left the Talos configuration of %s: %s\n", c.label(), c.Reason)
			}
			if c.Feature.allowsUs() {
				fmt.Fprintf(w, "  %s\n", stillLetsIn)
			}
			if c.unproven() {
				fmt.Fprintf(w, "  %s\n", unprovenLeft)
			}
			return false
		}
		if c.Unverified != "" {
			fmt.Fprintf(w, "%s: %s\n", c.label(), c.Unverified)
		}
		// The record that says what to write is an object of the namespace:
		// it is acted on only while the namespace is attach's.
		if halted(a.stillAttachs(ctx)) {
			return true
		}
		err = a.applyChange(ctx, c.Node, c.Restore)
		if err == nil {
			err = a.waitFeature(ctx, node, c.Restore.To)
		}
		if err != nil {
			// The patch failed, or its result is not what the record says:
			// the record has to stay.
			recordStays = true
			left = append(left, fmt.Sprintf("%s: %v. The record of attach stays in the cluster: run detach again", c.label(), err))
			fmt.Fprintf(w, "COULD NOT put back the Talos configuration of %s: %v. Going on\n", c.label(), err)
			var changed *featureChangedError
			var notKept *NotKeptError
			// The patch is for what was there before; by hand it would keep a
			// change on trial just the same.
			if errors.As(err, &notKept) {
				waiting++
			} else if !errors.As(err, &changed) {
				fmt.Fprint(w, c.byHand())
			}
			return false
		}
		fmt.Fprintf(w, "put the Talos configuration of %s back to what it was before attach (%s), without a reboot\n", c.label(), c.Restore.To)
		return false
	}
	for i, planned := range p.Config {
		if stopped == nil && ctx.Err() != nil {
			stopped, recordStays = ctx.Err(), true
		}
		if stopped == nil && halt == nil && !putBack(planned) {
			continue
		}
		// Every machine this run did not come to is named.
		for _, c := range p.Config[i:] {
			if !c.Remove && !c.Blocked {
				continue
			}
			fmt.Fprintf(w, "DID NOT come to the Talos configuration of %s: detach stopped before it\n", c.label())
			if wrong {
				continue
			}
			if c.Remove {
				fmt.Fprint(w, c.byHand())
			}
			if halt == nil || halt.unread != nil {
				left = append(left, c.label()+": detach stopped before it")
			}
		}
		break
	}
	if stopped != nil {
		fmt.Fprintf(w, "STOPPED at the Talos configuration: %v\n", stopped)
	}

	// 4. The record, then the namespace.
	if halt != nil {
		recordStays = true
	}
	if st.Exists && halt == nil {
		switch {
		case stopped != nil:
			fmt.Fprintf(w, "left the record of attach (%s): the Talos configuration is not done\n", TheRecord.ref())
		case recordStays && st.Record == nil:
			fmt.Fprintf(w, "left the record of attach (%s): %s\n", TheRecord.ref(), a.unusableRecordStays())
		case recordStays:
			fmt.Fprintf(w, "left the record of attach (%s): a machine above is not back as it was, and a second run needs it\n", TheRecord.ref())
		default:
			e := Entry{APIVersion: TheRecord.APIVersion, Kind: TheRecord.Kind, Name: TheRecord.Name}
			if err := a.removeObject(ctx, e, w); halted(err) {
				recordStays = true
			} else if err != nil {
				fmt.Fprintf(w, "COULD NOT remove the record of attach (%s): %v. Going on\n", TheRecord.ref(), err)
			} else {
				fmt.Fprintf(w, "removed the record of attach (%s)\n", TheRecord.ref())
			}
		}
	}

	var objects *ObjectsLeftError
	var kept *NamespaceLeftError
	var atTheEnd error // what kept the end from being looked at or finished
	if exists && halt == nil {
		// Look again: what is in the namespace now decides whether it
		// goes, not what was there a minute ago. Something that is on its
		// way out is waited for first.
		var now *namespaceState // the last time it could be read
		var stays, pending []Entry
		look := func() (bool, error) {
			st, err := a.readNamespace(ctx)
			if err != nil {
				return false, err
			}
			now, stays, pending = st, oursLeft(st.Entries, !recordStays), nil
			// Waited for: an object of attach that is being deleted and
			// that no finalizer of someone's holds. One that is not being
			// deleted, or is held, does not go by waiting.
			for _, e := range stays {
				if holding, _ := e.heldBy(); e.Terminating && len(holding) == 0 {
					return false, nil
				}
			}
			// Waited for as well, once nothing of attach is left: an object
			// that named one of attach's as its owner. Kubernetes's garbage
			// collector removes it some time after its owner went, and
			// whoever holds it with a finalizer may let it go. Detach cannot
			// tell how long either takes, so the wait is bounded, and what
			// is still there after it is said.
			for _, e := range st.Entries {
				for _, d := range awaited {
					if sameObject(d, e) {
						pending = append(pending, e)
					}
				}
			}
			return len(stays) > 0 || len(pending) == 0, nil
		}
		if done, err := look(); err == nil && !done {
			// Giving up after the wait is not an error here: what is still
			// there is said below.
			_ = poll(ctx, "what is being deleted is gone", look)
		}
		if ctx.Err() != nil {
			if len(left) > 0 {
				return errors.Join(ctx.Err(), &ConfigLeftError{Machines: left, waiting: waiting})
			}
			return ctx.Err()
		}
		if now == nil {
			now = &namespaceState{}
			atTheEnd = fmt.Errorf("what is left in the namespace %s could not be read at the end; run \"minosctl detach --dry-run\" to see it", Namespace)
		}
		// An object that names one of attach's as its owner is listed with
		// its owner: while the owner is there, the namespace stays for the
		// owner's sake. Once the owner is gone, such an object is no longer
		// told from a foreign one by what it says; the ones detach waited
		// for are named apart from the rest.
		_, _, foreign := classify(now.Entries)
		var others []Entry
		for _, e := range foreign {
			waited := false
			for _, d := range pending {
				waited = waited || sameObject(d, e)
			}
			if !waited {
				others = append(others, e)
			}
		}
		switch {
		case !now.Exists:
		case len(stays) > 0:
			objects = &ObjectsLeftError{Objects: stays, AgentMayRun: len(agentLeft(now.Entries)) > 0, access: a}
			fmt.Fprintf(w, "left the namespace %s: objects of attach are still in it:\n", Namespace)
			for _, e := range stays {
				if e.agentsOwn() {
					fmt.Fprintf(w, "  %s: %s\n", e.ref(), whyThere(e))
				} else {
					fmt.Fprintf(w, "  %s%s\n", e.ref(), held(e))
				}
			}
			if objects.AgentMayRun {
				fmt.Fprintf(w, "  %s\n", agentMayRunNote)
			}
		case !now.Labeled:
			halted(&notAttachsNow{})
		case len(foreign) > 0:
			kept = &NamespaceLeftError{Dependents: pending, Foreign: others, RecordStays: recordStays, access: a}
			if len(pending) > 0 {
				fmt.Fprintf(w, "left the namespace %s: detach waited %s for what named an object of attach's as its owner, and it is still there:\n", Namespace, waitFor)
				for _, e := range pending {
					fmt.Fprintf(w, "  %s%s\n", e.ref(), held(e))
				}
			}
			if len(others) > 0 {
				fmt.Fprintf(w, "left the namespace %s: it holds objects that attach did not create:\n", Namespace)
				for _, e := range others {
					fmt.Fprintf(w, "  %s%s\n", e.ref(), e.notAttachsNote())
				}
			}
		case recordStays:
			fmt.Fprintf(w, "left the namespace %s: it holds the record of attach\n", Namespace)
		case keepNamespace:
			fmt.Fprintf(w, "left the namespace %s: %s\n", Namespace, ownersOnlyKeeps)
		default:
			err := a.removeNamespace(ctx)
			if halted(err) {
				// Said below.
			} else if err != nil {
				atTheEnd = fmt.Errorf("deleting the namespace %s, which holds nothing of attach any more: %w", Namespace, err)
				fmt.Fprintf(w, "COULD NOT remove the namespace %s: %v\n", Namespace, err)
			} else {
				fmt.Fprintf(w, "removed the namespace %s\n", Namespace)
			}
		}
	}
	if halt != nil {
		// Nothing is changed any more. What is still there is read once, for
		// the reader, and not waited for.
		if halt.unread != nil {
			fmt.Fprintf(w, "left the namespace %s: whether it still carries the label %s=%s could not be read\n", Namespace, LabelPartOf, PartOf)
			atTheEnd = fmt.Errorf("%w. Detach stopped there and changed nothing after that; run it again", halt)
		} else {
			fmt.Fprintf(w, "left the namespace %s: it does not carry the label %s=%s\n", Namespace, LabelPartOf, PartOf)
			kept = &NamespaceLeftError{LabelLost: true, access: a}
		}
		if now, err := a.readNamespace(ctx); err == nil && now.Exists {
			if stays := oursLeft(now.Entries, true); len(stays) > 0 {
				fmt.Fprintln(w, "  of attach's, still in it and not touched any more:")
				for _, e := range stays {
					fmt.Fprintf(w, "    %s%s\n", e.ref(), held(e))
				}
			}
			if len(agentLeft(now.Entries)) > 0 {
				fmt.Fprintf(w, "  %s\n", agentMayRunNote)
			}
		}
		// Outside attach's namespace, not touched either: the manage mode's
		// rights, which do not go with the namespace.
		if cw, err := a.readClusterWide(ctx); err == nil {
			if ours, _ := classifyClusterWide(cw); len(ours) > 0 {
				fmt.Fprintln(w, "  of attach's, outside every namespace, still there and not touched any more (the agent's account keeps these rights):")
				for _, e := range ours {
					fmt.Fprintf(w, "    %s%s\n", e.ref(), held(e))
				}
			}
		} else {
			fmt.Fprintf(w, "  whether the manage mode's ClusterRole and ClusterRoleBinding %s are still there could not be read\n", ManageRBAC)
		}
	}
	var errs []error
	if stopped != nil {
		errs = append(errs, stopped)
	}
	if atTheEnd != nil {
		errs = append(errs, atTheEnd)
	}
	if objects != nil {
		errs = append(errs, objects)
	}
	if outsideLeft != nil {
		errs = append(errs, outsideLeft)
	}
	if outsideUnread != nil {
		errs = append(errs, outsideUnread)
	}
	if clusterWideLeft != nil {
		errs = append(errs, clusterWideLeft)
	}
	if clusterWideUnread != nil {
		errs = append(errs, clusterWideUnread)
	}
	if kept != nil {
		errs = append(errs, kept)
	}
	if len(left) > 0 {
		errs = append(errs, &ConfigLeftError{Machines: left, waiting: waiting})
	}
	return errors.Join(errs...)
}

// unhold removes, from an object the inventory names whose delete was asked
// for, the finalizers that hold it, and does not wait for the object. It
// reads the object, patches it and reads it again, a bounded number of
// times.
func (a *Access) unhold(ctx context.Context, e Entry, w io.Writer) error {
	t, err := target(e)
	if err != nil {
		return err
	}
	var failed error
	for try := 0; ; try++ {
		now, err := a.readObject(ctx, e)
		if err != nil || now == nil {
			return err
		}
		holding, collector := now.heldBy()
		if len(holding) == 0 || !e.named() {
			return nil
		}
		// Never from an object that is not being deleted: whoever put the
		// finalizer there could put it back before the delete.
		if !now.Terminating {
			return errors.New("the delete was asked for and the object is not being deleted")
		}
		if try == unfinalizeTries {
			if failed != nil {
				return fmt.Errorf("removing the finalizer %s from it: %w", shown(holding), failed)
			}
			return fmt.Errorf("the finalizer %s is on it again after it was removed %d times", shown(holding), unfinalizeTries)
		}
		// A merge patch replaces the whole list: what stays is said, the
		// rest goes.
		keep, _ := json.Marshal(map[string]any{"metadata": map[string]any{"finalizers": collector}})
		if len(collector) == 0 {
			keep = []byte(`{"metadata":{"finalizers":null}}`)
		}
		if err := a.stillAttachs(ctx); err != nil {
			return err
		}
		if _, failed = a.kubectl(ctx, nil, append(append([]string{"patch"}, t...), "--type=merge", "-p", string(keep))...); failed == nil {
			fmt.Fprintf(w, "removed the finalizer %s from %s: attach owns this object, and with the finalizer on it its delete would not end\n", shown(holding), e.ref())
		}
	}
}

// removeNamespace deletes the namespace of attach, by its name, and waits
// until it is gone.
func (a *Access) removeNamespace(ctx context.Context) error {
	if err := a.stillAttachs(ctx); err != nil {
		return err
	}
	if _, err := a.kubectl(ctx, nil, "delete", "namespaces.v1.", Namespace, "--ignore-not-found", "--wait=false"); err != nil {
		return err
	}
	return poll(ctx, "the namespace is gone", func() (bool, error) {
		there, err := a.exists(ctx, "namespace/"+Namespace, "namespaces.v1.", Namespace)
		return !there && err == nil, err
	})
}
