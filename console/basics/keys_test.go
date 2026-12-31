//go:build !js

package basics

import (
	"sync"
	"testing"

	"github.com/btcsuite/btcd/chaincfg/chainhash"
)

// TestEventNumbers: the page tells new events by their number, so numbers
// keep going up when the oldest events are dropped, and with two tabs at once.
func TestEventNumbers(t *testing.T) {
	var l EventLog
	var wg sync.WaitGroup
	for tab := 0; tab < 2; tab++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < eventsKeep; i++ {
				l.Add(1, "ok", "something", "", "")
			}
		}()
	}
	wg.Wait()
	ev := l.Shown()
	if len(ev) != eventsKeep {
		t.Fatalf("%d events are kept", len(ev))
	}
	for i, e := range ev {
		if e.ID != eventsKeep+1+i {
			t.Fatalf("event %d has number %d", i, e.ID)
		}
	}
}

var _ = chainhash.Hash{}
