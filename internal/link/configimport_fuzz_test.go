package link

import (
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// FuzzImportReads drives the hub's pool of config import reads not yet
// whole: four bytes an operation (what, which cluster and session, which
// total, how large), of up to 96 operations: enough to pass both bounds. After each the pool must
// count exactly what it holds, inside both of its bounds.
func FuzzImportReads(f *testing.F) {
	f.Add([]byte{0, 0, 1, 1, 0, 0, 1, 1})
	f.Add([]byte{0, 0, 3, 200, 0, 1, 3, 200, 1, 0, 0, 0, 0, 5, 2, 9})
	f.Add([]byte{0, 0, 3, 255, 0, 0, 2, 255, 2, 0, 0, 0, 3, 4, 0, 0, 4, 0, 0, 0})
	f.Add([]byte(strings.Repeat("\x00\x00\xff\xff", 20) + strings.Repeat("\x00\x01\xff\xff", 20) + strings.Repeat("\x00\x02\xff\xff", 20)))
	// Five clusters near the bound of one read each: past the bound of all.
	var five strings.Builder
	for who := range 5 {
		five.WriteString(strings.Repeat("\x00"+string(rune(who))+"\xff\xff", 16))
	}
	f.Add([]byte(five.String()))
	big := strings.Repeat("a", maxConfigImportText)
	f.Fuzz(func(t *testing.T, ops []byte) {
		var r importReads
		now := time.Unix(1_800_000_000, 0)
		for i := 0; i+3 < len(ops) && i < 4*96; i += 4 {
			what, who, total, size := ops[i], ops[i+1], int(ops[i+2])+1, int(ops[i+3])<<12
			cluster := string(rune('a' + who%6))
			epoch := int64(who/6%3) + 1
			request := "ci-" + string(rune('0'+who/18%2))
			switch what % 5 {
			case 0:
				m := &linkv1alpha1.ConfigImportMachine{Machine: "10.0.0.1", Text: big[:size]}
				whole, err := r.add(cluster, epoch, request, total, m, now)
				if whole != nil && (err != nil || len(whole) != total) {
					t.Fatalf("a read of %d machines given whole with %d, %v", total, len(whole), err)
				}
			case 1:
				r.drop(cluster)
			case 2:
				r.dropOf(cluster, epoch)
			case 3:
				r.dropRead(cluster, epoch, request)
			case 4:
				now = now.Add(time.Duration(size>>12) * 5 * time.Second)
			}
			sum := 0
			for c, p := range r.by {
				held := 0
				for _, m := range p.machines {
					held += importMachineSize(m)
				}
				if held != p.bytes || held > maxConfigImportPendingRead {
					t.Fatalf("cluster %s: %d bytes held, %d counted", c, held, p.bytes)
				}
				if len(p.machines) >= p.total {
					t.Fatalf("cluster %s: a whole read is still held", c)
				}
				sum += held
			}
			if sum != r.bytes || sum > maxConfigImportPending {
				t.Fatalf("%d bytes held, %d counted", sum, r.bytes)
			}
		}
	})
}

// FuzzConfigImportRead gives the form check of a config import's read any
// message: what it takes is inside the bounds the pool and the API's side
// count on, and names a machine's text or why there is none.
func FuzzConfigImportRead(f *testing.F) {
	id := "ci-" + strings.Repeat("0a", 12)
	for _, m := range []*linkv1alpha1.ConfigImportReadRequest{
		{Epoch: 1, Stream: "s", Request: id, TooLarge: true},
		{Epoch: 1, Stream: "s", Request: id, Total: 1, Machine: &linkv1alpha1.ConfigImportMachine{Machine: "10.0.0.1", Role: "worker", Text: "version: v1alpha1\n"}},
		{Epoch: 1, Stream: "s", Request: id, Total: 2, Machine: &linkv1alpha1.ConfigImportMachine{Machine: "10.0.0.1", Reason: "keyMaterial"}},
		{Epoch: 1, Stream: "s", Request: id, Total: 1, Machine: &linkv1alpha1.ConfigImportMachine{Machine: "10.0.0.1", Text: "a: b\n", Settings: "machine: {}\n", Contract: "1.14",
			Rendered: "a: b\n", RenderedVersion: 3}},
		// Not taken: a text and settings each inside the bound and past it
		// together, and one machine more than a read has.
		{Epoch: 1, Stream: "s", Request: id, Total: 1, Machine: &linkv1alpha1.ConfigImportMachine{Machine: "10.0.0.1", Contract: "1.14",
			Text: strings.Repeat("a", maxConfigImportText/2+1), Settings: strings.Repeat("a", maxConfigImportText/2+1)}},
		{Epoch: 1, Stream: "s", Request: id, Total: maxConfigImportMachines + 1, Machine: &linkv1alpha1.ConfigImportMachine{Machine: "10.0.0.1", Text: "a: b\n"}},
	} {
		b, err := proto.Marshal(m)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		var req linkv1alpha1.ConfigImportReadRequest
		if proto.Unmarshal(b, &req) != nil || !configImportReadForm(&req) {
			return
		}
		m := req.GetMachine()
		if req.GetTooLarge() {
			if m != nil {
				t.Fatal("a read too large with a machine")
			}
			return
		}
		if int64(req.GetEpoch()) <= 0 || req.GetTotal() == 0 || req.GetTotal() > maxConfigImportMachines {
			t.Fatalf("epoch %d, total %d", req.GetEpoch(), req.GetTotal())
		}
		if (m.GetText() == "") == (m.GetReason() == "") {
			t.Fatal("neither a text nor a reason, or both")
		}
		if len(m.GetText())+len(m.GetSettings())+len(m.GetRendered()) > maxConfigImportText {
			t.Fatal("a read past its bound")
		}
	})
}
