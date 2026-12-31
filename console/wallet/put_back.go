package wallet

import (
	"strings"
	"time"

	"castlekeep-console/talk"
)

// showEvery is how often the wallet asks during an exit whether the exchange
// needs to be shown its newest state.
const showEvery = time.Minute

// heardShow notes that the exchange asked for it.
func (w *Wallet) heardShow(err error) {
	if err != nil && strings.Contains(err.Error(), talk.AskShow) {
		w.ShowNow.Store(true)
	}
}

// showTick shows the exchange what it's missing, if it asked. During an exit
// it doesn't ask by itself: then the wallet looks now and then. (w.mu held.)
func (w *Wallet) showTick(now time.Time) {
	asked := w.ShowNow.Swap(false)
	for _, v := range w.vaultsHere() {
		if asked {
			w.show(v)
		}
	}
	for _, wc := range w.Chains {
		for _, v := range wc.Vaults() {
			if again := v.Closed == "" && v.exitSeen && now.Sub(v.shown) >= showEvery; asked && v != wc.Vault || !asked && again {
				w.show(BTCHeld{w, wc, v})
			}
		}
	}
}
