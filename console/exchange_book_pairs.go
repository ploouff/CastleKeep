package main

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
// nobody notices. If the first side doesn't sign within fillWaitMost, or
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
)

var fillWaitMost = 10 * time.Minute

// waits: another side has to be signed before this one.
func (l *fillLeg) waits() bool { return !l.done && l.first != nil && !l.first.done }

// signFirst says which of a match's two sides goes first, with the coin's
// price at mark.
func signFirst(legs []*fillLeg, mark int64, now time.Time) {
	if len(legs) != 2 || legs[0].price == mark {
		return
	}
	buy, sell := legs[0], legs[1]
	if buy.side != "buy" {
		buy, sell = sell, buy
	}
	if buy.price < mark {
		buy.first, buy.at = sell, now
	} else {
		sell.first, sell.at = buy, now
	}
}

// signing: a wallet has been offered this fill and is finishing it.
func (x *Exchange) signing(chain string, l *fillLeg) bool {
	if xe := x.evm[chain]; xe != nil {
		v := xe.vaults[l.order.vault]
		return v != nil && v.pend != nil && v.pend.leg == l
	}
	v := x.vaults[l.order.vault]
	return v != nil && v.pend != nil && v.pend.leg == l
}

// undoWaiting undoes the matches whose first side won't be signed any more
// (x.mu held).
func (x *Exchange) undoWaiting(chain string, b *book, now time.Time) {
	var again []*bookOrder
	_, ticker, _ := x.priceOf(chain)
	for _, l := range b.legs {
		if l.gone || !l.waits() {
			continue
		}
		f := l.first
		if !f.gone {
			if now.Sub(l.at) < fillWaitMost || x.modeOf(chain) == "offline" {
				continue
			}
			if !x.signing(chain, f) { // (else it can still go ahead, on its own)
				f.gone = true
				o := f.order
				o.undo(f)
				if o.live() {
					b.dropLinked(o, "was cancelled")
				}
				o.status = "cancelled"
				o.note = fmt.Sprintf("Cancelled because your wallet didn't sign: %s of it had matched and the other side waited %s for you, so it didn't happen.",
					fmtCoin(f.sats, ticker), minutes(fillWaitMost))
			}
		}
		l.gone = true
		o := l.order
		o.undo(l)
		o.note = fmt.Sprintf("%s of it had matched, but the other side's wallet didn't sign, so that didn't happen.", fmtCoin(l.sats, ticker))
		if o.status == "filled" {
			o.status = "open"
			if o.now {
				o.status = "cancelled"
			}
		}
		if o.status == "open" {
			again = append(again, o)
		}
	}
	var keep []*fillLeg
	for _, l := range b.legs {
		if !l.gone {
			keep = append(keep, l)
		}
	}
	b.legs = keep
	for _, o := range again {
		if o.status != "open" {
			continue
		}
		if o.pay != "" {
			usd, vault := payVault(o.pay)
			if v := x.evm[usd]; v != nil && v.vaults[vault] != nil && len(v.vaults[vault].states) > 0 && v.vaults[vault].latest().UserSats < x.dollarsHeld(o.pay)*usdCent {
				o.status = "cancelled"
				o.note += " There aren't enough dollars free in your vault to put it back in the book."
				continue
			}
		} else if o.side == "buy" && x.cash[o.account] < x.cashReserved(o.account)+x.cashHeld(o.account, "", false) {
			o.status = "cancelled" // it set aside less at the price it had matched at
			o.note += " There isn't enough cash free to put it back in the book."
			continue
		}
		o.note += " It's back in the book."
		x.match(b, o)
	}
}

func minutes(d time.Duration) string {
	if n := int(d / time.Minute); n != 1 {
		return fmt.Sprintf("%d minutes", n)
	}
	return "a minute"
}

// waitNote is what the owner of an order sees while part of it waits.
func (b *book) waitNote(o *bookOrder, ticker string) string {
	var sats int64
	for _, l := range b.legs {
		if l.order == o && l.waits() {
			sats += l.sats
		}
	}
	if sats == 0 {
		return ""
	}
	return fmt.Sprintf("%s of it has matched. The other side's wallet signs first; if it doesn't within %s, this order goes back in the book.", fmtCoin(sats, ticker), minutes(fillWaitMost))
}
