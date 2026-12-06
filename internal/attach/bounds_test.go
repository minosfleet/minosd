package attach

import (
	"strings"
	"testing"
)

// What bounds the agent is applied with force and read back, and what the
// agent keeps is looked at before attach takes it over.

const boundsMarker = "MARKER-a-value-of-the-cluster"

func spec(f *fakeCluster, apiVersion, kind, name string) map[string]any {
	e := f.find(apiVersion, kind, name)
	if e.Body == nil {
		e.Body = map[string]any{}
	}
	s, _ := e.Body["spec"].(map[string]any)
	if s == nil {
		s = map[string]any{}
		e.Body["spec"] = s
	}
	return s
}

// TestAttachReadsBackWhatBoundsTheAgent: a forced apply sets the fields the
// file names and leaves the others. Attach names the empty list of rules of
// its NetworkPolicy, so that a rule someone added goes; and it reads its
// ServiceAccount, Roles, RoleBindings and NetworkPolicy back and stops,
// before it changes a machine, when one holds a field the file does not.
func TestAttachReadsBackWhatBoundsTheAgent(t *testing.T) {
	const np, sa = "networking.k8s.io/v1", "v1"
	cases := []struct {
		name    string
		prepare func(f *fakeCluster)
		differs string // where the cluster differs from the file; empty when attach must go through
	}{
		{"nothing was changed", func(f *fakeCluster) {}, ""},
		{"a rule that lets connections in was added to the NetworkPolicy", func(f *fakeCluster) {
			spec(f, np, "NetworkPolicy", AgentName)["ingress"] = []any{map[string]any{"from": []any{map[string]any{"ipBlock": map[string]any{"cidr": "0.0.0.0/0"}}}}}
		}, ""},
		{"the owner listed Egress among the policy types", func(f *fakeCluster) {
			spec(f, np, "NetworkPolicy", AgentName)["policyTypes"] = []any{"Ingress", "Egress"}
		}, ""},
		{"the pod selector was widened", func(f *fakeCluster) {
			spec(f, np, "NetworkPolicy", AgentName)["podSelector"] = map[string]any{}
		}, ""},
		{"rules for connections out were added to the NetworkPolicy", func(f *fakeCluster) {
			spec(f, np, "NetworkPolicy", AgentName)["egress"] = []any{map[string]any{"to": []any{map[string]any{"ipBlock": map[string]any{"cidr": boundsMarker}}}}}
		}, "NetworkPolicy.networking.k8s.io minosd-system/minosd-agent was applied with force, and read back from the cluster it does not hold what agent.yaml says: it differs at spec.egress."},
		{"a pull secret was put on the ServiceAccount", func(f *fakeCluster) {
			f.find(sa, "ServiceAccount", AgentName).Body["imagePullSecrets"] = []any{map[string]any{"name": boundsMarker}}
		}, "ServiceAccount minosd-system/minosd-agent was applied with force, and read back from the cluster it does not hold what agent.yaml says: it differs at imagePullSecrets."},
		{"a Secret was listed on the ServiceAccount", func(f *fakeCluster) {
			f.find(sa, "ServiceAccount", AgentName).Body["secrets"] = []any{map[string]any{"name": boundsMarker}}
		}, "it differs at secrets."},
		{"a field with a name of someone's choosing", func(f *fakeCluster) {
			f.find(sa, "ServiceAccount", AgentName).Body["a\tb\x1b[31m"] = boundsMarker
		}, `it differs at "a\tb\x1b[31m".`},
		{"a rule was added to the Role, and the binding names someone else", func(f *fakeCluster) {
			r := f.find("rbac.authorization.k8s.io/v1", "Role", AgentName)
			r.Body["rules"] = append(r.Body["rules"].([]any), map[string]any{"apiGroups": []any{""}, "resources": []any{"secrets"}, "verbs": []any{"create"}})
			f.find("rbac.authorization.k8s.io/v1", "RoleBinding", AgentName).Body["subjects"] = []any{map[string]any{"kind": "Group", "name": "system:authenticated"}}
		}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// An attach by hand left the bounds; then someone changed them.
			// There is no record, and no machine holds the feature yet.
			f, a, m, _ := attached(t, "v1.14.5")
			f.remove("v1", "ConfigMap", RecordConfigMap)
			f.record = ""
			f.conf["10.6.0.2"].doc = nil
			c.prepare(f)
			f.mutations, f.patched = nil, nil
			out, err := applyAgain(t, f, a, m)
			if c.differs == "" {
				if err != nil {
					t.Fatalf("attach: %v\n%s", err, out)
				}
				// The cluster holds what the file says, and nothing else.
				back, err := a.readNamespace(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				bounds, _, _, _ := splitAgentManifest(m.file(FileAgent))
				if err := checkBounds(bounds, withOutside(t, a, back.Entries)); err != nil {
					t.Errorf("after attach the bounds are not the file's: %v", err)
				}
				if s := spec(f, np, "NetworkPolicy", AgentName); len(s["ingress"].([]any)) != 0 || len(s["policyTypes"].([]any)) != 1 || len(s["podSelector"].(map[string]any)) != 1 {
					t.Errorf("the NetworkPolicy after attach: %v", s)
				}
				if !f.state("10.6.0.2").Enabled || !f.has("Deployment", AgentName) {
					t.Error("attach did not attach")
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.differs) || !strings.Contains(err.Error(), "No machine was changed by this run. The agent was not started by this run") {
				t.Fatalf("attach: %v\n%s", err, out)
			}
			if strings.Contains(err.Error()+out, boundsMarker) || strings.ContainsAny(err.Error(), "\t\x1b") {
				t.Errorf("the error carries a value of the cluster, or a control character: %q", err.Error())
			}
			if len(f.patched) != 0 || f.state("10.6.0.2").Enabled || contains(f.mutations, "pipe secret "+JoinTokenSecret) || contains(f.mutations, "apply Deployment/"+AgentName) || len(f.reviewsAt) != 5 {
				t.Errorf("the bounds differ, and attach went on: %v (reviews of the first attach: %v)", f.mutations, f.reviewsAt)
			}
			if strings.Contains(out, "read them back") {
				t.Errorf("attach says the bounds are the file's:\n%s", out)
			}
		})
	}
}

// TestFirstAttachRefusesAnObjectThatCarriesAnything: without a record, an
// object the agent writes into is taken only as attach creates it. Content
// of any kind, a finalizer, an owner reference or an annotation on it is
// someone's, and nothing says whose.
func TestFirstAttachRefusesAnObjectThatCarriesAnything(t *testing.T) {
	link := obj{APIVersion: "v1", Kind: "Secret", Name: LinkSecret, PartOf: PartOf}
	lease := obj{APIVersion: "coordination.k8s.io/v1", Kind: "Lease", Name: AgentName, PartOf: PartOf}
	cases := []struct {
		name string
		make func(f *fakeCluster)
		says string
	}{
		{"a finalizer on an empty Secret", func(f *fakeCluster) { o := link; o.Finalizers = []string{"example.com/x"}; f.add(o) },
			"Secret minosd-system/minosd-agent-link is already in the cluster and it carries 1 finalizer, and no record"},
		{"two owner references on an empty Secret", func(f *fakeCluster) { o := link; o.Owners = []string{"Nope/a", "Nope/b"}; f.noGC = true; f.add(o) },
			"it carries 2 owner references, and no record"},
		{"an annotation on an empty Secret", func(f *fakeCluster) { o := link; o.Annotations = map[string]string{"example.com/x": "y"}; f.add(o) },
			"it carries 1 annotation, and no record"},
		{"an empty Secret marked immutable", func(f *fakeCluster) { f.add(link); f.immutable[LinkSecret] = true },
			"it is marked immutable, and no record"},
		{"keys, immutable, a finalizer", func(f *fakeCluster) {
			o := link
			o.Finalizers = []string{"example.com/x"}
			f.add(o)
			f.content["Secret/"+LinkSecret], f.immutable[LinkSecret] = 2, true
		}, "it holds 2 keys, it is marked immutable, it carries 1 finalizer, and no record"},
		{"a Lease with a spec and no holder", func(f *fakeCluster) {
			o := lease
			o.Body = map[string]any{"spec": map[string]any{"leaseDurationSeconds": 15, "leaseTransitions": 3}}
			f.add(o)
		}, "Lease.coordination.k8s.io minosd-system/minosd-agent is already in the cluster and its spec is not empty, and no record"},
		{"a Lease with a field that is not its spec", func(f *fakeCluster) {
			o := lease
			o.Body = map[string]any{"data": map[string]any{"holder": "someone"}}
			f.add(o)
		}, "what kubectl printed about Lease.coordination.k8s.io minosd-system/minosd-agent cannot be read"},
		{"a Lease with a finalizer", func(f *fakeCluster) { o := lease; o.Finalizers = []string{"example.com/x", "orphan"}; f.add(o) },
			"it carries 2 finalizers, and no record"},
		{"a Lease with an owner reference", func(f *fakeCluster) {
			o := lease
			o.Owners = []string{"Deployment/" + AgentName}
			f.noGC = true
			f.add(o)
		},
			"it carries 1 owner reference, and no record"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeCluster(t, "v1.14.5")
			f.nsExists, f.nsLabeled = true, true
			c.make(f)
			m, err := render(testParams(t, Line114), testNow)
			if err != nil {
				t.Fatal(err)
			}
			out, err := applyAgain(t, f, f.access1(), m)
			if err == nil || !strings.Contains(err.Error(), c.says) || !strings.Contains(err.Error(), "Nothing was changed") {
				t.Fatalf("attach: %v\n%s", err, out)
			}
			if len(f.mutations) != 0 {
				t.Errorf("attach changed the cluster before it refused: %v", f.mutations)
			}
		})
	}

	// The same is looked at once more after the Roles were forced: until
	// then an agent of an earlier attach could create its Secret.
	t.Run("created while attach ran", func(t *testing.T) {
		f := newFakeCluster(t, "v1.14.5")
		listings := 0
		f.onListing = func() {
			// The namespace is not there at first: its first listing is the
			// one that reads the bounds back.
			if listings++; listings == 1 {
				f.add(obj{APIVersion: "v1", Kind: "Secret", Name: LinkSecret})
				f.content["Secret/"+LinkSecret] = 1
			}
		}
		m, err := render(testParams(t, Line114), testNow)
		if err != nil {
			t.Fatal(err)
		}
		out, err := applyAgain(t, f, f.access1(), m)
		if listings < 1 {
			t.Fatal("attach did not read the namespace back: the test tests nothing")
		}
		if err == nil || !strings.Contains(err.Error(), "Secret minosd-system/minosd-agent-link is already in the cluster and it holds 1 key, and no record") ||
			!strings.Contains(err.Error(), "No machine was changed by this run") {
			t.Fatalf("attach: %v\n%s", err, out)
		}
		if len(f.patched) != 0 || f.has("Deployment", AgentName) || len(f.reviewsAt) != 0 {
			t.Errorf("attach went on: %v", f.mutations)
		}
	})

	// What kubectl prints about a Secret is two letters, or it is refused.
	for _, shape := range []string{"xq", "ix", "xxii", "x\n", "held", `{"data":{"k":"dg=="}}`} {
		f := newFakeCluster(t, "v1.14.5")
		f.nsExists, f.nsLabeled = true, true
		f.add(link)
		a := f.access1()
		a.Runner = &answers{fakeCluster: f, on: "-o go-template=", answer: shape}
		m, err := render(testParams(t, Line114), testNow)
		if err != nil {
			t.Fatal(err)
		}
		if out, err := applyAgain(t, f, a, m); err == nil || !strings.Contains(err.Error(), "cannot be read") || len(f.mutations) != 0 {
			t.Errorf("the shape %q of a Secret was taken for an answer: %v\n%s", shape, err, out)
		}
	}
}

// TestTheAgentIsStartedLast: when an object the agent runs with is refused,
// the Deployment is not applied. And the record is never taken by force.
func TestTheAgentIsStartedLast(t *testing.T) {
	for _, key := range []string{"Lease/" + AgentName, "Secret/" + LinkSecret, "Secret/" + DigestKeySecret, "ConfigMap/" + HubConfigMap, "ServiceAccount/" + TalosServiceAccount} {
		t.Run(key, func(t *testing.T) {
			f := newFakeCluster(t, "v1.14.5")
			f.otherManager[key] = "an-admission-policy"
			m, err := render(testParams(t, Line114), testNow)
			if err != nil {
				t.Fatal(err)
			}
			out, err := applyAgain(t, f, f.access1(), m)
			if err == nil || !strings.Contains(err.Error(), "The agent was not started by this run") || strings.Contains(err.Error(), "No machine was changed") {
				t.Fatalf("attach: %v\n%s", err, out)
			}
			if f.has("Deployment", AgentName) || f.has("Pod", agentPod) || contains(f.mutations, "apply Deployment/"+AgentName) {
				t.Errorf("the agent was started without %s: %v", key, f.mutations)
			}
		})
	}
	t.Run("the record someone else wrote into", func(t *testing.T) {
		f, a, m, _ := attached(t, "v1.14.5")
		f.otherManager["ConfigMap/"+RecordConfigMap] = "kubectl-edit"
		f.mutations = nil
		out, err := applyAgain(t, f, a, m)
		if err == nil || !strings.Contains(err.Error(), `conflict with "kubectl-edit": ConfigMap/`+RecordConfigMap) || !strings.Contains(err.Error(), "KEEPS RUNNING") {
			t.Fatalf("attach over a record someone else wrote into: %v\n%s", err, out)
		}
		if strings.Join(f.mutations, " ") != "apply Namespace/"+Namespace {
			t.Errorf("changes: %v", f.mutations)
		}
	})
}

// TestCheckBounds: the comparison itself. An object of the file that is not
// in the cluster, a field more, a field less and a value that differs are
// each found; an empty list, an empty mapping and a null are a field that
// is not there, on either side.
func TestCheckBounds(t *testing.T) {
	m, err := render(testParams(t, Line114), testNow)
	if err != nil {
		t.Fatal(err)
	}
	bounds, _, _, err := splitAgentManifest(m.file(FileAgent))
	if err != nil {
		t.Fatal(err)
	}
	f, a, _, _ := attached(t, "v1.14.5")
	read := func() []Entry {
		t.Helper()
		ns, err := a.readNamespace(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return withOutside(t, a, ns.Entries)
	}
	if err := checkBounds(bounds, read()); err != nil {
		t.Fatalf("an attached cluster: %v", err)
	}
	role := func() *obj { return f.find("rbac.authorization.k8s.io/v1", "Role", DigestKeyRole) }
	binding := func() *obj { return f.find("rbac.authorization.k8s.io/v1", "RoleBinding", DigestKeyRole) }
	for name, c := range map[string]struct {
		change func()
		says   string
	}{
		"a Role is gone": {func() { f.remove("rbac.authorization.k8s.io/v1", "Role", DigestKeyRole) },
			"Role.rbac.authorization.k8s.io minosd-system/minosd-agent-digest-key was applied and is not in the cluster when it is read back"},
		"a verb more": {func() { role().Body["rules"].([]any)[0].(map[string]any)["verbs"] = []any{"get", "update", "delete"} }, "it differs at rules"},
		"no rules":    {func() { delete(role().Body, "rules") }, "it differs at rules"},
		"a subject more": {func() {
			b := binding()
			b.Body["subjects"] = append(b.Body["subjects"].([]any), map[string]any{"kind": "User", "name": "x"})
		}, "it differs at subjects"},
		"another Role":     {func() { binding().Body["roleRef"].(map[string]any)["name"] = AgentName }, "it differs at roleRef.name"},
		"the token mounts": {func() { f.find("v1", "ServiceAccount", AgentName).Body["automountServiceAccountToken"] = true }, "it differs at automountServiceAccountToken"},
		"no selector":      {func() { delete(spec(f, "networking.k8s.io/v1", "NetworkPolicy", AgentName), "podSelector") }, "it differs at spec.podSelector"},
	} {
		f, a, _, _ = attached(t, "v1.14.5")
		c.change()
		if err := checkBounds(bounds, read()); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// What is empty is not there.
	f, a, _, _ = attached(t, "v1.14.5")
	f.find("v1", "ServiceAccount", AgentName).Body["secrets"] = []any{}
	f.find("v1", "ServiceAccount", AgentName).Body["imagePullSecrets"] = nil
	spec(f, "networking.k8s.io/v1", "NetworkPolicy", AgentName)["egress"] = []any{}
	if err := checkBounds(bounds, read()); err != nil {
		t.Errorf("empty fields are taken for a difference: %v", err)
	}
	for _, pair := range [][2]any{
		{map[string]any{"spec": map[string]any{"ingress": []any{}, "policyTypes": []any{"Ingress"}}}, map[string]any{"spec": map[string]any{"policyTypes": []any{"Ingress"}}}},
		{map[string]any{"a": nil, "b": map[string]any{}, "c": false}, map[string]any{"c": false, "d": []any{}}},
		{map[string]any{}, nil},
	} {
		if d := differs(pair[0], pair[1], "", 2); d != nil {
			t.Errorf("%v and %v differ at %v", pair[0], pair[1], d)
		}
	}
	for at, pair := range map[string][2]any{
		"spec.ingress": {map[string]any{"spec": map[string]any{"ingress": []any{}}}, map[string]any{"spec": map[string]any{"ingress": []any{map[string]any{}}}}},
		"c":            {map[string]any{"c": false}, map[string]any{"c": true}},
		"rules":        {map[string]any{"rules": []any{"a", "b"}}, map[string]any{"rules": []any{"b", "a"}}},
	} {
		if d := differs(pair[0], pair[1], "", 2); strings.Join(d, ",") != at {
			t.Errorf("%v and %v differ at %v, want %s", pair[0], pair[1], d, at)
		}
	}
	if err := checkBounds([]byte("apiVersion: v1\nkind: Secret\nmetadata:\n  name: x\n"), read()); err == nil {
		t.Error("something that does not bound the agent was compared as if it did")
	}
	if err := checkBounds(nil, read()); err == nil {
		t.Error("nothing was compared, and that passed")
	}
}

// withOutside adds to the entries of the namespace what is in kube-system
// under the names of attach's Role and RoleBinding there: all that bounds
// the agent, as attach reads it back.
func withOutside(t *testing.T, a *Access, entries []Entry) []Entry {
	t.Helper()
	outside, err := a.readOutside(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return append(append([]Entry{}, entries...), outside...)
}
