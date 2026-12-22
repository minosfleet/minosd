package compare

import (
	"sync"

	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// Memory is what each machine held when the hub last took a comparison of
// it: the configuration with Talos's own redaction, in this process alone.
// A path that does not match a new version of the intent says nothing of
// who made it differ, the save or the machine; the memory does.
//
// It is of one session: another agent may have compared, or applied, since.
// A machine an apply writes to is forgotten before the write and when its
// step ends, so that neither what the apply wrote nor what Talos took back
// is taken for a change made on the machine.
type Memory struct {
	mu sync.Mutex
	// fresh are the reads of the comparisons not yet taken by the hub.
	fresh, kept map[string]seen
	// clears counts Clear, and drops Forget by machine: a read begun before
	// one of them says nothing of who changed the machine.
	clears uint64
	drops  map[string]uint64
}

// begun is when a read of a machine began, in the memory's own count.
type begun struct{ clears, drops uint64 }

// seen is a read in the terms of the form it was compared in: the documents
// for an intent of patches (machineIn's), else the text (intent.ReadWhole).
type seen struct {
	docs map[string]map[string]any
	text string
}

// read remembers a comparison's read of a machine that began at since. It
// says whether the read stands: not when an apply wrote to the machine, or
// a session began, meanwhile.
func (m *Memory) read(addr string, since begun, s seen) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if since != (begun{m.clears, m.drops[addr]}) {
		return false
	}
	if m.fresh == nil {
		m.fresh = map[string]seen{}
	}
	m.fresh[addr] = s
	return true
}

// begin is what is remembered of a machine as a comparison begins to read
// it. The last read the hub did not take is dropped: this one's report
// may be taken without a read of its own.
func (m *Memory) begin(addr string) (seen, begun) {
	if m == nil {
		return seen{}, begun{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.fresh, addr)
	return m.kept[addr], begun{m.clears, m.drops[addr]}
}

// Taken says that the hub took the machine's last comparison. One it did
// not take leaves the memory as it was: the next is held against that.
func (m *Memory) Taken(addr string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.fresh[addr]
	if !ok {
		return
	}
	if m.kept == nil {
		m.kept = map[string]seen{}
	}
	m.kept[addr] = s
	delete(m.fresh, addr)
}

// Forget drops a machine's reads: an apply is about to write to it, or its
// step ended and Talos may have taken a try back.
func (m *Memory) Forget(addr string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.fresh, addr)
	delete(m.kept, addr)
	if m.drops == nil {
		m.drops = map[string]uint64{}
	}
	m.drops[addr]++
}

// Clear drops every machine's reads: a new session began.
func (m *Memory) Clear() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fresh, m.kept = nil, nil
	m.clears++
}

// Changed says whether the machine, whose configuration now is raw, holds
// another value than at its last comparison the hub took, at a path of the
// leaves that does not match. False when nothing is remembered of it.
func (m *Memory) Changed(addr string, raw []byte, tag string, leaves []intent.Leaf) (bool, error) {
	m.mu.Lock()
	was := m.kept[addr]
	m.mu.Unlock()
	if was.docs == nil {
		return false, nil
	}
	out, held, _, err := machineHeld(raw, tag, leaves)
	if err != nil {
		return false, err
	}
	markDocs(out, held, leaves, was.docs)
	for _, r := range out {
		if r.Changed {
			return true, nil
		}
	}
	return false, nil
}

// markDocs marks each result that does not match where the machine held
// another value in was. held is of the results that do not match, in their
// order.
func markDocs(out []linkclient.PathResult, held []Held, leaves []intent.Leaf, was map[string]map[string]any) {
	if was == nil {
		return
	}
	n := 0
	for i := range out {
		if out[i].State == linkclient.Matches {
			continue
		}
		before, err := heldAt(was, leaves[i])
		out[i].Changed = err == nil && before != held[n].Value
		n++
	}
}

// changedText says of each difference whether the machine held another value
// there in was, the text of its last read: a path that did not differ from
// the rendering then, or differed with another value.
func changedText(rendered wholeimport.Rendering, was string, diffs []wholeimport.Difference, held []string) []bool {
	out := make([]bool, len(diffs))
	if was == "" {
		return out
	}
	old, oldHeld, err := wholeimport.CompareHeld(rendered, was)
	if err != nil {
		return out
	}
	type at struct{ doc, path string }
	type had struct{ state, value string }
	before := make(map[at]had, len(old))
	for i, d := range old {
		before[at{d.Path.Document, d.Path.Path}] = had{d.State, oldHeld[i]}
	}
	for i, d := range diffs {
		h, ok := before[at{d.Path.Document, d.Path.Path}]
		out[i] = !ok || h != had{d.State, held[i]}
	}
	return out
}
