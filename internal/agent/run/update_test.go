package run

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
	bundles [][]byte
	reads   int
}

func (u *updater) Image(context.Context) (string, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.reads++
	return u.image, u.readErr
}

func (u *updater) Update(_ context.Context, image string, bundle []byte) string {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.asked = append(u.asked, image)
	u.bundles = append(u.bundles, bundle)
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
		offers: []linkclient.ApplyOffer{{Update: &linkclient.UpdateOffer{Request: "au-1", Image: newImage, Bundle: []byte(`{"bundle":1}`)}}}}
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
	if len(u.asked) != 1 || u.asked[0] != newImage || string(u.bundles[0]) != `{"bundle":1}` {
		t.Errorf("the update was asked for %q with %q", u.asked, u.bundles)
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
	// A refusal: the agent goes on asking (one that took the update would
	// ask for nothing more).
	f.agent.cfg.Update = &updater{image: runImage, refuse: "sameImage"}
	f.start()
	f.eventually("polls after the report", func() bool { return link.count("poll ") >= 3 })
	f.end()
	if n := link.count("updated "); n != 1 {
		t.Errorf("an unknown update was reported %d times", n)
	}
}

// A process that took an update (or may have) reports it, then serves no
// more: its term ends (Run returns), it says Retired so that the Lease's
// holder gives the Lease up, and it sends nothing after: no
// apply request is asked for and no later Hello says its image. The next
// pod of the Deployment serves.
func TestAProcessThatTookAnUpdateGivesTheLeaseUp(t *testing.T) {
	for _, tc := range []struct {
		name, refuse string
		reports      int
	}{
		{"taken", "", 1},
		{"not known", UpdateUnknown, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			link := &scripted{has: true, applyRequests: true, agentUpdates: true,
				offers: []linkclient.ApplyOffer{
					{Update: &linkclient.UpdateOffer{Request: "au-1", Image: newImage}},
					{Request: "ar-1", IntentVersion: 1, IntentDigest: "d"},
				}}
			f := newFixture(t, link)
			managing(f, newEngine())
			u := &updater{image: runImage, refuse: tc.refuse}
			f.agent.cfg.Update = u
			f.start()
			select {
			case <-f.ended:
			case <-time.After(10 * time.Second):
				t.Fatalf("the term did not end after the update; calls:\n  %s", strings.Join(link.log(), "\n  "))
			}
			if !f.agent.Retired() {
				t.Error("the process that took the update does not say it retired")
			}
			calls := len(link.log())
			time.Sleep(100 * time.Millisecond)
			if n := len(link.log()); n != calls {
				t.Errorf("%d calls after the term ended", n-calls)
			}
			if n := len(link.updates()); n != tc.reports {
				t.Errorf("%d reports, want %d", n, tc.reports)
			}
			if n := link.count("poll "); n != 1 {
				t.Errorf("%d polls for apply requests, want the one that gave the update", n)
			}
			if n := link.count("hello "); n != 1 {
				t.Errorf("%d hellos, want 1", n)
			}
		})
	}
}

// A process retired because its Deployment observed serves again once the
// Deployment runs the manage mode again (the owner switched it off and on
// before the rollout replaced the pod): Rejoin says so and the process is
// no longer retired. While the Deployment observes, or cannot be read, it
// stays retired; one that took an agent update stays so while the
// Deployment names another image than the pod runs, also when the mode
// retired it, and serves again once it names the pod's own.
func TestARetiredAgentRejoinsWhenItsDeploymentManagesAgain(t *testing.T) {
	retire := func(t *testing.T) (*fixture, *atomic.Int32) {
		link := &scripted{has: true, applyRequests: true, agentUpdates: true}
		f := newFixture(t, link)
		managing(f, newEngine())
		var mode atomic.Int32 // 0 observe, 1 manage, 2 unreadable
		f.agent.cfg.Template = func(context.Context) (bool, error) {
			switch mode.Load() {
			case 1:
				return true, nil
			case 2:
				return false, errors.New("forbidden")
			}
			return false, nil
		}
		f.start()
		select {
		case <-f.ended:
		case <-time.After(10 * time.Second):
			t.Fatal("the term did not end")
		}
		if !f.agent.Retired() {
			t.Fatal("the process did not retire")
		}
		return f, &mode
	}
	t.Run("the manage mode again", func(t *testing.T) {
		f, mode := retire(t)
		ctx := context.Background()
		if f.agent.Rejoin(ctx) || !f.agent.Retired() {
			t.Fatal("rejoined while the Deployment observes")
		}
		mode.Store(2)
		if f.agent.Rejoin(ctx) || !f.agent.Retired() {
			t.Fatal("rejoined while the Deployment cannot be read")
		}
		mode.Store(1)
		if !f.agent.Rejoin(ctx) || f.agent.Retired() {
			t.Fatal("did not rejoin when the Deployment manages again")
		}
		if !strings.Contains(f.logs.String(), "runs the manage mode again") {
			t.Errorf("the log does not say it serves again: %s", f.logs)
		}
		if strings.Contains(f.logs.String(), "for good") || !strings.Contains(f.logs.String(), "serves again if its Deployment") {
			t.Errorf("a retirement for the mode is said to be for good: %s", f.logs)
		}
	})
	// The Deployment runs the manage mode all along here: the image it
	// names decides.
	updated := func(t *testing.T, retired string) {
		f, mode := retire(t)
		mode.Store(1)
		f.agent.updated = true
		f.agent.mu.Lock()
		f.agent.retired = retired
		f.agent.mu.Unlock()
		if f.agent.Rejoin(context.Background()) || !f.agent.Retired() {
			t.Fatal("rejoined without a read of the image its Deployment names")
		}
		var own atomic.Bool
		f.agent.cfg.OwnTemplate = func(context.Context) (bool, error) { return own.Load(), nil }
		if f.agent.Rejoin(context.Background()) || !f.agent.Retired() {
			t.Fatal("rejoined while the Deployment names the new image")
		}
		own.Store(true)
		if !f.agent.Rejoin(context.Background()) || f.agent.Retired() {
			t.Fatal("did not rejoin when the Deployment names the image the pod runs")
		}
		if f.agent.updated {
			t.Error("the process that serves again still says that it took an update")
		}
	}
	t.Run("an agent update, then the mode", func(t *testing.T) {
		// The update's report is still owed when the mode switch retires
		// the process: it retired for the mode, and took an update.
		updated(t, retiredMode)
	})
	t.Run("an agent update", func(t *testing.T) { updated(t, retiredUpdated) })
}

// The reads of a retired process that fail decide nothing and come less
// often each time: the second in a row waits a minute, the next ones twice
// as long, five minutes at most. Each is bounded in time. A read that
// answers starts the count again.
func TestARetiredAgentReadsAnUnreadableDeploymentLessOften(t *testing.T) {
	link := &scripted{}
	f := newFixture(t, link)
	managing(f, newEngine())
	clock := time.Unix(1700000000, 0)
	f.agent.now = func() time.Time { return clock }
	f.agent.retired, f.agent.updated = retiredUpdated, true
	reads, answers := 0, false
	f.agent.cfg.OwnTemplate = func(ctx context.Context) (bool, error) {
		reads++
		if d, ok := ctx.Deadline(); !ok || time.Until(d) > templateRead {
			t.Error("the read of the Deployment is not bounded")
		}
		if answers {
			return false, nil
		}
		return false, errors.New("the API server does not answer")
	}
	start := clock
	var at []time.Duration
	for clock.Sub(start) < 20*time.Minute {
		before := reads
		if f.agent.Rejoin(context.Background()) || !f.agent.Retired() {
			t.Fatal("a read that failed made the pod serve")
		}
		if reads != before {
			at = append(at, clock.Sub(start))
		}
		clock = clock.Add(30 * time.Second)
	}
	want := []time.Duration{0, 30 * time.Second, 90 * time.Second, 210 * time.Second, 450 * time.Second, 750 * time.Second, 1050 * time.Second}
	if !slices.Equal(at, want) {
		t.Errorf("read at %v, want %v", at, want)
	}
	answers = true
	clock = clock.Add(rejoinBackoffMax)
	for range 3 {
		before := reads
		f.agent.Rejoin(context.Background())
		if reads != before+1 {
			t.Error("a Deployment that is read again is not read at the holder's pace")
		}
		clock = clock.Add(30 * time.Second)
	}
}

// A managing agent whose Deployment no longer runs the manage mode (the
// owner applied the observe manifest, by minosctl or by hand) takes no
// offer, ends its term and says Retired; one whose Deployment cannot be
// read asks the hub for nothing and goes on reporting.
func TestAManagingAgentWhoseDeploymentObservesServesNoMore(t *testing.T) {
	t.Run("switched", func(t *testing.T) {
		link := &scripted{has: true, applyRequests: true, agentUpdates: true,
			offers: []linkclient.ApplyOffer{{Request: "ar-1", IntentVersion: 1, IntentDigest: "d"}}}
		f := newFixture(t, link)
		e := newEngine()
		managing(f, e)
		f.agent.cfg.Update = &updater{image: runImage}
		var reads atomic.Int32
		f.agent.cfg.TemplateEvery = 5 * time.Millisecond
		f.agent.cfg.Template = func(context.Context) (bool, error) {
			// The manage mode for the first reads, then observe.
			return reads.Add(1) <= 3, nil
		}
		f.start()
		select {
		case <-f.ended:
		case <-time.After(10 * time.Second):
			t.Fatalf("the term did not end after the Deployment said observe; calls:\n  %s", strings.Join(link.log(), "\n  "))
		}
		if !f.agent.Retired() {
			t.Error("the process does not say it retired")
		}
		// Each poll comes after a read that said manage: at most the
		// first three, and the offer of one of them was run before.
		if n := link.count("poll "); n > 3 {
			t.Errorf("%d polls with at most 3 reads of the manage mode", n)
		}
		calls := len(link.log())
		time.Sleep(100 * time.Millisecond)
		if n := len(link.log()); n != calls {
			t.Errorf("%d calls after the term ended", n-calls)
		}
		if !strings.Contains(f.logs.String(), retiredMode) {
			t.Errorf("the log does not say why: %s", f.logs)
		}
	})
	t.Run("observe from the start", func(t *testing.T) {
		link := &scripted{has: true, applyRequests: true, agentUpdates: true,
			offers: []linkclient.ApplyOffer{{Request: "ar-1", IntentVersion: 1, IntentDigest: "d"}}}
		f := newFixture(t, link)
		e := newEngine()
		managing(f, e)
		f.agent.cfg.Template = func(context.Context) (bool, error) { return false, nil }
		f.start()
		select {
		case <-f.ended:
		case <-time.After(10 * time.Second):
			t.Fatal("the term did not end")
		}
		if n := link.count("poll ") + link.count("hello "); n != 0 || e.count() != 0 {
			t.Errorf("%d polls and hellos and %d runs by a process whose Deployment observes", n, e.count())
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		link := &scripted{has: true, applyRequests: true, agentUpdates: true,
			offers: []linkclient.ApplyOffer{{Request: "ar-1", IntentVersion: 1, IntentDigest: "d"}}}
		f := newFixture(t, link)
		e := newEngine()
		managing(f, e)
		f.agent.cfg.TemplateEvery = 5 * time.Millisecond
		f.agent.cfg.Template = func(context.Context) (bool, error) { return false, errors.New("forbidden") }
		f.start()
		f.eventually("several snapshots", func() bool { return link.count("send ") >= 4 })
		f.end()
		if f.agent.Retired() {
			t.Error("an unreadable Deployment retired the process")
		}
		if n := link.count("poll "); n != 0 || e.count() != 0 {
			t.Errorf("%d polls and %d runs while the Deployment could not be read", n, e.count())
		}
	})
}
