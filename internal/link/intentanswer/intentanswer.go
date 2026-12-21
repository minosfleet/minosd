// Package intentanswer holds the one bound of the answer to an agent's
// read of its cluster's intent: the agent reads up to it, and the hub
// keeps and gives no intent past it. It imports nothing of the hub or of
// the agent, so that both build it.
package intentanswer

import (
	"math"
	"strings"

	"google.golang.org/protobuf/proto"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// MaxBytes is the largest answer to an agent's read of its
// cluster's intent, on the wire: the contract's 256 KiB of a text and
// 4 KiB for the rest. Every agent that reads the intent reads at most
// this much of one answer, so the hub keeps no intent whose answer could
// be larger (Bound) and gives none that is (Size).
const MaxBytes = 256<<10 + 4<<10

// LongestAddress is the longest address the hub may resolve a layer's
// machine to: an IP address without a zone, in its longest text form.
const LongestAddress = 45

// Size is the size on the wire of the answer that gives in.
func Size(in *linkv1alpha1.ClusterIntent) int {
	return proto.Size(&linkv1alpha1.IntentResponse{Reply: &linkv1alpha1.IntentResponse_Intent{Intent: in}})
}

// DigestBytes is the length of a digest on the link: "sha256:" and 64 hex
// digits.
const DigestBytes = len("sha256:") + 64

// Bound is the size of the largest answer the hub may give for
// in, whatever it resolves later: the address of every layer for one
// machine at LongestAddress bytes, the version at its widest, and every
// digest at DigestBytes, as the link always carries them, and the address
// of every member at LongestAddress bytes. A layer that names no machine
// is counted as it is. in is not changed.
func Bound(in *linkv1alpha1.ClusterIntent) int {
	wide := proto.Clone(in).(*linkv1alpha1.ClusterIntent)
	wide.Version = math.MaxUint64
	digest := strings.Repeat("d", DigestBytes)
	wide.Digest = digest
	addr := strings.Repeat("a", LongestAddress)
	for _, l := range wide.GetLayers() {
		l.Digest = digest
		switch t := l.GetTarget().(type) {
		case *linkv1alpha1.IntentLayer_Machine:
			if t.Machine == nil {
				t.Machine = &linkv1alpha1.IntentLayerMachine{}
			}
			t.Machine.Address = addr
		case *linkv1alpha1.IntentLayer_Match:
			if t.Match == nil {
				t.Match = &linkv1alpha1.IntentLayerMatch{}
			}
			t.Match.Resolved = addr
		}
	}
	// So is the machine of every member.
	for _, m := range wide.GetMembers() {
		if m.Match == nil {
			m.Match = &linkv1alpha1.IntentLayerMatch{}
		}
		m.Match.Resolved = addr
	}
	return Size(wide)
}
