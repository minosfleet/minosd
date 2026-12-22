package hub

import (
	"strings"
	"testing"
)

// Where a page or a command sends the owner to the hub's log for the link
// CA's fingerprint, it names the line of a first start and the line of a
// later one: a new hub writes only the first. TestRunServesTheAgentLink
// holds what each start writes. Not seen: whether the words around them
// are true.
func TestDocsNameBothLogLinesOfTheLinkCA(t *testing.T) {
	for _, page := range []string{"../../docs/quickstart.md", "../../docs/attach.md", "../../cmd/minosctl/linkca.go"} {
		text := strings.Join(strings.Fields(string(mustRead(t, page))), " ")
		if created, loaded := strings.Count(text, linkCACreated), strings.Count(text, linkCALoaded); created == 0 || created != loaded {
			t.Errorf("%s names %q %d times and %q %d times, want both wherever one is named", page, linkCACreated, created, linkCALoaded, loaded)
		}
	}
}
