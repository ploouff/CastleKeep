//go:build !js

package nodes

import (
	"testing"
)

// TestFeeRateFromWaiting: the rate that gets into the next block, from the
// transactions waiting for one.
func TestFeeRateFromWaiting(t *testing.T) {
	if r, busy := nextBlockRate(nil); r != minFeeRate || busy {
		t.Fatalf("nothing waiting: %d %v", r, busy)
	}
	// Half a block at 50 sat/vB: there's room, so the minimum.
	if r, busy := nextBlockRate([]waiting{{50 * 500_000, 500_000}}); r != minFeeRate || busy {
		t.Fatalf("half a block waiting: %d %v", r, busy)
	}
	// 0.6 of a block at 40, 0.6 at 10, 0.5 at 3: the block runs out in the
	// ones at 10, so 11 gets in.
	all := []waiting{{3 * 500_000, 500_000}, {40 * 600_000, 600_000}, {10 * 600_000, 600_000}}
	if r, busy := nextBlockRate(all); r != 11 || !busy {
		t.Fatalf("a block and a half waiting: %d %v", r, busy)
	}
	if all[0].fee != 3*500_000 {
		t.Fatal("nextBlockRate reordered the caller's list")
	}
}
