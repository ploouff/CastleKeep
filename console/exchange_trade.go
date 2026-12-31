package main

// Trading in a vault, on any network: "Trade now", the two sides of a swap, and
// the fills of the order book. The exchange offers the vault's next state, the
// wallet checks and signs it, and only then do coins and cash change hands,
// together (vault_finish.go has what happens when a step or an answer is lost).

import (
	"fmt"
	"time"
)

// tradable: the vault is open, its coins are there, and nobody is leaving.
func (x *Exchange) tradable(v anyVault) error {
	switch b := v.base(); {
	case !v.begun() || v.over():
		return userErr("This vault isn't open.")
	case x.modeOf(b.chain) == "offline":
		return userErr("The exchange is offline and isn't accepting orders.")
	case b.putBack:
		return userErr(askShow)
	}
	return v.there(x)
}

// mayOffer: and it can take a new offer.
func (x *Exchange) mayOffer(v anyVault) error {
	if v.base().settling {
		return userErr("A settlement was signed for this vault, so it can't trade any more.")
	}
	if err := x.tradable(v); err != nil {
		return err
	}
	return v.room()
}

// maySettle: the exchange signs a settlement of this vault.
func (x *Exchange) maySettle(v anyVault) error {
	switch x.modeOf(v.base().chain) {
	case "offline":
		return userErr("The exchange is offline. Request an exit instead.")
	case "malicious":
		return userErr("The exchange won't co-sign a settlement. Request an exit instead.")
	}
	return x.tradable(v)
}

// mayAdd: the exchange adds sats of its own to the vault, for the usual fee.
func (x *Exchange) mayAdd(v anyVault, sats int64) (fee int64, err error) {
	if err := x.mayOffer(v); err != nil {
		return 0, err
	}
	b, user := v.base(), v.now().User
	least, most := addRange(b.chain)
	fee = addFee(b.chain, sats)
	switch t := x.coin(b.chain).ticker; {
	case sats < least || sats > most:
		return 0, userErr("Ask for between %s and %s.", fmtCoin(least, t), fmtCoin(most, t))
	case fee > user:
		return 0, userErr("The fee is more than your share of the vault.")
	case x.freeToTrade(b.chain, v.vid(), "sell", fee, user, "") != nil:
		return 0, userErr(feeHeld)
	}
	return fee, x.addRoom(b.account, b.chain)
}

// fits: the vault holds enough for this trade, beside what the account's
// orders set aside. (What a fill needs was set aside with its order.)
func (x *Exchange) fits(v anyVault, side string, sats int64, fill bool) error {
	b, has := v.base(), v.now()
	t := x.coin(b.chain).ticker
	holds := has.User
	if side == "buy" {
		holds = has.Exch
	}
	switch {
	case sats <= holds && fill:
		return nil
	case sats <= holds:
		return x.freeToTrade(b.chain, v.vid(), side, sats, holds, t)
	case side == "buy":
		return userErr("The exchange's side of the %s vault holds %s, so that's the most you can get. Ask for more buying capacity to get more.", t, fmtCoin(holds, t))
	}
	return userErr("You only have %s in the %s vault.", fmtCoin(holds, t), t)
}

// offer prepares one side of a swap, or an order book fill (x.mu held). It's
// only on offer once both sides are ready (keep, anyVault).
func (x *Exchange) offer(l SwapLeg, account, side string, sats int64, label string, d deal) (SwapOfferLeg, func(bool), error) {
	v, err := x.ownVault(l.Chain, l.VaultID, account)
	if err != nil {
		return SwapOfferLeg{}, nil, err
	}
	if err := x.mayOffer(v); err != nil {
		return SwapOfferLeg{}, nil, err
	}
	if err := x.fits(v, side, sats, d.leg != nil || d.side == "fill-pay"); err != nil {
		return SwapOfferLeg{}, nil, err
	}
	d.kind, d.sats, d.at = "order", sats, time.Now()
	return v.propose(x, v.now().after(side, sats), l.UHash, label, d)
}

// tradeNow offers a trade at the exchange's price ("Trade now"). agreed is the
// fee's rate the wallet expects.
func (x *Exchange) tradeNow(v anyVault, side string, sats, agreed int64, uHash []byte) (off SwapOfferLeg, price int64, err error) {
	if err = x.mayOffer(v); err != nil {
		return
	}
	b := v.base()
	c := x.coin(b.chain)
	buy := side == "buy"
	switch {
	case !buy && side != "sell":
		return off, 0, userErr("Unknown order side.")
	case sats <= 0:
		return off, 0, userErr("Enter an amount above zero.")
	}
	if err = wholeCents(b.chain, sats); err != nil {
		return
	}
	if err = x.priceFresh(b.chain, c.ticker); err != nil {
		return
	}
	rate := x.feeOn(b.chain, false)
	if err = feeAgreed(agreed, rate); err != nil {
		return
	}
	cost := tradeCost(buy, sats, c.price)
	fee := feeOf(cost, rate)
	cost = withFee(buy, cost, rate)
	if err = x.fits(v, side, sats, false); err != nil {
		return
	}
	if buy {
		if err = x.canPay(b.account, vaultKey(b.chain, v.vid()), cost, false); err != nil {
			return
		}
	}
	var label string
	switch {
	case isUSD(b.chain) && buy:
		label = "Moved " + fmtCoin(sats, c.ticker) + " into the vault"
	case isUSD(b.chain):
		label = "Moved " + fmtCoin(sats, c.ticker) + " to the exchange"
	case buy:
		label = fmt.Sprintf("Bought %s at %s", fmtCoin(sats, c.ticker), fmtPrice(c.price))
	default:
		label = fmt.Sprintf("Sold %s at %s", fmtCoin(sats, c.ticker), fmtPrice(c.price))
	}
	off, keep, err := v.propose(x, v.now().after(side, sats), uHash, label, deal{kind: "order", side: side, sats: sats, cost: cost, fee: fee, at: time.Now()})
	if err != nil {
		return SwapOfferLeg{}, 0, err
	}
	keep(true)
	if off.UTXO != nil { // the exchange's signature only leaves once it's on record
		if err = x.saveNow(); err != nil {
			keep(false)
			return SwapOfferLeg{}, 0, err
		}
	}
	return off, c.price, nil
}

func (x *Exchange) order(r OrderReq) (StateOffer, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	v, _, err := x.vault(r.VaultID)
	if err != nil {
		return StateOffer{}, err
	}
	off, price, err := x.tradeNow(v, r.Side, r.Sats, r.Fee, r.UHash)
	if err != nil {
		return StateOffer{}, err
	}
	off.UTXO.Price = price
	return *off.UTXO, nil
}

func (x *Exchange) ethOrder(r EthOrderReq) (EthStateOffer, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	_, v, err := x.ethVault(r.Chain, r.VaultID)
	if err != nil {
		return EthStateOffer{}, err
	}
	off, price, err := x.tradeNow(v, r.Side, r.Sats, r.Fee, nil)
	if err != nil {
		return EthStateOffer{}, err
	}
	off.Eth.Price = price
	return *off.Eth, nil
}

// finish takes the wallet's answer to an offer, state number index: its
// signature, and on Bitcoin and Litecoin its secret for the state before.
// Everything that can be refused is checked first; then the coins and the cash
// change together, and the file is saved before the answer leaves. A wallet
// that didn't get the answer sends the same thing again and gets the same
// answer.
func (x *Exchange) finish(v anyVault, index int, sig, secret []byte) error {
	if !v.answered(index, sig, secret) {
		d, next := v.pending()
		if d == nil || d.kind == "splice" || next.Index != index {
			return userErr("There's no matching order waiting for your signature.")
		}
		if d.after != "" {
			return userErr(saleFirst)
		}
		if d.kind == "order" {
			// The coins must still be able to follow: not on a vault that was
			// settled or has closed since the offer.
			if v.base().settling {
				return userErr("A settlement was signed for this vault before the trade was finished, so the trade didn't happen.")
			}
			if err := v.stillThere(x); err != nil {
				return err
			}
			if paysSide(d.side) && x.cash[v.base().account] < d.cost { // (it was set aside, canPay: this never happens)
				return userErr("The cash for this isn't there.")
			}
		}
		if err := v.take(x, sig, secret); err != nil {
			return err
		}
		x.moveOn(v)
	}
	if x.saveNow() != nil {
		return couldntSave()
	}
	return nil
}

func (x *Exchange) commit(r CommitReq) (CommitResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	v, _, err := x.vault(r.VaultID)
	if err != nil {
		return CommitResp{}, err
	}
	if err := x.finish(v, r.Index, r.UserSigE, r.USecretPrev); err != nil {
		return CommitResp{}, err
	}
	return CommitResp{RSecretPrev: v.states[r.Index-1].rSecret, CashCents: x.cash[v.account]}, nil
}

func (x *Exchange) ethCommit(r EthCommitReq) (EthCommitResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	_, v, err := x.ethVault(r.Chain, r.VaultID)
	if err != nil {
		return EthCommitResp{}, err
	}
	if err := x.finish(v, r.Nonce, r.UserSig, nil); err != nil {
		return EthCommitResp{}, err
	}
	return EthCommitResp{x.maybeTamper(v.latest().exchSig), x.cash[v.account]}, nil
}

// moveOn makes the state on offer the vault's newest, with its cash. Nothing in
// it can be refused any more.
func (x *Exchange) moveOn(v anyVault) {
	d, next := v.pending()
	was, b := v.now().User, v.base()
	b.log("State #%d signed: %s", next.Index, v.advance())
	if d.kind != "order" {
		return
	}
	cost := d.cost
	if paysSide(d.side) {
		cost = -cost
	}
	x.cashMove(b.account, cost)
	x.statFee(b.chain, d.fee)
	x.saleSigned(d.sale)
	if d.leg != nil {
		d.leg.done = true
	} else { // (a fill from the book was counted when it matched)
		x.candleTrade(b.chain, next.User-was)
	}
}

// drop gives up on a vault's pending offer.
func (x *Exchange) drop(r DropReq) (empty, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	v, err := x.vaultAt(r.Chain, r.VaultID)
	if err != nil {
		return empty{}, err
	}
	if trade(v) != nil {
		v.forget(r.USecret)
	}
	return empty{}, x.saveNow()
}

func (b *vaultBase) log(f string, a ...any) { b.events = append(b.events, fmt.Sprintf(f, a...)) }
