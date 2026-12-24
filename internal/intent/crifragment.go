package intent

import (
	"regexp"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// criCredentialKeys are the keys under which containerd takes a
// registry's credentials: the auth table of a registry and its fields, and
// an Authorization header. A headers table under a registry key is
// refused whole (criNamesCredential): containerd sends each of its headers
// to the registry, and their names cannot be listed.
var criCredentialKeys = map[string]bool{
	"auth": true, "password": true, "identitytoken": true, "identity_token": true,
	"token": true, "registrytoken": true, "authorization": true,
}

// criCredentialText finds such a key written as one in a text that does
// not parse: before "=", as a table's last part ("[... .auth]"),
// or before a dot of a longer key ("auth.password = ...").
var criCredentialText = regexp.MustCompile(`(?i)(^|[\s.\[{,"'])["']?(auth|password|identitytoken|identity_token|token|registrytoken|authorization|headers)["']?\s*(=|\]|\.)`)

// CRIFragmentHoldsCredentials reports whether a CRI fragment names a
// registry credential: a key of criCredentialKeys at any depth when it
// parses, or one written as a key anywhere in its text when it does not
// (containerd would refuse such a text, but the hub does not judge it).
// Its values are never looked at, so nothing of them can leak through a
// refusal.
func CRIFragmentHoldsCredentials(text string) bool {
	var doc map[string]any
	parsed := func() (ok bool) {
		defer func() {
			if recover() != nil {
				ok = false
			}
		}()
		return toml.Unmarshal([]byte(text), &doc) == nil
	}()
	if !parsed {
		return criCredentialText.MatchString(text)
	}
	return criNamesCredential(doc, false)
}

// criNamesCredential walks a parsed fragment; underRegistry says a key
// named registry is above v.
func criNamesCredential(v any, underRegistry bool) bool {
	switch t := v.(type) {
	case map[string]any:
		for k, sub := range t {
			key := strings.ToLower(k)
			if criCredentialKeys[key] || (underRegistry && key == "headers") || criNamesCredential(sub, underRegistry || key == "registry") {
				return true
			}
		}
	case []any:
		for _, sub := range t {
			if criNamesCredential(sub, underRegistry) {
				return true
			}
		}
	}
	return false
}
