package run

import (
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// An apply request is of a text, not of a version's number alone: a hub
// whose database was restored from a backup can give a number out again for
// another text. The agent refuses a request whose digest is not that of the
// intent it holds now; else the cluster would get a configuration nobody
// confirmed.
func TestAnOfferOfTheSameVersionAndAnotherTextIsRefused(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, intentNow: &linkclient.Intent{Patches: "machine: {}", Version: 4, Digest: strings.Repeat("0", len(offerDigest))},
		offers: []linkclient.ApplyOffer{{Request: "ar-1", IntentVersion: 4, IntentDigest: offerDigest}}}
	f := newFixture(t, link)
	e := newEngine()
	managing(f, e)
	f.start()
	f.eventually("the refusal", func() bool {
		r := link.reports()
		return e.count() != 0 || len(r) > 0 && r[len(r)-1].Ended
	})
	f.end()
	if e.count() != 0 {
		t.Error("the engine ran an intent of the same number and another text than the one that was confirmed")
	}
	if r := link.reports(); len(r) == 0 || !r[0].Ended || r[0].Refused != refusedIntentChanged {
		t.Errorf("the refusal: %+v", r)
	}
}
