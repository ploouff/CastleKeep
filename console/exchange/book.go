package exchange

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
// test price or the real-world price (exchange/chart_prices.go).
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
// fill is then a swap whose selling side goes first (exchange/swap.go): the
// wallet signs the dollars over, and the coins follow. If the dollar vault is
// settled or left, the order is cancelled. A sale whose money should end up in
// the dollar vault is an ordinary order; the wallet moves the money in
// afterwards (moveInTick, wallet/dollars.go).
//
// Test networks only. Not audited.

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
)

// ------------------------------------------------------------------ exchange side

type BookOrder struct {
	ID                    int
	Account, Chain, Vault string
	Side                  string
	Price, Sats, Left     int64
	Seq                   int
	Status                string    // open, waiting (a stop order), filled, cancelled
	House                 bool      // the exchange's own quote (exchange/maker.go): no account, vault or id, not saved
	Note                  string    // why the exchange cancelled it, if it did (exchange/chart_prices.go), or when a stop order started
	Trigger               int64     // a stop order's trigger price; 0 = none
	above                 bool      // the trigger is reached when the price rises to it (else when it falls to it)
	trail                 int64     // a trailing stop: hundredths of a percent; 0 = none
	t0, p0                int64     // a trailing stop's starting trigger and limit (its limit moves in proportion)
	link                  int       // the order it's linked with; 0 = none
	until                 int64     // good until this time (Unix seconds); 0 = until cancelled
	ref                   string    // the wallet's own name for it (PlaceReq.Ref)
	now                   bool      // "fill now or cancel": never waits in the book
	Pay                   string    // a buy paid from this dollar vault; "": with cash
	Fee                   int64     // the rate it was placed with (exchange/fee.go)
	rest, feeRest         int64     // parts of a cent carried over between its fills (take)
	over                  int64     // since when it's finished, as tidyBooks saw it (Unix seconds); 0 = it isn't
	rec                   *OrderRec // its record in the file (exchange/save.go)
}

// Finished orders stay in the lists for a while, so a wallet that comes back
// finds out what happened to its own.
var (
	OrdersKeep = 30 * 24 * time.Hour
	OrdersMost = 200 // finished ones kept per account and coin
	TidyEvery  = 10 * time.Minute
)

// TidyBooks forgets orders that finished long ago and fills that are done, so
// the lists the exchange goes through don't get longer forever (x.mu held).
func (x *Exchange) TidyBooks(now time.Time) {
	if now.Sub(x.Tidied) < TidyEvery {
		return
	}
	x.Tidied = now
	for chain, b := range x.Books {
		busy := map[*BookOrder]bool{}
		var legs []*FillLeg
		for _, l := range b.Legs {
			if !l.Done {
				legs, busy[l.Order] = append(legs, l), true
			}
		}
		if len(legs) != len(b.Legs) {
			b.Legs = legs
			// An offer's record says which fill it's for by its place in the list.
			x.vaultsOn(chain, func(v anyVault) {
				if d := trade(v); d != nil && d.leg != nil {
					busy[d.leg.Order], v.base().touched = true, true
				}
			})
		}
		kept := map[string]int{} // finished ones by account, newest first
		keep := make([]*BookOrder, 0, len(b.Orders))
		for i := len(b.Orders) - 1; i >= 0; i-- {
			o := b.Orders[i]
			if !o.House && !o.Live() && !busy[o] {
				if o.over == 0 {
					o.over = now.Unix()
				}
				if kept[o.Account]++; kept[o.Account] > OrdersMost || now.Unix()-o.over > int64(OrdersKeep/time.Second) {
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
		b.Orders = keep
	}
}

// expired is whether o's time is up at now.
func (o *BookOrder) expired(now int64) bool { return o.until != 0 && now >= o.until && o.Live() }

// ExpireOrders cancels what's left of every order whose time is up (x.mu
// held): from Tick, and before the book is matched or shown.
func (x *Exchange) ExpireOrders(now time.Time) {
	for _, b := range x.Books {
		for _, o := range b.Orders {
			if o.expired(now.Unix()) {
				o.Status = "cancelled"
				o.Note = fmt.Sprintf("Expired at %s (it was good until then).", time.Unix(o.until, 0).UTC().Format("2006-01-02 15:04 UTC"))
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

// TrailTrigger is where a trailing stop's trigger would be with the price at
// price: trail below it for a sell (above false), trail above it for a buy.
func TrailTrigger(price, trail int64, above bool) int64 {
	if above {
		return basics.RoundPrice(basics.MulDiv64(price, 10000+trail, 10000))
	}
	return basics.RoundPrice(basics.MulDiv64(price, 10000-trail, 10000))
}

// follow moves a waiting trailing stop's trigger after the price, only ever
// in the order's favour, and its limit with it in proportion.
func (o *BookOrder) follow(price int64) {
	if o.trail == 0 || o.Status != "waiting" || o.t0 < 1 {
		return
	}
	t := TrailTrigger(price, o.trail, o.above)
	if o.above && t < o.Trigger { // a buy: lower is better
		o.Trigger = t
		o.Price = min(o.p0, max(1, basics.RoundPrice(basics.MulDiv64(o.p0, t, o.t0))))
	} else if !o.above && t > o.Trigger { // a sell: higher is better
		o.Trigger = t
		o.Price = max(o.p0, basics.RoundPrice(basics.MulDiv64(o.p0, t, o.t0)))
	}
}

// partner is o's linked order, if it's still live.
func (b *book) partner(o *BookOrder) *BookOrder {
	if o.link == 0 {
		return nil
	}
	for _, p := range b.Orders {
		if p.ID == o.link && p.link == o.ID && p.Live() {
			return p
		}
	}
	return nil
}

// dropLinked cancels o's linked order, if it's still live (x.mu held).
func (b *book) dropLinked(o *BookOrder, why string) {
	if p := b.partner(o); p != nil {
		p.Status = "cancelled"
		p.Note = fmt.Sprintf("Cancelled because its linked order #%d %s.", o.ID, why)
	}
}

// counted says whether a live order's coins or cash count as set aside: of
// two linked orders only the one that needs more counts (the older one if
// they need the same), since only one of them can go ahead.
func (b *book) counted(o *BookOrder, need func(*BookOrder) int64) bool {
	p := b.partner(o)
	if p == nil {
		return true
	}
	a, c := need(o), need(p)
	return a > c || a == c && o.Seq < p.Seq
}

// endOrders cancels the orders of vaults that can't trade any more (x.mu
// held). Fills their wallets haven't signed don't happen any more either:
// left in line, they'd keep the account's later fills waiting.
// The same goes for a fill the vault doesn't have the coins for, which older
// versions let happen (freeToTrade).
func (x *Exchange) endOrders() {
	for chain, b := range x.Books {
		back, short := map[*BookOrder]int64{}, map[*BookOrder]bool{}
		var keep []*FillLeg
		for _, l := range b.Legs {
			if !l.Done {
				why, out := x.vaultOver(chain, l.Order.Vault)
				if why == "" && x.fillShort(chain, l) {
					why, short[l.Order] = "short", true
				}
				if why == "" && l.owes() {
					if why, _ = x.vaultOver(nodes.PayVault(l.Order.Pay)); why == "" && x.dollarsShort(l) {
						why, short[l.Order] = "short", true
					}
					if why != "" {
						out = nil
					}
				}
				if why != "" && out != l {
					l.gone = true
					l.Order.Undo(l)
					back[l.Order] += l.Sats
					continue
				}
			}
			keep = append(keep, l)
		}
		b.Legs = keep
		for _, o := range b.Orders {
			if o.House || !o.Live() && back[o] == 0 {
				continue
			}
			why, _ := x.vaultOver(chain, o.Vault)
			if why == "" && o.Pay != "" {
				if why, _ = x.vaultOver(nodes.PayVault(o.Pay)); why != "" {
					why = strings.Replace(why, "its vault", "the dollar vault that pays for it", 1)
				}
			}
			if why == "" && short[o] {
				why = "your vault doesn't have the coins for it any more"
				if o.Pay != "" {
					why = "your vaults don't have the coins or the dollars for it any more"
				}
			}
			if why == "" {
				continue
			}
			o.Status = "cancelled"
			o.Note = "Cancelled because " + why + "."
			if n := back[o]; n > 0 {
				_, t, _ := x.PriceOf(chain)
				o.Note += fmt.Sprintf(" %s of it had matched, but your wallet hadn't signed that yet, so it didn't happen.", basics.FmtCoin(n, t))
			}
		}
		x.UndoWaiting(chain, b, time.Now()) // (exchange/book_pairs.go)
	}
}

// vaultOver says why a vault can't trade any more ("" while it can), and
// which of its fills a wallet may still finish: during an exit on Bitcoin and
// Litecoin it may publish a state it was offered (watchOffers).
func (x *Exchange) vaultOver(chain, id string) (why string, out *FillLeg) {
	if x.coin(chain) == nil {
		return "", nil // not running this time
	}
	v := x.find(chain, id)
	if v == nil {
		return "its vault is closed", nil
	}
	utxo, _ := v.(*XVault)
	switch b := v.base(); {
	case b.Settling:
		why = "its vault was settled"
	case v.over():
		why = "its vault is closed"
	case b.Exiting:
		why = "an exit from its vault was requested"
	case b.PutBack || utxo != nil && utxo.settleOnly():
		why = putBackWhy
	}
	if d := trade(v); utxo != nil && d != nil && !v.over() {
		out = d.leg
	}
	return why, out
}

// fillShort: a vault with nothing under way holds too little for a fill.
func (x *Exchange) fillShort(chain string, l *FillLeg) bool {
	v := x.find(chain, l.Order.Vault)
	return v != nil && v.idle() && v.now().Index >= 0 && v.now().After(l.Side, l.Sats).Short()
}

// owes: the dollars for this fill are still in the dollar vault.
func (l *FillLeg) owes() bool { return l.Order.Pay != "" && !l.paid && !l.Done }

// dollarsShort: a dollar vault with nothing under way holds too little for a fill.
func (x *Exchange) dollarsShort(l *FillLeg) bool {
	usd, vault := nodes.PayVault(l.Order.Pay)
	v := x.find(usd, vault) // (nil: not running this time)
	return v != nil && v.idle() && v.now().Index >= 0 && l.Cash()*basics.USDCent > v.now().User
}

// DollarsHeld is what orders set aside in a dollar vault (its PayKey), in cents.
func (x *Exchange) DollarsHeld(vault string) (cents int64) {
	for _, b := range x.Books {
		for _, o := range b.Orders {
			if o.Pay == vault && o.Live() && b.counted(o, (*BookOrder).Needs) {
				cents += o.Needs()
			}
		}
		for _, l := range b.Legs {
			if l.owes() && l.Order.Pay == vault {
				cents += l.Cash()
			}
		}
	}
	return
}

// payWith is the dollars a buy is paid with, "" for cash.
func (o *BookOrder) payWith() string {
	if o.Pay == "" {
		return ""
	}
	usd, _ := nodes.PayVault(o.Pay)
	return usd
}

// hasUSD: the exchange has dollar vaults on some network (x.mu held).
func (x *Exchange) hasUSD() bool {
	for _, n := range basics.USDNets {
		if x.knownChain(n.ID) {
			return true
		}
	}
	return false
}

// Live: the order still needs its coins or cash (open, or a stop order waiting).
func (o *BookOrder) Live() bool { return o.Status == "open" || o.Status == "waiting" }

// reached says whether a stop order's trigger is reached at price.
func (o *BookOrder) reached(price int64) bool {
	if o.above {
		return price >= o.Trigger
	}
	return price <= o.Trigger
}

// FillLeg is one user's side of a match, waiting for that user's signature.
type FillLeg struct {
	Order       *BookOrder
	Side        string
	Price, Sats int64
	Done        bool
	first       *FillLeg  // the other side of the match, if that has to be signed before this (exchange/book_pairs.go)
	at          time.Time // with first: since when it waits
	gone        bool      // taken out of the line: it doesn't happen
	Priced      bool      // costs and fees are what it moves, in cents (BookOrder.take)
	Costs, Fees int64
	paid        bool // the dollars for it came out of the dollar vault, so its cash is here
}

type book struct {
	Orders []*BookOrder
	Legs   []*FillLeg
	trades []talk.BookTrade
	Seq    int
}

func (x *Exchange) BookFor(chain string) *book {
	if x.Books == nil {
		x.Books = map[string]*book{}
	}
	b, ok := x.Books[chain]
	if !ok {
		b = &book{}
		x.Books[chain] = b
	}
	return b
}

// vaultShares returns the user's and the exchange's side of a vault now. What a
// trade being signed takes, or the fee for buying capacity, isn't free.
func (x *Exchange) vaultShares(chain, vault, account string) (user, exch int64, err error) {
	v, err := x.vaultAt(chain, vault)
	if err != nil {
		return 0, 0, err
	}
	if v.base().Account != account {
		return 0, 0, basics.UserErr("That vault isn't yours.")
	}
	if v.base().Settling {
		return 0, 0, basics.UserErr("A settlement was signed for this vault, so it can't trade any more.")
	}
	if err := x.tradable(v); err != nil {
		return 0, 0, err
	}
	if v, ok := v.(*XVault); ok && v.settleOnly() {
		return 0, 0, basics.UserErr(putBackOnly)
	}
	now := v.now()
	if d, next := v.pending(); d != nil && d.leg == nil && d.Side != "fill-pay" {
		return min(now.User, next.User), min(now.Exch, next.Exch), nil
	}
	return now.User, now.Exch, nil
}

// Reserved: what open and waiting orders and unsigned fills already need
// from a vault (coins on a side) and from an account (cash for buys).
func (b *book) Reserved(vault, side string) (sats int64) {
	left := func(o *BookOrder) int64 { return o.Left }
	for _, o := range b.Orders {
		if o.Vault == vault && o.Side == side && o.Live() && b.counted(o, left) {
			sats += o.Left
		}
	}
	for _, l := range b.Legs {
		if !l.Done && l.Order.Vault == vault && l.Side == side {
			sats += l.Sats
		}
	}
	return
}

func (x *Exchange) ordersHold(chain, account string) (h talk.OrdersHold) {
	h.Cash = x.cashReserved(account) + x.CashHeld(account, "", false)
	if basics.IsUSD(chain) {
		x.vaultsOn(chain, func(v anyVault) {
			if v.base().Account == account {
				h.Sell += x.DollarsHeld(nodes.PayKey(chain, v.vid())) * basics.USDCent
			}
		})
		return
	}
	b, seen := x.BookFor(chain), map[string]bool{}
	for _, o := range b.Orders {
		if o.Account == account && !o.House && !seen[o.Vault] {
			seen[o.Vault] = true
			h.Sell += b.Reserved(o.Vault, "sell")
			h.Buy += b.Reserved(o.Vault, "buy")
		}
	}
	return
}

// freeToTrade: a trade made straight away ("Trade now", a swap, the fee for
// buying capacity) can't use coins the account's orders have set aside. A
// fill the vault no longer has the coins for could never be signed, and would
// keep every later one waiting.
func (x *Exchange) freeToTrade(chain, vault, side string, sats, has int64, ticker string) error {
	held := x.BookFor(chain).Reserved(vault, side)
	if basics.IsUSD(chain) {
		if held = 0; side == "sell" { // no order book, but orders for coins may be paid from it
			held = x.DollarsHeld(nodes.PayKey(chain, vault)) * basics.USDCent
		}
	}
	if held == 0 || sats <= has-held {
		return nil
	}
	free := max(0, has-held)
	if basics.IsUSD(chain) {
		return basics.UserErr("Your orders in the order book set %s of your dollar vault aside, so %s of it is free. Cancel an order to use more.", basics.FmtCoin(held, ticker), basics.FmtCoin(free, ticker))
	}
	if side == "sell" {
		return basics.UserErr("Your orders in the order book set %s aside, so you have %s free to sell. Cancel an order to sell more.", basics.FmtCoin(held, ticker), basics.FmtCoin(free, ticker))
	}
	return basics.UserErr("Your orders in the order book set %s of the exchange's side of your vault aside, so you can buy at most %s. Cancel one, or ask for more buying capacity.", basics.FmtCoin(held, ticker), basics.FmtCoin(free, ticker))
}

func (x *Exchange) cashReserved(account string) (cents int64) {
	for _, b := range x.Books {
		for _, o := range b.Orders {
			if o.Account == account && o.Side == "buy" && o.Pay == "" && o.Live() && b.counted(o, (*BookOrder).Needs) {
				cents += o.Needs()
			}
		}
		for _, l := range b.Legs {
			if !l.Done && l.Order.Account == account && l.Side == "buy" && !l.owes() {
				cents += l.Cash()
			}
		}
	}
	return
}

func (x *Exchange) Place(r talk.PlaceReq) (talk.PlaceResp, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	if !x.knownChain(r.Chain) || basics.IsUSD(r.Chain) {
		return talk.PlaceResp{}, basics.UserErr("There's no order book for that.")
	}
	if r.PriceUnit == basics.PerDollar && r.Proto < talk.CentProto {
		return talk.PlaceResp{}, basics.UserErr(talk.OldWallet)
	}
	if r.Ref != "" {
		if len(r.Ref) > 64 {
			return talk.PlaceResp{}, basics.UserErr("Bad order reference.")
		}
		for _, o := range x.BookFor(r.Chain).Orders {
			if o.ref == r.Ref && o.Account == r.Account && !o.House {
				return talk.PlaceResp{OrderID: o.ID, Matched: o.Sats - o.Left}, x.SaveNow() // already placed: the wallet didn't get the answer
			}
		}
	}
	if err := feeAgreed(r.Fee, x.feeOn(r.Chain, true)); err != nil {
		return talk.PlaceResp{}, err
	}
	if r.PriceUnit != basics.PerDollar {
		return talk.PlaceResp{}, basics.UserErr("This wallet is older than the exchange, which now has prices with up to six decimals. Update the wallet (git pull) and place the order again.")
	}
	if r.Sats < 1000 {
		return talk.PlaceResp{}, basics.UserErr("Enter an amount of at least 0.00001.")
	}
	if err := basics.PriceOK(r.Price); err != nil {
		return talk.PlaceResp{}, err
	}
	if r.Side != "buy" && r.Side != "sell" {
		return talk.PlaceResp{}, basics.UserErr("Unknown order side.")
	}
	if r.Pay != "" && r.Side != "buy" {
		return talk.PlaceResp{}, basics.UserErr("Only a buy can be paid from a dollar vault.")
	}
	if r.Trail != 0 {
		switch {
		case r.Trail < trailMin || r.Trail > trailMax:
			return talk.PlaceResp{}, basics.UserErr("A trailing stop follows the price at between 0.1%% and 50%%.")
		case r.Trigger == 0:
			return talk.PlaceResp{}, basics.UserErr("A trailing stop needs the trigger it starts at.")
		case r.Above != (r.Side == "buy"):
			return talk.PlaceResp{}, basics.UserErr("A trailing stop sells when the price falls, or buys when it rises.")
		case r.Side == "sell" && r.Price > r.Trigger, r.Side == "buy" && r.Price < r.Trigger:
			return talk.PlaceResp{}, basics.UserErr("A trailing stop's limit price must be at or beyond its trigger (at or below it for a sell, at or above it for a buy).")
		}
	}
	if r.FillNow && (r.Trigger != 0 || r.Trail != 0 || r.Link != 0 || r.Until != 0) {
		return talk.PlaceResp{}, basics.UserErr("A \"fill now or cancel\" order can't also be a stop order, linked, or good until a time: it never waits.")
	}
	if r.Until != 0 {
		switch left := r.Until - time.Now().Unix(); {
		case left < talk.UntilLeast:
			return talk.PlaceResp{}, basics.UserErr("Pick a time at least a minute from now for the order to be good until.")
		case left > talk.UntilMost:
			return talk.PlaceResp{}, basics.UserErr("An order can be good until at most a year from now.")
		}
	}
	if r.Trigger != 0 {
		if err := basics.PriceOK(r.Trigger); err != nil {
			return talk.PlaceResp{}, basics.UserErr("The trigger price: %v", err)
		}
		now, _, err := x.PriceOf(r.Chain)
		if err != nil {
			return talk.PlaceResp{}, err
		}
		if r.Trail != 0 {
			// It starts where the page asked, or nearer the price if the
			// price has moved the order's way since; never further.
			t := TrailTrigger(now, r.Trail, r.Above)
			if r.Above && t < r.Trigger { // a buy: lower is better
				r.Price, r.Trigger = min(r.Price, basics.RoundPrice(basics.MulDiv64(r.Price, t, r.Trigger))), t
			} else if !r.Above && t > r.Trigger { // a sell: higher is better
				r.Price, r.Trigger = max(r.Price, basics.RoundPrice(basics.MulDiv64(r.Price, t, r.Trigger))), t
			}
		}
		if (&BookOrder{Trigger: r.Trigger, above: r.Above}).reached(now) {
			return talk.PlaceResp{}, basics.UserErr("The price is %s, so it has already %s. Place an ordinary order instead, or pick a trigger it hasn't reached yet.",
				basics.FmtPrice(now), map[bool]string{true: "risen to " + basics.FmtPrice(r.Trigger), false: "fallen to " + basics.FmtPrice(r.Trigger)}[r.Above])
		}
	}
	if x.modeOf(r.Chain) == "offline" {
		return talk.PlaceResp{}, basics.UserErr("The exchange is offline and isn't accepting orders.")
	}
	if err := x.OrderRoom(r.Account); err != nil {
		return talk.PlaceResp{}, err
	}
	user, exch, err := x.vaultShares(r.Chain, r.VaultID, r.Account)
	if err != nil {
		return talk.PlaceResp{}, err
	}
	var dollars int64 // what the dollar vault holds of yours, in cents
	if r.Pay != "" {
		usd, vault := nodes.PayVault(r.Pay)
		r.Pay = nodes.PayKey(usd, vault) // (one way to write it: what's set aside goes by it)
		has, _, err := x.vaultShares(usd, vault, r.Account)
		if !basics.IsUSD(usd) {
			err = basics.UserErr("only dollars can.")
		}
		if err != nil {
			return talk.PlaceResp{}, basics.UserErr("Your dollar vault can't pay for that: %v", err)
		}
		dollars = has / basics.USDCent
	}
	x.ExpireOrders(time.Now()) // nothing links with, or matches, an order whose time is up
	b := x.BookFor(r.Chain)
	_, ticker, _ := x.PriceOf(r.Chain)
	// A linked order shares what's set aside with its partner: only the
	// bigger of the two counts (book.counted).
	var partner *BookOrder
	var pSats, pCost int64
	if r.Link != 0 {
		for _, p := range b.Orders {
			if p.ID == r.Link && !p.House && p.Account == r.Account {
				partner = p
			}
		}
		switch {
		case partner == nil:
			return talk.PlaceResp{}, basics.UserErr("There's no order #%d of yours on this coin to link with.", r.Link)
		case !partner.Live():
			return talk.PlaceResp{}, basics.UserErr("Order #%d is already %s, so there's nothing to link with.", r.Link, partner.Status)
		case partner.Side != r.Side:
			return talk.PlaceResp{}, basics.UserErr("Only orders on the same side can be linked: order #%d is a %s.", r.Link, partner.Side)
		case partner.Pay != r.Pay:
			return talk.PlaceResp{}, basics.UserErr("Linked orders have to be paid the same way: both with cash, or both from your dollar vault.")
		case b.partner(partner) != nil:
			return talk.PlaceResp{}, basics.UserErr("Order #%d is already linked with order #%d.", r.Link, partner.link)
		}
		pSats, pCost = partner.Left, partner.Needs()
	}
	if r.Side == "sell" {
		if free := user - b.Reserved(r.VaultID, "sell") + pSats; r.Sats > free {
			return talk.PlaceResp{}, basics.UserErr("Your vault has %s free to sell (the rest is in other orders).", basics.FmtCoin(free, ticker))
		}
	} else {
		if free := exch - b.Reserved(r.VaultID, "buy") + pSats; r.Sats > free {
			return talk.PlaceResp{}, basics.UserErr("The exchange's side of your vault has %s free, so you can buy at most that. Ask the exchange to lock more buying capacity.", basics.FmtCoin(free, ticker))
		}
		cost := rules.WithFee(true, basics.TradeCost(true, r.Sats, r.Price), r.Fee)
		if free := dollars - x.DollarsHeld(r.Pay) + pCost; r.Pay != "" {
			if cost > free {
				return talk.PlaceResp{}, basics.UserErr("That order needs %s and your dollar vault has %s free.", basics.FmtUSD(cost), basics.FmtUSD(max(0, free)))
			}
		} else if free := x.CashOf[r.Account] - x.cashReserved(r.Account) - x.CashHeld(r.Account, "", false) + pCost; cost > free {
			return talk.PlaceResp{}, basics.UserErr("That order needs %s and you have %s of cash free.", basics.FmtUSD(cost), basics.FmtUSD(free))
		}
	}
	b.Seq++
	o := &BookOrder{ID: x.NextOrderID(), Account: r.Account, Chain: r.Chain, Vault: r.VaultID, Side: r.Side,
		Price: r.Price, Sats: r.Sats, Left: r.Sats, Seq: b.Seq, Status: "open", Trigger: r.Trigger, above: r.Above, until: r.Until, ref: r.Ref, now: r.FillNow, Pay: r.Pay, Fee: r.Fee}
	if r.Trail != 0 {
		o.trail, o.t0, o.p0 = r.Trail, r.Trigger, r.Price
	}
	if partner != nil {
		o.link, partner.link = partner.ID, o.ID
	}
	b.Orders = append(b.Orders, o)
	if o.Trigger != 0 {
		o.Status = "waiting"
		return talk.PlaceResp{OrderID: o.ID}, nil
	}
	matched := x.Match(b, o)
	if r.FillNow && o.Left > 0 {
		o.Status = "cancelled"
		o.Note = fmt.Sprintf("Fill now or cancel: %s matched straight away, so the other %s was cancelled.", basics.FmtCoin(matched, ticker), basics.FmtCoin(o.Left, ticker))
		if matched == 0 {
			o.Note = "Fill now or cancel: nothing matched straight away, so it was cancelled."
		}
	}
	x.FireTriggers(r.Chain) // a trade between friends may have moved the price
	return talk.PlaceResp{OrderID: o.ID, Matched: matched}, nil
}

// FireTriggers starts every stop order on chain whose trigger the coin's
// price has reached, oldest first, and matches it (x.mu held). Each match may
// move the price again, so it looks again after each one. Called after
// anything that can change a price: an order that matched, and requote,
// which follows every other price change (the exchange's or the real-world
// price; exchange/maker.go), so the new quotes are in the book first. Tick
// calls it too.
func (x *Exchange) FireTriggers(chain string) {
	if x.firing || x.modeOf(chain) == "offline" {
		return
	}
	x.firing = true
	defer func() { x.firing = false }()
	b := x.BookFor(chain)
	for {
		price, _, err := x.PriceOf(chain)
		if err != nil || price < 1 {
			return
		}
		var next *BookOrder
		for _, o := range b.Orders {
			o.follow(price) // trailing stops
			if o.Status == "waiting" && o.reached(price) && (next == nil || o.Seq < next.Seq) {
				next = o
			}
		}
		if next == nil {
			return
		}
		next.Status = "open"
		moved, kind := "fell", ""
		if next.above {
			moved = "rose"
		}
		if next.trail != 0 {
			kind = fmt.Sprintf("trailing %s, ", basics.FmtTrail(next.trail))
		}
		next.Note = fmt.Sprintf("Started at %s, when the price %s to %s (%strigger %s).",
			time.Now().UTC().Format("2006-01-02 15:04 UTC"), moved, basics.FmtPrice(price), kind, basics.FmtPrice(next.Trigger))
		b.dropLinked(next, "started")
		x.Match(b, next)
	}
}

func (x *Exchange) NextOrderID() int {
	x.OrderSeq++
	return x.OrderSeq
}

// Match fills o against the other side of the book while prices cross.
// The trade price is the resting order's price. At the same price a
// friend's order goes before the exchange's own quote, then the oldest first.
// The exchange's quotes (house) never match each other, and only friends'
// sides become fills to sign: the exchange's side of a fill is the other
// side of the same state in the friend's vault.
func (x *Exchange) Match(b *book, o *BookOrder) (matched int64) {
	now := time.Now().Unix()
	mark, _, _ := x.PriceOf(o.Chain)
	for o.Left > 0 {
		var best *BookOrder
		for _, r := range b.Orders {
			if r.Status != "open" || r.Side == o.Side || r == o || (r.House && o.House) || (!r.House && !o.House && r.Account == o.Account) || r.expired(now) {
				continue
			}
			if (o.Side == "buy" && r.Price > o.Price) || (o.Side == "sell" && r.Price < o.Price) {
				continue
			}
			if best == nil || (o.Side == "buy" && r.Price < best.Price) || (o.Side == "sell" && r.Price > best.Price) ||
				(r.Price == best.Price && (best.House && !r.House || best.House == r.House && r.Seq < best.Seq)) {
				best = r
			}
		}
		if best == nil {
			break
		}
		q := min(o.Left, best.Left)
		price := best.Price
		o.Left -= q
		best.Left -= q
		var pair []*FillLeg
		for _, oo := range []*BookOrder{o, best} {
			if oo.Left == 0 {
				oo.Status = "filled"
			}
			if !oo.House {
				cost, fee := oo.Take(q, price)
				pair = append(pair, &FillLeg{Order: oo, Side: oo.Side, Price: price, Sats: q, Priced: true, Costs: cost, Fees: fee})
				b.dropLinked(oo, map[bool]string{true: "filled", false: "was partly filled"}[oo.Left == 0])
			}
		}
		signFirst(pair, mark, time.Now()) // (exchange/book_pairs.go)
		b.Legs = append(b.Legs, pair...)
		b.trades = append(b.trades, talk.BookTrade{Price: price, Sats: q, Time: time.Now().Format("15:04:05")})
		if len(b.trades) > 50 {
			b.trades = b.trades[len(b.trades)-50:]
		}
		if !o.House && !best.House && !x.FeedLive(o.Chain) {
			x.SetPrice(o.Chain, price) // a trade between friends sets the price (unless it follows the real market)
		}
		x.candleTrade(o.Chain, q)
		matched += q
	}
	return
}

func (x *Exchange) cancel(r talk.CancelReq) (talk.Empty, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	for chain, b := range x.Books {
		for _, o := range b.Orders {
			if o.ID == r.OrderID && o.Account == r.Account && !o.House {
				if r.Unknown && x.takeBack(chain, b, o) {
					return talk.Empty{}, nil
				}
				if !o.Live() {
					return talk.Empty{}, basics.UserErr("That order is already %s.", o.Status)
				}
				b.dropLinked(o, "was cancelled") // linked orders go together
				o.Status = "cancelled"
				return talk.Empty{}, nil
			}
		}
	}
	return talk.Empty{}, basics.UserErr("Unknown order.")
}

// takeBack: a wallet that was opened from an older copy of its file doesn't
// know this order, so it won't sign its fills (wallet/catchup.go). Those that
// wait for it don't happen; left in line, they'd keep its later fills waiting.
// It says whether there were any.
func (x *Exchange) takeBack(chain string, b *book, o *BookOrder) bool {
	var keep []*FillLeg
	var back int64
	for _, l := range b.Legs {
		if l.Order == o && !l.Done && !x.signing(chain, l) {
			l.gone = true
			o.Undo(l)
			back += l.Sats
			continue
		}
		keep = append(keep, l)
	}
	if back == 0 {
		return false
	}
	b.Legs = keep
	live := o.Live() || o.Status == "filled"
	if o.Live() {
		b.dropLinked(o, "was cancelled")
	}
	_, t, _ := x.PriceOf(chain)
	why := "Cancelled because your wallet was opened from a copy that didn't have this order yet."
	if !live {
		why = strings.TrimSpace(o.Note)
	}
	o.Status = "cancelled"
	o.Note = strings.TrimSpace(fmt.Sprintf("%s %s of it had matched, but your wallet hadn't signed that, so it didn't happen.", why, basics.FmtCoin(back, t)))
	x.UndoWaiting(chain, b, time.Now()) // (exchange/book_pairs.go)
	return true
}

func (x *Exchange) BookView(r talk.BookReq) (talk.BookResp, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	x.ExpireOrders(time.Now())
	b := x.BookFor(r.Chain)
	price, ticker, err := x.PriceOf(r.Chain)
	if err != nil {
		return talk.BookResp{}, err
	}
	out := talk.BookResp{Price: price, Trades: append([]talk.BookTrade(nil), b.trades...), Maker: x.makerNote(r.Chain), Triggers: true, Trailing: true, Expiry: true, Dollars: x.hasUSD()}
	levels := map[string]map[int64]*talk.BookLevel{"buy": {}, "sell": {}}
	for _, o := range b.Orders {
		if o.Status == "open" && o.Left > 0 {
			l := levels[o.Side][o.Price]
			if l == nil {
				l = &talk.BookLevel{Price: o.Price}
				levels[o.Side][o.Price] = l
			}
			l.Sats += o.Left
			if o.House {
				l.House += o.Left
			}
		}
		if !o.House && o.Account == r.Account && r.Account != "" {
			note := o.Note
			if s := b.waitNote(o, ticker); s != "" {
				note = strings.TrimSpace(note + " " + s)
			}
			out.Mine = append(out.Mine, talk.BookOrderView{ID: o.ID, Side: o.Side, Status: o.Status, Price: o.Price, Sats: o.Sats, Left: o.Left, Note: note, Trigger: o.Trigger, Above: o.above, Trail: o.trail, Link: o.link, Until: o.until, Ref: o.ref, With: o.payWith()})
		}
	}
	if len(out.Mine) > 0 || basics.IsUSD(r.Chain) && r.Account != "" {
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
func (x *Exchange) nextFill(r talk.FillReq) (talk.FillOffer, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	if x.asksToShow(r.Account, r.Chain) {
		return talk.FillOffer{PutBack: true}, nil
	}
	b := x.BookFor(r.Chain)
	for _, l := range b.Legs {
		if l.Done || l.Waits() || l.Order.Account != r.Account {
			continue
		}
		_, ticker, _ := x.PriceOf(r.Chain)
		cost := l.Cash()
		verb := map[string]string{"buy": "Bought", "sell": "Sold"}[l.Side]
		label := fmt.Sprintf("%s %s at %s (order book)", verb, basics.FmtCoin(l.Sats, ticker), basics.FmtPrice(l.Price))
		out := talk.FillOffer{OrderID: l.Order.ID, Side: l.Side, Price: l.Price, Sats: l.Sats}
		if l.Priced {
			out.Priced, out.Cost, out.Fee = true, l.Costs, l.Fees
		}
		if l.owes() {
			if r.Proto < talk.CentProto {
				return talk.FillOffer{}, basics.UserErr(talk.OldWallet)
			}
			if err := x.payFill(l, r.UHash, cost, label, &out); err != nil {
				return talk.FillOffer{}, err
			}
			return out, nil
		}
		if l.Side == "buy" {
			if r.Proto < talk.SafeProto && nodes.IsEVM(r.Chain) {
				return talk.FillOffer{}, basics.UserErr(talk.OldWallet) // it expects the exchange to sign before it does
			}
			// Before anything is signed: once it is, the trade must go through.
			if err := x.canPay(r.Account, talk.VaultKey(r.Chain, l.Order.Vault), cost, true); err != nil {
				return talk.FillOffer{}, err
			}
		}
		off, set, err := x.offer(talk.SwapLeg{Chain: r.Chain, VaultID: l.Order.Vault, UHash: r.UHash}, r.Account, l.Side, l.Sats, label,
			Deal{Side: "fill-" + l.Side, cost: cost, fee: l.fee(), leg: l})
		if err != nil {
			return talk.FillOffer{}, err
		}
		set(true)
		if err := x.SaveNow(); err != nil {
			set(false)
			return talk.FillOffer{}, err
		}
		out.Leg = &off
		return out, nil
	}
	return talk.FillOffer{}, nil
}

// payFill offers a fill that's paid from the dollar vault: the dollars first,
// then the coins, like a swap whose selling side goes first (x.mu held).
func (x *Exchange) payFill(l *FillLeg, uHash []byte, cost int64, label string, out *talk.FillOffer) error {
	o := l.Order
	usd, vault := nodes.PayVault(o.Pay)
	sale := talk.NewSale()
	_, t, _ := x.PriceOf(o.Chain)
	pay, setPay, err := x.offer(talk.SwapLeg{Chain: usd, VaultID: vault}, o.Account, "sell", cost*basics.USDCent,
		fmt.Sprintf("Paid %s for %s (order book)", basics.FmtCoin(cost*basics.USDCent, "USD"), basics.FmtCoin(l.Sats, t)), Deal{Side: "fill-pay", cost: cost, sale: sale})
	if err != nil {
		return basics.UserErr("Your dollar vault can't pay for order #%d yet: %v", o.ID, err)
	}
	leg, setLeg, err := x.offer(talk.SwapLeg{Chain: o.Chain, VaultID: o.Vault, UHash: uHash}, o.Account, "buy", l.Sats, label,
		Deal{Side: "fill-buy", cost: cost, fee: l.fee(), leg: l, after: sale})
	if err != nil {
		return err
	}
	setPay(true)
	setLeg(true)
	if err := x.SaveNow(); err != nil {
		setPay(false)
		setLeg(false)
		return err
	}
	out.Pay, out.Leg = &pay, &leg
	return nil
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
	Trades   []talk.BookTrade
	Unsigned int // fills waiting for a wallet's signature
}

// bookAdminView adds every order book to the admin page's data (x.mu held).
func (x *Exchange) bookAdminView(out *XStateResp) {
	for chain, b := range x.Books {
		bv := XBookView{Chain: chain, Trades: append([]talk.BookTrade(nil), b.trades...)}
		for _, o := range b.Orders {
			if o.Live() {
				bv.Orders = append(bv.Orders, XOrderView{o.ID, o.Account, o.Side, o.Status, o.Price, o.Sats, o.Left, o.House, o.Trigger, o.above, o.trail, o.link, o.until})
			}
		}
		for _, l := range b.Legs {
			if !l.Done {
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
