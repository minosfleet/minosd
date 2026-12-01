package auth

import (
	"strings"
	"testing"
)

// TestTheReturnPathStaysOnTheHub: where a sign-in sends the browser
// afterwards is a path of this hub, or "/".
func TestTheReturnPathStaysOnTheHub(t *testing.T) {
	for _, hostile := range []string{
		"//evil.example",
		"//evil.example/clusters",
		`/\evil.example`,
		`/\/evil.example`,
		"https://evil.example",
		"http:evil.example",
		"/%2F%2Fevil.example",
		"/%2f%2fevil.example",
		"/%5C%5Cevil.example",
		"/%252F%252Fevil.example",
		"/%25252F%25252Fevil.example",
		"/%2525252F%2525252Fevil.example",
		"javascript:alert(1)",
		"javascript:",
		"\t//evil.example",
		`\t//evil.example`,
		"/\t/evil.example",
		"/ /evil.example",
		"/\x00/evil.example",
		"/\x7f/evil.example",
		"/ /evil.example",
		"/clusters\r\nSet-Cookie: a=b",
		"/clusters\nLocation: https://evil.example",
		"/clusters%0d%0aSet-Cookie:%20a=b",
		"/" + strings.Repeat("a", 1024),
		"/%",
		"",
		"evil.example",
		"./clusters",
		"/./%2fevil.example",
		"/%2e/%2fevil.example",
		"/%2E%2E/%2Fevil.example",
		"/x/%2e%2e/%2fevil.example",
		"/%252e/%252fevil.example",
		"/clusters//x",
		"/..",
	} {
		if got := localPath(hostile); got != "/" {
			t.Errorf("localPath(%q) = %q, want /", hostile, got)
		}
	}
	for _, good := range []string{"/", "/clusters", "/clusters?sort=name&dir=asc", "/clusters/cl-1#health", "/machines/a%20b", "/" + strings.Repeat("a", 1023),
		"/clusters?q=100%25", "/clusters?q=a%5Cb", "/clusters?q=a%0Ab", "/clusters#a%2F%2Fb", "/clusters?next=//x"} {
		if got := localPath(good); got != good {
			t.Errorf("localPath(%q) = %q, want it kept", good, got)
		}
	}
}
