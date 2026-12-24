package run

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

func (s *scripted) ReportUpgradeCheck(_ context.Context, epoch uint64, stream string, a linkclient.UpgradeCheckAnswer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("checked epoch=%d stream=%s request=%s timedOut=%v refused=%s", epoch, stream, a.Request, a.TimedOut, a.Refused)
	if len(s.checkErrs) > 0 {
		err := s.checkErrs[0]
		s.checkErrs = s.checkErrs[1:]
		if err != nil {
			return err
		}
	}
	s.checked = append(s.checked, a)
	return nil
}

func (s *scripted) answered() []linkclient.UpgradeCheckAnswer {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.checked)
}

func (s *scripted) offer(o ...linkclient.ApplyOffer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.offers = append(s.offers, o...)
}

// checker is an upgrader that answers checks. Each looks as look does, and
// both never hold the engine at once: what overlapped is kept.
type checker struct {
	upgrader
	look func(ctx context.Context, n int) linkclient.UpgradeCheckAnswer

	cmu     sync.Mutex
	inside  int
	overlap int
	begun   []string
}

func (c *checker) enter(what string) func() {
	c.cmu.Lock()
	defer c.cmu.Unlock()
	c.begun = append(c.begun, what)
	if c.inside++; c.inside > 1 {
		c.overlap++
	}
	return func() {
		c.cmu.Lock()
		defer c.cmu.Unlock()
		c.inside--
	}
}

func (c *checker) Check(ctx context.Context, o linkclient.UpgradeCheckOffer) linkclient.UpgradeCheckAnswer {
	defer c.enter(o.Request)()
	c.cmu.Lock()
	n := len(c.begun)
	c.cmu.Unlock()
	a := linkclient.UpgradeCheckAnswer{}
	if c.look != nil {
		a = c.look(ctx, n)
	}
	a.Request = o.Request
	return a
}

func (c *checker) Upgrade(ctx context.Context, o linkclient.UpgradeOffer, ctl UpgradeControl) linkclient.UpgradeProgress {
	defer c.enter(o.Request)()
	return c.upgrader.Upgrade(ctx, o, ctl)
}

func (c *checker) seen() (begun []string, overlap int) {
	c.cmu.Lock()
	defer c.cmu.Unlock()
	return slices.Clone(c.begun), c.overlap
}

func checkID(n int) string { return fmt.Sprintf("uc-%024d", n) }

func checkOffer(n int) linkclient.ApplyOffer {
	return linkclient.ApplyOffer{Check: &linkclient.UpgradeCheckOffer{Request: checkID(n), Kubernetes: true, ToVersion: "v1.38.0"}}
}

func checking(t *testing.T, c *checker, offers ...linkclient.ApplyOffer) (*fixture, *scripted) {
	t.Helper()
	link := &scripted{has: true, applyRequests: true, upgradeRequests: true, offers: offers}
	f := newFixture(t, link)
	managing(f, newEngine())
	f.agent.cfg.Upgrade = c
	return f, link
}

// A check is answered once, though the hub gives it again while it runs,
// and the loop goes on meanwhile. The Hello says that the agent answers
// checks only when its Upgrader does.
func TestACheckIsAnsweredBesideTheLoop(t *testing.T) {
	let := make(chan struct{})
	c := &checker{look: func(ctx context.Context, _ int) linkclient.UpgradeCheckAnswer {
		select {
		case <-let:
		case <-ctx.Done():
		}
		return linkclient.UpgradeCheckAnswer{Refused: "busy"}
	}}
	f, link := checking(t, c, checkOffer(1), checkOffer(1), checkOffer(1))
	f.start()
	f.eventually("polls and snapshots while the check runs", func() bool { return link.count("poll ") >= 6 && link.count("send ") >= 3 })
	if got := link.answered(); len(got) != 0 {
		t.Errorf("answered before it ended: %v", got)
	}
	close(let)
	f.eventually("the answer", func() bool { return len(link.answered()) == 1 })
	f.end()
	if begun, _ := c.seen(); len(begun) != 1 {
		t.Errorf("begun %v", begun)
	}
	if got := link.answered(); len(got) != 1 || got[0].Request != checkID(1) || got[0].Refused != "busy" {
		t.Errorf("answered %+v", got)
	}
	if link.count("hello ") == 0 || !slices.ContainsFunc(link.log(), func(l string) bool {
		return strings.HasPrefix(l, "hello ") && strings.Contains(l, " checks=true")
	}) {
		t.Errorf("the Hello does not say it: %v", link.log())
	}

	g, plain := checking(t, nil)
	g.agent.cfg.Upgrade = &upgrader{}
	g.start()
	g.eventually("a poll", func() bool { return upgradePolls(plain) > 0 })
	g.end()
	for _, l := range plain.log() {
		if strings.Contains(l, " checks=true") {
			t.Errorf("an Upgrader that answers none: %s", l)
		}
	}
}

// A check past its bound is answered timedOut, whatever it said then.
func TestALateCheckSaysSo(t *testing.T) {
	c := &checker{look: func(ctx context.Context, _ int) linkclient.UpgradeCheckAnswer {
		<-ctx.Done()
		return linkclient.UpgradeCheckAnswer{Refused: "canceled"}
	}}
	f, link := checking(t, c, checkOffer(1))
	f.agent.cfg.CheckBound = 20 * time.Millisecond
	f.start()
	f.eventually("the answer", func() bool { return len(link.answered()) == 1 })
	f.end()
	if a := link.answered()[0]; !a.TimedOut || a.Refused != "" || a.Request != checkID(1) {
		t.Errorf("answered %+v", a)
	}
}

// An upgrade request calls the check off and begins only when it is gone,
// and so does another check, also one that itself waits for an earlier:
// the engine never has two of them.
func TestTheEngineIsGivenOneAtATime(t *testing.T) {
	slow := func(ctx context.Context, _ int) linkclient.UpgradeCheckAnswer {
		<-ctx.Done()
		time.Sleep(60 * time.Millisecond)
		return linkclient.UpgradeCheckAnswer{}
	}
	for name, then := range map[string][]linkclient.ApplyOffer{
		"a request":                     {upOffer()},
		"a check, then a request":       {checkOffer(2), upOffer()},
		"two checks, then a request":    {checkOffer(2), checkOffer(3), upOffer()},
		"three checks, then a request":  {checkOffer(2), checkOffer(3), checkOffer(4), upOffer()},
		"the same check, then the next": {checkOffer(1), checkOffer(2), upOffer()},
	} {
		t.Run(name, func(t *testing.T) {
			c := &checker{look: slow}
			f, link := checking(t, c, checkOffer(1))
			f.start()
			f.eventually("the first check", func() bool { b, _ := c.seen(); return len(b) == 1 })
			link.offer(then...)
			f.eventually("the request", func() bool { return c.count() == 1 })
			f.end()
			begun, overlap := c.seen()
			if overlap != 0 || begun[len(begun)-1] != upRequest {
				t.Errorf("begun %v, %d of them beside another", begun, overlap)
			}
			if got := link.answered(); len(got) != 0 {
				t.Errorf("a check called off was answered: %+v", got)
			}
		})
	}
}

// An answer is sent again when the hub did not answer, and not when the hub
// says that it has no such check. One the hub refuses is not looked at
// again when it is given again; one it did not know is.
func TestAnAnswerIsSentUntilTheHubHasIt(t *testing.T) {
	for _, tc := range []struct {
		name          string
		errs          []error
		sent, begun   int
		answeredAtEnd int
	}{
		{"no answer, then taken", []error{errors.New("no way there")}, 2, 1, 1},
		{"unknown, given again", []error{linkclient.ErrCheckUnknown}, 2, 2, 1},
		{"refused, given again", []error{linkclient.ErrCheckRefused}, 1, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &checker{}
			f, link := checking(t, c, checkOffer(1))
			link.checkErrs = tc.errs
			f.start()
			f.eventually("the first answer", func() bool { return link.count("checked ") >= 1 })
			if tc.name != "no answer, then taken" {
				time.Sleep(20 * time.Millisecond)
				link.offer(checkOffer(1))
			}
			f.eventually("every answer", func() bool { return link.count("checked ") >= tc.sent })
			polls := link.count("poll ")
			f.eventually("more polls", func() bool { return link.count("poll ") > polls+5 })
			f.end()
			begun, _ := c.seen()
			if link.count("checked ") != tc.sent || len(begun) != tc.begun || len(link.answered()) != tc.answeredAtEnd {
				t.Errorf("sent %d, begun %v, taken %d", link.count("checked "), begun, len(link.answered()))
			}
		})
	}
}

// The end of a term calls the check off: nothing is sent after it.
func TestTheEndOfATermCallsTheCheckOff(t *testing.T) {
	gone := make(chan struct{})
	c := &checker{look: func(ctx context.Context, _ int) linkclient.UpgradeCheckAnswer {
		<-ctx.Done()
		close(gone)
		return linkclient.UpgradeCheckAnswer{}
	}}
	f, link := checking(t, c, checkOffer(1))
	f.start()
	f.eventually("the check", func() bool { b, _ := c.seen(); return len(b) == 1 })
	f.end()
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Fatal("the check goes on after the term")
	}
	time.Sleep(20 * time.Millisecond)
	if n := link.count("checked "); n != 0 {
		t.Errorf("%d answers after the term", n)
	}
}
