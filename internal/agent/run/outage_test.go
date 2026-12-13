package run

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// During an outage of the hub every try is logged, with since when the
// failures last and when the next try comes, not only the first failure;
// once the hub takes a snapshot again, one line says how long it lasted.
func TestEveryTryDuringAnOutageIsLogged(t *testing.T) {
	unavailable := sendAnswer{next: 1, err: linkclient.ErrUnavailable}
	link := &scripted{has: true, sends: []sendAnswer{unavailable, unavailable, unavailable}}
	f := newFixture(t, link)
	f.start()
	f.eventually("a snapshot", func() bool { return f.agent.Status().Published >= 1 })
	f.end()

	var tries []float64
	var since []string
	var back []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(f.logs.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("a log line is not JSON: %v", err)
		}
		msg, _ := m["msg"].(string)
		switch {
		case msg == "agent: reporting: a snapshot was not taken; sending again":
			n, _ := m["tries"].(float64)
			s, _ := m["failingSince"].(string)
			if _, ok := m["nextTryIn"].(string); !ok {
				t.Errorf("a try's line says not when the next comes: %s", line)
			}
			tries, since = append(tries, n), append(since, s)
		case strings.HasPrefix(msg, "agent: the hub took a snapshot again"):
			back = append(back, m)
		}
	}
	if len(tries) != 3 || tries[0] != 1 || tries[1] != 2 || tries[2] != 3 {
		t.Fatalf("the tries logged were %v; want one line for each of 3, counted 1, 2, 3", tries)
	}
	if since[0] == "" || since[1] != since[0] || since[2] != since[0] {
		t.Errorf("the failures were said to last since %v; want the first failure's time on every line", since)
	}
	if len(back) != 1 || back[0]["tries"] != float64(3) || back[0]["failingSince"] != since[0] {
		t.Errorf("the end of the outage was said %d times (%v); want once, with 3 tries since %s", len(back), back, since[0])
	}
}

// While a request is followed the loop wakes every beat, so the tries come
// far more often than the back-off: the lines stay bounded by the back-off,
// and each says the wait the loop really takes, not the back-off.
func TestTriesSoonerThanTheBackOffAreLoggedAtItsPace(t *testing.T) {
	const fails = 60
	var hellos []helloAnswer
	for range fails {
		hellos = append(hellos, helloAnswer{err: linkclient.ErrUnavailable})
	}
	link := &scripted{has: true, hellos: hellos}
	f := newFixture(t, link)
	f.agent.cfg.BackoffMin, f.agent.cfg.BackoffMax = time.Second, 4*time.Second
	f.agent.cfg.ApplyBeat, f.agent.cfg.ApplyLastWord = time.Millisecond, time.Millisecond
	// A followed run, as after an offer: the loop's wait is the beat.
	f.agent.run = &applyRun{request: "ar-1", done: make(chan struct{})}
	f.start()
	f.eventually("every Hello answered", func() bool { return link.count("hello ") > fails })
	f.end()

	lines := 0
	for _, line := range strings.Split(strings.TrimSpace(f.logs.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("a log line is not JSON: %v", err)
		}
		if m["msg"] != "agent: connecting: no session with the hub; trying again" {
			continue
		}
		lines++
		if m["nextTryIn"] != "1ms" {
			t.Errorf("a line says the next try comes in %v; the loop waits 1ms: %s", m["nextTryIn"], line)
		}
	}
	// 60 tries a millisecond or so apart, a line at most once a second.
	if lines < 1 || lines > fails/10 {
		t.Errorf("%d tries were logged in %d lines; want at least one and at most one a back-off", fails, lines)
	}
}

// steppedHellos calls step after each answer to a Hello, with the count of
// Hellos so far.
type steppedHellos struct {
	*scripted
	step func(n int)
}

func (s steppedHellos) Hello(ctx context.Context, h linkclient.Hello) (linkclient.Session, error) {
	sess, err := s.scripted.Hello(ctx, h)
	s.step(s.scripted.count("hello "))
	return sess, err
}

// connectingLines are the lines of the failed Hellos in the log.
func connectingLines(t *testing.T, logs string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("a log line is not JSON: %v", err)
		}
		if m["msg"] == "agent: connecting: no session with the hub; trying again" {
			out = append(out, m)
		}
	}
	return out
}

// Once a back-off has passed by the agent's clock, the next try is logged
// again, also while a followed request makes the tries come sooner: the
// outage is said on, not once.
func TestAnOutageIsSaidAgainOnceABackOffPassed(t *testing.T) {
	const fails = 40
	var hellos []helloAnswer
	for range fails {
		hellos = append(hellos, helloAnswer{err: linkclient.ErrUnavailable})
	}
	link := &scripted{has: true, hellos: hellos}
	f := newFixture(t, link)
	// A back-off longer than the test: only the clock's jump passes one.
	f.agent.cfg.BackoffMin, f.agent.cfg.BackoffMax = time.Hour, time.Hour
	f.agent.cfg.ApplyBeat, f.agent.cfg.ApplyLastWord = time.Millisecond, time.Millisecond
	f.agent.run = &applyRun{request: "ar-1", done: make(chan struct{})}
	start := time.Now()
	var jump atomic.Int64
	f.agent.now = func() time.Time { return start.Add(time.Duration(jump.Load())) }
	f.agent.cfg.Link = steppedHellos{link, func(n int) {
		if n == fails/2 {
			jump.Store(int64(2 * time.Hour))
		}
	}}
	f.start()
	f.eventually("every Hello answered", func() bool { return link.count("hello ") > fails })
	f.end()

	lines := connectingLines(t, f.logs.String())
	if len(lines) != 2 {
		t.Fatalf("%d tries were logged in %d lines; want one at the first and one after the back-off passed", fails, len(lines))
	}
	if lines[1]["tries"] != float64(fails/2) {
		t.Errorf("the second line says %v tries; want %d, the try after the clock passed a back-off", lines[1]["tries"], fails/2)
	}
}

// A failure unlike the last line logged is logged at once, also while the
// tries come sooner than the back-off: a new error is never hidden.
func TestAFailureUnlikeTheLastLineIsLoggedAtOnce(t *testing.T) {
	const fails = 6
	var hellos []helloAnswer
	for i := range fails {
		err := linkclient.ErrUnavailable
		if i%2 == 1 {
			err = linkclient.ErrRequest
		}
		hellos = append(hellos, helloAnswer{err: err})
	}
	link := &scripted{has: true, hellos: hellos}
	f := newFixture(t, link)
	f.agent.cfg.BackoffMin, f.agent.cfg.BackoffMax = time.Hour, time.Hour
	f.agent.cfg.ApplyBeat, f.agent.cfg.ApplyLastWord = time.Millisecond, time.Millisecond
	f.agent.run = &applyRun{request: "ar-1", done: make(chan struct{})}
	f.start()
	f.eventually("every Hello answered", func() bool { return link.count("hello ") > fails })
	f.end()
	if lines := connectingLines(t, f.logs.String()); len(lines) != fails {
		t.Errorf("%d failures, each unlike the one before, were logged in %d lines; want one each", fails, len(lines))
	}
}

// A term that ends after a failure and before the loop logs it does not
// pass the failure to the next term: there it would be logged as new,
// with the next term's wait.
func TestATermsLastFailureIsNotLoggedInTheNext(t *testing.T) {
	link := &scripted{enrolErrs: []error{linkclient.ErrUnavailable}}
	f := newFixture(t, link)
	// The first term gives the Lease up right after its failed enrolment,
	// before the loop logs it.
	f.agent.cfg.Unidentified = time.Nanosecond
	f.start()
	select {
	case <-f.ended:
	case <-time.After(5 * time.Second):
		t.Fatalf("the first term did not end: %s", f.logs.String())
	}
	// The next term fails otherwise (said, not retried) and waits.
	f.agent.cfg.Unidentified = time.Hour
	f.mu.Lock()
	f.canKeep = errors.New("cannot keep")
	f.mu.Unlock()
	f.start()
	f.eventually("the next term waited", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.asked >= 3
	})
	f.end()
	if strings.Contains(f.logs.String(), `"msg":"agent: enrolling: the enrolment failed; trying again"`) {
		t.Errorf("the first term's failed enrolment was logged in the next term:\n%s", f.logs.String())
	}
}
