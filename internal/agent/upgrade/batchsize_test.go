package upgrade

import "testing"

// The workers that go at once after the first: a number, or a part of the
// chosen workers in percent, rounded up, never none, and never more than 50
// machines (the contract's words on workersAtOnce). The sizes are counted by
// hand.
func TestTheSizeOfAnUpgradeBatch(t *testing.T) {
	for _, tc := range []struct {
		name           string
		count, percent int
		workers, want  int
	}{
		{"nothing asked", 0, 0, 25, 1},
		{"a number", 5, 0, 25, 5},
		{"a number above the workers there are", 5, 0, 2, 5},
		{"10% of 25 is 2.5", 0, 10, 25, 3},
		{"10% of 20 is 2", 0, 10, 20, 2},
		{"10% of 21 is 2.1", 0, 10, 21, 3},
		{"1% of 3", 0, 1, 3, 1},
		{"1% of 100", 0, 1, 100, 1},
		{"1% of 101 is 1.01", 0, 1, 101, 2},
		{"50% of 100", 0, 50, 100, 50},
		{"50% of 101 would be 51", 0, 50, 101, 50},
		{"50% of 1000 would be 500", 0, 50, 1000, 50},
		{"a percentage of no workers", 0, 10, 0, 1},
	} {
		if got := (Request{BatchCount: tc.count, BatchPercent: tc.percent}).batchSize(tc.workers); got != tc.want {
			t.Errorf("%s: %d at once, want %d", tc.name, got, tc.want)
		}
	}
}
