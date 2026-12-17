package attach

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// detachOnce builds the plan and detaches, and returns what was printed.
func detachPrinted(t *testing.T, a *Access) (string, error) {
	t.Helper()
	var out bytes.Buffer
	plan, err := a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	plan.Print(&out, false)
	err = a.Detach(context.Background(), plan, &out)
	return out.String(), err
}

func outsideKinds(f *fakeCluster) []string {
	var out []string
	for _, e := range f.outside {
		out = append(out, e.Kind)
	}
	return out
}

// Attach creates the Role and RoleBinding in kube-system with attach's
// mark, and they hold what the file says.
func TestAttachCreatesTheRoleInKubeSystem(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	entries, err := a.readOutside(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ours, foreign := classifyOutside(entries)
	if len(ours) != len(Outside) || len(foreign) != 0 {
		t.Fatalf("outside the namespace after attach: ours %v, foreign %v (the model holds %v)", ours, foreign, outsideKinds(f))
	}
}

// An object in kube-system under the name of attach's Role or RoleBinding
// that does not carry attach's mark is someone else's: attach changes
// nothing at all, and says so.
func TestAttachDoesNotTakeOverAForeignRoleInKubeSystem(t *testing.T) {
	for _, kind := range []string{"Role", "RoleBinding"} {
		t.Run(kind, func(t *testing.T) {
			f := newFakeCluster(t, "v1.14.5")
			f.outside = append(f.outside, obj{APIVersion: "rbac.authorization.k8s.io/v1", Kind: kind, Name: ComponentsRBAC, InNamespace: OutsideNamespace,
				Body: map[string]any{"rules": []any{}}})
			a := f.access1()
			m, err := render(testParams(t, Line114), testNow)
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(t.TempDir(), "out")
			if err := m.Write(dir); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			err = a.Apply(context.Background(), m, dir, &out)
			if err == nil || !strings.Contains(err.Error(), "will not take it over") {
				t.Fatalf("attach over a foreign %s in kube-system: %v", kind, err)
			}
			if len(f.mutations) != 0 || len(f.patched) != 0 {
				t.Errorf("attach changed the cluster before it refused: %v", f.mutations)
			}
		})
	}
}

// Detach removes the Role and RoleBinding by their names, also when the
// namespace is gone already (deleted by hand), and leaves one that lost
// attach's mark.
func TestDetachRemovesTheRoleInKubeSystem(t *testing.T) {
	t.Run("with the namespace gone", func(t *testing.T) {
		f, a, _, _ := attached(t, "v1.14.5")
		f.nsExists, f.entries, f.record = false, nil, ""
		out, err := detachPrinted(t, a)
		var left *ConfigLeftError
		if err != nil && !errors.As(err, &left) {
			t.Fatalf("detach: %v\n%s", err, out)
		}
		if len(f.outside) != 0 {
			t.Errorf("left in kube-system: %v\n%s", outsideKinds(f), out)
		}
		for _, o := range Outside {
			if !strings.Contains(out, "removed "+o.ref()+"\n") {
				t.Errorf("detach does not say it removed %s:\n%s", o.ref(), out)
			}
		}
	})
	t.Run("one without the mark is left", func(t *testing.T) {
		f, a, _, _ := attached(t, "v1.14.5")
		for i := range f.outside {
			if f.outside[i].Kind == "Role" {
				delete(f.outside[i].Labels, LabelManagedBy)
			}
		}
		out, err := detachPrinted(t, a)
		if err != nil {
			t.Fatalf("detach: %v\n%s", err, out)
		}
		if k := outsideKinds(f); len(k) != 1 || k[0] != "Role" {
			t.Errorf("in kube-system after detach: %v, want the unmarked Role alone", k)
		}
		if !strings.Contains(out, "left: Role.rbac.authorization.k8s.io kube-system/"+ComponentsRBAC) {
			t.Errorf("detach does not say it leaves the unmarked Role:\n%s", out)
		}
	})
	t.Run("an attach before the Role leaves nothing to do", func(t *testing.T) {
		f, a, _, _ := attached(t, "v1.14.5")
		f.outside = nil
		f.mutations = nil
		out, err := detachPrinted(t, a)
		if err != nil {
			t.Fatalf("detach: %v\n%s", err, out)
		}
		for _, m := range f.mutations {
			if strings.Contains(m, OutsideNamespace) {
				t.Errorf("detach changed kube-system: %s", m)
			}
		}
	})
	t.Run("a delete that is refused is said, with the commands", func(t *testing.T) {
		f, a, _, _ := attached(t, "v1.14.5")
		f.refuseDelete = map[string]bool{OutsideNamespace + "/Role": true}
		out, err := detachPrinted(t, a)
		var left *OutsideLeftError
		if !errors.As(err, &left) || len(left.Objects) != 1 || left.Objects[0].Kind != "Role" {
			t.Fatalf("detach with the Role's delete refused: %v\n%s", err, out)
		}
		if by := left.ByHand(); !strings.Contains(by, "delete roles.v1.rbac.authorization.k8s.io "+ComponentsRBAC+" --namespace kube-system") {
			t.Errorf("the commands by hand:\n%s", by)
		}
		if f.nsExists {
			t.Error("the namespace stays though nothing of attach is left in it")
		}
	})
}
