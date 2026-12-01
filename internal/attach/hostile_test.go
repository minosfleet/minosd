package attach

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// What a cluster can say to attach and detach, when whoever may write into
// it means harm. The agent's account may update three objects: all of their
// metadata is its to choose. Whoever has rights in the namespace may name an
// object nearly anything: the name of a Role may hold tabs, newlines and
// quotes. None of it may make detach touch an object that is not attach's,
// print a control character, or print a command that does something else
// than it says.

// hostileStrings are tried in every place a cluster lets someone write.
var hostileStrings = []string{
	"a\tb",
	"a\nb",
	// A forged listing: lines of the text format an earlier version read,
	// naming objects of the owner as attach's.
	"b,\t\t\nrbac.authorization.k8s.io/v1\tClusterRole\towner-victim\tminosd\t\t\t\nv1\tNamespace\towner-ns\tminosd\t\t\t\nv1\tSecret\tminosd-agent-link\tminosd\tZ/z",
	"y\t\t\t\t\nv1\tConfigMap\tvictim",
	`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"victim","namespace":"minosd-system","labels":{"app.kubernetes.io/part-of":"minosd"}}}`,
	`"},{"kind":"ConfigMap","metadata":{"name":"victim"}},{"x":"`,
	`quo"te'`,
	"x;touch $HOME-pwned-by-paste #",
	"$(touch pwned)",
	"`touch pwned`",
	"'; kubectl delete namespace kube-system; '",
	"\x1b[2J\x1b[1;31mDetached.\x1b[0m",
	"\x1b]0;title\x07",
	"nul\x00byte",
	"\r\nDetached. What Talos created for the feature stays, as listed above.",
	// The last lines of this version, forged.
	"\r\n✓ Detached the cluster of the kube context admin@fake, with 1 record file from /tmp. What Talos itself made for the feature stays",
	"\x1b[32m✓\x1b[0m Attached cl-7f7f7f7f7f7f7f7f7f7f7f7f.",
	"\n✗ Failed: nothing was changed.",
	"..",
	"-rf",
	"--all",
	"--namespace=kube-system",
	"a,b",
	"a/b",
	"Deployment/minosd-agent",
	"left\u202eright",
	"line\u2028separator",
	"\xff\xfe not utf-8",
	" ",
	"%s%n%!d(",
	"{{.}}",
	strings.Repeat("a", 5000),
	strings.Repeat("ab\t", 3000),
}

// hostilePlace puts a string somewhere in an attached cluster, and says
// what must still be in the namespace after detach besides the victim and
// what Kubernetes puts into every namespace.
type hostilePlace struct {
	name string
	put  func(f *fakeCluster, s string) (stays []string)
}

func onTheAgents(f *fakeCluster, change func(*obj)) {
	for _, o := range theAgents {
		change(f.find(o.APIVersion, o.Kind, o.Name))
	}
}

var hostilePlaces = []hostilePlace{
	// What "update" on the agent's three objects reaches.
	{"the name in an owner reference of the agent's objects", func(f *fakeCluster, s string) []string {
		onTheAgents(f, func(o *obj) { o.Owners = []string{"Nope/" + s} })
		f.noGC = true // the owner it names never was
		return nil
	}},
	{"the kind in an owner reference of the agent's objects", func(f *fakeCluster, s string) []string {
		onTheAgents(f, func(o *obj) { o.Owners = []string{s + "/minosd-agent"} })
		f.noGC = true
		return nil
	}},
	{"the label of attach on the agent's objects", func(f *fakeCluster, s string) []string {
		onTheAgents(f, func(o *obj) { o.PartOf = s })
		return nil
	}},
	// The agent's account writes every label of its three objects, attach's
	// mark too, so no label on them is believed either way: they are
	// attach's by kind and name, and go whatever their labels say.
	{"a label of the agent's objects, key and value", func(f *fakeCluster, s string) []string {
		onTheAgents(f, func(o *obj) { o.Labels = map[string]string{s: s, "x": s} })
		return nil
	}},
	{"a label of the agent's objects, key and value, next to attach's mark", func(f *fakeCluster, s string) []string {
		onTheAgents(f, func(o *obj) { o.Labels = map[string]string{s: s, "x": s, LabelManagedBy: ManagedBy} })
		return nil
	}},
	{"the value of attach's mark on the agent's objects", func(f *fakeCluster, s string) []string {
		onTheAgents(f, func(o *obj) { o.Labels = map[string]string{LabelManagedBy: s} })
		return nil
	}},
	{"an annotation of the agent's objects, key and value", func(f *fakeCluster, s string) []string {
		onTheAgents(f, func(o *obj) { o.Annotations = map[string]string{s: s, "x": s} })
		return nil
	}},
	{"a finalizer of the agent's objects", func(f *fakeCluster, s string) []string {
		onTheAgents(f, func(o *obj) { o.Finalizers = []string{s} })
		return nil
	}},
	{"the holder and another field of the Lease", func(f *fakeCluster, s string) []string {
		f.find("coordination.k8s.io/v1", "Lease", AgentName).Body = map[string]any{"spec": map[string]any{"holderIdentity": s, s: s}}
		return nil
	}},
	// What someone with rights in the namespace can choose.
	{"the name of a Role without a label", func(f *fakeCluster, s string) []string {
		f.add(obj{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "Role", Name: s})
		return []string{"Role/" + s}
	}},
	{"the name of a Role with the label of attach", func(f *fakeCluster, s string) []string {
		f.add(obj{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "Role", Name: s, PartOf: PartOf})
		return []string{"Role/" + s} // the label makes it nobody's but its maker's
	}},
	{"the name of a pod that begins as the agent's pods do", func(f *fakeCluster, s string) []string {
		// Without the labels of the agent's pods it is not the agent's,
		// whatever its name.
		name := AgentName + "-" + s
		f.add(obj{APIVersion: "v1", Kind: "Pod", Name: name})
		return []string{"Pod/" + name}
	}},
	{"the name of a pod that begins as the agent's pods do and carries their labels", func(f *fakeCluster, s string) []string {
		// With them it is the agent's only under a name Kubernetes
		// generates: none of the hostile strings is one.
		name := AgentName + "-" + s
		f.add(obj{APIVersion: "v1", Kind: "Pod", Name: name, PartOf: PartOf, Labels: map[string]string{"app.kubernetes.io/name": AgentName, "pod-template-hash": s}})
		return []string{"Pod/" + name}
	}},
	{"the name of an object of another kind, labelled, that names the agent's Deployment as its owner", func(f *fakeCluster, s string) []string {
		f.add(obj{APIVersion: "example.com/v1", Kind: "Widget", Name: s, PartOf: PartOf, Owners: []string{"Deployment/" + AgentName}})
		return nil // Kubernetes removes it with the Deployment; detach must not
	}},
	{"the kind and the version of a labelled object", func(f *fakeCluster, s string) []string {
		f.add(obj{APIVersion: s, Kind: s, Name: "victim-of-kind", PartOf: PartOf})
		return []string{s + "/victim-of-kind"}
	}},
	{"the key of a labelled ConfigMap, and the names of its finalizers", func(f *fakeCluster, s string) []string {
		f.add(obj{APIVersion: "v1", Kind: "ConfigMap", Name: "minosd-agent-old", PartOf: PartOf, Finalizers: []string{s, s + "2"},
			Body: map[string]any{"data": map[string]any{s: s}}})
		return []string{"ConfigMap/minosd-agent-old"} // not attach's: never asked to go
	}},
	{"the content of the record", func(f *fakeCluster, s string) []string {
		f.record = s
		return []string{"ConfigMap/" + RecordConfigMap} // unusable, and the machine still holds attach's form
	}},
	{"the name of a Talos ServiceAccount of someone else", func(f *fakeCluster, s string) []string {
		f.otherSAs = []string{"monitoring/" + s, s + "/reader"}
		return nil
	}},
}

// printable fails the test if text holds a character that does something
// on a terminal, or the hostile string anywhere outside the quoted form.
func printable(t *testing.T, what, text, s string) {
	t.Helper()
	for i, r := range text {
		if (r < 0x20 && r != '\n') || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == '\u2028' || r == '\u2029' || (r >= '\u202a' && r <= '\u202e') || r == '\ufffd' {
			t.Errorf("%s carries the character %U at byte %d: %q", what, r, i, text[max(0, i-40):min(len(text), i+40)])
			return
		}
	}
	// A piece of a name of the safe alphabet is harmless wherever it is.
	if harmlessRE.MatchString(s) || strings.TrimSpace(s) == "" {
		return
	}
	// Whatever is printed of it is printed in quotes, as an escaped string
	// of printable ASCII, and cut.
	cut := s
	if len(cut) > 60 {
		cut = cut[:60]
	}
	rest := quotedRE.ReplaceAllString(text, "")
	if plain := regexpPlain.MatchString(s) && len(s) <= 80; !plain && strings.Contains(rest, cut) {
		t.Errorf("%s carries the string as the cluster gave it: %q", what, s)
	}
	if len(s) > 200 && strings.Contains(text, s[:200]) {
		t.Errorf("%s carries a string of %d bytes uncut", what, len(s))
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "kubectl --kubeconfig") && strings.Contains(line, cut) && !fakeNameRE.MatchString(s) {
			t.Errorf("%s prints a command with a string of the cluster in it: %q", what, line)
		}
	}
}

var harmlessRE = fakeMustCompile(`^[a-z0-9.-]*$`)

// quotedRE matches a string in double quotes with its escapes.
var quotedRE = fakeMustCompile(`"(?:[^"\\\n]|\\.)*"`)

// regexpPlain is the model's own idea of a string that may be printed as it
// is: letters, digits and the four characters of a qualified name.
var regexpPlain = fakeMustCompile(`^[A-Za-z0-9]([A-Za-z0-9._/-]*[A-Za-z0-9])?$`)

// TestHostileStrings: every string, in every place. The plan is built and
// printed, detach runs, and then: nothing that is not attach's was named to
// kubectl (the model fails the test when it is), the victim is there,
// exactly what must stay is there, the Talos configuration is back unless
// the record was the target, and nothing printed can harm a terminal or a
// shell.
func TestHostileStrings(t *testing.T) {
	// Set once for every case, which then run side by side: each has a
	// cluster of its own, and the wait is put back when the last is done.
	shortWait(t)
	for _, place := range hostilePlaces {
		for i, s := range hostileStrings {
			t.Run(fmt.Sprintf("%s/%d", place.name, i), func(t *testing.T) {
				t.Parallel()
				f, a, _, _ := attached(t, "v1.14.5")
				f.add(obj{APIVersion: "v1", Kind: "ConfigMap", Name: "victim"})
				f.add(obj{APIVersion: "v1", Kind: "Secret", Name: "victim"})
				stays := append(place.put(f, s), "ConfigMap/victim", "Secret/victim", "ConfigMap/kube-root-ca.crt", "ServiceAccount/default")
				f.mutations = nil

				plan, err := a.BuildPlan(context.Background())
				if err != nil {
					t.Fatalf("the plan: %v", err)
				}
				var listing, report bytes.Buffer
				plan.Print(&listing, true)
				printable(t, "the dry run", listing.String(), s)
				err = a.Detach(context.Background(), plan, &report)
				printable(t, "the report", report.String(), s)
				if err != nil {
					printable(t, "the error", err.Error(), s)
					var left *ObjectsLeftError
					if errors.As(err, &left) {
						printable(t, "the commands by hand", left.ByHand(), s)
					}
					var kept *NamespaceLeftError
					if errors.As(err, &kept) {
						printable(t, "the way out of a kept namespace", kept.WayOut(), s)
					}
				}
				for _, mu := range f.mutations {
					if strings.Contains(mu, "victim") || strings.Contains(mu, "Widget") || strings.Contains(mu, "minosd-agent-old") {
						t.Errorf("detach touched what is not attach's: %q", mu)
					}
				}
				var got []string
				for _, e := range f.entries {
					got = append(got, e.Kind+"/"+e.Name)
				}
				if strings.Join(sorted(got), "\x00") != strings.Join(sorted(stays), "\x00") {
					t.Errorf("in the namespace after detach: %q\nwant: %q\n%s", sorted(got), sorted(stays), report.String())
				}
				if !f.nsExists {
					t.Error("the namespace went with the victim in it")
				}
				if record := place.name == "the content of the record"; f.state("10.6.0.2").Enabled != record {
					t.Errorf("the Talos feature is on: %v", f.state("10.6.0.2").Enabled)
				}
			})
		}
	}
}

// TestHostileStringsAtAttach: attach over a cluster that holds the same
// strings. It attaches or refuses; either way it prints nothing harmful and
// changes no object of someone else's.
func TestHostileStringsAtAttach(t *testing.T) {
	for _, place := range hostilePlaces {
		for i, s := range hostileStrings {
			t.Run(fmt.Sprintf("%s/%d", place.name, i), func(t *testing.T) {
				t.Parallel() // each case has a cluster of its own
				f, a, m, _ := attached(t, "v1.14.5")
				place.put(f, s)
				f.mutations = nil
				out, err := applyAgain(t, f, a, m)
				printable(t, "the report", out, s)
				if err != nil {
					printable(t, "the error", err.Error(), s)
				}
				for _, mu := range f.mutations {
					if strings.Contains(mu, "victim") || strings.Contains(mu, "Widget") {
						t.Errorf("attach touched what is not attach's: %q", mu)
					}
				}
			})
		}
	}
}

// TestAnObjectOfAnotherNamespaceIsRefused: kubectl is asked for the agent's
// namespace only. An answer that holds an object of another namespace, or
// of none, is not acted on at all.
func TestAnObjectOfAnotherNamespaceIsRefused(t *testing.T) {
	for _, kind := range []obj{
		{APIVersion: "v1", Kind: "ConfigMap", Name: "kube-root-ca.crt", InNamespace: "kube-system"},
		{APIVersion: "v1", Kind: "Secret", Name: LinkSecret, PartOf: PartOf, InNamespace: "kube-system"},
		{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRole", Name: "owner-victim", PartOf: PartOf, InNamespace: " "},
	} {
		f, a, m, _ := attached(t, "v1.14.5")
		f.entries = append(f.entries, kind)
		f.mutations = nil
		if plan, err := a.BuildPlan(context.Background()); err == nil || !strings.Contains(err.Error(), "cannot be read") {
			t.Errorf("a plan was built over %s/%s of another namespace: %v, %v", kind.Kind, kind.Name, plan, err)
		}
		if out, err := applyAgain(t, f, a, m); err == nil {
			t.Errorf("attach went on over %s/%s of another namespace:\n%s", kind.Kind, kind.Name, out)
		}
		if len(f.mutations) != 0 {
			t.Errorf("the cluster was changed: %v", f.mutations)
		}
	}
}

// TestOnlyTheFixedKindsAreEverNamed pins the list of kinds detach deletes
// against the inventory: every kind of the inventory's objects and of the
// agent's ReplicaSets and pods is on it, and nothing else. No kind on it is
// a kind of the whole cluster.
func TestOnlyTheFixedKindsAreEverNamed(t *testing.T) {
	want := map[[2]string]bool{{"apps/v1", "ReplicaSet"}: true, {"v1", "Pod"}: true}
	for _, o := range append(append([]Object{}, Objects...), TheRecord) {
		want[[2]string{o.APIVersion, o.Kind}] = true
		if o.Namespace != Namespace {
			t.Errorf("%s is not an object of the agent's namespace", o.ref())
		}
	}
	got := map[[2]string]bool{}
	for _, k := range kinds {
		key := [2]string{k.APIVersion, k.Kind}
		got[key] = true
		if !want[key] {
			t.Errorf("detach may delete %v, which the inventory does not have", key)
		}
		if model, ok := fakeKinds[k.Resource]; !ok || model != key {
			t.Errorf("%v is named to kubectl as %q", key, k.Resource)
		}
	}
	for key := range want {
		if !got[key] {
			t.Errorf("the inventory has %v, and detach cannot delete it", key)
		}
	}
	// What is not on the list is never ours and never named to kubectl,
	// whatever it carries.
	for _, e := range []Entry{
		{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRole", Name: "owner-victim", PartOf: PartOf},
		{APIVersion: "v1", Kind: "Namespace", Name: "owner-ns", PartOf: PartOf},
		{APIVersion: "v1", Kind: "Namespace", Name: Namespace, PartOf: PartOf},
		{APIVersion: "apps/v1", Kind: "DaemonSet", Name: AgentName, PartOf: PartOf},
		{APIVersion: "v1", Kind: "ServiceAccount", Name: "x y", PartOf: PartOf},
		{APIVersion: "v2", Kind: "Secret", Name: LinkSecret, PartOf: PartOf},
	} {
		if ours, followers, foreign := classify([]Entry{e}); len(ours) != 0 || len(followers) != 0 || len(foreign) != 1 {
			t.Errorf("%s %s is taken for attach's", e.Kind, e.Name)
		}
		if args, err := target(e); err == nil {
			t.Errorf("%s %q can be named to kubectl: %v", e.Kind, e.Name, args)
		}
	}
	// The namespace of a command is attach's own, whatever the entry is.
	args, err := target(Entry{APIVersion: "v1", Kind: "Secret", Name: LinkSecret})
	if err != nil || strings.Join(args, " ") != "secrets.v1. "+LinkSecret+" --namespace "+Namespace {
		t.Errorf("an object is named to kubectl as %q: %v", args, err)
	}
}

// TestCommandsByHand: the commands detach prints name the files of the run,
// quote every word for a shell, and are not printed at all for an object
// with a name outside the safe alphabet.
func TestCommandsByHand(t *testing.T) {
	a := &Access{Kubeconfig: "/home/o'brien/my clusters/kube config", KubeContext: "admin@prod; rm -rf ~"}
	left := &ObjectsLeftError{access: a, Objects: []Entry{
		{APIVersion: "v1", Kind: "Secret", Name: LinkSecret, Terminating: true},
		{APIVersion: "rbac.authorization.k8s.io/v1", Kind: "Role", Name: "x;touch $HOME-pwned-by-paste #", PartOf: PartOf},
		{APIVersion: "v1", Kind: "Pod", Name: AgentName + "-5d4f8-x2x9z", Labels: agentsLabels("5d4f8"), Terminating: true},
		{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: AgentName + "-5d4f8", Labels: agentsLabels("5d4f8"), Finalizers: []string{"example.com/x"}},
		// With the agent's names and without its labels: not the agent's,
		// and no command for it.
		{APIVersion: "v1", Kind: "Pod", Name: AgentName + "-5d4f8-zzzzz", Terminating: true},
		{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: AgentName + "-eu-cb75fc88d", Labels: agentsLabels("cb75fc88d")},
		{APIVersion: "example.com/v1", Kind: "Widget", Name: "w", Owners: []Owner{{"Deployment", AgentName}}},
	}}
	text := left.ByHand()
	prefix := `kubectl --kubeconfig '/home/o'\''brien/my clusters/kube config' --context 'admin@prod; rm -rf ~' `
	for _, want := range []string{
		"    " + prefix + "get secrets.v1. minosd-agent-link --namespace minosd-system -o 'jsonpath={.metadata.deletionTimestamp} {.metadata.finalizers}'\n",
		"    " + prefix + `patch secrets.v1. minosd-agent-link --namespace minosd-system --type=merge -p '{"metadata":{"finalizers":null}}'` + "\n",
		"    " + prefix + "delete secrets.v1. minosd-agent-link --namespace minosd-system\n",
		"    " + prefix + "delete pods.v1. minosd-agent-5d4f8-x2x9z --namespace minosd-system --grace-period=0 --force\n",
		"That removes the entry, not the container",
		"detach will then report a clean cluster all the same",
		"    " + prefix + "delete replicasets.v1.apps minosd-agent-5d4f8 --namespace minosd-system\n",
		"its pods are then no longer its own: they keep running until they are\n  deleted themselves, which the next run of detach does, by their names and their labels",
		"Pod minosd-system/minosd-agent-5d4f8-zzzzz:\n  no command is printed for it",
		"ReplicaSet.apps minosd-system/minosd-agent-eu-cb75fc88d:\n  no command is printed for it",
		"Role.rbac.authorization.k8s.io minosd-system/\"x;touch $HOME-pwned-by-paste #\":\n  no command is printed for it",
		"Widget.example.com minosd-system/w:\n  no command is printed for it",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the commands by hand lack %q:\n%s", want, text)
		}
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "kubectl ") && (strings.Contains(line, "pwned") || strings.Contains(line, "Widget") || strings.Contains(line, "zzzzz") || strings.Contains(line, "-eu-") || !strings.HasPrefix(line, "    "+prefix)) {
			t.Errorf("a command that must not be printed, or not like this: %q", line)
		}
	}
	// Every other command the package prints for pasting.
	for _, cmd := range []string{a.unusableRecordStays(), (&ForeignNamespaceError{access: a}).WayOut()} {
		if !strings.Contains(cmd, prefix) || strings.Count(cmd, "kubectl ") != strings.Count(cmd, prefix) {
			t.Errorf("a command without the files of the run, or unquoted: %s", cmd)
		}
	}
	for s, want := range map[string]string{"plain-1.2_3": "plain-1.2_3", "": "''", "a b": "'a b'", "a'b": `'a'\''b'`, "$x": "'$x'", "a\nb": "'a\nb'", "~": "'~'", "*": "'*'", "#": "'#'"} {
		if got := shellQuote(s); got != want {
			t.Errorf("shellQuote(%q) = %s, want %s", s, got, want)
		}
	}
}

// TestWhatIsShown pins how a string of a cluster is printed.
func TestWhatIsShown(t *testing.T) {
	for s, want := range map[string]string{
		"example.com/planted": "example.com/planted", "foregroundDeletion": "foregroundDeletion", "minosd-agent": "minosd-agent",
		"a b": `"a b"`, "a\tb": `"a\tb"`, "\x1b[31m": `"\x1b[31m"`, "": `""`, "é": `"\u00e9"`, "a\u202eb": `"a\u202eb"`,
		strings.Repeat("a", 81): `"` + strings.Repeat("a", 80) + `" (cut; 81 bytes)`,
	} {
		if got := show(s); got != want {
			t.Errorf("show(%q) = %s, want %s", s, got, want)
		}
	}
	for name, want := range map[string]bool{
		"minosd-agent": true, "a.b-c": true, "a": true, "": false, "A": false, "a_b": false, "-a": false, "a-": false, ".a": false,
		"a b": false, "a\n": false, "a/b": false, "a:b": false, "é": false, strings.Repeat("a", 253): true, strings.Repeat("a", 254): false,
	} {
		if safeName(name) != want {
			t.Errorf("safeName(%q) = %v", name, !want)
		}
	}
	if got := clean("a\x1b[31mb\tc\nd\x00\u202e"); got != "a\\u001b[31mb c\nd\\u0000\\u202e" {
		t.Errorf("clean: %q", got)
	}
	e := &ToolError{Bin: "kubectl", Args: []string{"get"}, Err: errors.New("exit status 1"), Stderr: "Error: \x1b[2Jsecrets \"x\ty\" not found"}
	if strings.ContainsAny(e.Error(), "\x1b\t") {
		t.Errorf("the message of a tool is printed with its control characters: %q", e.Error())
	}
}

// TestAnAnswerOfAnotherShapeIsRefused: whatever kubectl prints that is not
// what was asked for is refused whole, and nothing is guessed from it.
func TestAnAnswerOfAnotherShapeIsRefused(t *testing.T) {
	cases := []struct{ on, answer string }{
		{"get namespaces.v1. " + Namespace + " --ignore-not-found -o json", `minosd-system	minosd	`},
		{"get namespaces.v1. " + Namespace + " --ignore-not-found -o json", `{"kind":"Namespace","metadata":{"name":"kube-system"}}`},
		{"get namespaces.v1. " + Namespace + " --ignore-not-found -o json", `{"kind":"Namespace","metadata":{"name":"minosd-system"}} {"x":1}`},
		{"api-resources", "configmaps\nsecrets; rm\n"},
		{"api-resources", "configmaps\n--all-namespaces\n"},
		{listedKinds + " --namespace " + Namespace + " -o json", "v1\tSecret\tminosd-agent-link\tminosd\t\t\t\n"},
		{listedKinds + " --namespace " + Namespace + " -o json", `{"kind":"List","items":[{"apiVersion":"v1","kind":"ConfigMap"}]}`},
		{listedKinds + " --namespace " + Namespace + " -o json", `{"kind":"List","items":[{"apiVersion":"v1","kind":"Secret","metadata":{"name":"x","namespace":"minosd-system"},"data":{"k":"dg=="}}]}`},
		{listedKinds + " --namespace " + Namespace + " -o json", `{"kind":"ConfigMap","metadata":{"name":"x","namespace":"minosd-system"}}`},
		{listedKinds + " --namespace " + Namespace + " -o json", `{"kind":"List","items":[]}{"kind":"List","items":[]}`},
		{"get secrets.v1. --namespace " + Namespace + " -o jsonpath", `map[name:minosd-agent-link namespace:minosd-system]`},
		{"get secrets.v1. --namespace " + Namespace + " -o jsonpath", `{"name":"minosd-agent-link","namespace":"kube-system"}`},
		{"get secrets.v1. --namespace " + Namespace + " -o jsonpath", `{"name":"minosd-agent-link","namespace":"minosd-system"} trailing`},
		{"get configmaps.v1. " + RecordConfigMap, RecordConfigMap + "\n{}"},
		{"get configmaps.v1. " + RecordConfigMap, `{"kind":"ConfigMap","metadata":{"name":"other","namespace":"minosd-system"},"data":{}}`},
		{"get customresourcedefinitions", "customresourcedefinition.apiextensions.k8s.io/other\n"},
		{"get serviceaccounts.v1alpha1.talos.dev", "minosd-system/minosd-agent-talos-secrets\n"},
		{"get endpointslices", "endpointslice.discovery.k8s.io/talos-ipv4\n"},
		{"get ipaddresses", "services/default/talos\n"},
		{"get configmaps.v1. " + RemainInventory, RemainInventoryKey + "\n"},
	}
	for _, c := range cases {
		f, a, _, _ := attached(t, "v1.14.5")
		f.mutations = nil
		a.Runner = &answers{fakeCluster: f, on: c.on, answer: c.answer}
		if plan, err := a.BuildPlan(context.Background()); err == nil {
			t.Errorf("a plan was built from %q in answer to %q: %+v", c.answer, c.on, plan.Ours)
		} else if strings.Contains(err.Error(), "rm") || strings.Contains(err.Error(), "dg==") || strings.Contains(err.Error(), "trailing") {
			t.Errorf("the error repeats the answer: %v", err)
		}
		if len(f.mutations) != 0 {
			t.Errorf("the cluster was changed: %v", f.mutations)
		}
	}
}

// answers gives one fixed answer to every command that contains a text.
type answers struct {
	*fakeCluster
	on, answer string
}

func (r *answers) Run(ctx context.Context, bin string, args []string, stdin []byte) ([]byte, error) {
	if strings.Contains(strings.Join(args, " "), r.on) {
		return []byte(r.answer), nil
	}
	return r.fakeCluster.Run(ctx, bin, args, stdin)
}
