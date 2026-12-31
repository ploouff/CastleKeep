package main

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
// itself (vault_finish.go). Test networks only. Not audited.

import (
	"fmt"
	"strings"
	"time"
)

type SwapLeg struct {
	Chain, VaultID string
	UHash          []byte // Bitcoin/Litecoin: hash of the wallet's secret for the new state
}
type SwapReq struct {
	Account  string
	From, To SwapLeg
	Sats     int64
	Proto    int `json:",omitempty"` // centProto (vault_finish.go)
	// The prices the wallet expects (from /v1/info, millionths of a dollar).
	// If either has moved since, the exchange refuses before preparing
	// anything (swapMoved) and the wallet asks again. 0 = a wallet made when
	// prices were whole dollars, which is refused.
	PriceFrom, PriceTo int64
	// Paying with dollars: exactly this much of To. Sats must be what it
	// costs at PriceTo. 0: as much as the money from the sale buys.
	Got int64 `json:",omitempty"`
	Fee int64 `json:",omitempty"` // the rate the wallet agreed to (exchange_fee.go)
}
type SwapOfferLeg struct {
	UTXO *StateOffer
	Eth  *EthStateOffer
}
type SwapResp struct {
	Sell, Buy          SwapOfferLeg
	Got, Proceeds      int64 // coin bought; cents from the sale
	PriceFrom, PriceTo int64
	// The wallet has too little cash to buy first: the selling side goes
	// first, and Buy comes without the exchange's signature (swapBuy).
	SellFirst bool `json:",omitempty"`
}

// SwapBuyReq asks for the exchange's signature on a swap's buying side, once
// the selling side is signed (Bitcoin/Litecoin; on an EVM chain it's the
// answer to the wallet's own, as always).
type SwapBuyReq struct {
	Account, Chain, VaultID string
	Index                   int
}
type SwapBuyResp struct{ ExchSigU []byte }

// saleFirst is the exchange's answer to a wallet that wants the coins before
// it has signed the sale that pays for them.
const saleFirst = "The selling side comes first: it pays for this."

// ------------------------------------------------------------------ exchange side

func (x *Exchange) priceOf(chain string) (int64, string, error) {
	if isEVM(chain) {
		xe, err := x.evmc(chain)
		if err != nil {
			return 0, "", err
		}
		return xe.price, xe.ticker, nil
	}
	xc, ok := x.chains[chain]
	if !ok {
		return 0, "", userErr("Unknown chain.")
	}
	return xc.price, xc.cfg.Info.Ticker, nil
}

// swapLeg prepares one side of a swap, or an order book fill, and its pending
// record (x.mu held). The record is only stored once both sides are ready
// (set(true); set(false) takes it back). pendSide is how the commit treats
// cash ("swap-buy", "fill-sell", ...); fill is ticked off with the trade.
// sale names it if it's the sale that pays for another one (newSale), and
// after is the sale that has to be signed before it, if any.
func (x *Exchange) swapLeg(l SwapLeg, account, side string, sats, cost, fee int64, label, pendSide string, fill *fillLeg, sale, after string) (SwapOfferLeg, func(on bool), error) {
	if isEVM(l.Chain) {
		xe, v, err := x.ethVault(l.Chain, l.VaultID)
		if err != nil {
			return SwapOfferLeg{}, nil, err
		}
		if v.account != account {
			return SwapOfferLeg{}, nil, userErr("That vault belongs to another account.")
		}
		if err := x.ethTradable(xe, v); err != nil {
			return SwapOfferLeg{}, nil, err
		}
		last := v.latest()
		user, exch := last.UserSats-sats, last.ExchSats+sats
		if side == "buy" {
			if sats > last.ExchSats {
				return SwapOfferLeg{}, nil, userErr("The exchange's side of the %s vault holds %s, so that's the most you can get.", xe.ticker, fmtCoin(last.ExchSats, xe.ticker))
			}
			user, exch = last.UserSats+sats, last.ExchSats-sats
		} else if sats > last.UserSats {
			return SwapOfferLeg{}, nil, userErr("You only have %s in the %s vault.", fmtCoin(last.UserSats, xe.ticker), xe.ticker)
		}
		if fill == nil && pendSide != "fill-pay" { // (what a fill needs was set aside with its order)
			if err := x.freeToTrade(xe.id, l.VaultID, side, sats, map[string]int64{"sell": last.UserSats, "buy": last.ExchSats}[side], xe.ticker); err != nil {
				return SwapOfferLeg{}, nil, err
			}
		}
		st := &ethState{Index: len(v.states), Label: label, UserSats: user, ExchSats: exch}
		off := SwapOfferLeg{Eth: &EthStateOffer{l.VaultID, st.Index, label, user, exch, 0, ""}}
		return off, func(on bool) {
			if v.pend = nil; on {
				v.pend = &xEthPend{kind: "order", side: pendSide, cost: cost, fee: fee, st: st, leg: fill, after: after, sale: sale}
			}
		}, nil
	}
	v, xc, err := x.vault(l.VaultID)
	if err != nil {
		return SwapOfferLeg{}, nil, err
	}
	if v.account != account || v.chain != l.Chain {
		return SwapOfferLeg{}, nil, userErr("That vault belongs to another account.")
	}
	if v.settling {
		return SwapOfferLeg{}, nil, userErr("A settlement was signed for that vault, so it can't trade any more.")
	}
	if err := x.tradable(v, xc); err != nil {
		return SwapOfferLeg{}, nil, err
	}
	if err := v.freeToOffer(); err != nil {
		return SwapOfferLeg{}, nil, err
	}
	last := v.latest()
	t := xc.cfg.Info.Ticker
	user, exch := last.UserSats-sats, last.ExchSats+sats
	if side == "buy" {
		if sats > last.ExchSats {
			return SwapOfferLeg{}, nil, userErr("The exchange's side of the %s vault holds %s, so that's the most you can get.", t, fmtCoin(last.ExchSats, t))
		}
		user, exch = last.UserSats+sats, last.ExchSats-sats
	} else if sats > last.UserSats {
		return SwapOfferLeg{}, nil, userErr("You only have %s in the %s vault.", fmtCoin(last.UserSats, t), t)
	}
	if fill == nil {
		if err := x.freeToTrade(v.chain, v.id, side, sats, map[string]int64{"sell": last.UserSats, "buy": last.ExchSats}[side], t); err != nil {
			return SwapOfferLeg{}, nil, err
		}
	}
	g := v.gen()
	rs, rh := newSecret()
	st, err := v.def.buildState(g, len(v.states), len(v.gens)-1, label, user, exch, rh, l.UHash)
	if err != nil {
		return SwapOfferLeg{}, nil, userErr("%v", err)
	}
	st.rSecret = rs
	st.exchSigU = v.def.statePath(g).sign(st.utx, v.key)
	sig := st.exchSigU
	if after != "" {
		sig = nil // swapBuy
	} else if side == "buy" {
		sig = x.maybeTamper(sig)
	}
	off := SwapOfferLeg{UTXO: &StateOffer{Index: st.Index, Label: label, UserSats: user, ExchSats: exch, RHash: rh, ExchSigU: sig}}
	return off, func(on bool) {
		if v.pend = nil; on {
			v.pend = &xPending{kind: "order", side: pendSide, sats: sats, cost: cost, fee: fee, at: time.Now(), st: st, leg: fill, after: after, sale: sale}
		}
	}, nil
}

// newSale names an offer that pays for another one: a swap's selling side. Each
// has its own name. (They used to be called after the vault and the number of
// the new state. A wallet could then drop the offer and sign a much smaller
// sale in its place, with the same number, for the same coins.)
func newSale() string { return "sale " + newID() }

// saleSigned: a sale is signed and its money is here, so what waited for it
// can go on (x.mu held).
func (x *Exchange) saleSigned(sale string) {
	if sale == "" {
		return
	}
	paid := func(after *string, leg *fillLeg) {
		if *after != sale {
			return
		}
		if *after = ""; leg != nil {
			leg.paid = true
		}
	}
	for _, v := range x.vaults {
		if p := v.pend; p != nil {
			paid(&p.after, p.leg)
		}
	}
	for _, xe := range x.evm {
		for _, v := range xe.vaults {
			if p := v.pend; p != nil {
				paid(&p.after, p.leg)
			}
		}
	}
}

// swapBuy hands over the exchange's signature on the buying side of a swap
// whose selling side went first.
func (x *Exchange) swapBuy(r SwapBuyReq) (SwapBuyResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	v, _, err := x.vault(r.VaultID)
	if err != nil {
		return SwapBuyResp{}, err
	}
	if v.account != r.Account || v.chain != r.Chain {
		return SwapBuyResp{}, userErr("That vault belongs to another account.")
	}
	p := v.pend
	if p == nil || p.kind != "order" || !paysSide(p.side) || p.st.Index != r.Index {
		return SwapBuyResp{}, userErr("There's no such offer on this vault any more.")
	}
	if p.after != "" {
		return SwapBuyResp{}, userErr(saleFirst)
	}
	if x.cash[v.account] < p.cost { // (it was set aside: this never happens)
		return SwapBuyResp{}, userErr("The cash for this isn't there.")
	}
	if err := x.saveNow(); err != nil {
		return SwapBuyResp{}, couldntSave()
	}
	sig := p.st.exchSigU
	if x.tamperSwapBuy {
		x.tamperSwapBuy, sig = false, append([]byte{sig[0] ^ 1}, sig[1:]...)
	}
	return SwapBuyResp{x.maybeTamper(sig)}, nil
}

func (x *Exchange) swap(r SwapReq) (SwapResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if r.From.Chain == r.To.Chain {
		return SwapResp{}, userErr("Pick two different coins to swap.")
	}
	if r.Sats <= 0 {
		return SwapResp{}, userErr("Enter an amount above zero.")
	}
	if x.swapHook != nil {
		x.swapHook()
	}
	pf, tf, err := x.priceOf(r.From.Chain)
	if err != nil {
		return SwapResp{}, err
	}
	pt, tt, err := x.priceOf(r.To.Chain)
	if err != nil {
		return SwapResp{}, err
	}
	if r.PriceFrom == 0 || r.PriceTo == 0 {
		return SwapResp{}, userErr("This wallet is older than the exchange, which now has prices with up to six decimals. Update the wallet (git pull) and swap again.")
	}
	if err := x.priceFresh(r.From.Chain, tf); err != nil {
		return SwapResp{}, err
	}
	if err := x.priceFresh(r.To.Chain, tt); err != nil {
		return SwapResp{}, err
	}
	if r.PriceFrom != pf || r.PriceTo != pt {
		return SwapResp{}, userErr(swapMoved)
	}
	if r.Proto < centProto {
		return SwapResp{}, userErr(oldWallet) // it works the amounts out another way
	}
	if err := wholeCents(r.From.Chain, r.Sats); err != nil {
		return SwapResp{}, err
	}
	rate := x.feeOn(feeCoin(r.From.Chain, r.To.Chain), false)
	if err := feeAgreed(r.Fee, rate); err != nil {
		return SwapResp{}, err
	}
	brings, got, cost, fee := swapSums(r.From.Chain, r.Sats, r.Got, pf, pt, rate)
	if r.Got != 0 && (!isUSD(r.From.Chain) || r.Got < 0 || cost != brings) {
		return SwapResp{}, userErr("%s isn't what %s costs.", fmtCoin(r.Sats, tf), fmtCoin(r.Got, tt))
	}
	feeSell, feeBuy := fee, int64(0)
	if isUSD(r.From.Chain) {
		feeSell, feeBuy = 0, fee
	}
	if got <= 0 {
		return SwapResp{}, userErr("That's too little %s to buy any %s.", tf, tt)
	}
	sellLabel := fmt.Sprintf("Swapped %s for %s (sold at %s)", fmtCoin(r.Sats, tf), fmtCoin(got, tt), fmtPrice(pf))
	buyLabel := fmt.Sprintf("Swapped %s for %s (bought at %s)", fmtCoin(r.Sats, tf), fmtCoin(got, tt), fmtPrice(pt))
	switch {
	case isUSD(r.From.Chain) && isUSD(r.To.Chain):
		sellLabel = fmt.Sprintf("Moved %s to %s", fmtCoin(r.Sats, tf), dollarsAt(r.To.Chain))
		buyLabel = fmt.Sprintf("Moved %s here from %s", fmtCoin(got, tt), dollarsAt(r.From.Chain))
	case isUSD(r.From.Chain):
		sellLabel = fmt.Sprintf("Paid %s for %s", fmtCoin(r.Sats, tf), fmtCoin(got, tt))
		buyLabel = fmt.Sprintf("Bought %s at %s with dollars from the vault", fmtCoin(got, tt), fmtPrice(pt))
	case isUSD(r.To.Chain):
		sellLabel = fmt.Sprintf("Sold %s at %s for dollars in the vault", fmtCoin(r.Sats, tf), fmtPrice(pf))
		buyLabel = fmt.Sprintf("Received %s for %s", fmtCoin(got, tt), fmtCoin(r.Sats, tf))
	}
	// Without the cash for it, the sale pays, so that comes first.
	sale := ""
	if x.canPay(r.Account, vaultKey(r.To.Chain, r.To.VaultID), cost, false) != nil {
		sale = newSale()
	}
	buy, setBuy, err := x.swapLeg(r.To, r.Account, "buy", got, cost, feeBuy, buyLabel, "swap-buy", nil, "", sale)
	if err != nil {
		return SwapResp{}, userErr("Can't buy %s: %s", fmtCoin(got, tt), strings.TrimSuffix(err.Error(), "."))
	}
	sell, setSell, err := x.swapLeg(r.From, r.Account, "sell", r.Sats, brings, feeSell, sellLabel, "swap-sell", nil, sale, "")
	if err != nil {
		return SwapResp{}, err
	}
	setBuy(true)
	setSell(true)
	if err := x.saveNow(); err != nil { // the exchange's signatures only leave once they're on record
		setBuy(false)
		setSell(false)
		return SwapResp{}, err
	}
	// Each side's cash moves when that side is finished (commit, ethCommit).
	return SwapResp{Sell: sell, Buy: buy, Got: got, Proceeds: orderCost(r.Sats, pf), PriceFrom: pf, PriceTo: pt, SellFirst: sale != ""}, nil
}

// ------------------------------------------------------------------ wallet side

// Swap sells sats of one coin's vault and buys another coin's with the money.
func (w *Wallet) Swap(from, to string, sats int64) error {
	return w.swapFor(from, to, sats, 0, 0, 0, anyFee)
}

// swapFor is Swap, or with got a one-step buy (wallet_buy.go) paid from the
// dollar vault: exactly got of to, at worst per coin or less. With least it's a
// swap in one step: as much of to as sats of from buys, and at least that.
// (Without either, worst is the least from may sell for; 0: any price.) agreed
// is the most the fee's rate may be (feeNow).
func (w *Wallet) swapFor(from, to string, sats, got, worst, least, agreed int64) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if from == to {
		return userErr("Pick two different coins to swap.")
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
	if err := w.towerSend(true); err != nil {
		return userErr("Your watchtower couldn't be reached, so the swap wasn't started. Start it again and retry. (%v)", err)
	}
	// Each side: its vault id, and for Bitcoin/Litecoin its next secret's hash.
	type side struct {
		leg     SwapLeg
		before  int64 // our share now
		offered *bool
	}
	prep := func(chain string) (side, error) {
		if isEVM(chain) {
			we, v, err := w.ethVault(chain)
			if err != nil {
				return side{}, err
			}
			if len(v.states) == 0 || v.exchFault != "" || v.capPending {
				return side{}, userErr("Your %s vault isn't ready to trade.", we.ticker)
			}
			return side{leg: SwapLeg{Chain: chain, VaultID: v.key()}, before: v.latest().UserSats, offered: &v.offered}, nil
		}
		_, v, err := w.openVault(chain)
		if err != nil {
			return side{}, err
		}
		if v.exchFault != "" {
			return side{}, userErr("Not trading: %s", v.exchFault)
		}
		uh, err := w.nextHash(chain, v)
		return side{leg: SwapLeg{Chain: chain, VaultID: v.id, UHash: uh}, before: v.latest().UserSats, offered: &v.offered}, err
	}
	sf, err := prep(from)
	if err != nil {
		return err
	}
	st, err := prep(to)
	if err != nil {
		return err
	}
	// The prices the swap is at: the exchange refuses (before preparing
	// anything) if one moved between these questions and the swap, and then
	// we ask again. Prices from a live feed move every few seconds.
	var r SwapResp
	var prices [2]int64
	var rate, want, fee int64
	for try := 1; ; try++ {
		for i, c := range []string{from, to} {
			var info InfoResp
			if err := w.call("/v1/info", InfoReq{c}, &info); err != nil {
				return err
			}
			if prices[i] = info.Price; c == feeCoin(from, to) {
				if rate, err = info.rate(false); err != nil {
					return err
				}
			}
		}
		if agreed != anyFee && rate > agreed {
			return overFee{rate, agreed}
		}
		if got > 0 {
			if prices[0] != perDollar {
				return userErr("The exchange has another price for a dollar than a dollar. Refusing.")
			}
			if prices[1] > worst {
				return overPrice{prices[1], worst}
			}
			sats = withFee(true, tradeCost(true, got, prices[1]), rate) * usdCent
		} else if err := worsePrice("sell", prices[0], worst, false); err != nil {
			return err
		}
		if _, want, _, fee = swapSums(from, sats, got, prices[0], prices[1], rate); least > 0 && want < least {
			return underLeast{want, least, w.tickerOf(to)}
		}
		*sf.offered = true
		err := w.ask(st.offered, "/v1/swap", SwapReq{Account: w.Account, From: sf.leg, To: st.leg, Sats: sats, Proto: centProto, PriceFrom: prices[0], PriceTo: prices[1], Got: got, Fee: rate}, &r)
		*sf.offered = *st.offered
		if err == nil {
			break
		}
		if try >= 3 || !strings.Contains(err.Error(), swapMoved) {
			return err
		}
	}
	// The amounts must follow from those prices and the fee exactly.
	if r.PriceFrom != prices[0] || r.PriceTo != prices[1] || r.Proceeds != orderCost(sats, prices[0]) || r.Got != want {
		return userErr("The exchange's swap doesn't match its own prices. Refusing.")
	}
	if (isEVM(to) && r.Buy.Eth == nil) || (!isEVM(to) && r.Buy.UTXO == nil) {
		return userErr("The exchange's swap is missing the buying side.")
	}
	if (isEVM(from) && r.Sell.Eth == nil) || (!isEVM(from) && r.Sell.UTXO == nil) {
		return userErr("The exchange's swap is missing the selling side.")
	}
	return w.swapStart(&wSwap{From: from, To: to, Sats: sats, Got: r.Got, PriceFrom: prices[0], PriceTo: prices[1], Fee: fee,
		Sell: r.Sell, Want: sf.before - sats, Buy: r.Buy, WantBuy: st.before + r.Got, SellFirst: r.SellFirst, OneStep: got > 0 || least > 0})
}

// swapAgree finishes one side of a swap, or an order book fill.
func (w *Wallet) swapAgree(chain string, off SwapOfferLeg, want int64, note tradeNote) error {
	if isEVM(chain) {
		we, v, err := w.ethVault(chain)
		if err != nil {
			return err
		}
		if v.exchFault != "" {
			return userErr("Not trading: %s", v.exchFault)
		}
		if off.Eth == nil {
			return userErr("The exchange's offer is missing the new state.")
		}
		return w.ethAgree(we, v, *off.Eth, want, v.lockedNow(), note)
	}
	_, v, err := w.openVault(chain)
	if err != nil {
		return err
	}
	if v.exchFault != "" {
		return userErr("Not trading: %s", v.exchFault)
	}
	if off.UTXO == nil {
		return userErr("The exchange's offer is missing the new state.")
	}
	return w.utxoAgree(chain, v, *off.UTXO, want, note)
}

// swapMoved is the exchange's answer when a price moved between the wallet's
// look at it and the swap; the wallet asks for the prices again.
const swapMoved = "A price moved while the swap was being prepared. Try again."
