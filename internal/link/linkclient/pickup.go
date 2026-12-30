package linkclient

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1/linkv1alpha1connect"
	"github.com/minosfleet/minosd/internal/pki"
)

// The first certificate of an agent that Talos runs. No join token comes
// near it: the agent makes its key and its request and keeps them in its
// directory (FirstRequest); the owner's minosctl reads the request, which is
// public, and binds it at the hub (EnrolMachines); the agent then collects
// the certificate the hub signed for it (Pickup), with a proof that it holds
// the key on the connection it asks over (pki.PickupProof). Until it has
// collected, it asks again: the hub answers the same certificate at every
// Pickup, and signs nothing there.

// RequestStore keeps the first request where the owner reads it: in a
// directory, RequestFile.
type RequestStore interface {
	// SaveRequest puts the request in place of any before it.
	SaveRequest(ctx context.Context, der []byte) error
	// RemoveRequest takes it away once the certificate is collected: the
	// request names the agent's first key, which the agent replaces at its
	// first renewal. The hub refuses to bind it again, as it refuses every
	// key that is the first, the current or the previous key of a binding;
	// the file is removed all the same, so that nobody sends it.
	RemoveRequest(ctx context.Context) error
}

var (
	// ErrNoRequest: Pickup was asked before a first request was kept.
	ErrNoRequest = errors.New("linkclient: no first request is kept: make it first")
	// errNotFirst: FirstRequest or Pickup of a client that cannot take a
	// first certificate this way.
	errNotFirst = errors.New("linkclient: only an agent whose key the hub pins, with a store that keeps its request, takes its first certificate by Pickup")
	// errHasIdentity: the agent holds an identity already.
	errHasIdentity = errors.New("linkclient: the agent holds an identity already")
	// ErrRequestLeft: the certificate is collected, kept and in use, and the
	// request could not be taken out of the agent's directory. Nothing is
	// lost: the agent goes on with its identity, and Pickup called again
	// tries the removal again.
	ErrRequestLeft = errors.New("linkclient: the certificate is collected and in use; the first request could not be removed from the agent's directory")
)

func (c *Client) requestStore() (RequestStore, error) {
	rs, ok := c.store.(RequestStore)
	if c.pending == nil || !ok {
		return nil, errNotFirst
	}
	return rs, nil
}

// firstKept returns the first request kept, checked to be this cluster's
// request for the key kept beside it; nil when none is kept.
func (c *Client) firstKept(ctx context.Context) (*Pending, error) {
	p, err := c.pending.LoadPending(ctx)
	if err != nil {
		return nil, fmt.Errorf("linkclient: the request kept in the agent's directory cannot be read: %w", err)
	}
	if p == nil {
		return nil, nil
	}
	asked, err := pki.RequestKey(p.Request, c.clusterID)
	if err != nil || !asked.Equal(p.Key.Public()) {
		return nil, errors.New("linkclient: the request kept is not this cluster's request for the key kept beside it")
	}
	return p, nil
}

// FirstRequest makes, once, the key and the certificate request of an agent
// that has no identity yet, keeps both durably before anything is shown,
// and puts the request where the owner reads it. Called again, it gives the
// same request: a key is made only when none is kept.
func (c *Client) FirstRequest(ctx context.Context) ([]byte, error) {
	rs, err := c.requestStore()
	if err != nil {
		return nil, err
	}
	if saved, err := c.store.Load(ctx); err != nil {
		return nil, err
	} else if saved != nil || c.current() != nil {
		return nil, errHasIdentity
	}
	p, err := c.firstKept(ctx)
	if err != nil {
		return nil, err
	}
	if p == nil {
		key, err := pki.NewAgentKey()
		if err != nil {
			return nil, errors.New("linkclient: a key could not be made")
		}
		csr, err := pki.NewAgentCSR(key, c.clusterID)
		if err != nil {
			return nil, errors.New("linkclient: a certificate request could not be made")
		}
		switch err := c.pending.SavePending(ctx, &Pending{Key: key, Request: csr}); {
		case errors.Is(err, ErrPendingExists):
			// Another process of the same directory kept one first.
		case err != nil:
			return nil, fmt.Errorf("linkclient: the first key could not be kept in the agent's directory, so no request is shown: %w", err)
		}
		if p, err = c.firstKept(ctx); err != nil {
			return nil, err
		} else if p == nil {
			return nil, errors.New("linkclient: the first request kept is gone")
		}
	}
	if err := rs.SaveRequest(ctx, p.Request); err != nil {
		return nil, fmt.Errorf("linkclient: the request could not be put where the owner reads it: %w", err)
	}
	return p.Request, nil
}

// Pickup collects the certificate the hub signed for the first request
// kept, keeps it with its key, and uses it. An agent that holds an identity
// already only removes the request left behind, if any (ErrRequestLeft when
// that fails). The hub answers unknown while nothing waits for the
// key (the owner has not bound it yet, or the certificate's dates ended
// uncollected), revoked when the key's binding was revoked.
func (c *Client) Pickup(ctx context.Context) error {
	rs, err := c.requestStore()
	if err != nil {
		return err
	}
	if c.current() != nil {
		if err := rs.RemoveRequest(ctx); err != nil {
			return fmt.Errorf("%w: %w", ErrRequestLeft, err)
		}
		return nil
	}
	p, err := c.firstKept(ctx)
	if err != nil {
		return err
	}
	if p == nil {
		return ErrNoRequest
	}
	ctx, ended := context.WithTimeout(ctx, callTimeout)
	defer ended()
	ctx, try := newAttempt(ctx)
	// The proof holds for one connection: it is dialed here, its export
	// signed, and the call made over it and nothing else.
	raw, err := (&tls.Dialer{Config: c.pickupTLS}).DialContext(ctx, "tcp", c.hubHost)
	if err != nil {
		return try.failed("pickup", false, err)
	}
	conn := raw.(*tls.Conn)
	defer conn.Close()
	state := conn.ConnectionState()
	exported, err := state.ExportKeyingMaterial(pki.PickupExporterLabel, nil, pki.PickupExporterBytes)
	if err != nil {
		return errors.New("linkclient: the connection to the hub gives no channel binding")
	}
	proof, err := pki.PickupProof(p.Key, exported, p.Request)
	if err != nil {
		return err
	}
	var once sync.Once
	tr := &http.Transport{
		Proxy:             nil,
		DisableKeepAlives: true,
		DialTLSContext: func(context.Context, string, string) (net.Conn, error) {
			var given net.Conn
			once.Do(func() { given = conn })
			if given == nil {
				return nil, errors.New("linkclient: a pickup has one connection")
			}
			return given, nil
		},
	}
	defer tr.CloseIdleConnections()
	stay := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client := linkv1alpha1connect.NewAgentEnrolmentClient(&http.Client{Transport: reasonTripper{tr}, Timeout: callTimeout, CheckRedirect: stay}, c.baseURL, c.calls...)
	resp, err := client.Pickup(ctx, connect.NewRequest(&linkv1alpha1.PickupRequest{ClusterId: c.clusterID, CertificateRequest: p.Request, Proof: proof}))
	if err != nil {
		return try.failed("pickup", false, err)
	}
	id, err := c.accept(resp.Msg.GetCertificate(), p.Key, "")
	if err != nil {
		return err
	}
	saveCtx, done := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer done()
	if err := c.store.Save(saveCtx, &Identity{Key: p.Key, Certificate: id.Certificate[0]}); err != nil {
		return fmt.Errorf("linkclient: the collected certificate could not be kept in the agent's directory; the agent collects it again: %w", err)
	}
	c.use(id)
	// The key is in the identity now. A first request not forgotten here
	// is found answered at the first renewal (its key is the one in use).
	_ = c.pending.ClearPending(saveCtx)
	if err := rs.RemoveRequest(saveCtx); err != nil {
		return fmt.Errorf("%w: %w", ErrRequestLeft, err)
	}
	return nil
}
