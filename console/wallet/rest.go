package wallet

// Whether a wallet that nobody is looking at still has something to do. The
// browser extension's small window (web/extension-small.js) runs the wallet in
// a hidden page, and that page closes once the wallet has nothing left to do
// (web/extension-keeper.js). Test networks only.

import (
	"time"
)

// Busy: an order that may still fill (the wallet has to check and sign each
// fill), a buy that's going on or due (wallet/regular.go), a trade or swap
// whose answer hasn't arrived, or a vault that isn't quite open. An exit isn't
// one: the separate watchtower looks after it while no page is open.
func (w *Wallet) Busy() bool {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	for _, e := range w.allHeld() {
		if e.busyHere() {
			return true
		}
	}
	return false
}

// busyHere is Busy at one exchange (w.mu held).
func (w *Wallet) busyHere() bool {
	for _, o := range w.Placed {
		if o.Left > 0 && o.Seen != "cancelled" || o.Ended != 0 && o.terms().MayFill(1, time.Now()) { // (filled: matched, but not signed yet)
			return true
		}
	}
	for _, b := range w.Buys {
		if b != nil && b.End == "" {
			return true
		}
	}
	if w.SwapOpen != nil || len(w.Asked) > 0 || w.regularNow() {
		return true
	}
	for _, v := range w.vaultsHere() {
		if v.busy() {
			return true
		}
	}
	return false
}
