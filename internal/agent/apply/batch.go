package apply

import (
	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// Batch is how many workers a rollout takes at once after its first
// worker: Count machines, or Percent of the rollout's chosen workers
// (rounded up, never below one). The zero Batch, and one out of bounds, is
// one at a time. However large, a batch holds at most MaxBatch machines.
type Batch struct {
	Count   int
	Percent int
	// Acknowledged are the words (livelist.Words) the request acknowledged:
	// a machine whose change carries another word is refused
	// (ReasonNotAcknowledged) before anything is sent to it. They are the
	// run's, carried with its batch; none for a request that acknowledged
	// none.
	Acknowledged []livelist.Word
	// Shown, for an intent of the whole form, is what the request was
	// judged on: per machine address, the digest of the differences its
	// comparison named (intent.ShownDigest). A machine whose differences
	// are now others, or that has no entry, is refused
	// (ReasonChangedCompared) before anything is sent to it; with Shown
	// nil every machine of an intent of the whole form is.
	Shown map[string]string
	// Reads, for a request made after a config import, is the read the
	// owner was shown: per machine address, the keyed digest of its read
	// (compare.ReadDigest). Right before a machine is changed its
	// configuration is read again the same way; a machine whose digest is
	// another, made with another key, or missing while Reads is not nil, is
	// refused (ReasonChangedShown) and nothing is sent to it, unless it
	// already holds the rendering: then it needs no change (a takeover
	// finds the request's own change so). Nil binds no machine to a read.
	Reads map[string]string
	// Values, in every form, is what the machines held when the request
	// was made: per machine address, the keyed digest of the values its
	// comparison saw (compare.ValuesDigest). A machine that holds others
	// right before its change is refused (ReasonChangedCompared) and
	// nothing is sent to it. A machine without an entry is held to what it
	// held when the rollout was planned.
	Values map[string]string
	// Members, of an intent saved from a description, are the machines it
	// is of (linkclient.Intent.Members): the rollout writes only a chosen
	// machine a member's keys give now, alone, and the hub resolved the
	// member to; it is refused (ReasonMembers) before any machine is read
	// when one does not, and each machine is held again right before its
	// try. A member whose keys cannot be read holds no machine. Nil for
	// an intent without members.
	Members []linkclient.Member
	// Last, at a takeover, is the last report of the run of an earlier
	// session the hub took: what it says ended is kept, what it shows
	// applying is judged (adopt), the rest runs. None for a fresh request.
	Last []MachineResult
}

// MaxBatch is the most machines of one batch, and the largest Count and
// Percent.
const MaxBatch = 50

// valid says whether b is the zero Batch or one in bounds: at most one of
// Count and Percent, from 1 to MaxBatch.
func (b Batch) valid() bool {
	switch {
	case b.Count == 0 && b.Percent == 0:
		return true
	case b.Count != 0 && b.Percent != 0:
		return false
	case b.Count != 0:
		return b.Count >= 1 && b.Count <= MaxBatch
	}
	return b.Percent >= 1 && b.Percent <= MaxBatch
}

// size is the number of machines of a batch for a rollout of workers
// chosen workers.
func (b Batch) size(workers int) int {
	if !b.valid() {
		return 1
	}
	n := 1
	switch {
	case b.Count > 0:
		n = b.Count
	case b.Percent > 0:
		n = (b.Percent*workers + 99) / 100
	}
	return max(1, min(n, MaxBatch))
}
