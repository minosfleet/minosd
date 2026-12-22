package run

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// importScript is what scripted answers to config import calls.
type importScript struct {
	offer    *linkclient.ConfigImportOffer
	pollErr  error
	sent     []linkclient.ConfigImportMachine
	totals   []uint32
	tooLarge int
	// again gives the offer at every poll; readErr answers every read.
	again   bool
	readErr error
}

var importScripts sync.Map // *scripted -> *importScript

func scriptOf(s *scripted) *importScript {
	v, _ := importScripts.LoadOrStore(s, &importScript{})
	return v.(*importScript)
}

func (s *scripted) ConfigImportPoll(_ context.Context, epoch uint64, stream string) (linkclient.ConfigImportOffer, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("importpoll epoch=%d", epoch)
	sc := scriptOf(s)
	if sc.pollErr != nil {
		return linkclient.ConfigImportOffer{}, false, sc.pollErr
	}
	if sc.offer == nil {
		return linkclient.ConfigImportOffer{}, false, nil
	}
	o := *sc.offer
	if !sc.again {
		sc.offer = nil // offered once
	}
	return o, true, nil
}

func (s *scripted) ConfigImportRead(_ context.Context, epoch uint64, stream, request string, m *linkclient.ConfigImportMachine, total uint32) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.note("importread epoch=%d request=%s", epoch, request)
	sc := scriptOf(s)
	if m == nil {
		sc.tooLarge++
		return nil
	}
	sc.sent = append(sc.sent, *m)
	sc.totals = append(sc.totals, total)
	return sc.readErr
}

// importing makes the fixture's agent one that reads imports with the
// setting, its snapshot naming two machines; read records the machines
// ReadImport was given, each followed by the contract it was given.
func importing(f *fixture, setting string, tooLarge bool) *[][]string {
	f.reads = observe.Snapshot{KeyGen: "k1", Objects: []observe.Object{
		{Machine: "10.0.0.1", Kind: observe.KindVersion, Fields: []observe.Field{{Path: "tag", Value: observe.Value{Kind: observe.KindClear, Clear: "v1.14.5"}}}},
		{Machine: "10.0.0.2", Kind: observe.KindVersion, Fields: []observe.Field{{Path: "tag", Value: observe.Value{Kind: observe.KindClear, Clear: "v1.14.5"}}}},
	}}
	var (
		mu   sync.Mutex
		read [][]string
	)
	f.agent.cfg.ConfigImport = setting
	f.agent.cfg.ReadImport = func(_ context.Context, machines []string, contract string, _ *linkclient.Intent) ([]linkclient.ConfigImportMachine, bool) {
		mu.Lock()
		read = append(read, append(slices.Clone(machines), "contract="+contract))
		mu.Unlock()
		if tooLarge {
			return nil, true
		}
		var out []linkclient.ConfigImportMachine
		for _, m := range machines {
			out = append(out, linkclient.ConfigImportMachine{Machine: m, Role: "worker", Text: "machine: {}\n"})
		}
		return out, false
	}
	return &read
}

// withImports makes scripted's sessions say they take imports.
func withImports(link *scripted, offer *linkclient.ConfigImportOffer) *importScript {
	sc := scriptOf(link)
	sc.offer = offer
	return sc
}

// An allowed agent asks for an import after the snapshot and reads only the
// machines of its own snapshot: an address the hub names that the snapshot
// does not is never read, and is sent as unreachable. Every machine goes in
// its own call with the total.
func TestAnImportReadsOnlyTheSnapshotsMachines(t *testing.T) {
	link := &scripted{has: true, configImports: true}
	sc := withImports(link, &linkclient.ConfigImportOffer{Request: "ci-000000000000000000000001", Machines: []string{"10.0.0.2", "192.0.2.77"}, Contract: "1.13"})
	f := newFixture(t, link)
	read := importing(f, linkclient.ConfigImportAllowed, false)
	f.start()
	f.eventually("the read sent", func() bool { return link.count("importread ") >= 2 })
	f.end()
	if len(*read) != 1 || !slices.Equal((*read)[0], []string{"10.0.0.2", "contract=1.13"}) {
		t.Errorf("ReadImport was given %v, want only 10.0.0.2 with the offer's contract", *read)
	}
	if len(sc.sent) != 2 || sc.sent[0].Machine != "10.0.0.2" || sc.sent[1].Machine != "192.0.2.77" || sc.sent[1].Reason != linkclient.ImportUnreachable || sc.sent[1].Text != "" {
		t.Errorf("sent %+v", sc.sent)
	}
	for _, n := range sc.totals {
		if n != 2 {
			t.Errorf("a machine was sent with the total %d, want 2", n)
		}
	}
	log := strings.Join(link.log(), "\n")
	if i, j := strings.Index(log, "send "), strings.Index(log, "importpoll "); i < 0 || j < i {
		t.Errorf("the import was asked for before the first snapshot was published:\n%s", log)
	}
}

// An offer without machines reads every machine of the snapshot.
func TestAnImportOfEveryMachine(t *testing.T) {
	link := &scripted{has: true, configImports: true}
	sc := withImports(link, &linkclient.ConfigImportOffer{Request: "ci-000000000000000000000002"})
	f := newFixture(t, link)
	read := importing(f, linkclient.ConfigImportAllowed, false)
	f.start()
	f.eventually("the read sent", func() bool { return link.count("importread ") >= 2 })
	f.end()
	if len(*read) != 1 || !slices.Equal((*read)[0], []string{"10.0.0.1", "10.0.0.2", "contract="}) {
		t.Errorf("ReadImport was given %v", *read)
	}
	if len(sc.sent) != 2 {
		t.Errorf("sent %+v", sc.sent)
	}
}

// The owner's forbidden: the agent never asks, and says forbidden in its
// Hello; a session that does not take imports is not asked either.
func TestAForbiddenAgentNeverAsks(t *testing.T) {
	for _, tc := range []struct {
		name    string
		setting string
		takes   bool
	}{{"forbidden", linkclient.ConfigImportForbidden, true}, {"a hub without imports", linkclient.ConfigImportAllowed, false}} {
		link := &scripted{has: true, configImports: tc.takes}
		withImports(link, &linkclient.ConfigImportOffer{Request: "ci-000000000000000000000003"})
		f := newFixture(t, link)
		read := importing(f, tc.setting, false)
		f.start()
		f.eventually("several snapshots", func() bool { return link.count("send ") >= 3 })
		f.end()
		if link.count("importpoll ") != 0 || len(*read) != 0 {
			t.Errorf("%s: %d polls, %d reads", tc.name, link.count("importpoll "), len(*read))
		}
	}
}

// A read too large is said once, with nothing of it.
func TestATooLargeImportSendsNothingOfIt(t *testing.T) {
	link := &scripted{has: true, configImports: true}
	sc := withImports(link, &linkclient.ConfigImportOffer{Request: "ci-000000000000000000000004"})
	f := newFixture(t, link)
	importing(f, linkclient.ConfigImportAllowed, true)
	f.start()
	f.eventually("the read said", func() bool { return link.count("importread ") >= 1 })
	f.end()
	if sc.tooLarge != 1 || len(sc.sent) != 0 {
		t.Errorf("too large: %d, sent %d", sc.tooLarge, len(sc.sent))
	}
}

// The hub gives an import again while it is open. One whose read it refuses
// for what it carries is read twice and not once a period: every read opens
// each machine's configuration. A read that failed otherwise is made again.
func TestAnImportTheHubRefusesIsNotReadForEver(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		refused bool
	}{
		{"refused", fmt.Errorf("the read: %w", linkclient.ErrImportRefused), true},
		{"not answered", errors.New("no answer"), false},
	} {
		link := &scripted{has: true, configImports: true}
		sc := withImports(link, &linkclient.ConfigImportOffer{Request: "ci-000000000000000000000005"})
		sc.again, sc.readErr = true, tc.err
		f := newFixture(t, link)
		importing(f, linkclient.ConfigImportAllowed, false)
		f.start()
		f.eventually("several polls", func() bool { return link.count("importpoll ") >= 6 })
		f.end()
		if n := link.count("importread "); tc.refused && n != importTries || !tc.refused && n < 5 {
			t.Errorf("%s: %d reads were sent in %d polls", tc.name, n, link.count("importpoll "))
		}
	}
}

// A hub without the import calls is asked once per session.
func TestAHubWithoutImportCallsIsAskedOncePerSession(t *testing.T) {
	link := &scripted{has: true, configImports: true}
	sc := withImports(link, nil)
	sc.pollErr = linkclient.ErrUnimplemented
	f := newFixture(t, link)
	importing(f, linkclient.ConfigImportAllowed, false)
	f.start()
	f.eventually("several snapshots", func() bool { return link.count("send ") >= 4 })
	f.end()
	if n := link.count("importpoll "); n != 1 {
		t.Errorf("asked %d times in one session, want 1", n)
	}
}

// An import is read with the cluster's intent only from a hub that takes
// the settings and only when the intent is of the settings form; then the
// intent ReadImport is given is the hub's, its version included.
func TestAnImportIsReadWithTheSettingsIntent(t *testing.T) {
	settingsIntent := &linkclient.Intent{Settings: true, Contract: "1.14", Version: 9, Patches: "machine: {}\n"}
	for name, c := range map[string]struct {
		settings bool
		now      *linkclient.Intent
		version  uint64
	}{
		"the settings form":             {true, settingsIntent, 9},
		"a hub without the settings":    {false, settingsIntent, 0},
		"an intent of the patches form": {true, &linkclient.Intent{Version: 3, Patches: "machine: {}\n"}, 0},
		"no intent":                     {true, nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			link := &scripted{has: true, configImports: true, settings: c.settings, intentNow: c.now}
			withImports(link, &linkclient.ConfigImportOffer{Request: "ci-000000000000000000000003", Machines: []string{"10.0.0.2"}})
			f := newFixture(t, link)
			importing(f, linkclient.ConfigImportAllowed, false)
			var (
				mu    sync.Mutex
				given []*linkclient.Intent
			)
			read := f.agent.cfg.ReadImport
			f.agent.cfg.ReadImport = func(ctx context.Context, machines []string, contract string, in *linkclient.Intent) ([]linkclient.ConfigImportMachine, bool) {
				mu.Lock()
				given = append(given, in)
				mu.Unlock()
				return read(ctx, machines, contract, in)
			}
			f.start()
			f.eventually("the read sent", func() bool { return link.count("importread ") >= 1 })
			f.end()
			mu.Lock()
			defer mu.Unlock()
			if len(given) != 1 {
				t.Fatalf("ReadImport was called %d times", len(given))
			}
			switch in := given[0]; {
			case c.version == 0 && in != nil:
				t.Errorf("ReadImport was given an intent: %+v", *in)
			case c.version != 0 && (in == nil || in.Version != c.version || !in.Settings):
				t.Errorf("ReadImport was given %+v, want the settings intent of version %d", in, c.version)
			}
		})
	}
}
