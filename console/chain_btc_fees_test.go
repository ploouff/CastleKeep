//go:build !js

package main

// Fee tests (chain_btc_fees.go).

import "testing"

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

// TestDepositFeeBySize: a deposit that spends many small coins pays the fee
// rate for its size (chain_btc_fees.go), not the flat 1,000 units, which at about
// 1,600 vB would be under the minimum the node relays.
func TestDepositFeeBySize(t *testing.T) {
	old := feeCacheFor
	feeCacheFor = 0
	t.Cleanup(func() { feeCacheFor = old })
	s := newSplit(t, "btc")
	wc := s.w.chains["btc"]
	for i := 0; i < 25; i++ {
		s.w.mu.Lock()
		addr := wc.hd.fresh()
		s.w.mu.Unlock()
		op, err := s.eng.Faucet(addr, unit/100)
		s.ok(err)
		s.w.AddCoins("btc", op, unit/100)
	}
	s.mine(1)
	rate, _ := wc.c.feeRate()
	// 2 coins from newSplit, then 20 of the small ones.
	s.w.mu.Lock()
	tx, err := wc.buildDeposit(wc.hd.fresh(), 2*unit+unit/5)
	s.w.mu.Unlock()
	s.ok(err)
	var in, out int64
	for _, ti := range tx.TxIn {
		v, ok := wc.c.unspent(ti.PreviousOutPoint)
		if !ok {
			t.Fatal("the deposit spends a coin that isn't there")
		}
		in += v
	}
	for _, o := range tx.TxOut {
		out += o.Value
	}
	vb := vsize(tx)
	if len(tx.TxIn) < 20 || vb < 1300 {
		t.Fatalf("expected a big deposit: %d inputs, %d vB", len(tx.TxIn), vb)
	}
	if fee := in - out; fee < rate*vb || fee > rate*vb+rate*10 {
		t.Fatalf("fee %d for %d vB at %d sat/vB", fee, vb, rate)
	}
	s.ok(wc.c.send(tx))
	s.mine(1)
	if n, ok := wc.c.seen(tx.TxHash()); !ok || n < 1 {
		t.Fatal("the deposit didn't confirm")
	}
	// Not enough for the fee: a clear message.
	all := s.w.Balance("btc")
	s.w.mu.Lock()
	_, err = wc.buildDeposit(make([]byte, 34), all)
	s.w.mu.Unlock()
	s.refused(err, "also needs a network fee")
}
