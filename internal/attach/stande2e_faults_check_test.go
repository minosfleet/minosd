//go:build stand

package attach

import (
	"strings"
	"testing"
	"time"
)

// TestFaultChecks holds the checks of the faults to cases where the answer
// is known; it needs no stand.
func TestFaultChecks(t *testing.T) {
	t0 := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	base := faultView{observedAt: t0, lastSeenAt: t0.Add(time.Second), attachedAt: t0.Add(-time.Hour), state: "connected"}
	later := base
	later.observedAt, later.lastSeenAt = t0.Add(time.Minute), t0.Add(time.Minute)
	for name, c := range map[string]struct {
		prev, cur faultView
		want      string // a part of the one complaint, or "" for none
	}{
		"the same view":            {base, base, ""},
		"a newer view":             {base, later, ""},
		"the view went back":       {later, faultView{observedAt: base.observedAt, lastSeenAt: later.lastSeenAt, attachedAt: base.attachedAt}, "the view went back"},
		"the view is gone":         {base, faultView{lastSeenAt: base.lastSeenAt, attachedAt: base.attachedAt}, "no observed view"},
		"last seen went back":      {later, faultView{observedAt: later.observedAt, lastSeenAt: base.lastSeenAt, attachedAt: base.attachedAt}, "last seen"},
		"a second first enrolment": {base, faultView{observedAt: later.observedAt, lastSeenAt: later.lastSeenAt, attachedAt: t0}, "first enrolment moved"},
	} {
		got := wentBack(c.prev, c.cur)
		switch {
		case c.want == "" && len(got) != 0:
			t.Errorf("%s: %v, want nothing", name, got)
		case c.want != "" && (len(got) != 1 || !strings.Contains(got[0], c.want)):
			t.Errorf("%s: %v, want one complaint about %q", name, got, c.want)
		}
	}
	if n := newer(later, base); !n.observedAt.Equal(later.observedAt) || !n.lastSeenAt.Equal(later.lastSeenAt) {
		t.Errorf("newer kept an older time: %s", n)
	}

	log := `{"time":"x","level":"INFO","msg":"minosd starts"}
{"time":"x","level":"INFO","msg":"link: an agent enrolled; the binding its cluster had before and its other unused join tokens are revoked","cluster":"c"}
{"time":"x","level":"INFO","msg":"link: an agent's certificate was renewed","cluster":"c"}
{"time":"x","level":"INFO","msg":"link: a session was granted","cluster":"c"}
`
	if n := enrolments([]byte(log)); n != 1 {
		t.Errorf("enrolments of a log with one: %d", n)
	}
	if n := enrolments([]byte(log + log)); n != 2 {
		t.Errorf("enrolments of a log with two: %d", n)
	}
}
