package attach

import (
	"errors"
	"fmt"
	"io"
	"strings"
)

// ChangePlan is what attach or the switch of the mode is about to change,
// said before the first change and confirmed by the owner: per machine the
// change of its Talos configuration, per Kubernetes object whether it is
// created, updated or deleted. It holds names only, never a value of a
// Secret.
type ChangePlan struct {
	// What names the operation: "attach", "the manage mode on", ...
	What     string
	Machines []MachineChange
	Objects  []ObjectChange
	// Notes are said under the plan: what it does not change and why.
	Notes []string
	// Texts are what will be applied, in full, for a dry run: the Talos
	// patches of each machine, the record, the manifests. None holds a
	// secret value.
	Texts []PlanText
	// ConfigImport is the setting of config imports the agent already in the
	// cluster has, which attach keeps when no other is given; empty when
	// there is none.
	ConfigImport string
}

// PlanText is one text of what will be applied.
type PlanText struct {
	Name string
	Body []byte
}

// PrintTexts writes the texts of the plan in full.
func (p *ChangePlan) PrintTexts(w io.Writer) {
	for _, t := range p.Texts {
		fmt.Fprintf(w, "\n--- %s\n%s", t.Name, t.Body)
		if len(t.Body) > 0 && t.Body[len(t.Body)-1] != '\n' {
			fmt.Fprintln(w)
		}
	}
}

// TokenSecretShown is the join token Secret as a dry run shows it: the
// value replaced by a marker.
func TokenSecretShown() []byte {
	return []byte(strings.Replace(string(joinTokenSecret("X")), "token: WA==", "token: (the join token, not shown)", 1))
}

// MachineChange is the change of one control plane machine's Talos
// configuration.
type MachineChange struct {
	Address, Name string
	// Change says what is done, without a reboot; empty: not changed, and
	// Why says why.
	Change string
	Why    string
}

// ObjectChange is one Kubernetes object the operation writes or deletes.
type ObjectChange struct {
	Verb       string // create, update or delete
	APIVersion string
	Kind       string
	Namespace  string
	Name       string
}

// ErrDeclined is returned when the owner did not confirm the plan: nothing
// was changed.
var ErrDeclined = errors.New("not confirmed: nothing was changed")

// Print writes the plan for a reader.
func (p *ChangePlan) Print(w io.Writer) {
	fmt.Fprintf(w, "Plan of %s:\n", p.What)
	if len(p.Machines) > 0 {
		fmt.Fprintln(w, "\n  Talos configuration (control plane machines, without a reboot):")
		for _, m := range p.Machines {
			if m.Change == "" {
				fmt.Fprintf(w, "    %s (%s): no change: %s\n", m.Address, show(m.Name), m.Why)
				continue
			}
			fmt.Fprintf(w, "    %s (%s): %s\n", m.Address, show(m.Name), m.Change)
		}
	}
	if len(p.Objects) > 0 {
		fmt.Fprintln(w, "\n  Kubernetes objects, in this order:")
		for _, o := range p.Objects {
			at := "cluster-wide"
			if o.Namespace != "" {
				at = o.Namespace
			}
			fmt.Fprintf(w, "    %-6s %s %s/%s\n", o.Verb, kindWithGroup(o.APIVersion, o.Kind), at, o.Name)
		}
	}
	for _, n := range p.Notes {
		fmt.Fprintf(w, "\n  %s\n", n)
	}
}

func kindWithGroup(apiVersion, kind string) string {
	if g := groupOf(apiVersion); g != "" {
		return kind + "." + g
	}
	return kind
}

// describeChange says in words what a change does to a configuration.
func describeChange(c *change) string {
	var parts []string
	for _, s := range c.Steps {
		switch s {
		case "delete the field":
			parts = append(parts, "remove the field machine.features.kubernetesTalosAPIAccess")
		case "write the field":
			parts = append(parts, "set the field machine.features.kubernetesTalosAPIAccess ("+c.To.String()+")")
		case "write the document":
			parts = append(parts, "add the document KubeTalosAPIAccessConfig ("+c.To.String()+")")
		case "delete the document":
			parts = append(parts, "remove the document KubeTalosAPIAccessConfig")
		case "write the field back as it was":
			parts = append(parts, "write the field machine.features.kubernetesTalosAPIAccess back as it was ("+c.To.String()+")")
		default:
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, ", then ")
}

// attachObjects are the objects attach applies, in the order it applies
// them: the namespace, the record, what bounds the agent, the Role and
// RoleBinding in kube-system (Outside), the join token Secret, what the
// agent keeps and is given, and the agent's Deployment.
// The manage mode's Role and RoleBinding are not among them.
func attachObjects() []Object {
	out := []Object{TheNamespace, TheRecord}
	var rest []Object
	var deployment Object
	for _, o := range Objects {
		switch {
		case o.By != "attach", o.Name == ManageRBAC:
		case o.Kind == "Deployment":
			deployment = o
		case isBound(o.APIVersion, o.Kind):
			out = append(out, o)
		case o.Kind == "Secret" && o.Name == JoinTokenSecret:
		default:
			rest = append(rest, o)
		}
	}
	out = append(out, Outside...)
	for _, o := range Objects {
		if o.Kind == "Secret" && o.Name == JoinTokenSecret {
			out = append(out, o)
		}
	}
	return append(append(out, rest...), deployment)
}

// objectChanges says, for each object, whether it is created or updated, by
// what is in the cluster now.
func objectChanges(objs []Object, present func(Object) bool) []ObjectChange {
	var out []ObjectChange
	for _, o := range objs {
		verb := "create"
		if present(o) {
			verb = "update"
		}
		out = append(out, ObjectChange{Verb: verb, APIVersion: o.APIVersion, Kind: o.Kind, Namespace: o.Namespace, Name: o.Name})
	}
	return out
}
