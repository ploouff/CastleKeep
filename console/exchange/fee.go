package exchange

import (
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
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
// cent (BookOrder.take), so filling in parts costs what it does in one go. The
// wallet checks that sum (wOrder.agrees). The exchange says its rates with
// its prices (/v1/info), and the wallet sends the rate it showed along with
// every trade: with any other rate the exchange refuses, so a fee never changes
// under somebody's hands. An order keeps the rate it was placed with.
//
// Off (0) unless the operator's program turns it on (DefaultFees): the tests'
// exchanges have none. Test networks only. Not audited.

const (
	FeeNowDefault  = 50 // 0.5%
	FeeBookDefault = 10 // 0.1%

)

type FeeCfg struct {
	Now, Book int64
	Set       bool // chosen or loaded, so DefaultFees leaves it
}

// ------------------------------------------------------------------ the exchange

// DefaultFees turns the usual rates on, unless the operator chose others.
func (x *Exchange) DefaultFees() {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	if !x.Fees.Set {
		x.Fees = FeeCfg{FeeNowDefault, FeeBookDefault, true}
	}
}

// FeesReq changes the rates (admin page).
type FeesReq struct{ Now, Book int64 }

func (x *Exchange) SetFees(r FeesReq) (talk.Empty, error) {
	if min(r.Now, r.Book) < 0 || max(r.Now, r.Book) > rules.FeeMost {
		return talk.Empty{}, basics.UserErr("Set each fee between 0%% and %s.", basics.FmtRate(rules.FeeMost))
	}
	x.Mu.Lock()
	defer x.Mu.Unlock()
	x.Fees = FeeCfg{r.Now, r.Book, true}
	x.Save()
	return talk.Empty{}, nil
}

// feeOn is the rate on a coin's trades.
func (x *Exchange) feeOn(chain string, book bool) int64 {
	switch {
	case basics.IsUSD(chain):
		return 0
	case book:
		return x.Fees.Book
	}
	return x.Fees.Now
}

// feeAgreed: the wallet knows the fee it's about to pay. 0 from a wallet that
// may not know there are fees at all.
func feeAgreed(theirs, ours int64) error {
	switch {
	case theirs == ours:
		return nil
	case theirs == 0:
		return basics.UserErr("This exchange takes a fee of %s on that, and your wallet doesn't show it yet. Reload the page, or update your wallet, and try again.", basics.FmtRate(ours))
	}
	return basics.UserErr("The exchange's fee is %s now, not %s. Look at it again and retry.", basics.FmtRate(ours), basics.FmtRate(theirs))
}

// Needs is what an order's rest takes in cash at its own price: that's set
// aside for a buy. (A better price only makes it less.)
func (o *BookOrder) Needs() int64 {
	all := *o
	cost, fee := all.Take(o.Left, o.Price)
	if o.Side == "buy" {
		return cost + fee
	}
	return cost - fee
}

// Take works out what a fill of an order moves: what the coins cost, and the
// fee, in cents. rest and feeRest carry over what the order paid beyond the
// exact sum so far (what it's still owed, for a sale) in parts of a cent, so
// all its fills together cost what they would in one go.
func (o *BookOrder) Take(sats, price int64) (cost, fee int64) {
	cost, r := basics.DivRest(sats, price, basics.CentParts)
	if o.Side == "buy" {
		if r > o.rest {
			cost, o.rest = cost+1, o.rest+basics.CentParts
		}
		o.rest -= r
	} else if o.rest += r; o.rest >= basics.CentParts {
		cost, o.rest = cost+1, o.rest-basics.CentParts
	}
	fee, r = basics.DivRest(cost, o.Fee, 10_000)
	if r > o.feeRest {
		fee, o.feeRest = fee+1, o.feeRest+10_000
	}
	o.feeRest -= r
	return cost, fee
}

// Undo puts the coins of a fill that doesn't happen back into its order, and
// its parts of a cent (as far as later fills didn't use them).
func (o *BookOrder) Undo(l *FillLeg) {
	o.Left += l.Sats
	if !l.Priced {
		return
	}
	exact, r := basics.DivRest(l.Sats, l.Price, basics.CentParts)
	r -= (l.Costs - exact) * basics.CentParts
	if o.Side == "sell" {
		r = -r
	}
	o.rest = min(max(0, o.rest+r), basics.CentParts-1)
	exact, r = basics.DivRest(l.Costs, o.Fee, 10_000)
	o.feeRest = min(max(0, o.feeRest+r-(l.Fees-exact)*10_000), 10_000-1)
}

// cost and fee are what a fill moves, before the fee, and the fee. (One saved
// before the exchange kept count: both rounded down, as was agreed.)
func (l *FillLeg) cost() int64 {
	if l.Priced {
		return l.Costs
	}
	return basics.OrderCost(l.Sats, l.Price)
}

func (l *FillLeg) fee() int64 {
	if l.Priced {
		return l.Fees
	}
	return basics.MulDiv64(l.cost(), l.Order.Fee, 10_000)
}

// Cash is what a fill moves in cash, with the fee.
func (l *FillLeg) Cash() int64 {
	if l.Side == "buy" {
		return l.cost() + l.fee()
	}
	return l.cost() - l.fee()
}

// XFeesView is the admin page's: the rates, and what they brought in.
type XFeesView struct {
	Now, Book   int64
	Today, Week int64 // cents
	Most        int64 // the most a rate can be
}

func (x *Exchange) FeesView(now time.Time) *XFeesView {
	v := &XFeesView{Now: x.Fees.Now, Book: x.Fees.Book, Most: rules.FeeMost}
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
