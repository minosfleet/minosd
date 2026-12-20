package machinekeys

import (
	"slices"
	"testing"
)

func TestCheckGivesTheFormMatchCompares(t *testing.T) {
	got, problem := Check(Keys{Hostname: "cp-1", Address: "::ffff:10.5.0.2", MAC: "AA-BB-CC-00-11-22", Serial: "SN 42"})
	if problem != "" || got != (Keys{Hostname: "cp-1", Address: "10.5.0.2", MAC: "aa:bb:cc:00:11:22", Serial: "SN 42"}) {
		t.Fatalf("Check = %+v, %q", got, problem)
	}
}

func TestCheckRefusesWhatNamesNoSingleMachine(t *testing.T) {
	for name, k := range map[string]Keys{
		"none given":          {},
		"address form":        {Address: "10.5.0"},
		"address zone":        {Address: "fe80::1%eth0"},
		"mac form":            {MAC: "aa:bb:cc:00:11"},
		"mac zeros":           {MAC: "00:00:00:00:00:00"},
		"mac broadcast":       {MAC: "FF:FF:FF:FF:FF:FF"},
		"serial OEM":          {Serial: "To Be Filled By O.E.M."},
		"serial default":      {Serial: "Default string"},
		"serial digits":       {Serial: "0123456789"},
		"serial zeros":        {Serial: "0000000"},
		"serial spaces round": {Serial: " SN42"},
		"serial a uuid":       {Serial: "4c4c4544-0042-3510-8056-b4c04f4a3432"},
		"serial bare uuid":    {Serial: "4C4C4544004235108056B4C04F4A3432"},
		"serial vmware":       {Serial: "VMware-42 1c 5e 9a 0b 7d 3c 11-aa 22 bb 33 cc 44 dd 55"},
		"hostname spaces":     {Hostname: "cp-1 "},
		"a role alone":        {Role: RoleWorker},
		"a role off the list": {Hostname: "cp-1", Role: "init"},
	} {
		if _, problem := Check(k); problem == "" {
			t.Errorf("%s: Check took %+v", name, k)
		}
	}
}

func TestPlaceholders(t *testing.T) {
	for _, s := range []string{"", "   ", "None", "n/a", "XXXXXXXX", "ffff", "........", "999999"} {
		if !SerialPlaceholder(s) {
			t.Errorf("SerialPlaceholder(%q) = false", s)
		}
	}
	for _, s := range []string{"SN42", "PF3A9BX2", "0000001"} {
		if SerialPlaceholder(s) {
			t.Errorf("SerialPlaceholder(%q) = true", s)
		}
	}
	for _, s := range []string{"00000000-0000-0000-0000-000000000000", "FFFFFFFF-FFFF-FFFF-FFFF-FFFFFFFFFFFF", "03000200-0400-0500-0006-000700080009"} {
		if !UUIDPlaceholder(s) {
			t.Errorf("UUIDPlaceholder(%q) = false", s)
		}
	}
	if UUIDPlaceholder("4c4c4544-0042-3510-8051-c7c04f4b3232") {
		t.Error("a real UUID is taken for a placeholder")
	}
}

func seen(name, host, serial string, macs ...string) Seen {
	return Seen{Name: name, Hostnames: []string{host, host + ".lab.example"}, HostnameKnown: true, MACs: macs, MACsKnown: true, Serial: serial, SerialKnown: true}
}

func TestCheckKeepsTheRole(t *testing.T) {
	got, problem := Check(Keys{Hostname: "cp-1", Role: RoleControlPlane})
	if problem != "" || got != (Keys{Hostname: "cp-1", Role: RoleControlPlane}) {
		t.Fatalf("Check = %+v, %q", got, problem)
	}
}

// A role does not find the machine: the keys do, and then the one machine
// they give is held to the role, decided only on a role read.
func TestMatchHoldsTheOneMachineToItsRole(t *testing.T) {
	cp := seen("10.5.0.2", "n1", "SN1")
	cp.Role = RoleControlPlane
	w := seen("10.5.0.3", "n2", "SN2")
	w.Role = RoleWorker
	unknown := seen("10.5.0.4", "n3", "SN3")
	w2 := seen("10.5.0.5", "n4", "SN4")
	w2.Role = RoleWorker
	for _, tc := range []struct {
		name  string
		keys  Keys
		state State
		count int
	}{
		{"described a worker, is a control plane", Keys{Hostname: "n1", Role: RoleWorker}, OtherRole, 1},
		{"described a control plane, is a worker", Keys{Hostname: "n2", Role: RoleControlPlane}, OtherRole, 1},
		{"the role it is", Keys{Hostname: "n1", Role: RoleControlPlane}, Matched, 1},
		{"no role said", Keys{Hostname: "n1"}, Matched, 1},
		{"a role not read", Keys{Hostname: "n3", Role: RoleWorker}, Unread, 0},
		{"nobody stays nobody", Keys{Hostname: "n9", Role: RoleWorker}, None, 0},
	} {
		state, names := Match(tc.keys, []Seen{cp, w, unknown, w2})
		if state != tc.state || len(names) != tc.count {
			t.Errorf("%s: Match = %v %v, want %v %d", tc.name, state, names, tc.state, tc.count)
		}
	}
	twins := []Seen{w, w2}
	twins[1].Serial = "SN2"
	if state, names := Match(Keys{Serial: "SN2", Role: RoleControlPlane}, twins); state != Several || len(names) != 2 {
		t.Errorf("two with the keys: Match = %v %v, want several", state, names)
	}
}

func TestMatch(t *testing.T) {
	a := seen("10.5.0.2", "cp-1", "SN1", "aa:bb:cc:00:00:01")
	b := seen("10.5.0.3", "w-1", "SN2", "aa:bb:cc:00:00:02", "aa:bb:cc:00:00:09")
	c := seen("10.5.0.4", "w-2", "SN2", "aa:bb:cc:00:00:03")
	noSerial := seen("10.5.0.5", "w-3", "")
	unreadHost := b
	unreadHost.HostnameKnown, unreadHost.Hostnames = false, nil
	unreadMACs := c
	unreadMACs.MACsKnown, unreadMACs.MACs = false, nil
	for _, tc := range []struct {
		name     string
		keys     Keys
		machines []Seen
		state    State
		match    string
		count    int
	}{
		{"by host name", Keys{Hostname: "w-1"}, []Seen{a, b, c}, Matched, "10.5.0.3", 1},
		{"by full name", Keys{Hostname: "w-1.lab.example"}, []Seen{a, b, c}, Matched, "10.5.0.3", 1},
		{"by address", Keys{Address: "10.5.0.4"}, []Seen{a, b, c}, Matched, "10.5.0.4", 1},
		{"by a second MAC", Keys{MAC: "aa:bb:cc:00:00:09"}, []Seen{a, b, c}, Matched, "10.5.0.3", 1},
		{"by serial", Keys{Serial: "SN1"}, []Seen{a, b, c}, Matched, "10.5.0.2", 1},
		{"every key must hold", Keys{Serial: "SN2", Hostname: "w-2"}, []Seen{a, b, c}, Matched, "10.5.0.4", 1},
		{"a serial two carry", Keys{Serial: "SN2"}, []Seen{a, b, c}, Several, "", 2},
		{"nobody", Keys{Hostname: "w-9"}, []Seen{a, b, c}, None, "", 0},
		{"keys that contradict", Keys{Hostname: "cp-1", Serial: "SN2"}, []Seen{a, b, c}, None, "", 0},
		{"a machine without a serial is no match", Keys{Serial: "SN9"}, []Seen{a, noSerial}, None, "", 0},
		{"no machines", Keys{Hostname: "cp-1"}, nil, None, "", 0},
		{"one unread may be the one", Keys{Hostname: "w-1"}, []Seen{a, unreadHost, c}, Unread, "", 0},
		{"one unread may be a second", Keys{Hostname: "cp-1"}, []Seen{a, unreadHost, c}, Unread, "", 0},
		{"unread is ruled out by a key it is known to lack", Keys{Hostname: "w-1", Serial: "SN1"}, []Seen{a, unreadHost, c}, None, "", 0},
		{"several stays several", Keys{Serial: "SN2"}, []Seen{a, b, unreadMACs, seen("10.5.0.6", "w-4", "SN2")}, Several, "", 3},
		{"unread MACs", Keys{MAC: "aa:bb:cc:00:00:01"}, []Seen{a, unreadMACs}, Unread, "", 0},
	} {
		state, names := Match(tc.keys, tc.machines)
		match := ""
		if state == Matched {
			match = names[0]
		}
		if state != tc.state || match != tc.match || len(names) != tc.count {
			t.Errorf("%s: Match = %v %v, want %v %q %d", tc.name, state, names, tc.state, tc.match, tc.count)
		}
	}
}

// A host name matches a machine's host name or its full name. A short
// name that is one machine's whole name and another's first label is
// several, and reaches no machine: preferring the whole name would move a
// layer to the other machine when that one leaves.
func TestMatchAShortNameSharedWithAFullName(t *testing.T) {
	plain := Seen{Name: "10.5.0.2", Hostnames: []string{"node1"}, HostnameKnown: true}
	full := Seen{Name: "10.5.0.3", Hostnames: []string{"node1", "node1.example.com"}, HostnameKnown: true}
	for _, tc := range []struct {
		name     string
		keys     Keys
		machines []Seen
		state    State
		names    []string
	}{
		{"the short name of both", Keys{Hostname: "node1"}, []Seen{plain, full}, Several, []string{"10.5.0.2", "10.5.0.3"}},
		{"the full name", Keys{Hostname: "node1.example.com"}, []Seen{plain, full}, Matched, []string{"10.5.0.3"}},
		{"the short name, the full one alone", Keys{Hostname: "node1"}, []Seen{full}, Matched, []string{"10.5.0.3"}},
	} {
		state, names := Match(tc.keys, tc.machines)
		if state != tc.state || !slices.Equal(names, tc.names) {
			t.Errorf("%s: Match = %v %v, want %v %v", tc.name, state, names, tc.state, tc.names)
		}
	}
}
