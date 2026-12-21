package observe

import (
	"context"
	"errors"
	"net/netip"
	"slices"
)

// ErrAnotherMachine says that another machine answers at every address of a
// member: nothing that is read there is the member's.
var ErrAnotherMachine = errors.New("observe: another machine answers at every address of the member")

// AskNodeIP asks for a member's node IP at each of its addresses own in
// turn, by read and within ctx, until an answer is not another machine's.
//
// Talos picks the node IP from the addresses it announces as the member's,
// never a virtual IP. So an answer whose addresses are none of all the
// member's comes from another machine that holds the address now: a virtual
// IP moves to another control plane when its holder is gone, and discovery
// lists the gone machine with it for half an hour more. The next address is
// asked then.
//
// at is the address where the asking ended; every address before it is
// answered by another machine. ip is the node IP, one of own; it is not
// valid when the machine at at named none that is (it gave none, or one
// with a zone, or one that is not among own). err says that at did not
// answer, or is ErrAnotherMachine: at is then the first address.
func AskNodeIP(ctx context.Context, read func(ctx context.Context, node string) ([]netip.Addr, error), own, all []netip.Addr) (at, ip netip.Addr, err error) {
	for _, at := range own {
		ips, err := read(ctx, at.String())
		if err != nil {
			return at, netip.Addr{}, err
		}
		if len(ips) > maxAddresses {
			ips = ips[:maxAddresses]
		}
		for _, ip := range ips {
			if slices.Contains(own, ip) {
				return at, ip, nil
			}
		}
		if !slices.ContainsFunc(ips, sendable) || slices.ContainsFunc(ips, func(ip netip.Addr) bool { return slices.Contains(all, ip) }) {
			return at, netip.Addr{}, nil
		}
	}
	if len(own) == 0 {
		return netip.Addr{}, netip.Addr{}, ErrAnotherMachine
	}
	return own[0], netip.Addr{}, ErrAnotherMachine
}
