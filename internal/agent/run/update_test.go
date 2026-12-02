package run

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

func (s *scripted) ReportUpdate(_ context.Context, epoch uint64, stream, request, refused string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("updated epoch=%d request=%s refused=%s", epoch, request, refused)
	if len(s.updateErrs) > 0 {
		err := s.updateErrs[0]
		s.updateErrs = s.updateErrs[1:]
		if err != nil {
			return err
		}
	}
	s.updated = append(s.updated, request+" "+refused)
	return nil
}

func (s *scripted) updates() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.updated...)
}

// updater is a fake of the manage build's agent update.
type updater struct {
	mu      sync.Mutex
	image   string
	readErr error
	refuse  string
	asked   []string
	reads   int
}

func (u *updater) Image(context.Context) (string, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.reads++
	return u.image, u.readErr
}

func (u *updater) Update(_ context.Context, image string) string {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.asked = append(u.asked, image)
	return u.refuse
}

func (u *updater) count() (reads, updates int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.reads, len(u.asked)
}

const (
	runImage = "registry.example/minosd/minosd-agent-manage:v1@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	newImage = "registry.example/minosd/minosd-agent-manage:v2@sha256:2222222222222222222222222222222222222222222222222222222222222222"
)

// A managing agent with the update says its image and that it takes
// updates in every Hello; it runs an update the hub offers and reports
// that it was taken.
func TestAManagingAgentRunsAnUpdateAndReportsIt(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, agentUpdates: true,
		offers: []linkclient.ApplyOffer{{Update: &linkclient.UpdateOffer{Request: "au-1", Image: newImage}}}}
	f := newFixture(t, link)
	managing(f, newEngine())
	u := &updater{image: runImage}
	f.agent.cfg.Update = u
	f.start()
	f.eventually("the update is reported", func() bool { return len(link.updates()) > 0 })
	f.end()
	if got := link.updates(); got[0] != "au-1 " {
		t.Errorf("the report: %q", got)
	}
	if len(u.asked) != 1 || u.asked[0] != newImage {
		t.Errorf("the update was asked for %q", u.asked)
	}
	for _, c := range link.log() {
		if strings.HasPrefix(c, "hello ") && (field(c, "image") != runImage || field(c, "updates") != "true") {
			t.Errorf("a managing agent said: %s", c)
		}
	}
}

// A refusal is reported with its word; an update offered to an agent
// without the update code is refused observeMode, and nothing is asked of
// any updater.
func TestARefusedUpdateIsReported(t *testing.T) {
	for _, tc := range []struct {
		name string
		u    *updater
		want string
	}{
		{"the updater refuses", &updater{image: runImage, refuse: "sameImage"}, "au-1 sameImage"},
		{"no updater", nil, "au-1 observeMode"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			link := &scripted{has: true, applyRequests: true, agentUpdates: true,
				offers: []linkclient.ApplyOffer{{Update: &linkclient.UpdateOffer{Request: "au-1", Image: newImage}}}}
			f := newFixture(t, link)
			managing(f, newEngine())
			if tc.u != nil {
				f.agent.cfg.Update = tc.u
			}
			f.start()
			f.eventually("the refusal is reported", func() bool { return len(link.updates()) > 0 })
			f.end()
			if got := link.updates()[0]; got != tc.want {
				t.Errorf("the report: %q, want %q", got, tc.want)
			}
			for _, c := range link.log() {
				if strings.HasPrefix(c, "hello ") && tc.u == nil && (field(c, "image") != "" || field(c, "updates") == "true") {
					t.Errorf("an agent without the update said: %s", c)
				}
			}
		})
	}
}

// An agent that observes reads no image and says none, also with an
// updater set: it takes no update.
func TestAnObservingAgentSaysNoImage(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, agentUpdates: true}
	f := newFixture(t, link)
	u := &updater{image: runImage}
	f.agent.cfg.Update = u
	f.start()
	f.eventually("several snapshots", func() bool { return link.count("send ") >= 2 })
	f.end()
	if reads, updates := u.count(); reads != 0 || updates != 0 {
		t.Errorf("an agent that observes read its image %d times and updated %d times", reads, updates)
	}
	for _, c := range link.log() {
		if strings.HasPrefix(c, "hello ") && (field(c, "image") != "" || field(c, "updates") == "true") {
			t.Errorf("an agent that observes said: %s", c)
		}
	}
}

// An image that cannot be read is said as none: the Hello still goes.
func TestAnUnreadableImageIsSaidAsNone(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, agentUpdates: true}
	f := newFixture(t, link)
	managing(f, newEngine())
	f.agent.cfg.Update = &updater{image: runImage, readErr: errors.New("forbidden")}
	f.start()
	f.eventually("several snapshots", func() bool { return link.count("send ") >= 2 })
	f.end()
	for _, c := range link.log() {
		if strings.HasPrefix(c, "hello ") && field(c, "image") != "" {
			t.Errorf("an unreadable image was said: %s", c)
		}
	}
}

// A report the hub does not take for a while is tried again, then
// dropped; one the hub does not know is dropped at once.
func TestAnUpdateReportIsTriedAgainThenDropped(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, agentUpdates: true,
		offers:     []linkclient.ApplyOffer{{Update: &linkclient.UpdateOffer{Request: "au-1", Image: newImage}}},
		updateErrs: []error{errors.New("unavailable"), nil}}
	f := newFixture(t, link)
	managing(f, newEngine())
	f.agent.cfg.Update = &updater{image: runImage}
	f.start()
	f.eventually("the report is taken at the second try", func() bool { return len(link.updates()) > 0 })
	f.end()
	if n := link.count("updated "); n != 2 {
		t.Errorf("%d reports sent, want 2", n)
	}

	link = &scripted{has: true, applyRequests: true, agentUpdates: true,
		offers:     []linkclient.ApplyOffer{{Update: &linkclient.UpdateOffer{Request: "au-1", Image: newImage}}},
		updateErrs: []error{linkclient.ErrApplyUnknown, nil, nil}}
	f = newFixture(t, link)
	managing(f, newEngine())
	f.agent.cfg.Update = &updater{image: runImage}
	f.start()
	f.eventually("polls after the report", func() bool { return link.count("poll ") >= 3 })
	f.end()
	if n := link.count("updated "); n != 1 {
		t.Errorf("an unknown update was reported %d times", n)
	}
}
