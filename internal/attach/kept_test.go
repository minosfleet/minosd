package attach

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// A namespace that is left is not "detached", and a namespace that lost
// the label of attach is not touched any more.

// unlabelAt takes the label of attach off the namespace just before the
// command number at of a run is answered, and notes how many changes the
// cluster had seen once that command was done.
type unlabelAt struct {
	*fakeCluster
	at, n int
	fired bool
	after int
	// unreadable makes the namespace object unreadable from that command
	// on, instead of taking its label off.
	unreadable bool
}

func (u *unlabelAt) answer(ctx context.Context, bin string, args []string, stdin []byte) ([]byte, error) {
	if u.unreadable && u.fired && strings.Contains(strings.Join(args, " "), "get namespaces.v1. "+Namespace+" --ignore-not-found -o json") {
		return nil, errors.New("the API server did not answer")
	}
	return u.fakeCluster.Run(ctx, bin, args, stdin)
}

func (u *unlabelAt) Run(ctx context.Context, bin string, args []string, stdin []byte) ([]byte, error) {
	n := u.n
	u.n++
	if n != u.at {
		return u.answer(ctx, bin, args, stdin)
	}
	u.fired = true
	if !u.unreadable {
		u.nsLabeled = false
	}
	out, err := u.answer(ctx, bin, args, stdin)
	u.after = len(u.mutations)
	return out, err
}

// TestDetachChangesNothingAfterTheLabelIsGone: the label is taken off the
// namespace before each command of a whole detach in turn, reads included.
// The command that is under way then may still be a change, since it was
// checked before the label went; after it detach changes nothing: no
// object, no finalizer, no machine, not the namespace. And it does not end
// as if it were done.
func TestDetachChangesNothingAfterTheLabelIsGone(t *testing.T) {
	for _, version := range []string{"v1.13.12", "v1.14.5"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel() // each version's clusters are its own
			prepared := func() (*fakeCluster, *Access, *Plan) {
				f, a, _, _ := attached(t, version)
				// A finalizer detach takes off itself: one more kind of change.
				f.find("v1", "Secret", LinkSecret).Finalizers = []string{"example.com/planted"}
				plan, err := a.BuildPlan(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				f.mutations = nil
				return f, a, plan
			}
			f, a, plan := prepared()
			count := &unlabelAt{fakeCluster: f, at: -1}
			a.Runner = count
			if err := a.Detach(context.Background(), plan, &strings.Builder{}); err != nil || f.nsExists {
				t.Fatalf("the clean run: %v", err)
			}
			clean, total := f.mutations, count.n
			if len(talosChanges(f)) != 1 || !contains(clean, "unfinalize Secret/"+LinkSecret) || !contains(clean, "delete Namespace/"+Namespace) || total < 40 {
				t.Fatalf("the clean run does not change what this test is about (%d commands): %v", total, clean)
			}

			stoppedEarly, stoppedBeforeTheMachine := 0, 0
			for at := 0; at < total; at++ {
				f, a, plan := prepared()
				u := &unlabelAt{fakeCluster: f, at: at}
				a.Runner = u
				var report strings.Builder
				err := a.Detach(context.Background(), plan, &report)
				if !u.fired {
					t.Fatalf("command %d was never run", at)
				}
				if len(f.mutations) != u.after {
					t.Errorf("the label went before command %d, and detach still changed: %v\n%s", at, f.mutations[u.after:], report.String())
				}
				if strings.Join(f.mutations, "\n") != strings.Join(clean[:len(f.mutations)], "\n") {
					t.Errorf("command %d: the changes are not the first of the clean run: %v", at, f.mutations)
				}
				if !f.nsExists {
					continue // the label went after the namespace was asked to go
				}
				var foreign *ForeignNamespaceError
				var kept *NamespaceLeftError
				switch {
				case errors.As(err, &foreign) && len(f.mutations) == 0:
				case errors.As(err, &kept) && kept.LabelLost:
					stoppedEarly++
					if len(talosChanges(f)) == 0 {
						stoppedBeforeTheMachine++
					}
					if !strings.Contains(report.String(), "left the namespace minosd-system: it does not carry the label app.kubernetes.io/part-of=minosd\n") {
						t.Errorf("command %d: the report does not say why the namespace is left:\n%s", at, report.String())
					}
				default:
					t.Errorf("the label went before command %d, the namespace is there, and detach ended with: %v\n%s", at, err, report.String())
				}
			}
			if stoppedEarly < 20 || stoppedBeforeTheMachine < 10 {
				t.Errorf("only %d runs stopped on the way, %d of them before the machine: the test tries too little", stoppedEarly, stoppedBeforeTheMachine)
			}

			// The same when the label cannot be read any more: a check that
			// cannot decide refuses.
			stopped := 0
			for at := 0; at < total; at++ {
				f, a, plan := prepared()
				u := &unlabelAt{fakeCluster: f, at: at, unreadable: true}
				a.Runner = u
				var report strings.Builder
				err := a.Detach(context.Background(), plan, &report)
				if len(f.mutations) != u.after {
					t.Errorf("the namespace could not be read from command %d on, and detach still changed: %v\n%s", at, f.mutations[u.after:], report.String())
				}
				if !f.nsExists {
					continue
				}
				if err == nil {
					t.Errorf("the namespace could not be read from command %d on, it is there, and detach ended clean\n%s", at, report.String())
				} else if len(f.mutations) > 0 && strings.Contains(err.Error(), "still carries the label app.kubernetes.io/part-of=minosd could not be read (") {
					stopped++
				}
			}
			if stopped < 20 {
				t.Errorf("only %d runs stopped on the way for a label that could not be read: the test tries too little", stopped)
			}
		})
	}
}

// TestDetachWaitsForWhatNamesAnObjectOfAttachAsItsOwner: an object that
// is not attach's and names one of attach's as its owner is never deleted
// by detach. Kubernetes's garbage collector removes it some time after its
// owner went, and detach waits for that before it decides about the
// namespace. If a finalizer of someone's holds the object, the wait runs
// out: the namespace stays, and detach says what keeps it and ends with an
// error.
func TestDetachWaitsForWhatNamesAnObjectOfAttachAsItsOwner(t *testing.T) {
	dep := obj{APIVersion: "v1", Kind: "ConfigMap", Name: "theirs-follows", Owners: []string{"ServiceAccount/" + AgentName}}

	t.Run("the garbage collector takes a while", func(t *testing.T) {
		f, a, _, _ := attached(t, "v1.14.5")
		f.gcDelay = 6
		f.add(dep)
		f.mutations = nil
		listing, report, err := detachOf(t, a)
		if !strings.Contains(listing, "Not deleted by detach, and waited for, at most "+waitFor.String()+" (each names an object above as its owner: Kubernetes\nremoves it with that object):\n  ConfigMap minosd-system/theirs-follows\n") {
			t.Errorf("the dry run:\n%s", listing)
		}
		if err != nil || f.nsExists {
			t.Errorf("detach did not wait for the garbage collector: %v, the namespace is there: %v, in it: %v\n%s", err, f.nsExists, f.entries, report)
		}
		if contains(f.mutations, "delete ConfigMap/theirs-follows") {
			t.Errorf("detach deleted it itself: %v", f.mutations)
		}
	})

	t.Run("a finalizer holds it", func(t *testing.T) {
		shortWait(t)
		f, a, _, _ := attached(t, "v1.14.5")
		held := dep
		held.Finalizers = []string{"example.com/theirs"}
		f.add(held)
		f.mutations = nil
		start := time.Now()
		listing, report, err := detachOf(t, a)
		waited := time.Since(start)
		if !strings.Contains(listing, "  ConfigMap minosd-system/theirs-follows\n      CARRIES THE FINALIZER example.com/theirs: the inventory does not name this object, and detach removes no\n      finalizer from it. While the finalizer is there the object stays: detach waits "+waitFor.String()+" for it, then keeps\n      the namespace, says so and ends with an error\n") {
			t.Errorf("the dry run:\n%s", listing)
		}
		var kept *NamespaceLeftError
		if !errors.As(err, &kept) || kept.LabelLost || len(kept.Dependents) != 1 || kept.Dependents[0].Name != "theirs-follows" || len(kept.Foreign) != 0 {
			t.Fatalf("detach ended with: %v\n%s", err, report)
		}
		if waited < waitFor {
			t.Errorf("detach says it waited %s, and the whole run took %s", waitFor, waited)
		}
		for _, mu := range f.mutations {
			if strings.Contains(mu, "theirs-follows") {
				t.Errorf("detach touched it: %s", mu)
			}
		}
		now := f.find("v1", "ConfigMap", "theirs-follows")
		if now == nil || len(now.Finalizers) != 1 || !f.nsExists {
			t.Errorf("the object: %+v; the namespace is there: %v", now, f.nsExists)
		}
		want := "left the namespace minosd-system: detach waited " + waitFor.String() + " for what named an object of attach's as its owner, and it is still there:\n  ConfigMap minosd-system/theirs-follows (being deleted; finalizers: example.com/theirs)\n"
		if !strings.Contains(report, want) || strings.Contains(report, "it holds objects that attach did not create") {
			t.Errorf("the report does not say %q:\n%s", want, report)
		}
		if !strings.Contains(err.Error(), "an object that named one of attach's as its owner is still in it, after detach waited "+waitFor.String()+" for it (ConfigMap minosd-system/theirs-follows (being deleted; finalizers: example.com/theirs))") {
			t.Errorf("the error: %v", err)
		}
		cmd := "    kubectl --kubeconfig " + a.Kubeconfig + " --context admin@fake get configmaps.v1. theirs-follows --namespace minosd-system -o 'jsonpath={.metadata.deletionTimestamp} {.metadata.finalizers} {.metadata.ownerReferences}'\n"
		if !strings.Contains(kept.WayOut(), cmd) || strings.Contains(kept.WayOut(), " patch ") {
			t.Errorf("the way out:\n%s", kept.WayOut())
		}
		// Attach's own is gone all the same.
		if f.state("10.6.0.2").Enabled || f.has("ConfigMap", RecordConfigMap) || f.has("ServiceAccount", AgentName) {
			t.Errorf("attach's own is left: %v", f.entries)
		}
		// Its holder lets it go: the next run ends clean.
		f.find("v1", "ConfigMap", "theirs-follows").Finalizers = nil
		if _, report, err := detachOf(t, a); err != nil || f.nsExists {
			t.Errorf("after the finalizer is gone: %v\n%s", err, report)
		}
	})
}

// TestALostLabelIsSaidAsSuch: when the label goes, detach says that, and
// not something that is true as well. With an object of someone else in
// the namespace it does not tell the owner to take the labels off; and it
// does not sit out the wait for an agent's pod that does not go.
func TestALostLabelIsSaidAsSuch(t *testing.T) {
	t.Run("at the end, next to an object that is not attach's", func(t *testing.T) {
		f, a, _, _ := attached(t, "v1.14.5")
		f.add(obj{APIVersion: "v1", Kind: "ConfigMap", Name: "theirs"})
		plan, err := a.BuildPlan(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		a.Runner = &during{fakeCluster: f, before: "delete configmaps.v1. " + RecordConfigMap + " ", do: func() { f.nsLabeled = false }}
		var report strings.Builder
		err = a.Detach(context.Background(), plan, &report)
		var kept *NamespaceLeftError
		if !errors.As(err, &kept) || !kept.LabelLost || strings.Contains(kept.WayOut(), LabelPartOf+"- ") {
			t.Errorf("detach ended with: %v\n%s", err, report.String())
		}
	})
	t.Run("while the agent's pod does not go", func(t *testing.T) {
		shortWait(t)
		f, a, _, _ := attached(t, "v1.14.5")
		f.nodeDown = true
		plan, err := a.BuildPlan(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		f.mutations = nil
		a.Runner = &during{fakeCluster: f, before: "delete deployments.v1.apps ", do: func() { f.nsLabeled = false }}
		var report strings.Builder
		err = a.Detach(context.Background(), plan, &report)
		var kept *NamespaceLeftError
		if !errors.As(err, &kept) || !kept.LabelLost || len(f.mutations) != 1 {
			t.Fatalf("detach ended with: %v, changes %v\n%s", err, f.mutations, report.String())
		}
		if strings.Contains(report.String(), "gave up after") || !strings.Contains(report.String(), agentMayRunNote) {
			t.Errorf("detach waited for the agent in a namespace that is not attach's any more, or does not say that the agent may run:\n%s", report.String())
		}
	})
}
