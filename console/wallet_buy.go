package main

// Buying in one step (separate programs + browser wallet). A vault only holds
// coins somebody locked in it, so buying used to take three steps: lock a
// deposit, ask the exchange to lock its own coins ("buying capacity"), buy.
// Here the user says how much to buy and the most to pay per coin, and the
// wallet does the steps that are still missing, one after the other, as the
// blocks come. Each step is the same as its own button, with the same checks.
//
//   - It's kept in the wallet's file, so it goes on after a restart. Each step
//     is written down before it's asked for, so none is done twice: the
//     deposit is locked at most once, and the trade carries a mark
//     (tradeNote.Buy) that ends the buy when it's finished, also when the
//     exchange's answer comes late (vault_finish.go).
//   - Something that can pass (the exchange is away, the price is above the
//     limit, too little cash) makes it wait and try again, for a day at most.
//   - An exit, a settlement or a problem with the vault stops it. What was done
//     stays: the deposit is in the vault and comes back like any other.
//
// Swapping in one step is the same with another way to pay: the last step gives
// a coin from another vault (BuyReq.Give of With) instead of cash. That coin
// isn't touched before the vault of the coin it buys is ready, so a swap that
// stops on the way hasn't sold anything.
//
// A wallet without coins can buy too: opening a vault takes a little of the coin
// for the deposit and the network's fees, and the exchange sends that first, for
// its price out of the cash (exchange_first.go).
//
// Test networks only. Not audited.

import (
	http "castlekeep-console/nethttp"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"
)

const (
	buyAddMost  = 5 * unit // the most the exchange adds per request
	buyAddLeast = 100_000  // and the least (0.001)
	buyKeep     = 100_000  // a new vault's deposit is this much more than the exchange's fee
	buyAsks     = 5        // how often it asks for the exchange's coins if its deposit keeps failing
	buyGas      = 400_000  // EVM: gas for opening a vault and, if needed, leaving it alone
	buyGasPQ    = 900_000  // the same for a quantum-resistant one
)

var (
	buyFor   = 24 * time.Hour  // how long it keeps trying
	buyRetry = 5 * time.Second // the first pause after a refusal; it doubles, up to 64 times that
)

// wBuy is one coin's one-step buy; saved.
type wBuy struct {
	Sats, Most int64  // how much to buy, and the most to pay per coin
	Lock       int64  `json:",omitempty"` // the deposit for a new vault; 0: one was open
	New        bool   `json:",omitempty"` // a new vault, also with nothing to put in (dollars)
	With       string `json:",omitempty"` // "usd": paid from the dollar vault, not with cash (vault_dollars.go); a coin: a swap
	Give       int64  `json:",omitempty"` // a swap: how much of With it gives; Sats is about what that buys
	Least      int64  `json:",omitempty"` // and the least it takes for it
	Rate       int64  `json:",omitempty"` // the exchange's fee the user agreed to (exchange_fee.go)
	Add        int64  `json:",omitempty"` // what the exchange has to add; 0: its side held enough
	Locked     bool   `json:",omitempty"` // the deposit has been asked for
	Asks       int    `json:",omitempty"` // how often the exchange's coins have been asked for
	Total      int64  `json:",omitempty"` // what the vault held in all when they were
	At         string // the step it's at: "first", "lock", "add", "buy"
	// First coins from the exchange, paid from the cash (exchange_first.go).
	First      int64  `json:",omitempty"` // how many; 0: the wallet had enough
	FirstMost  int64  `json:",omitempty"` // the most they may cost, in cents
	FirstRef   string `json:",omitempty"` // the request's own number
	FirstTo    []byte `json:",omitempty"` // Bitcoin, Litecoin: where they're paid to
	FirstAsked bool   `json:",omitempty"` // asked for, and no answer yet
	FirstGot   bool   `json:",omitempty"` // the exchange sent them,
	FirstTx    string `json:",omitempty"` // with this payment,
	FirstCents int64  `json:",omitempty"` // for this much
	Until      int64  // Unix seconds
	Why        string `json:",omitempty"` // what it's waiting for, if not just a block
	Block      bool   `json:",omitempty"` // it's waiting for a block
	End        string `json:",omitempty"` // how it ended; "" while it's running
	OK         bool   `json:",omitempty"` // and whether it bought
	Regular    int    `json:",omitempty"` // which regular buy started it (wallet_regular.go)

	next  time.Time // not before this
	fails int
	quiet bool // the button that started it is still waiting, and says how it ends
}

// opens: it needs a new vault.
func (b *wBuy) opens() bool { return b.Lock > 0 || b.New }

// BuyView is a one-step buy for the page.
type BuyView struct {
	With  string    `json:"with,omitempty"`
	Give  int64     `json:"give,omitempty"` // a swap: how much of With
	Least int64     `json:"least,omitempty"`
	Sats  int64     `json:"sats"`
	Most  int64     `json:"most"`
	Steps []BuyStep `json:"steps"`
	Why   string    `json:"why,omitempty"`
	Block bool      `json:"block,omitempty"`
	End   string    `json:"end,omitempty"`
	OK    bool      `json:"ok,omitempty"`
	Until int64     `json:"until"`
}

type BuyStep struct {
	Text  string `json:"text"`
	State string `json:"state"` // done, now, next
}

// BuyReq asks what buying Sats takes. Most 0 = 1% above the price now.
type BuyReq struct {
	Chain      string
	Sats, Most int64
	With       string // "usd": pay from the dollar vault; "": with cash; a coin: a swap (with Give)
	// A swap: give this much of With, for as much as that buys (Sats and Most
	// aren't used) but at least Least (0 = 1% less than now).
	Give, Least int64

	regular int   // a regular buy's number (wallet_regular.go),
	agreed  int64 // and the fee the user agreed to for it
}

// BuyQuote is what it takes: the page shows it before anything happens.
type BuyQuote struct {
	Chain          string
	Sats           int64
	Price, Most    int64
	Cost, CostMost int64  // cents, at the price now and at the most
	Rate           int64  `json:",omitempty"` // the exchange's fee on the trade, hundredths of a percent (exchange_fee.go)
	TradeFee       int64  `json:",omitempty"` // in cents, on top of Cost; a swap has it taken off
	TradeFeeMost   int64  `json:",omitempty"` // and at the most
	Lock           int64  // the deposit for a new vault
	First          int64  `json:",omitempty"` // coins the exchange sends first, for the deposit and the network's fees
	FirstCents     int64  `json:",omitempty"` // what they cost, with sending them (on top of Cost)
	FirstMost      int64  `json:",omitempty"` // and at most
	FirstTicker    string `json:",omitempty"`
	New            bool   `json:",omitempty"` // it opens one
	Add, Fee       int64  // the exchange's coins, and its fee
	Blocks         int    // how many blocks it waits for
	Can            int64  // the most that can be bought like this now
	NeedCoins      bool   `json:",omitempty"` // the error is about coins for the deposit
	NeedCash       bool   `json:",omitempty"` // or about cash
	Give, Least    int64  `json:",omitempty"` // a swap: what it gives, and the least it gets
	PriceFrom      int64  `json:",omitempty"` // and the price of what it gives (Can is how much of that can be given)
	Error          string
}

// overPrice: the exchange's price is above the most the user pays.
type overPrice struct{ price, most int64 }

func (e overPrice) Error() string {
	return fmt.Sprintf("The price is %s now, above the most you set (%s).", fmtPrice(e.price), fmtPrice(e.most))
}
func (e overPrice) Unwrap() error { return errUser }

// buyDeposit is what a new vault gets locked for a fee: the fee comes out of
// the user's share, and buyKeep is left. Rounded up to 0.0001.
func buyDeposit(fee int64) int64 {
	const step = 10_000
	return (fee + buyKeep + step - 1) / step * step
}

// buyVault is what a one-step buy needs to know about a coin's vault.
type buyVault struct {
	open       bool   // there is one, and nobody is leaving it
	leaving    string // it's being exited: why the buy can't go on
	fault      string // the exchange broke a rule: the vault only gets an exit
	why        string // not usable yet, and why ("" with block: just a block)
	block      bool
	pending    int64 // the exchange's coins on their way
	user, exch int64
	hold       OrdersHold // what the user's own orders set aside
	unfinished bool       // the last step waits for the exchange's answer
	closing    bool       // the last one's payout needs a block before a new one can open
	closed     string     // how the last one closed
}

// free is what the vault has of the exchange's coins, beside the user's orders.
func (o *buyVault) free() int64 { return max(0, o.exch-o.hold.Buy) }

// buyLook reads the vault and what orders set aside (w.mu held).
func (w *Wallet) buyLook(chain string) buyVault {
	o := w.buyLookVault(chain)
	var b BookResp
	if o.open && (!isUSD(chain) || w.dollarOrders(chain)) && w.look("/v1/book", BookReq{chain, w.Account}, &b) == nil && b.Hold != nil {
		o.hold = *b.Hold
	}
	return o
}

func (w *Wallet) buyLookVault(chain string) buyVault {
	var o buyVault
	if s := w.swap; s != nil && (s.From == chain || s.To == chain) {
		o.unfinished = true
	}
	if we := w.evm[chain]; we != nil {
		v := we.vault
		if v == nil {
			return o
		}
		if v.closed != "" {
			o.closing, o.closed = we.closing(v), closedHow(v.exitTx != "", v.closed == "settled")
			return o
		}
		o.open, o.fault, o.unfinished = true, v.exchFault, o.unfinished || v.wait != nil && len(v.states) > 0
		if v.exitTx != "" {
			o.leaving = "you requested an exit"
			return o
		}
		if len(v.states) == 0 {
			o.why, o.block = v.opening(), !v.mined && v.openWhy == ""
			return o
		}
		if cv, err := we.cv(v).readVaultID(v.id); err == nil && cv.exitStart != 0 {
			o.leaving = "the vault is being exited"
			return o
		}
		l := v.latest()
		o.user, o.exch = l.UserSats, l.ExchSats
		if v.capPending {
			o.pending, o.block = v.capSats, true
		}
		return o
	}
	wc := w.chains[chain]
	if wc == nil || wc.vault == nil {
		return o
	}
	if wc.vault.closed != "" {
		o.closed = closedHow(wc.vault.exitSent, wc.vault.settleTx != nil)
		return o
	}
	v, l := wc.vault, wc.vault.latest()
	o.open, o.fault, o.user, o.exch = true, v.exchFault, l.UserSats, l.ExchSats
	o.unfinished = o.unfinished || v.wait != nil
	if n := len(v.splices); n > 0 && !v.splices[n-1].no { // (one it refused is asked for again)
		o.unfinished = true
	}
	if v.exitSent {
		o.leaving = "you requested an exit"
	} else if wc.c.isSeen(v.gen().exitTx) {
		o.leaving = "the vault is being exited"
	} else if n, _ := wc.c.seen(v.gen().vaultOut.Hash); n == 0 {
		o.block = true
	} else if v.spliceTx != nil && !v.spliceFinished {
		o.why = "The exchange's coins are in a block. Your wallet and the exchange are closing the old split."
	}
	return o
}

// closedHow says why a vault is closed, for the end of a buy.
func closedHow(exit, settled bool) string {
	switch {
	case exit:
		return "you requested an exit"
	case settled:
		return "you settled the vault"
	}
	return "the vault closed first"
}

// ------------------------------------------------------------------ the quote

// underLeast: a swap would get less than the user takes.
type underLeast struct {
	gets, least int64
	ticker      string
}

func (e underLeast) Error() string {
	return fmt.Sprintf("You'd get %s now, and want at least %s.", fmtCoin(e.gets, e.ticker), fmtCoin(e.least, e.ticker))
}
func (e underLeast) Unwrap() error { return errUser }

// swapRoom is how much of the exchange's coins a swap asks for: a little more
// than it gets now, since prices move while the coins are on their way.
func swapRoom(sats int64) int64 { return sats + sats/50 }

// BuyQuote says what buying takes now, without doing anything.
func (w *Wallet) BuyQuote(r BuyReq) (BuyQuote, error) {
	q, _, err := w.buyPlan(r)
	return q, err
}

func (w *Wallet) buyPlan(r BuyReq) (BuyQuote, *wBuy, error) {
	q := BuyQuote{Chain: r.Chain, Sats: r.Sats, Most: r.Most}
	var info InfoResp
	if err := w.look("/v1/info", InfoReq{r.Chain}, &info); err != nil {
		return q, nil, err
	}
	var cash CashResp
	if err := w.look("/v1/cashbalance", CashReq{w.Account}, &cash); err != nil {
		return q, nil, err
	}
	rate, err := info.rate(false)
	if isUSD(r.Chain) {
		rate = 0
	} else if err != nil {
		return q, nil, err
	}
	swap := r.Give != 0 || r.With != "" && !isUSD(r.With)
	if swap {
		q.Give = r.Give
		if r.With == "" || r.With == r.Chain || isUSD(r.With) || isUSD(r.Chain) {
			return q, nil, userErr("Pick two different coins to swap.")
		}
		var from InfoResp
		if err := w.look("/v1/info", InfoReq{r.With}, &from); err != nil {
			return q, nil, err
		}
		q.Price, q.PriceFrom = info.Price, from.Price
		if q.Price <= 0 || q.PriceFrom <= 0 {
			return q, nil, userErr("There's no price for this coin yet.")
		}
		if rate, err = from.rate(false); err != nil {
			return q, nil, err
		}
		r.Give = max(0, r.Give)
		_, r.Sats, _, q.TradeFee = swapSums(r.With, r.Give, 0, q.PriceFrom, q.Price, rate)
		r.Most = 0
		if q.Sats, q.Least = r.Sats, r.Least; q.Least <= 0 {
			q.Least = r.Sats - r.Sats/100
		}
		if from.Mode == "offline" {
			info.Mode = from.Mode
		}
	} else if r.With != "" && !isUSD(r.With) || r.With == r.Chain {
		return q, nil, userErr("Pay with cash, or with the dollars in your vault.")
	}
	if err := wholeCents(r.Chain, r.Sats); err != nil {
		return q, nil, err
	}
	q.Price, q.Rate = info.Price, rate
	if q.Price <= 0 {
		return q, nil, userErr("There's no price for this coin yet.")
	}
	if isUSD(r.Chain) {
		if q.Most = q.Price; q.Price != perDollar {
			return q, nil, userErr("The exchange has another price for a dollar than a dollar. Refusing.")
		}
	}
	if q.Most == 0 {
		q.Most = roundPrice(q.Price + q.Price/100)
	}
	if err := priceOK(q.Most); err != nil {
		return q, nil, err
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	t := w.tickerOf(r.Chain)
	if w.evm[r.Chain] == nil && w.chains[r.Chain] == nil {
		return q, nil, userErr("This wallet has no %s.", chainName(r.Chain))
	}
	o := w.buyLook(r.Chain)
	// The most it can be: what the exchange can still add, and what the cash pays for.
	least, most := addRange(r.Chain)
	adds := most
	if info.Spare != nil {
		adds = min(adds, *info.Spare)
	}
	if adds < least {
		adds = 0
	}
	if !isUSD(r.Chain) && o.open && o.why == "" && o.user > 0 { // its fee comes out of your share
		adds = min(adds, max(0, o.user-o.hold.Sell)*10_000/capacityFeeBps)
	}
	has := o.free() + o.pending
	free := max(0, cash.CashCents-cash.Hold)
	cant := "" // why the dollar vault can't pay now
	if r.With != "" {
		from := w.buyLook(r.With)
		free = max(0, from.user-from.hold.Sell) / usdCent
		cant, _ = from.payFrom(w.tickerOf(r.With))
		if swap { // what can be given: what's free there, and what the exchange has room for
			free = max(0, from.user-from.hold.Sell)
			room := has + adds
			if adds > 0 {
				room = room * 50 / 51
			}
			q.Can = min(free, coinsFor(orderCost(room, q.Price), q.PriceFrom))
		}
	}
	if !swap {
		q.Can = min(has+adds, coinsFor(beforeFee(free, rate), q.Most))
	}

	// A new vault takes coins from the wallet. If it has too few, the exchange
	// sends them first and their price comes out of the cash.
	var room buyRoom
	var roomErr error
	firstOf := func(fee int64) (sats, cents int64) {
		if o.open || isUSD(r.Chain) && r.With != "" {
			return 0, 0
		}
		lock := buyDeposit(fee)
		if isUSD(r.Chain) {
			lock = 0
		}
		if room, roomErr = w.buyRoom(r.Chain, lock); roomErr != nil {
			return 0, 0
		}
		return w.firstPlan(r.Chain, room)
	}
	if !swap && r.With == "" && q.Can > 0 { // so Max leaves enough cash for them
		if _, cents := firstOf(addFee(r.Chain, min(adds, q.Can))); cents > 0 {
			q.Can = min(q.Can, coinsFor(beforeFee(free-cents-cents/50-1, rate), q.Most))
			if isUSD(r.Chain) {
				q.Can = q.Can / usdCent * usdCent
			}
		}
	}

	b := &wBuy{Sats: r.Sats, Most: q.Most, At: "buy", With: r.With, Rate: rate}
	if swap {
		b.Give, b.Least = r.Give, q.Least
	}
	if r.Sats > has {
		b.Add = max(r.Sats-has, least)
		if swap {
			b.Add = max(b.Add, min(swapRoom(r.Sats)-has, adds))
		}
		q.Add, q.Fee, b.At = b.Add, addFee(r.Chain, b.Add), "add"
		q.Blocks++
	}
	if o.pending > 0 {
		q.Blocks, b.At = q.Blocks+1, "add"
	}
	if !o.open {
		b.New = true
		if b.Lock = buyDeposit(q.Fee); isUSD(r.Chain) {
			we := w.evm[r.Chain]
			if has, err := we.c.freeDollars(we.addr); err == nil {
				b.Lock = fromWei(has) / usdCent * usdCent // the dollars in the wallet come along
			}
		}
		q.Lock, q.New, b.At = b.Lock, true, "lock"
		q.Blocks++
		if b.First, q.FirstCents = firstOf(q.Fee); b.First > 0 {
			q.First, q.FirstTicker, b.At = b.First, w.tickerOf(firstCoin(r.Chain)), "first"
			b.FirstRef, b.FirstMost = newToken()[:24], q.FirstCents+max(q.FirstCents/50, 1)
			q.FirstMost = b.FirstMost
			q.Blocks++
		}
	} else if o.block && o.pending == 0 || o.why != "" {
		q.Blocks++
	}
	if r.Sats > 0 {
		q.Cost, q.CostMost = tradeCost(true, r.Sats, q.Price), tradeCost(true, r.Sats, q.Most)
		if !swap {
			q.TradeFee, q.TradeFeeMost = feeOf(q.Cost, rate), feeOf(q.CostMost, rate)
		}
	}
	pays := q.CostMost + q.TradeFeeMost // at most
	switch {
	case swap && r.Sats <= 0 && r.Give > 0:
		return q, nil, userErr("That's too little to swap.")
	case swap && r.Give <= 0:
		return q, nil, userErr("Type how much to swap.")
	case r.Sats <= 0 && isUSD(r.Chain):
		return q, nil, userErr("Type how much to move.")
	case r.Sats <= 0:
		return q, nil, userErr("Type how much to buy.")
	case info.Mode == "offline":
		return q, nil, userErr("The exchange is offline and isn't accepting orders.")
	case o.fault != "":
		return q, nil, userErr("Not trading: %s Request an exit.", dot(o.fault))
	case o.leaving != "":
		return q, nil, userErr("You can buy again once this vault is closed: %s.", o.leaving)
	case o.closing:
		return q, nil, userErr("Your last vault is still closing: its payout needs a block first.")
	case cant != "":
		return q, nil, userErr("%s", cant)
	case swap && (b.Add > most || info.Spare != nil && b.Add > *info.Spare):
		if from := w.tickerOf(r.With); q.Can > 0 && b.Add > most {
			return q, nil, userErr("The exchange adds at most %s at a time, so that's too much at once. Swap at most %s now, and more after that.", fmtCoin(most, t), fmtCoin(q.Can, from))
		} else if q.Can > 0 {
			return q, nil, userErr("The exchange doesn't have that much %s right now. The most you can swap is %s.", t, fmtCoin(q.Can, from))
		}
		return q, nil, userErr("The exchange has no %s to swap right now.", t)
	case b.Add > most:
		return q, nil, userErr("The exchange adds at most %s at a time, so that's too much at once. Buy at most %s now, and more after that.", fmtCoin(most, t), fmtCoin(max(0, q.Can), t))
	case info.Spare != nil && b.Add > *info.Spare:
		if has+adds == 0 {
			return q, nil, userErr("The exchange has no %s to sell right now.", t)
		}
		return q, nil, userErr("The exchange doesn't have that much %s right now. The most you can buy is %s.", t, fmtCoin(has+adds, t))
	case o.open && o.user >= q.Fee && q.Fee > max(0, o.user-o.hold.Sell):
		return q, nil, userErr(feeHeld)
	case o.open && o.user > 0 && q.Fee > o.user:
		return q, nil, userErr("The exchange's fee (%s) comes out of your share of the vault, and that's %s. %s less, or settle this vault first: the next %s opens a new one.", fmtCoin(q.Fee, t), fmtCoin(o.user, t), map[bool]string{true: "Swap", false: "Buy"}[swap], map[bool]string{true: "swap", false: "buy"}[swap])
	case swap && r.Give > free:
		return q, nil, userErr("Your vault has %s to give.", fmtCoin(free, w.tickerOf(r.With)))
	case swap && r.Sats < q.Least:
		return q, nil, underLeast{r.Sats, q.Least, t}
	case swap: // (the cash doesn't matter)
	case q.Most < q.Price:
		return q, nil, overPrice{q.Price, q.Most}
	case r.With != "" && pays > free:
		q.NeedCash = true
		return q, nil, userErr("That can cost up to %s, and your vault has %s of dollars. Move more in, or buy less.", fmtCash(pays), fmtCash(free))
	case r.With != "": // (the cash doesn't matter)
	case b.First > 0 && pays <= free && pays+b.FirstMost > free:
		q.NeedCash = true
		return q, nil, userErr("That can cost up to %s, and %s more for the first %s your wallet needs. You have %s of cash free. Add cash or %s less.",
			fmtCash(pays), fmtCash(b.FirstMost), q.FirstTicker, fmtCash(free), map[bool]string{true: "move", false: "buy"}[isUSD(r.Chain)])
	case isUSD(r.Chain) && pays > free && cash.Hold > 0:
		q.NeedCash = true
		return q, nil, userErr("You have %s free on the exchange: your orders in the order book set %s aside.", fmtCash(free), fmtCash(cash.Hold))
	case isUSD(r.Chain) && pays > free:
		q.NeedCash = true
		return q, nil, userErr("You have %s on the exchange.", fmtCash(free))
	case pays > free && cash.Hold > 0:
		q.NeedCash = true
		return q, nil, userErr("That can cost up to %s, and you have %s of cash free: your orders in the order book set %s aside. Cancel one, add cash or buy less.", fmtCash(pays), fmtCash(free), fmtCash(cash.Hold))
	case pays > cash.CashCents:
		q.NeedCash = true
		return q, nil, userErr("That can cost up to %s, and you have %s of cash on the exchange. Add cash or buy less.", fmtCash(pays), fmtCash(cash.CashCents))
	}
	if b.First > 0 && r.With != "" && b.FirstMost > max(0, cash.CashCents-cash.Hold) { // (the vault it's paid from can't pay for these)
		q.NeedCoins, q.First, q.FirstCents, q.FirstMost, q.FirstTicker = true, 0, 0, 0, ""
		return q, nil, userErr("%s The exchange can send it, for %s of the cash you have there: add some first.", dot(room.why(w).Error()), fmtCash(b.FirstMost))
	}
	if b.opens() && b.First == 0 {
		if err := w.buyCoins(r.Chain, b.Lock); err != nil {
			q.NeedCoins = true
			return q, nil, err
		}
	}
	return q, b, nil
}

// buyRoom is what a new vault takes from the wallet, and what the wallet has.
type buyRoom struct {
	chain      string
	lock, fee  int64 // the deposit, and the network's fees (at most)
	have, soon int64 // in the wallet, and waiting for a block (Bitcoin, Litecoin)
	next       int64 // the fees to count on if it has to get coins first: they may go up meanwhile
}

func (r buyRoom) short() int64 { return max(0, r.lock+r.fee-r.have) }

func (w *Wallet) buyRoom(chain string, lock int64) (buyRoom, error) {
	r := buyRoom{chain: chain, lock: lock}
	if we := w.evm[chain]; we != nil {
		gas := lamportsWei(solVaultRent + solKeep) // (Solana)
		if we.c.dollars {
			gas = lamportsWei(solOpenUSD + solKeep)
		}
		if we.c.sol == nil {
			var err error
			if gas, err = w.openFee(we, buyGas); err != nil {
				return r, err
			}
		}
		bal, err := we.c.free(we.addr)
		if err != nil {
			return r, userErr("Couldn't ask the network for your balance. Try again in a moment.")
		}
		r.fee, r.have = fromWei(gas)+1, fromWei(bal)
		if r.next = r.fee; we.c.sol == nil {
			r.next += r.fee / 4
		}
		return r, nil
	}
	wc, err := w.chain(chain)
	if err != nil {
		return r, err
	}
	vb := int64(childOverheadB + 2*childOutputVB)
	for _, u := range wc.coins {
		if !wc.live(u) { // (one that's spent stays on the list)
			continue
		}
		if n, _ := wc.c.seen(u.op.Hash); n > 0 {
			r.have += u.amt
			vb += inputVB(wc.scriptOf(u))
		} else {
			r.soon += u.amt
		}
	}
	r.fee = wc.c.feeFor(vb)
	r.next = wc.c.feeFor(vb+childInputVB) * 3 / 2
	return r, nil
}

// openFee is the most that the network fees can be (in wei) of opening a vault,
// leaving it alone, and leaving the vaults the wallet has on that network
// already (w.mu held).
func (w *Wallet) openFee(we *wEth, gas int64) (*big.Int, error) {
	_, maxFee, err := we.c.feeCaps()
	if err != nil {
		return nil, userErr("Couldn't ask the network for its fees. Try again in a moment.")
	}
	fee := new(big.Int).Mul(big.NewInt(gas+w.exitGas(we.id)), maxFee)
	return fee.Add(fee, new(big.Int).Mul(we.c.postingFee(), big.NewInt(4))), nil
}

// roomToLeave refuses a lock that would leave the wallet too little for the
// network fees of getting out again alone (w.mu held). Solana's is in
// chain_sol_engine.go.
func (w *Wallet) roomToLeave(we *wEth, sats int64, pq bool) error {
	if we.c.sol != nil {
		return nil
	}
	gas := int64(buyGas)
	if pq {
		gas = buyGasPQ
	}
	fee, err := w.openFee(we, gas)
	if err != nil {
		return err
	}
	bal, err := we.c.free(we.addr)
	if err != nil {
		return userErr("Couldn't ask the network for your balance. Try again in a moment.")
	}
	r := buyRoom{chain: we.id, lock: sats, fee: fromWei(fee) + 1, have: fromWei(bal)}
	if isUSD(we.id) {
		r.lock = 0 // (the deposit is dollars; the wallet's coins pay the fees)
	}
	if room := r.have - r.fee; r.short() > 0 && room > 0 {
		t := w.tickerOf(firstCoin(we.id))
		return userErr("You can lock at most %s: up to %s stays in your wallet for network fees, so you can always get out alone.", fmtCoin(room, t), fmtCoin(r.fee, t))
	}
	return r.why(w)
}

// why says what's missing; nil if nothing is.
func (r buyRoom) why(w *Wallet) error {
	t := w.tickerOf(firstCoin(r.chain))
	switch {
	case r.short() == 0:
		return nil
	case isUSD(r.chain):
		return userErr("You need a little test %s in your wallet first, for %s's network fees: up to %s. It holds %s.", t, evmName(netOf(r.chain)), fmtCoin(r.fee, t), fmtCoin(r.have, t))
	case w.evm[r.chain] != nil:
		return userErr("You need a little %s in your wallet first: %s for the vault, and up to %s for network fees. It holds %s.",
			t, fmtCoin(r.lock, t), fmtCoin(r.fee, t), fmtCoin(r.have, t))
	case r.have+r.soon >= r.lock+r.fee:
		return userErr("Your coins are still waiting for a block. Once they're in, you can buy.")
	}
	return userErr("You need a little %s in your wallet first: %s for the vault, and about %s for the network fee. It holds %s.",
		t, fmtCoin(r.lock, t), fmtCoin(r.fee, t), fmtCoin(r.have, t))
}

// buyCoins checks that the wallet can pay a new vault's deposit (w.mu held).
func (w *Wallet) buyCoins(chain string, lock int64) error {
	if isUSD(chain) {
		lock = 0 // (its deposit is dollars; the wallet's coins pay the fees)
	}
	r, err := w.buyRoom(chain, lock)
	if err != nil {
		return err
	}
	return r.why(w)
}

// ------------------------------------------------------------------ doing it

// Buy starts a one-step buy and does its first step. The rest happens in
// buyTick. If the first step is refused, nothing has happened.
func (w *Wallet) Buy(chain string, sats, most int64) (string, error) {
	return w.BuyWith(BuyReq{Chain: chain, Sats: sats, Most: most})
}

func (w *Wallet) BuyWith(r BuyReq) (string, error) {
	chain, sats := r.Chain, r.Sats
	w.buyMu.Lock()
	defer w.buyMu.Unlock()
	w.mu.Lock()
	running := w.buys[chain] != nil && w.buys[chain].End == ""
	w.mu.Unlock()
	if running {
		if isUSD(chain) {
			return "", userErr("Your last move is still going. Wait for it, or stop it first.")
		}
		return "", userErr("Your last buy on this coin is still going. Wait for it, or stop it first.")
	}
	if sats <= 0 && r.Give == 0 && (r.With == "" || isUSD(r.With)) { // (a swap says so itself)
		return "", userErr("Type how much to %s.", map[bool]string{true: "move", false: "buy"}[isUSD(chain)])
	}
	_, b, err := w.buyPlan(r)
	if err != nil {
		return "", err
	}
	if b.Regular = r.regular; r.regular > 0 && b.Rate > r.agreed {
		return "", overFee{b.Rate, r.agreed}
	}
	b.Until, b.quiet = time.Now().Add(buyFor).Unix(), true
	w.mu.Lock()
	if w.buys == nil {
		w.buys = map[string]*wBuy{}
	}
	w.buys[chain] = b
	w.mu.Unlock()
	err = w.buyStep(chain, b)
	w.mu.Lock()
	defer w.mu.Unlock()
	b.quiet = false
	if err != nil && !isUnfinished(err) {
		delete(w.buys, chain)
		w.save()
		return "", err
	}
	w.save()
	t := w.tickerOf(chain)
	first := ""
	if b.FirstGot {
		first = fmt.Sprintf("the exchange sent your first %s for %s", fmtCoin(b.First, w.tickerOf(firstCoin(chain))), fmtCash(b.FirstCents))
	}
	switch {
	case err != nil:
		return "", err
	case first != "" && b.End == "" && isUSD(chain):
		return fmt.Sprintf("Moving %s into your vault: %s. The rest happens by itself", fmtCoin(sats, t), first), nil
	case first != "" && b.End == "" && b.Give > 0:
		return fmt.Sprintf("Swapping %s into %s: %s. The rest happens by itself", fmtCoin(b.Give, w.tickerOf(b.With)), t, first), nil
	case first != "" && b.End == "":
		return fmt.Sprintf("Buying %s: %s. The rest happens by itself", fmtCoin(sats, t), first), nil
	case b.End != "":
		delete(w.buys, chain) // it needed nothing else, so there's nothing left to show
		w.save()
		return b.End, nil
	case b.Give > 0 && b.Lock > 0:
		return fmt.Sprintf("Swapping %s into %s: locked %s in a vault. The rest happens by itself", fmtCoin(b.Give, w.tickerOf(b.With)), t, fmtCoin(b.Lock, t)), nil
	case b.Give > 0:
		return fmt.Sprintf("Swapping %s into %s: the exchange is adding its coins. The rest happens by itself", fmtCoin(b.Give, w.tickerOf(b.With)), t), nil
	case isUSD(chain):
		return fmt.Sprintf("Moving %s into your vault. The rest happens by itself", fmtCoin(sats, t)), nil
	case b.Lock > 0:
		return fmt.Sprintf("Buying %s: locked %s in a vault. The rest happens by itself", fmtCoin(sats, t), fmtCoin(b.Lock, t)), nil
	}
	return fmt.Sprintf("Buying %s: the exchange is adding its coins. The rest happens by itself", fmtCoin(sats, t)), nil
}

// StopBuy stops a one-step buy, or puts away how the last one ended.
func (w *Wallet) StopBuy(chain string) (string, error) {
	w.buyMu.Lock() // (after the step it's in the middle of)
	defer w.buyMu.Unlock()
	w.mu.Lock()
	defer w.mu.Unlock()
	b := w.buys[chain]
	if b == nil {
		return "", userErr("There's no buy to stop.")
	}
	if b.End == "" && w.buyInFlight(chain) {
		return "", userErr("The trade is already signed and waits for the exchange's answer, so it can't be stopped any more.")
	}
	if b.End == "" && b.FirstAsked && time.Now().Unix() <= b.Until {
		return "", userErr("Your first %s are paid for and wait for the exchange's answer, so it can't be stopped yet.", w.tickerOf(firstCoin(chain)))
	}
	delete(w.buys, chain)
	w.save()
	if b.End != "" {
		return "", nil
	}
	if b.FirstGot && !b.Locked {
		return "Stopped. " + b.firstLeft(w, chain), nil
	}
	if isUSD(chain) {
		return "Stopped. Your money is still on the exchange", nil
	}
	if b.Locked {
		return "Stopped. Nothing was bought. Your deposit is in your vault: settle to get it back", nil
	}
	return "Stopped. Nothing was bought", nil
}

// buyInFlight: the trade itself is signed, without the exchange's answer (w.mu held).
func (w *Wallet) buyInFlight(chain string) bool {
	if we := w.evm[chain]; we != nil {
		return we.vault != nil && we.vault.wait != nil && we.vault.wait.Note.Buy
	}
	wc := w.chains[chain]
	return wc != nil && wc.vault != nil && wc.vault.wait != nil && wc.vault.wait.Buy
}

// buyEnd writes down how a buy ended and tells the user (w.mu held).
func (w *Wallet) buyEnd(chain, how string, ok bool) {
	b := w.buys[chain]
	if b == nil || b.End != "" {
		return
	}
	b.End, b.OK, b.Why, b.Block = how, ok, "", false
	if !ok {
		w.regularEnded(b, how, 0, 0)
	}
	if !b.quiet {
		w.notify(chain, map[bool]string{true: "Regular buy: "}[b.Regular > 0]+how+".")
	}
}

// buyStopped: something else ended it, for example a settlement.
func (w *Wallet) buyStopped(chain, why string) {
	b := w.buys[chain]
	if b == nil {
		return
	}
	if b.FirstGot && !b.Locked {
		what := "Buying " + fmtCoin(b.Sats, w.tickerOf(chain))
		if isUSD(chain) {
			what = "Moving " + fmtCoin(b.Sats, "USD") + " into your vault"
		} else if b.Give > 0 {
			what = "Swapping into " + w.tickerOf(chain)
		}
		w.buyEnd(chain, what+" stopped: "+why+". "+b.firstLeft(w, chain), false)
		return
	}
	if isUSD(chain) {
		w.buyEnd(chain, fmt.Sprintf("Moving %s into your vault stopped: %s. The money is still on the exchange", fmtCoin(w.buys[chain].Sats, "USD"), why), false)
		return
	}
	if b.Give > 0 {
		from := w.tickerOf(b.With)
		w.buyEnd(chain, fmt.Sprintf("Swapping %s into %s stopped: %s. Your %s wasn't touched", fmtCoin(b.Give, from), w.tickerOf(chain), why, from), false)
		return
	}
	w.buyEnd(chain, fmt.Sprintf("Buying %s stopped: %s. Nothing was bought", fmtCoin(w.buys[chain].Sats, w.tickerOf(chain)), why), false)
}

// firstLeft says where the first coins of a buy that stopped are.
func (b *wBuy) firstLeft(w *Wallet, chain string) string {
	t := w.tickerOf(firstCoin(chain))
	where := "are in your wallet"
	if !w.firstIn(chain, b) {
		where = "haven't reached your wallet yet"
	}
	return fmt.Sprintf("The %s you paid %s for %s; nothing else was bought", fmtCoin(b.First, t), fmtCash(b.FirstCents), where)
}

// buyDone: the trade is finished (called by tradeDone, w.mu held).
func (w *Wallet) buyDone(chain string, price, sats, cost, fee int64) {
	if isUSD(chain) {
		w.buyEnd(chain, "Moved "+fmtCoin(sats, "USD")+" into your vault", true)
		return
	}
	if b := w.buys[chain]; b != nil && b.Give > 0 {
		w.buyEnd(chain, fmt.Sprintf("Swapped %s for %s", fmtCoin(b.Give, w.tickerOf(b.With)), fmtCoin(sats, w.tickerOf(chain))), true)
		return
	}
	how := fmt.Sprintf("Bought %s at %s, for %s", fmtCoin(sats, w.tickerOf(chain)), fmtPrice(price), fmtCash(cost+fee))
	if fee > 0 {
		how += fmt.Sprintf(" with the %s fee", fmtCash(fee))
	}
	w.regularEnded(w.buys[chain], how, sats, cost+fee)
	w.buyEnd(chain, how, true)
}

// buyOver: the user settled or left the vault while a buy was going on.
func (w *Wallet) buyOver(chain, action string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buyStopped(chain, map[string]string{"settle": "you settled the vault", "exit": "you requested an exit"}[action])
}

// buyTick carries on with every coin's one-step buy. It runs after each of the
// wallet's ticks, without the wallet's lock: the steps take it themselves.
func (w *Wallet) buyTick() {
	if !w.buyMu.TryLock() {
		return // the button, or another tick, is at it
	}
	defer w.buyMu.Unlock()
	w.mu.Lock()
	var chains []string
	for chain, b := range w.buys {
		if b.End == "" && time.Now().After(b.next) && (w.evm[chain] != nil || w.chains[chain] != nil) {
			chains = append(chains, chain)
		}
	}
	w.mu.Unlock()
	for _, chain := range chains {
		w.mu.Lock()
		b := w.buys[chain]
		w.mu.Unlock()
		err := w.buyStep(chain, b)
		w.mu.Lock()
		var over overPrice
		var under underLeast
		var fee overFee
		switch {
		case err == nil:
			b.fails = 0
		case isUnfinished(err):
			b.Why = "The exchange's answer hasn't arrived yet. Your wallet keeps asking."
		case errors.As(err, &fee):
			w.buyStopped(chain, fmt.Sprintf("the exchange's fee is %s now, and it was %s when you agreed", fmtRate(fee.now), fmtRate(fee.agreed)))
		case errors.As(err, &over):
			b.Why, b.next = over.Error()+" It buys once the price is back.", time.Now().Add(buyRetry)
		case errors.As(err, &under):
			b.Why, b.next = under.Error()+" It swaps once the prices are back.", time.Now().Add(buyRetry)
		default:
			b.Why = dot(strings.TrimPrefix(err.Error(), "The exchange said: ")) + " Your wallet tries again."
			b.next = time.Now().Add(buyRetry << min(b.fails, 6))
			b.fails++
		}
		w.save()
		w.mu.Unlock()
	}
}

// buyPick picks the next step, and writes it down before it's asked for.
func (w *Wallet) buyPick(chain string, b *wBuy) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	do := w.buyNext(chain, b)
	if do == "" {
		return "", nil
	}
	switch do {
	case "lock":
		b.Locked = true
	case "add":
		o := w.buyLook(chain)
		least, _ := addRange(chain)
		if b.Total = o.user + o.exch; b.Give > 0 {
			b.Add = max(b.Add, b.Sats-o.free(), least)
		} else {
			b.Add = max(b.Sats-o.free(), least)
		}
		b.Asks++
	}
	b.At = do
	return do, w.saveNow()
}

// buyStep does the next step if it's time for it (w.buyMu held).
func (w *Wallet) buyStep(chain string, b *wBuy) error {
	do, err := w.buyPick(chain, b)
	if do == "" || err != nil {
		return err
	}
	evm := isEVM(chain)
	switch do {
	case "first":
		return w.firstGet(chain, b)
	case "lock":
		var err error
		if isUSD(chain) && b.Lock > 0 { // (the dollars in the wallet come along: some may have left since)
			w.mu.Lock()
			we := w.evm[chain]
			if has, err := we.c.freeDollars(we.addr); err == nil {
				b.Lock = min(b.Lock, fromWei(has)/usdCent*usdCent)
			}
			w.mu.Unlock()
		}
		if evm {
			err = w.EthOpen(chain, b.Lock, false)
		} else {
			err = w.Open(chain, b.Lock)
		}
		if err == nil || isUnfinished(err) {
			if b.Lock > 0 {
				w.NoteEvent("lock", chain, b.Lock, 0)
			}
			w.buySay(b, "", true)
		} else if b.First > 0 {
			// The user agreed a while ago, so a refusal now is tried again. (The
			// first look at the vault says whether a deposit went out after all.)
			w.mu.Lock()
			b.Locked = !w.noVault(chain) && w.buyLookVault(chain).open
			w.mu.Unlock()
		}
		return err
	case "add":
		var err error
		if evm {
			err = w.EthCapacity(chain, b.Add)
		} else {
			err = w.Capacity(chain, b.Add)
		}
		if err == nil {
			if !isUSD(chain) {
				w.NoteEvent("capacity", chain, b.Add, 0)
			}
			w.buySay(b, "", true)
		} else if !isUnfinished(err) {
			w.mu.Lock()
			b.Asks-- // it said no, so there's nothing on its way
			w.mu.Unlock()
		}
		return err
	}
	if b.Give > 0 {
		var from, to InfoResp
		if w.look("/v1/info", InfoReq{b.With}, &from) == nil && w.look("/v1/info", InfoReq{chain}, &to) == nil && from.Price > 0 && to.Price > 0 {
			_, gets, _, _ := swapSums(b.With, b.Give, 0, from.Price, to.Price, min(b.Rate, max(0, from.Fee)))
			if gets < b.Least {
				return underLeast{gets, b.Least, w.tickerOf(chain)}
			}
			w.mu.Lock()
			o := w.buyLook(chain)
			more := gets > o.free() && !w.buyInFlight(chain)
			if more { // the prices moved: it gets more than the exchange has in there
				b.Sats, b.Add, b.Total = gets, swapRoom(gets)-o.free(), 0
			}
			w.mu.Unlock()
			if more {
				return nil // the next look asks for the rest
			}
		}
		return w.swapFor(b.With, chain, b.Give, 0, 0, b.Least, b.Rate)
	}
	var info InfoResp // looked at first, so a price that's too high doesn't ask for an offer each time
	if err := w.look("/v1/info", InfoReq{chain}, &info); err == nil && info.Price > b.Most {
		return overPrice{info.Price, b.Most}
	}
	if b.With != "" {
		return w.swapFor(b.With, chain, 0, b.Sats, b.Most, 0, b.Rate)
	}
	if evm {
		return w.ethOrderAt(chain, "buy", b.Sats, b.Most, b.Rate, true)
	}
	return w.orderAt(chain, "buy", b.Sats, b.Most, b.Rate, true)
}

func (w *Wallet) buySay(b *wBuy, why string, block bool) {
	w.mu.Lock()
	b.Why, b.Block = why, block
	w.mu.Unlock()
}

// buyNext is the step to do now: "lock", "add", "buy", or "" to wait (b says
// for what) or because it ended. (w.mu held.)
func (w *Wallet) buyNext(chain string, b *wBuy) string {
	if b.End != "" {
		return ""
	}
	o := w.buyLook(chain)
	inFlight := w.buyInFlight(chain)
	switch {
	case !o.open && b.opens() && !b.Locked && b.First > 0 && !b.FirstGot:
		if !b.FirstAsked && time.Now().Unix() > b.Until {
			w.buyStopped(chain, "it took more than "+durText(int64(buyFor/time.Second)))
			return ""
		}
		return "first"
	case !o.open && b.opens() && !b.Locked && b.First > 0:
		if time.Now().Unix() > b.Until {
			w.buyStopped(chain, "it took more than "+durText(int64(buyFor/time.Second)))
			return ""
		}
		if b.Why, b.Block = w.firstWait(chain, b); b.Why == "" && !b.Block {
			return "lock"
		}
		return ""
	case !o.open && b.opens() && !b.Locked:
		return "lock"
	case !o.open && b.opens() && w.noVault(chain):
		w.buyStopped(chain, "the deposit for the vault didn't go through")
		return ""
	case !o.open:
		w.buyStopped(chain, o.closed)
		return ""
	case o.leaving != "":
		w.buyStopped(chain, o.leaving)
		return ""
	case o.fault != "":
		w.buyStopped(chain, "there's a problem with the vault ("+o.fault+")")
		return ""
	case !inFlight && time.Now().Unix() > b.Until:
		w.buyStopped(chain, "it took more than "+durText(int64(buyFor/time.Second)))
		return ""
	}
	b.Why, b.Block = o.why, o.block
	if o.unfinished {
		b.Why, b.Block = "The exchange's answer hasn't arrived yet. Your wallet keeps asking.", false
		return ""
	}
	if o.block || o.why != "" {
		if o.pending > 0 || b.Total > 0 {
			b.At = "add"
		}
		return ""
	}
	if o.free() >= b.Sats {
		if b.With != "" && !inFlight {
			from := w.buyLookVault(b.With)
			switch why, busy := from.payFrom(w.tickerOf(b.With)); {
			case busy:
				b.Why = why
				return ""
			case why != "":
				w.buyStopped(chain, map[bool]string{true: "your " + w.tickerOf(b.With) + " vault closed", false: "your dollar vault can't pay for it any more"}[b.Give > 0])
				return ""
			case b.Give > from.user:
				w.buyStopped(chain, "your "+w.tickerOf(b.With)+" vault doesn't have that much any more")
				return ""
			}
		}
		return "buy"
	}
	switch {
	case b.Total > 0 && o.user+o.exch > b.Total:
		w.buyStopped(chain, "another trade used the coins the exchange added")
		return ""
	case b.Asks >= buyAsks:
		w.buyStopped(chain, "the exchange's deposit into the vault kept failing")
		return ""
	}
	return "add"
}

// noVault: there's no vault at all: a deposit that failed leaves none (w.mu held).
func (w *Wallet) noVault(chain string) bool {
	if we := w.evm[chain]; we != nil {
		return we.vault == nil
	}
	return w.chains[chain].vault == nil
}

// ------------------------------------------------------------------ the page

// buyView is the coin's one-step buy for the page, nil if there is none (w.mu held).
func (w *Wallet) buyView(chain string) *BuyView {
	b := w.buys[chain]
	if b == nil {
		return nil
	}
	t := w.tickerOf(chain)
	out := &BuyView{With: b.With, Give: b.Give, Least: b.Least, Sats: b.Sats, Most: b.Most, Why: b.Why, Block: b.Block, End: b.End, OK: b.OK, Until: b.Until}
	order := map[string]int{"first": 0, "lock": 1, "add": 2, "buy": 3}
	step := func(at, text string) {
		state := "next"
		if n := order[at] - order[b.At]; n < 0 || b.OK {
			state = "done"
		} else if n == 0 && b.End == "" {
			state = "now"
		}
		out.Steps = append(out.Steps, BuyStep{text, state})
	}
	if b.First > 0 {
		cost := "up to " + fmtCash(b.FirstMost)
		if b.FirstGot {
			cost = fmtCash(b.FirstCents)
		}
		step("first", fmt.Sprintf("Get %s to start with, for %s of your cash", fmtCoin(b.First, w.tickerOf(firstCoin(chain))), cost))
	}
	if isUSD(chain) {
		if b.Lock > 0 {
			step("lock", "Open a vault with the "+fmtCoin(b.Lock, t)+" in your wallet")
		} else if b.New {
			step("lock", "Open a vault")
		}
		if b.Add > 0 {
			step("add", "The exchange puts "+fmtCoin(b.Add, t)+" in")
		}
		step("buy", "Both sign it over to you")
		return out
	}
	if b.Lock > 0 {
		step("lock", "Lock "+fmtCoin(b.Lock, t)+" in a new vault")
	}
	if b.Add > 0 {
		step("add", fmt.Sprintf("The exchange adds %s (fee %s)", fmtCoin(b.Add, t), fmtCoin(capacityFee(b.Add), t)))
	}
	if b.Give > 0 {
		step("buy", fmt.Sprintf("Swap %s for at least %s", fmtCoin(b.Give, w.tickerOf(b.With)), fmtCoin(b.Least, t)))
		return out
	}
	step("buy", fmt.Sprintf("Buy %s at %s or less", fmtCoin(b.Sats, t), fmtPrice(b.Most)))
	return out
}

// buyAction handles the page's "buy" and "stopbuy" actions, then the order
// book's (bookAction).
func (w *Wallet) buyAction(chain, ticker string, r ActionReq) (string, error, bool) {
	switch r.Action {
	case "buy":
		ok, err := w.BuyWith(BuyReq{Chain: chain, Sats: r.Sats, Most: r.Price, With: r.With})
		return ok, err, true
	case "convert":
		ok, err := w.BuyWith(BuyReq{Chain: chain, With: r.With, Give: r.Sats, Least: r.Least})
		return ok, err, true
	case "stopbuy":
		ok, err := w.StopBuy(chain)
		return ok, err, true
	}
	return w.bookAction(chain, ticker, r)
}

// buyAPI is the page's /api/buy: POST a BuyReq for a quote. Buying itself goes
// through /api/action ("buy"), like every other action.
func buyAPI(w *Wallet) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		var req BuyReq
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&req) != nil {
			writeJSON(rw, BuyQuote{Error: "Send a quote request."})
			return
		}
		q, err := w.BuyQuote(req)
		if err != nil {
			q.Error = err.Error()
			if !errors.Is(err, errUser) {
				q.Error = "Something went wrong: " + err.Error()
			}
		}
		writeJSON(rw, q)
	}
}

// fmtCash writes cents in full: $1,234.56. (fmtUSD leaves the cents out.)
func fmtCash(cents int64) string { return fmt.Sprintf("%s.%02d", fmtUSD(cents), cents%100) }
