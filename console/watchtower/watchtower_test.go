//go:build !js

package watchtower

import (
	"net/http/httptest"
	"strings"
	"testing"

	"castlekeep-console/door"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
)

// The watchtower never goes back to an older state, and only takes updates
// from the wallet that signed up with it.
func TestTowerRules(t *testing.T) {
	tw, err := NewTower(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(tw.Handler())
	t.Cleanup(srv.Close)
	exit := chainhash.Hash{1}
	spend := func(prev wire.OutPoint) string {
		tx := wire.NewMsgTx(2)
		tx.AddTxIn(wire.NewTxIn(&prev, nil, nil))
		tx.AddTxOut(wire.NewTxOut(1000, []byte{0x51}))
		return nodes.TxHex(tx)
	}
	tok := strings.Repeat("ab", 16)
	put := func(token string, g talk.TowerGen, b ...*talk.TowerBreach) error {
		return door.CallAs("the watchtower", door.TowerClient, srv.URL, "/v1/tower/update", talk.TowerUpdate{Wallet: "alice-1", Token: token,
			UTXO: []*talk.TowerUTXOVault{{Chain: "btc", VaultID: "v1", Gens: []*talk.TowerGen{&g}, Breaches: b}}}, &talk.TowerStatus{})
	}
	latest := func() *talk.TowerGen { return tw.Wallets["alice-1"].UTXO["btc/v1"].Gens[0] }
	if err := put(tok, talk.TowerGen{ExitTxid: exit.String(), LatestIndex: 3}); err != nil {
		t.Fatal(err)
	}
	// An older state with a payout must not replace the newer one.
	if err := put(tok, talk.TowerGen{ExitTxid: exit.String(), LatestIndex: 2, Latest: spend(wire.OutPoint{Hash: exit})}); err != nil {
		t.Fatal(err)
	}
	if g := latest(); g.LatestIndex != 3 || g.Latest != "" {
		t.Fatalf("went back to an older state: %+v", g)
	}
	if err := put(tok, talk.TowerGen{ExitTxid: exit.String(), LatestIndex: 4, Latest: spend(wire.OutPoint{Hash: exit})}); err != nil {
		t.Fatal(err)
	}
	if g := latest(); g.LatestIndex != 4 || g.Latest == "" {
		t.Fatalf("didn't take the newer state: %+v", g)
	}
	err = put(strings.Repeat("cd", 16), talk.TowerGen{ExitTxid: exit.String(), LatestIndex: 9})
	if err == nil || !strings.Contains(err.Error(), "Wrong token") {
		t.Fatalf("another token was accepted: %v", err)
	}
	err = put(tok, talk.TowerGen{ExitTxid: exit.String(), LatestIndex: 5, Latest: spend(wire.OutPoint{Hash: chainhash.Hash{2}})})
	if err == nil || !strings.Contains(err.Error(), "doesn't spend its exit request") {
		t.Fatalf("a state that doesn't spend the exit was accepted: %v", err)
	}
	bad := &talk.TowerBreach{Index: 1, StateTxid: chainhash.Hash{3}.String(), Sweep: spend(wire.OutPoint{Hash: chainhash.Hash{4}})}
	err = put(tok, talk.TowerGen{ExitTxid: exit.String(), LatestIndex: 4}, bad)
	if err == nil || !strings.Contains(err.Error(), "doesn't spend that state") {
		t.Fatalf("a sweep of another transaction was accepted: %v", err)
	}
	if g := latest(); g.LatestIndex != 4 || g.Latest == "" {
		t.Fatalf("a refused update changed something: %+v", g)
	}
}
