package apiserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/link/content"
)

// A report is what an agent sent, and an agent runs in somebody else's
// cluster: the hub does not take its word for anything. Which values leave a
// cluster in clear is decided by the agent, from its list of field paths
// that hold no secret. The hub cannot repeat that decision, and does not
// rely on it either. Before anything of a report is written:
//
//   - its size is bounded, in numbers of items and in bytes;
//   - every observed value must be exactly a clear value or a digest of the
//     contract, with no member besides;
//   - a value in clear is refused at a field path that names a secret, and
//     anywhere when it has the form of key material;
//   - no text anywhere in the report may have the form of key material.
//
// A report that fails any of these is refused whole, and nothing of it is
// written. This is a net under the agent's own rule, not a replacement of
// it: a secret in clear that neither sits at a path named like a secret nor
// looks like a key is not recognised here.

// ErrReportRefused is returned for a report the hub does not take. The error
// that wraps it says which rule and where, and never repeats a value.
var ErrReportRefused = errors.New("report refused")

// What one report may carry, and how many changes are kept of one cluster.
const (
	MaxReportMachines    = 5000
	MaxReportChanges     = 1000
	maxReportConditions  = 20000
	maxReportEtcdMembers = 64
	maxReportBytes       = 16 << 20

	// MaxChangesKept is how many changes the hub keeps of one cluster; when
	// a report takes it over that, the oldest are deleted.
	MaxChangesKept = 10000

	maxPathBytes  = 512
	maxClearBytes = 512
	maxTextBytes  = 1024
)

func refused(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrReportRefused}, args...)...)
}

// keyMaterial are the forms of key material the hub recognises in a text: a
// PEM block, and the base64 text of one, which is how a Talos machine
// configuration keeps its keys and certificates.
var keyMaterial = [][]byte{[]byte("-----BEGIN"), []byte("LS0tLS1CRUdJTi")}

func hasKeyMaterial(b []byte) bool {
	for _, form := range keyMaterial {
		if bytes.Contains(b, form) {
			return true
		}
	}
	return false
}

// secretField are the endings of the name of a field that holds a secret in
// a machine configuration: machine.ca.key, cluster.token, cluster.secret,
// cluster.aescbcEncryptionSecret, ...auth.password, ...static.passphrase.
var secretField = []string{"key", "token", "secret", "password", "passphrase"}

// namesSecret reports whether a field path ends in a field named like a
// secret. Only the last field counts: what is under "keys[0]" need not be a
// key, and a path is refused for what its value is.
func namesSecret(path string) bool {
	last := path[strings.LastIndexByte(path, '.')+1:]
	if i := strings.IndexByte(last, '['); i >= 0 {
		last = last[:i]
	}
	last = strings.ToLower(last)
	for _, ending := range secretField {
		if strings.HasSuffix(last, ending) {
			return true
		}
	}
	return false
}

var digestHex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// secretNamed are the paths that hold a value in clear although their
// last name ends like that of a secret: the bond setting adUserPortKey, a
// number of 16 bits of the link aggregation protocol, in its own document
// and in the legacy one. They are the paths of the two entries that the
// link's check exempts (internal/link/content), as the API names them.
var secretNamed = regexp.MustCompile(`^(BondConfig(\[[^\]]*\])?\.adUserPortKey|machine\.network\.interfaces\[[0-9]+\]\.bond\.adUserPortKey)$`)

// strict decodes doc into v and refuses a member v does not have.
func strict(doc []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// checkValue refuses an observed value that is not exactly one of the two
// the contract has, and a clear value where a secret would be. where names
// the place for the refusal; it holds no value of the report.
func checkValue(where, path string, v *server.ObservedValue) error {
	if v == nil {
		return nil
	}
	doc, err := v.MarshalJSON()
	if err != nil || len(doc) == 0 {
		return refused("%s: a value that cannot be read", where)
	}
	var kind struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(doc, &kind); err != nil {
		return refused("%s: a value that cannot be read", where)
	}
	switch kind.Kind {
	case string(server.Clear):
		var clear server.ClearValue
		if err := strict(doc, &clear); err != nil {
			return refused("%s: a clear value with more than its text", where)
		}
		if namesSecret(path) && !secretNamed.MatchString(path) {
			return refused("%s: a value in clear at a field path that names a secret", where)
		}
		if len(clear.Text) > maxClearBytes {
			return refused("%s: a value in clear of more than %d bytes", where, maxClearBytes)
		}
		if hasKeyMaterial([]byte(clear.Text)) {
			return refused("%s: a value in clear that has the form of key material", where)
		}
	case string(server.DigestValueKindDigest):
		var digest server.DigestValue
		if err := strict(doc, &digest); err != nil {
			return refused("%s: a digest with more than its algorithm and its digits", where)
		}
		if !digest.Digest.Algorithm.Valid() || !digestHex.MatchString(digest.Digest.Hex) {
			return refused("%s: a digest of an unknown algorithm, or not 64 hexadecimal digits", where)
		}
	default:
		return refused("%s: a value that is neither clear nor a digest", where)
	}
	return nil
}

func checkPath(where, path string) error {
	if path == "" || len(path) > maxPathBytes {
		return refused("%s: a field path that is empty or longer than %d bytes", where, maxPathBytes)
	}
	return nil
}

// checkTexts refuses a text of the report that is too long or has the form
// of key material, wherever it is: a hostname, a message, the name of a
// member. v is the JSON form of a part of the report.
func checkTexts(where string, v any) error {
	text := func(s string) error {
		if len(s) > maxTextBytes {
			return refused("%s: a text of more than %d bytes", where, maxTextBytes)
		}
		if hasKeyMaterial([]byte(s)) {
			return refused("%s: a text that has the form of key material", where)
		}
		return nil
	}
	switch v := v.(type) {
	case string:
		return text(v)
	case []any:
		for _, item := range v {
			if err := checkTexts(where, item); err != nil {
				return err
			}
		}
	case map[string]any:
		for name, member := range v {
			if err := text(name); err != nil {
				return err
			}
			if err := checkTexts(where, member); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkObservation decides whether a report is taken. It returns nil or an
// error that wraps ErrReportRefused.
func checkObservation(o Observation) error {
	for what, n := range map[string][2]int{
		"machines":          {len(o.Machines), MaxReportMachines},
		"changes":           {len(o.Changes), MaxReportChanges},
		"health conditions": {len(o.Health.Conditions), maxReportConditions},
		"etcd members":      {len(o.Health.EtcdMembers), maxReportEtcdMembers},
	} {
		if n[0] > n[1] {
			return refused("%d %s, and a report carries at most %d", n[0], what, n[1])
		}
	}
	// The agent's version is shown as it is stored: a version and nothing
	// else.
	if o.AgentVersion != "" && !content.IsVersion(o.AgentVersion) {
		return refused("the agent's version does not have the form of a version")
	}
	for i, c := range o.Changes {
		where := fmt.Sprintf("change %d", i)
		if err := checkPath(where, c.Path); err != nil {
			return err
		}
		if err := checkValue(where, c.Path, c.Before); err != nil {
			return err
		}
		if err := checkValue(where, c.Path, c.After); err != nil {
			return err
		}
	}
	// Everything else of the report is text of the cluster: names,
	// addresses, versions, the messages of conditions. It is read once more
	// in the form it would be stored in.
	doc, err := json.Marshal(o)
	if err != nil {
		return refused("the report cannot be written as JSON")
	}
	if len(doc) > maxReportBytes {
		return fmt.Errorf("%w: the report is larger than %d bytes", ErrViewTooLarge, maxReportBytes)
	}
	var tree any
	if err := json.Unmarshal(doc, &tree); err != nil {
		return refused("the report cannot be read as JSON")
	}
	if err := checkTexts("the report", tree); err != nil {
		return err
	}
	// The same once more over the whole document, should the walk above
	// ever miss a member.
	if hasKeyMaterial(doc) {
		return refused("the report holds a text that has the form of key material")
	}
	return nil
}
