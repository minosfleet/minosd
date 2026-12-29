package talosaccess

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/client"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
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

// The requirement: the one role os:admin and a life of ten minutes, on
// every call of the socket the role os:admin.
func TestTheKeyIsAskedForTheOneRoleAndTheLifeOfTenMinutes(t *testing.T) {
	clk := newClock()
	f := startMachined(t, clk, generated(t, machine.TypeControlPlane), "cp-1")
	a := f.access()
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

// Half of ten minutes: no new key before five minutes, a new key and a new
// connection at five.
func TestTheKeyIsRenewedAtHalfItsLifeOnANewConnection(t *testing.T) {
	clk := newClock()
	f := startMachined(t, clk, generated(t, machine.TypeControlPlane), "cp-1")
	a := f.access()
	ctx := ctxT(t)
	if err := a.Talos(ctx, version); err != nil {
		t.Fatal(err)
	}
	clk.add(5*time.Minute - time.Second)
	if err := a.Talos(ctx, version); err != nil {
		t.Fatal(err)
	}
	if n, h := f.mintCount(), f.handshakes(); n != 1 || h != 1 {
		t.Fatalf("at 4m59s: %d mints, %d handshakes; want 1 and 1", n, h)
	}
	clk.add(time.Second)
	if err := a.Talos(ctx, version); err != nil {
		t.Fatal(err)
	}
	if n, h := f.mintCount(), f.handshakes(); n != 2 || h != 2 {
		t.Errorf("at 5m: %d mints, %d handshakes; want 2 and 2", n, h)
	}
}

// A rotated Talos CA retires every key: the call meets a TLS refusal, one
// key is minted, the call runs once more on a new connection and passes.
func TestATalosCAChangedInTheMiddleMintsOnceAndRetriesOnce(t *testing.T) {
	clk := newClock()
	f := startMachined(t, clk, generated(t, machine.TypeControlPlane), "cp-1")
	a := f.access()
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

// A key that is refused again after a fresh mint is reported, after one
// mint and two runs, not tried a third time.
func TestARefusalAfterAFreshKeyIsReported(t *testing.T) {
	clk := newClock()
	f := startMachined(t, clk, generated(t, machine.TypeControlPlane), "cp-1")
	a := f.access()
	ctx := ctxT(t)
	if err := a.Talos(ctx, version); err != nil {
		t.Fatal(err)
	}
	f.partCAs()
	settle()
	runs := 0
	err := a.Talos(ctx, func(ctx context.Context, c *client.Client) error { runs++; return version(ctx, c) })
	if !errors.Is(err, ErrTalosRefused) {
		t.Fatalf("err %v; want ErrTalosRefused", err)
	}
	if n := f.mintCount(); runs != 2 || n != 2 {
		t.Errorf("%d runs, %d mints; want 2 and 2", runs, n)
	}
}

// The socket away: no key, the class of the failure, fn never runs.
func TestTheSocketAwayGivesNoKey(t *testing.T) {
	clk := newClock()
	f := startMachined(t, clk, generated(t, machine.TypeControlPlane), "cp-1")
	f.stopSocket()
	a := f.access()
	ran := false
	err := a.Talos(ctxT(t), func(context.Context, *client.Client) error { ran = true; return nil })
	if !errors.Is(err, ErrSocket) {
		t.Fatalf("err %v; want ErrSocket", err)
	}
	if ran {
		t.Error("fn ran without a key")
	}
	if a.talos != nil {
		t.Error("a key is held after the socket was away")
	}
	if err := a.Kubernetes(ctxT(t), listNodes); !errors.Is(err, ErrSocket) {
		t.Errorf("Kubernetes: err %v; want ErrSocket", err)
	}
}

// The socket away after a key was minted: the key serves until it ends,
// then nothing does.
func TestTheSocketAwayKeepsAValidKeyUntilItsEnd(t *testing.T) {
	clk := newClock()
	f := startMachined(t, clk, generated(t, machine.TypeControlPlane), "cp-1")
	a := f.access()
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

// A refused mint: its class, never machined's text, nothing held.
func TestARefusedMintNamesItsClassOnly(t *testing.T) {
	clk := newClock()
	f := startMachined(t, clk, generated(t, machine.TypeControlPlane), "cp-1")
	f.set(func() { f.refuse = true })
	a := f.access()
	err := a.Talos(ctxT(t), version)
	if !errors.Is(err, ErrMintRefused) {
		t.Fatalf("err %v; want ErrMintRefused", err)
	}
	if strings.Contains(err.Error(), machinedSecretText) {
		t.Errorf("the error carries machined's text: %q", err)
	}
	if a.talos != nil {
		t.Error("a key is held after a refused mint")
	}
}

// A clock set back before the key's NotBefore: the key is not held to be
// valid, a new one is minted at the machine's new time.
func TestAClockSetBackMintsAgain(t *testing.T) {
	clk := newClock()
	f := startMachined(t, clk, generated(t, machine.TypeControlPlane), "cp-1")
	a := f.access()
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
	clk := newClock()
	f := startMachined(t, clk, generated(t, machine.TypeControlPlane), "cp-1")
	block, entered := make(chan struct{}), make(chan struct{}, 1)
	f.set(func() { f.block, f.entered = block, entered })
	a := f.access()
	ctx := ctxT(t)
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Go(func() { errs[i] = a.Talos(ctx, version) })
	}
	<-entered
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
// the mint: the call returns, nothing is held, the next call mints anew.
func TestACancelledContextMintsNothingAndHoldsNothing(t *testing.T) {
	clk := newClock()
	f := startMachined(t, clk, generated(t, machine.TypeControlPlane), "cp-1")
	a := f.access()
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
	<-entered
	// A second caller waits for its turn and is cancelled there.
	go func() { res <- a.Talos(ctx, version) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	for range 2 {
		select {
		case err := <-res:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("err %v; want context.Canceled", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("a cancelled call did not return")
		}
	}
	if a.talos != nil {
		t.Error("a key is held after a cancelled mint")
	}
	close(block)
	if err := a.Talos(ctxT(t), version); err != nil {
		t.Fatalf("the next call: %v", err)
	}

	// A caller that waits for its turn while another's mint is slow is
	// cancelled there, at once, without waiting for that mint.
	clk.add(5 * time.Minute)
	block2, entered2 := make(chan struct{}), make(chan struct{}, 1)
	f.set(func() { f.block, f.entered = block2, entered2 })
	first := make(chan error, 1)
	go func() { first <- a.Talos(ctxT(t), version) }()
	<-entered2
	waiting, cancelWaiting := context.WithCancel(t.Context())
	second := make(chan error, 1)
	go func() { second <- a.Talos(waiting, version) }()
	time.Sleep(50 * time.Millisecond)
	cancelWaiting()
	select {
	case err := <-second:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("the waiting caller: err %v; want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("a cancelled waiting caller waited for another's mint")
	}
	close(block2)
	if err := <-first; err != nil {
		t.Errorf("the first caller: %v", err)
	}
}

// After Close nothing is served and nothing is asked.
func TestClosedAccessServesNothing(t *testing.T) {
	clk := newClock()
	f := startMachined(t, clk, generated(t, machine.TypeControlPlane), "cp-1")
	a := f.access()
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

// What a minted key may be: a key of another role, or longer than asked, is
// not taken.
func TestAMintedKeyNotAsAskedIsRefused(t *testing.T) {
	clk := newClock()
	f := startMachined(t, clk, generated(t, machine.TypeControlPlane), "cp-1")
	a := f.access()
	// machined hands out a key an hour long.
	f.set(func() { f.longer = time.Hour })
	err := a.Talos(ctxT(t), version)
	if !errors.Is(err, ErrMintInvalid) {
		t.Errorf("an hour-long key: err %v; want ErrMintInvalid", err)
	}
	f.mu.Lock()
	handed := pemBodies(f.keysHandedOut)
	f.mu.Unlock()
	if len(handed) == 0 {
		t.Fatal("machined handed out no key: the check is not looking")
	}
	for _, c := range handed {
		if err != nil && strings.Contains(err.Error(), c) {
			t.Error("the error carries the key machined handed out")
		}
	}
	f.set(func() { f.longer, f.otherRole = 0, "os:operator" })
	if err := a.Talos(ctxT(t), version); !errors.Is(err, ErrMintInvalid) {
		t.Errorf("a key of another role: err %v; want ErrMintInvalid", err)
	}
	if a.talos != nil {
		t.Error("a key is held")
	}
}
