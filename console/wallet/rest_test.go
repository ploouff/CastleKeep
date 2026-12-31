//go:build !js

package wallet

// When a wallet that nobody is looking at has something to do (wallet/rest.go):
// the extension's hidden page stays open for that long. Test networks only.

import (
	"testing"
)

func TestWalletBusy(t *testing.T) {
	w := func(f func(w, other *Wallet)) *Wallet {
		a, err := NewWallet("http://127.0.0.1:1", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		b := &Wallet{Mu: a.Mu, main: a, Key: "x1"}
		a.others = []*Wallet{b}
		if f != nil {
			f(a, b)
		}
		return a
	}
	for _, c := range []struct {
		name string
		f    func(w, other *Wallet)
		want bool
	}{
		{"new", nil, false},
		{"an open order", func(w, _ *Wallet) { w.Placed = map[int]*wOrder{1: {ID: 1, Left: 5, Seen: "open"}} }, true},
		{"a stop order at the second exchange", func(_, o *Wallet) { o.Placed = map[int]*wOrder{1: {ID: 1, Left: 5, Seen: "waiting"}} }, true},
		{"matched, not signed yet", func(w, _ *Wallet) { w.Placed = map[int]*wOrder{1: {ID: 1, Left: 5, Seen: "filled"}} }, true},
		{"a cancelled one", func(w, _ *Wallet) { w.Placed = map[int]*wOrder{1: {ID: 1, Left: 5, Seen: "cancelled"}} }, false},
		{"a filled one", func(w, _ *Wallet) { w.Placed = map[int]*wOrder{1: {ID: 1, Seen: "filled"}} }, false},
		{"a buy", func(w, _ *Wallet) { w.Buys = map[string]*WBuy{"btc": {Sats: 1}} }, true},
		{"a buy that ended", func(w, _ *Wallet) { w.Buys = map[string]*WBuy{"btc": {Sats: 1, End: "Bought", OK: true}} }, false},
		{"a swap", func(_, o *Wallet) { o.SwapOpen = &wSwap{} }, true},
		{"an order that wasn't answered", func(w, _ *Wallet) { w.Asked = []wAsked{{}} }, true},
		{"an EVM vault that's opening", func(w, _ *Wallet) { w.EVM = map[string]*WEth{"eth": {Vault: &WEthVault{}}} }, true},
		{"one with an exit", func(w, _ *Wallet) { w.EVM = map[string]*WEth{"eth": {Vault: &WEthVault{ExitTx: "0x1"}}} }, false},
		{"a closed one", func(w, _ *Wallet) {
			w.EVM = map[string]*WEth{"eth": {Vault: &WEthVault{heldBase: heldBase{Closed: "settled"}}}}
		}, false},
	} {
		if got := w(c.f).Busy(); got != c.want {
			t.Errorf("%s: busy is %v", c.name, got)
		}
	}
}
