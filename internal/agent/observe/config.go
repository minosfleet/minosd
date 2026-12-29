package observe

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"

	"github.com/minosfleet/minosd/internal/agent/allowlist"
)

// ConfigKindPrefix starts the kind of an object that is a document of the
// machine configuration.
const ConfigKindPrefix = "config/"

// ErrConfigNotUnderstood is returned when this build's Talos machinery
// cannot decode a machine configuration, or it holds a document of a kind,
// or a field, no supported line has. The machinery's own error is
// dropped on purpose: it quotes the lines it could not decode.
var ErrConfigNotUnderstood = errors.New("observe: the machine configuration cannot be decoded by the Talos machinery of this build; nothing of it is sent")

// redactedText is what the machinery's redaction puts in place of a secret.
// The pipeline never looks for it: it compares each field before and after
// the redaction.
const redactedText = "REDACTED"

type takesNames struct{}

// TakeConfigNames marks a pass for a hub that takes kernel parameter names
// and registry hosts in clear in the configuration. Unmarked, a pass sends
// them as digests: a hub of an older release refuses them.
func TakeConfigNames(ctx context.Context) context.Context {
	return context.WithValue(ctx, takesNames{}, true)
}

// ConfigNamesTaken says whether TakeConfigNames marked the pass.
func ConfigNamesTaken(ctx context.Context) bool {
	v, _ := ctx.Value(takesNames{}).(bool)
	return v
}

// configPipeline turns the bytes of a machine configuration into objects.
// The order is fixed: the Talos machinery's redaction, then the allow-list,
// then digests for everything the allow-list does not let through in clear.
type configPipeline struct {
	list *allowlist.List
	key  *Key
	// names says that the hub takes the forms only a hub that says so takes
	// (allowlist.HubMustTake): kernel parameter names and registry hosts.
	// Without it those leave as digests.
	names bool
	// boundName is the name of the document being read when it leaves in
	// clear in a form only a hub that says so takes; "" otherwise. The
	// digests of the document's values are keyed on it.
	boundName string

	// The two steps that keep values in the cluster. They are fields so that
	// the marker test can show what leaves when one of them is missing; no
	// code outside the tests sets them.
	redact func(config.Provider) config.Provider
	decide func(p *configPipeline, objectKind, docKind string, leaf allowlist.ValueLeaf) Value
}

// ConfigObjects returns one object per document of the machine configuration
// in raw. list is the allow-list of the machine's Talos line, or nil when
// the line has none: then every value is a digest. names says that the hub
// takes kernel parameter names and registry hosts in clear; without it they
// are digests. On any error nothing of the configuration is returned.
func ConfigObjects(machine string, raw []byte, list *allowlist.List, key *Key, names bool) ([]Object, error) {
	if key == nil {
		return nil, errors.New("observe: no digest key; nothing is sent without one")
	}
	p := &configPipeline{list: list, key: key, names: names}
	return p.objects(machine, raw)
}

func (p *configPipeline) objects(machine string, raw []byte) (objects []Object, err error) {
	// A panic anywhere below (a type of the machinery that behaves in a way
	// this code did not foresee, as the 1.15 library cannot copy a YAML date
	// in an untyped field) must not leave half a result behind. The machine
	// answered: its configuration is not understood, not a failed read.
	defer func() {
		if recover() != nil {
			objects, err = nil, ErrConfigNotUnderstood
		}
	}()
	redact := p.redact
	if redact == nil {
		redact = func(c config.Provider) config.Provider { return c.RedactSecrets(redactedText) }
	}
	decide := p.decide
	if decide == nil {
		decide = (*configPipeline).allowListed
	}

	// The node has accepted this configuration; it is read here, not judged,
	// so the loader's validation is off. Decoding stays strict: an unknown
	// kind or field is an error.
	loaded, err := configloader.NewFromBytes(raw, configloader.WithNoValidation())
	if err != nil {
		return nil, ErrConfigNotUnderstood
	}
	for _, doc := range loaded.Documents() {
		if k := doc.Kind(); k != "" && !allowlist.DocumentKind(k) {
			// A kind of a Talos line no list of this build has: the
			// machinery may know it, minosd does not take it, and the
			// hub refuses every object of it. Nothing is sent, as of a
			// configuration a machinery of the supported lines could not
			// decode.
			return nil, ErrConfigNotUnderstood
		}
	}
	redacted := redact(loaded)
	before, after := loaded.Documents(), redacted.Documents()
	if len(before) != len(after) {
		return nil, errors.New("observe: the redacted configuration has another number of documents; nothing of it is sent")
	}

	objects = make([]Object, 0, len(after))
	for i, doc := range after {
		docKind := doc.Kind()
		if docKind == "" {
			docKind = allowlist.LegacyKind
		}
		if k := before[i].Kind(); k != doc.Kind() {
			return nil, errors.New("observe: the redacted configuration has its documents in another order; nothing of it is sent")
		}
		objectKind := ConfigKindPrefix + docKind

		// What each field held before the redaction, to compare with only,
		// and the document's name.
		original := map[string][]byte{}
		docName := ""
		err := allowlist.WalkValue(reflect.ValueOf(before[i]), func(l allowlist.ValueLeaf) {
			c, err := allowlist.Canonical(l.Shape, l.Value)
			if err != nil {
				c = nil
			}
			original[rawPath(l.Steps)] = c
			if l.Template == "name" && l.Shape == allowlist.ShapeString && docKind != allowlist.LegacyKind {
				docName = l.Value.String()
			}
		})
		if err != nil {
			return nil, errors.New("observe: a document of the configuration cannot be walked; nothing of it is sent")
		}

		p.boundName = p.clearName(docKind, docName)
		obj := Object{Machine: machine, Kind: objectKind}
		seen := map[string]bool{}
		unknown := false
		err = allowlist.WalkValue(reflect.ValueOf(doc), func(l allowlist.ValueLeaf) {
			rp := rawPath(l.Steps)
			seen[rp] = true
			unknown = unknown || !allowlist.KnownTemplate(docKind, l.Template)
			f := Field{Path: p.path(objectKind, l.Steps)}
			was, existed := original[rp]
			now, cerr := allowlist.Canonical(l.Shape, l.Value)
			switch {
			case !existed || was == nil || (cerr == nil && !bytes.Equal(was, now)):
				// The redaction made or changed this field: it is a secret.
				f.Value = Value{Kind: KindWithheld, Withheld: WithheldSecret}
			default:
				f.Value = decide(p, objectKind, docKind, l)
			}
			obj.Fields = append(obj.Fields, f)
		})
		if err != nil {
			return nil, errors.New("observe: a document of the configuration cannot be walked; nothing of it is sent")
		}
		// A field the redaction removed altogether is a secret as well.
		err = allowlist.WalkValue(reflect.ValueOf(before[i]), func(l allowlist.ValueLeaf) {
			unknown = unknown || !allowlist.KnownTemplate(docKind, l.Template)
			if !seen[rawPath(l.Steps)] {
				obj.Fields = append(obj.Fields, Field{Path: p.path(objectKind, l.Steps), Value: Value{Kind: KindWithheld, Withheld: WithheldSecret}})
			}
		})
		if err != nil {
			return nil, errors.New("observe: a document of the configuration cannot be walked; nothing of it is sent")
		}

		if unknown {
			// A field of a Talos line no list of this build has (one only
			// 1.15 knows, in a kind older lines have): the hub refuses
			// every path it has no list for, with the rest of the
			// cluster's report. Nothing of the configuration is sent.
			return nil, ErrConfigNotUnderstood
		}
		sort.SliceStable(obj.Fields, func(a, b int) bool { return obj.Fields[a].Path < obj.Fields[b].Path })
		if docKind != allowlist.LegacyKind {
			for _, f := range obj.Fields {
				if f.Path == "name" {
					obj.Name = f.Value
				}
			}
		}
		objects = append(objects, obj)
	}
	return objects, nil
}

// allowListed is the decision for one field that the redaction left as it
// was: clear when the list of the machine's line says so and the value has
// the form the list names, a digest in every other case.
func (p *configPipeline) allowListed(objectKind, docKind string, l allowlist.ValueLeaf) Value {
	if e, ok := p.list.Lookup(docKind, l.Template); ok && e.Class == allowlist.Clear && allowlist.ShapesAgree(e.Shape, l.Shape) && (p.names || !allowlist.HubMustTake(e.Format)) {
		if s, ok := allowlist.RenderAs(e.Format, e.Shape, l.Shape, l.Value); ok {
			return Value{Kind: KindClear, Clear: s}
		}
	}
	c, err := allowlist.Canonical(l.Shape, l.Value)
	if err != nil {
		return Value{Kind: KindWithheld, Withheld: WithheldUnreadable}
	}
	return p.key.Digest(objectKind, p.digestTemplate(objectKind, l), c)
}

// clearName is the document's name when it leaves in clear in a form that
// only a hub that says so takes (a registry mirror's host), else "".
func (p *configPipeline) clearName(docKind, name string) string {
	if !p.names || name == "" {
		return ""
	}
	e, ok := p.list.Lookup(docKind, "name")
	if !ok || e.Class != allowlist.Clear || !allowlist.HubMustTake(e.Format) || !allowlist.HasForm(e.Format, name) {
		return ""
	}
	return name
}

// digestTemplate is the template a value's digest is keyed on: the leaf's
// template path, with each map key that is sent in clear written into it.
// Two sysctls set to the same value then have different digests, so that
// a value shown beside one clear name tells nothing of the value beside
// another. Where every key is a digest, it is the template path itself.
func (p *configPipeline) digestTemplate(objectKind string, l allowlist.ValueLeaf) string {
	var b strings.Builder
	template, named := "", false
	for _, s := range l.Steps {
		switch {
		case s.IsIndex:
			template += "[]"
			b.WriteString("[]")
		case s.IsKey:
			ref := p.keyRef(objectKind, template+"{}"+allowlist.KeySuffix, s.Key)
			template += "{}"
			if strings.HasPrefix(ref, "=") {
				named = true
				b.WriteString("{" + ref + "}")
			} else {
				b.WriteString("{}")
			}
		default:
			if template != "" {
				template += "."
				b.WriteString(".")
			}
			template += s.Field
			b.WriteString(s.Field)
		}
	}
	if p.boundName != "" {
		// A document whose name leaves in clear: two such documents with
		// equal values have different digests, as two clear keys do.
		return "[" + p.boundName + "]" + b.String()
	}
	if !named {
		return l.Template
	}
	return b.String()
}

// rawPath names a leaf inside this process, to match a field before and
// after the redaction. It holds map keys as they are and is never sent.
func rawPath(steps []allowlist.Step) string {
	var b strings.Builder
	for _, s := range steps {
		switch {
		case s.IsIndex:
			b.WriteString("[" + strconv.Itoa(s.Index) + "]")
		case s.IsKey:
			b.WriteString("{" + strconv.Quote(s.Key) + "}")
		default:
			b.WriteString("." + strconv.Quote(s.Field))
		}
	}
	return b.String()
}

// path is the path of a field as it is sent. Field names come from the
// Talos types. The key of a map entry is the owner's text: it is shown as a
// digest, cut to 128 bits, unless the list allows that map's keys in clear
// ("{=...}") and the key has the form the list names.
func (p *configPipeline) path(objectKind string, steps []allowlist.Step) string {
	var b strings.Builder
	template := ""
	for _, s := range steps {
		switch {
		case s.IsIndex:
			template += "[]"
			b.WriteString("[" + strconv.Itoa(s.Index) + "]")
		case s.IsKey:
			keyTemplate := template + "{}" + allowlist.KeySuffix
			template += "{}"
			b.WriteString("{" + p.keyRef(objectKind, keyTemplate, s.Key) + "}")
		default:
			if template == "" {
				template = s.Field
			} else {
				template += "." + s.Field
				b.WriteString(".")
			}
			b.WriteString(s.Field)
		}
	}
	return b.String()
}

func (p *configPipeline) keyRef(objectKind, keyTemplate, key string) string {
	docKind := strings.TrimPrefix(objectKind, ConfigKindPrefix)
	kv := reflect.ValueOf(key)
	if e, ok := p.list.Lookup(docKind, keyTemplate); ok && e.Class == allowlist.Clear && e.Shape == allowlist.ShapeMapKey && (p.names || !allowlist.HubMustTake(e.Format)) {
		if s, ok := allowlist.Render(e.Format, allowlist.ShapeMapKey, kv); ok {
			return "=" + s
		}
	}
	d := p.key.Digest(objectKind, keyTemplate, []byte("s:"+key))
	return "#" + hex.EncodeToString(d.Digest[:16])
}
