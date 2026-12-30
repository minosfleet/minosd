package talos

import (
	"errors"
	"strings"
	"testing"
)

// A proxy comes from the container's own environment, as an http://
// address without a user or a password; anything else is refused in words
// that do not quote it, an https:// one in words that say to give http://.
func TestAProxyIsAnAddressOfTheEnvironment(t *testing.T) {
	defer func() { getenv = osGetenv }()
	for value, ok := range map[string]bool{
		"":                                      true,
		"http://proxy.example.test:3128":        true,
		"https://proxy.example.test":            false,
		"HTTPS://proxy.example.test:3128":       false,
		"http://user:" + canary + "@proxy:3128": false,
		"http://user@proxy:3128":                false,
		"proxy.example.test:3128":               false,
		"socks5://proxy.example.test:1080":      false,
		"http://":                               false,
		"%zz":                                   false,
	} {
		for _, name := range proxyVars {
			getenv = func(n string) string {
				if n == name {
					return value
				}
				return ""
			}
			f, err := Proxy()
			switch {
			case ok && (err != nil || f == nil):
				t.Errorf("%s=%q: refused: %v", name, value, err)
			case !ok && strings.HasPrefix(strings.ToLower(value), "https://"):
				if !errors.Is(err, ErrProxyHTTPS) || !strings.Contains(err.Error(), "http:// address") {
					t.Errorf("%s=%q: %v, want the refusal of an https proxy", name, value, err)
				}
			case !ok && !errors.Is(err, ErrProxy):
				t.Errorf("%s=%q: taken", name, value)
			case err != nil && (strings.Contains(err.Error(), canary) || strings.Contains(err.Error(), "proxy:3128")):
				t.Errorf("%s: the refusal quotes the value: %v", name, err)
			}
		}
	}
}
