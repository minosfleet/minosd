package linkclient

import (
	"fmt"
	"testing"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// The pods waiting for a node leave and come back only in their form: a
// namespace, a name, a UID and a claim, a controller named whole, at most
// MaxHolds; the hub's form is the same.
func TestWaitingPodsAreSentOnlyInTheirForm(t *testing.T) {
	good := WaitingPod{Namespace: "kv", Name: "kv-0", UID: "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b03", Claim: "data-kv-0", ControllerKind: "StatefulSet", ControllerName: "kv"}
	out, ok := waitingOf([]WaitingPod{good})
	if !ok || len(out) != 1 || out[0].GetClaim() != "data-kv-0" {
		t.Fatalf("a waiting pod in its form: %v %v", out, ok)
	}
	back, ok := waitingFrom(out)
	if !ok || len(back) != 1 || back[0] != good {
		t.Fatalf("back from the link: %+v %v", back, ok)
	}
	for i, bad := range []func(w *WaitingPod){
		func(w *WaitingPod) { w.Claim = "" },
		func(w *WaitingPod) { w.UID = "not-a-uid" },
		func(w *WaitingPod) { w.Namespace = "Kv" },
		func(w *WaitingPod) { w.ControllerName = "" },
		func(w *WaitingPod) { w.ControllerKind = "a b" },
	} {
		w := good
		bad(&w)
		if _, ok := waitingOf([]WaitingPod{w}); ok {
			t.Errorf("case %d sent: %+v", i, w)
		}
		if _, ok := waitingFrom([]*linkv1alpha1.WaitingPod{{Namespace: w.Namespace, Name: w.Name, Uid: w.UID, Claim: w.Claim,
			ControllerKind: w.ControllerKind, ControllerName: w.ControllerName}}); ok {
			t.Errorf("case %d taken back: %+v", i, w)
		}
	}
	many := make([]WaitingPod, MaxHolds+1)
	for i := range many {
		many[i] = good
		many[i].Name = fmt.Sprintf("kv-%d", i)
	}
	if _, ok := waitingOf(many); ok {
		t.Error("more than MaxHolds sent")
	}
}
