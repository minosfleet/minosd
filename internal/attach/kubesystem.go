package attach

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// What attach creates outside its namespace: one Role and its RoleBinding in
// kube-system, which let the agent list the Deployments and DaemonSets there
// (as Tables, without the objects: internal/agent/observe). They do not go
// with the namespace. Detach deletes them by kind and name, and only with
// attach's mark; attach refuses to take over an object of their names that
// does not carry it.

// OutsideNamespace is the one namespace besides attach's own in which attach
// creates anything.
const OutsideNamespace = "kube-system"

// ComponentsRBAC names the Role and the RoleBinding attach creates there.
const ComponentsRBAC = "minosd-agent-components"

// Outside are the objects attach creates in OutsideNamespace, in the order
// in which detach deletes them.
var Outside = []Object{
	{"rbac.authorization.k8s.io/v1", "RoleBinding", OutsideNamespace, ComponentsRBAC, "attach",
		"gives the Role below to the agent's service account. Not in the namespace: it does not go with it, and detach deletes it by its name"},
	{"rbac.authorization.k8s.io/v1", "Role", OutsideNamespace, ComponentsRBAC, "attach",
		"lets the agent list the Deployments and DaemonSets of `kube-system`, and nothing else: no get, no watch, no other kind or namespace. The agent asks only for their Table form without the objects (name, ready, desired, images), so no pod template and no environment value reaches it; that is the agent's request, not a bound of the cluster: whoever holds the agent's ServiceAccount token can list them whole, environment values included. Not in the namespace: detach deletes it by its name"},
}

// outsideResource is how kubectl is told the kinds of Outside.
var outsideResource = map[string]string{
	"Role":        "roles.v1.rbac.authorization.k8s.io",
	"RoleBinding": "rolebindings.v1.rbac.authorization.k8s.io",
}

// outsideOf returns the object of Outside an entry is, by kind and name in
// OutsideNamespace.
func outsideOf(e Entry) (Object, bool) {
	for _, o := range Outside {
		if e.Namespace == OutsideNamespace && e.APIVersion == o.APIVersion && e.Kind == o.Kind && e.Name == o.Name {
			return o, true
		}
	}
	return Object{}, false
}

// outsideTarget names an object of Outside to kubectl.
func outsideTarget(e Entry) ([]string, error) {
	o, ok := outsideOf(e)
	if !ok {
		return nil, errTarget
	}
	return []string{outsideResource[o.Kind], o.Name, "--namespace", OutsideNamespace}, nil
}

// readOutside reads the objects of Outside's kinds and names in
// OutsideNamespace, whatever their labels: their kind, name, labels and what
// holds them, and their body for the check of what was applied.
func (a *Access) readOutside(ctx context.Context) ([]Entry, error) {
	out, err := a.kubectl(ctx, nil, "get", outsideResource["Role"]+","+outsideResource["RoleBinding"],
		"--namespace", OutsideNamespace, "--field-selector", "metadata.name="+ComponentsRBAC, "-o", "json")
	if err != nil {
		return nil, err
	}
	var list struct {
		Kind  string                       `json:"kind"`
		Items []map[string]json.RawMessage `json:"items"`
	}
	if err := decodeOne(out, &list); err != nil || list.Kind != "List" {
		return nil, errAnswer("the Role and RoleBinding of attach in " + OutsideNamespace)
	}
	var entries []Entry
	for _, item := range list.Items {
		var apiVersion, kind string
		var m objectMeta
		if json.Unmarshal(item["apiVersion"], &apiVersion) != nil || json.Unmarshal(item["kind"], &kind) != nil ||
			item["metadata"] == nil || json.Unmarshal(item["metadata"], &m) != nil || m.Namespace != OutsideNamespace || m.Name != ComponentsRBAC {
			return nil, errAnswer("the Role and RoleBinding of attach in " + OutsideNamespace)
		}
		e := Entry{APIVersion: apiVersion, Kind: kind, Namespace: OutsideNamespace, Name: m.Name, PartOf: m.Labels[LabelPartOf], Labels: m.Labels,
			Terminating: m.DeletionTimestamp != nil, Finalizers: m.Finalizers, Annotations: len(m.Annotations)}
		for _, o := range m.OwnerReferences {
			e.Owners = append(e.Owners, Owner{Kind: o.Kind, Name: o.Name})
		}
		delete(item, "apiVersion")
		delete(item, "kind")
		delete(item, "metadata")
		delete(item, "status")
		e.Body = item
		entries = append(entries, e)
	}
	return entries, nil
}

// classifyOutside sorts what readOutside found: attach's own (kind, name
// and attach's mark), and the rest, which detach never touches.
func classifyOutside(entries []Entry) (ours, foreign []Entry) {
	for _, o := range Outside {
		for _, e := range entries {
			if x, ok := outsideOf(e); ok && x == o && e.marked() {
				ours = append(ours, e)
			}
		}
	}
	for _, e := range entries {
		if _, ok := outsideOf(e); !ok || !e.marked() {
			foreign = append(foreign, e)
		}
	}
	return ours, foreign
}

// refuseForeignOutside is asked by attach before it applies anything: an
// object of Outside's kinds and names that does not carry attach's mark is
// someone else's, and attach does not take it over.
func refuseForeignOutside(entries []Entry) error {
	if _, foreign := classifyOutside(entries); len(foreign) > 0 {
		var names []string
		for _, e := range foreign {
			names = append(names, e.ref())
		}
		return fmt.Errorf("%s is in the cluster without attach's mark, the label %s=%s: attach did not create it and will not take it over. Look at it, and delete it or rename yours, then run attach again",
			strings.Join(names, " and "), LabelManagedBy, ManagedBy)
	}
	return nil
}

// removeOutside deletes one object of Outside and waits until it is gone.
// It asks for nothing when attach's namespace is there without attach's
// label (stillAttachs). It removes no finalizer: nothing of the agent can
// write these objects, so a finalizer on them is someone else's, and is
// said.
func (a *Access) removeOutside(ctx context.Context, e Entry) error {
	t, err := outsideTarget(e)
	if err != nil {
		return err
	}
	if err := a.stillAttachs(ctx); err != nil {
		return err
	}
	if _, err := a.kubectl(ctx, nil, append(append([]string{"delete"}, t...), "--ignore-not-found", "--wait=false")...); err != nil {
		return err
	}
	return poll(ctx, "it is gone", func() (bool, error) {
		now, err := a.readOutside(ctx)
		if err != nil {
			return false, err
		}
		for _, x := range now {
			if x.Kind == e.Kind && x.Name == e.Name {
				if holding, _ := x.heldBy(); len(holding) > 0 {
					return false, fmt.Errorf("it carries the finalizer %s, which detach does not remove from it: its delete does not end while the finalizer is there", shown(holding))
				}
				return false, nil
			}
		}
		return true, nil
	})
}

// OutsideLeftError is what Detach returns when an object of attach outside
// its namespace is still there at the end.
type OutsideLeftError struct {
	Objects []Entry
	access  *Access
}

func (e *OutsideLeftError) Error() string {
	var names []string
	for _, o := range e.Objects {
		names = append(names, o.ref()+held(o))
	}
	return "still in the cluster, outside the namespace " + Namespace + ": " + strings.Join(names, "; ")
}

// ByHand returns the commands that show what holds each object and that
// delete it.
func (e *OutsideLeftError) ByHand() string {
	a := e.access
	if a == nil {
		a = &Access{Kubeconfig: "FILE", KubeContext: "NAME"}
	}
	var b strings.Builder
	for _, o := range e.Objects {
		t, err := outsideTarget(o)
		if err != nil {
			continue
		}
		fmt.Fprintf(&b, "\n%s:\n  shows whether it is being deleted, and its finalizers:\n    %s\n  deletes it:\n    %s\n", o.ref(),
			a.command(append(append([]string{"get"}, t...), "-o", "jsonpath={.metadata.deletionTimestamp} {.metadata.finalizers}")...),
			a.command(append([]string{"delete"}, t...)...))
	}
	return b.String()
}

// printOutside writes what the plan says of the objects outside the
// namespace.
func (p *Plan) printOutside(w io.Writer, dryRun bool) {
	will := "Removing"
	if dryRun {
		will = "Would remove"
	}
	fmt.Fprintf(w, "\n%s, outside the namespace (created by attach):\n", will)
	if len(p.Outside) == 0 {
		fmt.Fprintf(w, "  nothing: no Role or RoleBinding %s of attach's is in %s\n", ComponentsRBAC, OutsideNamespace)
	}
	for _, e := range p.Outside {
		fmt.Fprintf(w, "  %s%s\n", e.ref(), held(e))
	}
	for _, e := range p.OutsideForeign {
		fmt.Fprintf(w, "  left: %s (it has attach's name, not attach's mark, the label %s=%s: not taken for attach's)\n", e.ref(), LabelManagedBy, ManagedBy)
	}
}

// detachOutside is the step of Detach that deletes attach's objects outside
// its namespace. It returns what is still there afterwards.
func (a *Access) detachOutside(ctx context.Context, w io.Writer, halted func(error) bool) (*OutsideLeftError, error) {
	now, err := a.readOutside(ctx)
	if err != nil {
		fmt.Fprintf(w, "COULD NOT read the Role and RoleBinding of attach in %s (%v)\n", OutsideNamespace, err)
		return nil, err
	}
	ours, _ := classifyOutside(now)
	for _, e := range ours {
		if err := a.removeOutside(ctx, e); halted(err) {
			return nil, nil
		} else if err != nil {
			fmt.Fprintf(w, "COULD NOT remove %s: %v. Going on\n", e.ref(), err)
			continue
		}
		fmt.Fprintf(w, "removed %s\n", e.ref())
	}
	after, err := a.readOutside(ctx)
	if err != nil {
		return nil, err
	}
	if left, _ := classifyOutside(after); len(left) > 0 {
		return &OutsideLeftError{Objects: left, access: a}, nil
	}
	return nil, nil
}

// errOutsideUnread is joined into what Detach returns when the objects
// outside the namespace could not be read.
var errOutsideUnread = errors.New("whether attach's Role and RoleBinding in " + OutsideNamespace + " are still there could not be read; run detach again")
