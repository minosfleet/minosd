package format

import (
	"slices"
	"strings"
	"testing"
)

func kinds(cs []Change) []ChangeKind {
	var out []ChangeKind
	for _, c := range cs {
		out = append(out, c.Kind)
	}
	return out
}

func reasons(rs []Refusal) []Reason {
	var out []Reason
	for _, r := range rs {
		out = append(out, r.Reason)
	}
	return out
}

// wantText runs an action and wants exactly out, with changes of the kinds
// given.
func wantText(t *testing.T, a Action, in, out string, want ...ChangeKind) Result {
	t.Helper()
	r := Do(in, a)
	if len(r.Refusals) > 0 {
		t.Fatalf("refused: %+v", r.Refusals)
	}
	if r.Text != out {
		t.Errorf("text:\n%s\nwant:\n%s", r.Text, out)
	}
	if got := kinds(r.Changes); !slices.Equal(got, want) {
		t.Errorf("changes %q, want %q: %+v", got, want, r.Changes)
	}
	return r
}

func wantRefused(t *testing.T, a Action, in string, want ...Reason) Result {
	t.Helper()
	r := Do(in, a)
	if r.Text != "" {
		t.Errorf("a refused call gave a text:\n%s", r.Text)
	}
	if got := reasons(r.Refusals); !slices.Equal(got, want) {
		t.Errorf("refusals %q, want %q: %+v", got, want, r.Refusals)
	}
	return r
}

func TestLayout(t *testing.T) {
	t.Run("a comment above a separator stays when the next document opens with two blocks of comments (yaml/go-yaml#416)", func(t *testing.T) {
		in := "machine:\n    sysctls:\n        a: \"1\"\n# above the separator\n---\n# block one\n\n# block two\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n    a: b\n"
		out := "machine:\n  sysctls:\n    a: \"1\"\n# above the separator\n---\n# block one\n\n# block two\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  a: b\n"
		wantText(t, Layout, in, out, ChangeLayout)
	})
	t.Run("CRLF line ends become LF and every comment stays", func(t *testing.T) {
		in := "machine: # top\r\n  sysctls:\r\n    # head\r\n    a: '1' # line\r\n"
		out := "machine: # top\n  sysctls:\n    # head\n    a: \"1\" # line\n"
		wantText(t, Layout, in, out, ChangeLayout, ChangeLineEnds)
	})
	t.Run("one quoting style: plain where it reads back the same, double quotes otherwise", func(t *testing.T) {
		long := strings.Repeat("a", 40) + " " + strings.Repeat("b", 60) + " " + strings.Repeat("c", 30)
		in := "machine:\n  nodeLabels:\n    a: 'x'\n    b: \"123\"\n    e: 'yes'\n    h: 'a #b'\n    i: \"plain\"\n    j: 'it''s'\n    long: \"" + long + "\"\n"
		out := "machine:\n  nodeLabels:\n    a: x\n    b: \"123\"\n    e: \"yes\"\n    h: \"a #b\"\n    i: plain\n    j: it's\n    long: " + long + "\n"
		wantText(t, Layout, in, out, ChangeLayout)
	})
	t.Run("a block scalar keeps its content, a # in it included", func(t *testing.T) {
		in := "machine:\n    files:\n        - content: |\n              line one\n              # not a comment\n          path: /x\n    kernel:\n        args: [a, b]\n# foot of doc\n"
		out := "machine:\n  files:\n    - content: |\n        line one\n        # not a comment\n      path: /x\n  kernel:\n    args: [a, b]\n# foot of doc\n"
		wantText(t, Layout, in, out, ChangeLayout)
	})
	t.Run("a part with comments only stays, between its separators", func(t *testing.T) {
		in := "# header only\n---\nmachine:\n  sysctls:\n    a: \"1\"\n---\n# a part with no data\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  a: b\n"
		wantText(t, Layout, in, in)
	})
	t.Run("a comment on a separator line opens the next document", func(t *testing.T) {
		in := "machine:\n  sysctls:\n    a: \"1\"\n--- # the node\napiVersion: v1alpha1\nkind: KubeNodeConfig\n"
		out := "machine:\n  sysctls:\n    a: \"1\"\n---\n# the node\napiVersion: v1alpha1\nkind: KubeNodeConfig\n"
		wantText(t, Layout, in, out, ChangeLayout)
	})
	t.Run("a laid out text is left as it is, with no change said", func(t *testing.T) {
		in := "machine:\n  sysctls:\n    a: \"1\"\n"
		wantText(t, Layout, in, in)
	})
	t.Run("a separator with more on its line is not read", func(t *testing.T) {
		wantRefused(t, Layout, "machine:\n  sysctls:\n    a: \"1\"\n--- !x\napiVersion: v1alpha1\n", NotFormattable)
	})
}

func TestSchemaOrder(t *testing.T) {
	in := "cluster:\n  apiServer:\n    extraArgs:\n      z: \"1\"\n      a: \"2\"\n# about the machine\nmachine:\n  zzz: unknown\n  # the kubelet\n  kubelet:\n    nodeIP:\n      validSubnets: [10.0.0.0/8]\n    image: x # pinned\n  sysctls:\n    b: \"1\"\n    a: \"2\"\n"
	out := "# about the machine\nmachine:\n  # the kubelet\n  kubelet:\n    image: x # pinned\n    nodeIP:\n      validSubnets: [\"10.0.0.0/8\"]\n  sysctls:\n    b: \"1\"\n    a: \"2\"\n  zzz: unknown\ncluster:\n  apiServer:\n    extraArgs:\n      z: \"1\"\n      a: \"2\"\n"
	r := wantText(t, SchemaOrder, in, out, ChangeLayout, ChangeFieldOrdered, ChangeFieldOrdered, ChangeFieldOrdered)
	var moved []string
	for _, c := range r.Changes[1:] {
		moved = append(moved, c.Path)
	}
	if want := []string{"machine.kubelet.nodeIP", "machine.zzz", "cluster"}; !slices.Equal(moved, want) {
		t.Errorf("moved %q, want %q (the maps' entries in the owner's order, unknown keys last)", moved, want)
	}

	t.Run("a moved field with a comment says that the comment moves", func(t *testing.T) {
		in := "machine:\n  # the sysctls\n  sysctls:\n    a: \"1\"\n  kubelet:\n    image: x\n"
		r := Do(in, SchemaOrder)
		if !slices.Contains(kinds(r.Changes), ChangeCommentMoved) {
			t.Errorf("no comment said to move: %+v", r.Changes)
		}
	})
	t.Run("a document of a kind Talos's types declare is ordered too", func(t *testing.T) {
		in := "labels:\n  a: b\nkind: KubeNodeConfig\napiVersion: v1alpha1\n"
		wantText(t, SchemaOrder, in, "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  a: b\n", ChangeFieldOrdered, ChangeFieldOrdered)
	})
	t.Run("a document of a kind the machinery does not know is left in its order", func(t *testing.T) {
		in := "kind: NoSuchConfig\napiVersion: v1alpha1\nb: 1\na: 2\n"
		wantText(t, SchemaOrder, in, in)
	})
}

func TestRewrite(t *testing.T) {
	t.Run("each move", func(t *testing.T) {
		for _, c := range []struct{ in, out string }{
			{"machine:\n  nodeLabels:\n    demo/patched: \"yes\"\n", "labels:\n  demo/patched: \"yes\"\n"},
			{"machine:\n  nodeAnnotations:\n    rack: r1\n", "annotations:\n  rack: r1\n"},
			{"machine:\n  nodeTaints:\n    dedicated: web:NoSchedule\n", "taints:\n  dedicated: web:NoSchedule\n"},
			{"machine:\n  kubelet:\n    nodeIP:\n      validSubnets:\n        - \"10.0.0.0/8\"\n", "nodeIP:\n  validSubnets:\n    - \"10.0.0.0/8\"\n"},
			{"machine:\n  kubelet:\n    registerWithFQDN: true\n", "registerWithFQDN: true\n"},
			{"machine:\n  kubelet:\n    skipNodeRegistration: true\n", "skipNodeRegistration: true\n"},
		} {
			out := "apiVersion: v1alpha1\nkind: KubeNodeConfig\n" + c.out
			emptied := []ChangeKind{ChangeFieldMoved}
			if strings.Contains(c.in, "kubelet") {
				emptied = append(emptied, ChangeEmptiedRemoved)
			}
			emptied = append(emptied, ChangeEmptiedRemoved, ChangeEmptiedRemoved, ChangeDocumentAdded)
			wantText(t, Rewrite, c.in, out, emptied...)
		}
	})
	t.Run("all six, with every comment kept in the order of the text", func(t *testing.T) {
		in := "# the node settings\nmachine:\n  # labels of the web tier\n  nodeLabels:\n    tier: web # front\n  nodeAnnotations:\n    rack: r1\n  nodeTaints:\n    dedicated: \"web:NoSchedule\"\n  # kubelet settings\n  kubelet:\n    nodeIP:\n      validSubnets:\n        - 10.0.0.0/8\n    registerWithFQDN: true\n    skipNodeRegistration: false\n"
		out := "apiVersion: v1alpha1\nkind: KubeNodeConfig\n# the node settings\n# kubelet settings\nskipNodeRegistration: false\nregisterWithFQDN: true\nnodeIP:\n  validSubnets:\n    - \"10.0.0.0/8\"\n# labels of the web tier\nlabels:\n  tier: web # front\nannotations:\n  rack: r1\ntaints:\n  dedicated: web:NoSchedule\n"
		r := wantText(t, Rewrite, in, out, ChangeFieldMoved, ChangeFieldMoved, ChangeFieldMoved, ChangeFieldMoved, ChangeCommentMoved, ChangeFieldMoved, ChangeFieldMoved,
			ChangeEmptiedRemoved, ChangeEmptiedRemoved, ChangeEmptiedRemoved, ChangeCommentMoved, ChangeDocumentAdded, ChangeLayout)
		if m := r.Changes[10].Message; m != "2 comments of what is left empty move above skipNodeRegistration in KubeNodeConfig" {
			t.Errorf("the comments of emptied parents: %q", m)
		}
	})
	t.Run("the rest of the machine configuration stays, and only emptied parents go", func(t *testing.T) {
		in := "machine:\n  sysctls:\n    a: \"1\"\n  kubelet:\n    image: x\n    registerWithFQDN: true\n  nodeLabels:\n    a: b\n"
		out := "machine:\n  sysctls:\n    a: \"1\"\n  kubelet:\n    image: x\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nregisterWithFQDN: true\nlabels:\n  a: b\n"
		wantText(t, Rewrite, in, out, ChangeFieldMoved, ChangeFieldMoved, ChangeDocumentAdded)
	})
	t.Run("into the KubeNodeConfig the text has: old and new keys together, the same value said once", func(t *testing.T) {
		in := "machine:\n  nodeLabels:\n    a: \"1\" # old a\n    b: \"2\"\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  a: \"1\" # new a\n  c: \"3\"\n"
		out := "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  # old a\n  a: \"1\" # new a\n  c: \"3\"\n  b: \"2\"\n"
		wantText(t, Rewrite, in, out, ChangeFieldMoved, ChangeFieldMoved, ChangeCommentMoved, ChangeEmptiedRemoved, ChangeEmptiedRemoved)
	})
	t.Run("a scalar set alike in both places is said once", func(t *testing.T) {
		in := "machine:\n  kubelet:\n    registerWithFQDN: true\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nregisterWithFQDN: true\n"
		wantText(t, Rewrite, in, "apiVersion: v1alpha1\nkind: KubeNodeConfig\nregisterWithFQDN: true\n", ChangeFieldMoved, ChangeEmptiedRemoved, ChangeEmptiedRemoved, ChangeEmptiedRemoved)
	})
	t.Run("a key set differently in the old and new place is refused", func(t *testing.T) {
		wantRefused(t, Rewrite, "machine:\n  nodeLabels:\n    a: \"1\"\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  a: \"2\"\n", ConflictingValues)
		wantRefused(t, Rewrite, "machine:\n  kubelet:\n    registerWithFQDN: true\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nregisterWithFQDN: false\n", ConflictingValues)
	})
	t.Run("allowSchedulingOnControlPlanes and allowSchedulingOnMasters are a change of meaning, refused", func(t *testing.T) {
		wantRefused(t, Rewrite, "cluster:\n  allowSchedulingOnControlPlanes: true\nmachine:\n  nodeLabels:\n    a: b\n", ChangesMeaning)
		wantRefused(t, Rewrite, "cluster:\n  allowSchedulingOnMasters: false\n", ChangesMeaning)
	})
	t.Run("anchors, aliases and merge keys over the moved fields are refused", func(t *testing.T) {
		wantRefused(t, Rewrite, "machine:\n  nodeLabels: &l\n    a: b\n  nodeAnnotations: *l\n", Aliased, Aliased)
		wantRefused(t, Rewrite, "machine: &m\n  nodeLabels:\n    a: b\n", Aliased)
		wantRefused(t, Rewrite, "x: &base\n  a: b\nmachine:\n  nodeLabels:\n    <<: *base\n", Aliased)
	})
	t.Run("a text with nothing to move is left as it is", func(t *testing.T) {
		in := "machine:\n    sysctls:\n        a: '1'\n"
		r := Do(in, Rewrite)
		if r.Text == "" || len(r.Changes) != 0 || len(r.Refusals) != 0 {
			t.Errorf("%+v", r)
		}
	})
	t.Run("CRLF", func(t *testing.T) {
		wantText(t, Rewrite, "machine:\r\n  nodeLabels:\r\n    a: b # c\r\n", "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  a: b # c\n",
			ChangeLineEnds, ChangeFieldMoved, ChangeCommentMoved, ChangeEmptiedRemoved, ChangeEmptiedRemoved, ChangeDocumentAdded)
	})
	t.Run("a block scalar under a moved field moves whole", func(t *testing.T) {
		in := "machine:\n  nodeAnnotations:\n    note: |\n      first\n      # inside\n"
		wantText(t, Rewrite, in, "apiVersion: v1alpha1\nkind: KubeNodeConfig\nannotations:\n  note: |\n    first\n    # inside\n",
			ChangeFieldMoved, ChangeEmptiedRemoved, ChangeEmptiedRemoved, ChangeDocumentAdded)
	})
}

// The check of a result against its text, on results made wrong on
// purpose.
func TestTheCheckRefuses(t *testing.T) {
	text := "machine: # top\n  sysctls:\n    # head\n    a: \"1\"\n---\n# second\napiVersion: v1alpha1\nkind: KubeNodeConfig\n"
	for _, c := range []struct {
		name   string
		action Action
		out    string
		want   Reason
	}{
		{"a lost comment", Layout, "machine: # top\n  sysctls:\n    a: \"1\"\n---\n# second\napiVersion: v1alpha1\nkind: KubeNodeConfig\n", LostComment},
		{"a lost comment in schema order", SchemaOrder, "machine:\n  sysctls:\n    # head\n    a: \"1\"\n---\n# second\napiVersion: v1alpha1\nkind: KubeNodeConfig\n", LostComment},
		{"a comment moved across a separator in a layout", Layout, "machine: # top\n  sysctls:\n    # head\n    a: \"1\"\n# second\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\n", LostComment},
		{"a comment moved in a layout", Layout, "# head\nmachine: # top\n  sysctls:\n    a: \"1\"\n---\n# second\napiVersion: v1alpha1\nkind: KubeNodeConfig\n", LostComment},
		{"changed data", Layout, "machine: # top\n  sysctls:\n    # head\n    a: \"2\"\n---\n# second\napiVersion: v1alpha1\nkind: KubeNodeConfig\n", DataChanged},
		{"a changed type", Layout, "machine: # top\n  sysctls:\n    # head\n    a: 1\n---\n# second\napiVersion: v1alpha1\nkind: KubeNodeConfig\n", DataChanged},
		{"a lost document", Layout, "machine: # top\n  sysctls:\n    # head\n    a: \"1\"\n# second\n", DataChanged},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &formatter{action: c.action}
			f.verify(text, c.out)
			if got := reasons(f.refusals); !slices.Equal(got, []Reason{c.want}) {
				t.Errorf("refusals %q, want %q", got, c.want)
			}
		})
	}
	t.Run("a comment moved in schema order passes", func(t *testing.T) {
		f := &formatter{action: SchemaOrder}
		f.verify(text, "machine: # top\n  sysctls:\n    a: \"1\"\n    # head\n---\n# second\napiVersion: v1alpha1\nkind: KubeNodeConfig\n")
		if len(f.refusals) != 0 {
			t.Errorf("%+v", f.refusals)
		}
	})
	t.Run("a rewrite that does not move a field as plain data does is refused", func(t *testing.T) {
		in := "machine:\n  nodeLabels:\n    a: b\n"
		for _, out := range []string{
			"apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  a: c\n",
			"apiVersion: v1alpha1\nkind: KubeNodeConfig\nannotations:\n  a: b\n",
			"machine: {}\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  a: b\n",
		} {
			f := &formatter{action: Rewrite}
			f.verify(in, out)
			if got := reasons(f.refusals); !slices.Equal(got, []Reason{DataChanged}) {
				t.Errorf("%q: refusals %q", out, got)
			}
		}
	})
}

func TestCommentsAreReadFromTheText(t *testing.T) {
	text := "a: 'x #y' # one\nb: \"p #q\" # two\nc: http://h/#frag\nd: it's # three\ne: |\n  # inside a block\n  more\n#four\nf:\n  - |\n    # also inside\n  - g # five\n--- # six\nh: >-\n  folded # not a comment\n"
	got := flat(commentsByDocument(text))
	want := []string{"one", "two", "three", "four", "five", "six"}
	if !slices.Equal(got, want) {
		t.Errorf("comments %q, want %q", got, want)
	}
}

// A node label or taint the text removes is laid out, ordered and moved by
// Rewrite like any other key: the directive stays its value.
func TestARemovalIsFormattedAndMoved(t *testing.T) {
	untaint := "apiVersion: v1alpha1\nkind: KubeNodeConfig\ntaints:\n    node-role.kubernetes.io/control-plane:\n        $patch: delete\n"
	for _, a := range []Action{Layout, SchemaOrder} {
		if r := Do(untaint, a); len(r.Refusals) > 0 || r.Text == "" {
			t.Errorf("%v: %+v", a, r)
		}
	}
	r := Do("machine:\n  nodeTaints:\n    dedicated:\n      $patch: delete\n", Rewrite)
	if len(r.Refusals) > 0 || !strings.Contains(r.Text, "kind: KubeNodeConfig") || !strings.Contains(r.Text, "$patch: delete") || strings.Contains(r.Text, "nodeTaints") {
		t.Errorf("rewrite: %q %+v", r.Text, r.Refusals)
	}
}

// A tag of the settings stands where the owner wrote it, with its comment.
func TestTags(t *testing.T) {
	t.Run("stay on their fields through a layout and an order", func(t *testing.T) {
		in := "machine:\n    sysctls:\n        # gone\n        a: !remove\n        b: '1'\n    kubelet: !replace\n        image: x # pinned\n    registries:\n        config:\n            r.example:\n                auth:\n                    password: !kept\n"
		laid := "machine:\n  sysctls:\n    # gone\n    a: !remove\n    b: \"1\"\n  kubelet: !replace\n    image: x # pinned\n  registries:\n    config:\n      r.example:\n        auth:\n          password: !kept\n"
		wantText(t, Layout, in, laid, ChangeLayout)
		wantText(t, Layout, laid, laid)
		r := Do(laid, SchemaOrder)
		if !strings.Contains(r.Text, "machine:\n  kubelet: !replace\n    image: x # pinned\n") || !strings.Contains(r.Text, "    # gone\n    a: !remove\n") {
			t.Errorf("ordered: %+v\n%s", r.Refusals, r.Text)
		}
	})
	t.Run("a comment right after one is refused: the parser gives it to the next field", func(t *testing.T) {
		for in, line := range map[string]int{
			"machine:\n  sysctls:\n    a: !remove # why\n    b: \"1\"\n":                    3,
			"machine:\n  kubelet: !replace # why\n    image: x\n":                           2,
			"machine:\n  sysctls: {}\n---\napiVersion: v1alpha1\nkind: X\né: !kept # why\n": 6,
		} {
			for _, a := range []Action{Layout, SchemaOrder, Rewrite} {
				if r := wantRefused(t, a, in, LostComment); len(r.Refusals) == 1 && r.Refusals[0].Line != line {
					t.Errorf("%s: line %d, want %d", a, r.Refusals[0].Line, line)
				}
			}
		}
		wantText(t, Layout, "a: !replace {} # why\nc: 2\n", "a: !replace {} # why\nc: 2\n")
	})
	t.Run("a rewrite moves no field a tag stands on, over or in, and merges into none", func(t *testing.T) {
		for _, in := range []string{
			"machine:\n  nodeLabels: !replace\n    a: b\n",
			"machine:\n  nodeLabels:\n    a: !remove\n",
			"machine:\n  kubelet: !replace\n    nodeIP: {validSubnets: [10.0.0.0/8]}\n",
			"machine:\n  nodeLabels:\n    a: b\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels: !replace\n  c: d\n",
			"machine:\n  nodeLabels:\n    a: b\n---\n!replace\napiVersion: v1alpha1\nkind: KubeNodeConfig\n",
		} {
			wantRefused(t, Rewrite, in, ChangesMeaning)
		}
		// A tag elsewhere does not stand in its way.
		r := Do("machine:\n  nodeLabels:\n    a: b\n  sysctls:\n    c: !remove\n", Rewrite)
		if want := "machine:\n  sysctls:\n    c: !remove\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  a: b\n"; r.Text != want {
			t.Errorf("rewritten: %+v\n%s", r.Refusals, r.Text)
		}
	})
	t.Run("a result with a tag lost or moved is refused", func(t *testing.T) {
		in := "machine:\n  sysctls:\n    a: !remove\n    b: \"\"\n"
		for _, out := range []string{"machine:\n  sysctls:\n    a: \"\"\n    b: \"\"\n", "machine:\n  sysctls:\n    a: \"\"\n    b: !remove\n"} {
			f := &formatter{action: Layout}
			f.verify(in, out)
			if got := reasons(f.refusals); !slices.Equal(got, []Reason{DataChanged}) {
				t.Errorf("refusals %q for\n%s", got, out)
			}
		}
	})
}
