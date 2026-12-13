package auth

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// TrustedProxies are the addresses of the reverse proxies in front of the
// hub whose X-Forwarded-For header it believes. Empty, the default, believes
// none: the client address of a request is the address that connected.
type TrustedProxies []netip.Prefix

// errNotAProxy does not repeat the entry: a mistyped setting may hold what
// was meant for another.
var errNotAProxy = errors.New("an entry is not an address or a CIDR range")

// The widest ranges that may be listed: every address of a listed range is
// believed, so a range is to hold proxies, not clients.
const (
	minIPv4Bits = 8
	minIPv6Bits = 32
)

var errTooWide = errors.New("an entry is a range wider than /8 for IPv4 or /32 for IPv6; list the proxies' own addresses or ranges")

// ParseTrustedProxies reads a list of addresses and CIDR ranges separated by
// commas ("127.0.0.1, 10.0.0.0/8, ::1"). An IPv4 address written as IPv6
// (::ffff:a.b.c.d) is read as IPv4 first. A range wider than /8 for IPv4 or
// /32 for IPv6 is refused: every address of a listed range is believed when
// it names a client, and so wide a range holds clients, not only proxies.
func ParseTrustedProxies(s string) (TrustedProxies, error) {
	var out TrustedProxies
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		var p netip.Prefix
		if strings.Contains(part, "/") {
			var err error
			if p, err = netip.ParsePrefix(part); err != nil {
				return nil, errNotAProxy
			}
		} else {
			a, err := netip.ParseAddr(part)
			if err != nil || a.Zone() != "" {
				return nil, errNotAProxy
			}
			p = netip.PrefixFrom(a, a.BitLen())
		}
		if a := p.Addr(); a.Is4In6() {
			if p.Bits() < 96 {
				return nil, errTooWide
			}
			p = netip.PrefixFrom(a.Unmap(), p.Bits()-96)
		}
		p = p.Masked()
		if p.Addr().Is4() && p.Bits() < minIPv4Bits || p.Addr().Is6() && p.Bits() < minIPv6Bits {
			return nil, errTooWide
		}
		out = append(out, p)
	}
	return out, nil
}

func (t TrustedProxies) trusts(a netip.Addr) bool {
	for _, p := range t {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// ClientAddress is the address of the client of r, for the audit log and for
// limits per address. It is the address that connected, unless that is a
// trusted proxy: then X-Forwarded-For is read from its end, each trusted
// proxy's entry skipped, and the first address no trusted proxy has is the
// client's. A client can write what it likes into the header, but only to
// the left of what the trusted proxies added, which is read first.
//
// Where the header cannot be read to a client (an entry that is not an
// address, or no entry past the trusted proxies), the answer is the last
// address that could be read, a trusted proxy's: the hub never names an
// address it was not given by one.
func (t TrustedProxies) ClientAddress(r *http.Request) string {
	peer := r.RemoteAddr
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		peer = host
	}
	if len(t) == 0 {
		return peer
	}
	addr, err := netip.ParseAddr(peer)
	if err != nil {
		return peer
	}
	addr = addr.Unmap()
	if !t.trusts(addr) {
		return peer
	}
	headers := r.Header.Values("X-Forwarded-For")
	for i := len(headers) - 1; i >= 0; i-- {
		entries := strings.Split(headers[i], ",")
		for j := len(entries) - 1; j >= 0; j-- {
			next, err := netip.ParseAddr(strings.TrimSpace(entries[j]))
			if err != nil || next.Zone() != "" {
				return addr.String()
			}
			addr = next.Unmap()
			if !t.trusts(addr) {
				return addr.String()
			}
		}
	}
	return addr.String()
}
