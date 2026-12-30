package link

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// FuzzPickup holds what the one unauthenticated call that answers a
// certificate parses: for any cluster, request, proof and channel binding,
// a certificate comes back only for the request of the key a certificate
// waits for, with a proof by that key over that binding (checked here by
// the page's words, not by the hub's function), and it is then the
// certificate that waits. No Pickup changes the record.
func FuzzPickup(f *testing.F) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(f.TempDir(), "minosd.db"))
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(func() { _ = st.Close() })
	ca, err := pki.NewCA()
	if err != nil {
		f.Fatal(err)
	}
	srv, err := New(Options{CA: ca, Store: st, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), IPs: []net.IP{net.ParseIP("127.0.0.1")}})
	if err != nil {
		f.Fatal(err)
	}
	// The limits are not what is fuzzed.
	srv.strangers.all = rate.NewLimiter(rate.Inf, 0)
	key, err := pki.NewAgentKey()
	if err != nil {
		f.Fatal(err)
	}
	csr, err := pki.NewAgentCSR(key, "cl-fz")
	if err != nil {
		f.Fatal(err)
	}
	var binding string
	if err := st.Write(ctx, func(q store.Queries) error {
		if err := q.InsertCluster(ctx, store.Cluster{ID: "cl-fz", Name: "n", Etag: "e", AttachmentState: "pending"}); err != nil {
			return err
		}
		reqs, err := checkAgentRequests([][]byte{csr}, "cl-fz")
		if err != nil {
			return err
		}
		bound, err := srv.bindAgents(ctx, q, "cl-fz", store.LinkBoundByAttach, reqs, time.Now())
		if err != nil {
			return err
		}
		binding = bound[0].Binding
		return nil
	}); err != nil {
		f.Fatal(err)
	}
	var waiting store.LinkBinding
	if err := st.Read(ctx, func(q store.Queries) error {
		var err error
		waiting, err = q.GetLinkBinding(ctx, binding)
		return err
	}); err != nil {
		f.Fatal(err)
	}
	block, _ := pem.Decode([]byte(waiting.LastCert.String))
	byPage := func(pub *ecdsa.PublicKey, exported, request, proof []byte) bool {
		reqSum := sha256.Sum256(request)
		msg := append(append(append([]byte("minosd link pickup v1"), 0), exported...), reqSum[:]...)
		digest := sha256.Sum256(msg)
		return len(exported) == 32 && ecdsa.VerifyASN1(pub, digest[:], proof)
	}
	sign := func(exported []byte) []byte {
		reqSum := sha256.Sum256(csr)
		msg := append(append(append([]byte("minosd link pickup v1"), 0), exported...), reqSum[:]...)
		digest := sha256.Sum256(msg)
		sig, err := key.Sign(rand.Reader, digest[:], crypto.SHA256)
		if err != nil {
			f.Fatal(err)
		}
		return sig
	}
	exported := bytes.Repeat([]byte{1}, 32)
	f.Add("cl-fz", csr, sign(exported), exported)
	f.Add("cl-fz", csr, []byte{}, exported)
	f.Add("cl-fz", csr, sign(exported), bytes.Repeat([]byte{2}, 32))
	f.Add("cl-other", csr, sign(exported), exported)
	f.Add("", []byte{0x30, 0x03, 0x02, 0x01, 0x00}, []byte{0x30}, []byte{})
	var calls atomic.Uint64
	f.Fuzz(func(t *testing.T, clusterID string, request, proof, exported []byte) {
		n := calls.Add(1)
		remote := fmt.Sprintf("10.%d.%d.%d:1", byte(n>>16), byte(n>>8), byte(n))
		cctx := context.WithValue(ctx, pickupKey{}, exported)
		cert, err := srv.pickup(cctx, &linkv1alpha1.PickupRequest{ClusterId: clusterID, CertificateRequest: request, Proof: proof}, remote)
		owed := clusterID == "cl-fz" && bytes.Equal(request, csr) && byPage(key.Public().(*ecdsa.PublicKey), exported, request, proof)
		switch {
		case owed && (err != nil || !bytes.Equal(cert, block.Bytes)):
			t.Fatalf("a valid pickup got %v, or another certificate", err)
		case !owed && (err == nil || cert != nil):
			t.Fatalf("a pickup without its proof got a certificate")
		}
		var after store.LinkBinding
		if err := st.Read(ctx, func(q store.Queries) error {
			var err error
			after, err = q.GetLinkBinding(ctx, binding)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(fieldsOfRow(after), fieldsOfRow(waiting)) {
			t.Fatal("a pickup changed the record")
		}
	})
}
