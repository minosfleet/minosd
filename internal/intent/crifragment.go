package intent

import (
	"regexp"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// criKeys are the keys of a CRI fragment the manage mode applies, each with
// the type its value must have (ADR 0099). The hub stores a fragment as the
// owner's text unless it names a registry credential
// (CRIFragmentHoldsCredentials); a fragment is containerd's configuration and
// can also redefine containerd itself (stream processors, runtimes, imports),
// so the agent applies one only when every key it sets is on this reviewed
// list and nothing else stands in it. A key joins the list on review and after
// a trial on a stand, as a path of the agent's allow-list does.
var criKeys = map[string]string{
	// The setting Spegel documents for Talos: keep unpacked layers.
	`plugins."io.containerd.cri.v1.images".discard_unpacked_layers`: "bool",
}

// maxCRIFragment bounds the text that is parsed: a reviewed fragment is a
// few lines.
const maxCRIFragment = 4096

// CRIFragmentReviewed reports whether a CRI fragment sets only reviewed keys
// with values of their types. A text that does not parse, is longer than
// maxCRIFragment, holds a comment, holds an array or an inline table where
// a value stands, or sets any other key is not.
func CRIFragmentReviewed(text string) bool {
	if len(text) > maxCRIFragment || strings.TrimSpace(text) == "" {
		return false
	}
	// A comment is free text that parsing drops: it could carry anything.
	// No reviewed key or value holds a "#".
	if strings.Contains(text, "#") {
		return false
	}
	// An inline table or an array: no reviewed key takes one.
	if strings.ContainsAny(text, "{[") && strings.Contains(text, "=") && inlineOrArray(text) {
		return false
	}
	var doc map[string]any
	parsed := func() (ok bool) {
		// The parser reads the hub's text in the agent too: a panic of it
		// refuses the text, never the process.
		defer func() {
			if recover() != nil {
				ok = false
			}
		}()
		return toml.Unmarshal([]byte(text), &doc) == nil
	}()
	if !parsed {
		return false
	}
	return criLeavesAllowed(doc, nil)
}

// inlineOrArray reports whether a line puts a "{" or a "[" after its "=":
// an inline table or an array as a value. A table header ("[a.b]") has no
// "=" before its bracket.
func inlineOrArray(text string) bool {
	for _, l := range strings.Split(text, "\n") {
		if i := strings.Index(l, "="); i >= 0 && strings.ContainsAny(l[i:], "{[") {
			return true
		}
	}
	return false
}

func criLeavesAllowed(m map[string]any, path []string) bool {
	if len(m) == 0 {
		return false // an empty table says nothing a reviewed key needs
	}
	for k, v := range m {
		p := append(append([]string{}, path...), k)
		if sub, ok := v.(map[string]any); ok {
			if len(p) > 4 || !criLeavesAllowed(sub, p) {
				return false
			}
			continue
		}
		want, ok := criKeys[criKey(p)]
		if !ok {
			return false
		}
		switch want {
		case "bool":
			if _, ok := v.(bool); !ok {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// criKey writes a key path as the list above does: a part that holds a dot
// in double quotes.
func criKey(path []string) string {
	parts := make([]string, len(path))
	for i, s := range path {
		if strings.ContainsAny(s, `." `) {
			parts[i] = `"` + s + `"`
		} else {
			parts[i] = s
		}
	}
	return strings.Join(parts, ".")
}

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
