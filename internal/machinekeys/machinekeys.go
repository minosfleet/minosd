// Package machinekeys names a machine by the owner's keys: its host name,
// its address, a MAC address of one of its links, its system serial number.
// The hub checks keys a client sends (Check); the agent, which alone reads
// what a machine holds, says which machine has them (Match). Nothing here
// reads a machine or keeps a key.
//
// A machine's SMBIOS UUID is not a key the hub takes: Talos derives the key
// of a disk encrypted with nodeID from it and a public partition label, so
// it is half of a disk key. Only the offline description tools keep it
// (UUIDPlaceholder), since the file stays with its owner.
package machinekeys

import (
	"net/netip"
	"regexp"
	"slices"
	"strings"
)

// Keys are the keys a layer names its machine by; an empty one is not
// compared. Check gives them in the form Match compares.
//
// Role is not a key: it is the role the owner says the machine has
// (RoleControlPlane or RoleWorker), or "" when none is said. It does not
// find the machine; once the keys find one, Match holds the machine to it.
type Keys struct {
	Hostname string
	Address  string
	MAC      string
	Serial   string
	Role     string
}

// The roles a Keys may say, as Talos names a machine's type ("init" is a
// control plane).
const (
	RoleControlPlane = "controlplane"
	RoleWorker       = "worker"
)

// Empty says that no key is given; a role alone is no key.
func (k Keys) Empty() bool {
	return k.Hostname == "" && k.Address == "" && k.MAC == "" && k.Serial == ""
}

var macForm = regexp.MustCompile(`^[0-9A-Fa-f]{2}([:-][0-9A-Fa-f]{2}){5}$`)

// NormalMAC is a MAC address in lowercase with colons; ok is false when s
// is not six pairs of hex digits separated by colons or dashes.
func NormalMAC(s string) (string, bool) {
	if !macForm.MatchString(s) {
		return "", false
	}
	return strings.ToLower(strings.ReplaceAll(s, "-", ":")), true
}

// NormalAddress is an IP address in its canonical form (an IPv4 address
// mapped into IPv6 unmapped); ok is false for anything else, a zone
// included.
func NormalAddress(s string) (string, bool) {
	a, err := netip.ParseAddr(s)
	if err != nil || a.Zone() != "" {
		return "", false
	}
	return a.Unmap().String(), true
}

// serialPlaceholders are serial numbers that firmware leaves where nobody
// wrote one, so that many machines carry the same: lowercase, trimmed.
var serialPlaceholders = map[string]bool{
	"to be filled by o.e.m.": true,
	"to be filled by oem":    true,
	"default string":         true,
	"system serial number":   true,
	"not specified":          true,
	"not applicable":         true,
	"chassis serial number":  true,
	"none":                   true,
	"n/a":                    true,
	"0123456789":             true,
	"123456789":              true,
	"1234567890":             true,
}

// SerialPlaceholder says whether a serial number is one that many machines
// carry: empty, a text of the list, or one character repeated (zeros,
// spaces, dashes, X, F, 9).
func SerialPlaceholder(s string) bool {
	t := strings.ToLower(strings.TrimSpace(s))
	if t == "" || serialPlaceholders[t] {
		return true
	}
	return strings.Trim(t, t[:1]) == "" && strings.ContainsAny(t[:1], "0-x f9.")
}

// hexRun is 32 hex digits in a row: a UUID, written with or without its
// dashes or with spaces between its bytes, holds one once those are gone.
var hexRun = regexp.MustCompile(`[0-9a-f]{32}`)

// serialHoldsUUID says whether a serial may carry a system UUID: 32 hex
// digits in a row once spaces and dashes are taken out, as virtual
// machines' serials often do ("VMware-42 1c ...").
func serialHoldsUUID(s string) bool {
	return hexRun.MatchString(strings.NewReplacer(" ", "", "-", "").Replace(strings.ToLower(s)))
}

// UUIDPlaceholder says whether a system UUID is one that firmware leaves
// where nobody wrote one: all zeros, all F, or the well-known
// 03000200-0400-0500-0006-000700080009. Case and dashes are ignored.
func UUIDPlaceholder(s string) bool {
	t := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), "-", ""))
	return t == "" || strings.Trim(t, "0") == "" || strings.Trim(t, "f") == "" || t == "03000200040005000006000700080009"
}

// macPlaceholder says whether a MAC address (normal form) names no
// interface of one machine: all zeros, or the broadcast address.
func macPlaceholder(m string) bool {
	return m == "00:00:00:00:00:00" || m == "ff:ff:ff:ff:ff:ff"
}

// Check reads the keys a client sent and gives them in the form Match
// compares. problem says, in words a client is shown, why they are refused:
// none given, a key out of its form, or a placeholder that many machines
// carry.
func Check(k Keys) (Keys, string) {
	if k.Empty() {
		return Keys{}, "a match names at least one key: hostname, address, mac or serial"
	}
	if k.Role != "" && k.Role != RoleControlPlane && k.Role != RoleWorker {
		return Keys{}, "a match's role is controlplane or worker"
	}
	out := Keys{Hostname: k.Hostname, Serial: k.Serial, Role: k.Role}
	if k.Hostname != "" && (strings.TrimSpace(k.Hostname) != k.Hostname || len(k.Hostname) > 253) {
		return Keys{}, "a match's hostname is 1 to 253 characters, without spaces around it"
	}
	if k.Address != "" {
		a, ok := NormalAddress(k.Address)
		if !ok {
			return Keys{}, "a match's address is an IPv4 or IPv6 address"
		}
		out.Address = a
	}
	if k.MAC != "" {
		m, ok := NormalMAC(k.MAC)
		if !ok {
			return Keys{}, "a match's mac is six pairs of hex digits, separated by colons or dashes"
		}
		if macPlaceholder(m) {
			return Keys{}, "a match's mac names no single interface (all zeros, or broadcast)"
		}
		out.MAC = m
	}
	if k.Serial != "" {
		if len(k.Serial) > 128 || strings.TrimSpace(k.Serial) != k.Serial {
			return Keys{}, "a match's serial is 1 to 128 characters, without spaces around it"
		}
		if SerialPlaceholder(k.Serial) {
			return Keys{}, "a match's serial is a placeholder that many machines carry; name the machine by another key"
		}
		if serialHoldsUUID(k.Serial) {
			return Keys{}, "a match's serial in the form of a UUID is refused: on some platforms the serial is the system UUID; name the machine by another key"
		}
	}
	return out, ""
}

// Seen is what the agent read of one machine, in the agent alone. Name is
// the address its snapshots name it by. A key not known (its read failed)
// can be neither matched nor ruled out; a machine that has no serial (no
// SMBIOS, as a container) is known to have none.
type Seen struct {
	Name string
	// Hostnames are the machine's host name and, when it has a domain,
	// its full name: a key matches either.
	Hostnames     []string
	HostnameKnown bool
	// MACs are in the form NormalMAC gives.
	MACs      []string
	MACsKnown bool
	Serial    string
	// SerialKnown is true also when the machine has none ("").
	SerialKnown bool
	// Role is the machine's own type as Talos says it, RoleControlPlane
	// or RoleWorker; "" when its read failed or gave another.
	Role string
}

// State is how keys stand against the machines.
type State int

const (
	// Matched: exactly one machine has every key given, and every other
	// machine is known not to.
	Matched State = iota + 1
	// None: no machine has them, and that is known of each.
	None
	// Several: more than one machine has them.
	Several
	// Unread: a machine's keys were not read, and no other answer can be
	// told without them; or the keys say a role, and the role of the one
	// machine that has them was not read.
	Unread
	// OtherRole: exactly one machine has every key given, every other
	// machine is known not to, and the keys say a role the machine is
	// known not to have.
	OtherRole
)

// Match says which of the machines has every key given (keys in the form
// Check gives). A key is compared only where it is given. For each
// machine, a key it is known not to have rules it out; a key not read
// leaves it undecided. Several machines that have every key are Several
// whatever the undecided ones hold; otherwise an undecided machine makes
// the answer Unread, since it might be the one, or a second one. When the
// keys say a role, the one machine that has them is Matched only when its
// role is known and is that role: OtherRole when it is known to be the
// other, Unread when it is not known. names are the names of the machines
// that have every key, in the order given: one when Matched or OtherRole,
// each when Several, none otherwise.
func Match(k Keys, machines []Seen) (state State, names []string) {
	undecided := false
	var (
		have []string
		one  Seen
	)
	for _, m := range machines {
		switch has(k, m) {
		case yes:
			have, one = append(have, m.Name), m
		case unknown:
			undecided = true
		}
	}
	switch {
	case len(have) >= 2:
		return Several, have
	case undecided:
		return Unread, nil
	case len(have) == 1 && k.Role == "":
		return Matched, have
	case len(have) == 1 && (one.Role != RoleControlPlane && one.Role != RoleWorker):
		return Unread, nil
	case len(have) == 1 && one.Role != k.Role:
		return OtherRole, have
	case len(have) == 1:
		return Matched, have
	}
	return None, nil
}

type answer int

const (
	no answer = iota
	yes
	unknown
)

func has(k Keys, m Seen) answer {
	out := yes
	judge := func(given bool, known bool, equal func() bool) {
		switch {
		case !given || out == no:
		case !known:
			out = unknown
		case !equal():
			out = no
		}
	}
	judge(k.Address != "", true, func() bool {
		a, ok := NormalAddress(m.Name)
		return ok && a == k.Address
	})
	judge(k.Hostname != "", m.HostnameKnown, func() bool { return slices.Contains(m.Hostnames, k.Hostname) })
	judge(k.MAC != "", m.MACsKnown, func() bool { return slices.Contains(m.MACs, k.MAC) })
	judge(k.Serial != "", m.SerialKnown, func() bool {
		return m.Serial != "" && strings.TrimSpace(m.Serial) == k.Serial
	})
	return out
}
