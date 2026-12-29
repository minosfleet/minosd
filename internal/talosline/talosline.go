// Package talosline names the Talos minor lines this build of minosd
// supports. It is the one place a line is opened.
//
// The Talos machinery minosd links may be of a newer line than the newest
// supported one: its types, its compatibility tables and its generator then
// know a line minosd does not support. Every use of them that would accept
// such a line asks Supported first: attach, the upgrade targets the hub
// offers, the agent's upgrade plan, and the document kinds the hub takes.
// The tables that are kept per line (the allow-lists of what leaves the
// cluster in clear, the manage mode's lists, the kinds of each line, the
// validation of each line) are held to this list by their tests, so
// opening a line here turns red every table that does not have it yet.
package talosline

import (
	"regexp"
	"slices"
	"strconv"
)

// supported are the supported lines, oldest first. Opening a line is adding
// it here, after its tables exist: no build flag or setting adds one.
var supported = []string{"1.13", "1.14"}

// Supported are the supported lines, oldest first.
func Supported() []string { return slices.Clone(supported) }

// Newest is the newest supported line.
func Newest() string { return supported[len(supported)-1] }

// IsSupported says whether a line ("1.14") is supported.
func IsSupported(line string) bool { return slices.Contains(supported, line) }

// tagForm is a Talos version tag as a node reports it, a pre-release or a
// build after it included ("v1.15.0-beta.0").
var tagForm = regexp.MustCompile(`^v([0-9]{1,4})\.([0-9]{1,4})\.[0-9]{1,4}([-+][0-9A-Za-z.+-]{0,64})?$`)

// Of is the line of a Talos version tag, "1.15" of "v1.15.0", supported or
// not; ok is false for a text that is not a version tag.
func Of(tag string) (line string, ok bool) {
	m := tagForm.FindStringSubmatch(tag)
	if m == nil {
		return "", false
	}
	major, err1 := strconv.Atoi(m[1])
	minor, err2 := strconv.Atoi(m[2])
	if err1 != nil || err2 != nil {
		return "", false
	}
	return strconv.Itoa(major) + "." + strconv.Itoa(minor), true
}

// TagSupported says whether a Talos version tag is of a supported line. A
// text that is not a version tag is not.
func TagSupported(tag string) bool {
	line, ok := Of(tag)
	return ok && IsSupported(line)
}
