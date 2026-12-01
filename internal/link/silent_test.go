package link

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/faults/faultnet"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// stopsTheAgent reports whether err is one the agent stops on, or acts on
// as the hub's word about its identity or its report: a silent network
// must never give one.
func stopsTheAgent(err error) bool {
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

// A connection that goes silent without a reset (a lost route, a NAT
// mapping dropped) must not take the agent with it: once the call on it
// ends at its deadline, a later call gets through on a new connection.
// The client's health check runs here on a short clock; its real numbers
// are in linkclient.
func TestASilentConnectionIsLeft(t *testing.T) {
	ctx := context.Background()
	var fl *faultnet.Listener
	s := newStandOn(t, func(ln net.Listener) net.Listener { fl = faultnet.Wrap(ln); return fl }, nil)
	s.cluster("cl-1")
	c, _ := s.enrolledAgentWith("cl-1", linkclient.Config{PingAfter: 300 * time.Millisecond, PingTimeout: 300 * time.Millisecond})
	hello := linkclient.Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1}
	if _, err := c.Hello(ctx, hello); err != nil {
		t.Fatal(err)
	}
	fl.Blackhole()
	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if _, err := c.Hello(short, hello); err == nil || stopsTheAgent(err) {
		t.Errorf("a Hello on the silent connection: %v; want an error the agent tries again after", err)
	}
	var err error
	for i := range 3 {
		call, cancel := context.WithTimeout(ctx, 2*time.Second)
		_, err = c.Hello(call, hello)
		cancel()
		if err == nil {
			t.Logf("through on try %d", i+1)
			break
		}
		if stopsTheAgent(err) {
			t.Fatalf("try %d after the silence: %v", i+1, err)
		}
	}
	if err != nil {
		t.Errorf("three Hellos after a connection went silent: %v; the agent keeps calling on the dead connection", err)
	}
}

// enrolledAgentWith is enrolledAgent with the health check of cfg.
func (s *stand) enrolledAgentWith(clusterID string, cfg linkclient.Config) (*linkclient.Client, *linkclient.MemoryStore) {
	s.t.Helper()
	mem := &linkclient.MemoryStore{}
	cfg.HubURL, cfg.HubCAPEM, cfg.ClusterID, cfg.Store = "https://"+s.addr, s.ca.CertificatePEM(), clusterID, mem
	c, err := linkclient.New(cfg)
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(c.Close)
	if err := c.Enrol(context.Background(), s.joinToken(clusterID, time.Hour).file); err != nil {
		s.t.Fatalf("enrol: %v", err)
	}
	return c, mem
}
