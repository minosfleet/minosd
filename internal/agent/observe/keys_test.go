package observe

import (
	"context"
	"errors"
	"net"
	"reflect"
	"testing"

	"github.com/cosi-project/runtime/pkg/resource"
	"github.com/cosi-project/runtime/pkg/state"
	"github.com/cosi-project/runtime/pkg/state/impl/inmem"
	"github.com/cosi-project/runtime/pkg/state/impl/namespaced"
	"github.com/siderolabs/talos/pkg/machinery/client"
	"github.com/siderolabs/talos/pkg/machinery/nethelpers"
	"github.com/siderolabs/talos/pkg/machinery/resources/hardware"
	"github.com/siderolabs/talos/pkg/machinery/resources/network"

	"github.com/minosfleet/minosd/internal/machinekeys"
)

// failing fails the reads of the resource types named, as a Talos API that
// cannot answer for them.
type failing struct {
	state.State
	types map[resource.Type]bool
}

func (f failing) Get(ctx context.Context, p resource.Pointer, o ...state.GetOption) (resource.Resource, error) {
	if f.types[p.Type()] {
		return nil, errors.New("unavailable")
	}
	return f.State.Get(ctx, p, o...)
}

func (f failing) List(ctx context.Context, k resource.Kind, o ...state.ListOption) (resource.List, error) {
	if f.types[k.Type()] {
		return resource.List{}, errors.New("unavailable")
	}
	return f.State.List(ctx, k, o...)
}

func mac(t *testing.T, s string) nethelpers.HardwareAddr {
	t.Helper()
	m, err := net.ParseMAC(s)
	if err != nil {
		t.Fatal(err)
	}
	return nethelpers.HardwareAddr(m)
}

// The keys are read as Talos holds them: the host name and its FQDN; the
// permanent address of each physical link, else the one in use; the
// serial. A read that fails leaves its key not known; a machine without
// system information is known to have no serial.
func TestMachineKeysAreReadAsTalosHoldsThem(t *testing.T) {
	link := func(id, kind string, typ nethelpers.LinkType, perm, hw string) *network.LinkStatus {
		l := network.NewLinkStatus(network.NamespaceName, id)
		l.TypedSpec().Kind, l.TypedSpec().Type = kind, typ
		if perm != "" {
			l.TypedSpec().PermanentAddr = mac(t, perm)
		}
		l.TypedSpec().HardwareAddr = mac(t, hw)
		return l
	}
	all := func() []resource.Resource {
		h := network.NewHostnameStatus(network.NamespaceName, network.HostnameID)
		h.TypedSpec().Hostname, h.TypedSpec().Domainname = "w-1", "example.com"
		si := hardware.NewSystemInformation(hardware.SystemInformationID)
		si.TypedSpec().SerialNumber, si.TypedSpec().UUID = "SN-1", "4c4c4544-0042-3510-8052-b4c04f4e3732"
		return []resource.Resource{h, si,
			// A bond's member: its permanent address, not the bond's it now uses.
			link("eth0", "", nethelpers.LinkEther, "52:54:00:00:00:01", "52:54:00:00:00:09"),
			// A driver without a permanent address: the one in use.
			link("eth1", "", nethelpers.LinkEther, "", "52:54:00:00:00:02"),
			// An all-zero permanent address names no interface.
			link("eth2", "", nethelpers.LinkEther, "00:00:00:00:00:00", "52:54:00:00:00:03"),
			// Not physical: a bond, a VLAN, a veth.
			link("bond0", "bond", nethelpers.LinkEther, "", "52:54:00:00:00:09"),
			link("eth0.10", "vlan", nethelpers.LinkEther, "", "52:54:00:00:00:0a"),
			link("veth1", "veth", nethelpers.LinkEther, "", "52:54:00:00:00:0b"),
		}
	}
	for _, tc := range []struct {
		name string
		drop resource.Type
		fail []resource.Type
		want machinekeys.Seen
	}{
		{"every read answers", "", nil, machinekeys.Seen{Name: "10.0.0.2", Hostnames: []string{"w-1", "w-1.example.com"}, HostnameKnown: true,
			MACs: []string{"52:54:00:00:00:01", "52:54:00:00:00:02", "52:54:00:00:00:03"}, MACsKnown: true, Serial: "SN-1", SerialKnown: true}},
		{"no system information, as a container", hardware.SystemInformationType, nil, machinekeys.Seen{Name: "10.0.0.2", Hostnames: []string{"w-1", "w-1.example.com"}, HostnameKnown: true,
			MACs: []string{"52:54:00:00:00:01", "52:54:00:00:00:02", "52:54:00:00:00:03"}, MACsKnown: true, SerialKnown: true}},
		{"no read answers", "", []resource.Type{network.HostnameStatusType, network.LinkStatusType, hardware.SystemInformationType}, machinekeys.Seen{Name: "10.0.0.2"}},
		{"no host name yet", network.HostnameStatusType, nil, machinekeys.Seen{Name: "10.0.0.2",
			MACs: []string{"52:54:00:00:00:01", "52:54:00:00:00:02", "52:54:00:00:00:03"}, MACsKnown: true, Serial: "SN-1", SerialKnown: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			var st state.State = state.WrapCore(namespaced.NewState(inmem.Build))
			for _, r := range all() {
				if r.Metadata().Type() == tc.drop {
					continue
				}
				if err := st.Create(ctx, r); err != nil {
					t.Fatal(err)
				}
			}
			f := failing{State: st, types: map[resource.Type]bool{}}
			for _, typ := range tc.fail {
				f.types[typ] = true
			}
			got := (&talosClient{c: &client.Client{COSI: f}}).MachineKeys(ctx, "10.0.0.2")
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v\nwant %+v", got, tc.want)
			}
		})
	}
}
