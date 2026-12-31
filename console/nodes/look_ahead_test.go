//go:build !js

package nodes

import (
	"fmt"
	"testing"
	"time"
)

// TestTurns: every vault gets its turn, soon enough.
func TestTurns(t *testing.T) {
	names := func(n int) (out []string) {
		for i := 0; i < n; i++ {
			out = append(out, fmt.Sprintf("v%d", i))
		}
		return
	}
	now := time.Unix(1_800_000_000, 0)
	for _, n := range []int{0, 1, 7, 8, 9, 50, 301} {
		for _, window := range []int64{60, 600, 3600, 86400} {
			var r Turns
			last := map[string]time.Time{}
			start, most, longest := now, publicTurn(n, window), time.Duration(0)
			for ; now.Sub(start) < time.Duration(window)*time.Second*2; now = now.Add(time.Second) {
				got := r.next(names(n), most, 4*time.Second, now)
				if len(got) > max(most, 0) {
					t.Fatalf("%d vaults: %d at a time, more than %d", n, len(got), most)
				}
				for _, name := range got {
					from, seen := last[name]
					if !seen {
						from = start
					}
					longest = max(longest, now.Sub(from))
					last[name] = now
				}
			}
			if len(last) != n {
				t.Errorf("%d vaults, window %d s: only %d got a turn", n, window, len(last))
			}
			if longest > time.Duration(window)*time.Second*2/5 {
				t.Errorf("%d vaults, window %d s: one waited %s", n, window, longest)
			}
		}
	}
	// some go and others come: the turns carry on
	var r Turns
	all, seen := names(100), map[string]bool{}
	for i := 0; i < 30; i++ {
		for _, n := range r.next(append([]string(nil), all[i:]...), 5, 0, now) {
			seen[n] = true
		}
	}
	for _, n := range all[30:] {
		if !seen[n] {
			t.Errorf("%s never got a turn", n)
		}
	}
}
