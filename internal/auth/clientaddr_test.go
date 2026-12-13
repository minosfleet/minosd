package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTrustedProxiesAreReadStrictly(t *testing.T) {
	p, err := ParseTrustedProxies(" 127.0.0.1, 10.0.0.0/8,::1 ,, 2001:db8::/32, ::ffff:192.0.2.0/120")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"127.0.0.1/32", "10.0.0.0/8", "::1/128", "2001:db8::/32", "192.0.2.0/24"}
	if len(p) != len(want) {
		t.Fatalf("%v", p)
	}
	for i := range want {
		if p[i].String() != want[i] {
			t.Errorf("entry %d: %s, want %s", i, p[i], want[i])
		}
	}
	if p, err := ParseTrustedProxies(""); err != nil || len(p) != 0 {
		t.Errorf("empty: %v %v", p, err)
	}
	for _, bad := range []string{"0.0.0.0/0", "::/0", "::ffff:0:0/96", "proxy.example", "10.0.0.1:8080", "fe80::1%eth0", "10.0.0.0/33",
		// Ranges that are not /0 and still hold clients: half of IPv4 each,
		// a mapped half, wide IPv6, a mapped prefix shorter than IPv4 itself.
		"0.0.0.0/1", "128.0.0.0/1", "::ffff:0.0.0.0/97", "10.0.0.0/7", "::ffff:10.0.0.0/103", "2000::/3", "2001:db8::/31", "::ffff:0:0/80"} {
		if _, err := ParseTrustedProxies(bad); err == nil {
			t.Errorf("%q was taken", bad)
		} else if strings.Contains(err.Error(), bad) {
			t.Errorf("the refusal repeats the entry: %v", err)
		}
	}
}

// TestTheClientIsReadFromTheTrustedEnd: X-Forwarded-For is believed only
// from a trusted proxy, and read from its end past the trusted proxies, so
// that what a client writes into it itself is never taken.
func TestTheClientIsReadFromTheTrustedEnd(t *testing.T) {
	proxies, err := ParseTrustedProxies("127.0.0.1, ::1, 10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name    string
		proxies TrustedProxies
		peer    string
		xff     []string
		want    string
	}{
		{"no proxies trusted: the header is not read", nil, "127.0.0.1:5000", []string{"198.51.100.7"}, "127.0.0.1"},
		{"a peer that is not a trusted proxy", proxies, "203.0.113.9:5000", []string{"198.51.100.7"}, "203.0.113.9"},
		{"one proxy", proxies, "127.0.0.1:5000", []string{"198.51.100.7"}, "198.51.100.7"},
		{"a client that writes the header itself", proxies, "127.0.0.1:5000", []string{"192.0.2.66, 198.51.100.7"}, "198.51.100.7"},
		{"two proxies, the header in two lines", proxies, "[::1]:5000", []string{"192.0.2.66, 198.51.100.7", "10.1.2.3"}, "198.51.100.7"},
		{"an IPv6 client", proxies, "127.0.0.1:5000", []string{"2001:db8::7"}, "2001:db8::7"},
		{"an IPv4 client written as IPv6", proxies, "127.0.0.1:5000", []string{"::ffff:198.51.100.7"}, "198.51.100.7"},
		{"no header: the proxy", proxies, "127.0.0.1:5000", nil, "127.0.0.1"},
		{"only trusted entries: the last read", proxies, "127.0.0.1:5000", []string{"10.9.9.9, 10.1.1.1"}, "10.9.9.9"},
		{"an entry that is not an address: the proxy before it", proxies, "127.0.0.1:5000", []string{"198.51.100.7, unknown"}, "127.0.0.1"},
		{"an entry with a port: the proxy before it", proxies, "127.0.0.1:5000", []string{"198.51.100.7:4711"}, "127.0.0.1"},
		{"an empty entry: the proxy before it", proxies, "127.0.0.1:5000", []string{"198.51.100.7, , 10.1.1.1"}, "10.1.1.1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = c.peer
			for _, v := range c.xff {
				r.Header.Add("X-Forwarded-For", v)
			}
			if got := c.proxies.ClientAddress(r); got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
		})
	}
}
