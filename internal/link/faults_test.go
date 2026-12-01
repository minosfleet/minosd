package link

import (
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/faults/faultnet"
	"github.com/minosfleet/minosd/internal/faults/faultstore"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// The hub's side of the link under faults of its store and of the network,
// through the agent's real client: enrolment, Hello and a snapshot in three
// chunks. Each failed run is held to the same rules: the agent is told,
// with an error it tries again after and never with a refusal that stops
// it or sends it to its owner; nothing half-written is in the store; no
// secret is in an error or in the hub's log; and the same call with no
// fault then succeeds once, with no second publication and no view going
// back.

// refusal reports whether err is one the agent stops on, or acts on as the
// hub's word about its identity or its report: a fault of the network or of
// the hub's store must never be one.
func refusal(err error) bool {
	var stale *linkclient.StaleError
	for _, r := range []error{linkclient.ErrJoinRefused, linkclient.ErrRevoked, linkclient.ErrUnknown,
		linkclient.ErrCertificate, linkclient.ErrRequest, linkclient.ErrHubNotPinned, linkclient.ErrHandshakeRefused,
		linkclient.ErrNoIdentity, linkclient.ErrExpired, linkclient.ErrBadAnswer, linkclient.ErrReportRefused,
		linkclient.ErrSnapshotTooLarge, linkclient.ErrStreamTaken} {
		if errors.Is(err, r) {
			return true
		}
	}
	return errors.As(err, &stale)
}

// noSecretIn holds that text has none of the secrets and nothing that
// looks like a key, a certificate or a join token.
func (s *stand) noSecretIn(what, text string, secrets ...string) {
	s.t.Helper()
	for _, secret := range append(append(secrets, s.keys...), "PRIVATE KEY", "BEGIN ", "MII", auth.JoinTokenPrefix) {
		if secret != "" && strings.Contains(text, secret) {
			s.t.Errorf("%s holds a secret or something encoded (%.12s...)", what, secret)
		}
	}
}

// dump is every row the hub keeps.
func (s *stand) dump() string {
	s.t.Helper()
	d, err := faultstore.Dump(context.Background(), s.path)
	if err != nil {
		s.t.Fatal(err)
	}
	return d
}

// sameDump fails the test when now differs from before, naming the lines.
func sameDump(t *testing.T, what, before, now string) {
	t.Helper()
	if now == before {
		return
	}
	b, n := strings.Split(before, "\n"), strings.Split(now, "\n")
	var diff []string
	for _, l := range n {
		if !slices.Contains(b, l) {
			diff = append(diff, "+ "+l)
		}
	}
	for _, l := range b {
		if !slices.Contains(n, l) {
			diff = append(diff, "- "+l)
		}
	}
	t.Errorf("%s left something in the store:\n%s", what, strings.Join(diff, "\n"))
}

// faultyStand is a stand whose server works on a faulty store and, with
// net, on a faulty network.
func faultyStand(t *testing.T, withNet bool) (*stand, *faultstore.Store, *faultnet.Listener) {
	t.Helper()
	var fs *faultstore.Store
	var fl *faultnet.Listener
	var wrapNet func(net.Listener) net.Listener
	if withNet {
		wrapNet = func(ln net.Listener) net.Listener { fl = faultnet.Wrap(ln); return fl }
	}
	s := newStandOn(t, wrapNet, func(st store.Store) store.Store { fs = faultstore.Wrap(st); return fs })
	return s, fs, fl
}

// sweep runs call with the fault of the class at step n = 1, 2, ... of the
// store, until a run in which it did not fire. failed checks each run in
// which it fired. It returns the number of steps of the run that succeeded.
func sweep(t *testing.T, fs *faultstore.Store, class faultstore.Class, call func() error, failed func(step faultstore.Step, err error)) int {
	t.Helper()
	for n := 1; n <= 500; n++ {
		if err := fs.Arm(n, class); err != nil {
			t.Fatal(err)
		}
		err := call()
		step, fired := fs.Fired()
		if !fired {
			fs.Disarm()
			if err != nil {
				t.Fatalf("with no fault fired (step %d) the call failed: %v", n, err)
			}
			if n < 3 {
				t.Fatalf("the call took %d steps of the store: the sweep sees nothing", n-1)
			}
			return n - 1
		}
		fs.Disarm()
		if err == nil {
			t.Fatalf("the fault at step %d (%s) fired and the call succeeded", step.N, step.Point)
		}
		failed(step, err)
		if t.Failed() {
			t.FailNow()
		}
	}
	t.Fatal("the sweep did not end")
	return 0
}

func TestEnrolmentUnderEveryStoreFault(t *testing.T) {
	ctx := context.Background()
	for _, class := range faultstore.Classes {
		t.Run(class.String(), func(t *testing.T) {
			s, fs, _ := faultyStand(t, false)
			s.cluster("cl-1")
			tk := s.joinToken("cl-1", time.Hour)
			c, mem := s.agentClient("cl-1")
			before := s.dump()
			steps := sweep(t, fs, class, func() error { return c.Enrol(ctx, tk.file) }, func(step faultstore.Step, err error) {
				what := fmt.Sprintf("an enrolment with the fault at step %d (%s)", step.N, step.Point)
				if !errors.Is(err, linkclient.ErrUnavailable) {
					t.Errorf("%s: %v; want the hub's unavailable", what, err)
				}
				if saved, _ := mem.Load(ctx); saved != nil {
					t.Errorf("%s: the agent keeps an identity", what)
				}
				sameDump(t, what, before, s.dump())
				s.noSecretIn(what+": the error", err.Error(), tk.value)
			})
			if b, ok := s.binding("cl-1"); !ok || b.State != store.LinkBindingActive {
				t.Errorf("after the sweep: binding %v, found %v; want an active one", b, ok)
			}
			if st := s.tokenState(tk.id); st != "used" {
				t.Errorf("after the sweep the join token is %q, want used", st)
			}
			s.mu.Lock()
			enrolled := len(s.enrolled)
			s.mu.Unlock()
			if enrolled != 1 {
				t.Errorf("%d enrolments were reported, want one", enrolled)
			}
			s.noSecretIn("the hub's log", s.logs.String(), tk.value)
			t.Logf("%d steps of the store", steps)
		})
	}
}

func TestHelloUnderEveryStoreFault(t *testing.T) {
	ctx := context.Background()
	hello := linkclient.Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1}
	for _, class := range faultstore.Classes {
		t.Run(class.String(), func(t *testing.T) {
			s, fs, _ := faultyStand(t, false)
			s.cluster("cl-1")
			c, _ := s.enrolledAgent("cl-1")
			before, epoch := s.dump(), s.epochOf("cl-1")
			var session linkclient.Session
			sweep(t, fs, class, func() error {
				var err error
				session, err = c.Hello(ctx, hello)
				return err
			}, func(step faultstore.Step, err error) {
				what := fmt.Sprintf("a Hello with the fault at step %d (%s)", step.N, step.Point)
				if !errors.Is(err, linkclient.ErrUnavailable) {
					t.Errorf("%s: %v; want the hub's unavailable", what, err)
				}
				sameDump(t, what, before, s.dump())
				s.noSecretIn(what+": the error", err.Error())
			})
			if session.Epoch != epoch+1 || !session.Snapshot {
				t.Errorf("the Hello after the sweep: %+v; want epoch %d, the next, which no failed Hello took, and a snapshot", session, epoch+1)
			}
			s.noSecretIn("the hub's log", s.logs.String())
		})
	}
}

// snapshotAt is a snapshot of three chunks at position k of stream s1: one
// machine a chunk, named for k, so each snapshot has a view of its own.
func snapshotAt(k int) linkclient.Snapshot {
	var chunks []linkclient.SnapshotChunk
	for i := 1; i <= 3; i++ {
		chunks = append(chunks, linkclient.SnapshotChunk{Objects: []*linkv1alpha1.ObservedObject{member(fmt.Sprintf("10.0.%d.%d", k, i), i == 1)}})
	}
	reason := linkclient.ReasonOverflow
	if k == 1 {
		reason = linkclient.ReasonNone
	}
	return linkclient.Snapshot{Stream: "s1", ID: fmt.Sprintf("snap-%d", k), AsOf: uint64(k), KeyGeneration: "k1",
		Reason: reason, Chunks: chunks, HighestSent: uint64(k)}
}

// publications counts what the server announced, by the first machine of
// the snapshot, which names it.
type publications struct {
	mu sync.Mutex
	n  map[string]int
}

func (p *publications) of(k int) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.n[fmt.Sprintf("10.0.%d.1", k)]
}

func (s *stand) countPublications(after func()) *publications {
	p := &publications{n: map[string]int{}}
	s.onPublish(func(pub Publication) (func(), error) {
		return func() {
			p.mu.Lock()
			p.n[pub.Objects[0].GetMachine()]++
			p.mu.Unlock()
			if after != nil {
				after()
			}
		}, nil
	})
	return p
}

// deliver sends snap from chunk from as the agent does after a failure:
// again from the chunk that was not acknowledged, from the first when the
// hub asks for it, and after a new Hello when the session is gone. After an
// error the agent may try again on (the network's or the hub's), it waits
// before the next attempt, as the agent's backoff does: six attempts at once
// tell nothing about the hub when the error was a moment's (a connection the
// client has not yet seen reset, a hub still finishing the cut request). The
// waits add up to 1.5 s. A failure names every attempt's error.
func (s *stand) deliver(c *linkclient.Client, epoch *uint64, snap linkclient.Snapshot, from int) (renewed bool) {
	s.t.Helper()
	ctx := context.Background()
	var tried []string
	for attempt := range 6 {
		if attempt > 0 && strings.HasPrefix(tried[attempt-1], "transient ") {
			time.Sleep(time.Duration(attempt) * 100 * time.Millisecond)
		}
		next, err := c.SendSnapshot(ctx, *epoch, snap, from)
		kind := "transient "
		if err == nil || errors.Is(err, linkclient.ErrSnapshotAgain) || errors.Is(err, linkclient.ErrFenced) || refusal(err) {
			kind = ""
		}
		tried = append(tried, fmt.Sprintf("%sfrom %d: %v", kind, from, err))
		switch {
		case err == nil:
			return renewed
		case errors.Is(err, linkclient.ErrSnapshotAgain):
			from = 1
		case errors.Is(err, linkclient.ErrFenced):
			session, err := c.Hello(ctx, linkclient.Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: snap.HighestSent + 1, BufferedHigh: snap.HighestSent})
			if err != nil {
				s.t.Fatalf("a Hello after fenced: %v", err)
			}
			*epoch, from, renewed = session.Epoch, 1, true
		case refusal(err):
			s.t.Fatalf("%s sent again with no fault: %v", snap.ID, err)
		default:
			from = next
		}
	}
	s.t.Fatalf("%s was not delivered with no fault:\n%s", snap.ID, strings.Join(tried, "\n"))
	return renewed
}

// viewAt holds that the view is snapshot k, published once.
func (s *stand) viewAt(what string, id string, k int, pubs *publications) {
	s.t.Helper()
	ctx := context.Background()
	if err := s.store.Read(ctx, func(q store.Queries) error {
		v, err := q.GetLinkView(ctx, id)
		if err != nil {
			return err
		}
		if v.Position != int64(k) || v.Snapshot != fmt.Sprintf("snap-%d", k) || v.SnapshotChunks != 3 {
			s.t.Errorf("%s: the view is %s@%d %s (%d chunks); want snap-%d at %d", what, v.Stream, v.Position, v.Snapshot, v.SnapshotChunks, k, k)
		}
		return nil
	}); err != nil {
		s.t.Fatalf("%s: %v", what, err)
	}
	if n := pubs.of(k); n != 1 {
		s.t.Errorf("%s: snap-%d was published %d times, want once", what, k, n)
	}
}

func TestASnapshotUnderEveryStoreFault(t *testing.T) {
	ctx := context.Background()
	for _, class := range faultstore.Classes {
		t.Run(class.String(), func(t *testing.T) {
			s, fs, _ := faultyStand(t, false)
			s.cluster("cl-1")
			c, mem := s.enrolledAgent("cl-1")
			id, _ := s.identityOf(mem)
			pubs := s.countPublications(nil)
			session, err := c.Hello(ctx, linkclient.Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1})
			if err != nil {
				t.Fatal(err)
			}
			epoch := session.Epoch
			k := 1
			s.deliver(c, &epoch, snapshotAt(k), 1)
			s.viewAt("the first snapshot", id.ClusterID, k, pubs)
			for n := 1; ; n++ {
				k++
				snap := snapshotAt(k)
				before, view := s.dump(), s.viewState(id, "s1")
				if err := fs.Arm(n, class); err != nil {
					t.Fatal(err)
				}
				next, err := c.SendSnapshot(ctx, epoch, snap, 1)
				step, fired := fs.Fired()
				fs.Disarm()
				if !fired {
					if err != nil {
						t.Fatalf("with no fault fired the snapshot failed: %v", err)
					}
					s.viewAt("the snapshot with no fault", id.ClusterID, k, pubs)
					if n < 4 {
						t.Fatalf("the snapshot took %d steps of the store: the sweep sees nothing", n-1)
					}
					t.Logf("%d steps of the store", n-1)
					break
				}
				what := fmt.Sprintf("snap-%d with the fault at step %d (%s)", k, step.N, step.Point)
				if !errors.Is(err, linkclient.ErrUnavailable) {
					t.Fatalf("%s: %v; want the hub's unavailable", what, err)
				}
				if now := s.viewState(id, "s1"); now != view {
					t.Fatalf("%s changed the view:\n now    %s\n before %s", what, now, view)
				}
				if pubs.of(k) != 0 {
					t.Fatalf("%s was published", what)
				}
				sameDump(t, what, before, s.dump())
				s.noSecretIn(what+": the error", err.Error())
				if s.deliver(c, &epoch, snap, next) {
					t.Fatalf("%s: sent again, it needed a new session: the failure cost the session", what)
				}
				s.viewAt(what+", sent again", id.ClusterID, k, pubs)
			}
			s.noSecretIn("the hub's log", s.logs.String())
		})
	}
}

// netSweep runs call on a new connection with the fault mk(k) for k = 1,
// 1+step, ... bytes, until a run that the fault did not touch. failed
// checks each run that it touched and failed.
func netSweep(t *testing.T, fl *faultnet.Listener, c *linkclient.Client, mk func(k int64) faultnet.Fault, call func() error, failed func(k int64, err error)) {
	t.Helper()
	const step = 97
	for k := int64(1); k < 1<<16; k += step {
		c.Close()
		fired := fl.Fired()
		fl.Set(mk(k))
		err := call()
		fl.Set(faultnet.Fault{})
		if fl.Fired() == fired {
			if err != nil {
				t.Fatalf("with no fault fired (%d bytes) the call failed: %v", k, err)
			}
			if k == 1 {
				t.Fatal("the first byte did not fire the fault: the sweep sees nothing")
			}
			return
		}
		if err != nil {
			failed(k, err)
		}
		if t.Failed() {
			t.FailNow()
		}
	}
	t.Fatal("the network sweep did not end")
}

var netFaults = map[string]func(k int64) faultnet.Fault{
	"reset after k bytes read":    func(k int64) faultnet.Fault { return faultnet.Fault{ResetAfterRead: k} },
	"reset after k bytes written": func(k int64) faultnet.Fault { return faultnet.Fault{ResetAfterWrite: k} },
	"closed after k bytes written": func(k int64) faultnet.Fault {
		return faultnet.Fault{CloseAfterWrite: k}
	},
}

// An enrolment cut anywhere: the agent tries again. If the hub had
// committed it, the token is spent and the hub's answer lost: the same
// token is then refused, the owner issues another, and the next enrolment
// replaces the binding the agent never got. Never two active bindings.
func TestEnrolmentUnderNetworkFaults(t *testing.T) {
	ctx := context.Background()
	for name, mk := range netFaults {
		t.Run(name, func(t *testing.T) {
			s, _, fl := faultyStand(t, true)
			s.cluster("cl-1")
			c, mem := s.agentClient("cl-1")
			var secrets []string
			tk := s.joinToken("cl-1", time.Hour)
			secrets = append(secrets, tk.value)
			before := 0 // the bindings of the cluster before the call
			// A fault that fires after the agent read the whole answer leaves
			// a call that succeeded and a spent token: the next run takes a
			// new one.
			netSweep(t, fl, c, mk, func() error {
				before = s.bindingCount("cl-1")
				err := c.Enrol(ctx, tk.file)
				if err == nil {
					s.watchKey(mem)
					s.oneActiveBinding("an enrolment that got its answer", "cl-1", mem)
					tk = s.joinToken("cl-1", time.Hour)
					secrets = append(secrets, tk.value)
				}
				return err
			}, func(k int64, err error) {
				what := fmt.Sprintf("an enrolment cut at %d bytes", k)
				if refusal(err) {
					t.Errorf("%s: %v; want an error the agent tries again after", what, err)
				}
				s.noSecretIn(what+": the error", err.Error(), tk.value)
				// The agent's error says nothing of whether the hub committed:
				// the hub may still be handling the request whose answer was
				// cut, and commit after the agent saw the error. This first
				// read may come before the hub decided; what follows handles
				// both answers, and the store says which enrolment counted.
				spent := s.tokenState(tk.id) == "used"
				if !spent {
					// Nothing committed yet: the same token again. Of this call
					// and the cut one, exactly one spends it (the spending is one
					// transaction); the store tells which.
					err := c.Enrol(ctx, tk.file)
					switch {
					case err == nil:
					case errors.Is(err, linkclient.ErrJoinRefused):
						// Refused only because the cut request committed
						// meanwhile: its binding is in the store, the token is
						// spent.
						if st, n := s.tokenState(tk.id), s.bindingCount("cl-1"); st != "used" || n != before+1 {
							t.Fatalf("%s: the same token again was refused, with the token %s and %d new bindings; want refused only after the cut enrolment committed", what, st, n-before)
						}
						spent = true
					default:
						t.Fatalf("%s: the same token again, with no fault: %v", what, err)
					}
					if !spent {
						if n := s.bindingCount("cl-1"); n != before+1 {
							t.Errorf("%s, then enrolled with the same token: %d new bindings, want one", what, n-before)
						}
					}
				} else if err := c.Enrol(ctx, tk.file); !errors.Is(err, linkclient.ErrJoinRefused) {
					t.Errorf("%s: the spent token again: %v; want refused", what, err)
				}
				if spent {
					// The cut enrolment committed and its answer was lost: the
					// owner issues another token, and its enrolment replaces the
					// binding the agent never got.
					tk = s.joinToken("cl-1", time.Hour)
					secrets = append(secrets, tk.value)
					if err := c.Enrol(ctx, tk.file); err != nil {
						t.Fatalf("%s: enrolling with a new token: %v", what, err)
					}
					if n := s.bindingCount("cl-1"); n != before+2 {
						t.Errorf("%s, then enrolled with a new token: %d new bindings, want two", what, n-before)
					}
				}
				s.watchKey(mem)
				s.oneActiveBinding(what, "cl-1", mem)
				tk = s.joinToken("cl-1", time.Hour)
				secrets = append(secrets, tk.value)
			})
			s.oneActiveBinding("after the sweep", "cl-1", mem)
			s.noSecretIn("the hub's log", s.logs.String(), secrets...)
		})
	}
}

// oneActiveBinding holds that the cluster has one active binding, and that
// it is the agent's.
func (s *stand) oneActiveBinding(what, clusterID string, mem *linkclient.MemoryStore) {
	s.t.Helper()
	active, table := 0, false
	for _, l := range strings.Split(s.dump(), "\n") {
		if !strings.HasPrefix(l, "  ") {
			table = strings.HasPrefix(l, "link_bindings:")
		} else if table && strings.Contains(l, " cluster_id="+clusterID+" ") && strings.Contains(l, " state="+store.LinkBindingActive) {
			active++
		}
	}
	b, ok := s.binding(clusterID)
	id, _ := s.identityOf(mem)
	if active != 1 || !ok || b.Binding != string(id.Binding) {
		s.t.Errorf("%s: %d active bindings, the current %v; want one, the agent's", what, active, b.Binding)
	}
}

// A Hello cut anywhere: the agent tries again, and gets a session whose
// epoch is above every epoch before it.
func TestHelloUnderNetworkFaults(t *testing.T) {
	ctx := context.Background()
	hello := linkclient.Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1}
	for name, mk := range netFaults {
		t.Run(name, func(t *testing.T) {
			s, _, fl := faultyStand(t, true)
			s.cluster("cl-1")
			c, _ := s.enrolledAgent("cl-1")
			var last uint64
			netSweep(t, fl, c, mk, func() error {
				session, err := c.Hello(ctx, hello)
				if err == nil {
					if session.Epoch <= last {
						t.Errorf("epoch %d after %d", session.Epoch, last)
					}
					last = session.Epoch
				}
				return err
			}, func(k int64, err error) {
				what := fmt.Sprintf("a Hello cut at %d bytes", k)
				s.noSecretIn(what+": the error", err.Error())
				if refusal(err) {
					t.Errorf("%s: %v; want an error the agent tries again after", what, err)
				}
				session, err := c.Hello(ctx, hello)
				if err != nil || session.Epoch <= last {
					t.Errorf("%s, then with no fault: %+v, %v; want an epoch above %d", what, session, err, last)
				}
				last = session.Epoch
			})
			s.noSecretIn("the hub's log", s.logs.String())
		})
	}
}

// A snapshot cut anywhere: sent again it is published once, and the view
// never goes back.
func TestASnapshotUnderNetworkFaults(t *testing.T) {
	ctx := context.Background()
	for name, mk := range netFaults {
		t.Run(name, func(t *testing.T) {
			s, _, fl := faultyStand(t, true)
			s.cluster("cl-1")
			c, mem := s.enrolledAgent("cl-1")
			id, _ := s.identityOf(mem)
			pubs := s.countPublications(nil)
			session, err := c.Hello(ctx, linkclient.Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1})
			if err != nil {
				t.Fatal(err)
			}
			epoch, k := session.Epoch, 0
			var next int
			netSweep(t, fl, c, mk, func() error {
				k++
				var err error
				next, err = c.SendSnapshot(ctx, epoch, snapshotAt(k), 1)
				if err == nil {
					s.viewAt(fmt.Sprintf("snap-%d", k), id.ClusterID, k, pubs)
				}
				return err
			}, func(n int64, err error) {
				what := fmt.Sprintf("snap-%d cut at %d bytes", k, n)
				s.noSecretIn(what+": the error", err.Error())
				if refusal(err) {
					t.Errorf("%s: %v; want an error the agent tries again after", what, err)
				}
				if pubs.of(k) == 0 && k > 1 {
					s.viewAt(fmt.Sprintf("the view before %s", what), id.ClusterID, k-1, pubs)
				}
				s.deliver(c, &epoch, snapshotAt(k), next)
				s.viewAt(what+", sent again", id.ClusterID, k, pubs)
			})
			s.noSecretIn("the hub's log", s.logs.String())
		})
	}
}

// The hub commits and its answer never arrives: the connection is cut the
// moment the transaction is committed, before the reply is written.
func TestARepliesLostAfterTheCommit(t *testing.T) {
	ctx := context.Background()
	s, fs, fl := faultyStand(t, true)
	var armed atomic.Bool
	fs.OnCommit(func() {
		if armed.CompareAndSwap(true, false) {
			fl.Cut()
		}
	})

	// Enrolment: the token is spent and the certificate lost.
	s.cluster("cl-1")
	c, mem := s.agentClient("cl-1")
	tk := s.joinToken("cl-1", time.Hour)
	armed.Store(true)
	err := c.Enrol(ctx, tk.file)
	if err == nil || refusal(err) || armed.Load() {
		t.Fatalf("an enrolment whose answer was lost: %v (cut: %v); want an error the agent tries again after", err, !armed.Load())
	}
	if st := s.tokenState(tk.id); st != "used" {
		t.Errorf("the token of the lost enrolment is %q, want used", st)
	}
	if saved, _ := mem.Load(ctx); saved != nil {
		t.Error("the agent keeps an identity it was never sent")
	}
	if err := c.Enrol(ctx, tk.file); !errors.Is(err, linkclient.ErrJoinRefused) {
		t.Errorf("the spent token again: %v; want refused", err)
	}
	tk2 := s.joinToken("cl-1", time.Hour)
	if err := c.Enrol(ctx, tk2.file); err != nil {
		t.Fatalf("a new token: %v", err)
	}
	s.oneActiveBinding("after the lost enrolment", "cl-1", mem)

	// Hello: the epoch is taken, and the next Hello gets the one above.
	hello := linkclient.Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1}
	armed.Store(true)
	if _, err := c.Hello(ctx, hello); err == nil || refusal(err) || armed.Load() {
		t.Fatalf("a Hello whose answer was lost: %v; want an error the agent tries again after", err)
	}
	lost := s.epochOf("cl-1")
	session, err := c.Hello(ctx, hello)
	if err != nil || session.Epoch != lost+1 {
		t.Fatalf("the Hello after it: %+v, %v; want epoch %d, the one above the lost Hello's", session, err, lost+1)
	}

	// The last chunk: published, its acknowledgement lost; sent again it
	// is acknowledged and not published again.
	id, _ := s.identityOf(mem)
	pubs := s.countPublications(func() {
		if armed.CompareAndSwap(true, false) {
			fl.Cut()
		}
	})
	armed.Store(true)
	next, err := c.SendSnapshot(ctx, session.Epoch, snapshotAt(1), 1)
	if err == nil || refusal(err) || next != 3 || armed.Load() {
		t.Fatalf("a snapshot whose last acknowledgement was lost: next %d, %v; want chunk 3 and an error the agent tries again after", next, err)
	}
	s.viewAt("the snapshot whose acknowledgement was lost", id.ClusterID, 1, pubs)
	epoch := session.Epoch
	s.deliver(c, &epoch, snapshotAt(1), next)
	s.viewAt("the last chunk sent again", id.ClusterID, 1, pubs)
	if epoch != session.Epoch {
		t.Errorf("the last chunk sent again needed a new session (%d)", epoch)
	}
	s.noSecretIn("the hub's log", s.logs.String(), tk.value, tk2.value)
}

// A slow network delays and changes nothing; a stalled one ends the call
// at the caller's deadline with an error the agent tries again after.
func TestASlowAndAStalledNetwork(t *testing.T) {
	ctx := context.Background()
	s, _, fl := faultyStand(t, true)
	fl.Set(faultnet.Fault{Latency: 5 * time.Millisecond})
	s.cluster("cl-1")
	c, mem := s.enrolledAgent("cl-1")
	id, _ := s.identityOf(mem)
	pubs := s.countPublications(nil)
	hello := linkclient.Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1}
	session, err := c.Hello(ctx, hello)
	if err != nil {
		t.Fatalf("a Hello on a slow network: %v", err)
	}
	epoch := session.Epoch
	s.deliver(c, &epoch, snapshotAt(1), 1)
	s.viewAt("a snapshot on a slow network", id.ClusterID, 1, pubs)

	fl.Set(faultnet.Fault{Stall: true})
	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if _, err := c.Hello(short, hello); err == nil || refusal(err) {
		t.Errorf("a Hello on a stalled network: %v; want an error the agent tries again after", err)
	}
	short2, cancel2 := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel2()
	if _, err := c.SendSnapshot(short2, epoch, snapshotAt(2), 1); err == nil || refusal(err) {
		t.Errorf("a snapshot on a stalled network: %v; want an error the agent tries again after", err)
	}
	fl.Set(faultnet.Fault{})
	// The stalled connection is reset when the network comes back: a
	// call on it fails like any lost connection, and the next works.
	if session, err = c.Hello(ctx, hello); err != nil {
		if refusal(err) {
			t.Errorf("a Hello on the connection that stalled: %v; want an error the agent tries again after", err)
		}
		session, err = c.Hello(ctx, hello)
	}
	if err != nil || session.Epoch <= epoch {
		t.Fatalf("a Hello after the stall: %+v, %v", session, err)
	}
	epoch = session.Epoch
	s.deliver(c, &epoch, snapshotAt(2), 1)
	s.viewAt("a snapshot after the stall", id.ClusterID, 2, pubs)
	s.noSecretIn("the hub's log", s.logs.String())
}

// epochOf is the epoch the store holds for the cluster's link; 0 for none.
func (s *stand) epochOf(clusterID string) uint64 {
	s.t.Helper()
	var epoch int64
	if err := s.store.Read(context.Background(), func(q store.Queries) error {
		row, err := q.GetLinkSession(context.Background(), clusterID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		epoch = row.Epoch
		return err
	}); err != nil {
		s.t.Fatal(err)
	}
	return uint64(epoch)
}

// pemKeyForms returns forms of the private key in the PEM text that would
// show it if they were found in a log or an error: pieces of its DER in
// base64 and in hex, and its scalar in hex.
func pemKeyForms(t *testing.T, pemText []byte) []string {
	t.Helper()
	block, _ := pem.Decode(pemText)
	if block == nil {
		t.Fatal("the key file holds no PEM block")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		if key, err = x509.ParseECPrivateKey(block.Bytes); err != nil {
			t.Fatal(err)
		}
	}
	return keyForms(t, key)
}

func keyForms(t *testing.T, key any) []string {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	b64, hx := base64.StdEncoding.EncodeToString(der), hex.EncodeToString(der)
	out := []string{b64[:40], b64[40:80], b64[len(b64)-40:], hx[64:128], base64.RawURLEncoding.EncodeToString(der)[40:80]}
	if ec, ok := key.(*ecdsa.PrivateKey); ok {
		d, err := ec.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, hex.EncodeToString(d), base64.StdEncoding.EncodeToString(d)[:24])
	}
	return out
}

// watchKey adds the agent's current private key to what the stand looks
// for in logs and errors.
func (s *stand) watchKey(mem *linkclient.MemoryStore) {
	s.t.Helper()
	saved, err := mem.Load(context.Background())
	if err != nil || saved == nil {
		s.t.Fatalf("the agent keeps no identity: %v", err)
	}
	s.keys = append(s.keys, keyForms(s.t, saved.Key)...)
}

// bindingCount is the number of bindings the store holds for the cluster,
// in any state: each enrolment that committed made one.
func (s *stand) bindingCount(clusterID string) int {
	s.t.Helper()
	n, table := 0, false
	for _, l := range strings.Split(s.dump(), "\n") {
		if !strings.HasPrefix(l, "  ") {
			table = strings.HasPrefix(l, "link_bindings:")
		} else if table && strings.Contains(l, " cluster_id="+clusterID+" ") {
			n++
		}
	}
	return n
}
