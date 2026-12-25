package kube

import (
	"cmp"
	"context"
	"errors"
	"math"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The times of the Lease. A holder that could not renew for RenewDeadline
// stops working; another pod takes the Lease only after it saw it unchanged
// for LeaseDuration, which is longer: the two do not work at once, as far
// as their clocks run at one rate. What they would do at once is still
// fenced by the hub: one session, one stream.
//
// They are long for a cluster with one control plane, whose API server is
// away for a minute or two when its static pod is changed, by an upgrade or
// an apply this agent runs: a holder that gave up meanwhile would stop that
// run, and another pod, which did not make the change, would wait until
// Talos takes it back. A holder outlasts an API server that is away for
// RenewDeadline less two tries; while it runs such a request (Changing) it
// writes ChangingDuration, and outlasts one for as much longer. The price
// is a pod that died: the other one takes its place 90 s after the death,
// and four minutes after it in a request, when it may have to wait longer
// than that for Talos to take a change back. The hub would answer it
// sooner, by the time since it last heard from the dead pod: it holds that
// session for 90 s from then (link.DefaultSessionTimeout).
const (
	LeaseDuration = 90 * time.Second
	RenewDeadline = 75 * time.Second
	RetryPeriod   = 4 * time.Second
	// ChangingDuration is the Lease's duration while its holder runs a
	// request that changes machines; the holder then gives up as long
	// before it as RenewDeadline is before LeaseDuration.
	ChangingDuration = 4 * time.Minute
	// YieldPause is how long a process that handed its work over leaves
	// the Lease alone: time for another pod's tries, and no longer. That
	// pod may hand the work back once the machine of this one is changed.
	YieldPause = 30 * time.Second
	// RejoinEvery is how often a retired process asks whether it may
	// serve again.
	RejoinEvery = 30 * time.Second
	// MaxForeignDuration is the longest this process waits for a Lease
	// that another holder wrote and does not renew, whatever duration that
	// holder named: a Lease that names a year would otherwise keep the
	// agent out for a year after its holder is gone.
	MaxForeignDuration = 5 * time.Minute
)

// Waiting is why this process does not hold the Lease, at one try.
type Waiting struct {
	// Missing: the Lease is not in the cluster.
	Missing bool
	// Failed is the class of the failure when the API server could not be
	// asked or did not take the update; empty otherwise.
	Failed string
	// Holder is who holds the Lease, as far as that was seen.
	Holder string
}

// Holder runs work while this process holds the agent's Lease.
//
// The record in the Lease and the rules are those of the leader election of
// client-go, so that anything that reads such a Lease reads this one: the
// holder writes its name, the duration in whole seconds and the time of
// each renewal; a Lease is free when it names no holder, or when the one
// who looks has seen it unchanged for its duration by its own clock. No
// time written by another machine is compared with this machine's clock.
//
// It differs from client-go's election in what it can ask the API server:
// to read the Lease and to update it, and nothing else. It never creates
// the Lease (the agent's account may not) and records no Event of its own.
type Holder struct {
	Client Leases
	// Name is the Lease's name.
	Name string
	// Identity tells this process from another pod of the agent: it must
	// not be the same for two processes.
	Identity string
	// OnWaiting, when set, is told at every try while this process does
	// not hold the Lease, and why.
	OnWaiting func(Waiting)
	// OnLost, when set, is told when a Lease this process held is lost,
	// and why, before the work is told to end.
	OnLost func(Waiting)
	// Retired, when set and true after work has returned on its own (its
	// context not ended), says that this process gives the Lease up: it
	// is released, and Run takes it no more until Rejoin says otherwise.
	// The pod no longer runs what its Deployment says (its mode was
	// switched, or it took an agent update), so a pod of the current
	// template serves. Work that returns on its own while Retired is false
	// or unset ends its term as a lost Lease does, and the Lease is taken
	// again.
	Retired func() bool
	// Rejoin, when set, is asked every RejoinEvery while this process is
	// retired; true makes Run try for the Lease again. The owner may switch
	// the mode off and back on, or undo an agent update, before the rollout
	// replaced this pod: the template may then be this pod's own again, and
	// nothing would replace it. Unset, a retired process waits for ctx to end.
	Rejoin func(ctx context.Context) bool
	// Yielded, when set and true after work has returned on its own, says
	// that this process handed its work over to another pod: the Lease is
	// released, and Run waits a YieldPause before it tries to take it
	// again, so that a pod that tries every RetryPeriod takes it first.
	Yielded func() bool
	// Changing, when set and true, says that work runs a request that
	// changes machines, so that the API server may be away for long by the
	// agent's own doing: each renewal then writes ChangingDuration.
	Changing func() bool

	// The times of the Lease; zero for the constants of this package.
	// Tests shorten them.
	LeaseDuration, RenewDeadline, RetryPeriod, ChangingDuration time.Duration
	// YieldPause is zero for the constant of this package. Tests shorten it.
	YieldPause time.Duration
	// RejoinEvery is how often a retired process asks Rejoin; zero for
	// the constant of this package. Tests shorten it.
	RejoinEvery time.Duration

	// What was last seen of the Lease, and when it was first seen so, by
	// this process's clock.
	seen   coordinationv1.LeaseSpec
	seenAt time.Time
}

// holderOf returns the holder a Lease names; empty for none.
func holderOf(spec *coordinationv1.LeaseSpec) string {
	if spec.HolderIdentity == nil {
		return ""
	}
	return *spec.HolderIdentity
}

// same reports whether two records of a Lease are one: nobody wrote the
// Lease between them.
func same(a, b *coordinationv1.LeaseSpec) bool {
	eqTime := func(x, y *metav1.MicroTime) bool {
		return (x == nil) == (y == nil) && (x == nil || x.Time.Equal(y.Time))
	}
	eqInt := func(x, y *int32) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }
	return holderOf(a) == holderOf(b) && eqTime(a.RenewTime, b.RenewTime) && eqTime(a.AcquireTime, b.AcquireTime) &&
		eqInt(a.LeaseDurationSeconds, b.LeaseDurationSeconds) && eqInt(a.LeaseTransitions, b.LeaseTransitions)
}

// The outcomes of one try.
type outcome int

const (
	held    outcome = iota // this process holds the Lease, written just now
	failed                 // the API server could not be asked, or did not take the update
	others                 // another holder is named, and its time has not run out
	missing                // the Lease is not in the cluster
)

// try reads the Lease and takes or renews it when it is this process's or
// free. duration is what a holder writes as the Lease's duration.
func (h *Holder) try(ctx context.Context, duration time.Duration) (outcome, string) {
	lease, err := h.Client.Get(ctx, h.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return missing, ""
	}
	if err != nil {
		return failed, "the Lease cannot be read: " + reason(err)
	}
	if lease == nil {
		return failed, "the Lease cannot be read: no object in the answer"
	}
	now := time.Now()
	if h.seenAt.IsZero() || !same(&h.seen, &lease.Spec) {
		h.seen, h.seenAt = *lease.Spec.DeepCopy(), now
	}
	holder := holderOf(&lease.Spec)
	if holder != "" && holder != h.Identity {
		// Held by another: free only when it was seen unchanged for the
		// duration it names, by this clock. A holder that names none is
		// given this process's own.
		theirs := duration
		if s := lease.Spec.LeaseDurationSeconds; s != nil && *s > 0 {
			theirs = min(time.Duration(*s)*time.Second, MaxForeignDuration)
		}
		if now.Sub(h.seenAt) < theirs {
			return others, ""
		}
	}
	// The update names the version that was read: a Lease that changed
	// meanwhile is not written over. Only the record is written; the
	// labels attach gave the Lease stay.
	upd := lease.DeepCopy()
	stamp := metav1.NewMicroTime(now)
	seconds := int32(duration / time.Second)
	upd.Spec.HolderIdentity, upd.Spec.LeaseDurationSeconds, upd.Spec.RenewTime = &h.Identity, &seconds, &stamp
	if holder != h.Identity {
		// The count does not wrap, whatever was written there.
		transitions := int32(1)
		if t := lease.Spec.LeaseTransitions; t != nil {
			transitions = *t
			if transitions < math.MaxInt32 {
				transitions++
			}
		}
		upd.Spec.AcquireTime, upd.Spec.LeaseTransitions = &stamp, &transitions
	}
	if _, err := h.Client.Update(ctx, upd, metav1.UpdateOptions{}); err != nil {
		return failed, "the Lease cannot be written: " + reason(err)
	}
	h.seen, h.seenAt = *upd.Spec.DeepCopy(), now
	return held, ""
}

// waiting puts the outcome of a try into words for the callbacks.
func (h *Holder) waiting(got outcome, why string) Waiting {
	w := Waiting{Missing: got == missing, Failed: why}
	if got == others {
		w.Holder = holderOf(&h.seen)
	}
	return w
}

// release gives the Lease up when this process holds it, so that the next
// pod does not wait for it to run out. It is called after the work the
// Lease guards has ended.
func (h *Holder) release(ctx context.Context) {
	for range 3 {
		lease, err := h.Client.Get(ctx, h.Name, metav1.GetOptions{})
		if err != nil || lease == nil || holderOf(&lease.Spec) != h.Identity {
			return
		}
		upd := lease.DeepCopy()
		nobody, second, stamp := "", int32(1), metav1.NewMicroTime(time.Now())
		upd.Spec.HolderIdentity, upd.Spec.LeaseDurationSeconds, upd.Spec.RenewTime, upd.Spec.AcquireTime = &nobody, &second, &stamp, &stamp
		if _, err := h.Client.Update(ctx, upd, metav1.UpdateOptions{}); err == nil || !apierrors.IsConflict(err) {
			return
		}
	}
}

func (h *Holder) tell(lost Waiting) {
	if h.OnLost != nil {
		h.OnLost(lost)
	}
}

// rejoin waits while this process is retired: it asks Rejoin every
// RejoinEvery and reports true when it may try for the Lease again, false
// when ctx ended.
func (h *Holder) rejoin(ctx context.Context) bool {
	every := h.RejoinEvery
	if every <= 0 {
		every = RejoinEvery
	}
	for pause(ctx, every) {
		if h.Rejoin != nil && h.Rejoin(ctx) {
			return true
		}
	}
	return false
}

// pause waits for d or until ctx ends, and reports whether ctx still runs.
func pause(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// Run takes the Lease, calls work, and when the Lease is lost, or work
// returns on its own, ends work's context, waits for work to return, gives
// the Lease up and starts again; a retired process (Retired) starts again
// only when Rejoin says it may. It returns when ctx ends, after work has
// returned and the Lease was given up. An error means that the holder
// cannot be started at all.
func (h *Holder) Run(ctx context.Context, work func(ctx context.Context)) error {
	if h.Client == nil || h.Name == "" || h.Identity == "" || work == nil {
		return errors.New("kube: the Lease holder needs a client, the Lease's name, an identity and work to do")
	}
	duration, deadline, retry, changing := h.LeaseDuration, h.RenewDeadline, h.RetryPeriod, h.ChangingDuration
	if duration == 0 {
		duration, deadline, retry, changing = LeaseDuration, RenewDeadline, RetryPeriod, ChangingDuration
	}
	changing = cmp.Or(changing, duration)
	// The Lease carries its duration in whole seconds, and another pod
	// reads it from there: a duration that is not at least a second, in
	// whole seconds, would be read as shorter than it is held.
	if duration < time.Second || duration%time.Second != 0 || deadline <= 0 || deadline >= duration || retry <= 0 || retry >= deadline {
		return errors.New("kube: the Lease's duration must be whole seconds, longer than the time its holder gives up after, which is longer than the time between two tries")
	}
	if changing < duration || changing%time.Second != 0 || changing > MaxForeignDuration {
		return errors.New("kube: the Lease's duration during a change must be whole seconds, no shorter than its own and no longer than another pod waits for")
	}
	// attempt makes one try that ends within the given time. The time
	// before the try is the one that counts as the renewal: the update
	// reached the API server after it, so another pod waits a full
	// duration from a moment that is not earlier.
	// until is when a holder gives up that wrote its duration in this try.
	attempt := func(within time.Duration) (got outcome, why string, until time.Time) {
		write := duration
		if h.Changing != nil && h.Changing() {
			write = changing
		}
		until = time.Now().Add(write - (duration - deadline))
		tryCtx, cancel := context.WithTimeout(ctx, min(within, Timeout))
		defer cancel()
		got, why = h.try(tryCtx, write)
		return got, why, until
	}
	for ctx.Err() == nil {
		// Wait for the Lease.
		got, why, until := attempt(deadline)
		for got != held {
			if ctx.Err() != nil {
				return nil
			}
			if h.OnWaiting != nil {
				h.OnWaiting(h.waiting(got, why))
			}
			if !pause(ctx, retry) {
				return nil
			}
			got, why, until = attempt(deadline)
		}
		// Work while it is held: until another holder is named, the Lease
		// is gone, or it could not be renewed until the deadline, counted
		// from the try of the last renewal. Neither a try nor a pause runs
		// past the deadline, and the deadline is looked at after each of
		// them, so the work is told to end by then.
		leading, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			work(leading)
		}()
		lost := Waiting{}
		ownEnd := false
		for {
			select {
			case <-done:
				// Work ended on its own: the term ends here.
				ownEnd = true
			default:
			}
			if ownEnd {
				break
			}
			left := time.Until(until)
			if left <= 0 {
				if lost.Failed == "" {
					lost.Failed = "the Lease could not be renewed in time"
				}
				h.tell(lost)
				break
			}
			if !pauseOrDone(ctx, done, min(retry, left)) {
				if ctx.Err() != nil {
					break
				}
				continue // work ended: seen at the top
			}
			if left = time.Until(until); left <= 0 {
				continue
			}
			got, why, then := attempt(left)
			if got == held {
				until, lost = then, Waiting{}
				continue
			}
			// A try that failed may have been written all the same, and its
			// duration may be the shorter one: another pod counts that.
			if then.Before(until) {
				until = then
			}
			lost = h.waiting(got, why)
			if got == others || got == missing {
				h.tell(lost)
				break
			}
		}
		stop()
		<-done
		// Work has ended: only now is the Lease given up.
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deadline)
		h.release(releaseCtx)
		cancel()
		if ownEnd && ctx.Err() == nil && h.Retired != nil && h.Retired() {
			if !h.rejoin(ctx) {
				return nil
			}
			continue
		}
		if ownEnd && ctx.Err() == nil && h.Yielded != nil && h.Yielded() && !pause(ctx, cmp.Or(h.YieldPause, YieldPause)) {
			return nil
		}
	}
	return nil
}

// pauseOrDone waits for d, until ctx ends or until done is closed, and
// reports whether it waited the whole d.
func pauseOrDone(ctx context.Context, done <-chan struct{}, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-done:
		return false
	case <-t.C:
		return true
	}
}
