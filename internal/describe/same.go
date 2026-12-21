package describe

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
)

// maxDifferences is the most differences Differences names.
const maxDifferences = 10

// Differences says how got differs from ref, the reference a move of the
// lead to an external writer waits for: the versions and the contract, the
// base, with a generated one the machines described (their keys and roles:
// the intent covers those machines alone), then what the hub would write
// into the intent, layer by layer in the order a machine takes them, each
// with its target and text byte for byte. Nothing else counts: comments,
// the files' names and order and the machines' names are the writer's own.
// Empty when they are the same; at most maxDifferences entries, and a last
// one that says how many more. A description that does not render (replace)
// differs by that.
func Differences(ref, got *Description) []string {
	var out []string
	add := func(format string, a ...any) {
		out = append(out, fmt.Sprintf(format, a...))
	}
	for _, v := range []struct{ field, ref, got string }{
		{"versions.talos", ref.Versions.Talos, got.Versions.Talos},
		{"versions.kubernetes", ref.Versions.Kubernetes, got.Versions.Kubernetes},
		{"versions.contract", ref.Versions.Contract, got.Versions.Contract},
		{"base", ref.Base, got.Base},
	} {
		if v.ref != v.got {
			add("%s is %s in the hub, %s in the version sent", v.field, v.ref, v.got)
		}
	}
	if ref.Base == BaseGenerated && got.Base == BaseGenerated {
		rm, gm := ref.covered(), got.covered()
		for _, m := range rm {
			if !slices.Contains(gm, m) {
				add("machine %s is described in the hub and not in the version sent", m)
			}
		}
		for _, m := range gm {
			if !slices.Contains(rm, m) {
				add("machine %s is described in the version sent and not in the hub", m)
			}
		}
	}
	rl, rps := ref.IntentLayers()
	gl, gps := got.IntentLayers()
	switch {
	case rps != nil:
		add("the hub's reference does not render: %s", rps[0].What)
	case gps != nil:
		add("the version sent does not render: %s", gps[0].What)
	default:
		for i := 0; i < max(len(rl), len(gl)); i++ {
			switch {
			case i >= len(gl):
				add("layer %d (%s) is in the hub and not in the version sent", i+1, rl[i].target())
			case i >= len(rl):
				add("layer %d (%s) is in the version sent and not in the hub", i+1, gl[i].target())
			case rl[i].target() != gl[i].target():
				add("layer %d reaches %s in the hub, %s in the version sent", i+1, rl[i].target(), gl[i].target())
			case rl[i].MachineRole != gl[i].MachineRole:
				add("layer %d (%s) is for a machine described as %s in the hub, as %s in the version sent", i+1, gl[i].target(), rl[i].MachineRole, gl[i].MachineRole)
			case rl[i].Text != gl[i].Text:
				add("layer %d (%s) has another text", i+1, gl[i].target())
			}
		}
	}
	if len(out) > maxDifferences {
		more := len(out) - maxDifferences
		out = append(out[:maxDifferences], fmt.Sprintf("and %d more", more))
	}
	return out
}

// Fingerprint is SHA-256 over what Differences compares: the versions, the
// contract and the base, a generated one's machines, then each rendered
// layer's target and text in order, each field prefixed with its length, so that two descriptions with one
// fingerprint have no differences. A description that does not render has
// the fingerprint of its first problem.
func Fingerprint(d *Description) string {
	h := sha256.New()
	field := func(v string) {
		h.Write([]byte(strconv.Itoa(len(v)) + ":" + v))
	}
	for _, v := range []string{d.Versions.Talos, d.Versions.Kubernetes, d.Versions.Contract, d.Base} {
		field(v)
	}
	if d.Base == BaseGenerated {
		ms := d.covered()
		field(strconv.Itoa(len(ms)))
		for _, m := range ms {
			field(m)
		}
	}
	layers, problems := d.IntentLayers()
	if problems != nil {
		field("does not render")
		field(problems[0].What)
	} else {
		for _, l := range layers {
			field(l.target())
			if l.MachineRole != "" {
				// The role a machine layer is held to renders with it.
				field("role " + l.MachineRole)
			}
			field(l.Text)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// covered are the machines described, by key and role, in one order
// whatever the file's.
func (d *Description) covered() []string {
	out := make([]string, 0, len(d.Machines))
	for _, m := range d.Machines {
		out = append(out, fmt.Sprintf("%s %s (%s)", m.Match.Key, m.Match.Value, m.Role))
	}
	slices.Sort(out)
	return out
}

// target names where a rendered layer goes, as the differences say it.
func (l IntentLayer) target() string {
	if l.Role != "" {
		return "role " + l.Role
	}
	return "machine " + l.Match.Key + " " + l.Match.Value
}

// ParseUpload reads an upload the hub already checked (a kept description,
// or an export it wrote) into a description, without Talos's validation:
// what Differences compares. Its file is read among the upload's files.
func ParseUpload(u Upload) (*Description, error) {
	set := make(map[string][]byte, len(u.Files))
	var main []byte
	for _, f := range u.Files {
		set[f.Path] = []byte(f.Text)
		if f.Path == u.File {
			main = []byte(f.Text)
		}
	}
	if main == nil {
		return nil, fmt.Errorf("describe: the upload has no file %q", u.File)
	}
	return ParseWith(main, Files(set), nil)
}
