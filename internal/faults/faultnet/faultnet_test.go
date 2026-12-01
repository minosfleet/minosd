package faultnet

import (
	"errors"
	"io"
	"net"
	"syscall"
	"testing"
	"time"
)

// server answers every connection with reply after reading request bytes.
func server(t *testing.T, request int, reply []byte) *Listener {
	t.Helper()
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := Wrap(inner)
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				if _, err := io.ReadFull(c, make([]byte, request)); err != nil {
					return
				}
				_, _ = c.Write(reply)
			}()
		}
	}()
	return l
}

// exchange sends request bytes and reads what comes back until the end.
func exchange(t *testing.T, l *Listener, request int) ([]byte, error) {
	t.Helper()
	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Write(make([]byte, request)); err != nil {
		return nil, err
	}
	return io.ReadAll(c)
}

func TestEachFault(t *testing.T) {
	reply := []byte("0123456789")
	l := server(t, 100, reply)

	if got, err := exchange(t, l, 100); err != nil || string(got) != string(reply) {
		t.Fatalf("no fault: %q, %v", got, err)
	}

	l.Set(Fault{ResetAfterRead: 50})
	if got, err := exchange(t, l, 100); !errors.Is(err, syscall.ECONNRESET) || len(got) != 0 {
		t.Errorf("reset after half the request: %q, %v; want a reset and nothing", got, err)
	}

	l.Set(Fault{ResetAfterWrite: 4})
	if got, err := exchange(t, l, 100); !errors.Is(err, syscall.ECONNRESET) || len(got) > 4 {
		t.Errorf("reset after 4 bytes of the reply: %q, %v; want a reset", got, err)
	}

	l.Set(Fault{CloseAfterWrite: 4})
	if got, err := exchange(t, l, 100); err != nil || string(got) != "0123" {
		t.Errorf("closed after 4 bytes: %q, %v; want the first 4 and an orderly end", got, err)
	}

	l.Set(Fault{Latency: 100 * time.Millisecond})
	start := time.Now()
	if got, err := exchange(t, l, 100); err != nil || string(got) != string(reply) || time.Since(start) < 100*time.Millisecond {
		t.Errorf("latency: %q, %v after %v", got, err, time.Since(start))
	}

	l.Set(Fault{Stall: true})
	done := make(chan error, 1)
	go func() {
		_, err := exchange(t, l, 100)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("a stalled reply arrived: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	l.Set(Fault{})
	if err := <-done; !errors.Is(err, syscall.ECONNRESET) {
		t.Errorf("a stall released: %v; want a reset", err)
	}

	before := l.Fired()
	if got, err := exchange(t, l, 100); err != nil || string(got) != string(reply) {
		t.Errorf("after the faults: %q, %v", got, err)
	}
	if l.Fired() != before {
		t.Error("a connection without a fault was counted as failed")
	}
}

// Cut fails the connections open at that moment, and not later ones.
func TestCut(t *testing.T) {
	l := server(t, 10, []byte("late"))
	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	for open := 0; open == 0; {
		l.mu.Lock()
		open = len(l.conns)
		l.mu.Unlock()
		time.Sleep(time.Millisecond)
	}
	l.Cut()
	if _, err := c.Write(make([]byte, 10)); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(c); len(got) != 0 || !errors.Is(err, syscall.ECONNRESET) {
		t.Errorf("a reply after the cut: %q, %v", got, err)
	}
	if got, err := exchange(t, l, 10); err != nil || string(got) != "late" {
		t.Errorf("a connection after the cut: %q, %v", got, err)
	}
}
