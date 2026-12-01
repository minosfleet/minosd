// Package events is the hub's log of recent resource events: what the event
// stream of the API sends. It lives in the memory of one process. An event
// names an object and never holds a field of it.
package events

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/minosfleet/minosd/internal/api/server"
)

// Event is one event, with its data already encoded.
type Event struct {
	Seq       uint64
	Kind      server.ResourceKind
	ClusterID string
	Data      []byte
}

// Publisher is where the parts of the hub announce a change.
type Publisher interface {
	Publish(kind server.ResourceKind, id string, action server.ResourceAction, clusterID string)
}

// Log keeps the most recent events, so that a client can resume after a
// dropped connection, and wakes the streams when one is added.
//
// An event id is "<epoch>-<seq>": the epoch is random and new each time the
// process starts, the sequence counts from 1 in that process. The sequence
// alone would start again at 0 after a restart, and once it passed a
// client's old id the client would resume without a reset and miss what
// happened in between; an id of another epoch gets a reset instead.
type Log struct {
	mu      sync.Mutex
	epoch   string
	seq     uint64
	keep    int
	recent  []Event
	waiters map[chan struct{}]struct{}
}

var _ Publisher = (*Log)(nil)

// NewLog returns a log that keeps the last keep events.
func NewLog(keep int) *Log {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand does not fail on supported platforms
	}
	return &Log{epoch: hex.EncodeToString(b), keep: keep, waiters: map[chan struct{}]struct{}{}}
}

// ID renders the id of the event with sequence number seq.
func (l *Log) ID(seq uint64) string { return l.epoch + "-" + strconv.FormatUint(seq, 10) }

// Parse returns the sequence number of an id this log sent; ok is false for
// an id of another epoch, an id it has not sent yet, or anything else.
func (l *Log) Parse(id string) (seq uint64, ok bool) {
	epoch, n, found := strings.Cut(id, "-")
	if !found || epoch != l.epoch {
		return 0, false
	}
	seq, err := strconv.ParseUint(n, 10, 64)
	if err != nil || seq > l.Current() {
		return 0, false
	}
	return seq, true
}

// Publish adds an event and wakes the streams.
func (l *Log) Publish(kind server.ResourceKind, id string, action server.ResourceAction, clusterID string) {
	e := server.ResourceEvent{Kind: kind, Id: id, Action: action}
	if clusterID != "" {
		e.ClusterId = &clusterID
	}
	data, err := json.Marshal(e)
	if err != nil {
		panic(err) // a generated model always marshals
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	l.seq++
	l.recent = append(l.recent, Event{Seq: l.seq, Kind: kind, ClusterID: clusterID, Data: data})
	if len(l.recent) > l.keep {
		l.recent = slices.Delete(l.recent, 0, len(l.recent)-l.keep)
	}
	for w := range l.waiters {
		select {
		case w <- struct{}{}:
		default:
		}
	}
}

// After returns the events after seq. complete is false when some of them
// are no longer kept.
func (l *Log) After(seq uint64) (events []Event, last uint64, complete bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	complete = seq >= l.seq || (len(l.recent) > 0 && l.recent[0].Seq <= seq+1)
	for _, e := range l.recent {
		if e.Seq > seq {
			events = append(events, e)
		}
	}
	return events, max(seq, l.seq), complete
}

// Current returns the sequence number of the newest event.
func (l *Log) Current() uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.seq
}

// Wait returns a channel that receives when an event is added, and a
// function that ends the wait.
func (l *Log) Wait() (<-chan struct{}, func()) {
	w := make(chan struct{}, 1)
	l.mu.Lock()
	l.waiters[w] = struct{}{}
	l.mu.Unlock()
	return w, func() {
		l.mu.Lock()
		delete(l.waiters, w)
		l.mu.Unlock()
	}
}

// Batch collects the events of one write, so that they are published only
// after the write is committed and in the order they were made.
type Batch struct {
	items []func(Publisher)
}

// Publish records an event for later.
func (b *Batch) Publish(kind server.ResourceKind, id string, action server.ResourceAction, clusterID string) {
	b.items = append(b.items, func(p Publisher) { p.Publish(kind, id, action, clusterID) })
}

// Empty says whether nothing was recorded.
func (b *Batch) Empty() bool { return len(b.items) == 0 }

// Flush publishes what was recorded.
func (b *Batch) Flush(p Publisher) {
	for _, item := range b.items {
		item(p)
	}
	b.items = nil
}
