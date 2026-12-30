package talosaccess

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/client"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// version is a read through the own apid, as the agent's reads are.
func version(ctx context.Context, c *client.Client) error {
	_, err := c.Version(ctx)
	return err
}

func listNodes(ctx context.Context, cs kubernetes.Interface) error {
	_, err := cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	return err
}

// settle lets the client see that apid ended its connections, as it does
// when apid restarts; the next call dials again.
func settle() { time.Sleep(300 * time.Millisecond) }

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func newTalosStand(t *testing.T) (*clock, *fakeMachined, *Access) {
	t.Helper()
	clk := newClock()
	f := startMachined(t, clk, generated(t, machine.TypeControlPlane), "cp-1")
	return clk, f, f.access()
}

// The requirement: the one role os:admin and a life of ten minutes, on
// every call of the socket the role os:admin.
func TestTheKeyIsAskedForTheOneRoleAndTheLifeOfTenMinutes(t *testing.T) {
	_, f, a := newTalosStand(t)
	if err := a.Talos(ctxT(t), version); err != nil {
		t.Fatalf("Talos: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.mints) != 1 {
		t.Fatalf("%d mints; want 1", len(f.mints))
	}
	if got := f.mints[0].roles; !slices.Equal(got, []string{"os:admin"}) {
		t.Errorf("roles asked %v; want [os:admin]", got)
	}
	if got := f.mints[0].ttl; got != 10*time.Minute {
		t.Errorf("life asked %v; want 10m0s", got)
	}
	if len(f.socketRoles) == 0 {
		t.Fatal("no call on the socket was seen")
	}
	for i, r := range f.socketRoles {
		if !slices.Equal(r, []string{"os:admin"}) {
			t.Errorf("socket call %d (%s) carried talos-role %v; want [os:admin]", i, f.socketCalls[i], r)
		}
	}
	if f.versions != 1 {
		t.Errorf("apid served %d reads; want 1", f.versions)
	}
}

// Half of the key's own life: machined back-dates it a minute, so it runs
// eleven minutes from a minute before the mint, and half of it is gone at
// 4m30s. Before, nothing is minted; at 4m30s the held key serves while a
// new one is minted in the background, and the next call dials again.
func TestTheKeyIsRenewedAtHalfItsLifeOnANewConnection(t *testing.T) {
	clk, f, a := newTalosStand(t)
	ctx := ctxT(t)
	if err := a.Talos(ctx, version); err != nil {
		t.Fatal(err)
	}
	clk.add(4*time.Minute + 29*time.Second)
	if err := a.Talos(ctx, version); err != nil {
		t.Fatal(err)
	}
	if n, h := f.mintCount(), f.handshakes(); n != 1 || h != 1 {
		t.Fatalf("at 4m29s: %d mints, %d handshakes; want 1 and 1", n, h)
	}
	clk.add(time.Second)
	first := a.heldTalos()
	if err := a.Talos(ctx, version); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a second mint", func() bool { return f.mintCount() == 2 && a.heldTalos() != first })
	if err := a.Talos(ctx, version); err != nil {
		t.Fatal(err)
	}
	if h := f.handshakes(); h != 2 {
		t.Errorf("at 4m30s: %d handshakes; want 2", h)
	}
}

// A rotated Talos CA retires every key: the call meets the client's refusal
// of apid's new certificate, one key is minted, the call runs once more on a
// new connection and passes.
func TestATalosCAChangedInTheMiddleMintsOnceAndRetriesOnce(t *testing.T) {
	_, f, a := newTalosStand(t)
	ctx := ctxT(t)
	if err := a.Talos(ctx, version); err != nil {
		t.Fatal(err)
	}
	f.rotateTalosCA()
	settle()
	runs := 0
	err := a.Talos(ctx, func(ctx context.Context, c *client.Client) error { runs++; return version(ctx, c) })
	if err != nil {
		t.Fatalf("after the rotation: %v", err)
	}
	if n := f.mintCount(); runs != 2 || n != 2 {
		t.Errorf("%d runs, %d mints; want 2 and 2", runs, n)
	}
}

// apid presents and takes only a CA machined does not hand out: the
// handshake fails on both sides, apid serves nothing; after one fresh mint the
// refusal is reported; within renewFloor fn's error is returned as it is,
// with no handshake to learn the refusal again and no mint.
func TestARefusalAfterAFreshKeyIsReportedAndPaced(t *testing.T) {
	clk, f, a := newTalosStand(t)
	ctx := ctxT(t)
	if err := a.Talos(ctx, version); err != nil {
		t.Fatal(err)
	}
	f.partCAs()
	settle()
	runs := 0
	count := func(ctx context.Context, c *client.Client) error { runs++; return version(ctx, c) }
	if err := a.Talos(ctx, count); !errors.Is(err, ErrTalosRefused) {
		t.Fatalf("err %v; want ErrTalosRefused", err)
	}
	if n := f.mintCount(); runs != 2 || n != 2 {
		t.Errorf("%d runs, %d mints; want 2 and 2", runs, n)
	}
	f.mu.Lock()
	served := f.versions
	f.mu.Unlock()
	if served != 1 {
		t.Errorf("apid served %d reads; want only the first, before its certificate changed", served)
	}
	// Within renewFloor no handshake is made to learn the refusal again:
	// fn's error is returned as it is, after one run, and nothing is minted.
	for range 10 {
		runs = 0
		err := a.Talos(ctx, count)
		if errors.Is(err, ErrTalosRefused) || status.Code(err) != codes.Unavailable || runs != 1 {
			t.Fatalf("within the floor: err %v, %d runs; want fn's Unavailable after 1", err, runs)
		}
	}
	if n := f.mintCount(); n != 2 {
		t.Errorf("within the floor: %d mints; want 2", n)
	}
	clk.add(renewFloor)
	runs = 0
	_ = a.Talos(ctx, count)
	if n := f.mintCount(); n != 3 || runs != 2 {
		t.Errorf("after the floor: %d mints, %d runs; want 3 and 2", n, runs)
	}
}

// An error of fn that only reads like a TLS refusal is not one: fn runs
// once, nothing is minted again.
func TestAnErrorThatQuotesTLSIsNotARefusal(t *testing.T) {
	_, f, a := newTalosStand(t)
	quoted := status.Error(codes.Unavailable, "x509: certificate signed by unknown authority")
	runs := 0
	err := a.Talos(ctxT(t), func(context.Context, *client.Client) error { runs++; return quoted })
	if !errors.Is(err, quoted) || runs != 1 || f.mintCount() != 1 {
		t.Errorf("err %v, %d runs, %d mints; want fn's error after 1 run and 1 mint", err, runs, f.mintCount())
	}
}

// The socket away: no key, the class of the failure, fn never runs.
func TestTheSocketAwayGivesNoKey(t *testing.T) {
	_, f, a := newTalosStand(t)
	f.stopSocket()
	ran := false
	err := a.Talos(ctxT(t), func(context.Context, *client.Client) error { ran = true; return nil })
	if !errors.Is(err, ErrSocket) {
		t.Fatalf("err %v; want ErrSocket", err)
	}
	if ran {
		t.Error("fn ran without a key")
	}
	if a.heldTalos() != nil {
		t.Error("a key is held after the socket was away")
	}
	if err := a.Kubernetes(ctxT(t), listNodes); !errors.Is(err, ErrSocket) {
		t.Errorf("Kubernetes: err %v; want ErrSocket", err)
	}
}

// The socket away after a key was minted: the key serves until it ends,
// then nothing does.
func TestTheSocketAwayKeepsAValidKeyUntilItsEnd(t *testing.T) {
	clk, f, a := newTalosStand(t)
	ctx := ctxT(t)
	if err := a.Talos(ctx, version); err != nil {
		t.Fatal(err)
	}
	f.stopSocket()
	clk.add(9 * time.Minute)
	if err := a.Talos(ctx, version); err != nil {
		t.Fatalf("at 9m with the socket away: %v; want the held key to serve", err)
	}
	clk.add(time.Minute)
	ran := false
	err := a.Talos(ctx, func(context.Context, *client.Client) error { ran = true; return nil })
	if !errors.Is(err, ErrSocket) || ran {
		t.Errorf("at 10m: err %v, ran %v; want ErrSocket and no run", err, ran)
	}
}

// A socket that takes calls and never answers: callers with a valid key are
// served at once, one renewal is asked; a caller with no key waits at most
// turnWait for another's attempt, which ends at socketTimeout.
func TestAHungSocketKeepsNoCallerWaiting(t *testing.T) {
	clk, f, a := newTalosStand(t)
	ctx := ctxT(t)
	if err := a.Talos(ctx, version); err != nil {
		t.Fatal(err)
	}
	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) })
	f.set(func() { f.block = hang })
	clk.add(5 * time.Minute)
	start := time.Now()
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if err := a.Talos(ctx, version); err != nil {
				t.Errorf("a caller with a valid key: %v", err)
			}
		})
	}
	wg.Wait()
	if d := time.Since(start); d > time.Second {
		t.Errorf("callers with a valid key waited %v for a hung socket", d)
	}
	eventually(t, "the background mint asked", func() bool { return f.mintCount() == 2 })

	// No valid key: the waits are bounded.
	eventually(t, "the hung background mint ends at socketTimeout", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return !a.talos.renewing
	})
	a.mu.Lock()
	a.turnWait = 500 * time.Millisecond
	a.mu.Unlock()
	clk.add(6 * time.Minute)
	first := make(chan error, 1)
	go func() { first <- a.Talos(ctx, version) }()
	eventually(t, "the first caller's mint asked", func() bool { return f.mintCount() >= 3 })
	start = time.Now()
	err := a.Talos(ctx, version)
	if d := time.Since(start); !errors.Is(err, ErrSocket) || d > 2*time.Second {
		t.Errorf("a waiting caller: err %v after %v; want ErrSocket within turnWait", err, d)
	}
	if err := recv(t, "the first caller", first); !errors.Is(err, ErrSocket) {
		t.Errorf("the first caller: err %v; want ErrSocket at socketTimeout", err)
	}
}

// A renewal that fails: the valid key serves, and nothing is asked again
// for renewFloor.
func TestAFailedRenewalIsNotAskedAgainWithinTheFloor(t *testing.T) {
	clk, f, a := newTalosStand(t)
	ctx := ctxT(t)
	if err := a.Talos(ctx, version); err != nil {
		t.Fatal(err)
	}
	f.set(func() { f.refuse = true })
	clk.add(5 * time.Minute)
	if err := a.Talos(ctx, version); err != nil {
		t.Fatalf("the valid key: %v", err)
	}
	eventually(t, "the refused background mint", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return f.mintCount() == 2 && a.talos.failed && !a.talos.renewing
	})
	for range 20 {
		if err := a.Talos(ctx, version); err != nil {
			t.Fatalf("the valid key: %v", err)
		}
	}
	if n := f.mintCount(); n != 2 {
		t.Errorf("within the floor: %d mints; want 2", n)
	}
	clk.add(renewFloor)
	if err := a.Talos(ctx, version); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a mint after the floor", func() bool { return f.mintCount() == 3 })
}

// A key shorter than asked is taken and renewed at half its own life:
// machined's four-minute key serves twenty calls with one mint. A key with
// less than minLeft left is refused.
func TestAShorterKeyIsPacedByItsOwnLife(t *testing.T) {
	clk, f, a := newTalosStand(t)
	ctx := ctxT(t)
	f.set(func() { f.shorter = 6 * time.Minute })
	for range 20 {
		if err := a.Talos(ctx, version); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.mintCount(); n != 1 {
		t.Errorf("%d mints for twenty calls; want 1", n)
	}
	e := a.heldTalos()
	if got := e.notAfter.Sub(clk.now()); got != 4*time.Minute {
		t.Fatalf("the key has %v left; the fake was to give 4m", got)
	}
	// Five minutes of life from a minute back: half is gone at 1m30s.
	clk.add(time.Minute + 29*time.Second)
	_ = a.Talos(ctx, version)
	if n := f.mintCount(); n != 1 {
		t.Errorf("at 1m29s: %d mints; want 1", n)
	}
	clk.add(time.Second)
	_ = a.Talos(ctx, version)
	eventually(t, "a mint at 1m30s", func() bool { return f.mintCount() == 2 })

	_, g, b := newTalosStand(t)
	g.set(func() { g.shorter = 10*time.Minute - minLeft + time.Second })
	if err := b.Talos(ctx, version); !errors.Is(err, ErrMintInvalid) {
		t.Errorf("a key with less than minLeft left: err %v; want ErrMintInvalid", err)
	}
}

// A refused mint: its class, never machined's text, nothing held.
func TestARefusedMintNamesItsClassOnly(t *testing.T) {
	_, f, a := newTalosStand(t)
	f.set(func() { f.refuse = true })
	err := a.Talos(ctxT(t), version)
	if !errors.Is(err, ErrMintRefused) {
		t.Fatalf("err %v; want ErrMintRefused", err)
	}
	if strings.Contains(err.Error(), machinedSecretText) {
		t.Errorf("the error carries machined's text: %q", err)
	}
	if a.heldTalos() != nil {
		t.Error("a key is held after a refused mint")
	}
}

// A clock set back before the key's NotBefore: the key is not held to be
// valid, a new one is minted at the machine's new time.
func TestAClockSetBackMintsAgain(t *testing.T) {
	clk, f, a := newTalosStand(t)
	ctx := ctxT(t)
	if err := a.Talos(ctx, version); err != nil {
		t.Fatal(err)
	}
	clk.add(-time.Hour)
	if err := a.Talos(ctx, version); err != nil {
		t.Fatalf("after the clock was set back: %v", err)
	}
	if n := f.mintCount(); n != 2 {
		t.Errorf("%d mints; want 2", n)
	}
}

// Eight callers at once while the mint is slow: one mint, all served.
func TestTwoCallersAtOnceShareOneMint(t *testing.T) {
	_, f, a := newTalosStand(t)
	block, entered := make(chan struct{}), make(chan struct{}, 1)
	f.set(func() { f.block, f.entered = block, entered })
	ctx := ctxT(t)
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Go(func() { errs[i] = a.Talos(ctx, version) })
	}
	recv(t, "the mint", entered)
	time.Sleep(50 * time.Millisecond)
	close(block)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("caller %d: %v", i, err)
		}
	}
	if n := f.mintCount(); n != 1 {
		t.Errorf("%d mints; want 1", n)
	}
}

// A context cancelled before the call: nothing is asked of machined; during
// the mint: the call returns, nothing is held, the next call mints anew; a
// caller waiting for another's mint is cancelled at once.
func TestACancelledContextMintsNothingAndHoldsNothing(t *testing.T) {
	clk, f, a := newTalosStand(t)
	done, cancel := context.WithCancel(t.Context())
	cancel()
	if err := a.Talos(done, version); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v; want context.Canceled", err)
	}
	if n := f.mintCount(); n != 0 {
		t.Fatalf("%d mints with a cancelled context; want 0", n)
	}

	block, entered := make(chan struct{}), make(chan struct{}, 1)
	f.set(func() { f.block, f.entered = block, entered })
	ctx, cancel := context.WithCancel(t.Context())
	res := make(chan error, 2)
	go func() { res <- a.Talos(ctx, version) }()
	recv(t, "the mint", entered)
	go func() { res <- a.Talos(ctx, version) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	for range 2 {
		if err := recv(t, "a cancelled call", res); !errors.Is(err, context.Canceled) {
			t.Errorf("err %v; want context.Canceled", err)
		}
	}
	if a.heldTalos() != nil {
		t.Error("a key is held after a cancelled mint")
	}
	close(block)
	if err := a.Talos(ctxT(t), version); err != nil {
		t.Fatalf("the next call: %v", err)
	}

	// The key ended: a caller waits for another's mint, and is cancelled
	// there at once.
	clk.add(11 * time.Minute)
	block2, entered2 := make(chan struct{}), make(chan struct{}, 1)
	f.set(func() { f.block, f.entered = block2, entered2 })
	first := make(chan error, 1)
	go func() { first <- a.Talos(ctxT(t), version) }()
	recv(t, "the second mint", entered2)
	waiting, cancelWaiting := context.WithCancel(t.Context())
	second := make(chan error, 1)
	go func() { second <- a.Talos(waiting, version) }()
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	cancelWaiting()
	if err := recv(t, "the waiting caller", second); !errors.Is(err, context.Canceled) || time.Since(start) > time.Second {
		t.Errorf("the waiting caller: err %v after %v; want context.Canceled at once", err, time.Since(start))
	}
	close(block2)
	if err := recv(t, "the first caller", first); err != nil {
		t.Errorf("the first caller: %v", err)
	}
}

// After Close nothing is served and nothing is asked.
func TestClosedAccessServesNothing(t *testing.T) {
	_, f, a := newTalosStand(t)
	if err := a.Talos(ctxT(t), version); err != nil {
		t.Fatal(err)
	}
	a.Close()
	if err := a.Talos(ctxT(t), version); !errors.Is(err, ErrClosed) {
		t.Errorf("err %v; want ErrClosed", err)
	}
	if err := a.Kubernetes(ctxT(t), listNodes); !errors.Is(err, ErrClosed) {
		t.Errorf("err %v; want ErrClosed", err)
	}
	if n := f.mintCount(); n != 1 {
		t.Errorf("%d mints; want 1", n)
	}
}

// A Close during a mint: the key minted is not stored, the call returns
// ErrClosed, and nothing is served after.
func TestACloseDuringAMintStoresNothing(t *testing.T) {
	_, f, a := newTalosStand(t)
	block, entered := make(chan struct{}), make(chan struct{}, 1)
	f.set(func() { f.block, f.entered = block, entered })
	res := make(chan error, 1)
	go func() { res <- a.Talos(ctxT(t), version) }()
	recv(t, "the mint", entered)
	a.Close()
	close(block)
	if err := recv(t, "the call", res); !errors.Is(err, ErrClosed) {
		t.Errorf("err %v; want ErrClosed", err)
	}
	if a.heldTalos() != nil {
		t.Error("the key minted during Close is held")
	}
	f.mu.Lock()
	served := f.versions
	f.mu.Unlock()
	if served != 0 {
		t.Errorf("apid served %d reads; want 0", served)
	}
}

// What a minted key may be: another role, a role besides os:admin, longer
// than asked with Talos's back-dating (eleven minutes in all) is not taken;
// eleven minutes exactly is.
func TestAMintedKeyNotAsAskedIsRefused(t *testing.T) {
	ctx := ctxT(t)
	for _, c := range []struct {
		name   string
		change func(f *fakeMachined)
		want   error
	}{
		{"an hour-long key", func(f *fakeMachined) { f.longer = time.Hour }, ErrMintInvalid},
		{"a twelve-minute key", func(f *fakeMachined) { f.longer = time.Minute }, ErrMintInvalid},
		{"another role", func(f *fakeMachined) { f.otherRole = "os:operator" }, ErrMintInvalid},
		{"a role besides", func(f *fakeMachined) { f.extraRole = "os:reader" }, ErrMintInvalid},
		{"an eleven-minute key", func(*fakeMachined) {}, nil},
	} {
		_, f, a := newTalosStand(t)
		f.set(func() { c.change(f) })
		err := a.Talos(ctx, version)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: err %v; want %v", c.name, err, c.want)
		}
		if c.want != nil && a.heldTalos() != nil {
			t.Errorf("%s: a key is held", c.name)
		}
		f.mu.Lock()
		handed := pemBodies(f.keysHandedOut)
		f.mu.Unlock()
		if len(handed) == 0 {
			t.Fatalf("%s: machined handed out no key: the check is not looking", c.name)
		}
		for _, k := range handed {
			if err != nil && strings.Contains(err.Error(), k) {
				t.Errorf("%s: the error carries the key machined handed out", c.name)
			}
		}
	}
}

// A panic of fn releases its hold on the key all the same, so a later
// renewal or Close can close the connection.
func TestAPanicOfFnReleasesTheKey(t *testing.T) {
	_, _, a := newTalosStand(t)
	func() {
		defer func() { _ = recover() }()
		_ = a.Talos(ctxT(t), func(context.Context, *client.Client) error { panic("fn") })
	}()
	a.mu.Lock()
	refs := a.talos.cur.refs
	a.mu.Unlock()
	if refs != 0 {
		t.Errorf("after a panic of fn the key is held %d times; want 0", refs)
	}
}

// apid presenting a certificate of another CA is refused by the client
// even when apid would take the key: it serves nothing, the refusal is
// reported after one more mint.
func TestAnApidOfAnotherCAIsRefusedByTheClient(t *testing.T) {
	_, f, a := newTalosStand(t)
	ctx := ctxT(t)
	if err := a.Talos(ctx, version); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	certsBefore := f.apidClientCerts
	f.mu.Unlock()
	if certsBefore == 0 {
		t.Fatal("apid saw no client certificate on the first call: the count is not looking")
	}
	f.presentForeign()
	settle()
	if err := a.Talos(ctx, version); !errors.Is(err, ErrTalosRefused) {
		t.Errorf("err %v; want ErrTalosRefused", err)
	}
	// Under TLS 1.3 the client verifies apid's certificate before it sends
	// its own: the key never reached the apid it refused.
	f.mu.Lock()
	certsAfter := f.apidClientCerts
	f.mu.Unlock()
	if certsAfter != certsBefore {
		t.Errorf("apid of another CA was sent the agent's certificate %d times; want 0", certsAfter-certsBefore)
	}
	f.mu.Lock()
	served := f.versions
	f.mu.Unlock()
	if served != 1 {
		t.Errorf("apid served %d reads; want only the first, before its certificate changed", served)
	}
	if n := f.mintCount(); n != 2 {
		t.Errorf("%d mints; want 2", n)
	}
}

// A certificate of the Talos CA itself is apid's only when it names the
// host dialled and is for server authentication: one for another host, or
// one for client authentication only (any key machined mints is one), is
// refused by the client as apid's, though apid would take the key.
func TestApidMustBeTheDialledServer(t *testing.T) {
	for _, tc := range []struct {
		name string
		tmpl *x509.Certificate
	}{
		{"another host", &x509.Certificate{
			Subject: pkix.Name{CommonName: "server"}, KeyUsage: x509.KeyUsageDigitalSignature,
			ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, DNSNames: []string{"apid.elsewhere"},
		}},
		{"client authentication only", &x509.Certificate{
			Subject: pkix.Name{CommonName: "server"}, KeyUsage: x509.KeyUsageDigitalSignature,
			ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, f, a := newTalosStand(t)
			ctx := ctxT(t)
			if err := a.Talos(ctx, version); err != nil {
				t.Fatal(err)
			}
			tc.tmpl.NotBefore, tc.tmpl.NotAfter = time.Now().Add(-48*time.Hour), time.Now().Add(48*time.Hour)
			f.mu.Lock()
			ca := f.talosCA
			f.mu.Unlock()
			pair, _, _ := ca.leaf(t, tc.tmpl)
			f.present(pair)
			settle()
			if err := a.Talos(ctx, version); !errors.Is(err, ErrTalosRefused) {
				t.Errorf("err %v; want ErrTalosRefused", err)
			}
			f.mu.Lock()
			served := f.versions
			f.mu.Unlock()
			if served != 1 {
				t.Errorf("apid served %d reads; want only the first", served)
			}
		})
	}
}

// Close waits for a renewal running in the background: when Close returns
// none runs, and nothing it obtained is held.
func TestCloseWaitsForTheBackgroundRenewal(t *testing.T) {
	clk, f, a := newTalosStand(t)
	ctx := ctxT(t)
	if err := a.Talos(ctx, version); err != nil {
		t.Fatal(err)
	}
	block := make(chan struct{})
	defer close(block)
	f.set(func() { f.block = block })
	clk.add(5 * time.Minute)
	if err := a.Talos(ctx, version); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the renewal asked", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.talos.renewing
	})
	// Close is called while fn holds the key, so that it has no connection
	// to close and returns as soon as its wait ends.
	var renewing bool
	var held *entry
	if err := a.Talos(ctx, func(context.Context, *client.Client) error {
		a.Close()
		a.mu.Lock()
		renewing, held = a.talos.renewing, a.talos.cur
		a.mu.Unlock()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if renewing || held != nil {
		t.Errorf("after Close: renewing %v, a key held %v; want neither", renewing, held != nil)
	}
}

// The TLS settings the Talos client is given never switch verification
// off: the CA machined gave, the name dialled, no custom verification.
func TestTheTalosClientVerifiesApid(t *testing.T) {
	_, f, a := newTalosStand(t)
	if err := a.Talos(ctxT(t), version); err != nil {
		t.Fatal(err)
	}
	cfg := a.heldTalos().tlsConfig
	if cfg.InsecureSkipVerify || cfg.RootCAs == nil || cfg.VerifyPeerCertificate != nil || cfg.VerifyConnection != nil {
		t.Errorf("verification switched off or replaced: InsecureSkipVerify %v, roots %v, custom %v %v",
			cfg.InsecureSkipVerify, cfg.RootCAs != nil, cfg.VerifyPeerCertificate != nil, cfg.VerifyConnection != nil)
	}
	host, _, _ := net.SplitHostPort(f.apidAddr)
	if cfg.ServerName != host {
		t.Errorf("server name %q; want the host dialled, %q", cfg.ServerName, host)
	}
	if len(cfg.Certificates) != 0 || cfg.GetClientCertificate == nil || cfg.MinVersion != tls.VersionTLS13 {
		t.Errorf("certificates %d, through a function %v, minimum version %x; want 0, true, TLS 1.3",
			len(cfg.Certificates), cfg.GetClientCertificate != nil, cfg.MinVersion)
	}
}

// unavailable is an error of fn as gRPC gives one for a connection that
// failed, whatever its cause.
func unavailable(context.Context, *client.Client) error {
	return status.Error(codes.Unavailable, "connection error")
}

// endpoint is a TCP endpoint that misbehaves as asked and counts the
// connections it accepted.
type endpoint struct {
	addr     string
	accepted atomic.Int64
}

func newEndpoint(t *testing.T, kind string) *endpoint {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	e := &endpoint{addr: l.Addr().String()}
	if kind == "nobody listens" {
		_ = l.Close()
		return e
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			e.accepted.Add(1)
			switch kind {
			case "a reset":
				if tc, ok := c.(*net.TCPConn); ok {
					_ = tc.SetLinger(0)
				}
				_ = c.Close()
			default: // silent: holds the connection, answers nothing
				t.Cleanup(func() { _ = c.Close() })
			}
		}
	}()
	return e
}

// A handshake that fails for another reason than a refused certificate
// (nobody listens, a reset, no answer within the bound) is not a refusal:
// fn's error is returned as it is, fn ran once, nothing is minted. One that
// succeeds is not a refusal either.
func TestAnUnavailableIsARefusalOnlyByTheHandshakesType(t *testing.T) {
	for _, kind := range []string{"nobody listens", "a reset", "silent", "apid answers"} {
		t.Run(kind, func(t *testing.T) {
			_, f, a := newTalosStand(t)
			ctx := ctxT(t)
			if err := a.Talos(ctx, version); err != nil {
				t.Fatal(err)
			}
			if kind != "apid answers" {
				ep := newEndpoint(t, kind)
				a.mu.Lock()
				a.talos.cur.apidAddr = ep.addr
				a.mu.Unlock()
			}
			runs := 0
			res := make(chan error, 1)
			go func() {
				res <- a.Talos(ctx, func(ctx context.Context, c *client.Client) error { runs++; return unavailable(ctx, c) })
			}()
			var err error
			select {
			case err = <-res:
			case <-time.After(5 * time.Second):
				t.Fatal("the call did not return within 5 s: the handshake is not bounded")
			}
			if errors.Is(err, ErrTalosRefused) || status.Code(err) != codes.Unavailable || runs != 1 {
				t.Errorf("err %v, %d runs; want fn's Unavailable after 1", err, runs)
			}
			if n := f.mintCount(); n != 1 {
				t.Errorf("%d mints; want 1", n)
			}
		})
	}
}

// The handshake is made at most once in renewFloor for a key, never after
// Close, and Close waits for one that runs.
func TestTheHandshakeIsPacedAndEndsWithClose(t *testing.T) {
	t.Run("paced", func(t *testing.T) {
		clk, _, a := newTalosStand(t)
		ctx := ctxT(t)
		if err := a.Talos(ctx, version); err != nil {
			t.Fatal(err)
		}
		ep := newEndpoint(t, "a reset")
		a.mu.Lock()
		a.talos.cur.apidAddr = ep.addr
		a.mu.Unlock()
		for range 5 {
			_ = a.Talos(ctx, unavailable)
		}
		if n := ep.accepted.Load(); n != 1 {
			t.Errorf("within the floor: %d handshakes; want 1", n)
		}
		clk.add(renewFloor)
		_ = a.Talos(ctx, unavailable)
		eventually(t, "a second handshake after the floor", func() bool { return ep.accepted.Load() == 2 })
	})
	t.Run("none after Close", func(t *testing.T) {
		_, _, a := newTalosStand(t)
		ctx := ctxT(t)
		if err := a.Talos(ctx, version); err != nil {
			t.Fatal(err)
		}
		ep := newEndpoint(t, "a reset")
		a.mu.Lock()
		a.talos.cur.apidAddr = ep.addr
		a.mu.Unlock()
		_ = a.Talos(ctx, func(ctx context.Context, c *client.Client) error {
			a.Close()
			return unavailable(ctx, c)
		})
		time.Sleep(100 * time.Millisecond)
		if n := ep.accepted.Load(); n != 0 {
			t.Errorf("after Close: %d handshakes; want 0", n)
		}
	})
	t.Run("Close waits", func(t *testing.T) {
		_, _, a := newTalosStand(t)
		ctx := ctxT(t)
		if err := a.Talos(ctx, version); err != nil {
			t.Fatal(err)
		}
		a.probeWait = probeWait // the package's own 5 s bound
		ep := newEndpoint(t, "silent")
		a.mu.Lock()
		a.talos.cur.apidAddr = ep.addr
		a.mu.Unlock()
		res := make(chan error, 1)
		go func() { res <- a.Talos(ctx, unavailable) }()
		eventually(t, "the handshake started", func() bool { return ep.accepted.Load() == 1 })
		// Close cuts the handshake short: it returns well within the
		// handshake's own bound, with room for the race detector.
		began := time.Now()
		a.Close()
		if took := time.Since(began); took > 2*time.Second {
			t.Errorf("Close took %v; want under 2 s, not the handshake's bound of %v", took, probeWait)
		}
		a.mu.Lock()
		probing := a.probing
		a.mu.Unlock()
		if probing != 0 {
			t.Errorf("after Close: %d handshakes still run; want 0", probing)
		}
		if err := recv(t, "the call", res); status.Code(err) != codes.Unavailable {
			t.Errorf("err %v; want fn's Unavailable", err)
		}
	})
}

// apid's endpoint as the Talos client dials it: the address of production
// names no port and gets apid's, 50000; one with a port stays as it is.
func TestTheApidEndpointGetsApidsPort(t *testing.T) {
	for in, want := range map[string]string{
		"127.0.0.1":       "127.0.0.1:50000",
		"127.0.0.1:12345": "127.0.0.1:12345",
		"[::1]:7":         "[::1]:7",
	} {
		if got := withApidPort(in); got != want {
			t.Errorf("withApidPort(%q) = %q; want %q", in, got, want)
		}
	}
}

// An error of fn other than Unavailable makes no handshake: it is fn's own,
// returned as it is.
func TestAnErrorOtherThanUnavailableMakesNoHandshake(t *testing.T) {
	_, f, a := newTalosStand(t)
	ctx := ctxT(t)
	if err := a.Talos(ctx, version); err != nil {
		t.Fatal(err)
	}
	ep := newEndpoint(t, "a reset")
	a.mu.Lock()
	a.talos.cur.apidAddr = ep.addr
	a.mu.Unlock()
	for _, fnErr := range []error{
		status.Error(codes.PermissionDenied, "denied"),
		status.Error(codes.DeadlineExceeded, "late"),
		errors.New("fn's own"),
	} {
		if err := a.Talos(ctx, func(context.Context, *client.Client) error { return fnErr }); !errors.Is(err, fnErr) {
			t.Errorf("err %v; want fn's %v", err, fnErr)
		}
	}
	time.Sleep(100 * time.Millisecond)
	if n := ep.accepted.Load(); n != 0 {
		t.Errorf("%d handshakes; want none", n)
	}
	if n := f.mintCount(); n != 1 {
		t.Errorf("%d mints; want 1", n)
	}
}

// After a handshake that passed, the probe's connection is closed: apid
// sees it end.
func TestTheProbesConnectionIsClosedAfterAHandshakeThatPassed(t *testing.T) {
	_, f, a := newTalosStand(t)
	ctx := ctxT(t)
	if err := a.Talos(ctx, version); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	crt, clientCA := f.apidCert, f.apidCA
	f.mu.Unlock()
	l, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{crt}, ClientAuth: tls.RequireAndVerifyClientCert,
		ClientCAs: clientCA.pool(), MinVersion: tls.VersionTLS13, Time: f.clk.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	var handshook, ended atomic.Bool
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		tc := c.(*tls.Conn)
		if tc.HandshakeContext(ctx) != nil {
			return
		}
		handshook.Store(true)
		_, _ = tc.Read(make([]byte, 1)) // returns when the client's side ends
		ended.Store(true)
	}()
	a.mu.Lock()
	a.talos.cur.apidAddr = l.Addr().String()
	a.mu.Unlock()
	if err := a.Talos(ctx, unavailable); errors.Is(err, ErrTalosRefused) {
		t.Fatalf("err %v; a handshake that passed is no refusal", err)
	}
	eventually(t, "the handshake passed", handshook.Load)
	eventually(t, "the probe's connection closed", ended.Load)
}
