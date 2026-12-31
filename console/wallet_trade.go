package main

// Trading from the wallet's side, for every network: asking for a trade,
// checking what the exchange offers, signing it, and finishing or dropping it.
// The rules for what may be signed are in rules.go; what a network does its own
// way is behind heldVault (wallet_vaults.go). The exchange's side is
// exchange_trade.go.
//
// Test networks only. Not audited.

import (
	"errors"
	"net/http"
	"time"
)

// mayTrade: nothing stops this vault from trading, as far as the wallet knows.
func mayTrade(v heldVault) error {
	if err := v.ready(); err != nil {
		return err
	}
	if why := v.held().exchFault; why != "" {
		return userErr("Not trading: %s", why)
	}
	return nil
}

// Order places a buy or sell. The wallet checks that the exchange's offer is
// exactly the trade asked for, and every signature and secret it gets, before
// it gives anything itself.
func (w *Wallet) Order(chain, side string, sats int64) error {
	return w.OrderAt(chain, side, sats, 0)
}

// OrderAt is Order with the worst price to trade at, if worst isn't 0: an offer
// above it (a buy) or below it (a sale) is turned down. The page and bots send
// it, since the price can move after it was shown.
func (w *Wallet) OrderAt(chain, side string, sats, worst int64) error {
	return w.orderAt(chain, side, sats, worst, anyFee, false)
}

// orderAt is OrderAt. agreed is the most the fee's rate may be (feeNow); step:
// it's the trade of a one-step buy (wallet_buy.go).
func (w *Wallet) orderAt(chain, side string, sats, worst, agreed int64, step bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	chain = w.chainOf(chain)
	v, err := w.here(chain)
	if err != nil {
		return err
	}
	if err := mayTrade(v); err != nil {
		return err
	}
	if err := w.finishFirst(chain); err != nil {
		return err
	}
	rate, err := w.feeNow(chain, false, agreed)
	if err != nil {
		return err
	}
	hash, err := v.nextHash()
	if err != nil {
		return err
	}
	off, price, err := v.ask(side, sats, hash, rate)
	if err != nil {
		return err
	}
	if err = worsePrice(side, price, worst, step); err == nil {
		note := tradeNote{Kind: "now", Side: side, Price: price, Sats: sats, Fee: feeOf(tradeCost(side == "buy", sats, price), rate), Buy: step}
		err = w.agree(v, off, v.now().after(side, sats), note)
	}
	if err != nil {
		w.dropNow(chain) // (only an offer that wasn't signed)
	}
	return err
}

// agreeTo signs one side of a swap, or an order book fill: user is the user's
// share after it.
func (w *Wallet) agreeTo(chain string, off SwapOfferLeg, user int64, note tradeNote) error {
	v, err := w.here(chain)
	if err != nil {
		return err
	}
	if err := mayTrade(v); err != nil {
		return err
	}
	return w.agree(v, off, v.now().giving(user), note)
}

// agree finishes a state the exchange offered, if it's exactly want. An error
// from before anything was handed over leaves everything as it was; after that
// the trade is unfinished until the answer is in (vault_finish.go), and note is
// what to write down then. (w.mu held.)
func (w *Wallet) agree(v heldVault, off SwapOfferLeg, want split, note tradeNote) error {
	b := v.held()
	if b.settling {
		return errSettling
	}
	if !v.has(off) {
		return userErr("The exchange's offer is missing the new state.")
	}
	undo, err := v.sign(off, want, note)
	if err != nil {
		return err
	}
	// The new state goes into the file, and the server's copy of it, first: once
	// the exchange may have our side of it, the old one must not be used again.
	if err := w.saveSafe(); err != nil { // wallet_catchup.go
		undo()
		b.copied = true
		return laterErr{err}
	}
	err = askTwice(v.commit)
	if _, wait, _ := v.waits(); wait != nil && isUnfinished(err) {
		wait.Late = true
	}
	return err
}

// ------------------------------------------------------------------ finishing

// finishFirst finishes what an earlier request left unfinished on a coin,
// before anything new is asked for there. (w.mu held.)
func (w *Wallet) finishFirst(chain string) error {
	chain = w.chainOf(chain)
	if s := w.swap; s != nil && (s.From == chain || s.To == chain) {
		if err := w.swapFinish(); err != nil {
			return err
		}
	}
	return w.finishVault(chain)
}

// finishVault finishes what one vault is waiting for (w.mu held).
func (w *Wallet) finishVault(chain string) error {
	v, err := w.here(chain)
	if err != nil {
		return nil
	}
	if err := w.sureOf(v, false); err != nil {
		if _, note, _ := v.waits(); note != nil {
			return unfinishedTrade(err)
		}
		return err
	}
	return v.finish()
}

// chainOf: an empty chain has always meant Ethereum.
func (w *Wallet) chainOf(chain string) string {
	if chain == "" {
		return evmID(chain)
	}
	return chain
}

// ------------------------------------------------------------------ dropping

// dropOffer tells the exchange that an offer won't be finished, with the
// wallet's secret for it (Bitcoin and Litecoin). The wallet's file and the
// server's copy of it may hold a state that wasn't agreed after all: they're
// put right first, or a wallet opened from them would wait for an answer that
// never comes.
func (w *Wallet) dropOffer(v heldVault, secret []byte) error {
	b := v.held()
	if b.copied {
		if err := w.saveSafe(); err != nil {
			return err
		}
		b.copied = false
	}
	err := w.call("/v1/order/drop", DropReq{v.chain(), v.vid(), secret}, nil)
	var s saidErr
	if errors.As(err, &s) && s.code == http.StatusNotFound {
		err = nil // an exchange from before this file: it forgets offers by itself
	}
	if err == nil {
		b.offered = false
	}
	return err
}

// dropNow drops an offer the wallet turned down, so what it needs isn't set
// aside any longer. If that doesn't work now, the next request does it.
func (w *Wallet) dropNow(chain string) {
	v, err := w.here(chain)
	if err != nil || !v.held().offered {
		return
	}
	if _, note, _ := v.waits(); note == nil && v.drop() == nil {
		w.save()
	}
}

// quiet: nothing on this vault waits for an answer.
func quiet(v heldVault) bool {
	what, _, _ := v.waits()
	return what == "" && v.now().Index >= 0
}

// dropLeft drops offers that couldn't be dropped when they should have been,
// because the watchtower, the server's copy or the exchange couldn't be
// reached. The next request on that coin would do it, but until then the
// exchange keeps the offer's cash or coins set aside. Only while the wallet is
// sure of its newest state: the secret in an older copy of its file can be
// that state's. (w.mu held.)
func (w *Wallet) dropLeft(now time.Time) {
	for _, v := range w.vaultsHere() {
		b, chain := v.held(), v.chain()
		if !b.offered || !b.sure || b.closed != "" || !quiet(v) || v.stuck() || now.Sub(b.dropped) < 3*lookAgain || w.swap != nil && (w.swap.From == chain || w.swap.To == chain) {
			continue
		}
		b.dropped = now
		w.dropNow(chain)
	}
}

// ask sends a request that may bring an offer for v. A clear no means there
// is none, so there's nothing to drop.
func (w *Wallet) ask(offered *bool, path string, req, resp any) error {
	*offered = true
	err := w.call(path, req, resp)
	if refused(err) {
		*offered = false
	}
	return err
}

// ------------------------------------------------------------------ what the page says

// faultOn: the exchange broke a rule on this coin's open vault, which only gets
// an exit now; "" if not, or once that's asked for. (w.mu held.)
func (w *Wallet) faultOn(chain string) string {
	if v, err := w.here(chain); err == nil && !v.exitAsked() {
		return v.held().exchFault
	}
	return ""
}

// unfinishedNote is what the page says while a coin's last step is
// unfinished; "" when nothing is. (w.mu held.)
func (w *Wallet) unfinishedNote(chain string) string {
	if f := w.faultOn(chain); f != "" {
		return "Not trading: " + dot(f) + " Request an exit."
	}
	why, what := "", ""
	if v, err := w.here(chain); err == nil {
		var note *tradeNote
		what, note, why = v.waits()
		if note != nil && note.Kind == "open" {
			return "" // the page says the deposit is being registered
		}
		if what == "" && v.stuck() {
			return "This copy of your wallet was from before your last trades here. " + settleOnly
		}
	}
	if s := w.swap; s != nil && (s.From == chain || s.To == chain) {
		what = "Your last swap"
	}
	if what == "" {
		return ""
	}
	out := what + " isn't finished: the exchange's answer hasn't arrived. Your wallet keeps asking, and trading on this coin waits until then. You can still request an exit."
	if why != "" {
		out += " (" + dot(why) + ")"
	}
	return out
}

// lastTrade and addingMore are what waits calls them.
const (
	lastTrade  = "Your last trade on this coin"
	addingMore = "Adding buying capacity"
)

// ------------------------------------------------------------------ after opening an older file

// sureOf makes sure the wallet has a vault's newest state (catchUp), with a
// message for the user, and a pause between tries while the exchange doesn't
// answer (unless now is set).
func (w *Wallet) sureOf(v heldVault, now bool) error {
	b := v.held()
	if b.sure || b.closed != "" || !v.known() {
		return v.letGo()
	}
	if !now && time.Since(b.looked) < lookAgain {
		return b.lookErr
	}
	err := v.catchUp()
	b.looked, b.lookErr = time.Now(), err
	if err == nil && v.now().Index >= 0 {
		w.tookOver(v.chain(), b.looks, v.stuck())
		err = v.letGo()
	}
	return err
}

// show gives an exchange that was put back from an older copy what it's
// missing about a vault (app_put_back.go).
func (w *Wallet) show(v heldVault) {
	have := v.now().Index
	if have < 0 {
		return
	}
	r, err := v.lookUp(have)
	if err != nil || !r.PutBack {
		return
	}
	if r.Index > have { // this wallet's file is even older
		v.held().sure = false
		w.showNow.Store(true)
		return
	}
	req := v.showReq(max(0, r.Index))
	req.Account, req.Chain, req.VaultID = w.Account, v.chain(), v.vid()
	var got ShowResp
	if err := w.call("/v1/vault/show", req, &got); err != nil {
		v.held().log("The exchange was put back from an older copy of its records and didn't take what your wallet has: %v", err)
		return
	}
	if got.Took == 0 {
		return
	}
	msg := "The exchange was put back from an older copy of its records. Your wallet gave it your newest balance in this vault. Cash from trades since that copy may be missing."
	if got.SettleOnly {
		msg += " This vault can't trade any more: press Settle to get your share back, then lock your coins again."
	}
	v.held().log("%s", msg)
	w.notify(v.chain(), msg)
}
