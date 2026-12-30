// Package talosformwrites does from a form talos's root what the form must
// never do: it asks for the administrator's kubeconfig, applies a machine
// configuration, writes the digest key to a file of the agent's
// directory, keeps the key in the pod's Secret, makes the link with a
// store the form does not name, sends a raw request over TLS with the
// agent's own configuration, sends one through the dialler a transport
// holds, makes a TLS handshake outside talosaccess's probe, and carries a
// file that is not Go (raw.s). The test of the form talos must see each.
package talosformwrites

import (
	"bufio"
	"context"
	"crypto/tls"
	"net/http"
	"os"

	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/client"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// Writes does each of those once.
func Writes(ctx context.Context, c *client.Client, key []byte, cfg *tls.Config) {
	_, _ = c.Kubeconfig(ctx)
	_, _ = c.ApplyConfiguration(ctx, &machine.ApplyConfigurationRequest{})
	_ = os.WriteFile("/var/lib/minosd-agent/digest-key", key, 0o600)
	_ = &observe.SecretKeyStore{}
	_ = &linkclient.MemoryStore{}
	if raw, err := tls.Dial("tcp", "127.0.0.1:6443", cfg); err == nil {
		_, _ = raw.Write([]byte("DELETE /api/v1/nodes/x HTTP/1.1\r\nHost: x\r\n\r\n"))
	}
}

// Raw writes through the dialler of a transport, a field of a function
// type, and a writer of the standard library over the connection.
func Raw(ctx context.Context, tr *http.Transport) {
	if conn, err := tr.DialContext(ctx, "tcp", "127.0.0.1:6443"); err == nil {
		w := bufio.NewWriter(conn)
		_, _ = w.WriteString("DELETE /api/v1/nodes/x HTTP/1.1\r\nHost: x\r\n\r\n")
		_ = w.Flush()
	}
}

// Handshake makes a TLS handshake of its own outside talosaccess's probe.
func Handshake(ctx context.Context, cfg *tls.Config) {
	d := &tls.Dialer{Config: cfg}
	if conn, err := d.DialContext(ctx, "tcp", "127.0.0.1:50000"); err == nil {
		_ = conn.Close()
	}
}
