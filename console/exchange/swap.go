package exchange

// Swaps in the separate programs: sell some of one coin and buy another with
// the money, in one order at the exchange's current prices. As in the
// one-program console, it is two vault states on two chains, not one
// transaction and not a hash-locked atomic swap.
//
// The exchange prepares both new states at once, and your wallet checks both
// splits and the prices before it signs anything. Then it completes one side
// like any trade, and after that the other:
//
//   - With enough free cash for what you buy, the buying side goes first. The
//     cash for it is set aside and taken; signing the selling side brings the
//     money back. So you don't give up the coin you sell before you hold the
//     coin you buy. A wallet that stops halfway has bought with cash.
//   - With less cash than that, the selling side goes first (SellFirst). Its
//     money is set aside for the buying side, which follows straight away. The
//     exchange keeps its signature on that side back until the sale is signed
//     (swapBuy). A wallet that stops halfway has sold for cash.
//
// So neither way can a wallet get the coins it buys without paying for them:
// cash never goes below zero. What the second way asks of you is what every
// sale asks: that for a moment the exchange owes you the money. If an answer
// gets lost on the way, the wallet keeps what's left to do and carries on by
// itself (wallet/finish.go). Test networks only. Not audited.

import (
	"fmt"
	"strings"

	"castlekeep-console/basics"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
)

// saleSigned: a sale is signed and its money is here, so what waited for it
// can go on (x.mu held).
func (x *Exchange) saleSigned(sale string) {
	if sale == "" {
		return
	}
	x.eachVault(func(v anyVault) {
		if d := trade(v); d != nil && d.after == sale {
			if d.after = ""; d.leg != nil {
				d.leg.paid = true
			}
		}
	})
}

// swapBuy hands over the exchange's signature on the buying side of a swap
// whose selling side went first.
func (x *Exchange) swapBuy(r talk.SwapBuyReq) (talk.SwapBuyResp, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	v, _, err := x.vault(r.VaultID)
	if err != nil {
		return talk.SwapBuyResp{}, err
	}
	if v.Account != r.Account || v.Chain != r.Chain {
		return talk.SwapBuyResp{}, basics.UserErr("That vault belongs to another account.")
	}
	p := v.Pend
	if p == nil || p.Kind != "order" || !talk.PaysSide(p.Side) || p.St.Index != r.Index {
		return talk.SwapBuyResp{}, basics.UserErr("There's no such offer on this vault any more.")
	}
	if p.after != "" {
		return talk.SwapBuyResp{}, basics.UserErr(talk.SaleFirst)
	}
	if x.CashOf[v.Account] < p.cost { // (it was set aside: this never happens)
		return talk.SwapBuyResp{}, basics.UserErr("The cash for this isn't there.")
	}
	if err := x.SaveNow(); err != nil {
		return talk.SwapBuyResp{}, talk.CouldntSave()
	}
	sig := p.St.ExchSigU
	if x.TamperSwapBuy {
		x.TamperSwapBuy, sig = false, append([]byte{sig[0] ^ 1}, sig[1:]...)
	}
	return talk.SwapBuyResp{ExchSigU: x.maybeTamper(sig)}, nil
}

func (x *Exchange) swap(r talk.SwapReq) (talk.SwapResp, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	if r.From.Chain == r.To.Chain {
		return talk.SwapResp{}, basics.UserErr("Pick two different coins to swap.")
	}
	if r.Sats <= 0 {
		return talk.SwapResp{}, basics.UserErr("Enter an amount above zero.")
	}
	if x.SwapHook != nil {
		x.SwapHook()
	}
	pf, tf, err := x.PriceOf(r.From.Chain)
	if err != nil {
		return talk.SwapResp{}, err
	}
	pt, tt, err := x.PriceOf(r.To.Chain)
	if err != nil {
		return talk.SwapResp{}, err
	}
	if r.PriceFrom == 0 || r.PriceTo == 0 {
		return talk.SwapResp{}, basics.UserErr("This wallet is older than the exchange, which now has prices with up to six decimals. Update the wallet (git pull) and swap again.")
	}
	if err := x.priceFresh(r.From.Chain, tf); err != nil {
		return talk.SwapResp{}, err
	}
	if err := x.priceFresh(r.To.Chain, tt); err != nil {
		return talk.SwapResp{}, err
	}
	if r.PriceFrom != pf || r.PriceTo != pt {
		return talk.SwapResp{}, basics.UserErr(talk.SwapMoved)
	}
	if r.Proto < talk.CentProto {
		return talk.SwapResp{}, basics.UserErr(talk.OldWallet) // it works the amounts out another way
	}
	if err := rules.WholeCents(r.From.Chain, r.Sats); err != nil {
		return talk.SwapResp{}, err
	}
	rate := x.feeOn(rules.FeeCoin(r.From.Chain, r.To.Chain), false)
	if err := feeAgreed(r.Fee, rate); err != nil {
		return talk.SwapResp{}, err
	}
	brings, got, cost, fee := rules.SwapSums(r.From.Chain, r.Sats, r.Got, pf, pt, rate)
	if r.Got != 0 && (!basics.IsUSD(r.From.Chain) || r.Got < 0 || cost != brings) {
		return talk.SwapResp{}, basics.UserErr("%s isn't what %s costs.", basics.FmtCoin(r.Sats, tf), basics.FmtCoin(r.Got, tt))
	}
	feeSell, feeBuy := fee, int64(0)
	if basics.IsUSD(r.From.Chain) {
		feeSell, feeBuy = 0, fee
	}
	if got <= 0 {
		return talk.SwapResp{}, basics.UserErr("That's too little %s to buy any %s.", tf, tt)
	}
	sellLabel := fmt.Sprintf("Swapped %s for %s (sold at %s)", basics.FmtCoin(r.Sats, tf), basics.FmtCoin(got, tt), basics.FmtPrice(pf))
	buyLabel := fmt.Sprintf("Swapped %s for %s (bought at %s)", basics.FmtCoin(r.Sats, tf), basics.FmtCoin(got, tt), basics.FmtPrice(pt))
	switch {
	case basics.IsUSD(r.From.Chain) && basics.IsUSD(r.To.Chain):
		sellLabel = fmt.Sprintf("Moved %s to %s", basics.FmtCoin(r.Sats, tf), rules.DollarsAt(r.To.Chain))
		buyLabel = fmt.Sprintf("Moved %s here from %s", basics.FmtCoin(got, tt), rules.DollarsAt(r.From.Chain))
	case basics.IsUSD(r.From.Chain):
		sellLabel = fmt.Sprintf("Paid %s for %s", basics.FmtCoin(r.Sats, tf), basics.FmtCoin(got, tt))
		buyLabel = fmt.Sprintf("Bought %s at %s with dollars from the vault", basics.FmtCoin(got, tt), basics.FmtPrice(pt))
	case basics.IsUSD(r.To.Chain):
		sellLabel = fmt.Sprintf("Sold %s at %s for dollars in the vault", basics.FmtCoin(r.Sats, tf), basics.FmtPrice(pf))
		buyLabel = fmt.Sprintf("Received %s for %s", basics.FmtCoin(got, tt), basics.FmtCoin(r.Sats, tf))
	}
	// Without the cash for it, the sale pays, so that comes first.
	sale := ""
	if x.canPay(r.Account, talk.VaultKey(r.To.Chain, r.To.VaultID), cost, false) != nil {
		sale = talk.NewSale()
	}
	buy, setBuy, err := x.offer(r.To, r.Account, "buy", got, buyLabel, Deal{Side: "swap-buy", cost: cost, fee: feeBuy, after: sale})
	if err != nil {
		return talk.SwapResp{}, basics.UserErr("Can't buy %s: %s", basics.FmtCoin(got, tt), strings.TrimSuffix(err.Error(), "."))
	}
	sell, setSell, err := x.offer(r.From, r.Account, "sell", r.Sats, sellLabel, Deal{Side: "swap-sell", cost: brings, fee: feeSell, sale: sale})
	if err != nil {
		return talk.SwapResp{}, err
	}
	setBuy(true)
	setSell(true)
	if err := x.SaveNow(); err != nil { // the exchange's signatures only leave once they're on record
		setBuy(false)
		setSell(false)
		return talk.SwapResp{}, err
	}
	// Each side's cash moves when that side is finished (commit, ethCommit).
	return talk.SwapResp{Sell: sell, Buy: buy, Got: got, Proceeds: basics.OrderCost(r.Sats, pf), PriceFrom: pf, PriceTo: pt, SellFirst: sale != ""}, nil
}
