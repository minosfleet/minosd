package kube

import (
	"bytes"
	"context"
	"crypto"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"sync"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// The fields of the agent's Secret for the hub.
const (
	identityKeyField  = "key.pem"
	identityCertField = "certificate.pem"
	maxIdentityBytes  = 32 << 10
	saveTries         = 3
)

// ErrSecretMissing: the Secret is not in the cluster. The agent cannot make
// it; applying agent.yaml again does.
var ErrSecretMissing = errors.New("kube: the agent's Secret for the hub is not in the cluster; the agent cannot create it: apply agent.yaml again")

var (
	errIdentityForm    = errors.New("kube: the agent's Secret for the hub holds something that is not the agent's key and certificate; it is left as it is")
	errIdentityHalf    = errors.New("kube: the agent's Secret for the hub holds half an identity; it is left as it is")
	errIdentityNothing = errors.New("kube: nothing to store")
	// ErrIdentityChanged: the Secret no longer holds what this process
	// last read there. Someone else wrote an identity: it is not written
	// over, and the agent reads the Secret again.
	ErrIdentityChanged = errors.New("kube: the agent's Secret for the hub holds another identity than this process last read there; it is not written over")
)

// IdentityStore keeps the agent's key and its certificate for the hub in
// one Secret of the agent's namespace: linkclient.IdentityStore in a
// cluster. The Secret is made empty by the attach manifest and removed by
// detach; the agent fills it and never creates, replaces or deletes it.
//
// The key is in the Secret and in this process's memory, and nowhere else:
// no error and no log line of the store quotes the Secret.
type IdentityStore struct {
	Client Secrets
	// Name is the Secret's name.
	Name string

	// seen is the certificate field as this process last read it with
	// Load or wrote it with Save (nil for an empty Secret), once read is
	// set. A write goes through only while the Secret still holds it: a
	// pod that lost its Lease while the hub's answer was on its way does
	// not write over the identity of the pod that took it.
	mu   sync.Mutex
	seen []byte
	read bool
}

// note records what the Secret holds, as read or written just now.
func (s *IdentityStore) note(sec *corev1.Secret) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen, s.read = append([]byte(nil), sec.Data[identityCertField]...), true
}

// unchanged reports whether the Secret still holds what was last noted.
// A store that has read nothing yet has nothing to hold it against.
func (s *IdentityStore) unchanged(sec *corev1.Secret) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.read || bytes.Equal(s.seen, sec.Data[identityCertField])
}

var _ linkclient.IdentityStore = (*IdentityStore)(nil)

func (s *IdentityStore) get(ctx context.Context) (*corev1.Secret, error) {
	if s.Client == nil || s.Name == "" {
		return nil, errors.New("kube: the identity store has no Secret to use")
	}
	sec, err := s.Client.Get(ctx, s.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, ErrSecretMissing
	}
	if err != nil {
		return nil, errors.New("kube: the agent's Secret for the hub cannot be read: " + reason(err))
	}
	if sec == nil {
		return nil, errors.New("kube: the agent's Secret for the hub cannot be read: no object in the answer")
	}
	return sec, nil
}

// identityOf reads the identity from a Secret; nil for an empty Secret.
// Anything else is refused: a Secret that holds what the agent did not put
// there is not overwritten and not used.
func identityOf(sec *corev1.Secret) (*linkclient.Identity, error) {
	keyPEM, hasKey := sec.Data[identityKeyField]
	certPEM, hasCert := sec.Data[identityCertField]
	if !hasKey && !hasCert {
		if len(sec.Data) != 0 {
			return nil, errIdentityForm
		}
		return nil, nil
	}
	if !hasKey || !hasCert {
		return nil, errIdentityHalf
	}
	if len(sec.Data) != 2 || len(keyPEM) > maxIdentityBytes || len(certPEM) > maxIdentityBytes {
		return nil, errIdentityForm
	}
	// No error below wraps a parser's: it may quote what it read.
	keyBlock, rest := pem.Decode(keyPEM)
	if keyBlock == nil || keyBlock.Type != "PRIVATE KEY" || len(bytes.TrimSpace(rest)) != 0 {
		return nil, errIdentityForm
	}
	certBlock, rest := pem.Decode(certPEM)
	if certBlock == nil || certBlock.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) != 0 {
		return nil, errIdentityForm
	}
	parsed, err := x509.ParsePKCS8PrivateKey(keyBlock.Bytes)
	if err != nil {
		return nil, errIdentityForm
	}
	key, ok := parsed.(crypto.Signer)
	if !ok {
		return nil, errIdentityForm
	}
	return &linkclient.Identity{Key: key, Certificate: certBlock.Bytes}, nil
}

// Load implements linkclient.IdentityStore: nil when the Secret is empty.
func (s *IdentityStore) Load(ctx context.Context) (*linkclient.Identity, error) {
	sec, err := s.get(ctx)
	if err != nil {
		return nil, err
	}
	id, err := identityOf(sec)
	if err == nil {
		s.note(sec)
	}
	return id, err
}

// Writable reports whether a Save would be taken, without changing
// anything: the Secret is there, holds nothing that is not the agent's, is
// not marked immutable, and the API server accepts an update of it, asked
// as a dry run. The agent asks before it spends a join token: a token that
// is spent for an identity that cannot be kept is lost.
func (s *IdentityStore) Writable(ctx context.Context) error {
	sec, err := s.get(ctx)
	if err != nil {
		return err
	}
	if _, err := identityOf(sec); err != nil {
		return err
	}
	if !s.unchanged(sec) {
		return ErrIdentityChanged
	}
	if sec.Immutable != nil && *sec.Immutable {
		return errors.New("kube: the agent's Secret for the hub is marked immutable and cannot be filled: delete it and apply agent.yaml again")
	}
	if _, err := s.Client.Update(ctx, sec, metav1.UpdateOptions{DryRun: []string{metav1.DryRunAll}}); err != nil {
		return errors.New("kube: the agent's Secret for the hub cannot be written: " + reason(err))
	}
	return nil
}

// Save implements linkclient.IdentityStore: the key and the certificate
// replace what the Secret held, in one update, so that they change together
// or not at all. The update names the version that was read; when the
// Secret changed meanwhile it is read again, and written only if it still
// holds nothing but an identity.
func (s *IdentityStore) Save(ctx context.Context, id *linkclient.Identity) error {
	if id == nil || id.Key == nil || len(id.Certificate) == 0 {
		return errIdentityNothing
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(id.Key)
	if err != nil {
		return errors.New("kube: the key cannot be encoded")
	}
	data := map[string][]byte{
		identityKeyField:  pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
		identityCertField: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: id.Certificate}),
	}
	for try := 1; ; try++ {
		sec, err := s.get(ctx)
		if err != nil {
			return err
		}
		if _, err := identityOf(sec); err != nil {
			return err
		}
		if !s.unchanged(sec) {
			return ErrIdentityChanged
		}
		upd := sec.DeepCopy()
		upd.Data = data
		_, err = s.Client.Update(ctx, upd, metav1.UpdateOptions{})
		if err == nil {
			s.note(upd)
			return nil
		}
		if !apierrors.IsConflict(err) || try == saveTries {
			return errors.New("kube: the agent's Secret for the hub cannot be written: " + reason(err))
		}
	}
}
