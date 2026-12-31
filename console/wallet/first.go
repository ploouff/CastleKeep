package wallet

import (
	"encoding/hex"
	"fmt"

	"castlekeep-console/basics"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
)

// firstPlan is what first coins for this vault come to: how many, and what for.
// 0 if the exchange doesn't sell them (an older one, or more than it sends).
// (w.mu held.)
func (w *Wallet) firstPlan(chain string, r buyRoom) (sats, cents int64) {
	if r.short() == 0 || r.Soon > 0 {
		return 0, 0
	}
	var i talk.FirstInfoResp
	if w.Look("/v1/first/info", talk.FirstInfoReq{Chain: chain}, &i) != nil || !i.On || i.Price <= 0 {
		return 0, 0
	}
	const step = 1000
	sats = (r.lock + r.next - r.Have + step - 1) / step * step
	if sats = max(sats, talk.FirstLeast); sats > i.Most {
		return 0, 0
	}
	return sats, basics.TradeCost(true, sats+i.Fee, i.Price)
}

// firstGet asks for the first coins, again if the answer didn't arrive.
func (w *Wallet) firstGet(chain string, b *WBuy) error {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	req := talk.FirstReq{Account: w.Account, Chain: chain, Ref: b.FirstRef, Sats: b.First, MaxCents: b.FirstMost}
	var wc *wChain
	if we := w.EVM[chain]; we != nil {
		req.Addr = we.Addr
	} else {
		var err error
		if wc, err = w.chain(chain); err != nil {
			return err
		}
		if b.FirstTo == nil { // (the same address each time it asks)
			b.FirstTo = wc.HD.Receive()
		}
		req.Script = b.FirstTo
	}
	b.FirstAsked = true
	if err := w.SaveNow(); err != nil {
		return err
	}
	var p talk.FirstResp
	if err := w.Call("/v1/first", req, &p); err != nil {
		if basics.Refused(err) {
			b.FirstAsked = false
			return err
		}
		return unfinishedErr{"The exchange's answer about your first coins didn't arrive. Your wallet keeps asking.", err}
	}
	if wc != nil {
		// Only count a coin the node shows paying this wallet.
		o, err := wc.C.RPC.GetTxOut(&p.Op.Hash, p.Op.Index, true)
		if err != nil || o == nil {
			return unfinishedErr{"The exchange says it sent your first coins, but the node doesn't show them yet. Your wallet keeps looking.", fmt.Errorf("no such output")}
		}
		script, _ := hex.DecodeString(o.ScriptPubKey.Hex)
		if string(script) != string(req.Script) {
			w.buyStopped(chain, "the exchange's payment doesn't go to your wallet")
			return nil
		}
		amt, _ := btcutil.NewAmount(o.Value)
		p.Sats = int64(amt)
		wc.AddCoin(p.Op, p.Sats, script)
	}
	b.FirstGot, b.FirstTx, b.FirstCents, b.FirstAsked = true, p.Tx, p.Cents, false
	w.addHist(HEntry{Kind: "buy", Chain: talk.FirstCoin(chain), Sats: p.Sats, Price: p.Price, Cents: p.Cents, Note: "first coins"})
	if p.Cents > b.FirstMost {
		w.buyStopped(chain, fmt.Sprintf("the exchange took %s for your first coins, more than the %s you agreed to", basics.FmtCash(p.Cents), basics.FmtCash(b.FirstMost)))
		return nil
	}
	b.Why, b.Block = "", true
	return nil
}

// firstIn: the payment of the first coins is in a block (w.mu held).
func (w *Wallet) firstIn(chain string, b *WBuy) bool {
	if we := w.EVM[chain]; we != nil {
		return we.C.Receipt(b.FirstTx) != 0
	}
	wc, id := w.Chains[chain], (*chainhash.Hash)(nil)
	if h, err := chainhash.NewHashFromStr(b.FirstTx); err == nil {
		id = h
	}
	if wc == nil || id == nil {
		return false
	}
	n, _ := wc.C.Seen(*id)
	return n > 0
}

// firstWait: the first coins are paid for. "" and no block once they can open
// the vault; otherwise what it waits for, or block for just a block. (w.mu held.)
func (w *Wallet) firstWait(chain string, b *WBuy) (why string, block bool) {
	err := w.buyCoins(chain, b.Lock)
	switch {
	case err == nil:
		return "", false
	case !w.firstIn(chain, b):
		return "", true
	}
	return basics.Dot(err.Error()) + " Your wallet keeps looking.", false
}
