// Package faultnet wraps a net.Listener so that a test can make the
// connections it accepts fail as a network does: slow, reset after some
// bytes in either direction, stalled, closed in the middle of a reply, or
// cut at a chosen moment so that a reply the server wrote never arrives.
//
// The faults act on the bytes under TLS and HTTP: the server and the client
// under test run their real stacks on top.
//
// It is for tests only. A test of package faults fails when a package that
// is not a test imports it.
package faultnet

import (
	"errors"
	"net"
	"sync"
	"time"
)

// Fault is what happens to the accepted connections. The zero Fault is a
// network that works. Byte counts are per connection and counted from the
// moment the fault was set.
type Fault struct {
	// Latency is waited before every write to the peer.
	Latency time.Duration
	// ResetAfterRead, when above zero, resets the connection once that
	// many bytes were read from the peer: the rest of its request is lost.
	ResetAfterRead int64
	// ResetAfterWrite, when above zero, resets the connection once that
	// many bytes were written to the peer.
	ResetAfterWrite int64
	// CloseAfterWrite, when above zero, closes the connection in order
	// once that many bytes were written: a reply cut short.
	CloseAfterWrite int64
	// Stall holds every write until the fault is changed or the
	// connection is closed; then the connection is reset and the bytes are
	// never sent.
	Stall bool
}

// ErrInjected is what a connection returns to the server for a write or a
// read the fault refused.
var ErrInjected = errors.New("faultnet: the connection was failed by the test")

// Listener is a net.Listener whose connections suffer its fault.
type Listener struct {
	net.Listener

	mu      sync.Mutex
	changed chan struct{} // closed when the fault changes
	fault   Fault
	gen     int
	conns   map[*Conn]struct{}
	fired   int
}

// Wrap returns l with no fault.
func Wrap(l net.Listener) *Listener {
	return &Listener{Listener: l, changed: make(chan struct{}), conns: map[*Conn]struct{}{}}
}

// Set makes f the fault of every connection, open and to come; byte counts
// start again. Set(Fault{}) ends the fault, and releases stalled writes as
// resets.
func (l *Listener) Set(f Fault) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.fault = f
	l.gen++
	close(l.changed)
	l.changed = make(chan struct{})
}

// Cut resets every connection open now at its next read or write, and
// sends nothing more on it: what the server writes after this moment never
// arrives. Connections accepted later work.
func (l *Listener) Cut() {
	l.mu.Lock()
	conns := make([]*Conn, 0, len(l.conns))
	for c := range l.conns {
		conns = append(conns, c)
	}
	l.mu.Unlock()
	for _, c := range conns {
		c.mu.Lock()
		c.cut = true
		c.mu.Unlock()
	}
}

// Fired returns how many connections the fault failed since the listener
// was made.
func (l *Listener) Fired() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fired
}

func (l *Listener) current() (Fault, int, <-chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.fault, l.gen, l.changed
}

// Accept returns the next connection, wrapped.
func (l *Listener) Accept() (net.Conn, error) {
	inner, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	c := &Conn{Conn: inner, l: l, done: make(chan struct{})}
	l.mu.Lock()
	l.conns[c] = struct{}{}
	l.mu.Unlock()
	return c, nil
}

// Conn is an accepted connection.
type Conn struct {
	net.Conn
	l *Listener

	mu        sync.Mutex
	gen       int
	read      int64
	written   int64
	failed    bool
	cut       bool
	done      chan struct{}
	closing   sync.Once
	blackhole bool
}

// counts returns the fault and the counts of the connection under it,
// starting them again when the fault changed.
func (c *Conn) counts() (Fault, <-chan struct{}) {
	f, gen, changed := c.l.current()
	if gen != c.gen {
		c.gen, c.read, c.written = gen, 0, 0
	}
	return f, changed
}

// fail resets the connection: the peer gets a reset, not an orderly end.
func (c *Conn) fail(orderly bool) error {
	if !c.failed {
		c.failed = true
		c.l.mu.Lock()
		c.l.fired++
		c.l.mu.Unlock()
	}
	if tcp, ok := c.Conn.(*net.TCPConn); ok && !orderly {
		_ = tcp.SetLinger(0)
	}
	_ = c.Conn.Close()
	return ErrInjected
}

// Read reads from the peer, and resets the connection at the fault's count.
func (c *Conn) Read(p []byte) (int, error) {
	if c.holed() {
		<-c.done
		return 0, net.ErrClosed
	}
	c.mu.Lock()
	f, _ := c.counts()
	if c.failed || c.cut {
		err := c.fail(false)
		c.mu.Unlock()
		return 0, err
	}
	if f.ResetAfterRead > 0 {
		left := f.ResetAfterRead - c.read
		if left <= 0 {
			err := c.fail(false)
			c.mu.Unlock()
			return 0, err
		}
		if int64(len(p)) > left {
			p = p[:left]
		}
	}
	c.mu.Unlock()
	n, err := c.Conn.Read(p)
	if c.holed() {
		<-c.done
		return 0, net.ErrClosed
	}
	c.mu.Lock()
	c.read += int64(n)
	c.mu.Unlock()
	return n, err
}

// Write writes to the peer under the fault.
func (c *Conn) Write(p []byte) (int, error) {
	if c.holed() {
		<-c.done
		return 0, net.ErrClosed
	}
	c.mu.Lock()
	f, changed := c.counts()
	if c.failed || c.cut {
		err := c.fail(false)
		c.mu.Unlock()
		return 0, err
	}
	if f.Stall {
		c.mu.Unlock()
		select {
		case <-changed:
		case <-c.done:
		}
		c.mu.Lock()
		err := c.fail(false)
		c.mu.Unlock()
		return 0, err
	}
	limit, orderly := f.ResetAfterWrite, false
	if f.CloseAfterWrite > 0 && (limit == 0 || f.CloseAfterWrite < limit) {
		limit, orderly = f.CloseAfterWrite, true
	}
	cutShort := false
	if limit > 0 {
		left := limit - c.written
		if left <= 0 {
			err := c.fail(orderly)
			c.mu.Unlock()
			return 0, err
		}
		if int64(len(p)) > left {
			p, cutShort = p[:left], true
		}
	}
	c.mu.Unlock()
	if f.Latency > 0 {
		time.Sleep(f.Latency)
	}
	n, err := c.Conn.Write(p)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.written += int64(n)
	if err == nil && cutShort {
		return n, c.fail(orderly)
	}
	return n, err
}

// Close closes the connection and forgets it.
func (c *Conn) Close() error {
	c.l.mu.Lock()
	delete(c.l.conns, c)
	c.l.mu.Unlock()
	c.closing.Do(func() { close(c.done) })
	return c.Conn.Close()
}

// Blackhole makes every connection open now a path that drops everything
// in both directions without a reset, as a broken route or a lost NAT
// mapping does: the server reads nothing more and nothing it writes
// arrives, until the connection is closed. Connections accepted later
// work.
func (l *Listener) Blackhole() {
	l.mu.Lock()
	conns := make([]*Conn, 0, len(l.conns))
	for c := range l.conns {
		conns = append(conns, c)
	}
	l.fired += len(conns)
	l.mu.Unlock()
	for _, c := range conns {
		c.mu.Lock()
		c.blackhole = true
		c.mu.Unlock()
	}
}

func (c *Conn) holed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.blackhole
}
