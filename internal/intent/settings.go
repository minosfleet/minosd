package intent

import (
	"bytes"
	"cmp"
	"errors"
	"io"
	"regexp"
	"slices"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/agentdocs"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// The reasons CheckSettings gives.
const (
	// SettingsSecret: the text holds what Talos redacts, or a private key
	// anywhere (values, key names, comments).
	SettingsSecret = "secretInSettings"
	// SettingsIdentity: the text sets, replaces or removes the cluster's
	// identity (its CAs, id, name, endpoint, a machine's type): settings
	// never carry it, the base holds it as the cluster has it.
	SettingsIdentity = "identityInSettings"
	// SettingsUnreadable: the text is not settings, writes an image field
	// upgrades own, or the check refuses its values for another reason.
	SettingsUnreadable = "unreadable"
	// SettingsAgentDocument: the text adds, changes or removes a document
	// of a name kept for the minosd agent (agentdocs.Reserved), of any
	// kind: those documents are written only by the owner's own tools,
	// never through settings.
	SettingsAgentDocument = "agentDocument"
)

// ImagesOwned are the image fields settings never carry: the ones upgrades
// own (UpgradeOwned) and, since Talos 1.14, the installer's image in its
// own document.
func ImagesOwned(kind string) [][]string {
	out := UpgradeOwned(kind)
	if kind == "UnattendedInstallConfig" {
		out = append(out, []string{"installer", "image"})
	}
	return out
}

// IdentityFields are the fields of a document kind that hold the cluster's
// identity: settings never set, replace or remove them.
func IdentityFields(kind string) [][]string { return identityFields[docKind(kind)] }

// RedactedFields are the fields of a document kind that Talos redacts:
// settings hold no value there ("*" is any map key, a list adds no name).
func RedactedFields(kind string) [][]string { return redactedFields[docKind(kind)] }

// SettingsOwned are the fields settings never carry and an apply takes from
// the machine: the images (ImagesOwned), and what of the cluster's identity
// a machine may hold beside what the cluster's secrets bundle says: the
// authorities accepted besides the cluster's own (an owner's, or a
// rotation's), and the cluster's name, which a worker generated before
// Talos 1.8 does not hold. The documents
// KubeAPIServerCAConfig and KubeAggregatorCAConfig of 1.14 are not among
// them: a worker's acceptedCAs in the first are the cluster's own CA, the
// one it trusts the API server by, and it is held to the bundle.
func SettingsOwned(kind string) [][]string {
	out := ImagesOwned(kind)
	if docKind(kind) == "v1alpha1" {
		out = append(out, []string{"cluster", "clusterName"}, []string{"machine", "acceptedCAs"}, []string{"cluster", "acceptedCAs"})
	}
	return out
}

// WithoutIdentityNulls takes the identity's fields that hold a null out of
// a patch text of settings. Talos writes
// `cluster.etcd.ca: null` beside any etcd setting of a worker: it says
// nothing, and settings that name the identity are refused.
func WithoutIdentityNulls(text []byte) ([]byte, error) {
	dec := yaml.NewDecoder(bytes.NewReader(text))
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	changed := false
	for {
		var d map[string]any
		err := dec.Decode(&d)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		kind, _ := d["kind"].(string)
		for _, f := range identityFields[docKind(kind)] {
			changed = dropNull(d, f) || changed
		}
		if err := enc.Encode(d); err != nil {
			return nil, err
		}
	}
	if !changed {
		return text, nil
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// dropNull takes the null at the path of field names out of m.
func dropNull(m map[string]any, f []string) bool {
	v, ok := m[f[0]]
	if !ok {
		return false
	}
	if len(f) == 1 {
		if v == nil {
			delete(m, f[0])
		}
		return v == nil
	}
	next, ok := v.(map[string]any)
	if !ok || !dropNull(next, f[1:]) {
		return false
	}
	return true
}

// CheckSettings judges a settings text (talosbase's form: Talos patch
// documents with !replace and !remove) before anyone keeps it, and gives
// it in the form it judged: compiled and written again, so that nothing
// the check did not read (a comment, a layout) is kept. why is "" when it
// may be kept. The agent runs it before it sends settings, and the hub
// again on what it receives.
//
// A private key anywhere in the text is a secret, comments and key names
// included. The values are judged as the hub judges an intent's patches.
// A path of the identity or of SettingsOwned is refused wherever it is
// set, replaced or removed, and so is the removal of a whole document
// that holds the identity.
func CheckSettings(text string, redact Redaction) (judged, why string) {
	return checkSettings(text, redact, true)
}

// CheckSettingsOffline judges a settings text no hub keeps and no agent is
// given: the owner renders it on their own machine. It may set the identity
// and the fields of SettingsOwned; all else is CheckSettings, the secrets
// and the bounds included. why is "" when it may be rendered.
func CheckSettingsOffline(text string, redact Redaction) (why string) {
	_, why = checkSettings(text, redact, false)
	return why
}

// checkSettings is both; owned says to refuse the identity and SettingsOwned.
func checkSettings(text string, redact Redaction, owned bool) (judged, why string) {
	defer func() {
		if recover() != nil {
			judged, why = "", SettingsUnreadable
		}
	}()
	if HoldsKeyMaterial(text) {
		return "", SettingsSecret
	}
	if TooLarge(text) > 0 {
		return "", SettingsUnreadable
	}
	s, err := talosbase.Compile([]byte(text))
	if err != nil {
		return "", SettingsUnreadable
	}
	values, credentials, why := settingsPaths(s.Sets, owned)
	if why != "" {
		return "", why
	}
	if _, _, why := settingsPaths(s.Deletions, owned); why != "" {
		return "", why
	}
	// A document removed whole is its header alone: removals inside it
	// would be kept beside the directive, and written out with it.
	wholes, err := docIDs(s.Sets, true)
	if err != nil {
		return "", SettingsUnreadable
	}
	inside, err := docIDs(s.Deletions, false)
	if err != nil {
		return "", SettingsUnreadable
	}
	for id := range inside {
		if wholes[id] {
			return "", SettingsUnreadable
		}
	}
	for _, t := range []struct {
		text  []byte
		check func(string, Redaction) ([]Path, []Refusal)
	}{{values, CheckDetailedWith}, {credentials, CheckWholeDetailedWith}} {
		if len(t.text) == 0 {
			continue
		}
		_, refused := t.check(string(t.text), redact)
		for _, r := range refused {
			switch r.Part.Reason {
			case ReasonSecretField, ReasonRedactedPath, ReasonKeyMaterial:
				return "", SettingsSecret
			}
		}
		if len(refused) > 0 {
			return "", SettingsUnreadable
		}
	}
	out, err := talosbase.Text(s)
	if err != nil {
		return "", SettingsUnreadable
	}
	if HoldsKeyMaterial(string(out)) {
		return "", SettingsSecret
	}
	return string(out), ""
}

// settingsPaths walks a patch text of settings: it refuses what touches
// the identity or SettingsOwned, and gives the text without the documents
// removed whole, for the values' check (which takes no directive). Without
// owned it refuses neither. A document of a reserved name is refused
// either way, whatever it does: set, merged into, removed whole or a field
// removed inside it (in the text of the deletions).
func settingsPaths(text []byte, owned bool) (values, credentials []byte, why string) {
	dec := yaml.NewDecoder(bytes.NewReader(text))
	var kept, creds []map[string]any
	for {
		var d map[string]any
		err := dec.Decode(&d)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, SettingsUnreadable
		}
		if d == nil {
			continue
		}
		kind, _ := d["kind"].(string)
		if version, _ := d["apiVersion"].(string); !TalosDocument(kind, version) {
			return nil, nil, SettingsUnreadable
		}
		if name, ok := d["name"].(string); ok && agentdocs.Reserved(kind, name) {
			return nil, nil, SettingsAgentDocument
		}
		if d["$patch"] == "delete" {
			// A document removed whole: its header and the directive
			// alone, a kind in Talos's form, never the machine
			// configuration, one that holds the identity or one that
			// holds what Talos redacts.
			for k := range d {
				if k != "apiVersion" && k != "kind" && k != "name" && k != "$patch" {
					return nil, nil, SettingsUnreadable
				}
			}
			version, _ := d["apiVersion"].(string)
			name, named := d["name"]
			nameText, _ := name.(string)
			switch {
			case version != "v1alpha1", named && !nameForm.MatchString(nameText), tokenForm.MatchString(nameText):
				return nil, nil, SettingsUnreadable
			case !kindForm.MatchString(kind):
				return nil, nil, SettingsUnreadable
			case owned && len(identityFields[docKind(kind)]) > 0:
				return nil, nil, SettingsIdentity
			case len(redactedFields[docKind(kind)]) > 0:
				return nil, nil, SettingsSecret
			}
			continue
		}
		body := map[string]any{}
		for k, v := range d {
			if k != "apiVersion" && k != "kind" && k != "name" {
				body[k] = v
			}
		}
		if why := touches(kind, body, nil, owned); why != "" {
			return nil, nil, why
		}
		if why := keptPlaces(kind, body, nil); why != "" {
			return nil, nil, why
		}
		// The values' check is given the document without what is kept
		// (judged above); a document left with its header alone has
		// nothing to judge. A registry's credentials document, refused
		// whole in an intent, is judged as the whole form judges it: its
		// fields are Talos's, and a value Talos redacts is refused.
		v := withoutMarker(d).(map[string]any)
		if len(v) == len(d)-len(body) {
			continue
		}
		if secretDocuments[docKind(kind)] {
			creds = append(creds, v)
			continue
		}
		kept = append(kept, v)
	}
	values, err := streamOf(kept)
	if err != nil {
		return nil, nil, SettingsUnreadable
	}
	credentials, err = streamOf(creds)
	if err != nil {
		return nil, nil, SettingsUnreadable
	}
	return values, credentials, ""
}

func streamOf(ds []map[string]any) ([]byte, error) {
	var buf bytes.Buffer
	for i, d := range ds {
		if i > 0 {
			buf.WriteString("---\n")
		}
		b, err := talosbase.MarshalKeepingText(d)
		if err != nil {
			return nil, err
		}
		buf.Write(b)
	}
	return buf.Bytes(), nil
}

// graver is the reason said of a text that has both: a secret, then the
// identity, then any other, so that one text always gets one answer
// whatever order its maps are walked in.
func graver(a, b string) string {
	for _, why := range []string{SettingsSecret, SettingsIdentity} {
		if a == why || b == why {
			return why
		}
	}
	return cmp.Or(a, b)
}

// touches says whether a value at the path at sets, replaces or removes
// the identity or an owned field. A map is walked into, and an empty one
// changes nothing in a merge; at a leaf (a scalar, a list, or a `$patch:
// delete`) the path counts when it is one of those fields, lies inside
// one, or holds one. (A !replace of a map is also a deletion, judged
// there.) Without owned, only what Talos redacts is looked for.
func touches(kind string, v any, at []string, owned bool) string {
	if m, ok := v.(map[string]any); ok && m["$patch"] != "delete" {
		why := ""
		for k, c := range m {
			why = graver(why, touches(kind, c, append(slices.Clone(at), k), owned))
		}
		return why
	}
	if owned {
		for _, f := range identityFields[docKind(kind)] {
			if prefixOf(f, at) || prefixOf(at, f) {
				return SettingsIdentity
			}
		}
		for _, f := range SettingsOwned(kind) {
			if prefixOf(f, at) || prefixOf(at, f) {
				return SettingsUnreadable
			}
		}
	}
	if v == talosbase.Marker {
		// A value kept on the machine: keptPlaces judges where.
		return ""
	}
	// A field Talos redacts, or a path inside one, is never set, replaced
	// or removed by settings. (Its parents may be: a list of interfaces
	// replaced is the owner's, and its values are judged above.)
	for _, f := range redactedFields[docKind(kind)] {
		if prefixOf(f, at) {
			return SettingsSecret
		}
	}
	return ""
}

// keptPlaces refuses a value kept on the machine (Talos's marker, !kept in
// the text) anywhere but at a field Talos redacts, inside lists too; never
// at the identity. Lists add no name to the path, as in redactedFields.
func keptPlaces(kind string, v any, at []string) string {
	switch x := v.(type) {
	case map[string]any:
		why := ""
		for k, c := range x {
			why = graver(why, keptPlaces(kind, c, append(slices.Clone(at), k)))
		}
		return why
	case []any:
		for _, c := range x {
			if c == talosbase.Marker {
				return SettingsUnreadable
			}
			if why := keptPlaces(kind, c, at); why != "" {
				return why
			}
		}
	case string:
		if x != talosbase.Marker {
			return ""
		}
		for _, f := range identityFields[docKind(kind)] {
			if prefixOf(f, at) || prefixOf(at, f) {
				return SettingsIdentity
			}
		}
		for _, f := range bundleFields[docKind(kind)] {
			if match(f, at) {
				// The cluster's own secret is in its base: a machine keeps
				// no other one.
				return SettingsSecret
			}
		}
		for _, f := range redactedFields[docKind(kind)] {
			if match(f, at) {
				return ""
			}
		}
		return SettingsUnreadable
	}
	return ""
}

// withoutMarker is v without the values kept on the machine.
func withoutMarker(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, c := range x {
			if c != talosbase.Marker {
				out[k] = withoutMarker(c)
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, c := range x {
			out[i] = withoutMarker(c)
		}
		return out
	}
	return v
}

// bundleFields are the secrets Talos generates from the cluster's
// bundle, which every base holds: never kept on a machine, since a machine
// that holds another one is not of this cluster's settings.
var bundleFields = map[string][][]string{
	"v1alpha1": {
		{"machine", "token"},
		{"cluster", "token"},
		{"cluster", "secret"},
		{"cluster", "secretboxEncryptionSecret"},
	},
	"DiscoveryIdentityConfig": {{"clusterSecret"}},
	// Under contract 1.14 the bundle's secretbox secret lives here.
	"KubeEtcdEncryptionConfig": {{"config"}},
}

// TalosDocument says whether Talos has a document of this kind and version,
// in any line the hub knows. It is asked of every document: one of its
// header alone, one that only removes and one removed whole give the
// values' check nothing to judge, and a machine such a text reaches is
// never compared.
func TalosDocument(kind, version string) bool {
	if docKind(kind) == docKind("") {
		return true
	}
	_, known := kindsSince[kind]
	return known && version == "v1alpha1"
}

// docIDs gives the kind and name of each document of a patch text; with
// wholes, only of those removed whole.
func docIDs(text []byte, wholes bool) (map[string]bool, error) {
	out := map[string]bool{}
	dec := yaml.NewDecoder(bytes.NewReader(text))
	for {
		var d map[string]any
		err := dec.Decode(&d)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if d == nil || (wholes && d["$patch"] != "delete") {
			continue
		}
		kind, _ := d["kind"].(string)
		name, _ := d["name"].(string)
		out[docKind(kind)+"\x00"+name] = true
	}
}

// nameForm is a document's name as Talos documents carry them: a word, a
// host, an address, an interface; no space, no line, no control.
var nameForm = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@%+-]{0,252}$`)

// tokenForm is a bootstrap token's form, never a name of a removed
// document.
var tokenForm = regexp.MustCompile(`^[a-z0-9]{6}\.[a-z0-9]{16}$`)

// kindForm is a document kind as Talos names them.
var kindForm = regexp.MustCompile(`^[A-Z][A-Za-z0-9]{0,63}$`)

// prefixOf says whether p is a prefix of q, by field names; "*" on
// either side matches any name.
func prefixOf(p, q []string) bool {
	if len(p) > len(q) {
		return false
	}
	for i := range p {
		if p[i] != "*" && q[i] != "*" && p[i] != q[i] {
			return false
		}
	}
	return true
}
