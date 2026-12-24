package apply

import (
	"context"
	"errors"
	"testing"

	"github.com/minosfleet/minosd/internal/agent/observe"
)

// etcdTalos answers for etcd as the case says, for the rest as the fake.
type etcdTalos struct {
	Talos
	members func([]observe.EtcdMember) []observe.EtcdMember
	member  func(addr string) error
}

func (n etcdTalos) EtcdMembers(ctx context.Context, a string) ([]observe.EtcdMember, error) {
	m, err := n.Talos.EtcdMembers(ctx, a)
	if err == nil && n.members != nil {
		m = n.members(m)
	}
	return m, err
}

func (n etcdTalos) EtcdMemberHealthy(ctx context.Context, a string) (bool, error) {
	if n.member != nil {
		if err := n.member(a); err != nil {
			return false, err
		}
	}
	return n.Talos.EtcdMemberHealthy(ctx, a)
}

// No control plane is changed while etcd's member list holds a learner or a
// member of a machine that is gone, while it lacks a control plane's member,
// or while a member cannot be asked, one not started yet among them. A
// change may restart the machine: with a member that is already missing,
// etcd would lose its majority, and the cluster its Kubernetes API.
func TestNoControlPlaneIsChangedOverAnUnsoundEtcd(t *testing.T) {
	for _, tc := range []struct {
		name    string
		members func([]observe.EtcdMember) []observe.EtcdMember
		silent  string
	}{
		{name: "a learner", members: func(m []observe.EtcdMember) []observe.EtcdMember {
			m[len(m)-1].Learner = true
			return m
		}},
		{name: "a member left of a machine that is gone", members: func(m []observe.EtcdMember) []observe.EtcdMember {
			return append(m, observe.EtcdMember{ID: 99, Hostname: "cp-gone"})
		}},
		{name: "a control plane that is no member", members: func(m []observe.EtcdMember) []observe.EtcdMember {
			return m[:len(m)-1]
		}},
		{name: "a member that cannot be asked", silent: "cp-c"},
		// The upgrade's gate refuses a member without a name by the list. This
		// one does not read the name, and need not: such a member's etcd has
		// not started, and it is asked for its own status like any other.
		{name: "a member not started yet", silent: "cp-c", members: func(m []observe.EtcdMember) []observe.EtcdMember {
			m[len(m)-1].Hostname = ""
			return m
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(t, "1.13", "cp", "cp", "cp")
			nt := etcdTalos{members: tc.members}
			if tc.silent != "" {
				nt.member = func(a string) error {
					if c.nodes[a].hostname == tc.silent {
						return errors.New("the member did not answer")
					}
					return nil
				}
			}
			e := c.engineWith(t, &events{}, func(cfg *Config) {
				open := cfg.Open
				cfg.Open = func(ctx context.Context) (Talos, error) {
					tl, err := open(ctx)
					if err != nil {
						return nil, err
					}
					o := nt
					o.Talos = tl
					return o, nil
				}
			})
			r := e.rollout(context.Background(), parts(t, "1.13", sysctl), nil, Batch{}, nil)
			for _, m := range r.Machines {
				if m.State == Confirmed {
					t.Errorf("%s was changed over an unsound etcd", c.nodes[m.Machine].hostname)
				}
			}
			if len(c.applies) != 0 {
				t.Errorf("applied: %v", c.applies)
			}
		})
	}
}
