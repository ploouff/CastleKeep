package wallet

import (
	"strings"

	"castlekeep-console/basics"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
)

// Swap sells sats of one coin's vault and buys another coin's with the money.
func (w *Wallet) Swap(from, to string, sats int64) error {
	return w.swapFor(from, to, sats, 0, 0, 0, anyFee)
}

// swapFor is Swap, or with got a one-step buy (wallet/buy.go) paid from the
// dollar vault: exactly got of to, at worst per coin or less. With least it's a
// swap in one step: as much of to as sats of from buys, and at least that.
// (Without either, worst is the least from may sell for; 0: any price.) agreed
// is the most the fee's rate may be (feeNow).
func (w *Wallet) swapFor(from, to string, sats, got, worst, least, agreed int64) error {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if from == to {
		return basics.UserErr("Pick two different coins to swap.")
	}
	if err := w.swapFinish(); err != nil { // (one on other coins too: there's only one at a time)
		return err
	}
	for _, c := range []string{from, to} {
		if err := w.finishFirst(c); err != nil {
			return err
		}
	}
	// Each side waits for the watchtower (see utxoAgree), so make sure it can
	// be reached before starting: a swap stopped halfway is one side only.
	if err := w.TowerSend(true); err != nil {
		return basics.UserErr("Your watchtower couldn't be reached, so the swap wasn't started. Start it again and retry. (%v)", err)
	}
	// Each side: its vault, and for Bitcoin/Litecoin its next secret's hash.
	prep := func(chain string) (v heldVault, leg talk.SwapLeg, err error) {
		if v, err = w.here(chain); err != nil {
			return
		}
		if err = mayTrade(v); err != nil {
			return
		}
		hash, err := v.NextHash()
		return v, talk.SwapLeg{Chain: chain, VaultID: v.vid(), UHash: hash}, err
	}
	vf, legFrom, err := prep(from)
	if err != nil {
		return err
	}
	vt, legTo, err := prep(to)
	if err != nil {
		return err
	}
	// The prices the swap is at: the exchange refuses (before preparing
	// anything) if one moved between these questions and the swap, and then
	// we ask again. Prices from a live feed move every few seconds.
	var r talk.SwapResp
	var prices [2]int64
	var rate, want, fee int64
	for try := 1; ; try++ {
		for i, c := range []string{from, to} {
			var info talk.InfoResp
			if err := w.Call("/v1/info", talk.InfoReq{Chain: c}, &info); err != nil {
				return err
			}
			if prices[i] = info.Price; c == rules.FeeCoin(from, to) {
				if rate, err = feeRateOf(info, false); err != nil {
					return err
				}
			}
		}
		if agreed != anyFee && rate > agreed {
			return overFee{rate, agreed}
		}
		if got > 0 {
			if prices[0] != basics.PerDollar {
				return basics.UserErr("The exchange has another price for a dollar than a dollar. Refusing.")
			}
			if prices[1] > worst {
				return basics.OverPrice{Price: prices[1], Most: worst}
			}
			sats = rules.WithFee(true, basics.TradeCost(true, got, prices[1]), rate) * basics.USDCent
		} else if err := rules.WorsePrice("sell", prices[0], worst, false); err != nil {
			return err
		}
		if _, want, _, fee = rules.SwapSums(from, sats, got, prices[0], prices[1], rate); least > 0 && want < least {
			return underLeast{want, least, w.tickerOf(to)}
		}
		err := w.ask(&vt.held().Offered, "/v1/swap", talk.SwapReq{Account: w.Account, From: legFrom, To: legTo, Sats: sats, Proto: talk.CentProto, PriceFrom: prices[0], PriceTo: prices[1], Got: got, Fee: rate}, &r)
		vf.held().Offered = vt.held().Offered
		if err == nil {
			break
		}
		if try >= 3 || !strings.Contains(err.Error(), talk.SwapMoved) {
			return err
		}
	}
	// The amounts must follow from those prices and the fee exactly.
	if r.PriceFrom != prices[0] || r.PriceTo != prices[1] || r.Proceeds != basics.OrderCost(sats, prices[0]) || r.Got != want {
		return basics.UserErr("The exchange's swap doesn't match its own prices. Refusing.")
	}
	if !vt.has(r.Buy) {
		return basics.UserErr("The exchange's swap is missing the buying side.")
	}
	if !vf.has(r.Sell) {
		return basics.UserErr("The exchange's swap is missing the selling side.")
	}
	return w.swapStart(&wSwap{From: from, To: to, Sats: sats, Got: r.Got, PriceFrom: prices[0], PriceTo: prices[1], Fee: fee,
		Sell: r.Sell, Want: vf.now().User - sats, Buy: r.Buy, WantBuy: vt.now().User + r.Got, SellFirst: r.SellFirst, OneStep: got > 0 || least > 0})
}
