package apply

import (
	"errors"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"

	"github.com/minosfleet/minosd/internal/agent/compare"
	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// The owner's labels of each line, two of them, and the removal of one.
var (
	twoLabels = map[string]string{
		"1.13": "machine:\n  nodeLabels:\n    minosd.io/apply-test: \"1\"\n    minosd.io/stays: \"1\"\n",
		"1.14": "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  minosd.io/apply-test: \"1\"\n  minosd.io/stays: \"1\"\n",
	}
	labelRemoval = map[string]intent.Removal{
		"1.13": {Names: []string{"machine", "nodeLabels", "minosd.io/apply-test"}},
		"1.14": {APIVersion: "v1alpha1", Kind: "KubeNodeConfig", Names: []string{"labels", "minosd.io/apply-test"}},
	}
)

func removalLeaves(t *testing.T, line string) []intent.Leaf {
	t.Helper()
	l, err := intent.RemovalLeaves([]intent.Removal{labelRemoval[line]})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// A removal differs where the machine has the field, is met where it has
// not, and is built as Talos's own delete of that field and nothing else;
// built again, nothing changes.
func TestBuildRemovesTheFieldAndNothingElse(t *testing.T) {
	for _, line := range []string{"1.13", "1.14"} {
		for _, mt := range []machine.Type{machine.TypeControlPlane, machine.TypeWorker} {
			raw := node(t, line, mt, twoLabels[line])
			l := removalLeaves(t, line)
			now, err := compare.Machine(raw, tags[line], l)
			if err != nil || len(now) != 1 || now[0].State != linkclient.Differs {
				t.Fatalf("%s %s: a removal of a field the machine has: %v %v", line, mt, now, err)
			}
			out, why := Build(raw, tags[line], l, nil)
			if why != "" {
				t.Fatalf("%s %s: refused: %s", line, mt, why)
			}
			before, _ := loadQuiet(raw)
			after, _ := loadQuiet(out)
			fb, _ := flatten(before)
			fa, _ := flatten(after)
			ch := changes(fb, fa)
			if len(ch) != 1 || !strings.HasSuffix(ch[0], "minosd.io/apply-test") {
				t.Errorf("%s %s: the result changes %q, want the one label", line, mt, ch)
			}
			for k := range fa {
				if strings.HasSuffix(k, "minosd.io/apply-test") {
					t.Errorf("%s %s: the removed label is still there", line, mt)
				}
			}
			got, err := compare.Machine(out, tags[line], l)
			if err != nil || got[0].State != linkclient.Matches {
				t.Errorf("%s %s: the removal is not met after it was built: %v %v", line, mt, got, err)
			}
			if _, why := Build(out, tags[line], l, nil); why != ReasonNoChange {
				t.Errorf("%s %s: built again gives %q, want %q", line, mt, why, ReasonNoChange)
			}
		}
	}
}

// A removal of a field the machine never had is met, and nothing is sent;
// with a set leaf beside it, only the set is patched (Talos refuses to
// delete a field that is not there).
func TestARemovalOfAnAbsentFieldIsMet(t *testing.T) {
	for _, line := range []string{"1.13", "1.14"} {
		raw := node(t, line, machine.TypeWorker, "")
		l := removalLeaves(t, line)
		got, err := compare.Machine(raw, tags[line], l)
		if err != nil || got[0].State != linkclient.Matches {
			t.Errorf("%s: a removal of an absent field: %v %v", line, got, err)
		}
		if _, why := Build(raw, tags[line], l, nil); why != ReasonNoChange {
			t.Errorf("%s: a removal of an absent field builds %q, want %q", line, why, ReasonNoChange)
		}
		mixed := append(leaves(t, strings.ReplaceAll(labels[line], "apply-test", "other")), l...)
		got, err = compare.Machine(raw, tags[line], mixed)
		if err != nil || got[0].State != linkclient.Absent || got[1].State != linkclient.Matches {
			t.Errorf("%s: a set beside an absent removal: %v %v", line, got, err)
		}
		if _, why := Build(raw, tags[line], mixed, nil); why != "" {
			t.Errorf("%s: a set beside an absent removal is refused: %s", line, why)
		}
	}
}

// Every gate still holds for a removal, on a configuration that has the
// field: one the manage mode never changes, one that locks the hub out,
// and a secret (the classification refuses it first).
func TestBuildRefusesARemovalOffTheLiveList(t *testing.T) {
	for _, line := range []string{"1.13", "1.14"} {
		for _, c := range []struct {
			names []string
			own   string
			want  Reason
		}{
			{[]string{"machine", "features", "kubernetesTalosAPIAccess", "enabled"}, "machine:\n  features:\n    kubernetesTalosAPIAccess:\n      enabled: true\n      allowedRoles: [os:reader]\n      allowedKubernetesNamespaces: [minosd-system]\n", ReasonNotLive},
			{[]string{"cluster", "apiServer", "extraArgs", "bind-address"}, "cluster:\n  apiServer:\n    extraArgs:\n      bind-address: 0.0.0.0\n", ReasonLocksOut},
		} {
			raw := node(t, line, machine.TypeControlPlane, c.own)
			l, err := intent.RemovalLeaves([]intent.Removal{{Names: c.names}})
			if err != nil {
				t.Fatal(err)
			}
			if got, err := compare.Machine(raw, tags[line], l); err != nil || got[0].State != linkclient.Differs {
				t.Fatalf("%s: the configuration does not have %v: %v %v", line, c.names, got, err)
			}
			if _, why := Build(raw, tags[line], l, livelist.Words); why != c.want {
				t.Errorf("%s: the removal of %v builds %q, want %q", line, c.names, why, c.want)
			}
		}
	}
	// A field Talos redacts never becomes a removal the agent could build.
	if _, err := intent.RemovalLeaves([]intent.Removal{{Names: []string{"machine", "token"}}}); !errors.Is(err, intent.ErrRemoval) {
		t.Errorf("a removal of machine.token: %v", err)
	}
}

// A removal never deletes a map or a list the machine holds, whatever the
// hub says: it is invalid there and nothing is built.
func TestARemovalOfAMapOrAListIsRefused(t *testing.T) {
	for _, line := range []string{"1.13", "1.14"} {
		raw := node(t, line, machine.TypeWorker, "machine:\n  nodeLabels:\n    x: \"1\"\n  time:\n    servers:\n      - a.example.org\n")
		for _, names := range [][]string{{"machine", "nodeLabels"}, {"machine", "time", "servers"}, {"machine", "network"}, {"machine", "kubelet"}} {
			// Made by hand: the hub's own checks refuse some of these
			// before they reach an agent; the agent must refuse them all.
			l := []intent.Leaf{{Path: intent.Path{Document: "v1alpha1", Path: intent.RenderNames(names)}, Names: names,
				Value: intent.DeleteMarker(), Identity: map[string]string{}, Remove: true}}
			got, err := compare.Machine(raw, tags[line], l)
			if err != nil || (got[0].State != linkclient.Invalid && got[0].State != linkclient.Matches) {
				t.Errorf("%s: the removal of %v is judged %v %v, want invalid", line, names, got, err)
			}
			if _, why := Build(raw, tags[line], l, nil); why != ReasonInvalid && why != ReasonNoChange {
				t.Errorf("%s: the removal of %v builds %q", line, names, why)
			}
			if after, _ := Build(raw, tags[line], l, nil); after != nil {
				t.Errorf("%s: the removal of %v gives a configuration", line, names)
			}
		}
	}
}

// A key of machine.nodeAnnotations is removed as a label is: the
// comparison applies a removal as the engine does, on the bytes.
func TestAnAnnotationKeyIsRemoved(t *testing.T) {
	for _, line := range []string{"1.13", "1.14"} {
		raw := node(t, line, machine.TypeWorker, "machine:\n  nodeAnnotations:\n    only: \"1\"\n    other: \"1\"\n")
		l, err := intent.RemovalLeaves([]intent.Removal{{Names: []string{"machine", "nodeAnnotations", "only"}}})
		if err != nil {
			t.Fatal(err)
		}
		got, err := compare.Machine(raw, tags[line], l)
		if err != nil || got[0].State != linkclient.Differs {
			t.Fatalf("%s: an annotation key removal is judged %+v %v", line, got, err)
		}
		out, why := Build(raw, tags[line], l, nil)
		if why != "" || strings.Contains(string(out), "only:") {
			t.Errorf("%s: an annotation key removal builds %q", line, why)
		}
	}
}

// A removal of a field Talos does not write out (one at its default) is
// met, and nothing is built: the comparison and the build agree.
func TestARemovalOfAFieldAtItsDefaultIsMet(t *testing.T) {
	for line, names := range map[string][]string{"1.13": {"machine", "install", "image"}, "1.14": {"machine", "nodeLabels", "minosd-absent"}} {
		raw := node(t, line, machine.TypeWorker, "")
		l, err := intent.RemovalLeaves([]intent.Removal{{Names: names}})
		if err != nil {
			t.Fatal(err)
		}
		if got, err := compare.Machine(raw, tags[line], l); err != nil || got[0].State != linkclient.Matches {
			t.Errorf("%s: the removal of %v is judged %v %v, want matches", line, names, got, err)
		}
		if _, why := Build(raw, tags[line], l, nil); why != ReasonNoChange {
			t.Errorf("%s: the removal of %v builds %q, want %q", line, names, why, ReasonNoChange)
		}
	}
}

// The text's own removal of the control plane's taint on Talos 1.14 (a
// single control plane that takes workloads): it differs on a control
// plane, is met on a worker, and is built as the delete of that taint
// alone.
func TestATextRemovesTheControlPlaneTaint(t *testing.T) {
	l, err := intent.Leaves("apiVersion: v1alpha1\nkind: KubeNodeConfig\ntaints:\n  node-role.kubernetes.io/control-plane:\n    $patch: delete\n")
	if err != nil {
		t.Fatal(err)
	}
	worker := node(t, "1.14", machine.TypeWorker, "")
	if got, err := compare.Machine(worker, tags["1.14"], l); err != nil || got[0].State != linkclient.Matches {
		t.Errorf("a worker: %v %v", got, err)
	}
	raw := node(t, "1.14", machine.TypeControlPlane, "")
	if got, err := compare.Machine(raw, tags["1.14"], l); err != nil || got[0].State != linkclient.Differs {
		t.Fatalf("a control plane: %v %v", got, err)
	}
	out, why := Build(raw, tags["1.14"], l, nil)
	if why != "" {
		t.Fatalf("refused: %s", why)
	}
	before, _ := loadQuiet(raw)
	after, _ := loadQuiet(out)
	fb, _ := flatten(before)
	fa, _ := flatten(after)
	if ch := changes(fb, fa); len(ch) != 1 || !strings.HasSuffix(ch[0], "node-role.kubernetes.io/control-plane") || !strings.Contains(ch[0], "taints") {
		t.Errorf("the result changes %q, want the one taint", ch)
	}
	if got, err := compare.Machine(out, tags["1.14"], l); err != nil || got[0].State != linkclient.Matches {
		t.Errorf("not met after it was built: %v %v", got, err)
	}
}
