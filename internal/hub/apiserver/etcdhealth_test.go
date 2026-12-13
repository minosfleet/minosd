package apiserver

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

func object(machine, kind, name string, fields ...string) *linkv1alpha1.ObservedObject {
	o := &linkv1alpha1.ObservedObject{Machine: machine, Kind: kind}
	if name != "" {
		o.Name = wireClear(name)
	}
	for i := 0; i+1 < len(fields); i += 2 {
		o.Fields = append(o.Fields, &linkv1alpha1.ObservedField{Path: fields[i], Value: wireClear(fields[i+1])})
	}
	return o
}

// A member's health and machine come from the control plane whose etcd
// names the member as its own; every case of the rule, and a member no
// machine names, which stays unknown.
func TestAnEtcdMembersHealthComesFromItsOwnMachine(t *testing.T) {
	type want struct {
		healthy *bool
		machine bool
	}
	yes, no := true, false
	cases := map[string]struct {
		status  []string // fields of the machine's etcd status; nil: none sent
		service []string // fields of its etcd service; nil: not read
		want    want
	}{
		"healthy":                 {[]string{"memberId", "a1", "errors", "0", "hasLeader", "true"}, []string{"state", "Running", "health.healthy", "true"}, want{&yes, true}},
		"errors":                  {[]string{"memberId", "a1", "errors", "1", "hasLeader", "true"}, []string{"state", "Running", "health.healthy", "true"}, want{&no, true}},
		"no leader":               {[]string{"memberId", "a1", "errors", "0", "hasLeader", "false"}, []string{"state", "Running", "health.healthy", "true"}, want{&no, true}},
		"service not healthy":     {[]string{"memberId", "a1", "errors", "0", "hasLeader", "true"}, []string{"state", "Running", "health.healthy", "false"}, want{&no, true}},
		"service not running":     {[]string{"memberId", "a1", "errors", "0", "hasLeader", "true"}, []string{"state", "Waiting", "health.healthy", "true"}, want{&no, true}},
		"service not read":        {[]string{"memberId", "a1", "errors", "0", "hasLeader", "true"}, nil, want{nil, true}},
		"an older agent":          {[]string{"version", "3.6.5"}, []string{"state", "Running", "health.healthy", "true"}, want{nil, false}},
		"another member's status": {[]string{"memberId", "b2", "errors", "0", "hasLeader", "true"}, []string{"state", "Running", "health.healthy", "true"}, want{nil, false}},
		"no count sent":           {[]string{"memberId", "a1", "hasLeader", "true"}, []string{"state", "Running", "health.healthy", "true"}, want{nil, true}},
		"no leader flag sent":     {[]string{"memberId", "a1", "errors", "0"}, []string{"state", "Running", "health.healthy", "true"}, want{nil, true}},
		"health not yet known":    {[]string{"memberId", "a1", "errors", "0", "hasLeader", "true"}, []string{"state", "Running", "health.unknown", "true", "health.healthy", "false"}, want{nil, true}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			cp := "10.0.0.1"
			v := View{Objects: []*linkv1alpha1.ObservedObject{
				object(cp, content.KindMember, "", "controlPlane", "true"),
				object(cp, content.KindEtcdMember, "a1", "learner", "false"),
			}}
			if c.status != nil {
				v.Objects = append(v.Objects, object(cp, content.KindEtcdStatus, "", c.status...))
			}
			if c.service != nil {
				v.Objects = append(v.Objects, object(cp, content.KindService, "etcd", c.service...))
			}
			o, _, err := ObservationOf(context.Background(), "cl-1", v, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if len(o.Health.EtcdMembers) != 1 {
				t.Fatalf("members %+v, want one", o.Health.EtcdMembers)
			}
			m := o.Health.EtcdMembers[0]
			switch {
			case (m.Healthy == nil) != (c.want.healthy == nil), m.Healthy != nil && *m.Healthy != *c.want.healthy:
				t.Errorf("healthy %v, want %v", known(m.Healthy), known(c.want.healthy))
			}
			if got := m.MachineId != nil; got != c.want.machine {
				t.Errorf("machine named: %v, want %v", got, c.want.machine)
			} else if got && *m.MachineId != MachineID("cl-1", cp) {
				t.Errorf("machine %q, want the control plane's id", *m.MachineId)
			}
		})
	}
}

// Two machines that both name a member as their own say nothing about it.
func TestAMemberTwoMachinesNameStaysUnknown(t *testing.T) {
	var v View
	for _, cp := range []string{"10.0.0.1", "10.0.0.2"} {
		v.Objects = append(v.Objects,
			object(cp, content.KindMember, "", "controlPlane", "true"),
			object(cp, content.KindEtcdStatus, "", "memberId", "a1", "errors", "0", "hasLeader", "true"),
			object(cp, content.KindService, "etcd", "state", "Running", "health.healthy", "true"))
	}
	v.Objects = append(v.Objects, object("10.0.0.1", content.KindEtcdMember, "a1", "learner", "false"))
	o, _, err := ObservationOf(context.Background(), "cl-1", v, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if m := o.Health.EtcdMembers[0]; m.Healthy != nil || m.MachineId != nil {
		t.Errorf("a member named by two machines: healthy %v, machine %v; want neither", known(m.Healthy), m.MachineId)
	}
}

func known(b *bool) any {
	if b == nil {
		return "unknown"
	}
	return *b
}

// The members are listed by name, not by their ids.
func TestEtcdMembersAreListedByName(t *testing.T) {
	v := View{}
	for _, m := range [][3]string{{"10.0.0.2", "c3", "cp-2"}, {"10.0.0.1", "0a", "cp-1"}, {"10.0.0.3", "9f", "cp-3"}} {
		v.Objects = append(v.Objects,
			object(m[0], content.KindMember, "", "controlPlane", "true"),
			object(m[0], content.KindEtcdMember, m[1], "learner", "false", "hostname", m[2]))
	}
	o, _, err := ObservationOf(context.Background(), "cl-1", v, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, m := range o.Health.EtcdMembers {
		names = append(names, m.Name)
	}
	if !slices.Equal(names, []string{"cp-1", "cp-2", "cp-3"}) {
		t.Errorf("members listed %v, want cp-1, cp-2, cp-3", names)
	}
}
