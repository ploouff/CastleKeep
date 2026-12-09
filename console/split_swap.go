package main

// Swaps in the separate programs: sell some of one coin and buy another with
// the money, in one order at the exchange's current prices. As in the
// one-program console, it is two vault states on two chains, not one
// transaction and not a hash-locked atomic swap.
//
// Order of signatures:
//  1. The exchange prepares both new states at once and signs the state for
//     the coin you buy first (on Bitcoin/Litecoin its signature on your copy,
//     on Ethereum its state signature). It takes the price of what you buy
//     from your cash balance straight away, so if your wallet never signs
//     the selling side, you have simply bought with cash. (Your balance can
//     go below zero for that moment.)
//  2. Your wallet checks both splits and the prices, and that the exchange's
//     signature on the buying side is valid, before signing anything.
//  3. It completes the buying side, then signs the selling side. The money
//     from the sale goes back to your cash balance when that is signed.
//
// So you never give up the coin you sell without already holding the coin
// you buy. Test networks only. Not audited.

import (
	"fmt"
	"strings"
)

type SwapLeg struct {
	Chain, VaultID string
	UHash          []byte // Bitcoin/Litecoin: hash of the wallet's secret for the new state
}
type SwapReq struct {
	Account  string
	From, To SwapLeg
	Sats     int64
	// The prices the wallet expects (from /v1/info, millionths of a dollar).
	// If either has moved since, the exchange refuses before preparing
	// anything (swapMoved) and the wallet asks again. 0 = a wallet made when
	// prices were whole dollars, which is refused.
	PriceFrom, PriceTo int64
}
type SwapOfferLeg struct {
	UTXO       *StateOffer
	Eth        *EthStateOffer
	EthExchSig []byte // Ethereum buying side: the exchange signs first
}
type SwapResp struct {
	Sell, Buy          SwapOfferLeg
	Got, Proceeds      int64 // coin bought; cents from the sale
	PriceFrom, PriceTo int64
}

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

// swapLeg prepares one side of a swap and its pending record (x.mu held).
// The record is only stored once both sides are ready.
// pendSide is how the commit treats cash ("swap-buy", "fill-sell", ...); done runs
// after the wallet signs.
func (x *Exchange) swapLeg(l SwapLeg, account, side string, sats, cost int64, label, pendSide string, done func()) (SwapOfferLeg, func(), error) {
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
		st := &ethState{Index: len(v.states), Label: label, UserSats: user, ExchSats: exch}
		off := SwapOfferLeg{Eth: &EthStateOffer{l.VaultID, st.Index, label, user, exch, 0}}
		if side == "buy" {
			sig, err := x.ethSign(xe, v, "castlekeep-state", st.Index, user)
			if err != nil {
				return SwapOfferLeg{}, nil, err
			}
			st.exchSig = sig // ethCommit sends this one rather than signing again
			off.EthExchSig = x.maybeTamper(sig)
		}
		return off, func() { v.pend = &xEthPend{kind: "order", side: pendSide, cost: cost, st: st, done: done} }, nil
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
	g := v.gen()
	rs, rh := newSecret()
	st, err := v.def.buildState(g, len(v.states), len(v.gens)-1, label, user, exch, rh, l.UHash)
	if err != nil {
		return SwapOfferLeg{}, nil, userErr("%v", err)
	}
	st.rSecret = rs
	st.exchSigU = v.def.statePath(g).sign(st.utx, v.key)
	sig := st.exchSigU
	if side == "buy" {
		sig = x.maybeTamper(sig)
	}
	off := SwapOfferLeg{UTXO: &StateOffer{Index: st.Index, Label: label, UserSats: user, ExchSats: exch, RHash: rh, ExchSigU: sig}}
	return off, func() { v.pend = &xPending{kind: "order", side: pendSide, cost: cost, st: st, done: done} }, nil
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
	if r.PriceFrom != pf || r.PriceTo != pt {
		return SwapResp{}, userErr(swapMoved)
	}
	proceeds := orderCost(r.Sats, pf)
	got := coinsFor(proceeds, pt)
	if got <= 0 {
		return SwapResp{}, userErr("That's too little %s to buy any %s.", tf, tt)
	}
	cost := orderCost(got, pt)
	sellLabel := fmt.Sprintf("Swapped %s for %s (sold at %s)", fmtCoin(r.Sats, tf), fmtCoin(got, tt), fmtPrice(pf))
	buyLabel := fmt.Sprintf("Swapped %s for %s (bought at %s)", fmtCoin(r.Sats, tf), fmtCoin(got, tt), fmtPrice(pt))
	buy, setBuy, err := x.swapLeg(r.To, r.Account, "buy", got, 0, buyLabel, "swap-buy", nil)
	if err != nil {
		return SwapResp{}, userErr("Can't buy %s: %s", fmtCoin(got, tt), strings.TrimSuffix(err.Error(), "."))
	}
	sell, setSell, err := x.swapLeg(r.From, r.Account, "sell", r.Sats, proceeds, sellLabel, "swap-sell", nil)
	if err != nil {
		return SwapResp{}, err
	}
	setBuy()
	setSell()
	// The buying side is signed: take its price from cash now. The sale's
	// money comes back when the wallet signs the selling side.
	x.cashMove(r.Account, -cost)
	return SwapResp{Sell: sell, Buy: buy, Got: got, Proceeds: proceeds, PriceFrom: pf, PriceTo: pt}, nil
}

// ------------------------------------------------------------------ wallet side

// Swap sells sats of one coin's vault and buys another coin's with the money.
func (w *Wallet) Swap(from, to string, sats int64) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if from == to {
		return userErr("Pick two different coins to swap.")
	}
	// Each side waits for the watchtower (see utxoAgree), so make sure it can
	// be reached before starting: a swap stopped halfway is one side only.
	if err := w.towerSend(true); err != nil {
		return userErr("Your watchtower couldn't be reached, so the swap wasn't started. Start it again and retry. (%v)", err)
	}
	// Each side: its vault id, and for Bitcoin/Litecoin a fresh secret.
	type side struct {
		leg    SwapLeg
		us     []byte
		before int64 // our share now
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
			return side{leg: SwapLeg{Chain: chain, VaultID: v.key()}, before: v.latest().UserSats}, nil
		}
		_, v, err := w.openVault(chain)
		if err != nil {
			return side{}, err
		}
		if v.exchFault != "" {
			return side{}, userErr("Not trading: %s", v.exchFault)
		}
		us, uh := newSecret()
		return side{leg: SwapLeg{Chain: chain, VaultID: v.id, UHash: uh}, us: us, before: v.latest().UserSats}, nil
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
	for try := 1; ; try++ {
		for i, c := range []string{from, to} {
			var info InfoResp
			if err := w.call("/v1/info", InfoReq{c}, &info); err != nil {
				return err
			}
			prices[i] = info.Price
		}
		err := w.call("/v1/swap", SwapReq{w.Account, sf.leg, st.leg, sats, prices[0], prices[1]}, &r)
		if err == nil {
			break
		}
		if try >= 3 || !strings.Contains(err.Error(), swapMoved) {
			return err
		}
	}
	// The amounts must follow from those prices exactly.
	proceeds := orderCost(sats, prices[0])
	if r.PriceFrom != prices[0] || r.PriceTo != prices[1] || r.Proceeds != proceeds || r.Got != coinsFor(proceeds, prices[1]) {
		return userErr("The exchange's swap doesn't match its own prices. Refusing.")
	}
	// Check the exchange's signature on the buying side before signing anything.
	if isEVM(to) {
		we, v, _ := w.ethVault(to)
		if r.Buy.Eth == nil || r.Buy.Eth.UserSats != st.before+r.Got ||
			!we.exchSigOK(v, "castlekeep-state", r.Buy.Eth.Nonce, r.Buy.Eth.UserSats, r.Buy.EthExchSig) {
			return userErr("The exchange's signature on the coin you'd buy doesn't check out. Nothing was signed.")
		}
	} else if r.Buy.UTXO == nil {
		return userErr("The exchange's swap is missing the buying side.")
	}
	if (isEVM(from) && r.Sell.Eth == nil) || (!isEVM(from) && r.Sell.UTXO == nil) {
		return userErr("The exchange's swap is missing the selling side.")
	}
	// Buying side first (utxoAgree checks the exchange's signature before
	// signing), then the selling side.
	if err := w.swapAgree(to, r.Buy, st.before+r.Got, st.us, st.leg.UHash); err != nil {
		return err
	}
	w.noteTrade(to, "buy", prices[1], r.Got, "swap", from)
	if err := w.swapAgree(from, r.Sell, sf.before-sats, sf.us, sf.leg.UHash); err != nil {
		return err
	}
	w.noteTrade(from, "sell", prices[0], sats, "swap", to)
	return nil
}

func (w *Wallet) swapAgree(chain string, off SwapOfferLeg, want int64, us, uh []byte) error {
	if isEVM(chain) {
		we, v, _ := w.ethVault(chain)
		return w.ethAgree(we, v, *off.Eth, want, w.ethAmount(we, v))
	}
	_, v, _ := w.openVault(chain)
	return w.utxoAgree(v, *off.UTXO, want, us, uh)
}

// swapMoved is the exchange's answer when a price moved between the wallet's
// look at it and the swap; the wallet asks for the prices again.
const swapMoved = "A price moved while the swap was being prepared. Try again."
