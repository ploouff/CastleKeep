package main

// Fee estimates and speeding up waiting transactions (Bitcoin and Litecoin,
// separate programs).
//
// Most vault transactions are signed by both sides long before they are
// sent (the exit request, the pay-back, each state), so their fee is fixed
// when they are signed (txFee). If fees rise, one of them can sit unconfirmed.
// The way out is "child pays for parent": spend one of your own outputs of
// the waiting transaction in a new transaction with a higher fee. Miners take
// both together, for the combined fee.
//
// For that, every transaction the user may need to hurry must have an output
// only the user can spend at once:
//   - the exit request now carries a small anchor output for each side
//     (anchorAmt, vaults opened since this change; vault_btc.go);
//   - the exchange's copy of a state, the pay-back and a settlement pay the
//     user's share straight to the user's wallet;
//   - the deposit pays change back to the wallet.
//
// The fee rate (feeEstimate) is the node's estimate when it has one. btcd
// often has none (it needs to have watched blocks fill up), so the wallet
// then looks at the transactions waiting for a block: if they all fit in the
// next block, the minimum is enough; if not, it pays a little more than the
// last one that would still fit. Transactions a side builds alone (the
// deposit, starter coins) pay that rate for their size, and at least the flat
// txFee the vault's own transactions pay.
//
// Test networks only. Not audited.

import (
	"fmt"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/btcsuite/btcd/btcjson"
	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
)

const (
	anchorAmt      = 330 // an anchor output: the smallest a Taproot output may be
	minFeeRate     = 2   // sat/vB used when the node has no estimate
	feeRateTarget  = 6   // blocks: estimate for confirmation within about an hour (BTC)
	bumpAfter      = 2   // blocks a transaction may wait before the watchtower speeds it up
	childInputVB   = 68  // a SegWit v0 (P2WPKH) input, in virtual bytes; a Taproot one is 58
	childOutputVB  = 43  // a Taproot output
	childOverheadB = 11  // version, counts, locktime, segwit marker
	maxFeeRate     = 500 // sat/vB: an estimate above this is treated as a mistake
	blockVB        = 1_000_000
)

// feeCacheFor is how long an estimate is reused: the page asks on every
// refresh, and reading the waiting transactions each time would be a lot of
// calls on a busy network. Tests set it to 0.
var feeCacheFor = 30 * time.Second

// feeEst is the last fee estimate of a chain connection.
type feeEst struct {
	mu   sync.Mutex
	at   time.Time
	rate int64
	from string // "node", "mempool", or "" when there was no estimate
	note string // for the page
}

// feeRate is the fee rate to pay, in sat/vB (feeEstimate). estimated is
// false when neither the node nor the waiting transactions gave one and
// minFeeRate is used.
func (c *chainConn) feeRate() (rate int64, estimated bool) {
	r, from, _ := c.feeEstimate()
	return r, from != ""
}

// feeEstimate is the node's estimate (for a block within about an hour);
// else what the waiting transactions say (mempoolRate); else minFeeRate.
func (c *chainConn) feeEstimate() (rate int64, from, note string) {
	c.fee.mu.Lock()
	defer c.fee.mu.Unlock()
	if !c.fee.at.IsZero() && time.Since(c.fee.at) < feeCacheFor {
		return c.fee.rate, c.fee.from, c.fee.note
	}
	rate = minFeeRate
	why := "the node has no fee estimate and the waiting transactions couldn't be read"
	if r, err := c.rpc.EstimateFee(feeRateTarget); err == nil && r > 0 {
		rate, from = int64(math.Ceil(r*1e8/1000)), "node" // coins per kB -> sat per vB
		why = "the node's estimate for a block within about an hour"
	} else if r, n, busy, ok := c.mempoolRate(); ok {
		rate, from = r, "mempool"
		switch {
		case n == 0:
			why = "nothing is waiting for a block, so the minimum is enough"
		case !busy:
			why = fmt.Sprintf("the %d transaction(s) waiting all fit in the next block, so the minimum is enough", n)
		default:
			why = fmt.Sprintf("%d transactions are waiting, more than fit in a block; this rate gets into the next one", n)
		}
	}
	if rate < 1 {
		rate = 1
	}
	if rate > maxFeeRate {
		rate = maxFeeRate
	}
	note = fmt.Sprintf("Network fee: %d sat/vB (%s)", rate, why)
	c.fee.at, c.fee.rate, c.fee.from, c.fee.note = time.Now(), rate, from, note
	return rate, from, note
}

// mempoolRate reads the transactions waiting for a block. If they all fit in
// one block, minFeeRate is enough (busy false). If not, it's 1 sat/vB more
// than the transaction where a block's worth runs out, taking the highest
// rates first, as miners do. n is how many are waiting.
func (c *chainConn) mempoolRate() (rate int64, n int, busy, ok bool) {
	m, err := c.rpc.GetRawMempoolVerbose()
	if err != nil {
		return 0, 0, false, false
	}
	var all []waiting
	for _, e := range m {
		vb := int64(e.Vsize)
		if vb == 0 {
			vb = (int64(e.Weight) + 3) / 4
		}
		if vb == 0 {
			vb = int64(e.Size)
		}
		if vb <= 0 {
			continue
		}
		a, _ := btcutil.NewAmount(e.Fee)
		all = append(all, waiting{int64(a), vb})
	}
	rate, busy = nextBlockRate(all)
	return rate, len(all), busy, true
}

// waiting is a transaction waiting for a block: its fee and size.
type waiting struct{ fee, vb int64 }

// nextBlockRate is the rate that gets into the next block, given what's
// waiting (see mempoolRate).
func nextBlockRate(all []waiting) (rate int64, busy bool) {
	var total int64
	for _, t := range all {
		total += t.vb
	}
	if total <= blockVB {
		return minFeeRate, false
	}
	all = append([]waiting(nil), all...)
	// highest rate first: a.fee/a.vb > b.fee/b.vb
	sort.Slice(all, func(i, j int) bool { return all[i].fee*all[j].vb > all[j].fee*all[i].vb })
	var used int64
	for _, t := range all {
		if used += t.vb; used > blockVB {
			rate = t.fee/t.vb + 1
			break
		}
	}
	return max(rate, minFeeRate), true
}

// feeNote describes the current fee estimate for the page.
func (c *chainConn) feeNote() string {
	_, _, note := c.feeEstimate()
	return note
}

// feeFor is the fee for a transaction of vb virtual bytes at the current
// rate, and at least txFee (what the vault's own transactions pay).
func (c *chainConn) feeFor(vb int64) int64 {
	r, _ := c.feeRate()
	if f := r * vb; f > txFee {
		return f
	}
	return txFee
}

// vsize is a signed transaction's size in virtual bytes.
func vsize(tx *wire.MsgTx) int64 {
	base, total := tx.SerializeSizeStripped(), tx.SerializeSize()
	return int64((3*base + total + 3) / 4)
}

// inputVB is about how many virtual bytes spending a coin with script adds.
func inputVB(script []byte) int64 {
	if len(script) == 22 { // P2WPKH: 0 <20 bytes>
		return childInputVB
	}
	return 58 // Taproot key path
}

// waiting reports whether tx is in the mempool (sent, not yet in a block),
// the fee it pays and its size as sent (with signatures), in vbytes.
func (c *chainConn) waiting(tx *wire.MsgTx) (fee, vb int64, ok bool) {
	if tx == nil {
		return 0, 0, false
	}
	m, err := c.rpc.GetRawMempoolVerbose()
	if err != nil {
		return 0, 0, false
	}
	return m.waiting(tx)
}

// mempool is what's waiting for a block, by transaction.
type mempool map[string]btcjson.GetRawMempoolVerboseResult

func (m mempool) waiting(tx *wire.MsgTx) (fee, vb int64, ok bool) {
	e, ok := m[tx.TxHash().String()]
	if !ok {
		return 0, 0, false
	}
	a, _ := btcutil.NewAmount(e.Fee)
	vb = int64(e.Vsize)
	if vb == 0 {
		vb = (int64(e.Weight) + 3) / 4
	}
	if vb == 0 {
		vb = int64(e.Size)
	}
	return int64(a), vb, true
}

// bumpable lists the user's transactions on this chain that are waiting for
// a block and have an output the wallet can spend at once (w.mu held).
func (wc *wChain) bumpable() []*wire.MsgTx {
	var cands []*wire.MsgTx
	for _, v := range wc.vaults() {
		cands = append(cands, v.fund, v.settleTx, v.closeTx, v.spliceTx)
		for _, g := range v.gens {
			cands = append(cands, g.exitTx, g.refundTx)
		}
		for _, s := range v.states {
			cands = append(cands, s.etx)
		}
	}
	seen := map[chainhash.Hash]bool{}
	var out []*wire.MsgTx
	var pool mempool // read once for all of them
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
			if pool, err = wc.c.rpc.GetRawMempoolVerbose(); err != nil || len(pool) == 0 {
				return nil
			}
		}
		if pool.hasChild(tx) {
			continue
		}
		if _, _, ok := pool.waiting(tx); ok {
			out = append(out, tx)
		}
	}
	return out
}

// hasChild reports whether a transaction in the mempool spends an output of tx.
func (m mempool) hasChild(tx *wire.MsgTx) bool {
	id := tx.TxHash().String()
	for _, e := range m {
		for _, d := range e.Depends {
			if d == id {
				return true
			}
		}
	}
	return false
}

// payIndex is the first output of tx that pays the wallet, or -1.
func (wc *wChain) payIndex(tx *wire.MsgTx) int {
	for i, o := range tx.TxOut {
		if wc.ours(o.PkScript) {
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
	pfee, pv, ok := wc.c.waiting(parent)
	if !ok {
		return 0, userErr("That transaction isn't waiting for a block any more.")
	}
	pi := wc.payIndex(parent)
	if pi < 0 {
		return 0, userErr("That transaction has no output your wallet can spend.")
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
		cv := int64(childOverheadB + childOutputVB + childInputVB*len(child.TxIn))
		fee := rate*(pv+cv) - pfee
		if fee < rate*cv {
			fee = rate * cv // the child must pay its own way too
		}
		return fee
	}
	// Add confirmed wallet coins until the output stays above the dust limit
	// (one at a time, since each input adds to the fee).
	for in-need() <= anchorAmt {
		coins, got := wc.pick(1, true, prevs)
		if got == 0 {
			break
		}
		for _, u := range coins {
			add(u.op, u.amt, wc.scriptOf(u))
			in += u.amt
		}
	}
	fee := need()
	if in-fee <= anchorAmt {
		return 0, userErr("Your wallet needs about %s more to pay for speeding this up.", fmtCoin(fee+anchorAmt-in+1, wc.cfg.Info.Ticker))
	}
	child.AddTxOut(wire.NewTxOut(in-fee, wc.hd.fresh()))
	if err := wc.signInputs(child, prevs); err != nil {
		return 0, err
	}
	wc.learn(parent)
	return fee, w.post(wc, child, nil)
}

// SpeedUp speeds up every one of the user's waiting transactions on chain,
// at the node's fee estimate (or minFeeRate), at least twice what each
// already pays. It returns a summary for the page.
func (w *Wallet) SpeedUp(chain string) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	wc, err := w.chain(chain)
	if err != nil {
		return "", err
	}
	txs := wc.bumpable()
	if len(txs) == 0 {
		return "", userErr("None of your transactions is waiting for a block.")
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
		if v := wc.vault; v != nil {
			v.log("Sped up %s with a child transaction paying %s", tx.TxHash().String()[:12], fmtCoin(fee, wc.cfg.Info.Ticker))
		}
	}
	if n == 0 {
		return "", last
	}
	return fmt.Sprintf("Sped up %d waiting transaction(s); the extra fee is %s", n, fmtCoin(total, wc.cfg.Info.Ticker)), nil
}

// targetRate is the rate to bump tx to: the estimate, and at least twice the
// rate tx pays now.
func (wc *wChain) targetRate(tx *wire.MsgTx) int64 {
	r, _ := wc.c.feeRate()
	if fee, vb, ok := wc.c.waiting(tx); ok && vb > 0 {
		if now := (fee + vb - 1) / vb; 2*now > r {
			r = 2 * now
		}
	}
	return r
}

// autoBump is the watchtower's part: during an exit, a transaction of ours
// that has waited bumpAfter blocks is sped up once (w.mu held).
func (w *Wallet) autoBump(wc *wChain) {
	v := wc.vault
	if !w.WT || v == nil || v.closed != "" || !v.exitSent {
		return
	}
	if wc.firstSeen == nil {
		wc.firstSeen = map[chainhash.Hash]int64{}
	}
	h := wc.c.height()
	for _, tx := range wc.bumpable() {
		id := tx.TxHash()
		first, ok := wc.firstSeen[id]
		if !ok {
			wc.firstSeen[id] = h
			continue
		}
		if first < 0 || h-first < bumpAfter {
			continue
		}
		wc.firstSeen[id] = -1 // once
		if fee, err := w.bump(wc, tx, wc.targetRate(tx)); err == nil {
			v.log("Your watchtower sped up %s, which had waited %d blocks (extra fee %s)", id.String()[:12], h-first, fmtCoin(fee, wc.cfg.Info.Ticker))
		}
	}
}
