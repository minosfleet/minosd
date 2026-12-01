package observe

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var secretsResource = schema.GroupResource{Resource: "secrets"}

// fakeSecrets is one Secret behind the two calls of SecretClient, with the
// API server's rule that an update must name the version it read.
type fakeSecrets struct {
	sec       *corev1.Secret
	version   int
	updates   int
	getErr    error
	updateErr error
	// beforeUpdate runs once, between the caller's read and its update.
	beforeUpdate func(f *fakeSecrets)
}

func (f *fakeSecrets) Get(_ context.Context, name string, _ metav1.GetOptions) (*corev1.Secret, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	if f.sec == nil || f.sec.Name != name {
		return nil, apierrors.NewNotFound(secretsResource, name)
	}
	out := f.sec.DeepCopy()
	out.ResourceVersion = string(rune('0' + f.version))
	return out, nil
}

func (f *fakeSecrets) Update(_ context.Context, s *corev1.Secret, _ metav1.UpdateOptions) (*corev1.Secret, error) {
	if hook := f.beforeUpdate; hook != nil {
		f.beforeUpdate = nil
		hook(f)
	}
	if f.updateErr != nil {
		return nil, f.updateErr
	}
	if s.ResourceVersion != string(rune('0'+f.version)) {
		return nil, apierrors.NewConflict(secretsResource, s.Name, errors.New("changed"))
	}
	f.updates++
	f.version++
	f.sec = s.DeepCopy()
	return s, nil
}

func emptySecret() *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "minosd-agent-digest-key", Namespace: "minosd-system"}}
}

func TestSecretKeyStore(t *testing.T) {
	ctx := context.Background()
	name := emptySecret().Name

	t.Run("an empty Secret is filled once, and the key is kept", func(t *testing.T) {
		f := &fakeSecrets{sec: emptySecret()}
		s := &SecretKeyStore{Client: f, Name: name}
		k1, err := s.Key(ctx)
		if err != nil {
			t.Fatal(err)
		}
		k2, err := s.Key(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if f.updates != 1 || k1.Gen() != k2.Gen() || k1.key != k2.key {
			t.Fatalf("updates %d; generations %s and %s", f.updates, k1.Gen(), k2.Gen())
		}
		if len(f.sec.Data[secretKeyField]) != KeySize || string(f.sec.Data[secretGenField]) != k1.Gen() {
			t.Fatal("the stored Secret does not hold the key and its generation")
		}
		if bytes.Equal(f.sec.Data[secretKeyField], make([]byte, KeySize)) {
			t.Fatal("the stored key is all zero")
		}
	})

	t.Run("two agents: the one that loses the write uses the other's key", func(t *testing.T) {
		f := &fakeSecrets{sec: emptySecret()}
		var winner *Key
		f.beforeUpdate = func(f *fakeSecrets) {
			var err error
			if winner, err = (&SecretKeyStore{Client: f, Name: name}).Key(ctx); err != nil {
				t.Fatal(err)
			}
		}
		loser, err := (&SecretKeyStore{Client: f, Name: name}).Key(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if f.updates != 1 || loser.Gen() != winner.Gen() || loser.key != winner.key {
			t.Fatalf("updates %d; the two agents hold generations %s and %s", f.updates, loser.Gen(), winner.Gen())
		}
	})

	t.Run("refusals", func(t *testing.T) {
		half := emptySecret()
		half.Data = map[string][]byte{secretKeyField: make([]byte, KeySize)}
		short := emptySecret()
		short.Data = map[string][]byte{secretKeyField: []byte("short"), secretGenField: []byte("0123456789abcdef")}
		badGen := emptySecret()
		badGen.Data = map[string][]byte{secretKeyField: make([]byte, KeySize), secretGenField: []byte("LEAK gen")}
		foreign := emptySecret()
		foreign.Data = map[string][]byte{"password": []byte("LEAK-foreign")}
		for what, f := range map[string]*fakeSecrets{
			"no Secret":               {},
			"half a key":              {sec: half},
			"a short key":             {sec: short},
			"a malformed generation":  {sec: badGen},
			"a Secret of another use": {sec: foreign},
			"a read that fails":       {sec: emptySecret(), getErr: errors.New("LEAK-get")},
			"a write that fails":      {sec: emptySecret(), updateErr: apierrors.NewForbidden(secretsResource, name, errors.New("LEAK-forbidden"))},
		} {
			before := f.sec.DeepCopy()
			k, err := (&SecretKeyStore{Client: f, Name: name}).Key(ctx)
			if err == nil || k != nil {
				t.Errorf("%s: a key was returned", what)
				continue
			}
			if strings.Contains(err.Error(), "LEAK") {
				t.Errorf("%s: the error quotes what it must not", what)
			}
			if f.updates != 0 || (before != nil && !bytes.Equal(before.Data[secretKeyField], f.sec.Data[secretKeyField])) {
				t.Errorf("%s: the Secret was written", what)
			}
		}
		if _, err := (&SecretKeyStore{}).Key(ctx); err == nil {
			t.Error("a store without a Secret gave a key")
		}
	})
}
