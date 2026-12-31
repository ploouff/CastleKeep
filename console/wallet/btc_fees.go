package wallet

import (
	"fmt"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"

	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
)

// Bumpable lists the user's transactions on this chain that are waiting for
// a block and have an output the wallet can spend at once (w.mu held).
func (wc *wChain) Bumpable() []*wire.MsgTx {
	var cands []*wire.MsgTx
	for _, v := range wc.Vaults() {
		cands = append(cands, v.Fund, v.SettleTx, v.CloseTx, v.SpliceTx)
		for _, g := range v.Gens {
			cands = append(cands, g.ExitTx, g.RefundTx)
		}
		for _, s := range v.States {
			cands = append(cands, s.Etx)
		}
	}
	seen := map[chainhash.Hash]bool{}
	var out []*wire.MsgTx
	var pool nodes.Mempool // read once for all of them
	for _, tx := range cands {
		if tx == nil || seen[tx.TxHash()] {
			continue
		}
		seen[tx.TxHash()] = true
		pi := wc.payIndex(tx)
		if pi < 0 {
			continue
		}
		// Once a child spends it (ours or the exchange's anchor), the pair
		// has been sped up.
		if pool == nil {
			var err error
			if pool, err = wc.C.RPC.GetRawMempoolVerbose(); err != nil || len(pool) == 0 {
				return nil
			}
		}
		if pool.HasChild(tx) {
			continue
		}
		if _, _, ok := pool.Waiting(tx); ok {
			out = append(out, tx)
		}
	}
	return out
}

// payIndex is the first output of tx that pays the wallet, or -1.
func (wc *wChain) payIndex(tx *wire.MsgTx) int {
	for i, o := range tx.TxOut {
		if wc.Ours(o.PkScript) {
			return i
		}
	}
	return -1
}

// bump sends a child of parent that pays enough fee for both to reach rate
// (sat/vB). It spends the wallet's output of parent, plus wallet coins if
// that output is too small to pay the fee (w.mu held). It returns the fee the
// child pays.
func (w *Wallet) bump(wc *wChain, parent *wire.MsgTx, rate int64) (int64, error) {
	pfee, pv, ok := wc.C.Waiting(parent)
	if !ok {
		return 0, basics.UserErr("That transaction isn't waiting for a block any more.")
	}
	pi := wc.payIndex(parent)
	if pi < 0 {
		return 0, basics.UserErr("That transaction has no output your wallet can spend.")
	}
	child := wire.NewMsgTx(2)
	prevs := map[wire.OutPoint]*wire.TxOut{}
	add := func(op wire.OutPoint, amt int64, script []byte) {
		child.AddTxIn(wire.NewTxIn(&op, nil, nil))
		prevs[op] = wire.NewTxOut(amt, script)
	}
	pop := wire.OutPoint{Hash: parent.TxHash(), Index: uint32(pi)}
	in := parent.TxOut[pi].Value
	add(pop, in, parent.TxOut[pi].PkScript)
	need := func() int64 {
		cv := int64(nodes.ChildOverheadB + nodes.ChildOutputVB + nodes.ChildInputVB*len(child.TxIn))
		fee := rate*(pv+cv) - pfee
		if fee < rate*cv {
			fee = rate * cv // the child must pay its own way too
		}
		return fee
	}
	// Add confirmed wallet coins until the output stays above the dust limit
	// (one at a time, since each input adds to the fee).
	for in-need() <= nodes.AnchorAmt {
		coins, got := wc.pick(1, true, prevs)
		if got == 0 {
			break
		}
		for _, u := range coins {
			add(u.Op, u.Amt, wc.ScriptOf(u))
			in += u.Amt
		}
	}
	fee := need()
	if in-fee <= nodes.AnchorAmt {
		return 0, basics.UserErr("Your wallet needs about %s more to pay for speeding this up.", basics.FmtCoin(fee+nodes.AnchorAmt-in+1, wc.Cfg.Info.Ticker))
	}
	child.AddTxOut(wire.NewTxOut(in-fee, wc.HD.Fresh()))
	if err := wc.SignInputs(child, prevs); err != nil {
		return 0, err
	}
	wc.Learn(parent)
	return fee, w.post(wc, child, nil)
}

// SpeedUp speeds up every one of the user's waiting transactions on chain,
// at the node's fee estimate (or minFeeRate), at least twice what each
// already pays. It returns a summary for the page.
func (w *Wallet) SpeedUp(chain string) (string, error) {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	wc, err := w.chain(chain)
	if err != nil {
		return "", err
	}
	txs := wc.Bumpable()
	if len(txs) == 0 {
		return "", basics.UserErr("None of your transactions is waiting for a block.")
	}
	n, total := 0, int64(0)
	var last error
	for _, tx := range txs {
		fee, err := w.bump(wc, tx, wc.targetRate(tx))
		if err != nil {
			last = err
			continue
		}
		n++
		total += fee
		if v := wc.Vault; v != nil {
			v.log("Sped up %s with a child transaction paying %s", tx.TxHash().String()[:12], basics.FmtCoin(fee, wc.Cfg.Info.Ticker))
		}
	}
	if n == 0 {
		return "", last
	}
	return fmt.Sprintf("Sped up %d waiting transaction(s); the extra fee is %s", n, basics.FmtCoin(total, wc.Cfg.Info.Ticker)), nil
}

// targetRate is the rate to bump tx to: the estimate, and at least twice the
// rate tx pays now.
func (wc *wChain) targetRate(tx *wire.MsgTx) int64 {
	r, _ := wc.C.FeeRate()
	if fee, vb, ok := wc.C.Waiting(tx); ok && vb > 0 {
		if now := (fee + vb - 1) / vb; 2*now > r {
			r = 2 * now
		}
	}
	return r
}

// autoBump is the watchtower's part: during an exit, a transaction of ours
// that has waited BumpAfter blocks is sped up once (w.mu held).
func (w *Wallet) autoBump(wc *wChain) {
	v := wc.Vault
	if !w.WT || v == nil || v.Closed != "" || !v.ExitSent {
		return
	}
	if wc.FirstSeen == nil {
		wc.FirstSeen = map[chainhash.Hash]int64{}
	}
	h := wc.C.Height()
	for _, tx := range wc.Bumpable() {
		id := tx.TxHash()
		first, ok := wc.FirstSeen[id]
		if !ok {
			wc.FirstSeen[id] = h
			continue
		}
		if first < 0 || h-first < nodes.BumpAfter {
			continue
		}
		wc.FirstSeen[id] = -1 // once
		if fee, err := w.bump(wc, tx, wc.targetRate(tx)); err == nil {
			v.log("Your watchtower sped up %s, which had waited %d blocks (extra fee %s)", id.String()[:12], h-first, basics.FmtCoin(fee, wc.Cfg.Info.Ticker))
		}
	}
}
