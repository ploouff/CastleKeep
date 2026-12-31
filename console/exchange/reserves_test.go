//go:build !js

package exchange

import (
	"testing"
	"time"

	"castlekeep-console/nodes"
)

// The first snapshot comes within a minute of someone having something,
// not an hour after the exchange's first look found no one.
func TestReservesFirstSnapshot(t *testing.T) {
	x, err := NewExchange(map[string]nodes.UTXOConfig{}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	x.DefaultReserves()
	start := time.Now()
	x.Mu.Lock()
	defer x.Mu.Unlock()
	if !x.Snaps.On || x.Snaps.Chain != "" {
		t.Fatalf("default with no EVM chain: %+v", x.Snaps)
	}
	x.reservesTick(start)
	if len(x.Snaps.Snaps) != 0 {
		t.Fatal("a snapshot with no one in it")
	}
	x.cashMove("alice-1", 500)
	x.reservesTick(start.Add(30 * time.Second))
	if len(x.Snaps.Snaps) != 0 {
		t.Fatal("looked again before a minute")
	}
	x.reservesTick(start.Add(61 * time.Second))
	if len(x.Snaps.Snaps) != 1 || x.Snaps.Snaps[0].Pub.Sums[0] != 500 || x.Snaps.Snaps[0].Pub.Anchor != nil {
		t.Fatalf("snapshots %d", len(x.Snaps.Snaps))
	}
	// After that, once an hour at most.
	x.cashMove("alice-1", 1)
	x.reservesTick(start.Add(10 * time.Minute))
	if len(x.Snaps.Snaps) != 1 {
		t.Fatal("a second snapshot within the hour")
	}
}
