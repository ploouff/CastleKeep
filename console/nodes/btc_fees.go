package nodes

// Fee estimates and speeding up waiting transactions (Bitcoin and Litecoin,
// separate programs).
//
// Most vault transactions are signed by both sides long before they are
// sent (the exit request, the pay-back, each state), so their fee is fixed
// when they are signed (TxFee). If fees rise, one of them can sit unconfirmed.
// The way out is "child pays for parent": spend one of your own outputs of
// the waiting transaction in a new transaction with a higher fee. Miners take
// both together, for the combined fee.
//
// For that, every transaction the user may need to hurry must have an output
// only the user can spend at once:
//   - the exit request now carries a small anchor output for each side
//     (AnchorAmt, vaults opened since this change; rules/vault_btc.go);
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
// TxFee the vault's own transactions pay.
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
	"github.com/btcsuite/btcd/wire"
)

const (
	AnchorAmt      = 330 // an anchor output: the smallest a Taproot output may be
	minFeeRate     = 2   // sat/vB used when the node has no estimate
	feeRateTarget  = 6   // blocks: estimate for confirmation within about an hour (BTC)
	BumpAfter      = 2   // blocks a transaction may wait before the watchtower speeds it up
	ChildInputVB   = 68  // a SegWit v0 (P2WPKH) input, in virtual bytes; a Taproot one is 58
	ChildOutputVB  = 43  // a Taproot output
	ChildOverheadB = 11  // version, counts, locktime, segwit marker
	maxFeeRate     = 500 // sat/vB: an estimate above this is treated as a mistake
	blockVB        = 1_000_000
)

// FeeCacheFor is how long an estimate is reused: the page asks on every
// refresh, and reading the waiting transactions each time would be a lot of
// calls on a busy network. Tests set it to 0.
var FeeCacheFor = 30 * time.Second

// feeEst is the last fee estimate of a chain connection.
type feeEst struct {
	mu   sync.Mutex
	at   time.Time
	rate int64
	from string // "node", "mempool", or "" when there was no estimate
	note string // for the page
}

// FeeRate is the fee rate to pay, in sat/vB (feeEstimate). estimated is
// false when neither the node nor the waiting transactions gave one and
// minFeeRate is used.
func (c *ChainConn) FeeRate() (rate int64, estimated bool) {
	r, from, _ := c.feeEstimate()
	return r, from != ""
}

// feeEstimate is the node's estimate (for a block within about an hour);
// else what the waiting transactions say (mempoolRate); else minFeeRate.
func (c *ChainConn) feeEstimate() (rate int64, from, note string) {
	c.fee.mu.Lock()
	defer c.fee.mu.Unlock()
	if !c.fee.at.IsZero() && time.Since(c.fee.at) < FeeCacheFor {
		return c.fee.rate, c.fee.from, c.fee.note
	}
	rate = minFeeRate
	why := "the node has no fee estimate and the waiting transactions couldn't be read"
	if r, err := c.RPC.EstimateFee(feeRateTarget); err == nil && r > 0 {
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
func (c *ChainConn) mempoolRate() (rate int64, n int, busy, ok bool) {
	m, err := c.RPC.GetRawMempoolVerbose()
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

// FeeNote describes the current fee estimate for the page.
func (c *ChainConn) FeeNote() string {
	_, _, note := c.feeEstimate()
	return note
}

// FeeFor is the fee for a transaction of vb virtual bytes at the current
// rate, and at least TxFee (what the vault's own transactions pay).
func (c *ChainConn) FeeFor(vb int64) int64 {
	r, _ := c.FeeRate()
	if f := r * vb; f > TxFee {
		return f
	}
	return TxFee
}

// Vsize is a signed transaction's size in virtual bytes.
func Vsize(tx *wire.MsgTx) int64 {
	base, total := tx.SerializeSizeStripped(), tx.SerializeSize()
	return int64((3*base + total + 3) / 4)
}

// InputVB is about how many virtual bytes spending a coin with script adds.
func InputVB(script []byte) int64 {
	if len(script) == 22 { // P2WPKH: 0 <20 bytes>
		return ChildInputVB
	}
	return 58 // Taproot key path
}

// Waiting reports whether tx is in the mempool (sent, not yet in a block),
// the fee it pays and its size as sent (with signatures), in vbytes.
func (c *ChainConn) Waiting(tx *wire.MsgTx) (fee, vb int64, ok bool) {
	if tx == nil {
		return 0, 0, false
	}
	m, err := c.RPC.GetRawMempoolVerbose()
	if err != nil {
		return 0, 0, false
	}
	return m.Waiting(tx)
}

// Mempool is what's waiting for a block, by transaction.
type Mempool map[string]btcjson.GetRawMempoolVerboseResult

func (m Mempool) Waiting(tx *wire.MsgTx) (fee, vb int64, ok bool) {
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

// HasChild reports whether a transaction in the mempool spends an output of tx.
func (m Mempool) HasChild(tx *wire.MsgTx) bool {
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
