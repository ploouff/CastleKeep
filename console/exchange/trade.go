package exchange

// Trading in a vault, on any network: "Trade now", the two sides of a swap, and
// the fills of the order book. The exchange offers the vault's next state, the
// wallet checks and signs it, and only then do coins and cash change hands,
// together (wallet/finish.go has what happens when a step or an answer is lost).

import (
	"fmt"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
)

// tradable: the vault is open, its coins are there, and nobody is leaving.
func (x *Exchange) tradable(v anyVault) error {
	switch b := v.base(); {
	case !v.begun() || v.over():
		return basics.UserErr("This vault isn't open.")
	case x.modeOf(b.Chain) == "offline":
		return basics.UserErr("The exchange is offline and isn't accepting orders.")
	case b.PutBack:
		return basics.UserErr(talk.AskShow)
	}
	return v.there(x)
}

// mayOffer: and it can take a new offer.
func (x *Exchange) mayOffer(v anyVault) error {
	if v.base().Settling {
		return basics.UserErr("A settlement was signed for this vault, so it can't trade any more.")
	}
	if err := x.tradable(v); err != nil {
		return err
	}
	return v.room()
}

// maySettle: the exchange signs a settlement of this vault.
func (x *Exchange) maySettle(v anyVault) error {
	switch x.modeOf(v.base().Chain) {
	case "offline":
		return basics.UserErr("The exchange is offline. Request an exit instead.")
	case "malicious":
		return basics.UserErr("The exchange won't co-sign a settlement. Request an exit instead.")
	}
	return x.tradable(v)
}

// mayAdd: the exchange adds sats of its own to the vault, for the usual fee.
func (x *Exchange) mayAdd(v anyVault, sats int64) (fee int64, err error) {
	if err := x.mayOffer(v); err != nil {
		return 0, err
	}
	b, user := v.base(), v.now().User
	least, most := rules.AddRange(b.Chain)
	fee = rules.AddFee(b.Chain, sats)
	switch t := x.coin(b.Chain).Ticker; {
	case sats < least || sats > most:
		return 0, basics.UserErr("Ask for between %s and %s.", basics.FmtCoin(least, t), basics.FmtCoin(most, t))
	case fee > user:
		return 0, basics.UserErr("The fee is more than your share of the vault.")
	case x.freeToTrade(b.Chain, v.vid(), "sell", fee, user, "") != nil:
		return 0, basics.UserErr(talk.FeeHeld)
	}
	return fee, x.AddRoom(b.Account, b.Chain)
}

// fits: the vault holds enough for this trade, beside what the account's
// orders set aside. (What a fill needs was set aside with its order.)
func (x *Exchange) fits(v anyVault, side string, sats int64, fill bool) error {
	b, has := v.base(), v.now()
	t := x.coin(b.Chain).Ticker
	holds := has.User
	if side == "buy" {
		holds = has.Exch
	}
	switch {
	case sats <= holds && fill:
		return nil
	case sats <= holds:
		return x.freeToTrade(b.Chain, v.vid(), side, sats, holds, t)
	case side == "buy":
		return basics.UserErr("The exchange's side of the %s vault holds %s, so that's the most you can get. Ask for more buying capacity to get more.", t, basics.FmtCoin(holds, t))
	}
	return basics.UserErr("You only have %s in the %s vault.", basics.FmtCoin(holds, t), t)
}

// offer prepares one side of a swap, or an order book fill (x.mu held). It's
// only on offer once both sides are ready (keep, anyVault).
func (x *Exchange) offer(l talk.SwapLeg, account, side string, sats int64, label string, d Deal) (talk.SwapOfferLeg, func(bool), error) {
	v, err := x.ownVault(l.Chain, l.VaultID, account)
	if err != nil {
		return talk.SwapOfferLeg{}, nil, err
	}
	if err := x.mayOffer(v); err != nil {
		return talk.SwapOfferLeg{}, nil, err
	}
	if err := x.fits(v, side, sats, d.leg != nil || d.Side == "fill-pay"); err != nil {
		return talk.SwapOfferLeg{}, nil, err
	}
	d.Kind, d.Sats, d.at = "order", sats, time.Now()
	return v.propose(x, v.now().After(side, sats), l.UHash, label, d)
}

// tradeNow offers a trade at the exchange's price ("Trade now"). agreed is the
// fee's rate the wallet expects.
func (x *Exchange) tradeNow(v anyVault, side string, sats, agreed int64, uHash []byte) (off talk.SwapOfferLeg, price int64, err error) {
	if err = x.mayOffer(v); err != nil {
		return
	}
	b := v.base()
	c := x.coin(b.Chain)
	buy := side == "buy"
	switch {
	case !buy && side != "sell":
		return off, 0, basics.UserErr("Unknown order side.")
	case sats <= 0:
		return off, 0, basics.UserErr("Enter an amount above zero.")
	}
	if err = rules.WholeCents(b.Chain, sats); err != nil {
		return
	}
	if err = x.priceFresh(b.Chain, c.Ticker); err != nil {
		return
	}
	rate := x.feeOn(b.Chain, false)
	if err = feeAgreed(agreed, rate); err != nil {
		return
	}
	cost := basics.TradeCost(buy, sats, c.Price)
	fee := rules.FeeOf(cost, rate)
	cost = rules.WithFee(buy, cost, rate)
	if err = x.fits(v, side, sats, false); err != nil {
		return
	}
	if buy {
		if err = x.canPay(b.Account, talk.VaultKey(b.Chain, v.vid()), cost, false); err != nil {
			return
		}
	}
	var label string
	switch {
	case basics.IsUSD(b.Chain) && buy:
		label = "Moved " + basics.FmtCoin(sats, c.Ticker) + " into the vault"
	case basics.IsUSD(b.Chain):
		label = "Moved " + basics.FmtCoin(sats, c.Ticker) + " to the exchange"
	case buy:
		label = fmt.Sprintf("Bought %s at %s", basics.FmtCoin(sats, c.Ticker), basics.FmtPrice(c.Price))
	default:
		label = fmt.Sprintf("Sold %s at %s", basics.FmtCoin(sats, c.Ticker), basics.FmtPrice(c.Price))
	}
	off, keep, err := v.propose(x, v.now().After(side, sats), uHash, label, Deal{Kind: "order", Side: side, Sats: sats, cost: cost, fee: fee, at: time.Now()})
	if err != nil {
		return talk.SwapOfferLeg{}, 0, err
	}
	keep(true)
	if off.UTXO != nil { // the exchange's signature only leaves once it's on record
		if err = x.SaveNow(); err != nil {
			keep(false)
			return talk.SwapOfferLeg{}, 0, err
		}
	}
	return off, c.Price, nil
}

func (x *Exchange) Order(r talk.OrderReq) (talk.StateOffer, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	v, _, err := x.vault(r.VaultID)
	if err != nil {
		return talk.StateOffer{}, err
	}
	off, price, err := x.tradeNow(v, r.Side, r.Sats, r.Fee, r.UHash)
	if err != nil {
		return talk.StateOffer{}, err
	}
	off.UTXO.Price = price
	return *off.UTXO, nil
}

func (x *Exchange) EthOrder(r talk.EthOrderReq) (talk.EthStateOffer, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	_, v, err := x.ethVault(r.Chain, r.VaultID)
	if err != nil {
		return talk.EthStateOffer{}, err
	}
	off, price, err := x.tradeNow(v, r.Side, r.Sats, r.Fee, nil)
	if err != nil {
		return talk.EthStateOffer{}, err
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
		if d == nil || d.Kind == "splice" || next.Index != index {
			return basics.UserErr("There's no matching order waiting for your signature.")
		}
		if d.after != "" {
			return basics.UserErr(talk.SaleFirst)
		}
		if d.Kind == "order" {
			// The coins must still be able to follow: not on a vault that was
			// settled or has closed since the offer.
			if v.base().Settling {
				return basics.UserErr("A settlement was signed for this vault before the trade was finished, so the trade didn't happen.")
			}
			if err := v.stillThere(x); err != nil {
				return err
			}
			if talk.PaysSide(d.Side) && x.CashOf[v.base().Account] < d.cost { // (it was set aside, canPay: this never happens)
				return basics.UserErr("The cash for this isn't there.")
			}
		}
		if err := v.take(x, sig, secret); err != nil {
			return err
		}
		x.moveOn(v)
	}
	if x.SaveNow() != nil {
		return talk.CouldntSave()
	}
	return nil
}

func (x *Exchange) Commit(r talk.CommitReq) (talk.CommitResp, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	v, _, err := x.vault(r.VaultID)
	if err != nil {
		return talk.CommitResp{}, err
	}
	if err := x.finish(v, r.Index, r.UserSigE, r.USecretPrev); err != nil {
		return talk.CommitResp{}, err
	}
	return talk.CommitResp{RSecretPrev: v.States[r.Index-1].RSecret, CashCents: x.CashOf[v.Account]}, nil
}

func (x *Exchange) ethCommit(r talk.EthCommitReq) (talk.EthCommitResp, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	_, v, err := x.ethVault(r.Chain, r.VaultID)
	if err != nil {
		return talk.EthCommitResp{}, err
	}
	if err := x.finish(v, r.Nonce, r.UserSig, nil); err != nil {
		return talk.EthCommitResp{}, err
	}
	return talk.EthCommitResp{ExchSig: x.maybeTamper(v.Latest().ExchSig), CashCents: x.CashOf[v.Account]}, nil
}

// moveOn makes the state on offer the vault's newest, with its cash. Nothing in
// it can be refused any more.
func (x *Exchange) moveOn(v anyVault) {
	d, next := v.pending()
	was, b := v.now().User, v.base()
	b.log("State #%d signed: %s", next.Index, v.advance())
	if d.Kind != "order" {
		return
	}
	cost := d.cost
	if talk.PaysSide(d.Side) {
		cost = -cost
	}
	x.cashMove(b.Account, cost)
	x.statFee(b.Chain, d.fee)
	x.saleSigned(d.sale)
	if d.leg != nil {
		d.leg.Done = true
	} else { // (a fill from the book was counted when it matched)
		x.candleTrade(b.Chain, next.User-was)
	}
}

// Drop gives up on a vault's pending offer.
func (x *Exchange) Drop(r talk.DropReq) (talk.Empty, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	v, err := x.vaultAt(r.Chain, r.VaultID)
	if err != nil {
		return talk.Empty{}, err
	}
	if trade(v) != nil {
		v.forget(r.USecret)
	}
	return talk.Empty{}, x.SaveNow()
}

func (b *VaultBase) log(f string, a ...any) { b.Events = append(b.Events, fmt.Sprintf(f, a...)) }
