// Package settingrule is the rule of a value of the cluster's settings in
// clear: which kinds may stand in clear, in which form and at which place.
// The agent asks it before it sends a value in clear, and the hub's check of
// a chunk (package content) refuses a chunk for the same rule. It imports
// nothing but the standard library, so that the agent's reads link it.
package settingrule

import (
	"bytes"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	reNumber = regexp.MustCompile(`^-?[0-9]{1,20}(\.[0-9]{1,20})?([eE][-+]?[0-9]{1,3})?$`)
	// One word: no space, so that a sentence is never an enum.
	reEnumWord   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:+/-]{0,63}$`)
	reLabelValue = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9._-]{0,61}[A-Za-z0-9])?)?$`)
	reTaintValue = regexp.MustCompile(`^([A-Za-z0-9]([A-Za-z0-9._-]{0,61}[A-Za-z0-9])?)?:(NoSchedule|PreferNoSchedule|NoExecute)$`)
)

// settingClear are the kinds of a setting whose value stands in clear, each
// with the form it must have.
var settingClear = map[string]func(string) bool{
	"bool":   func(s string) bool { return s == "true" || s == "false" },
	"number": func(s string) bool { _, err := strconv.ParseFloat(s, 64); return err == nil && reNumber.MatchString(s) },
	"enum":   reEnumWord.MatchString,
	"duration": func(s string) bool {
		_, err := time.ParseDuration(s)
		return err == nil && len(s) <= 32
	},
	"address": func(s string) bool {
		a, err := netip.ParseAddr(s)
		return err == nil && a.Zone() == "" && a.String() == s
	},
	"prefix": func(s string) bool {
		p, err := netip.ParsePrefix(s)
		return err == nil && p.String() == s
	},
	"label": reLabelValue.MatchString,
	"taint": reTaintValue.MatchString,
}

// ClearKind says whether a value of kind k stands in clear.
func ClearKind(k string) bool { return settingClear[k] != nil }

// keyMaterial are the forms of key material: a PEM block, and the base64
// text of one. Package content holds the same two, and a test there holds
// the two together.
var keyMaterial = [][]byte{[]byte("-----BEGIN"), []byte("LS0tLS1CRUdJTi")}

// HasKeyMaterial reports whether a text has the form of key material.
func HasKeyMaterial(s string) bool {
	for _, form := range keyMaterial {
		if bytes.Contains([]byte(s), form) {
			return true
		}
	}
	return false
}

// secretName are the endings of the name of a field that holds a secret,
// as package content has them.
var secretName = []string{"key", "token", "secret", "password", "passphrase"}

// NamesSecret says whether a field's name ends as one that holds a secret.
func NamesSecret(field string) bool {
	field = strings.ToLower(field)
	for _, ending := range secretName {
		if strings.HasSuffix(field, ending) {
			return true
		}
	}
	return false
}

// The places of a node's labels and taints: one key directly under their
// maps. Only there is a value of the kind label or taint, and nothing else
// stands in clear there.
var (
	labelPlace = map[string]*regexp.Regexp{
		"v1alpha1":       regexp.MustCompile(`^machine\.nodeLabels\{=[^}]+\}$`),
		"KubeNodeConfig": regexp.MustCompile(`^labels\{=[^}]+\}$`),
	}
	taintPlace = map[string]*regexp.Regexp{
		"v1alpha1":       regexp.MustCompile(`^machine\.nodeTaints\{=[^}]+\}$`),
		"KubeNodeConfig": regexp.MustCompile(`^taints\{=[^}]+\}$`),
	}
	reKeyStep = regexp.MustCompile(`\{[^}]*\}`)
)

// NodeLabelOrTaint says whether a value at a field of a document is a node's
// label or taint and is written in Kubernetes' form of one.
func NodeLabelOrTaint(docKind string, names []string, v string) bool {
	if docKind == "v1alpha1" && len(names) > 0 && names[0] == "machine" {
		names = names[1:]
	} else if docKind != "KubeNodeConfig" {
		return false
	}
	if len(names) != 2 {
		return false
	}
	switch names[0] {
	case "nodeLabels", "labels":
		return reLabelValue.MatchString(v)
	case "nodeTaints", "taints":
		return reTaintValue.MatchString(v)
	}
	return false
}

// freeTextMaps are the maps whose values are the owner's free text: nothing
// under them stands in clear but a label's or a taint's value.
var freeTextMaps = map[string]bool{"extraArgs": true, "sysctls": true, "sysfs": true, "nodeAnnotations": true, "annotations": true,
	"nodeLabels": true, "nodeTaints": true, "labels": true, "taints": true}

func placed(m map[string]*regexp.Regexp, docKind, path string) bool {
	re := m[docKind]
	return re != nil && re.MatchString(path)
}

// ClearSettingRefusal says why a value in clear of kind may not stand at
// path of a document of docKind, or "" when it may. The agent asks it before
// it sends a value in clear, and the hub refuses a chunk for the same rule.
func ClearSettingRefusal(docKind, path, kind, clear string) string {
	fields := strings.Split(reKeyStep.ReplaceAllString(path, ""), ".")
	under := false
	for _, f := range fields {
		under = under || freeTextMaps[f]
	}
	switch {
	case settingClear[kind] == nil:
		return "a value in clear of a kind that is never in clear"
	case len(clear) > 253:
		return "a value in clear of more than 253 bytes"
	case HasKeyMaterial(clear):
		return "a value in clear that has the form of key material"
	case NamesSecret(fields[len(fields)-1]):
		return "a value in clear at a field whose name says it is a secret"
	case kind == "label" && !placed(labelPlace, docKind, path), kind == "taint" && !placed(taintPlace, docKind, path):
		return "a label or taint value outside the node's labels and taints"
	case kind != "label" && kind != "taint" && under:
		return "a value in clear under extra arguments, sysctls, sysfs, annotations, labels or taints"
	case !settingClear[kind](clear):
		return "a value in clear that is not in the form of its kind"
	}
	return ""
}
