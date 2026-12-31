package wallet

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

type wOrder struct {
	ID                int
	Chain, Side       string
	Price, Sats, Left int64
	Trigger           int64  `json:",omitempty"` // a stop order (see the top of this file)
	Above             bool   `json:",omitempty"`
	Trail             int64  `json:",omitempty"` // a trailing stop: hundredths of a percent
	Link              int    `json:",omitempty"` // the order it's linked with: once one fills, the other is off
	Until             int64  `json:",omitempty"` // good until this time (Unix seconds)
	Seen              string `json:",omitempty"` // its status at the exchange when last looked (wallet/notices.go)
	Met               int64  `json:",omitempty"` // what matched straight away when it was placed
	With              string `json:",omitempty"` // "usd": paid from the dollar vault, or its money goes there
	Fee               int64  `json:",omitempty"` // the rate it was placed with (exchange/fee.go)
	Over              int64  `json:",omitempty"` // what its fills took beyond the exact sum, in parts of a cent (agrees)
	Ended             int64  `json:",omitempty"` // when the wallet heard that it had been cancelled or was over (Unix seconds)
	Rest              int64  `json:",omitempty"` // what hadn't matched by then: that never fills any more
}

// terms are what a fill of this order has to fit (rules/rules.go).
func (o *wOrder) terms() rules.OrderTerms {
	return rules.OrderTerms{Side: o.Side, Price: o.Price, Left: o.Left, Rest: o.Rest, Ended: o.Ended, Fee: o.Fee, Over: o.Over}
}

// over: the order was cancelled, or its time is up, with rest of it not matched.
func (o *wOrder) over(rest int64, now time.Time) {
	if o.Ended == 0 {
		o.Ended = now.Unix()
	}
	o.Rest = max(o.Rest, rest)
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
	w.Mu.Lock()
	defer w.Mu.Unlock()
	id, err := w.VaultID(chain)
	if err != nil {
		return 0, err
	}
	pay := ""
	if s.With != "" {
		if !basics.IsUSD(s.With) || w.EVM[s.With] == nil {
			return 0, basics.UserErr("There are no dollar vaults here.")
		}
		o := w.BuyLookVault(s.With)
		if why, _ := o.payFrom("USD"); why != "" {
			return 0, basics.UserErr("%s", why)
		}
		if s.Side == "buy" {
			pay = nodes.PayKey(s.With, w.EVM[s.With].Vault.Key())
		}
	}
	if pay != "" || s.Trigger != 0 || s.Trail != 0 || s.Link != 0 || s.Until != 0 || s.FillNow {
		// An older exchange would ignore what it doesn't know and place the
		// order straight away, or unlinked.
		var b talk.BookResp
		if err := w.Call("/v1/book", talk.BookReq{Chain: chain, Account: w.Account}, &b); err != nil {
			return 0, err
		}
		if pay != "" && !b.Dollars {
			return 0, basics.UserErr("This exchange is older and doesn't take orders paid from a dollar vault. Nothing was placed.")
		}
		if !b.Triggers {
			return 0, basics.UserErr("This exchange is older and doesn't take stop orders. Nothing was placed.")
		}
		if (s.Trail != 0 || s.Link != 0) && !b.Trailing {
			return 0, basics.UserErr("This exchange is older and doesn't take trailing stops or linked orders. Nothing was placed.")
		}
		if (s.Until != 0 || s.FillNow) && !b.Expiry {
			return 0, basics.UserErr("This exchange is older and doesn't take orders that expire. Nothing was placed.")
		}
	}
	if s.Fee, err = w.feeNow(chain, true, anyFee); err != nil {
		return 0, err
	}
	var r talk.PlaceResp
	req := talk.PlaceReq{Account: w.Account, Chain: chain, VaultID: id, Side: s.Side, Price: s.Price, Sats: s.Sats, PriceUnit: basics.PerDollar, Proto: talk.CentProto,
		Trigger: s.Trigger, Above: s.Above, Trail: s.Trail, Link: s.Link, Until: s.Until, FillNow: s.FillNow, Ref: basics.NewToken()[:24], Pay: pay, Fee: s.Fee}
	// Written down first, under a name of our own: without an answer the
	// wallet looks for it in the book later (checkAsked, wallet/finish.go).
	w.Asked = append(w.Asked, wAsked{req.Ref, chain, s, time.Now().Unix()})
	if err := w.SaveNow(); err != nil {
		w.forgetAsked(req.Ref)
		return 0, err
	}
	err = askTwice(func() error { return w.Call("/v1/book/place", req, &r) })
	if basics.Lost(err) {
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
	o := w.AddOrder(r.OrderID, chain, s, seen)
	if o.Met = r.Matched; s.FillNow {
		o.over(s.Sats-r.Matched, time.Now())
	}
	w.placing = true
	defer func() { w.placing = false }()
	return r.OrderID, w.SignFills(chain)
}

func (w *Wallet) CancelOrder(id int) error {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if err := w.Call("/v1/book/cancel", talk.CancelReq{Account: w.Account, OrderID: id}, nil); err != nil {
		return err
	}
	o := w.Placed[id]
	if o == nil {
		return nil
	}
	ended := []*wOrder{o}
	if l := w.Placed[o.Link]; l != nil && o.Link != 0 {
		ended = append(ended, l)
	}
	// Part of it can have matched before, and still has to be signed. The rest
	// never fills now, whatever the exchange says later (mayFill).
	var b talk.BookResp
	w.Call("/v1/book", talk.BookReq{Chain: o.Chain, Account: w.Account}, &b)
	for _, o := range ended {
		o.Seen = "cancelled" // no message about it (wallet/notices.go)
		rest := int64(0)
		for _, m := range b.Mine {
			if m.ID == o.ID {
				rest = m.Left
			}
		}
		o.over(rest, time.Now())
	}
	w.Keep()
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
	var m *talk.BookOrderView
	for i := range b.Mine {
		if b.Mine[i].ID == id {
			m = &b.Mine[i]
		}
	}
	w.Mu.Lock()
	o := w.Placed[id]
	var until int64
	with := ""
	if o != nil {
		until, with = o.Until, o.With
	}
	w.Mu.Unlock()
	switch {
	case m == nil || o == nil:
		return 0, 0, basics.UserErr("There's no order #%d of yours on this coin.", id)
	case m.Status != "open" && m.Status != "waiting":
		return 0, 0, basics.UserErr("Order #%d is already %s.", id, m.Status)
	case m.Link != 0:
		return 0, 0, basics.UserErr("Order #%d is linked with order #%d, so changing it would cancel both: cancel them and place new ones instead.", id, m.Link)
	case m.Trail != 0:
		return 0, 0, basics.UserErr("Order #%d is a trailing stop, whose trigger has moved with the price: cancel it and place a new one instead.", id)
	case until != 0 && until-time.Now().Unix() < talk.UntilLeast:
		return 0, 0, basics.UserErr("Order #%d is good for less than a minute more: let it expire and place a new one.", id)
	case sats < 1000:
		return 0, 0, basics.UserErr("Enter an amount of at least 0.00001.")
	}
	if err := basics.PriceOK(price); err != nil {
		return 0, 0, err
	}
	if m.Trigger == 0 {
		trigger = 0 // an ordinary order stays one
	} else if err := basics.PriceOK(trigger); err != nil {
		return 0, 0, basics.UserErr("The trigger price: %v", err)
	}
	if err := w.CancelOrder(id); err != nil {
		return 0, 0, err
	}
	newID, err = w.Place(chain, OrderSpec{Side: m.Side, Price: price, Sats: sats, Trigger: trigger, Above: m.Above, Until: until, With: with})
	if newID != 0 || err == nil || IsUnfinished(err) { // (unfinished: it may well be in the book, so nothing is put back)
		return newID, 0, err
	}
	back, err2 := w.Place(chain, OrderSpec{Side: m.Side, Price: m.Price, Sats: m.Left, Trigger: m.Trigger, Above: m.Above, Until: until, With: with})
	if back == 0 && err2 != nil {
		return 0, 0, basics.UserErr("The change was refused (%v), and putting back order #%d as it was didn't work either (%v): you have no order in its place now.",
			strings.TrimPrefix(err.Error(), "The exchange said: "), id, strings.TrimPrefix(err2.Error(), "The exchange said: "))
	}
	return 0, back, err
}

func (w *Wallet) Book(chain string) (talk.BookResp, error) {
	var r talk.BookResp
	err := w.Call("/v1/book", talk.BookReq{Chain: chain, Account: w.Account}, &r)
	return r, err
}

// SignFills finishes what's unfinished on a chain, then signs every fill
// waiting there, after checking each one against the order it belongs to.
// (w.mu held.)
func (w *Wallet) SignFills(chain string) error {
	if err := w.finishFirst(chain); err != nil {
		return err
	}
	var payable []string // the dollar vaults that orders here are paid from
	for _, n := range basics.USDNets {
		if w.paysHere(chain, n.ID) && w.swapFinish() == nil && w.finishFirst(n.ID) == nil {
			payable = append(payable, n.ID)
		}
	}
	for i := 0; i < 50; i++ {
		v, err := w.here(chain)
		if err != nil || mayTrade(v) != nil {
			return nil
		}
		hash, err := v.NextHash() // (a trade that was never finished: its cash is free again)
		if err != nil {
			return err
		}
		if basics.IsUSD(chain) {
			return nil // no order book, so no fills
		}
		offered := &v.held().Offered
		purses := map[string]*heldBase{} // the dollar vaults the next one may be paid from
		share := map[string]int64{}      // the user's side of each
		for _, usd := range payable {
			if p, err := w.here(usd); err == nil && mayTrade(p) == nil && quiet(p) {
				if _, err := p.NextHash(); err != nil {
					return err
				}
				purses[usd], share[usd], p.held().Offered = p.held(), p.now().User, true
			}
		}
		var f talk.FillOffer
		if err := w.ask(offered, "/v1/fills/next", talk.FillReq{Account: w.Account, Chain: chain, UHash: hash, Proto: talk.CentProto}, &f); err != nil {
			for _, p := range purses {
				p.Offered = *offered
			}
			return err
		}
		with := "" // the dollars it's paid with
		if o := w.Placed[f.OrderID]; f.Pay != nil && o != nil {
			with = o.With
		}
		for usd, p := range purses { // (one that isn't known: any of them)
			p.Offered = f.Pay != nil && (with == usd || purses[with] == nil)
		}
		giveUp := func() {
			w.DropNow(chain)
			for usd := range purses {
				w.DropNow(usd)
			}
		}
		if f.PutBack {
			w.ShowNow.Store(true)
		}
		if f.Leg == nil {
			*offered = false
			return nil
		}
		if w.Placed[f.OrderID] == nil && len(w.Asked) > 0 {
			w.CheckAsked(time.Now()) // it may be one the wallet didn't hear back about
		}
		o := w.Placed[f.OrderID]
		if o != nil && o.Chain == chain && o.Ended != 0 && !o.terms().MayFill(f.Sats, time.Now()) {
			giveUp()
			if !w.lateFill[o.ID] {
				if w.lateFill == nil {
					w.lateFill = map[int]bool{}
				}
				w.lateFill[o.ID] = true
				w.notify(chain, fmt.Sprintf("The exchange wanted to fill %s of order #%d, which was over already. Your wallet didn't sign that.", basics.FmtCoin(f.Sats, w.tickerOf(chain)), o.ID))
			}
			if err := w.Call("/v1/book/cancel", talk.CancelReq{Account: w.Account, OrderID: o.ID, Unknown: true}, nil); err != nil {
				return basics.UserErr("The exchange offered a fill for order #%d, which was over already. Not signing it.", o.ID)
			}
			continue
		}
		ok := o != nil && o.Chain == chain && o.terms().Fits(f, time.Now())
		if o == nil && len(w.Asked) == 0 {
			// Placed after this copy of the wallet's file was made (wallet/catchup.go).
			giveUp()
			if err := w.Call("/v1/book/cancel", talk.CancelReq{Account: w.Account, OrderID: f.OrderID, Unknown: true}, nil); err != nil {
				return basics.UserErr("The exchange offered a fill for order #%d, which this copy of your wallet doesn't know. Not signing it.", f.OrderID)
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
			cost, fee, over, ok = o.terms().Agrees(f)
		}
		if !ok {
			giveUp()
			return basics.UserErr("The exchange offered a fill that doesn't match any order of yours. Not signing it.")
		}
		want := v.now().After(f.Side, f.Sats).User
		if f.Pay != nil {
			pays := (cost + fee) * basics.USDCent
			err := w.swapStart(&wSwap{From: with, To: chain, Sats: pays, Got: f.Sats, PriceFrom: basics.PerDollar, PriceTo: f.Price, Fee: fee,
				Sell: *f.Pay, Want: share[with] - pays, Buy: *f.Leg, WantBuy: want, SellFirst: true, Order: o.ID, Priced: true, Over: over})
			if err != nil {
				return err
			}
			continue
		}
		// (The order's rest, the history and the message follow once it's finished: tradeDone.)
		if err := w.AgreeTo(chain, *f.Leg, want, TradeNote{Kind: "fill", Side: f.Side, Price: f.Price, Sats: f.Sats, Fee: fee, Order: o.ID, Priced: true, Cost: cost, Over: over}); err != nil {
			w.DropNow(chain) // (only an offer that wasn't signed)
			return err
		}
	}
	return nil
}

// dollarOrders: some order is paid from this dollar vault (w.mu held).
func (w *Wallet) dollarOrders(usd string) bool {
	for _, o := range w.Placed {
		if w.paysHere(o.Chain, usd) {
			return true
		}
	}
	return false
}

// paysHere: an order on this coin is paid from this dollar vault (w.mu held).
func (w *Wallet) paysHere(chain, usd string) bool {
	if w.EVM[usd] == nil {
		return false
	}
	for _, o := range w.Placed {
		if o.Chain == chain && o.With == usd && o.Side == "buy" && o.Left > 0 {
			return true
		}
	}
	return false
}

// Orders lists this wallet's orders (for tests and the page).
func (w *Wallet) Orders() []wOrder {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	var out []wOrder
	for _, o := range w.Placed {
		out = append(out, *o)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// SetName gives the wallet a name for the page. The account id the exchange
// sees starts with it, so the admin page can tell users apart. Call it before
// the wallet talks to the exchange.
func (w *Wallet) SetName(name string) {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	w.Name = name
	if name != "" {
		w.Account = name + "-" + w.Account[:8]
	}
}

// BookAction runs the order book actions from the page ("place", "cancel").
// handled is false for any other action.
func (w *Wallet) BookAction(chain, ticker string, r talk.ActionReq) (ok string, err error, handled bool) {
	switch r.Action {
	case "place":
		id, err := w.Place(chain, OrderSpec{Side: r.Side, Price: r.Price, Sats: r.Sats, Trigger: r.Trigger, Above: r.Above, Trail: r.Trail, Link: r.Link,
			Until: r.Until, FillNow: r.FillNow, With: r.With})
		if err != nil && id == 0 {
			return "", err, true
		}
		if r.FillNow {
			msg := fmt.Sprintf("Order #%d: %s %s at %s or better, now or not at all", id, r.Side, basics.FmtCoin(r.Sats, ticker), basics.FmtPrice(r.Price))
			if err != nil {
				return "", basics.UserErr("%s, but a fill wasn't signed: %v", msg, err), true
			}
			switch m, waits := w.orderMatched(id); {
			case waits > 0 && m+waits < r.Sats:
				return fmt.Sprintf("%s. %s matched, and the other %s was cancelled. %s", msg, basics.FmtCoin(m+waits, ticker), basics.FmtCoin(r.Sats-m-waits, ticker), talk.WaitsFirst), nil, true
			case waits > 0:
				return fmt.Sprintf("%s. All of it matched. %s", msg, talk.WaitsFirst), nil, true
			case m == 0:
				return msg + ". Nothing matched, so it was cancelled", nil, true
			case m < r.Sats:
				return fmt.Sprintf("%s. %s matched and is signed; the other %s was cancelled", msg, basics.FmtCoin(m, ticker), basics.FmtCoin(r.Sats-m, ticker)), nil, true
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
				id, r.Side, basics.FmtCoin(r.Sats, ticker), map[bool]string{false: "falls", true: "rises"}[r.Above], basics.FmtTrail(r.Trail), basics.FmtPrice(r.Trigger), way, linked), nil, true
		}
		if r.Trigger != 0 && err == nil {
			return fmt.Sprintf("Stop order #%d placed: %s %s at %s once the price %s. Until then it waits outside the book, with what it needs set aside.%s Keep this wallet running (or open it again later) so it can sign the fills",
				id, r.Side, basics.FmtCoin(r.Sats, ticker), basics.FmtPrice(r.Price), talk.TriggerText(r.Trigger, r.Above), linked), nil, true
		}
		msg := fmt.Sprintf("Order #%d placed: %s %s at %s", id, r.Side, basics.FmtCoin(r.Sats, ticker), basics.FmtPrice(r.Price))
		if linked != "" && err == nil {
			return msg + "." + linked[:len(linked)-1] + ". " + w.matchedText(id, ticker), nil, true
		}
		if err != nil {
			// The order is in the book, but a fill couldn't be signed.
			return "", basics.UserErr("%s, but a fill wasn't signed: %v", msg, err), true
		}
		if _, waits := w.orderMatched(id); waits > 0 {
			return msg + ". " + w.matchedText(id, ticker), nil, true
		}
		return msg + ". Anything that matched is signed; the rest waits in the book", nil, true
	case "edit":
		nid, back, err := w.Replace(chain, r.ID, r.Price, r.Sats, r.Trigger)
		what := fmt.Sprintf("%s %s at %s", r.Side, basics.FmtCoin(r.Sats, ticker), basics.FmtPrice(r.Price))
		if r.Trigger != 0 {
			what += ", trigger " + basics.FmtPrice(r.Trigger)
		}
		switch {
		case nid != 0 && err != nil:
			return "", basics.UserErr("Order #%d is now order #%d (%s), but a fill wasn't signed: %v", r.ID, nid, what, err), true
		case nid != 0:
			return fmt.Sprintf("Order #%d changed: it's now order #%d, %s. %s", r.ID, nid, what, w.matchedText(nid, ticker)), nil, true
		case back != 0:
			return "", basics.UserErr("The change was refused (%s), so what was left of order #%d is back as it was, as order #%d.",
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

// BookSnapshot is the order book for the page, with this wallet's orders.
// (Not with w.mu held: it calls the exchange.)
func (w *Wallet) BookSnapshot(chain string) *talk.BookResp {
	var b talk.BookResp
	if basics.IsUSD(chain) {
		return nil
	}
	if err := w.Look("/v1/book", talk.BookReq{Chain: chain, Account: w.Account}, &b); err != nil {
		return nil
	}
	b.Mine = append([]talk.BookOrderView(nil), b.Mine...) // (look keeps the answer)
	w.Mu.Lock()
	w.markDollars(b.Mine)
	w.Mu.Unlock()
	return &b
}

// orderMatched is how much of order id has been signed so far.
func (w *Wallet) orderMatched(id int) (signed, waits int64) {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if o := w.Placed[id]; o != nil {
		signed = o.Sats - o.Left
		return signed, max(0, o.Met-signed) // (exchange/book_pairs.go)
	}
	return 0, 0
}

func (w *Wallet) matchedText(id int, ticker string) string {
	if _, waits := w.orderMatched(id); waits > 0 {
		return fmt.Sprintf("%s of it matched. %s", basics.FmtCoin(waits, ticker), talk.WaitsFirst)
	}
	return "Anything that matched is signed"
}

// linkOf is the order linked with order id, as the wallet knows it.
func (w *Wallet) linkOf(id int) int {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if o := w.Placed[id]; o != nil {
		return o.Link
	}
	return 0
}
