package content

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/link/settingrule"
)

// The cluster's settings (internal/agent/observe/settings.go): an object per
// document of a machine's configuration, whose fields each name what their
// value is by type. internal/agent/observe has the same names, and a test
// there holds the two together.
const (
	SettingsKindPrefix = "settings/"
	WhatSettings       = "settings"
	// MaxSettingsFields is the most fields of one object of the settings;
	// the agent sends at most this many settings of a machine in all.
	MaxSettingsFields = 1024
)

// settingsDocs are the documents that have settings: those the manage
// mode's lists name, less a CRI fragment, which the agent leaves out (free
// text).
var settingsDocs = map[string]bool{"v1alpha1": true, "KubeNodeConfig": true}

var (
	reSettingKey       = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._/:-]{0,251}[A-Za-z0-9])?$`)
	reFieldName        = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,63}$`)
	reSettingKeyDigest = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// settingDigest are the kinds whose value is a digest; "secret" is
// withheld.
var settingDigest = map[string]bool{"text": true, "list": true}

// SettingKind says whether k is a kind of a setting the hub knows.
func SettingKind(k string) bool {
	return settingrule.ClearKind(k) || settingDigest[k] || k == "secret"
}

// SettingPath parses the path of a setting: field names joined by ".", and
// a map key as "{=name}" or "{#digest}". It returns the names as the
// manage mode's lists match them (a key in digest form as "#" and its
// digest, which no list names).
func SettingPath(path string) ([]string, bool) {
	var out []string
	rest := path
	first := true
	for rest != "" {
		switch {
		case strings.HasPrefix(rest, "{"):
			end := strings.IndexByte(rest, '}')
			if end < 0 || first {
				return nil, false
			}
			inner := rest[1:end]
			switch {
			case strings.HasPrefix(inner, "=") && reSettingKey.MatchString(inner[1:]):
				out = append(out, inner[1:])
			case strings.HasPrefix(inner, "#") && reSettingKeyDigest.MatchString(inner[1:]):
				out = append(out, inner)
			default:
				return nil, false
			}
			rest = rest[end+1:]
		default:
			if !first {
				if !strings.HasPrefix(rest, ".") {
					return nil, false
				}
				rest = rest[1:]
			}
			end := strings.IndexAny(rest, ".{")
			if end < 0 {
				end = len(rest)
			}
			if !reFieldName.MatchString(rest[:end]) {
				return nil, false
			}
			out = append(out, rest[:end])
			rest = rest[end:]
		}
		first = false
	}
	return out, len(out) > 0
}

// settable says whether any line the manage mode manages may change the
// value at names of a document of docKind, or an agent of an earlier
// release may report it as a setting: the hub keeps taking what released
// agents send (a registry's configuration, pods, log destinations, the
// kubelet's extra and credential provider configuration were settings
// before the owner's free text was kept and no longer applied).
func settable(docKind string, names []string) bool {
	for _, n := range livelist.LineNames {
		if l, ok := livelist.Named(n); ok && (l.Settable(docKind, names) || l.ReportedByEarlierAgents(docKind, names)) {
			return true
		}
	}
	return false
}

// checkSettings holds an object of the settings to its rules.
func checkSettings(where string, o *linkv1alpha1.ObservedObject) error {
	docKind := strings.TrimPrefix(o.GetKind(), SettingsKindPrefix)
	if !settingsDocs[docKind] {
		return refused("%s: settings of a document the hub does not know", where)
	}
	if o.GetName() != nil {
		return refused("%s: a name on a kind that has none", where)
	}
	if len(o.GetFields()) > MaxSettingsFields {
		return refused("%s: more than %d settings", where, MaxSettingsFields)
	}
	last := ""
	for j, f := range o.GetFields() {
		where := fmt.Sprintf("%s, field %d", where, j)
		path := f.GetPath()
		if path == "" || len(path) > MaxPathBytes {
			return refused("%s: a path that is empty or longer than %d bytes", where, MaxPathBytes)
		}
		if j > 0 && path <= last {
			return refused("%s: the fields of an object are not sorted by path, or a path stands twice", where)
		}
		last = path
		names, ok := SettingPath(path)
		if !ok {
			return refused("%s: a path that is not in the form of a setting", where)
		}
		if hasKeyMaterial(path) {
			return refused("%s: a path that has the form of key material", where)
		}
		if !settable(docKind, names) {
			return refused("%s: a path the manage mode may not change on any line", where)
		}
		kind := f.GetSetting()
		if !SettingKind(kind) {
			return refused("%s: a kind of setting the hub does not know", where)
		}
		switch v := f.GetValue().GetForm().(type) {
		case *linkv1alpha1.ObservedValue_Clear:
			if rule := settingrule.ClearSettingRefusal(docKind, path, kind, v.Clear); rule != "" {
				return refused("%s: %s", where, rule)
			}
		case *linkv1alpha1.ObservedValue_Digest:
			if !settingDigest[kind] || len(v.Digest) != 32 {
				return refused("%s: a digest of a kind that is not one, or not of 32 bytes", where)
			}
		case *linkv1alpha1.ObservedValue_Withheld:
			switch {
			case v.Withheld == linkv1alpha1.Withheld_WITHHELD_SECRET && kind == "secret":
			case v.Withheld == linkv1alpha1.Withheld_WITHHELD_UNREADABLE && settingDigest[kind]:
			default:
				return refused("%s: a withheld value that does not go with its kind", where)
			}
		default:
			return refused("%s: a value that is neither clear, a digest nor withheld", where)
		}
	}
	return nil
}
