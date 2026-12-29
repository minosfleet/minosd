// Package apigate is the part of the agent's gates that asks a control
// plane's API server whether it is ready, shared by the engines of the
// manage build (apply and upgrade): the port the machine's configuration
// gives its API server, one bounded read of /readyz through a reader the
// engine is given, and the memory that lets a gate read every few seconds
// log a change of its class rather than every read.
//
// It is in the manage build only: nothing of the observe build imports it.
package apigate

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/config/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/types/v1alpha1"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/agentdocs"
)

// DefaultTimeout bounds one read of /readyz. A control plane's API server
// answers it within milliseconds, and refuses the connection at once while
// it is down.
const DefaultTimeout = 3 * time.Second

// Reader asks a control plane's API server at addr and port for /readyz:
// nil only for an answer 200. An error may say its class (Class() string);
// never what the server sent.
type Reader interface {
	Ready(ctx context.Context, addr string, port int) error
}

// ConfigReader reads a machine's active configuration.
type ConfigReader interface {
	MachineConfig(ctx context.Context, node string) (agentdocs.Machine, error)
}

// The classes this package names itself; a reader names the others.
const (
	// ClassPortUnread is a configuration that cannot be read or gives no
	// port.
	ClassPortUnread = "portUnread"
	// ClassNotControlPlaneNode is a machine whose Node does not carry the
	// control-plane role, or cannot be read: it is not asked.
	ClassNotControlPlaneNode = "notControlPlaneNode"
	// ClassUnknown is a failure whose reader says no class.
	ClassUnknown = "unknown"
)

// ReadPort is the port the machine's active configuration gives its API
// server (Port). The configuration is read, the one number taken, and
// nothing else of it kept.
func ReadPort(ctx context.Context, r ConfigReader, node string) (int, error) {
	m, err := r.MachineConfig(ctx, node)
	if err != nil {
		return 0, errors.New("apigate: the machine's configuration cannot be read")
	}
	raw, err := m.Bytes()
	if err != nil || len(raw) > observe.MaxConfigBytes {
		return 0, errors.New("apigate: the machine's configuration cannot be read")
	}
	if port := Port(raw); port > 0 {
		return port, nil
	}
	return 0, errors.New("apigate: the machine's configuration gives its API server no port")
}

// Port is the API server's port of a machine configuration, as Talos reads
// it: KubeAPIServerConfig's apiPort on Talos 1.14, or
// cluster.controlPlane.localAPIServerPort of the earlier contract, read
// through the machinery, with Talos's default (6443) when the configuration
// names none, whatever the machine's role (a worker's configuration gives
// 6443 too; the gates read it only for a control plane). 0 for a
// configuration that does not load, that holds neither a v1alpha1
// configuration nor a KubeAPIServerConfig, or whose port is out of range.
func Port(raw []byte) (port int) {
	defer func() {
		if recover() != nil {
			port = 0
		}
	}()
	c, err := configloader.NewFromBytes(raw, configloader.WithNoValidation())
	if err != nil {
		return 0
	}
	// As Talos's container answers K8sAPIServerConfig (an unvalidated
	// container answers none of its accessors): the document of its own
	// first, else the one of the v1alpha1 configuration.
	var a, legacy config.K8sAPIServerConfig
	for _, d := range c.Documents() {
		switch v := d.(type) {
		case *v1alpha1.Config:
			legacy = v.K8sAPIServerConfig()
		case config.K8sAPIServerConfig:
			if a == nil {
				a = v
			}
		}
	}
	if a == nil {
		a = legacy
	}
	if a == nil {
		return 0
	}
	if p := a.APIPort(); p >= 1 && p <= 65535 {
		return p
	}
	return 0
}

// Ask asks r once, within timeout, whether the API server at addr and port
// is ready: "" for an answer 200, the reader's class of the failure
// otherwise (ClassUnknown when it says none). A timeout that is not
// positive asks nothing: a read without a bound is never made.
func Ask(ctx context.Context, r Reader, addr string, port int, timeout time.Duration) string {
	if timeout <= 0 {
		return ClassUnknown
	}
	actx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	err := r.Ready(actx, addr, port)
	if err == nil {
		return ""
	}
	var c interface{ Class() string }
	if errors.As(err, &c) && c.Class() != "" {
		return c.Class()
	}
	return ClassUnknown
}

// maxSaid bounds the classes kept: more addresses than a cluster has
// control planes only after machines were replaced.
const maxSaid = 64

// Said is the last class a log said of each control plane's API server,
// by address ("" for ready). The zero value is ready to use.
type Said struct {
	mu sync.Mutex
	m  map[string]string
}

// Changed records class for addr and says whether the log should say it:
// when it differs from the last one said for that address. A first ready
// is not said.
func (s *Said) Changed(addr, class string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	last, seen := s.m[addr]
	if seen && last == class || !seen && class == "" {
		return false
	}
	if s.m == nil || len(s.m) >= maxSaid {
		s.m = map[string]string{}
	}
	s.m[addr] = class
	return true
}
