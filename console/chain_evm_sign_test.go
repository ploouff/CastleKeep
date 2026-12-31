//go:build !js

package main

// Local signing (nodes/evm_sign.go): the separate programs on Polygon with the
// node's impersonation switched off, so every transaction the exchange and
// the wallet send must be signed by them, as on a public network.

import (
	"encoding/json"
	"strings"
	"testing"

	"castlekeep-console/rules"
)

func TestSplitSignedLocally(t *testing.T) {
	s := newSplitEth(t, "pol")
	xe, we := s.x.EVM["pol"], s.w.EVM["pol"]
	xe.C.SignLocal, we.C.SignLocal = true, true
	for _, a := range []string{xe.Addr, we.Addr} {
		if _, err := s.ee.Call(s.ee.Client+"_stopImpersonatingAccount", a); err != nil {
			t.Fatal(err)
		}
	}
	s.open()
	s.ok(s.w.Capacity("pol", oneCoin)) // the exchange signs its fund()
	s.mine(1)
	s.ok(s.w.Order("pol", "sell", 30_000_000))
	s.ok(s.w.Settle("pol"))
	s.mine(1)
	if _, _, _, closed := s.w.EthVault("pol"); closed != "settled" {
		t.Fatalf("vault: %q", closed)
	}
	raw, err := s.ee.Call("eth_getTransactionByHash", we.Vault.CloseTx)
	if err != nil {
		t.Fatal(err)
	}
	var tx struct{ Type, From string }
	json.Unmarshal(raw, &tx)
	if tx.Type != "0x2" || !strings.EqualFold(tx.From, we.Addr) {
		t.Fatalf("settlement: type %s from %s, want 0x2 from %s", tx.Type, tx.From, we.Addr)
	}
	if s.ee.Receipt(we.Vault.CloseTx) != 1 {
		t.Fatal("the settlement didn't succeed")
	}
	s.within("settled after selling 0.3 (less the capacity fee)", -30_000_000-rules.CapacityFee(oneCoin))
}
