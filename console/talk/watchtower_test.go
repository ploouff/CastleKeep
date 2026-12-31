//go:build !js

package talk

import (
	"testing"

	"github.com/btcsuite/btcd/chaincfg/chainhash"
)

// TestTowerAsks: the watchtower looks for the exit requests, not for every
// old state, unless the wallet is an old one that didn't say which is which.
func TestTowerAsks(t *testing.T) {
	id := func(b byte) string { return chainhash.Hash{b}.String() }
	v := &TowerUTXOVault{Gens: []*TowerGen{{ExitTxid: id(1)}, {ExitTxid: id(2)}, {ExitTxid: "nonsense"}}}
	for i := byte(0); i < 40; i++ {
		v.Breaches = append(v.Breaches, &TowerBreach{StateTxid: id(100 + i), Exit: id(1 + i%3)})
	}
	if got := v.Asks(); len(got) != 3 { // (the third exit request is in no Gens)
		t.Errorf("it looks for %d transactions, not 3", len(got))
	}
	v.Breaches = append(v.Breaches, &TowerBreach{StateTxid: id(200)}, &TowerBreach{StateTxid: id(201), Sent: "x"})
	got := v.Asks()
	if len(got) != 4 || got[3] != (chainhash.Hash{200}) {
		t.Errorf("with one from an old wallet it looks for %v", got)
	}
}
