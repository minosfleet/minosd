package talos

import (
	"context"
	"crypto/hkdf"
	"crypto/sha256"

	"github.com/siderolabs/talos/pkg/machinery/config/config"

	"github.com/minosfleet/minosd/internal/agent/observe"
)

// The digest key of this form is derived, never stored: HKDF-SHA256
// (RFC 5869) with
//
//   - the cluster's secret as the input key material: the shared secret of
//     the cluster's identity in its machine configuration, the same on
//     every machine of the cluster, which Talos generates (32 random bytes,
//     written as base64) and which never leaves the cluster;
//   - Talos's id of the cluster as the salt;
//   - digestKeyLabel, a zero byte and the hub's id of the cluster as the
//     info, so that two clusters at a hub never share a key, even where
//     their owner reused one secrets bundle for both.
//
// Every agent of one cluster derives the same key and names it the same
// generation (observe.DerivedKey), so their digests compare. It changes
// only when the owner changes the cluster's secret or the cluster is
// attached under another id, and the hub then sees a new generation.
const digestKeyLabel = "minosd digest key v1"

// minSecret is the shortest secret a key is derived from, in bytes of its
// text: Talos writes 32 random bytes as 44 characters of base64.
const minSecret = 32

// deriveKey is the digest key of the cluster of cfg at the hub's id
// cluster.
func deriveKey(cfg config.Config, cluster string) (*observe.Key, error) {
	id := cfg.DiscoveryIdentityConfig()
	if id == nil || id.ClusterID() == "" || id.ClusterSecret() == "" {
		return nil, ErrNoIdentity
	}
	return derive(id.ClusterID(), id.ClusterSecret(), cluster)
}

// derive is the digest key of Talos's cluster id and secret at the hub's
// id cluster.
func derive(clusterID, clusterSecret, cluster string) (*observe.Key, error) {
	if clusterID == "" || clusterSecret == "" {
		return nil, ErrNoIdentity
	}
	if len(clusterSecret) < minSecret {
		return nil, ErrWeakSecret
	}
	secret := []byte(clusterSecret)
	defer clear(secret)
	material, err := hkdf.Key(sha256.New, secret, []byte(clusterID), digestKeyLabel+"\x00"+cluster, observe.KeySize)
	if err != nil {
		return nil, ErrNoIdentity
	}
	defer clear(material)
	return observe.DerivedKey(material)
}

// keyStore gives the digest key, derived again from the machine's
// configuration at every call: nothing of it is kept between two, and a
// changed secret is seen at the next pass.
type keyStore struct{ f *Form }

// Key implements observe.KeyStore.
func (s keyStore) Key(ctx context.Context) (*observe.Key, error) {
	cfg, err := s.f.readConfig(ctx)
	if err != nil {
		return nil, err
	}
	return deriveKey(cfg, s.f.cluster)
}
