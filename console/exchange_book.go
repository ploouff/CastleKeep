package main

// The order book (separate programs). Several users, each with their own
// wallet and vaults, place limit orders for a coin against cash. The exchange
// matches them (best price first, then oldest first) and sits in the middle of
// every match:
//
//	Alice sells 0.1 BTC to Bob at $64,000:
//	  Alice's vault: a new state moves 0.1 BTC from her side to the exchange's side;
//	                 her cash goes up by $6,400.
//	  Bob's vault:   a new state moves 0.1 BTC from the exchange's side to his side
//	                 (the exchange's coins added as buying capacity); his cash goes down.
//
// Each side of a match ("a fill") is an ordinary state change in that user's
// own vault, signed the usual way. A wallet only signs a fill that matches an
// order it placed: same coin and side, no more than is left, and at its price
// or better. Until then the coins and cash the order needs stay reserved.
// The price of the last trade becomes the coin's price.
//
// Stop orders (stop-loss, take-profit): an order with a trigger price waits
// outside the book ("waiting": nobody sees it, nothing matches it) until the
// coin's price reaches the trigger, falling to it or rising to it as the
// order says. Then it becomes an ordinary limit order at its own price and
// matches what it can. The coins or cash it needs are set aside while it
// waits, and the wallet checks its fills against the limit price as usual,
// so it must be running (or opened later) to sign them. The coin's price is
// the one the page shows: the last trade between friends, the exchange's
// test price or the real-world price (chart_prices.go).
//
// A trailing stop is a stop order whose trigger follows the price at a set
// distance (Trail, in hundredths of a percent), only ever in the order's
// favour: a sell's trigger rises as the price rises and never falls, so it
// starts once the price has fallen that far from its highest; a buy's falls
// with the price and starts once the price has risen that far from its
// lowest. Its limit moves with the trigger in proportion. Since both only
// move in the user's favour, the wallet keeps checking fills against the
// limit it asked for.
//
// Linked orders (one cancels the other): an order can be linked with one
// other waiting or open order of the same account, coin and side, such as a
// take-profit and a stop-loss on the same coins. Once one of them starts or
// fills, the exchange cancels the other; cancelling one cancels both. Only
// the bigger of the two is set aside, since only one of them can go ahead.
//
// Orders that expire: an order can be good until a time (Until): then the
// exchange cancels what's left of it, with a note, as if the user had (a
// linked order goes with it). Or it can be "fill now or cancel" (FillNow):
// it matches what it can when placed and the rest is cancelled at once, so it
// never waits in the book.
//
// Dollars from a vault: a buy can be paid from the account's dollar vault
// instead of its cash (Pay). The dollars it needs are set aside there. Each
// fill is then a swap whose selling side goes first (vault_swap.go): the
// wallet signs the dollars over, and the coins follow. If the dollar vault is
// settled or left, the order is cancelled. A sale whose money should end up in
// the dollar vault is an ordinary order; the wallet moves the money in
// afterwards (moveInTick, vault_dollars.go).
//
// Test networks only. Not audited.

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// ------------------------------------------------------------------ messages

type PlaceReq struct {
	Account, Chain, VaultID, Side string
	Price                         int64 // millionths of a dollar per coin (base_price.go)
	Sats                          int64
	PriceUnit                     int64  // perDollar; 0 from a wallet made when prices were whole dollars, which is refused
	Trigger                       int64  `json:",omitempty"` // a stop order: waits until the coin's price reaches this (same unit); 0 = an ordinary order
	Above                         bool   `json:",omitempty"` // with Trigger: when the price rises to it; else when it falls to it
	Trail                         int64  `json:",omitempty"` // a trailing stop: the trigger follows the price at this distance, in hundredths of a percent; Trigger and Price are where it starts
	Link                          int    `json:",omitempty"` // link with this order of yours: once one starts or fills, the other is cancelled
	Until                         int64  `json:",omitempty"` // good until this time (Unix seconds): then what's left is cancelled; 0 = until cancelled
	FillNow                       bool   `json:",omitempty"` // match what it can now and cancel the rest straight away
	Ref                           string `json:",omitempty"` // the wallet's own name for it: the same request again places nothing new (vault_finish.go)
	Pay                           string `json:",omitempty"` // a buy: pay from this dollar vault, not with cash
	Fee                           int64  `json:",omitempty"` // the rate the wallet agreed to (exchange_fee.go)
	Proto                         int    `json:",omitempty"` // centProto (vault_finish.go)
}
type PlaceResp struct {
	OrderID int
	Matched int64 // how much matched straight away
}
type CancelReq struct {
	Account string
	OrderID int
	Unknown bool `json:",omitempty"` // the wallet does not know the order, so it signs none of its fills (takeBack)
}
type BookReq struct{ Chain, Account string }
type BookLevel struct {
	Price, Sats int64
	House       int64 `json:",omitempty"` // how much of Sats is the exchange's own quote (exchange_maker.go)
}
type BookTrade struct {
	Price, Sats int64
	Time        string
}
type BookOrderView struct {
	ID                int
	Side, Status      string // status: open, waiting (a stop order whose trigger hasn't been reached), filled, cancelled
	Price, Sats, Left int64
	Note              string `json:",omitempty"` // why the exchange cancelled it, or when a stop order started
	Trigger           int64  `json:",omitempty"` // a stop order's trigger price (a trailing stop's, now)
	Above             bool   `json:",omitempty"` // it starts when the price rises to Trigger (else falls to it)
	Trail             int64  `json:",omitempty"` // a trailing stop: how far the trigger follows the price, hundredths of a percent
	Link              int    `json:",omitempty"` // the order it's linked with
	Until             int64  `json:",omitempty"` // good until this time (Unix seconds)
	Ref               string `json:",omitempty"` // the wallet's own name for it (PlaceReq.Ref)
	With              string `json:",omitempty"` // "usd": paid from the dollar vault (the wallet adds it to a sale whose money goes there)
}
type BookResp struct {
	Bids, Asks []BookLevel
	Trades     []BookTrade
	Mine       []BookOrderView
	Price      int64
	Maker      string      `json:",omitempty"` // what the exchange's own quotes are, if it has any here
	Triggers   bool        `json:",omitempty"` // the exchange takes stop orders (an older one doesn't)
	Trailing   bool        `json:",omitempty"` // the exchange takes trailing stops and linked orders
	Expiry     bool        `json:",omitempty"` // the exchange takes orders that expire (Until, FillNow)
	Dollars    bool        `json:",omitempty"` // the exchange takes buys paid from a dollar vault
	Hold       *OrdersHold `json:",omitempty"` // what your orders set aside
}
type FillReq struct {
	Account, Chain string
	UHash          []byte // Bitcoin/Litecoin: hash of the wallet's secret for the new state
	Proto          int    `json:",omitempty"` // centProto (vault_finish.go)
}
type FillOffer struct {
	OrderID int
	Side    string
	Price   int64
	Sats    int64
	Leg     *SwapOfferLeg // nil when nothing is waiting
	Pay     *SwapOfferLeg `json:",omitempty"` // paid from the dollar vault: that side, to be signed first
	Priced  bool          `json:",omitempty"` // Cost and Fee are what it comes to, in cents (wOrder.agrees)
	Cost    int64         `json:",omitempty"`
	Fee     int64         `json:",omitempty"`
	PutBack bool          `json:",omitempty"` // the wallet should show the exchange what it has (app_put_back.go)
}

// ------------------------------------------------------------------ exchange side

type bookOrder struct {
	id                    int
	account, chain, vault string
	side                  string
	price, sats, left     int64
	seq                   int
	status                string    // open, waiting (a stop order), filled, cancelled
	house                 bool      // the exchange's own quote (exchange_maker.go): no account, vault or id, not saved
	note                  string    // why the exchange cancelled it, if it did (chart_prices.go), or when a stop order started
	trigger               int64     // a stop order's trigger price; 0 = none
	above                 bool      // the trigger is reached when the price rises to it (else when it falls to it)
	trail                 int64     // a trailing stop: hundredths of a percent; 0 = none
	t0, p0                int64     // a trailing stop's starting trigger and limit (its limit moves in proportion)
	link                  int       // the order it's linked with; 0 = none
	until                 int64     // good until this time (Unix seconds); 0 = until cancelled
	ref                   string    // the wallet's own name for it (PlaceReq.Ref)
	now                   bool      // "fill now or cancel": never waits in the book
	pay                   string    // a buy paid from this dollar vault; "": with cash
	fee                   int64     // the rate it was placed with (exchange_fee.go)
	rest, feeRest         int64     // parts of a cent carried over between its fills (take)
	over                  int64     // since when it's finished, as tidyBooks saw it (Unix seconds); 0 = it isn't
	rec                   *orderRec // its record in the file (app_save.go)
}

// Finished orders stay in the lists for a while, so a wallet that comes back
// finds out what happened to its own.
var (
	ordersKeep = 30 * 24 * time.Hour
	ordersMost = 200 // finished ones kept per account and coin
	tidyEvery  = 10 * time.Minute
)

// tidyBooks forgets orders that finished long ago and fills that are done, so
// the lists the exchange goes through don't get longer forever (x.mu held).
func (x *Exchange) tidyBooks(now time.Time) {
	if now.Sub(x.tidied) < tidyEvery {
		return
	}
	x.tidied = now
	for chain, b := range x.books {
		busy := map[*bookOrder]bool{}
		var legs []*fillLeg
		for _, l := range b.legs {
			if !l.done {
				legs, busy[l.order] = append(legs, l), true
			}
		}
		if len(legs) != len(b.legs) {
			b.legs = legs
			// An offer's record says which fill it's for by its place in the list.
			for _, v := range x.vaults {
				if v.chain == chain && v.pend != nil && v.pend.leg != nil {
					busy[v.pend.leg.order], v.touched = true, true
				}
			}
			if xe := x.evm[chain]; xe != nil {
				for _, v := range xe.vaults {
					if v.pend != nil && v.pend.leg != nil {
						busy[v.pend.leg.order], v.touched = true, true
					}
				}
			}
			for _, n := range usdNets { // (a fill paid from a dollar vault)
				usd := x.evm[n.ID]
				if usd == nil || isUSD(chain) {
					continue
				}
				for _, v := range usd.vaults {
					if v.pend != nil && v.pend.leg != nil {
						busy[v.pend.leg.order], v.touched = true, true
					}
				}
			}
		}
		kept := map[string]int{} // finished ones by account, newest first
		keep := make([]*bookOrder, 0, len(b.orders))
		for i := len(b.orders) - 1; i >= 0; i-- {
			o := b.orders[i]
			if !o.house && !o.live() && !busy[o] {
				if o.over == 0 {
					o.over = now.Unix()
				}
				if kept[o.account]++; kept[o.account] > ordersMost || now.Unix()-o.over > int64(ordersKeep/time.Second) {
					continue
				}
			} else {
				o.over = 0
			}
			keep = append(keep, o)
		}
		for i, j := 0, len(keep)-1; i < j; i, j = i+1, j-1 {
			keep[i], keep[j] = keep[j], keep[i]
		}
		b.orders = keep
	}
}

// Orders that expire: how far ahead "good until" may be.
const (
	untilLeast = 60              // a minute
	untilMost  = 366 * 24 * 3600 // a year
)

// expired is whether o's time is up at now.
func (o *bookOrder) expired(now int64) bool { return o.until != 0 && now >= o.until && o.live() }

// expireOrders cancels what's left of every order whose time is up (x.mu
// held): from Tick, and before the book is matched or shown.
func (x *Exchange) expireOrders(now time.Time) {
	for _, b := range x.books {
		for _, o := range b.orders {
			if o.expired(now.Unix()) {
				o.status = "cancelled"
				o.note = fmt.Sprintf("Expired at %s (it was good until then).", time.Unix(o.until, 0).UTC().Format("2006-01-02 15:04 UTC"))
				b.dropLinked(o, "expired")
			}
		}
	}
}

// Trailing stops: the distance allowed, in hundredths of a percent.
const (
	trailMin = 10   // 0.1%
	trailMax = 5000 // 50%
)

// trailTrigger is where a trailing stop's trigger would be with the price at
// price: trail below it for a sell (above false), trail above it for a buy.
func trailTrigger(price, trail int64, above bool) int64 {
	if above {
		return roundPrice(mulDiv64(price, 10000+trail, 10000))
	}
	return roundPrice(mulDiv64(price, 10000-trail, 10000))
}

// follow moves a waiting trailing stop's trigger after the price, only ever
// in the order's favour, and its limit with it in proportion.
func (o *bookOrder) follow(price int64) {
	if o.trail == 0 || o.status != "waiting" || o.t0 < 1 {
		return
	}
	t := trailTrigger(price, o.trail, o.above)
	if o.above && t < o.trigger { // a buy: lower is better
		o.trigger = t
		o.price = min(o.p0, max(1, roundPrice(mulDiv64(o.p0, t, o.t0))))
	} else if !o.above && t > o.trigger { // a sell: higher is better
		o.trigger = t
		o.price = max(o.p0, roundPrice(mulDiv64(o.p0, t, o.t0)))
	}
}

// partner is o's linked order, if it's still live.
func (b *book) partner(o *bookOrder) *bookOrder {
	if o.link == 0 {
		return nil
	}
	for _, p := range b.orders {
		if p.id == o.link && p.link == o.id && p.live() {
			return p
		}
	}
	return nil
}

// dropLinked cancels o's linked order, if it's still live (x.mu held).
func (b *book) dropLinked(o *bookOrder, why string) {
	if p := b.partner(o); p != nil {
		p.status = "cancelled"
		p.note = fmt.Sprintf("Cancelled because its linked order #%d %s.", o.id, why)
	}
}

// counted says whether a live order's coins or cash count as set aside: of
// two linked orders only the one that needs more counts (the older one if
// they need the same), since only one of them can go ahead.
func (b *book) counted(o *bookOrder, need func(*bookOrder) int64) bool {
	p := b.partner(o)
	if p == nil {
		return true
	}
	a, c := need(o), need(p)
	return a > c || a == c && o.seq < p.seq
}

// vaultOver says why a vault can't trade any more ("" while it can), and
// which of its fills a wallet may still finish: during an exit on Bitcoin and
// Litecoin it may publish a state it was offered (watchOffers).
func (x *Exchange) vaultOver(chain, id string) (why string, out *fillLeg) {
	if xe := x.evm[chain]; xe != nil {
		switch v := xe.vaults[id]; {
		case v == nil || v.closed && !v.settling:
			return "its vault is closed", nil
		case v.settling:
			return "its vault was settled", nil
		case v.exiting:
			return "an exit from its vault was requested", nil
		case v.putBack:
			return putBackWhy, nil
		}
		return "", nil
	}
	if x.chains[chain] == nil {
		return "", nil // not running this time
	}
	v := x.vaults[id]
	switch {
	case v == nil:
		return "its vault is closed", nil
	case v.settling:
		why = "its vault was settled"
	case v.exiting:
		why = "an exit from its vault was requested"
	case v.closed != "":
		why = "its vault is closed"
	case v.putBack || v.settleOnly():
		why = putBackWhy
	}
	if v.pend != nil && v.closed == "" {
		out = v.pend.leg
	}
	return why, out
}

// endOrders cancels the orders of vaults that can't trade any more (x.mu
// held). Fills their wallets haven't signed don't happen any more either:
// left in line, they'd keep the account's later fills waiting.
// The same goes for a fill the vault doesn't have the coins for, which older
// versions let happen (freeToTrade).
func (x *Exchange) endOrders() {
	for chain, b := range x.books {
		back, short := map[*bookOrder]int64{}, map[*bookOrder]bool{}
		var keep []*fillLeg
		for _, l := range b.legs {
			if !l.done {
				why, out := x.vaultOver(chain, l.order.vault)
				if why == "" && x.fillShort(chain, l) {
					why, short[l.order] = "short", true
				}
				if why == "" && l.owes() {
					if why, _ = x.vaultOver(payVault(l.order.pay)); why == "" && x.dollarsShort(l) {
						why, short[l.order] = "short", true
					}
					if why != "" {
						out = nil
					}
				}
				if why != "" && out != l {
					l.gone = true
					l.order.undo(l)
					back[l.order] += l.sats
					continue
				}
			}
			keep = append(keep, l)
		}
		b.legs = keep
		for _, o := range b.orders {
			if o.house || !o.live() && back[o] == 0 {
				continue
			}
			why, _ := x.vaultOver(chain, o.vault)
			if why == "" && o.pay != "" {
				if why, _ = x.vaultOver(payVault(o.pay)); why != "" {
					why = strings.Replace(why, "its vault", "the dollar vault that pays for it", 1)
				}
			}
			if why == "" && short[o] {
				why = "your vault doesn't have the coins for it any more"
				if o.pay != "" {
					why = "your vaults don't have the coins or the dollars for it any more"
				}
			}
			if why == "" {
				continue
			}
			o.status = "cancelled"
			o.note = "Cancelled because " + why + "."
			if n := back[o]; n > 0 {
				_, t, _ := x.priceOf(chain)
				o.note += fmt.Sprintf(" %s of it had matched, but your wallet hadn't signed that yet, so it didn't happen.", fmtCoin(n, t))
			}
		}
		x.undoWaiting(chain, b, time.Now()) // (exchange_book_pairs.go)
	}
}

// fillShort: a vault with nothing under way holds too little for a fill.
func (x *Exchange) fillShort(chain string, l *fillLeg) bool {
	var user, exch int64
	if xe := x.evm[chain]; xe != nil {
		v := xe.vaults[l.order.vault]
		if v == nil || v.pend != nil || len(v.states) == 0 {
			return false
		}
		user, exch = v.latest().UserSats, v.latest().ExchSats
	} else {
		v := x.vaults[l.order.vault]
		if v == nil || v.pend != nil || len(v.states) == 0 {
			return false
		}
		user, exch = v.latest().UserSats, v.latest().ExchSats
	}
	return l.sats > map[string]int64{"sell": user, "buy": exch}[l.side]
}

// owes: the dollars for this fill are still in the dollar vault.
func (l *fillLeg) owes() bool { return l.order.pay != "" && !l.paid && !l.done }

// dollarsShort: a dollar vault with nothing under way holds too little for a fill.
func (x *Exchange) dollarsShort(l *fillLeg) bool {
	usd, vault := payVault(l.order.pay)
	xe := x.evm[usd]
	if xe == nil {
		return false // not running this time
	}
	v := xe.vaults[vault]
	return v != nil && v.pend == nil && len(v.states) > 0 && l.cash()*usdCent > v.latest().UserSats
}

// dollarsHeld is what orders set aside in a dollar vault (its payKey), in cents.
func (x *Exchange) dollarsHeld(vault string) (cents int64) {
	for _, b := range x.books {
		for _, o := range b.orders {
			if o.pay == vault && o.live() && b.counted(o, (*bookOrder).needs) {
				cents += o.needs()
			}
		}
		for _, l := range b.legs {
			if l.owes() && l.order.pay == vault {
				cents += l.cash()
			}
		}
	}
	return
}

// payWith is the dollars a buy is paid with, "" for cash.
func (o *bookOrder) payWith() string {
	if o.pay == "" {
		return ""
	}
	usd, _ := payVault(o.pay)
	return usd
}

// hasUSD: the exchange has dollar vaults on some network (x.mu held).
func (x *Exchange) hasUSD() bool {
	for _, n := range usdNets {
		if x.evm[n.ID] != nil {
			return true
		}
	}
	return false
}

// live: the order still needs its coins or cash (open, or a stop order waiting).
func (o *bookOrder) live() bool { return o.status == "open" || o.status == "waiting" }

// reached says whether a stop order's trigger is reached at price.
func (o *bookOrder) reached(price int64) bool {
	if o.above {
		return price >= o.trigger
	}
	return price <= o.trigger
}

// triggerText says when a stop order starts, for messages and notes.
func triggerText(trigger int64, above bool) string {
	if above {
		return "rises to " + fmtPrice(trigger)
	}
	return "falls to " + fmtPrice(trigger)
}

// fillLeg is one user's side of a match, waiting for that user's signature.
type fillLeg struct {
	order       *bookOrder
	side        string
	price, sats int64
	done        bool
	first       *fillLeg  // the other side of the match, if that has to be signed before this (exchange_book_pairs.go)
	at          time.Time // with first: since when it waits
	gone        bool      // taken out of the line: it doesn't happen
	priced      bool      // costs and fees are what it moves, in cents (bookOrder.take)
	costs, fees int64
	paid        bool // the dollars for it came out of the dollar vault, so its cash is here
}

type book struct {
	orders []*bookOrder
	legs   []*fillLeg
	trades []BookTrade
	seq    int
}

func (x *Exchange) bookFor(chain string) *book {
	if x.books == nil {
		x.books = map[string]*book{}
	}
	b, ok := x.books[chain]
	if !ok {
		b = &book{}
		x.books[chain] = b
	}
	return b
}

// vaultShares returns the user's and the exchange's side of a vault now.
func (x *Exchange) vaultShares(chain, vault, account string) (user, exch int64, err error) {
	if isEVM(chain) {
		xe, v, err := x.ethVault(chain, vault)
		if err != nil {
			return 0, 0, err
		}
		if v.account != account || len(v.states) == 0 {
			return 0, 0, userErr("That vault isn't yours or isn't open.")
		}
		if err := x.ethTradable(xe, v); err != nil {
			return 0, 0, err
		}
		l := v.latest()
		user, exch = l.UserSats, l.ExchSats
		if p := v.pend; p != nil && p.st != nil && p.leg == nil && p.side != "fill-pay" { // what a trade being signed takes isn't free
			user, exch = min(user, p.st.UserSats), min(exch, p.st.ExchSats)
		}
		return user, exch, nil
	}
	v, xc, err := x.vault(vault)
	if err != nil {
		return 0, 0, err
	}
	if v.account != account || v.chain != chain {
		return 0, 0, userErr("That vault isn't yours.")
	}
	if v.settling {
		return 0, 0, userErr("A settlement was signed for this vault, so it can't trade any more.")
	}
	if err := x.tradable(v, xc); err != nil {
		return 0, 0, err
	}
	if v.settleOnly() {
		return 0, 0, userErr(putBackOnly)
	}
	l := v.latest()
	user, exch = l.UserSats, l.ExchSats
	if p := v.pend; p != nil && p.st != nil && p.leg == nil { // (or the fee for buying capacity)
		user, exch = min(user, p.st.UserSats), min(exch, p.st.ExchSats)
	}
	return user, exch, nil
}

// reserved: what open and waiting orders and unsigned fills already need
// from a vault (coins on a side) and from an account (cash for buys).
func (b *book) reserved(vault, side string) (sats int64) {
	left := func(o *bookOrder) int64 { return o.left }
	for _, o := range b.orders {
		if o.vault == vault && o.side == side && o.live() && b.counted(o, left) {
			sats += o.left
		}
	}
	for _, l := range b.legs {
		if !l.done && l.order.vault == vault && l.side == side {
			sats += l.sats
		}
	}
	return
}

// OrdersHold is what an account's orders set aside: coins of its vault on one
// chain (Sell: its own, Buy: the exchange's) and cash, in cents.
type OrdersHold struct{ Sell, Buy, Cash int64 }

func (x *Exchange) ordersHold(chain, account string) (h OrdersHold) {
	h.Cash = x.cashReserved(account) + x.cashHeld(account, "", false)
	if isUSD(chain) {
		if xe := x.evm[chain]; xe != nil {
			for id, v := range xe.vaults {
				if v.account == account {
					h.Sell += x.dollarsHeld(payKey(chain, id)) * usdCent
				}
			}
		}
		return
	}
	b, seen := x.bookFor(chain), map[string]bool{}
	for _, o := range b.orders {
		if o.account == account && !o.house && !seen[o.vault] {
			seen[o.vault] = true
			h.Sell += b.reserved(o.vault, "sell")
			h.Buy += b.reserved(o.vault, "buy")
		}
	}
	return
}

// freeToTrade: a trade made straight away ("Trade now", a swap, the fee for
// buying capacity) can't use coins the account's orders have set aside. A
// fill the vault no longer has the coins for could never be signed, and would
// keep every later one waiting.
func (x *Exchange) freeToTrade(chain, vault, side string, sats, has int64, ticker string) error {
	held := x.bookFor(chain).reserved(vault, side)
	if isUSD(chain) {
		if held = 0; side == "sell" { // no order book, but orders for coins may be paid from it
			held = x.dollarsHeld(payKey(chain, vault)) * usdCent
		}
	}
	if held == 0 || sats <= has-held {
		return nil
	}
	free := max(0, has-held)
	if isUSD(chain) {
		return userErr("Your orders in the order book set %s of your dollar vault aside, so %s of it is free. Cancel an order to use more.", fmtCoin(held, ticker), fmtCoin(free, ticker))
	}
	if side == "sell" {
		return userErr("Your orders in the order book set %s aside, so you have %s free to sell. Cancel an order to sell more.", fmtCoin(held, ticker), fmtCoin(free, ticker))
	}
	return userErr("Your orders in the order book set %s of the exchange's side of your vault aside, so you can buy at most %s. Cancel one, or ask for more buying capacity.", fmtCoin(held, ticker), fmtCoin(free, ticker))
}

func (x *Exchange) cashReserved(account string) (cents int64) {
	for _, b := range x.books {
		for _, o := range b.orders {
			if o.account == account && o.side == "buy" && o.pay == "" && o.live() && b.counted(o, (*bookOrder).needs) {
				cents += o.needs()
			}
		}
		for _, l := range b.legs {
			if !l.done && l.order.account == account && l.side == "buy" && !l.owes() {
				cents += l.cash()
			}
		}
	}
	return
}

func (x *Exchange) place(r PlaceReq) (PlaceResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if !x.knownChain(r.Chain) || isUSD(r.Chain) {
		return PlaceResp{}, userErr("There's no order book for that.")
	}
	if r.PriceUnit == perDollar && r.Proto < centProto {
		return PlaceResp{}, userErr(oldWallet)
	}
	if r.Ref != "" {
		if len(r.Ref) > 64 {
			return PlaceResp{}, userErr("Bad order reference.")
		}
		for _, o := range x.bookFor(r.Chain).orders {
			if o.ref == r.Ref && o.account == r.Account && !o.house {
				return PlaceResp{OrderID: o.id, Matched: o.sats - o.left}, x.saveNow() // already placed: the wallet didn't get the answer
			}
		}
	}
	if err := feeAgreed(r.Fee, x.feeOn(r.Chain, true)); err != nil {
		return PlaceResp{}, err
	}
	if r.PriceUnit != perDollar {
		return PlaceResp{}, userErr("This wallet is older than the exchange, which now has prices with up to six decimals. Update the wallet (git pull) and place the order again.")
	}
	if r.Sats < 1000 {
		return PlaceResp{}, userErr("Enter an amount of at least 0.00001.")
	}
	if err := priceOK(r.Price); err != nil {
		return PlaceResp{}, err
	}
	if r.Side != "buy" && r.Side != "sell" {
		return PlaceResp{}, userErr("Unknown order side.")
	}
	if r.Pay != "" && r.Side != "buy" {
		return PlaceResp{}, userErr("Only a buy can be paid from a dollar vault.")
	}
	if r.Trail != 0 {
		switch {
		case r.Trail < trailMin || r.Trail > trailMax:
			return PlaceResp{}, userErr("A trailing stop follows the price at between 0.1%% and 50%%.")
		case r.Trigger == 0:
			return PlaceResp{}, userErr("A trailing stop needs the trigger it starts at.")
		case r.Above != (r.Side == "buy"):
			return PlaceResp{}, userErr("A trailing stop sells when the price falls, or buys when it rises.")
		case r.Side == "sell" && r.Price > r.Trigger, r.Side == "buy" && r.Price < r.Trigger:
			return PlaceResp{}, userErr("A trailing stop's limit price must be at or beyond its trigger (at or below it for a sell, at or above it for a buy).")
		}
	}
	if r.FillNow && (r.Trigger != 0 || r.Trail != 0 || r.Link != 0 || r.Until != 0) {
		return PlaceResp{}, userErr("A \"fill now or cancel\" order can't also be a stop order, linked, or good until a time: it never waits.")
	}
	if r.Until != 0 {
		switch left := r.Until - time.Now().Unix(); {
		case left < untilLeast:
			return PlaceResp{}, userErr("Pick a time at least a minute from now for the order to be good until.")
		case left > untilMost:
			return PlaceResp{}, userErr("An order can be good until at most a year from now.")
		}
	}
	if r.Trigger != 0 {
		if err := priceOK(r.Trigger); err != nil {
			return PlaceResp{}, userErr("The trigger price: %v", err)
		}
		now, _, err := x.priceOf(r.Chain)
		if err != nil {
			return PlaceResp{}, err
		}
		if r.Trail != 0 {
			// It starts where the page asked, or nearer the price if the
			// price has moved the order's way since; never further.
			t := trailTrigger(now, r.Trail, r.Above)
			if r.Above && t < r.Trigger { // a buy: lower is better
				r.Price, r.Trigger = min(r.Price, roundPrice(mulDiv64(r.Price, t, r.Trigger))), t
			} else if !r.Above && t > r.Trigger { // a sell: higher is better
				r.Price, r.Trigger = max(r.Price, roundPrice(mulDiv64(r.Price, t, r.Trigger))), t
			}
		}
		if (&bookOrder{trigger: r.Trigger, above: r.Above}).reached(now) {
			return PlaceResp{}, userErr("The price is %s, so it has already %s. Place an ordinary order instead, or pick a trigger it hasn't reached yet.",
				fmtPrice(now), map[bool]string{true: "risen to " + fmtPrice(r.Trigger), false: "fallen to " + fmtPrice(r.Trigger)}[r.Above])
		}
	}
	if x.modeOf(r.Chain) == "offline" {
		return PlaceResp{}, userErr("The exchange is offline and isn't accepting orders.")
	}
	if err := x.orderRoom(r.Account); err != nil {
		return PlaceResp{}, err
	}
	user, exch, err := x.vaultShares(r.Chain, r.VaultID, r.Account)
	if err != nil {
		return PlaceResp{}, err
	}
	var dollars int64 // what the dollar vault holds of yours, in cents
	if r.Pay != "" {
		usd, vault := payVault(r.Pay)
		r.Pay = payKey(usd, vault) // (one way to write it: what's set aside goes by it)
		has, _, err := x.vaultShares(usd, vault, r.Account)
		if !isUSD(usd) {
			err = userErr("only dollars can.")
		}
		if err != nil {
			return PlaceResp{}, userErr("Your dollar vault can't pay for that: %v", err)
		}
		dollars = has / usdCent
	}
	x.expireOrders(time.Now()) // nothing links with, or matches, an order whose time is up
	b := x.bookFor(r.Chain)
	_, ticker, _ := x.priceOf(r.Chain)
	// A linked order shares what's set aside with its partner: only the
	// bigger of the two counts (book.counted).
	var partner *bookOrder
	var pSats, pCost int64
	if r.Link != 0 {
		for _, p := range b.orders {
			if p.id == r.Link && !p.house && p.account == r.Account {
				partner = p
			}
		}
		switch {
		case partner == nil:
			return PlaceResp{}, userErr("There's no order #%d of yours on this coin to link with.", r.Link)
		case !partner.live():
			return PlaceResp{}, userErr("Order #%d is already %s, so there's nothing to link with.", r.Link, partner.status)
		case partner.side != r.Side:
			return PlaceResp{}, userErr("Only orders on the same side can be linked: order #%d is a %s.", r.Link, partner.side)
		case partner.pay != r.Pay:
			return PlaceResp{}, userErr("Linked orders have to be paid the same way: both with cash, or both from your dollar vault.")
		case b.partner(partner) != nil:
			return PlaceResp{}, userErr("Order #%d is already linked with order #%d.", r.Link, partner.link)
		}
		pSats, pCost = partner.left, partner.needs()
	}
	if r.Side == "sell" {
		if free := user - b.reserved(r.VaultID, "sell") + pSats; r.Sats > free {
			return PlaceResp{}, userErr("Your vault has %s free to sell (the rest is in other orders).", fmtCoin(free, ticker))
		}
	} else {
		if free := exch - b.reserved(r.VaultID, "buy") + pSats; r.Sats > free {
			return PlaceResp{}, userErr("The exchange's side of your vault has %s free, so you can buy at most that. Ask the exchange to lock more buying capacity.", fmtCoin(free, ticker))
		}
		cost := withFee(true, tradeCost(true, r.Sats, r.Price), r.Fee)
		if free := dollars - x.dollarsHeld(r.Pay) + pCost; r.Pay != "" {
			if cost > free {
				return PlaceResp{}, userErr("That order needs %s and your dollar vault has %s free.", fmtUSD(cost), fmtUSD(max(0, free)))
			}
		} else if free := x.cash[r.Account] - x.cashReserved(r.Account) - x.cashHeld(r.Account, "", false) + pCost; cost > free {
			return PlaceResp{}, userErr("That order needs %s and you have %s of cash free.", fmtUSD(cost), fmtUSD(free))
		}
	}
	b.seq++
	o := &bookOrder{id: x.nextOrderID(), account: r.Account, chain: r.Chain, vault: r.VaultID, side: r.Side,
		price: r.Price, sats: r.Sats, left: r.Sats, seq: b.seq, status: "open", trigger: r.Trigger, above: r.Above, until: r.Until, ref: r.Ref, now: r.FillNow, pay: r.Pay, fee: r.Fee}
	if r.Trail != 0 {
		o.trail, o.t0, o.p0 = r.Trail, r.Trigger, r.Price
	}
	if partner != nil {
		o.link, partner.link = partner.id, o.id
	}
	b.orders = append(b.orders, o)
	if o.trigger != 0 {
		o.status = "waiting"
		return PlaceResp{OrderID: o.id}, nil
	}
	matched := x.match(b, o)
	if r.FillNow && o.left > 0 {
		o.status = "cancelled"
		o.note = fmt.Sprintf("Fill now or cancel: %s matched straight away, so the other %s was cancelled.", fmtCoin(matched, ticker), fmtCoin(o.left, ticker))
		if matched == 0 {
			o.note = "Fill now or cancel: nothing matched straight away, so it was cancelled."
		}
	}
	x.fireTriggers(r.Chain) // a trade between friends may have moved the price
	return PlaceResp{OrderID: o.id, Matched: matched}, nil
}

// fireTriggers starts every stop order on chain whose trigger the coin's
// price has reached, oldest first, and matches it (x.mu held). Each match may
// move the price again, so it looks again after each one. Called after
// anything that can change a price: an order that matched, and requote,
// which follows every other price change (the exchange's or the real-world
// price; exchange_maker.go), so the new quotes are in the book first. Tick
// calls it too.
func (x *Exchange) fireTriggers(chain string) {
	if x.firing || x.modeOf(chain) == "offline" {
		return
	}
	x.firing = true
	defer func() { x.firing = false }()
	b := x.bookFor(chain)
	for {
		price, _, err := x.priceOf(chain)
		if err != nil || price < 1 {
			return
		}
		var next *bookOrder
		for _, o := range b.orders {
			o.follow(price) // trailing stops
			if o.status == "waiting" && o.reached(price) && (next == nil || o.seq < next.seq) {
				next = o
			}
		}
		if next == nil {
			return
		}
		next.status = "open"
		moved, kind := "fell", ""
		if next.above {
			moved = "rose"
		}
		if next.trail != 0 {
			kind = fmt.Sprintf("trailing %s, ", fmtTrail(next.trail))
		}
		next.note = fmt.Sprintf("Started at %s, when the price %s to %s (%strigger %s).",
			time.Now().UTC().Format("2006-01-02 15:04 UTC"), moved, fmtPrice(price), kind, fmtPrice(next.trigger))
		b.dropLinked(next, "started")
		x.match(b, next)
	}
}

func (x *Exchange) nextOrderID() int {
	x.orderSeq++
	return x.orderSeq
}

func (x *Exchange) modeOf(chain string) string {
	if isEVM(chain) {
		if xe := x.evm[chain]; xe != nil {
			return xe.mode
		}
		return "offline"
	}
	if xc, ok := x.chains[chain]; ok {
		return xc.mode
	}
	return "offline"
}

// match fills o against the other side of the book while prices cross.
// The trade price is the resting order's price. At the same price a
// friend's order goes before the exchange's own quote, then the oldest first.
// The exchange's quotes (house) never match each other, and only friends'
// sides become fills to sign: the exchange's side of a fill is the other
// side of the same state in the friend's vault.
func (x *Exchange) match(b *book, o *bookOrder) (matched int64) {
	now := time.Now().Unix()
	mark, _, _ := x.priceOf(o.chain)
	for o.left > 0 {
		var best *bookOrder
		for _, r := range b.orders {
			if r.status != "open" || r.side == o.side || r == o || (r.house && o.house) || (!r.house && !o.house && r.account == o.account) || r.expired(now) {
				continue
			}
			if (o.side == "buy" && r.price > o.price) || (o.side == "sell" && r.price < o.price) {
				continue
			}
			if best == nil || (o.side == "buy" && r.price < best.price) || (o.side == "sell" && r.price > best.price) ||
				(r.price == best.price && (best.house && !r.house || best.house == r.house && r.seq < best.seq)) {
				best = r
			}
		}
		if best == nil {
			break
		}
		q := min(o.left, best.left)
		price := best.price
		o.left -= q
		best.left -= q
		var pair []*fillLeg
		for _, oo := range []*bookOrder{o, best} {
			if oo.left == 0 {
				oo.status = "filled"
			}
			if !oo.house {
				cost, fee := oo.take(q, price)
				pair = append(pair, &fillLeg{order: oo, side: oo.side, price: price, sats: q, priced: true, costs: cost, fees: fee})
				b.dropLinked(oo, map[bool]string{true: "filled", false: "was partly filled"}[oo.left == 0])
			}
		}
		signFirst(pair, mark, time.Now()) // (exchange_book_pairs.go)
		b.legs = append(b.legs, pair...)
		b.trades = append(b.trades, BookTrade{price, q, time.Now().Format("15:04:05")})
		if len(b.trades) > 50 {
			b.trades = b.trades[len(b.trades)-50:]
		}
		if !o.house && !best.house && !x.feedLive(o.chain) {
			x.setPrice(o.chain, price) // a trade between friends sets the price (unless it follows the real market)
		}
		x.candleTrade(o.chain, q)
		matched += q
	}
	return
}

func (x *Exchange) setPrice(chain string, price int64) {
	if xe := x.evm[chain]; xe != nil {
		xe.price = price
	} else if xc, ok := x.chains[chain]; ok {
		xc.price = price
	} else {
		return
	}
	x.candlesFor(chain).sample(price, time.Now()) // the price history (chart_prices.go)
}

func (x *Exchange) cancel(r CancelReq) (empty, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	for chain, b := range x.books {
		for _, o := range b.orders {
			if o.id == r.OrderID && o.account == r.Account && !o.house {
				if r.Unknown && x.takeBack(chain, b, o) {
					return empty{}, nil
				}
				if !o.live() {
					return empty{}, userErr("That order is already %s.", o.status)
				}
				b.dropLinked(o, "was cancelled") // linked orders go together
				o.status = "cancelled"
				return empty{}, nil
			}
		}
	}
	return empty{}, userErr("Unknown order.")
}

// takeBack: a wallet that was opened from an older copy of its file doesn't
// know this order, so it won't sign its fills (wallet_catchup.go). Those that
// wait for it don't happen; left in line, they'd keep its later fills waiting.
// It says whether there were any.
func (x *Exchange) takeBack(chain string, b *book, o *bookOrder) bool {
	var busy *fillLeg // being signed right now
	if xe := x.evm[chain]; xe != nil {
		if v := xe.vaults[o.vault]; v != nil && v.pend != nil {
			busy = v.pend.leg
		}
	} else if v := x.vaults[o.vault]; v != nil && v.pend != nil {
		busy = v.pend.leg
	}
	var keep []*fillLeg
	var back int64
	for _, l := range b.legs {
		if l.order == o && !l.done && l != busy {
			l.gone = true
			o.undo(l)
			back += l.sats
			continue
		}
		keep = append(keep, l)
	}
	if back == 0 {
		return false
	}
	b.legs = keep
	live := o.live() || o.status == "filled"
	if o.live() {
		b.dropLinked(o, "was cancelled")
	}
	_, t, _ := x.priceOf(chain)
	why := "Cancelled because your wallet was opened from a copy that didn't have this order yet."
	if !live {
		why = strings.TrimSpace(o.note)
	}
	o.status = "cancelled"
	o.note = strings.TrimSpace(fmt.Sprintf("%s %s of it had matched, but your wallet hadn't signed that, so it didn't happen.", why, fmtCoin(back, t)))
	x.undoWaiting(chain, b, time.Now()) // (exchange_book_pairs.go)
	return true
}

func (x *Exchange) bookView(r BookReq) (BookResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.expireOrders(time.Now())
	b := x.bookFor(r.Chain)
	price, ticker, err := x.priceOf(r.Chain)
	if err != nil {
		return BookResp{}, err
	}
	out := BookResp{Price: price, Trades: append([]BookTrade(nil), b.trades...), Maker: x.makerNote(r.Chain), Triggers: true, Trailing: true, Expiry: true, Dollars: x.hasUSD()}
	levels := map[string]map[int64]*BookLevel{"buy": {}, "sell": {}}
	for _, o := range b.orders {
		if o.status == "open" && o.left > 0 {
			l := levels[o.side][o.price]
			if l == nil {
				l = &BookLevel{Price: o.price}
				levels[o.side][o.price] = l
			}
			l.Sats += o.left
			if o.house {
				l.House += o.left
			}
		}
		if !o.house && o.account == r.Account && r.Account != "" {
			note := o.note
			if s := b.waitNote(o, ticker); s != "" {
				note = strings.TrimSpace(note + " " + s)
			}
			out.Mine = append(out.Mine, BookOrderView{o.id, o.side, o.status, o.price, o.sats, o.left, note, o.trigger, o.above, o.trail, o.link, o.until, o.ref, o.payWith()})
		}
	}
	if len(out.Mine) > 0 || isUSD(r.Chain) && r.Account != "" {
		h := x.ordersHold(r.Chain, r.Account)
		out.Hold = &h
	}
	for _, l := range levels["buy"] {
		out.Bids = append(out.Bids, *l)
	}
	for _, l := range levels["sell"] {
		out.Asks = append(out.Asks, *l)
	}
	sort.Slice(out.Bids, func(i, j int) bool { return out.Bids[i].Price > out.Bids[j].Price })
	sort.Slice(out.Asks, func(i, j int) bool { return out.Asks[i].Price < out.Asks[j].Price })
	return out, nil
}

// nextFill hands a wallet its oldest unsigned fill on a chain, as a state
// offer for its vault. The wallet signs it through the usual commit.
func (x *Exchange) nextFill(r FillReq) (FillOffer, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.asksToShow(r.Account, r.Chain) {
		return FillOffer{PutBack: true}, nil
	}
	b := x.bookFor(r.Chain)
	for _, l := range b.legs {
		if l.done || l.waits() || l.order.account != r.Account {
			continue
		}
		_, ticker, _ := x.priceOf(r.Chain)
		cost := l.cash()
		verb := map[string]string{"buy": "Bought", "sell": "Sold"}[l.side]
		label := fmt.Sprintf("%s %s at %s (order book)", verb, fmtCoin(l.sats, ticker), fmtPrice(l.price))
		out := FillOffer{OrderID: l.order.id, Side: l.side, Price: l.price, Sats: l.sats}
		if l.priced {
			out.Priced, out.Cost, out.Fee = true, l.costs, l.fees
		}
		if l.owes() {
			if r.Proto < centProto {
				return FillOffer{}, userErr(oldWallet)
			}
			if err := x.payFill(l, r.UHash, cost, label, &out); err != nil {
				return FillOffer{}, err
			}
			return out, nil
		}
		if l.side == "buy" {
			if r.Proto < safeProto && isEVM(r.Chain) {
				return FillOffer{}, userErr(oldWallet) // it expects the exchange to sign before it does
			}
			// Before anything is signed: once it is, the trade must go through.
			if err := x.canPay(r.Account, vaultKey(r.Chain, l.order.vault), cost, true); err != nil {
				return FillOffer{}, err
			}
		}
		off, set, err := x.swapLeg(SwapLeg{Chain: r.Chain, VaultID: l.order.vault, UHash: r.UHash}, r.Account, l.side, l.sats, cost, l.fee(), label,
			"fill-"+l.side, l, "", "")
		if err != nil {
			return FillOffer{}, err
		}
		set(true)
		if err := x.saveNow(); err != nil {
			set(false)
			return FillOffer{}, err
		}
		out.Leg = &off
		return out, nil
	}
	return FillOffer{}, nil
}

// payFill offers a fill that's paid from the dollar vault: the dollars first,
// then the coins, like a swap whose selling side goes first (x.mu held).
func (x *Exchange) payFill(l *fillLeg, uHash []byte, cost int64, label string, out *FillOffer) error {
	o := l.order
	usd, vault := payVault(o.pay)
	sale := newSale()
	_, t, _ := x.priceOf(o.chain)
	pay, setPay, err := x.swapLeg(SwapLeg{Chain: usd, VaultID: vault}, o.account, "sell", cost*usdCent, cost, 0,
		fmt.Sprintf("Paid %s for %s (order book)", fmtCoin(cost*usdCent, "USD"), fmtCoin(l.sats, t)), "fill-pay", nil, sale, "")
	if err != nil {
		return userErr("Your dollar vault can't pay for order #%d yet: %v", o.id, err)
	}
	leg, setLeg, err := x.swapLeg(SwapLeg{Chain: o.chain, VaultID: o.vault, UHash: uHash}, o.account, "buy", l.sats, cost, l.fee(), label, "fill-buy", l, "", sale)
	if err != nil {
		return err
	}
	setPay(true)
	setLeg(true)
	if err := x.saveNow(); err != nil {
		setPay(false)
		setLeg(false)
		return err
	}
	out.Pay, out.Leg = &pay, &leg
	return nil
}

// ------------------------------------------------------------------ wallet side

type wOrder struct {
	ID                int
	Chain, Side       string
	Price, Sats, Left int64
	Trigger           int64  `json:",omitempty"` // a stop order (see the top of this file)
	Above             bool   `json:",omitempty"`
	Trail             int64  `json:",omitempty"` // a trailing stop: hundredths of a percent
	Link              int    `json:",omitempty"` // the order it's linked with: once one fills, the other is off
	Until             int64  `json:",omitempty"` // good until this time (Unix seconds)
	Seen              string `json:",omitempty"` // its status at the exchange when last looked (wallet_notices.go)
	Met               int64  `json:",omitempty"` // what matched straight away when it was placed
	With              string `json:",omitempty"` // "usd": paid from the dollar vault, or its money goes there
	Fee               int64  `json:",omitempty"` // the rate it was placed with (exchange_fee.go)
	Over              int64  `json:",omitempty"` // what its fills took beyond the exact sum, in parts of a cent (agrees)
	Ended             int64  `json:",omitempty"` // when the wallet heard that it had been cancelled or was over (Unix seconds)
	Rest              int64  `json:",omitempty"` // what hadn't matched by then: that never fills any more
}

// endedSign is how long the wallet still signs fills of an order that's over.
// One can have matched just before, and the other side signs first sometimes
// (fillWaitMost). Any later, and the exchange could pick a fill that suits it.
const endedSign = time.Hour

// over: the order was cancelled, or its time is up, with rest of it not matched.
func (o *wOrder) over(rest int64, now time.Time) {
	if o.Ended == 0 {
		o.Ended = now.Unix()
	}
	o.Rest = max(o.Rest, rest)
}

// mayFill: the wallet still signs a fill of this many sats.
func (o *wOrder) mayFill(sats int64, now time.Time) bool {
	return sats > 0 && sats <= o.Left-o.Rest && (o.Ended == 0 || now.Unix()-o.Ended <= int64(endedSign/time.Second))
}

func (w *Wallet) vaultID(chain string) (string, error) {
	if isEVM(chain) {
		_, v, err := w.ethVault(chain)
		if err != nil {
			return "", err
		}
		return v.key(), nil
	}
	_, v, err := w.openVault(chain)
	if err != nil {
		return "", err
	}
	return v.id, nil
}

// PlaceOrder puts a limit order in the book. Anything that matches straight
// away is signed at once; the rest is signed as it fills (see Tick).
func (w *Wallet) PlaceOrder(chain, side string, price, sats int64) (int, error) {
	return w.PlaceStop(chain, side, price, sats, 0, false)
}

// PlaceStop places a stop order: a limit order at price that waits until the
// coin's price rises to trigger (above) or falls to it. A trigger of 0 makes
// it an ordinary limit order.
func (w *Wallet) PlaceStop(chain, side string, price, sats, trigger int64, above bool) (int, error) {
	return w.Place(chain, OrderSpec{Side: side, Price: price, Sats: sats, Trigger: trigger, Above: above})
}

// OrderSpec is an order as the user asks for it (see the top of this file).
type OrderSpec struct {
	Side                 string
	Price, Sats, Trigger int64
	Above                bool
	Trail                int64  // a trailing stop: hundredths of a percent; Trigger and Price are where it starts
	Link                 int    // link with this order: once one starts or fills, the other is cancelled
	Until                int64  // good until this time (Unix seconds); 0 = until cancelled
	FillNow              bool   // match what it can now, cancel the rest
	With                 string // "usd": a buy is paid from the dollar vault; a sale's money moves there
	Fee                  int64  `json:",omitempty"` // the exchange's rate: Place looks it up
}

// Place places any kind of order. Price is the worst price the wallet will
// sign a fill at, whatever the exchange does with a trailing stop's limit.
func (w *Wallet) Place(chain string, s OrderSpec) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	id, err := w.vaultID(chain)
	if err != nil {
		return 0, err
	}
	pay := ""
	if s.With != "" {
		if !isUSD(s.With) || w.evm[s.With] == nil {
			return 0, userErr("There are no dollar vaults here.")
		}
		o := w.buyLookVault(s.With)
		if why, _ := o.payFrom("USD"); why != "" {
			return 0, userErr("%s", why)
		}
		if s.Side == "buy" {
			pay = payKey(s.With, w.evm[s.With].vault.key())
		}
	}
	if pay != "" || s.Trigger != 0 || s.Trail != 0 || s.Link != 0 || s.Until != 0 || s.FillNow {
		// An older exchange would ignore what it doesn't know and place the
		// order straight away, or unlinked.
		var b BookResp
		if err := w.call("/v1/book", BookReq{chain, w.Account}, &b); err != nil {
			return 0, err
		}
		if pay != "" && !b.Dollars {
			return 0, userErr("This exchange is older and doesn't take orders paid from a dollar vault. Nothing was placed.")
		}
		if !b.Triggers {
			return 0, userErr("This exchange is older and doesn't take stop orders. Nothing was placed.")
		}
		if (s.Trail != 0 || s.Link != 0) && !b.Trailing {
			return 0, userErr("This exchange is older and doesn't take trailing stops or linked orders. Nothing was placed.")
		}
		if (s.Until != 0 || s.FillNow) && !b.Expiry {
			return 0, userErr("This exchange is older and doesn't take orders that expire. Nothing was placed.")
		}
	}
	if s.Fee, err = w.feeNow(chain, true, anyFee); err != nil {
		return 0, err
	}
	var r PlaceResp
	req := PlaceReq{Account: w.Account, Chain: chain, VaultID: id, Side: s.Side, Price: s.Price, Sats: s.Sats, PriceUnit: perDollar, Proto: centProto,
		Trigger: s.Trigger, Above: s.Above, Trail: s.Trail, Link: s.Link, Until: s.Until, FillNow: s.FillNow, Ref: newToken()[:24], Pay: pay, Fee: s.Fee}
	// Written down first, under a name of our own: without an answer the
	// wallet looks for it in the book later (checkAsked, vault_finish.go).
	w.asked = append(w.asked, wAsked{req.Ref, chain, s, time.Now().Unix()})
	if err := w.saveNow(); err != nil {
		w.forgetAsked(req.Ref)
		return 0, err
	}
	err = askTwice(func() error { return w.call("/v1/book/place", req, &r) })
	if lost(err) {
		return 0, unfinishedErr{fmt.Sprintf("The exchange's answer didn't arrive, so it isn't clear yet whether your order was placed. Your wallet looks for it and tells you within about a minute. (%v)", err), err}
	}
	w.forgetAsked(req.Ref)
	if err != nil {
		return 0, err
	}
	seen := "open"
	switch {
	case s.Trigger != 0:
		seen = "waiting"
	case s.FillNow && r.Matched < s.Sats:
		seen = "cancelled" // the rest was cancelled straight away: the page says so, no message needed
	}
	o := w.addOrder(r.OrderID, chain, s, seen)
	if o.Met = r.Matched; s.FillNow {
		o.over(s.Sats-r.Matched, time.Now())
	}
	w.placing = true
	defer func() { w.placing = false }()
	return r.OrderID, w.signFills(chain)
}

func (w *Wallet) CancelOrder(id int) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.call("/v1/book/cancel", CancelReq{Account: w.Account, OrderID: id}, nil); err != nil {
		return err
	}
	o := w.orders[id]
	if o == nil {
		return nil
	}
	ended := []*wOrder{o}
	if l := w.orders[o.Link]; l != nil && o.Link != 0 {
		ended = append(ended, l)
	}
	// Part of it can have matched before, and still has to be signed. The rest
	// never fills now, whatever the exchange says later (mayFill).
	var b BookResp
	w.call("/v1/book", BookReq{o.Chain, w.Account}, &b)
	for _, o := range ended {
		o.Seen = "cancelled" // no message about it (wallet_notices.go)
		rest := int64(0)
		for _, m := range b.Mine {
			if m.ID == o.ID {
				rest = m.Left
			}
		}
		o.over(rest, time.Now())
	}
	w.save()
	return nil
}

// Replace changes an open or waiting order's price and amount (and a stop
// order's trigger). The exchange has no "change": the wallet cancels the
// order and places the new one, which gets a new number. If the new one is
// refused, what was left of the old one is placed again as it was (back is
// its new number), so a refusal doesn't lose the order. Linked orders and
// trailing stops aren't changed this way (cancelling one would cancel its
// partner; a trailing stop's trigger has moved since).
func (w *Wallet) Replace(chain string, id int, price, sats, trigger int64) (newID, back int, err error) {
	b, err := w.Book(chain)
	if err != nil {
		return 0, 0, err
	}
	var m *BookOrderView
	for i := range b.Mine {
		if b.Mine[i].ID == id {
			m = &b.Mine[i]
		}
	}
	w.mu.Lock()
	o := w.orders[id]
	var until int64
	with := ""
	if o != nil {
		until, with = o.Until, o.With
	}
	w.mu.Unlock()
	switch {
	case m == nil || o == nil:
		return 0, 0, userErr("There's no order #%d of yours on this coin.", id)
	case m.Status != "open" && m.Status != "waiting":
		return 0, 0, userErr("Order #%d is already %s.", id, m.Status)
	case m.Link != 0:
		return 0, 0, userErr("Order #%d is linked with order #%d, so changing it would cancel both: cancel them and place new ones instead.", id, m.Link)
	case m.Trail != 0:
		return 0, 0, userErr("Order #%d is a trailing stop, whose trigger has moved with the price: cancel it and place a new one instead.", id)
	case until != 0 && until-time.Now().Unix() < untilLeast:
		return 0, 0, userErr("Order #%d is good for less than a minute more: let it expire and place a new one.", id)
	case sats < 1000:
		return 0, 0, userErr("Enter an amount of at least 0.00001.")
	}
	if err := priceOK(price); err != nil {
		return 0, 0, err
	}
	if m.Trigger == 0 {
		trigger = 0 // an ordinary order stays one
	} else if err := priceOK(trigger); err != nil {
		return 0, 0, userErr("The trigger price: %v", err)
	}
	if err := w.CancelOrder(id); err != nil {
		return 0, 0, err
	}
	newID, err = w.Place(chain, OrderSpec{Side: m.Side, Price: price, Sats: sats, Trigger: trigger, Above: m.Above, Until: until, With: with})
	if newID != 0 || err == nil || isUnfinished(err) { // (unfinished: it may well be in the book, so nothing is put back)
		return newID, 0, err
	}
	back, err2 := w.Place(chain, OrderSpec{Side: m.Side, Price: m.Price, Sats: m.Left, Trigger: m.Trigger, Above: m.Above, Until: until, With: with})
	if back == 0 && err2 != nil {
		return 0, 0, userErr("The change was refused (%v), and putting back order #%d as it was didn't work either (%v): you have no order in its place now.",
			strings.TrimPrefix(err.Error(), "The exchange said: "), id, strings.TrimPrefix(err2.Error(), "The exchange said: "))
	}
	return 0, back, err
}

func (w *Wallet) Book(chain string) (BookResp, error) {
	var r BookResp
	err := w.call("/v1/book", BookReq{chain, w.Account}, &r)
	return r, err
}

// signFills finishes what's unfinished on a chain, then signs every fill
// waiting there, after checking each one against the order it belongs to.
// (w.mu held.)
func (w *Wallet) signFills(chain string) error {
	if err := w.finishFirst(chain); err != nil {
		return err
	}
	var payable []string // the dollar vaults that orders here are paid from
	for _, n := range usdNets {
		if w.paysHere(chain, n.ID) && w.swapFinish() == nil && w.finishFirst(n.ID) == nil {
			payable = append(payable, n.ID)
		}
	}
	for i := 0; i < 50; i++ {
		var uh []byte
		var before int64
		var offered *bool
		if isEVM(chain) {
			we, v, err := w.ethVault(chain)
			if err != nil || len(v.states) == 0 || v.exchFault != "" {
				return nil
			}
			if v.offered { // a trade that was never finished: its cash is free again
				if err := w.dropEVM(we, v); err != nil {
					return err
				}
			}
			if isUSD(chain) {
				return nil // no order book, so no fills
			}
			before, offered = v.latest().UserSats, &v.offered
		} else {
			_, v, err := w.openVault(chain)
			if err != nil || v.exchFault != "" {
				return nil
			}
			if uh, err = w.nextHash(chain, v); err != nil {
				return err
			}
			before, offered = v.latest().UserSats, &v.offered
		}
		purses := map[string]*wEthVault{} // the dollar vaults the next one may be paid from
		for _, usd := range payable {
			if we, v, err := w.ethVault(usd); err == nil && len(v.states) > 0 && v.exchFault == "" && v.wait == nil {
				if v.offered {
					if err := w.dropEVM(we, v); err != nil {
						return err
					}
				}
				purses[usd], v.offered = v, true
			}
		}
		var f FillOffer
		if err := w.ask(offered, "/v1/fills/next", FillReq{Account: w.Account, Chain: chain, UHash: uh, Proto: centProto}, &f); err != nil {
			for _, v := range purses {
				v.offered = *offered
			}
			return err
		}
		with := "" // the dollars it's paid with
		if o := w.orders[f.OrderID]; f.Pay != nil && o != nil {
			with = o.With
		}
		for usd, v := range purses { // (one that isn't known: any of them)
			v.offered = f.Pay != nil && (with == usd || purses[with] == nil)
		}
		giveUp := func() {
			w.dropNow(chain)
			for usd := range purses {
				w.dropNow(usd)
			}
		}
		if f.PutBack {
			w.showNow.Store(true)
		}
		if f.Leg == nil {
			*offered = false
			return nil
		}
		if w.orders[f.OrderID] == nil && len(w.asked) > 0 {
			w.checkAsked(time.Now()) // it may be one the wallet didn't hear back about
		}
		o := w.orders[f.OrderID]
		if o != nil && o.Chain == chain && o.Ended != 0 && !o.mayFill(f.Sats, time.Now()) {
			giveUp()
			if !w.lateFill[o.ID] {
				if w.lateFill == nil {
					w.lateFill = map[int]bool{}
				}
				w.lateFill[o.ID] = true
				w.notify(chain, fmt.Sprintf("The exchange wanted to fill %s of order #%d, which was over already. Your wallet didn't sign that.", fmtCoin(f.Sats, w.tickerOf(chain)), o.ID))
			}
			if err := w.call("/v1/book/cancel", CancelReq{w.Account, o.ID, true}, nil); err != nil {
				return userErr("The exchange offered a fill for order #%d, which was over already. Not signing it.", o.ID)
			}
			continue
		}
		ok := o != nil && o.Chain == chain && o.Side == f.Side && o.mayFill(f.Sats, time.Now()) &&
			((f.Side == "sell" && f.Price >= o.Price) || (f.Side == "buy" && f.Price <= o.Price))
		if o == nil && len(w.asked) == 0 {
			// Placed after this copy of the wallet's file was made (wallet_catchup.go).
			giveUp()
			if err := w.call("/v1/book/cancel", CancelReq{w.Account, f.OrderID, true}, nil); err != nil {
				return userErr("The exchange offered a fill for order #%d, which this copy of your wallet doesn't know. Not signing it.", f.OrderID)
			}
			w.notify(chain, fmt.Sprintf("This copy of your wallet was from before you placed order #%d, so your wallet didn't sign its fill and cancelled it. Place it again if you still want it.", f.OrderID))
			continue
		}
		if ok && f.Pay != nil {
			with = o.With
			ok = purses[with] != nil && f.Side == "buy" && f.Pay.Eth != nil
		}
		var cost, fee, over int64
		if ok {
			cost, fee, over, ok = o.agrees(f)
		}
		if !ok {
			giveUp()
			return userErr("The exchange offered a fill that doesn't match any order of yours. Not signing it.")
		}
		want := before - f.Sats
		if f.Side == "buy" {
			want = before + f.Sats
		}
		if f.Pay != nil {
			pays := (cost + fee) * usdCent
			err := w.swapStart(&wSwap{From: with, To: chain, Sats: pays, Got: f.Sats, PriceFrom: perDollar, PriceTo: f.Price, Fee: fee,
				Sell: *f.Pay, Want: purses[with].latest().UserSats - pays, Buy: *f.Leg, WantBuy: want, SellFirst: true, Order: o.ID, Priced: true, Over: over})
			if err != nil {
				return err
			}
			continue
		}
		// (The order's rest, the history and the message follow once it's finished: tradeDone.)
		if err := w.swapAgree(chain, *f.Leg, want, tradeNote{Kind: "fill", Side: f.Side, Price: f.Price, Sats: f.Sats, Fee: fee, Order: o.ID, Priced: true, Cost: cost, Over: over}); err != nil {
			w.dropNow(chain) // (only an offer that wasn't signed)
			return err
		}
	}
	return nil
}

// dollarOrders: some order is paid from this dollar vault (w.mu held).
func (w *Wallet) dollarOrders(usd string) bool {
	for _, o := range w.orders {
		if w.paysHere(o.Chain, usd) {
			return true
		}
	}
	return false
}

// paysHere: an order on this coin is paid from this dollar vault (w.mu held).
func (w *Wallet) paysHere(chain, usd string) bool {
	if w.evm[usd] == nil {
		return false
	}
	for _, o := range w.orders {
		if o.Chain == chain && o.With == usd && o.Side == "buy" && o.Left > 0 {
			return true
		}
	}
	return false
}

// Orders lists this wallet's orders (for tests and the page).
func (w *Wallet) Orders() []wOrder {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []wOrder
	for _, o := range w.orders {
		out = append(out, *o)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// SetName gives the wallet a name for the page. The account id the exchange
// sees starts with it, so the admin page can tell users apart. Call it before
// the wallet talks to the exchange.
func (w *Wallet) SetName(name string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.Name = name
	if name != "" {
		w.Account = name + "-" + w.Account[:8]
	}
}

// ------------------------------------------------------------------ the page

// bookAction runs the order book actions from the page ("place", "cancel").
// handled is false for any other action.
func (w *Wallet) bookAction(chain, ticker string, r ActionReq) (ok string, err error, handled bool) {
	switch r.Action {
	case "place":
		id, err := w.Place(chain, OrderSpec{Side: r.Side, Price: r.Price, Sats: r.Sats, Trigger: r.Trigger, Above: r.Above, Trail: r.Trail, Link: r.Link,
			Until: r.Until, FillNow: r.FillNow, With: r.With})
		if err != nil && id == 0 {
			return "", err, true
		}
		if r.FillNow {
			msg := fmt.Sprintf("Order #%d: %s %s at %s or better, now or not at all", id, r.Side, fmtCoin(r.Sats, ticker), fmtPrice(r.Price))
			if err != nil {
				return "", userErr("%s, but a fill wasn't signed: %v", msg, err), true
			}
			switch m, waits := w.orderMatched(id); {
			case waits > 0 && m+waits < r.Sats:
				return fmt.Sprintf("%s. %s matched, and the other %s was cancelled. %s", msg, fmtCoin(m+waits, ticker), fmtCoin(r.Sats-m-waits, ticker), waitsFirst), nil, true
			case waits > 0:
				return fmt.Sprintf("%s. All of it matched. %s", msg, waitsFirst), nil, true
			case m == 0:
				return msg + ". Nothing matched, so it was cancelled", nil, true
			case m < r.Sats:
				return fmt.Sprintf("%s. %s matched and is signed; the other %s was cancelled", msg, fmtCoin(m, ticker), fmtCoin(r.Sats-m, ticker)), nil, true
			}
			return msg + ". All of it matched and is signed", nil, true
		}
		if r.Until != 0 && err == nil {
			defer func() { // tell when it expires, whatever kind of order it is
				if ok != "" {
					ok += fmt.Sprintf(". It's good until %s, then what's left is cancelled", time.Unix(r.Until, 0).UTC().Format("2006-01-02 15:04 UTC"))
				}
			}()
		}
		linked := ""
		if r.Link != 0 {
			linked = fmt.Sprintf(" It's linked with order #%d: once one of them starts or fills, the other is cancelled.", r.Link)
		}
		if r.Trail != 0 && err == nil {
			way := map[bool]string{false: "rises", true: "falls"}[r.Above]
			return fmt.Sprintf("Trailing stop #%d placed: %s %s once the price %s %s from its best since now. The trigger starts at about %s and follows the price as it %s, never back.%s Keep this wallet running (or open it again later) so it can sign the fills",
				id, r.Side, fmtCoin(r.Sats, ticker), map[bool]string{false: "falls", true: "rises"}[r.Above], fmtTrail(r.Trail), fmtPrice(r.Trigger), way, linked), nil, true
		}
		if r.Trigger != 0 && err == nil {
			return fmt.Sprintf("Stop order #%d placed: %s %s at %s once the price %s. Until then it waits outside the book, with what it needs set aside.%s Keep this wallet running (or open it again later) so it can sign the fills",
				id, r.Side, fmtCoin(r.Sats, ticker), fmtPrice(r.Price), triggerText(r.Trigger, r.Above), linked), nil, true
		}
		msg := fmt.Sprintf("Order #%d placed: %s %s at %s", id, r.Side, fmtCoin(r.Sats, ticker), fmtPrice(r.Price))
		if linked != "" && err == nil {
			return msg + "." + linked[:len(linked)-1] + ". " + w.matchedText(id, ticker), nil, true
		}
		if err != nil {
			// The order is in the book, but a fill couldn't be signed.
			return "", userErr("%s, but a fill wasn't signed: %v", msg, err), true
		}
		if _, waits := w.orderMatched(id); waits > 0 {
			return msg + ". " + w.matchedText(id, ticker), nil, true
		}
		return msg + ". Anything that matched is signed; the rest waits in the book", nil, true
	case "edit":
		nid, back, err := w.Replace(chain, r.ID, r.Price, r.Sats, r.Trigger)
		what := fmt.Sprintf("%s %s at %s", r.Side, fmtCoin(r.Sats, ticker), fmtPrice(r.Price))
		if r.Trigger != 0 {
			what += ", trigger " + fmtPrice(r.Trigger)
		}
		switch {
		case nid != 0 && err != nil:
			return "", userErr("Order #%d is now order #%d (%s), but a fill wasn't signed: %v", r.ID, nid, what, err), true
		case nid != 0:
			return fmt.Sprintf("Order #%d changed: it's now order #%d, %s. %s", r.ID, nid, what, w.matchedText(nid, ticker)), nil, true
		case back != 0:
			return "", userErr("The change was refused (%s), so what was left of order #%d is back as it was, as order #%d.",
				strings.TrimPrefix(err.Error(), "The exchange said: "), r.ID, back), true
		}
		return "", err, true
	case "cancel":
		if err := w.CancelOrder(r.ID); err != nil {
			return "", err, true
		}
		if l := w.linkOf(r.ID); l != 0 {
			return fmt.Sprintf("Cancelled what was left of order #%d, and order #%d linked with it", r.ID, l), nil, true
		}
		return fmt.Sprintf("Cancelled what was left of order #%d", r.ID), nil, true
	}
	return "", nil, false
}

// bookSnapshot is the order book for the page, with this wallet's orders.
// (Not with w.mu held: it calls the exchange.)
func (w *Wallet) bookSnapshot(chain string) *BookResp {
	var b BookResp
	if isUSD(chain) {
		return nil
	}
	if err := w.look("/v1/book", BookReq{chain, w.Account}, &b); err != nil {
		return nil
	}
	b.Mine = append([]BookOrderView(nil), b.Mine...) // (look keeps the answer)
	w.mu.Lock()
	w.markDollars(b.Mine)
	w.mu.Unlock()
	return &b
}

// ------------------------------------------------------------------ admin page

type XOrderView struct {
	ID                int
	Account, Side     string
	Status            string
	Price, Sats, Left int64
	House             bool  `json:",omitempty"` // the exchange's own quote
	Trigger           int64 `json:",omitempty"` // a waiting stop order's trigger price
	Above             bool  `json:",omitempty"`
	Trail             int64 `json:",omitempty"` // a trailing stop's distance, hundredths of a percent
	Link              int   `json:",omitempty"` // the order it's linked with
	Until             int64 `json:",omitempty"` // good until this time (Unix seconds)
}
type XBookView struct {
	Chain    string
	Orders   []XOrderView // open orders, best price first, then waiting stop orders
	Trades   []BookTrade
	Unsigned int // fills waiting for a wallet's signature
}

// bookAdminView adds every order book to the admin page's data (x.mu held).
func (x *Exchange) bookAdminView(out *XStateResp) {
	for chain, b := range x.books {
		bv := XBookView{Chain: chain, Trades: append([]BookTrade(nil), b.trades...)}
		for _, o := range b.orders {
			if o.live() {
				bv.Orders = append(bv.Orders, XOrderView{o.id, o.account, o.side, o.status, o.price, o.sats, o.left, o.house, o.trigger, o.above, o.trail, o.link, o.until})
			}
		}
		for _, l := range b.legs {
			if !l.done {
				bv.Unsigned++
			}
		}
		sort.Slice(bv.Orders, func(i, j int) bool {
			a, c := bv.Orders[i], bv.Orders[j]
			if (a.Status == "waiting") != (c.Status == "waiting") {
				return c.Status == "waiting"
			}
			if a.Side != c.Side {
				return a.Side == "sell"
			}
			return a.Price > c.Price
		})
		out.Books = append(out.Books, bv)
	}
	sort.Slice(out.Books, func(i, j int) bool { return out.Books[i].Chain < out.Books[j].Chain })
}

// fmtTrail writes a trailing distance (hundredths of a percent): "5%", "2.5%".
func fmtTrail(t int64) string {
	s := fmt.Sprintf("%d.%02d", t/100, t%100)
	for s[len(s)-1] == '0' {
		s = s[:len(s)-1]
	}
	return strings.TrimSuffix(s, ".") + "%"
}

// orderMatched is how much of order id has been signed so far.
func (w *Wallet) orderMatched(id int) (signed, waits int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if o := w.orders[id]; o != nil {
		signed = o.Sats - o.Left
		return signed, max(0, o.Met-signed) // (exchange_book_pairs.go)
	}
	return 0, 0
}

const waitsFirst = "The other side's wallet signs first, because the price is away from the coin's price; yours follows by itself"

func (w *Wallet) matchedText(id int, ticker string) string {
	if _, waits := w.orderMatched(id); waits > 0 {
		return fmt.Sprintf("%s of it matched. %s", fmtCoin(waits, ticker), waitsFirst)
	}
	return "Anything that matched is signed"
}

// linkOf is the order linked with order id, as the wallet knows it.
func (w *Wallet) linkOf(id int) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	if o := w.orders[id]; o != nil {
		return o.Link
	}
	return 0
}
