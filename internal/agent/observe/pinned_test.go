package observe

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A pinned pod leaves as names only; a hub that does not take them is sent
// none of them.
func TestAPinnedPodLeavesAsNames(t *testing.T) {
	o := pinnedObject("10.0.0.2", PinnedPod{Namespace: "nats", Pod: "nats-0", UID: holdUID, Claim: "js-nats-0", ControllerKind: "StatefulSet", ControllerName: "nats"})
	want := []string{"claim", "controllerKind", "controllerName", "namespace", "pod"}
	if len(o.Fields) != len(want) || o.Name.Clear != holdUID {
		t.Fatalf("object %+v", o)
	}
	for i, f := range o.Fields {
		if f.Path != want[i] || f.Value.Kind != KindClear {
			t.Errorf("field %d: %+v, want %s in clear", i, f, want[i])
		}
	}
	s := WithoutPinnedPods(Snapshot{Objects: []Object{o, {Kind: KindPinnedPodsRead}, {Machine: "10.0.0.2", Kind: KindVersion}}, Problems: []Problem{{What: KindPinnedPod, Code: ProblemRead}}})
	if len(s.Objects) != 1 || s.Objects[0].Kind != KindVersion || len(s.Problems) != 0 {
		t.Fatalf("without pinned pods: %+v", s)
	}
}

// A reading the account may not make is said as such, any other failure as
// a failed read; neither sends a pod or the mark that the volumes were read.
func TestAPinnedReadingThatFailedIsAProblem(t *testing.T) {
	for err, code := range map[error]string{ErrPinnedDenied: ProblemDenied, errors.New("boom"): ProblemRead} {
		b := &builder{}
		b.pinnedPods(context.Background(), func(context.Context) ([]PinnedNode, error) { return nil, err }, time.Second, map[string]bool{"10.0.0.2": true})
		if len(b.snap.Objects) != 0 || len(b.snap.Problems) != 1 || b.snap.Problems[0].Code != code || b.snap.Problems[0].What != KindPinnedPod {
			t.Errorf("%v: %+v", err, b.snap)
		}
	}
}

// Pods of a node the pass does not name, and pods out of form, are not
// sent and are said; a reading with none sends the mark alone.
func TestPinnedPodsThatCannotBeSentAreSaid(t *testing.T) {
	b := &builder{}
	b.pinnedPods(context.Background(), func(context.Context) ([]PinnedNode, error) {
		return []PinnedNode{
			{Addresses: []string{"10.0.0.9"}, Pods: []PinnedPod{{Namespace: "a", Pod: "b", UID: holdUID, Claim: "c"}}},
			{Addresses: []string{"10.0.0.2"}, Pods: []PinnedPod{{Namespace: "a", Pod: "b", UID: holdUID, Claim: "c"}, {Namespace: "a", Pod: "b", UID: "not-a-uid", Claim: "c"}}},
		}, nil
	}, time.Second, map[string]bool{"10.0.0.2": true})
	pods, read := 0, false
	for _, o := range b.snap.Objects {
		switch o.Kind {
		case KindPinnedPod:
			pods++
			if o.Machine != "10.0.0.2" {
				t.Errorf("sent under %q", o.Machine)
			}
		case KindPinnedPodsRead:
			read = true
		}
	}
	if pods != 1 || !read || len(b.snap.Problems) != 1 || b.snap.Problems[0].Code != ProblemRead {
		t.Fatalf("pods %d, read %v, problems %+v", pods, read, b.snap.Problems)
	}
	none := &builder{}
	none.pinnedPods(context.Background(), func(context.Context) ([]PinnedNode, error) { return nil, nil }, time.Second, nil)
	if len(none.snap.Objects) != 1 || none.snap.Objects[0].Kind != KindPinnedPodsRead || len(none.snap.Problems) != 0 {
		t.Fatalf("none: %+v", none.snap)
	}
	if !PinnedPodsSkipped(SkipPinnedPods(context.Background())) || PinnedPodsSkipped(context.Background()) {
		t.Fatal("the mark of a pass that sends none")
	}
}
