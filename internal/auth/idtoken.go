package auth

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"

	"github.com/coreos/go-oidc/v3/oidc"
)

// errKeysNotRead: the ID token was not judged, because the provider's key set
// could not be read. It says nothing of the token or of the person.
var errKeysNotRead = errors.New("the key set of the identity provider cannot be read")

// signingAlgs are the algorithms an ID token may be signed with, of those the
// provider lists: public-key ones only. "none" and the HMAC ones are never
// taken, whatever the discovery document says.
var signingAlgs = []string{
	oidc.RS256, oidc.RS384, oidc.RS512, oidc.ES256, oidc.ES384, oidc.ES512,
	oidc.PS256, oidc.PS384, oidc.PS512, oidc.EdDSA,
}

// keySet is the provider's key set at the check of one ID token. It remembers
// why the keys could not be read: the library's verifier gives only the text
// of what its key set answers, so a key set that is down and a wrong
// signature look the same behind it.
type keySet struct {
	remote  oidc.KeySet
	notRead error
}

// VerifySignature asks the remote key set. That one wraps the error that kept
// it from reading the keys, and wraps nothing when it has judged a signature.
func (k *keySet) VerifySignature(ctx context.Context, jwt string) ([]byte, error) {
	payload, err := k.remote.VerifySignature(ctx, jwt)
	if errors.Unwrap(err) != nil {
		k.notRead = err
	}
	return payload, err
}

// verifyIDToken checks an ID token of p, which discover returned: signature,
// issuer, audience and expiry. Its error is errKeysNotRead when the keys could
// not be read, with the reason and never the provider's answer; any other
// error means that the token was judged and is not valid.
func (s *SignIn) verifyIDToken(ctx context.Context, p *oidc.Provider, raw string) (*oidc.IDToken, error) {
	var d struct {
		Algs []string `json:"id_token_signing_alg_values_supported"`
	}
	if err := p.Claims(&d); err != nil {
		return nil, err
	}
	// With none left the library takes RS256 only, the algorithm every
	// provider must have.
	algs := slices.DeleteFunc(d.Algs, func(a string) bool { return !slices.Contains(signingAlgs, a) })
	s.mu.Lock()
	keys := &keySet{remote: s.keys}
	s.mu.Unlock()
	idToken, err := oidc.NewVerifier(s.cfg.Issuer, keys, &oidc.Config{ClientID: s.cfg.ClientID, SupportedSigningAlgs: algs}).Verify(ctx, raw)
	if keys.notRead == nil {
		return idToken, err
	}
	why := "its answer is not a key set"
	var ue *url.Error
	if errors.As(keys.notRead, &ue) {
		why = ue.Error()
	} else if ctx.Err() != nil {
		why = "no answer in time"
	}
	return nil, fmt.Errorf("%w: %s", errKeysNotRead, why)
}
