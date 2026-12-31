//go:build !js

package main

// Fee tests (nodes/btc_fees.go).

import (
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
)

// TestDepositFeeBySize: a deposit that spends many small coins pays the fee
// rate for its size (nodes/btc_fees.go), not the flat 1,000 units, which at about
// 1,600 vB would be under the minimum the node relays.
func TestDepositFeeBySize(t *testing.T) {
	old := nodes.FeeCacheFor
	nodes.FeeCacheFor = 0
	t.Cleanup(func() { nodes.FeeCacheFor = old })
	s := newSplit(t, "btc")
	wc := s.w.Chains["btc"]
	for i := 0; i < 25; i++ {
		s.w.Mu.Lock()
		addr := wc.HD.Fresh()
		s.w.Mu.Unlock()
		op, err := s.eng.Faucet(addr, basics.Unit/100)
		s.ok(err)
		s.w.AddCoins("btc", op, basics.Unit/100)
	}
	s.mine(1)
	rate, _ := wc.C.FeeRate()
	// 2 coins from newSplit, then 20 of the small ones.
	s.w.Mu.Lock()
	tx, err := wc.BuildDeposit(wc.HD.Fresh(), 2*basics.Unit+basics.Unit/5)
	s.w.Mu.Unlock()
	s.ok(err)
	var in, out int64
	for _, ti := range tx.TxIn {
		v, ok := wc.C.Unspent(ti.PreviousOutPoint)
		if !ok {
			t.Fatal("the deposit spends a coin that isn't there")
		}
		in += v
	}
	for _, o := range tx.TxOut {
		out += o.Value
	}
	vb := nodes.Vsize(tx)
	if len(tx.TxIn) < 20 || vb < 1300 {
		t.Fatalf("expected a big deposit: %d inputs, %d vB", len(tx.TxIn), vb)
	}
	if fee := in - out; fee < rate*vb || fee > rate*vb+rate*10 {
		t.Fatalf("fee %d for %d vB at %d sat/vB", fee, vb, rate)
	}
	s.ok(wc.C.Send(tx))
	s.mine(1)
	if n, ok := wc.C.Seen(tx.TxHash()); !ok || n < 1 {
		t.Fatal("the deposit didn't confirm")
	}
	// Not enough for the fee: a clear message.
	all := s.w.Balance("btc")
	s.w.Mu.Lock()
	_, err = wc.BuildDeposit(make([]byte, 34), all)
	s.w.Mu.Unlock()
	s.refused(err, "also needs a network fee")
}
