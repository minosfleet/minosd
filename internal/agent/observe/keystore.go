package observe

import (
	"context"
	"errors"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The keys of the digest key Secret.
const (
	secretKeyField = "key"
	secretGenField = "generation"
)

// SecretClient is the part of the Kubernetes API the key store uses: read
// one Secret, and write it once when it is empty. The typed client of
// client-go for Secrets of one namespace fits it.
type SecretClient interface {
	Get(ctx context.Context, name string, opts metav1.GetOptions) (*corev1.Secret, error)
	Update(ctx context.Context, secret *corev1.Secret, opts metav1.UpdateOptions) (*corev1.Secret, error)
}

// SecretKeyStore keeps the digest key in one Secret of the agent's own
// namespace. The Secret is made empty by the attach manifest and removed by
// detach; the agent fills it once and never creates, replaces or deletes
// it. This is the only write to the Kubernetes API in this package.
//
// The key is generated here, in the cluster, and nothing sends it: the
// Secret's content has no path into a Snapshot.
type SecretKeyStore struct {
	Client SecretClient
	// Name is the Secret's name.
	Name string
}

// Key returns the cluster's digest key, generating and storing it when the
// Secret is still empty. It refuses anything it cannot be sure about: a
// missing Secret, a Secret with only one of the two fields, a key of the
// wrong size. It never overwrites a key: digests made with a lost key could
// not be compared any more, and the hub would not know.
func (s *SecretKeyStore) Key(ctx context.Context) (*Key, error) {
	if s.Client == nil || s.Name == "" {
		return nil, errors.New("observe: the digest key store has no Secret to use")
	}
	sec, err := s.Client.Get(ctx, s.Name, metav1.GetOptions{})
	if err != nil {
		return nil, errors.New("observe: the digest key Secret cannot be read: " + reason(err))
	}
	if key, ok, err := keyOf(sec); err != nil || ok {
		return key, err
	}

	fresh, err := NewKey()
	if err != nil {
		return nil, err
	}
	// The copy that goes to the API server carries the resource version
	// that was read: if another agent filled the Secret meanwhile, the
	// update is refused and that agent's key is used.
	upd := sec.DeepCopy()
	upd.Data = map[string][]byte{
		secretKeyField: append([]byte(nil), fresh.key[:]...),
		secretGenField: []byte(fresh.gen),
	}
	if _, err := s.Client.Update(ctx, upd, metav1.UpdateOptions{}); err != nil {
		if !apierrors.IsConflict(err) {
			return nil, errors.New("observe: the digest key cannot be stored: " + reason(err))
		}
		sec, err = s.Client.Get(ctx, s.Name, metav1.GetOptions{})
		if err != nil {
			return nil, errors.New("observe: the digest key Secret cannot be read: " + reason(err))
		}
		key, ok, err := keyOf(sec)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, errors.New("observe: the digest key Secret changed while it was being filled and is still empty")
		}
		return key, nil
	}
	return fresh, nil
}

// keyOf reads the key from a Secret. ok is false for an empty Secret.
func keyOf(sec *corev1.Secret) (key *Key, ok bool, err error) {
	if sec == nil {
		return nil, false, errors.New("observe: no digest key Secret")
	}
	k, hasKey := sec.Data[secretKeyField]
	g, hasGen := sec.Data[secretGenField]
	if !hasKey && !hasGen {
		if len(sec.Data) != 0 {
			return nil, false, errors.New("observe: the digest key Secret holds something that is not a digest key; it is left as it is")
		}
		return nil, false, nil
	}
	if !hasKey || !hasGen {
		return nil, false, errors.New("observe: the digest key Secret holds half a key; it is left as it is")
	}
	key, err = keyFromBytes(string(g), k)
	if err != nil {
		return nil, false, err
	}
	return key, true, nil
}

// reason is the class of an API error, never its message: a message of the
// API server can quote the object.
func reason(err error) string {
	if r := apierrors.ReasonForError(err); r != metav1.StatusReasonUnknown {
		return string(r)
	}
	return "the request failed"
}
