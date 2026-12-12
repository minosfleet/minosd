package linkclient

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

func takeoverOffer(edit func(*linkv1alpha1.ApplyOffer)) *linkv1alpha1.ApplyPollResponse {
	o := &linkv1alpha1.ApplyOffer{Request: "ar-000000000000000000000001", IntentVersion: 1, IntentDigest: "sha256:" + strings.Repeat("0", 64),
		Takeover: true, Last: []*linkv1alpha1.MachineStep{
			{Machine: "10.5.0.3", State: "applying", StartedMicros: 1_700_000_000_000_000, Steps: []*linkv1alpha1.ApplyLogStep{
				{Step: "sentTry", Outcome: "done", AtMicros: 1_700_000_001_000_000, Seconds: 300},
			}},
			{Machine: "10.5.0.4", State: "pending"},
		}}
	edit(o)
	return &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_Offer{Offer: o}}
}

// A takeover is taken only by an agent that asked for one, with its last
// report in form; an offer that is not a takeover carries no last report.
func TestATakeoverIsTakenOnlyWhenAskedAndInForm(t *testing.T) {
	ctx := context.Background()
	got, ok, err := clientOf(t, upgradeHub{resp: takeoverOffer(func(*linkv1alpha1.ApplyOffer) {})}).Poll(ctx, 1, "s1", false, true)
	if err != nil || !ok || !got.Takeover || len(got.Last) != 2 || got.Last[0].State != "applying" || len(got.Last[0].Steps) != 1 ||
		got.Last[0].Steps[0].Seconds != 300 || got.Last[0].Steps[0].At.UnixMicro() != 1_700_000_001_000_000 || got.Last[1].Machine != "10.5.0.4" {
		t.Fatalf("the takeover: %+v %v %v", got, ok, err)
	}
	if got, ok, err := clientOf(t, upgradeHub{resp: takeoverOffer(func(*linkv1alpha1.ApplyOffer) {})}).Poll(ctx, 1, "s1", false, false); !errors.Is(err, ErrBadAnswer) || ok {
		t.Errorf("a takeover nobody asked for was taken: %+v %v %v", got, ok, err)
	}
	for name, edit := range map[string]func(*linkv1alpha1.ApplyOffer){
		"a last report without a takeover": func(o *linkv1alpha1.ApplyOffer) { o.Takeover = false },
		"a machine twice":                  func(o *linkv1alpha1.ApplyOffer) { o.Last[1].Machine = "10.5.0.3" },
		"a name":                           func(o *linkv1alpha1.ApplyOffer) { o.Last[1].Machine = "worker-1" },
		"not as Go writes it":              func(o *linkv1alpha1.ApplyOffer) { o.Last[1].Machine = "fd00:0::1" },
		"no state":                         func(o *linkv1alpha1.ApplyOffer) { o.Last[1].State = "" },
		"too many": func(o *linkv1alpha1.ApplyOffer) {
			for i := range maxLast {
				o.Last = append(o.Last, &linkv1alpha1.MachineStep{Machine: fmt.Sprintf("fd00::%x", i+1), State: "pending"})
			}
		},
	} {
		if got, ok, err := clientOf(t, upgradeHub{resp: takeoverOffer(edit)}).Poll(ctx, 1, "s1", false, true); !errors.Is(err, ErrBadAnswer) || ok {
			t.Errorf("%s was taken: %+v %v %v", name, got, ok, err)
		}
	}
	full := takeoverOffer(func(o *linkv1alpha1.ApplyOffer) {
		for i := range maxLast - 2 {
			o.Last = append(o.Last, &linkv1alpha1.MachineStep{Machine: fmt.Sprintf("fd00::%x", i+1), State: "pending"})
		}
	})
	if got, ok, err := clientOf(t, upgradeHub{resp: full}).Poll(ctx, 1, "s1", false, true); err != nil || !ok || len(got.Last) != maxLast {
		t.Errorf("a last report of the most machines: %d %v %v", len(got.Last), ok, err)
	}
	if got, ok, err := clientOf(t, upgradeHub{resp: takeoverOffer(func(o *linkv1alpha1.ApplyOffer) { o.Takeover, o.Last = false, nil })}).Poll(ctx, 1, "s1", false, true); err != nil || !ok || got.Takeover {
		t.Errorf("an ordinary offer to an agent that takes takeovers: %+v %v %v", got, ok, err)
	}
}
