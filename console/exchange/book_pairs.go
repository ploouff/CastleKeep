package exchange

// Who signs a match first (separate programs). A match between two friends is
// two trades with the exchange, one in each vault, and each wallet signs its
// own. Until both have, the exchange stands in for the other side. At the
// coin's price that costs it nothing. Far from it, it does: someone with two
// accounts could sell to themselves for next to nothing, sign only the side
// that buys, and keep the coins on the other.
//
// So the side that the exchange would lose by waits: with a match below the
// coin's price the seller signs first (the exchange gets coins for less than
// they're worth) and then the buyer; above it, the buyer signs first. Usually
// that's the one who placed the newer order, whose wallet is running, and
// nobody notices. If the first side doesn't sign within FillWaitMost, or
// can't any more, the match is undone: its order is cancelled, and the order
// that waited goes back in the book.
//
// A match at the coin's price can be signed in any order, so the exchange
// still carries what the price does until both wallets have signed. And where
// friends' trades set the price (test prices), "the coin's price" is whatever
// they last traded at.
//
// Test networks only. Not audited.

import (
	"fmt"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
)

var FillWaitMost = 10 * time.Minute

// Waits: another side has to be signed before this one.
func (l *FillLeg) Waits() bool { return !l.Done && l.first != nil && !l.first.Done }

// signFirst says which of a match's two sides goes first, with the coin's
// price at mark.
func signFirst(legs []*FillLeg, mark int64, now time.Time) {
	if len(legs) != 2 || legs[0].Price == mark {
		return
	}
	buy, sell := legs[0], legs[1]
	if buy.Side != "buy" {
		buy, sell = sell, buy
	}
	if buy.Price < mark {
		buy.first, buy.at = sell, now
	} else {
		sell.first, sell.at = buy, now
	}
}

// signing: a wallet has been offered this fill and is finishing it.
func (x *Exchange) signing(chain string, l *FillLeg) bool {
	v := x.find(chain, l.Order.Vault)
	if v == nil {
		return false
	}
	d := trade(v)
	return d != nil && d.leg == l
}

// UndoWaiting undoes the matches whose first side won't be signed any more
// (x.mu held).
func (x *Exchange) UndoWaiting(chain string, b *book, now time.Time) {
	var again []*BookOrder
	_, ticker, _ := x.PriceOf(chain)
	for _, l := range b.Legs {
		if l.gone || !l.Waits() {
			continue
		}
		f := l.first
		if !f.gone {
			if now.Sub(l.at) < FillWaitMost || x.modeOf(chain) == "offline" {
				continue
			}
			if !x.signing(chain, f) { // (else it can still go ahead, on its own)
				f.gone = true
				o := f.Order
				o.Undo(f)
				if o.Live() {
					b.dropLinked(o, "was cancelled")
				}
				o.Status = "cancelled"
				o.Note = fmt.Sprintf("Cancelled because your wallet didn't sign: %s of it had matched and the other side waited %s for you, so it didn't happen.",
					basics.FmtCoin(f.Sats, ticker), minutes(FillWaitMost))
			}
		}
		l.gone = true
		o := l.Order
		o.Undo(l)
		o.Note = fmt.Sprintf("%s of it had matched, but the other side's wallet didn't sign, so that didn't happen.", basics.FmtCoin(l.Sats, ticker))
		if o.Status == "filled" {
			o.Status = "open"
			if o.now {
				o.Status = "cancelled"
			}
		}
		if o.Status == "open" {
			again = append(again, o)
		}
	}
	var keep []*FillLeg
	for _, l := range b.Legs {
		if !l.gone {
			keep = append(keep, l)
		}
	}
	b.Legs = keep
	for _, o := range again {
		if o.Status != "open" {
			continue
		}
		if o.Pay != "" {
			usd, vault := nodes.PayVault(o.Pay)
			if v := x.find(usd, vault); v != nil && v.now().Index >= 0 && v.now().User < x.DollarsHeld(o.Pay)*basics.USDCent {
				o.Status = "cancelled"
				o.Note += " There aren't enough dollars free in your vault to put it back in the book."
				continue
			}
		} else if o.Side == "buy" && x.CashOf[o.Account] < x.cashReserved(o.Account)+x.CashHeld(o.Account, "", false) {
			o.Status = "cancelled" // it set aside less at the price it had matched at
			o.Note += " There isn't enough cash free to put it back in the book."
			continue
		}
		o.Note += " It's back in the book."
		x.Match(b, o)
	}
}

func minutes(d time.Duration) string {
	if n := int(d / time.Minute); n != 1 {
		return fmt.Sprintf("%d minutes", n)
	}
	return "a minute"
}

// waitNote is what the owner of an order sees while part of it waits.
func (b *book) waitNote(o *BookOrder, ticker string) string {
	var sats int64
	for _, l := range b.Legs {
		if l.Order == o && l.Waits() {
			sats += l.Sats
		}
	}
	if sats == 0 {
		return ""
	}
	return fmt.Sprintf("%s of it has matched. The other side's wallet signs first; if it doesn't within %s, this order goes back in the book.", basics.FmtCoin(sats, ticker), minutes(FillWaitMost))
}
