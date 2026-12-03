package intent

import (
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// criFragmentKind is the Talos 1.14 document whose content is a containerd
// configuration fragment, merged into the CRI's configuration on the node.
const criFragmentKind = "CRICustomizationConfig"

// criKeys are the keys a CRI fragment may set, each with the type its value
// must have (ADR 0099). A fragment is containerd's configuration: it can carry
// registry credentials and Authorization headers by design, and redefine
// containerd itself (stream processors, runtimes, imports), so it is not
// judged as text that might hold a key: every key it sets must be on this
// reviewed list, and nothing else may stand in it. A key joins the list on
// review, as a path of the agent's allow-list does, and after a trial on a
// stand: the manage mode applies what this list admits.
var criKeys = map[string]string{
	// The setting Spegel documents for Talos: keep unpacked layers.
	`plugins."io.containerd.cri.v1.images".discard_unpacked_layers`: "bool",
}

// maxCRIFragment bounds the text that is parsed: a reviewed fragment is a
// few lines.
const maxCRIFragment = 4096

// criFragmentAllowed reports whether a CRI fragment sets only reviewed keys
// with values of their types. A text that does not parse, is longer than
// maxCRIFragment, holds a comment, holds an array or an inline table where a value stands,
// or sets any other key is not.
func criFragmentAllowed(text string) bool {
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
