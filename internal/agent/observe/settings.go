package observe

import (
	"bytes"
	"encoding/hex"
	"errors"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"

	"github.com/minosfleet/minosd/internal/agent/allowlist"
	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/link/settingrule"
)

// The cluster's settings are the fields of a machine's configuration that
// the manage mode may change on its Talos line (package livelist): for each
// one that is set, its path, what it is by type, and its value only when the
// type alone says that no secret can be in it. Every other value leaves as a
// keyed digest, as everything else of the configuration does, so that the
// hub can tell "same" from "differs" across machines and cannot tell what a
// value is.
//
// The step order is that of the configuration's objects: the Talos
// machinery's redaction first, then the decision per value. A value that
// the redaction changed or removed leaves as withheld, with no digest.

// SettingsKindPrefix starts the kind of an object that holds the settings of
// one document of a machine's configuration.
const SettingsKindPrefix = "settings/"

// WhatSettings names the settings in a Problem.
const WhatSettings = "settings"

// MaxSettings is the most settings one machine sends; the rest are left out
// and said with a ProblemTooMany.
const MaxSettings = 1024

// maxSettingClear is the longest value of a setting sent in clear; a longer
// one leaves as a digest.
const maxSettingClear = 253

// maxSettingPath is the longest path of a setting; a longer one is left out
// as one of too many.
const maxSettingPath = 512

// What a setting is by type: the closed list the hub checks against. Only
// the first eight carry a value in clear.
const (
	SettingBool     = "bool"
	SettingNumber   = "number"
	SettingEnum     = "enum"
	SettingDuration = "duration"
	SettingAddress  = "address"
	SettingPrefix   = "prefix"
	// SettingLabel and SettingTaint are a Kubernetes node label's and
	// taint's value, which any reader of the Node object reads.
	SettingLabel = "label"
	SettingTaint = "taint"
	// SettingText is any other value: a string, a file, a free-form
	// subtree. It leaves as a digest.
	SettingText = "text"
	// SettingList is a whole list, whatever it holds: one digest of all its
	// entries. A list is changed whole, and its entries have no names.
	SettingList = "list"
	// SettingSecret is a value the redaction changed: withheld, no digest.
	SettingSecret = "secret"
)

// ErrLineNotManaged is returned for a machine whose Talos line the manage
// mode does not manage: it has no settings.
var ErrLineNotManaged = errors.New("observe: the machine's Talos line has no list of settings")

var (
	// reSettingKey is the form of a map key sent in clear in a setting's
	// path: a name, as Kubernetes labels, flags, sysctls and host names
	// are. Any other key is sent as a digest.
	reSettingKey = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._/:-]{0,251}[A-Za-z0-9])?$`)
	// reLabelValue is the form of a Kubernetes label value.
	reLabelValue = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9._-]{0,61}[A-Za-z0-9])?)?$`)
	// reTaintValue is the form of a node taint as Talos takes it: a label
	// value and an effect.
	reTaintValue = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9._-]{0,61}[A-Za-z0-9])?)?:(NoSchedule|PreferNoSchedule|NoExecute)$`)
)

// labelMaps and taintMaps are the templates of the maps whose values are a
// node's labels and taints.
var (
	labelMaps = map[[2]string]bool{{allowlist.LegacyKind, "machine.nodeLabels{}"}: true, {"KubeNodeConfig", "labels{}"}: true}
	taintMaps = map[[2]string]bool{{allowlist.LegacyKind, "machine.nodeTaints{}"}: true, {"KubeNodeConfig", "taints{}"}: true}
)

// settingsPipeline holds what one machine's settings are made with.
type settingsPipeline struct {
	line livelist.Line
	list *allowlist.List
	key  *Key
	// redact is a field so that the leak test can show what leaves without
	// it; no code outside the tests sets it.
	redact func(config.Provider) config.Provider
	// decide is a field for the same reason.
	decide func(p *settingsPipeline, docKind, objectKind, path string, u *unit) (string, Value)
}

// unit is one setting while it is gathered: a leaf, or a whole list.
type unit struct {
	steps  []allowlist.Step
	isList bool
	secret bool
	leaves []allowlist.ValueLeaf
}

// SettingsObjects returns the settings of a machine's configuration raw,
// one object per document that has any. tag is the machine's Talos
// version; list is the allow-list of its line (for the form of addresses).
// tooMany says that some settings were left out. On any error nothing is
// returned.
func SettingsObjects(machine string, raw []byte, tag string, list *allowlist.List, key *Key) (objects []Object, tooMany bool, err error) {
	if key == nil {
		return nil, false, errors.New("observe: no digest key; nothing is sent without one")
	}
	line, ok := livelist.For(tag)
	if !ok {
		return nil, false, ErrLineNotManaged
	}
	p := &settingsPipeline{line: line, list: list, key: key}
	return p.objects(machine, raw)
}

func (p *settingsPipeline) objects(machine string, raw []byte) (objects []Object, tooMany bool, err error) {
	defer func() {
		if recover() != nil {
			// As of the configuration: the machine answered, and the
			// library could not handle what it holds.
			objects, tooMany, err = nil, false, ErrConfigNotUnderstood
		}
	}()
	redact := p.redact
	if redact == nil {
		redact = func(c config.Provider) config.Provider { return c.RedactSecrets(redactedText) }
	}
	decide := p.decide
	if decide == nil {
		decide = (*settingsPipeline).byType
	}
	loaded, err := configloader.NewFromBytes(raw, configloader.WithNoValidation())
	if err != nil {
		return nil, false, ErrConfigNotUnderstood
	}
	redacted := redact(loaded)
	before, after := loaded.Documents(), redacted.Documents()
	if len(before) != len(after) {
		return nil, false, errors.New("observe: the redacted configuration has another number of documents; nothing of it is sent")
	}
	fail := errors.New("observe: a document of the configuration cannot be walked; nothing of it is sent")
	count := 0
	kinds := map[string]bool{}
	for i, doc := range after {
		docKind := doc.Kind()
		if docKind == "" {
			docKind = allowlist.LegacyKind
		}
		if before[i].Kind() != doc.Kind() {
			return nil, false, errors.New("observe: the redacted configuration has its documents in another order; nothing of it is sent")
		}
		original := map[string][]byte{}
		if err := allowlist.WalkValue(reflect.ValueOf(before[i]), func(l allowlist.ValueLeaf) {
			c, err := allowlist.Canonical(l.Shape, l.Value)
			if err != nil {
				c = nil
			}
			original[rawPath(l.Steps)] = c
		}); err != nil {
			return nil, false, fail
		}

		units := map[string]*unit{}
		var order []string
		take := func(l allowlist.ValueLeaf, secret bool) {
			steps, isList := unitSteps(l.Steps)
			if !p.line.Settable(docKind, names(steps)) || notSettings[docKind] {
				return
			}
			k := rawPath(steps)
			u, ok := units[k]
			if !ok {
				u = &unit{steps: steps, isList: isList}
				units[k] = u
				order = append(order, k)
			}
			u.secret = u.secret || secret
			u.leaves = append(u.leaves, l)
		}
		seen := map[string]bool{}
		if err := allowlist.WalkValue(reflect.ValueOf(doc), func(l allowlist.ValueLeaf) {
			rp := rawPath(l.Steps)
			seen[rp] = true
			was, existed := original[rp]
			now, cerr := allowlist.Canonical(l.Shape, l.Value)
			take(l, !existed || was == nil || cerr != nil || !bytes.Equal(was, now))
		}); err != nil {
			return nil, false, fail
		}
		// A field the redaction removed is a secret as well.
		if err := allowlist.WalkValue(reflect.ValueOf(before[i]), func(l allowlist.ValueLeaf) {
			if !seen[rawPath(l.Steps)] {
				take(l, true)
			}
		}); err != nil {
			return nil, false, fail
		}
		if len(order) == 0 {
			continue
		}
		if kinds[docKind] {
			// The documents of the lists exist once in a configuration; two
			// of one kind would be two objects of one name.
			return nil, false, errors.New("observe: a document with settings stands twice in the configuration; nothing of it is sent")
		}
		kinds[docKind] = true

		objectKind := SettingsKindPrefix + docKind
		obj := Object{Machine: machine, Kind: objectKind}
		paths := map[string]bool{}
		for _, k := range order {
			u := units[k]
			path := p.path(objectKind, u.steps)
			if len(path) > maxSettingPath || paths[path] || count >= MaxSettings {
				tooMany = true
				continue
			}
			setting, v := decide(p, docKind, objectKind, path, u)
			paths[path] = true
			obj.Fields = append(obj.Fields, Field{Path: path, Value: v, Setting: setting})
			count++
		}
		sort.SliceStable(obj.Fields, func(a, b int) bool { return obj.Fields[a].Path < obj.Fields[b].Path })
		objects = append(objects, obj)
	}
	return objects, tooMany, nil
}

// unitSteps cuts the steps of a leaf at its first list: a list is one
// setting.
func unitSteps(steps []allowlist.Step) ([]allowlist.Step, bool) {
	for i, s := range steps {
		if s.IsIndex {
			return steps[:i], true
		}
	}
	return steps, false
}

// names are the field names and map keys of steps, as the lists name paths.
func names(steps []allowlist.Step) []string {
	out := make([]string, 0, len(steps))
	for _, s := range steps {
		if s.IsKey {
			out = append(out, s.Key)
		} else {
			out = append(out, s.Field)
		}
	}
	return out
}

// path is a setting's path as it is sent: field names, and a map key in
// clear as "{=key}" when it has the form of a name, else "{#...}", its
// digest cut to 128 bits.
func (p *settingsPipeline) path(objectKind string, steps []allowlist.Step) string {
	var b strings.Builder
	template := ""
	for i, s := range steps {
		switch {
		case s.IsKey:
			template += "{}"
			if reSettingKey.MatchString(s.Key) && !settingrule.HasKeyMaterial(s.Key) {
				b.WriteString("{=" + s.Key + "}")
			} else {
				d := p.key.Digest(objectKind, template+allowlist.KeySuffix, []byte("s:"+s.Key))
				b.WriteString("{#" + hex.EncodeToString(d.Digest[:16]) + "}")
			}
		default:
			if i > 0 {
				b.WriteString(".")
				template += "."
			}
			template += s.Field
			b.WriteString(s.Field)
		}
	}
	return b.String()
}

// template is the template path of a leaf's steps: "{}" for a map entry.
func template(steps []allowlist.Step) string {
	var b strings.Builder
	for i, s := range steps {
		switch {
		case s.IsIndex:
			b.WriteString("[]")
		case s.IsKey:
			b.WriteString("{}")
		default:
			if i > 0 {
				b.WriteString(".")
			}
			b.WriteString(s.Field)
		}
	}
	return b.String()
}

// byType decides one setting: a value in clear only when its type, or the
// reviewed form of an address at its place, says no secret can be in it.
func (p *settingsPipeline) byType(docKind, objectKind, path string, u *unit) (string, Value) {
	if u.secret {
		return SettingSecret, Value{Kind: KindWithheld, Withheld: WithheldSecret}
	}
	if u.isList || len(u.leaves) != 1 {
		return SettingList, p.digestOf(objectKind, path, u)
	}
	l := u.leaves[0]
	clear := func(setting string, f allowlist.Format) (string, Value, bool) {
		s, ok := allowlist.Render(f, l.Shape, l.Value)
		if !ok {
			return "", Value{}, false
		}
		return setting, Value{Kind: KindClear, Clear: s}, true
	}
	var (
		setting string
		v       Value
		ok      bool
	)
	switch l.Shape {
	case allowlist.ShapeBool:
		setting, v, ok = clear(SettingBool, allowlist.FormatBool)
	case allowlist.ShapeInt:
		setting, v, ok = clear(SettingNumber, allowlist.FormatInt)
	case allowlist.ShapeUint:
		setting, v, ok = clear(SettingNumber, allowlist.FormatUint)
	case allowlist.ShapeFloat:
		setting, v, ok = clear(SettingNumber, allowlist.FormatFloat)
	case allowlist.ShapeDuration:
		setting, v, ok = clear(SettingDuration, allowlist.FormatDuration)
	case allowlist.ShapeEnum:
		setting, v, ok = clear(SettingEnum, allowlist.FormatEnum)
	case allowlist.ShapeString, allowlist.ShapeCustom:
		t := template(l.Steps)
		k := [2]string{docKind, t}
		switch {
		case labelMaps[k] && l.Shape == allowlist.ShapeString && reLabelValue.MatchString(l.Value.String()):
			setting, v, ok = SettingLabel, Value{Kind: KindClear, Clear: l.Value.String()}, true
		case taintMaps[k] && l.Shape == allowlist.ShapeString && reTaintValue.MatchString(l.Value.String()):
			setting, v, ok = SettingTaint, Value{Kind: KindClear, Clear: l.Value.String()}, true
		default:
			// A string is an address, a prefix or a word of Talos's own only
			// where the reviewed list names that form, and only when it has
			// it.
			if e, found := p.list.Lookup(docKind, t); found && e.Class == allowlist.Clear && e.Shape == l.Shape {
				switch e.Format {
				case allowlist.FormatIP, allowlist.FormatAddr:
					setting, v, ok = clear(SettingAddress, e.Format)
				case allowlist.FormatCIDR, allowlist.FormatPrefix:
					setting, v, ok = clear(SettingPrefix, e.Format)
				case allowlist.FormatKeyword:
					setting, v, ok = clear(SettingEnum, e.Format)
				}
			}
		}
	}
	// The hub's own rule of a value in clear at its place decides last: a
	// value it would refuse, key material among them, leaves as a digest.
	if ok && len(v.Clear) <= maxSettingClear && settingrule.ClearSettingRefusal(docKind, path, setting, v.Clear) == "" {
		return setting, v
	}
	return SettingText, p.digestOf(objectKind, path, u)
}

// digestOf is the keyed digest of a setting's whole value, under its sent
// path: equal values at one path of two machines give one digest.
func (p *settingsPipeline) digestOf(objectKind, path string, u *unit) Value {
	var b []byte
	for _, l := range u.leaves {
		c, err := allowlist.Canonical(l.Shape, l.Value)
		if err != nil {
			return Value{Kind: KindWithheld, Withheld: WithheldUnreadable}
		}
		rel := rawPath(l.Steps[len(u.steps):])
		b = strconv.AppendInt(b, int64(len(rel)), 10)
		b = append(b, ':')
		b = append(b, rel...)
		b = strconv.AppendInt(b, int64(len(c)), 10)
		b = append(b, ':')
		b = append(b, c...)
	}
	return p.key.Digest(objectKind, path, b)
}

// WithoutSettings is s without the settings, for a hub that does not take
// them.
func WithoutSettings(s Snapshot) Snapshot {
	out := Snapshot{KeyGen: s.KeyGen}
	for _, o := range s.Objects {
		if !strings.HasPrefix(o.Kind, SettingsKindPrefix) {
			out.Objects = append(out.Objects, o)
		}
	}
	for _, pr := range s.Problems {
		if pr.What != WhatSettings {
			out.Problems = append(out.Problems, pr)
		}
	}
	return out
}

// notSettings are documents the manage mode may change that the settings
// leave out: a CRI fragment is free text the hub would show only as "set",
// and a hub that does not know the document refuses the whole snapshot.
var notSettings = map[string]bool{"CRICustomizationConfig": true}
