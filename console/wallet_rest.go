package main

// Whether a wallet that nobody is looking at still has something to do. The
// browser extension's small window (web/extension-small.js) runs the wallet in
// a hidden page, and that page closes once the wallet has nothing left to do
// (web/extension-keeper.js). Test networks only.

import "time"

// Busy: an order that may still fill (the wallet has to check and sign each
// fill), a buy that's going on or due (wallet_regular.go), a trade or swap
// whose answer hasn't arrived, or a vault that isn't quite open. An exit isn't
// one: the separate watchtower looks after it while no page is open.
func (w *Wallet) Busy() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, e := range w.allHeld() {
		if e.busyHere() {
			return true
		}
	}
	return false
}

// busyHere is Busy at one exchange (w.mu held).
func (w *Wallet) busyHere() bool {
	for _, o := range w.orders {
		if o.Left > 0 && o.Seen != "cancelled" || o.Ended != 0 && o.terms().mayFill(1, time.Now()) { // (filled: matched, but not signed yet)
			return true
		}
	}
	for _, b := range w.buys {
		if b != nil && b.End == "" {
			return true
		}
	}
	if w.swap != nil || len(w.asked) > 0 || w.regularNow() {
		return true
	}
	for _, wc := range w.chains {
		if v := wc.vault; v != nil && v.closed == "" && !v.stuck() && (v.wait != nil || len(v.splices) > 0) {
			return true
		}
	}
	for _, we := range w.evm {
		if v := we.vault; v != nil && v.closed == "" && v.exitTx == "" && (v.wait != nil || v.capPending || len(v.states) == 0) {
			return true
		}
	}
	return false
}
