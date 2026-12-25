package main

import (
	"fmt"
	"time"
)

// The trading fee (separate programs + browser wallet): what the exchange
// takes on a trade, in cash. Two rates, in hundredths of a percent: Now for
// buying, selling and swapping at the exchange's price, Book for orders in the
// order book. A buyer pays the fee on top, a seller gets that much less, and a
// swap pays it once, out of what the sale brings. Moving your own dollars in
// or out of a vault is no trade and costs nothing.
//
// A fee is rounded up to the cent, or a robot could split its trades into ones
// too small to have any. An order in the book keeps count of the parts of a
// cent (bookOrder.take), so filling in parts costs what it does in one go. The
// wallet checks that sum (wOrder.agrees). The exchange says its rates with
// its prices (/v1/info), and the wallet sends the rate it showed along with
// every trade: with any other rate the exchange refuses, so a fee never changes
// under somebody's hands. An order keeps the rate it was placed with.
//
// Off (0) unless the operator's program turns it on (DefaultFees): the tests'
// exchanges have none. Test networks only. Not audited.

const (
	feeNowDefault  = 50  // 0.5%
	feeBookDefault = 10  // 0.1%
	feeMost        = 200 // the most either can be (2%); a wallet refuses more
)

type feeCfg struct {
	Now, Book int64
	Set       bool // chosen or loaded, so DefaultFees leaves it
}

// feeOf is the fee on a trade worth cost cents.
func feeOf(cost, rate int64) int64 {
	if cost <= 0 || rate <= 0 {
		return 0
	}
	return mulDivUp(cost, rate, 10_000)
}

// withFee is what the trade moves in cash: what a buyer pays, or a seller gets.
func withFee(buy bool, cost, rate int64) int64 {
	if buy {
		return cost + feeOf(cost, rate)
	}
	return cost - feeOf(cost, rate)
}

// beforeFee is the most a trade can be worth so that it and its fee cost no
// more than cents.
func beforeFee(cents, rate int64) int64 {
	if cents <= 0 || rate <= 0 {
		return max(0, cents)
	}
	c := mulDiv64(cents, 10_000, 10_000+rate)
	for c > 0 && withFee(true, c, rate) > cents { // (the fee is rounded up)
		c--
	}
	return c
}

// swapSums works a swap out, the same way on both sides: what the sale brings
// in cash, how much of the other coin that gets, what that takes in cash, and
// the fee, which is in one of the two. It comes out of a coin's sale; dollars
// from the vault pay it on top of what they buy (with got: exactly that much).
func swapSums(from string, sats, got, priceFrom, priceTo, rate int64) (brings, gets, takes, fee int64) {
	if brings = orderCost(sats, priceFrom); !isUSD(from) {
		fee = feeOf(brings, rate)
		brings -= fee
		gets = coinsFor(brings, priceTo)
		return brings, gets, tradeCost(true, gets, priceTo), fee
	}
	if gets = got; gets == 0 {
		gets = coinsFor(beforeFee(brings, rate), priceTo)
	}
	takes = tradeCost(true, gets, priceTo)
	fee = feeOf(takes, rate)
	return brings, gets, takes + fee, fee
}

// feeCoin is the coin of a swap that the fee is on.
func feeCoin(from, to string) string {
	if isUSD(from) {
		return to
	}
	return from
}

// fmtRate writes a rate: "0.5%".
func fmtRate(rate int64) string { return fmtTrail(rate) }

// ------------------------------------------------------------------ the exchange

// DefaultFees turns the usual rates on, unless the operator chose others.
func (x *Exchange) DefaultFees() {
	x.mu.Lock()
	defer x.mu.Unlock()
	if !x.fees.Set {
		x.fees = feeCfg{feeNowDefault, feeBookDefault, true}
	}
}

// FeesReq changes the rates (admin page).
type FeesReq struct{ Now, Book int64 }

func (x *Exchange) setFees(r FeesReq) (empty, error) {
	if min(r.Now, r.Book) < 0 || max(r.Now, r.Book) > feeMost {
		return empty{}, userErr("Set each fee between 0%% and %s.", fmtRate(feeMost))
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.fees = feeCfg{r.Now, r.Book, true}
	x.save()
	return empty{}, nil
}

// feeOn is the rate on a coin's trades.
func (x *Exchange) feeOn(chain string, book bool) int64 {
	switch {
	case isUSD(chain):
		return 0
	case book:
		return x.fees.Book
	}
	return x.fees.Now
}

// feeAgreed: the wallet knows the fee it's about to pay. 0 from a wallet that
// may not know there are fees at all.
func feeAgreed(theirs, ours int64) error {
	switch {
	case theirs == ours:
		return nil
	case theirs == 0:
		return userErr("This exchange takes a fee of %s on that, and your wallet doesn't show it yet. Reload the page, or update your wallet, and try again.", fmtRate(ours))
	}
	return userErr("The exchange's fee is %s now, not %s. Look at it again and retry.", fmtRate(ours), fmtRate(theirs))
}

// needs is what an order's rest takes in cash at its own price: that's set
// aside for a buy. (A better price only makes it less.)
func (o *bookOrder) needs() int64 {
	all := *o
	cost, fee := all.take(o.left, o.price)
	if o.side == "buy" {
		return cost + fee
	}
	return cost - fee
}

// take works out what a fill of an order moves: what the coins cost, and the
// fee, in cents. rest and feeRest carry over what the order paid beyond the
// exact sum so far (what it's still owed, for a sale) in parts of a cent, so
// all its fills together cost what they would in one go.
func (o *bookOrder) take(sats, price int64) (cost, fee int64) {
	cost, r := divRest(sats, price, centParts)
	if o.side == "buy" {
		if r > o.rest {
			cost, o.rest = cost+1, o.rest+centParts
		}
		o.rest -= r
	} else if o.rest += r; o.rest >= centParts {
		cost, o.rest = cost+1, o.rest-centParts
	}
	fee, r = divRest(cost, o.fee, 10_000)
	if r > o.feeRest {
		fee, o.feeRest = fee+1, o.feeRest+10_000
	}
	o.feeRest -= r
	return cost, fee
}

// undo puts the coins of a fill that doesn't happen back into its order, and
// its parts of a cent (as far as later fills didn't use them).
func (o *bookOrder) undo(l *fillLeg) {
	o.left += l.sats
	if !l.priced {
		return
	}
	exact, r := divRest(l.sats, l.price, centParts)
	r -= (l.costs - exact) * centParts
	if o.side == "sell" {
		r = -r
	}
	o.rest = min(max(0, o.rest+r), centParts-1)
	exact, r = divRest(l.costs, o.fee, 10_000)
	o.feeRest = min(max(0, o.feeRest+r-(l.fees-exact)*10_000), 10_000-1)
}

// cost and fee are what a fill moves, before the fee, and the fee. (One saved
// before the exchange kept count: both rounded down, as was agreed.)
func (l *fillLeg) cost() int64 {
	if l.priced {
		return l.costs
	}
	return orderCost(l.sats, l.price)
}

func (l *fillLeg) fee() int64 {
	if l.priced {
		return l.fees
	}
	return mulDiv64(l.cost(), l.order.fee, 10_000)
}

// cash is what a fill moves in cash, with the fee.
func (l *fillLeg) cash() int64 {
	if l.side == "buy" {
		return l.cost() + l.fee()
	}
	return l.cost() - l.fee()
}

// skimMost is how far an order's fills together may be from the exact sum,
// against the wallet. Signed out of order they can be a few cents off for a
// while; an exchange that takes a cent too many each time is stopped here.
const skimMost = 10 * centParts

// agrees checks what the exchange says a fill of this order moves: each sum may
// only be rounded to a cent next to it. over is what the order's fills then
// took beyond the exact sum, in parts of a cent.
func (o *wOrder) agrees(f FillOffer) (cost, fee, over int64, ok bool) {
	exact, r := divRest(f.Sats, f.Price, centParts)
	if !f.Priced { // an exchange from before, or a fill from then
		return exact, mulDiv64(exact, o.Fee, 10_000), o.Over, true
	}
	exactFee, fr := divRest(f.Cost, o.Fee, 10_000)
	c, d := f.Cost-exact, f.Fee-exactFee
	if c < 0 || c > 1 || d < 0 || d > 1 {
		return f.Cost, f.Fee, o.Over, false
	}
	over = c*centParts - r
	if o.Side == "sell" {
		over = -over
	}
	over += o.Over + (d*10_000-fr)*(centParts/10_000)
	return f.Cost, f.Fee, over, over <= skimMost
}

// XFeesView is the admin page's: the rates, and what they brought in.
type XFeesView struct {
	Now, Book   int64
	Today, Week int64 // cents
	Most        int64 // the most a rate can be
}

func (x *Exchange) feesView(now time.Time) *XFeesView {
	v := &XFeesView{Now: x.fees.Now, Book: x.fees.Book, Most: feeMost}
	for i := 0; i < 7; i++ {
		if d := x.stats[statsDay(now.Add(-time.Duration(i)*24*time.Hour))]; d != nil {
			for _, c := range d.Fees {
				if v.Week += c; i == 0 {
					v.Today += c
				}
			}
		}
	}
	return v
}

// ------------------------------------------------------------------ the wallet

// feeRate is the rate the exchange says for a coin's trades, as the page shows
// it. (w.mu may be held.)
func (w *Wallet) feeRate(chain string, book bool) (int64, error) {
	if isUSD(chain) {
		return 0, nil
	}
	if err := w.quietErr(); err != nil { // it doesn't answer: say so in plain words, not with the last request's error
		return 0, err
	}
	w.reads.again("/v1/info") // (it may be back since)
	var i InfoResp
	if err := w.look("/v1/info", InfoReq{chain}, &i); err != nil {
		return 0, err
	}
	return i.rate(book)
}

// overFee: the exchange takes more than the user agreed to.
type overFee struct{ now, agreed int64 }

func (e overFee) Error() string {
	if e.agreed == 0 {
		return fmt.Sprintf("The exchange takes a fee of %s now, and it took none when you looked.", fmtRate(e.now))
	}
	return fmt.Sprintf("The exchange's fee is %s now, and it was %s when you looked.", fmtRate(e.now), fmtRate(e.agreed))
}
func (e overFee) Unwrap() error { return errUser }

// anyFee as what's agreed: whatever the exchange's rate is.
const anyFee = -1

// feeNow is the rate for the wallet's next trade, at most what was agreed.
func (w *Wallet) feeNow(chain string, book bool, agreed int64) (int64, error) {
	rate, err := w.feeRate(chain, book)
	if err == nil && agreed != anyFee && rate > agreed {
		err = overFee{rate, agreed}
	}
	return rate, err
}

// feeShown refuses a page's trade if the page showed a lower fee than there
// is now (w.mu not held).
func (w *Wallet) feeShown(chain string, r ActionReq) error {
	book := r.Action == "place" || r.Action == "edit"
	if r.Fee == nil || !book && r.Action != "order" && r.Action != "buy" && r.Action != "convert" {
		return nil
	}
	_, err := w.feeNow(chain, book, max(0, *r.Fee))
	return err
}

func (i InfoResp) rate(book bool) (int64, error) {
	r := i.Fee
	if book {
		r = i.FeeBook
	}
	if r < 0 || r > feeMost {
		return 0, userErr("The exchange wants a fee of %s, and your wallet pays at most %s. Not trading.", fmtRate(r), fmtRate(feeMost))
	}
	return r, nil
}
