package attach

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

// How this package reads what kubectl prints about a cluster, and how it
// names an object to kubectl and to a reader.
//
// Everything a cluster says is taken as hostile. Whoever may write an object
// chooses its strings: the agent's account may update three objects and so
// set their labels, annotations, finalizers and owner references, and a
// Role may be named with tabs, newlines, quotes and escape sequences. So:
//
//   - What kubectl prints about objects is JSON, decoded as JSON. No answer
//     is split on a tab, a comma or a newline that a value could contain.
//   - A name is used in a command, or printed as it is, only when it is in
//     the alphabet of safeName. Anything else is printed quoted, and is
//     never the argument of a command.
//   - An object is changed or deleted only by its kind, from the fixed list
//     kinds, its name, and the namespace of attach, each given to kubectl
//     as an argument of its own. Nothing a cluster returned is ever given
//     to kubectl as a manifest.

// safeNameRE is the alphabet Kubernetes itself asks of the name of nearly
// every kind of object (a DNS subdomain of RFC 1123): lower-case letters,
// digits, "-" and ".", beginning and ending with a letter or a digit. The
// apimachinery module has this check (validation.IsDNS1123Subdomain); it is
// not a dependency of this package, and these few lines do not make it one.
var safeNameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)

// safeName reports whether a name may be given to kubectl and printed as it
// is. Every name attach writes is one. Kubernetes allows more for a few
// kinds (a Role may be called nearly anything): an object with such a name
// is never attach's, and is never touched.
func safeName(s string) bool { return safeNameRE.MatchString(s) }

// plainRE is what a finalizer or a field of an object looks like when it is
// what Kubernetes asks for (a qualified name: an optional DNS prefix, a
// slash, and a name of letters, digits, "-", "_" and "."). The apimachinery
// module has this check as validation.IsQualifiedName.
var plainRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._/-]{0,251}[A-Za-z0-9])?$`)

// maxShownLen bounds how much of one string of a cluster is printed.
const maxShownLen = 80

// show returns a string of a cluster for printing. A plain one is returned
// as it is. Anything else comes back in quotes with every character outside
// printable ASCII written as an escape, so that no control character and no
// escape sequence reaches a terminal, and cut to a length.
func show(s string) string {
	if len(s) <= maxShownLen && plainRE.MatchString(s) {
		return s
	}
	cut := s
	if len(cut) > maxShownLen {
		cut = cut[:maxShownLen]
	}
	q := strconv.QuoteToASCII(cut)
	if len(s) > maxShownLen {
		q += fmt.Sprintf(" (cut; %d bytes)", len(s))
	}
	return q
}

// clean makes a message of a tool fit to print: every control character but
// the newline is written as an escape. kubectl repeats names of objects and
// messages of the cluster's webhooks in what it says.
func clean(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n':
			b.WriteRune(r)
		case r == '\t':
			b.WriteByte(' ')
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == ' ' || r == ' ' ||
			(r >= '‪' && r <= '‮') || (r >= '⁦' && r <= '⁩') || r == '�':
			fmt.Fprintf(&b, "\\u%04x", r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

var shellPlainRE = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// ShellQuote returns s as one word of a POSIX shell.
func ShellQuote(s string) string { return shellQuote(s) }

// shellQuote returns s as one word of a POSIX shell.
func shellQuote(s string) string {
	if shellPlainRE.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// command returns a kubectl command for the owner to paste: it names the
// kubeconfig and the context of this run, and every word is quoted for a
// shell. Its arguments must be fixed words or safe names.
func (a *Access) command(args ...string) string {
	words := []string{"kubectl", "--kubeconfig", shellQuote(a.Kubeconfig), "--context", shellQuote(a.KubeContext)}
	for _, arg := range args {
		words = append(words, shellQuote(arg))
	}
	return strings.Join(words, " ")
}

// kindOf is one kind of object that attach creates, or that Kubernetes makes
// for one: how the API calls it, and how kubectl is told it, with its
// version and group, so that no other kind of the same name can be meant.
type kindOf struct {
	APIVersion string
	Kind       string
	Resource   string
}

// kinds is the fixed list of kinds detach ever deletes or patches: the kinds
// of the inventory's objects and of what Kubernetes makes for the agent's
// Deployment. All are kinds of a namespace. An object of any other kind is
// never touched, whatever its name, its label or its owner says.
var kinds = []kindOf{
	{"apps/v1", "Deployment", "deployments.v1.apps"},
	{"apps/v1", "ReplicaSet", "replicasets.v1.apps"},
	{"v1", "Pod", "pods.v1."},
	{"networking.k8s.io/v1", "NetworkPolicy", "networkpolicies.v1.networking.k8s.io"},
	{"talos.dev/v1alpha1", "ServiceAccount", "serviceaccounts.v1alpha1.talos.dev"},
	{"v1", "Secret", "secrets.v1."},
	{"coordination.k8s.io/v1", "Lease", "leases.v1.coordination.k8s.io"},
	{"v1", "ConfigMap", "configmaps.v1."},
	{"rbac.authorization.k8s.io/v1", "RoleBinding", "rolebindings.v1.rbac.authorization.k8s.io"},
	{"rbac.authorization.k8s.io/v1", "Role", "roles.v1.rbac.authorization.k8s.io"},
	{"v1", "ServiceAccount", "serviceaccounts.v1."},
}

// resourceOf returns how kubectl is told the kind of an object, and whether
// the kind is one of the fixed list.
func resourceOf(apiVersion, kind string) (string, bool) {
	for _, k := range kinds {
		if k.APIVersion == apiVersion && k.Kind == kind {
			return k.Resource, true
		}
	}
	return "", false
}

// errTarget is returned for an object detach will not name to kubectl.
var errTarget = errors.New("it is not an object of a kind and a name that detach ever changes")

// target returns the arguments that name one object of the agent's namespace
// to kubectl: its kind, its name, and the namespace. The namespace is always
// attach's own, never one a cluster returned. It refuses a kind outside the
// fixed list and a name outside the safe alphabet.
func target(e Entry) ([]string, error) {
	res, ok := resourceOf(e.APIVersion, e.Kind)
	if !ok || !safeName(e.Name) {
		return nil, errTarget
	}
	return []string{res, e.Name, "--namespace", Namespace}, nil
}

// objectMeta is the metadata of an object, as far as this package reads it.
type objectMeta struct {
	Name              string                     `json:"name"`
	Namespace         string                     `json:"namespace"`
	Labels            map[string]string          `json:"labels"`
	Annotations       map[string]json.RawMessage `json:"annotations"`
	DeletionTimestamp *string                    `json:"deletionTimestamp"`
	Finalizers        []string                   `json:"finalizers"`
	OwnerReferences   []struct {
		Kind string `json:"kind"`
		Name string `json:"name"`
	} `json:"ownerReferences"`
}

// errAnswer is returned when what kubectl printed is not what was asked for.
// Nothing of the answer is repeated.
func errAnswer(about string) error {
	return fmt.Errorf("what kubectl printed about %s cannot be read", about)
}

// decodeOne reads exactly one JSON value, and refuses anything after it.
func decodeOne(out []byte, into any) error {
	dec := json.NewDecoder(bytes.NewReader(out))
	if err := dec.Decode(into); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("more than one value")
	}
	return nil
}

// entryOf makes the entry of one object from its kind and its metadata. It
// refuses an object that says it is of another namespace, or has no name:
// kubectl was asked for the agent's namespace only.
func entryOf(apiVersion, kind string, m objectMeta) (Entry, error) {
	if apiVersion == "" || kind == "" || m.Name == "" || m.Namespace != Namespace {
		return Entry{}, errors.New("not an object of the namespace")
	}
	e := Entry{APIVersion: apiVersion, Kind: kind, Name: m.Name, PartOf: m.Labels[LabelPartOf], Labels: m.Labels,
		Terminating: m.DeletionTimestamp != nil, Finalizers: m.Finalizers, Annotations: len(m.Annotations)}
	for _, o := range m.OwnerReferences {
		e.Owners = append(e.Owners, Owner{Kind: o.Kind, Name: o.Name})
	}
	return e, nil
}

// decodeList reads the answer of "kubectl get ... -o json" for kinds of the
// namespace: a List whose items are whole objects.
func decodeList(out []byte) ([]Entry, error) {
	var list struct {
		Kind  string                       `json:"kind"`
		Items []map[string]json.RawMessage `json:"items"`
	}
	if err := decodeOne(out, &list); err != nil || list.Kind != "List" {
		return nil, errors.New("not a list")
	}
	var entries []Entry
	for _, item := range list.Items {
		var apiVersion, kind string
		var m objectMeta
		if json.Unmarshal(item["apiVersion"], &apiVersion) != nil || json.Unmarshal(item["kind"], &kind) != nil ||
			item["metadata"] == nil || json.Unmarshal(item["metadata"], &m) != nil {
			return nil, errors.New("an item that is not an object")
		}
		e, err := entryOf(apiVersion, kind, m)
		if err != nil {
			return nil, err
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

// decodeMetas reads the answer of "kubectl get ... -o jsonpath=" for the
// metadata of each object: kubectl prints each as JSON, one after another.
// It is how Secrets are listed: kubectl is never asked to print what a
// Secret holds.
func decodeMetas(out []byte, apiVersion, kind string) ([]Entry, error) {
	var entries []Entry
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var m objectMeta
		if err := dec.Decode(&m); err == io.EOF {
			return entries, nil
		} else if err != nil {
			return nil, err
		}
		e, err := entryOf(apiVersion, kind, m)
		if err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
}

// present reports whether a body holds anything: a field that is null, an
// empty list or an empty mapping is the same as a field that is not there.
func present(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case map[string]any:
		for _, e := range x {
			if present(e) {
				return true
			}
		}
		return false
	case []any:
		return len(x) > 0
	}
	return true
}

// normal returns a parsed value without what is not present in it, so that
// two values can be compared whatever either side leaves out as empty.
func normal(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, e := range x {
			if present(e) {
				out[k] = normal(e)
			}
		}
		return out
	case []any:
		out := make([]any, 0, len(x))
		for _, e := range x {
			out = append(out, normal(e))
		}
		return out
	}
	return v
}

// Command is command for minosctl: a kubectl command of this run's
// kubeconfig and context, each word quoted for a shell.
func (a *Access) Command(args ...string) string { return a.command(args...) }
