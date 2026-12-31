package wallet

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
//     (TradeNote.Buy) that ends the buy when it's finished, also when the
//     exchange's answer comes late (wallet/finish.go).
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
// its price out of the cash (exchange/first.go).
//
// Test networks only. Not audited.

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
)

const (
	buyKeep  = 100_000 // a new vault's deposit is this much more than the exchange's fee
	BuyAsks  = 5       // how often it asks for the exchange's coins if its deposit keeps failing
	BuyGas   = 400_000 // EVM: gas for opening a vault and, if needed, leaving it alone
	BuyGasPQ = 900_000 // the same for a quantum-resistant one
)

var (
	buyFor   = 24 * time.Hour  // how long it keeps trying
	BuyRetry = 5 * time.Second // the first pause after a refusal; it doubles, up to 64 times that
)

// WBuy is one coin's one-step buy; saved.
type WBuy struct {
	Sats, Most int64  // how much to buy, and the most to pay per coin
	Lock       int64  `json:",omitempty"` // the deposit for a new vault; 0: one was open
	New        bool   `json:",omitempty"` // a new vault, also with nothing to put in (dollars)
	With       string `json:",omitempty"` // "usd": paid from the dollar vault, not with cash (wallet/dollars.go); a coin: a swap
	Give       int64  `json:",omitempty"` // a swap: how much of With it gives; Sats is about what that buys
	Least      int64  `json:",omitempty"` // and the least it takes for it
	Rate       int64  `json:",omitempty"` // the exchange's fee the user agreed to (exchange/fee.go)
	Add        int64  `json:",omitempty"` // what the exchange has to add; 0: its side held enough
	Locked     bool   `json:",omitempty"` // the deposit has been asked for
	Asks       int    `json:",omitempty"` // how often the exchange's coins have been asked for
	Total      int64  `json:",omitempty"` // what the vault held in all when they were
	At         string // the step it's at: "first", "lock", "add", "buy"
	// First coins from the exchange, paid from the cash (exchange/first.go).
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
	Regular    int    `json:",omitempty"` // which regular buy started it (wallet/regular.go)

	Next  time.Time `json:"-"` // not before this
	fails int
	quiet bool // the button that started it is still waiting, and says how it ends
}

// opens: it needs a new vault.
func (b *WBuy) opens() bool { return b.Lock > 0 || b.New }

// BuyReq asks what buying Sats takes. Most 0 = 1% above the price now.
type BuyReq struct {
	Chain      string
	Sats, Most int64
	With       string // "usd": pay from the dollar vault; "": with cash; a coin: a swap (with Give)
	// A swap: give this much of With, for as much as that buys (Sats and Most
	// aren't used) but at least Least (0 = 1% less than now).
	Give, Least int64

	regular int   // a regular buy's number (wallet/regular.go),
	agreed  int64 // and the fee the user agreed to for it
}

// BuyQuote is what it takes: the page shows it before anything happens.
type BuyQuote struct {
	Chain          string
	Sats           int64
	Price, Most    int64
	Cost, CostMost int64  // cents, at the price now and at the most
	Rate           int64  `json:",omitempty"` // the exchange's fee on the trade, hundredths of a percent (exchange/fee.go)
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

// BuyDeposit is what a new vault gets locked for a fee: the fee comes out of
// the user's share, and buyKeep is left. Rounded up to 0.0001.
func BuyDeposit(fee int64) int64 {
	const step = 10_000
	return (fee + buyKeep + step - 1) / step * step
}

// buyVault is what a one-step buy needs to know about a coin's vault.
type buyVault struct {
	Open       bool   // there is one, and nobody is leaving it
	leaving    string // it's being exited: why the buy can't go on
	fault      string // the exchange broke a rule: the vault only gets an exit
	why        string // not usable yet, and why ("" with block: just a block)
	block      bool
	pending    int64 // the exchange's coins on their way
	user, exch int64
	hold       talk.OrdersHold // what the user's own orders set aside
	unfinished bool            // the last step waits for the exchange's answer
	closing    bool            // the last one's payout needs a block before a new one can open
	closed     string          // how the last one closed
}

// free is what the vault has of the exchange's coins, beside the user's orders.
func (o *buyVault) free() int64 { return max(0, o.exch-o.hold.Buy) }

// buyLook reads the vault and what orders set aside (w.mu held).
func (w *Wallet) buyLook(chain string) buyVault {
	o := w.BuyLookVault(chain)
	var b talk.BookResp
	if o.Open && (!basics.IsUSD(chain) || w.dollarOrders(chain)) && w.Look("/v1/book", talk.BookReq{Chain: chain, Account: w.Account}, &b) == nil && b.Hold != nil {
		o.hold = *b.Hold
	}
	return o
}

func (w *Wallet) BuyLookVault(chain string) buyVault {
	var o buyVault
	if s := w.SwapOpen; s != nil && (s.From == chain || s.To == chain) {
		o.unfinished = true
	}
	if we := w.EVM[chain]; we != nil {
		v := we.Vault
		if v == nil {
			return o
		}
		if v.Closed != "" {
			o.closing, o.closed = we.closing(v), closedHow(v.ExitTx != "", v.Closed == "settled")
			return o
		}
		o.Open, o.fault, o.unfinished = true, v.ExchFault, o.unfinished || v.Wait != nil && len(v.States) > 0
		if v.ExitTx != "" {
			o.leaving = "you requested an exit"
			return o
		}
		if len(v.States) == 0 {
			o.why, o.block = v.opening(), !v.mined && v.OpenWhy == ""
			return o
		}
		if cv, err := we.Cv(v).ReadVaultID(v.ID); err == nil && cv.ExitStart != 0 {
			o.leaving = "the vault is being exited"
			return o
		}
		l := v.Latest()
		o.user, o.exch = l.UserSats, l.ExchSats
		if v.CapPending {
			o.pending, o.block = v.CapSats, true
		}
		return o
	}
	wc := w.Chains[chain]
	if wc == nil || wc.Vault == nil {
		return o
	}
	if wc.Vault.Closed != "" {
		o.closed = closedHow(wc.Vault.ExitSent, wc.Vault.SettleTx != nil)
		return o
	}
	v, l := wc.Vault, wc.Vault.Latest()
	o.Open, o.fault, o.user, o.exch = true, v.ExchFault, l.UserSats, l.ExchSats
	o.unfinished = o.unfinished || v.Wait != nil
	if n := len(v.Splices); n > 0 && !v.Splices[n-1].No { // (one it refused is asked for again)
		o.unfinished = true
	}
	if v.ExitSent {
		o.leaving = "you requested an exit"
	} else if wc.C.IsSeen(v.Gen().ExitTx) {
		o.leaving = "the vault is being exited"
	} else if n, _ := wc.C.Seen(v.Gen().VaultOut.Hash); n == 0 {
		o.block = true
	} else if v.SpliceTx != nil && !v.SpliceFinished {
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
	return fmt.Sprintf("You'd get %s now, and want at least %s.", basics.FmtCoin(e.gets, e.ticker), basics.FmtCoin(e.least, e.ticker))
}
func (e underLeast) Unwrap() error { return basics.ErrUser }

// swapRoom is how much of the exchange's coins a swap asks for: a little more
// than it gets now, since prices move while the coins are on their way.
func swapRoom(sats int64) int64 { return sats + sats/50 }

// BuyQuote says what buying takes now, without doing anything.
func (w *Wallet) BuyQuote(r BuyReq) (BuyQuote, error) {
	q, _, err := w.buyPlan(r)
	return q, err
}

func (w *Wallet) buyPlan(r BuyReq) (BuyQuote, *WBuy, error) {
	q := BuyQuote{Chain: r.Chain, Sats: r.Sats, Most: r.Most}
	var info talk.InfoResp
	if err := w.Look("/v1/info", talk.InfoReq{Chain: r.Chain}, &info); err != nil {
		return q, nil, err
	}
	var cash talk.CashResp
	if err := w.Look("/v1/cashbalance", talk.CashReq{Account: w.Account}, &cash); err != nil {
		return q, nil, err
	}
	rate, err := feeRateOf(info, false)
	if basics.IsUSD(r.Chain) {
		rate = 0
	} else if err != nil {
		return q, nil, err
	}
	swap := r.Give != 0 || r.With != "" && !basics.IsUSD(r.With)
	if swap {
		q.Give = r.Give
		if r.With == "" || r.With == r.Chain || basics.IsUSD(r.With) || basics.IsUSD(r.Chain) {
			return q, nil, basics.UserErr("Pick two different coins to swap.")
		}
		var from talk.InfoResp
		if err := w.Look("/v1/info", talk.InfoReq{Chain: r.With}, &from); err != nil {
			return q, nil, err
		}
		q.Price, q.PriceFrom = info.Price, from.Price
		if q.Price <= 0 || q.PriceFrom <= 0 {
			return q, nil, basics.UserErr("There's no price for this coin yet.")
		}
		if rate, err = feeRateOf(from, false); err != nil {
			return q, nil, err
		}
		r.Give = max(0, r.Give)
		_, r.Sats, _, q.TradeFee = rules.SwapSums(r.With, r.Give, 0, q.PriceFrom, q.Price, rate)
		r.Most = 0
		if q.Sats, q.Least = r.Sats, r.Least; q.Least <= 0 {
			q.Least = r.Sats - r.Sats/100
		}
		if from.Mode == "offline" {
			info.Mode = from.Mode
		}
	} else if r.With != "" && !basics.IsUSD(r.With) || r.With == r.Chain {
		return q, nil, basics.UserErr("Pay with cash, or with the dollars in your vault.")
	}
	if err := rules.WholeCents(r.Chain, r.Sats); err != nil {
		return q, nil, err
	}
	q.Price, q.Rate = info.Price, rate
	if q.Price <= 0 {
		return q, nil, basics.UserErr("There's no price for this coin yet.")
	}
	if basics.IsUSD(r.Chain) {
		if q.Most = q.Price; q.Price != basics.PerDollar {
			return q, nil, basics.UserErr("The exchange has another price for a dollar than a dollar. Refusing.")
		}
	}
	if q.Most == 0 {
		q.Most = basics.RoundPrice(q.Price + q.Price/100)
	}
	if err := basics.PriceOK(q.Most); err != nil {
		return q, nil, err
	}

	w.Mu.Lock()
	defer w.Mu.Unlock()
	t := w.tickerOf(r.Chain)
	if w.EVM[r.Chain] == nil && w.Chains[r.Chain] == nil {
		return q, nil, basics.UserErr("This wallet has no %s.", nodes.ChainName(r.Chain))
	}
	o := w.buyLook(r.Chain)
	// The most it can be: what the exchange can still add, and what the cash pays for.
	least, most := rules.AddRange(r.Chain)
	adds := most
	if info.Spare != nil {
		adds = min(adds, *info.Spare)
	}
	if adds < least {
		adds = 0
	}
	if !basics.IsUSD(r.Chain) && o.Open && o.why == "" && o.user > 0 { // its fee comes out of your share
		adds = min(adds, max(0, o.user-o.hold.Sell)*10_000/rules.CapacityFeeBps)
	}
	has := o.free() + o.pending
	free := max(0, cash.CashCents-cash.Hold)
	cant := "" // why the dollar vault can't pay now
	if r.With != "" {
		from := w.buyLook(r.With)
		free = max(0, from.user-from.hold.Sell) / basics.USDCent
		cant, _ = from.payFrom(w.tickerOf(r.With))
		if swap { // what can be given: what's free there, and what the exchange has room for
			free = max(0, from.user-from.hold.Sell)
			room := has + adds
			if adds > 0 {
				room = room * 50 / 51
			}
			q.Can = min(free, basics.CoinsFor(basics.OrderCost(room, q.Price), q.PriceFrom))
		}
	}
	if !swap {
		q.Can = min(has+adds, basics.CoinsFor(rules.BeforeFee(free, rate), q.Most))
	}

	// A new vault takes coins from the wallet. If it has too few, the exchange
	// sends them first and their price comes out of the cash.
	var room buyRoom
	var roomErr error
	firstOf := func(fee int64) (sats, cents int64) {
		if o.Open || basics.IsUSD(r.Chain) && r.With != "" {
			return 0, 0
		}
		lock := BuyDeposit(fee)
		if basics.IsUSD(r.Chain) {
			lock = 0
		}
		if room, roomErr = w.BuyRoom(r.Chain, lock); roomErr != nil {
			return 0, 0
		}
		return w.firstPlan(r.Chain, room)
	}
	if !swap && r.With == "" && q.Can > 0 { // so Max leaves enough cash for them
		if _, cents := firstOf(rules.AddFee(r.Chain, min(adds, q.Can))); cents > 0 {
			q.Can = min(q.Can, basics.CoinsFor(rules.BeforeFee(free-cents-cents/50-1, rate), q.Most))
			if basics.IsUSD(r.Chain) {
				q.Can = q.Can / basics.USDCent * basics.USDCent
			}
		}
	}

	b := &WBuy{Sats: r.Sats, Most: q.Most, At: "buy", With: r.With, Rate: rate}
	if swap {
		b.Give, b.Least = r.Give, q.Least
	}
	if r.Sats > has {
		b.Add = max(r.Sats-has, least)
		if swap {
			b.Add = max(b.Add, min(swapRoom(r.Sats)-has, adds))
		}
		q.Add, q.Fee, b.At = b.Add, rules.AddFee(r.Chain, b.Add), "add"
		q.Blocks++
	}
	if o.pending > 0 {
		q.Blocks, b.At = q.Blocks+1, "add"
	}
	if !o.Open {
		b.New = true
		if b.Lock = BuyDeposit(q.Fee); basics.IsUSD(r.Chain) {
			we := w.EVM[r.Chain]
			if has, err := we.C.FreeDollars(we.Addr); err == nil {
				b.Lock = nodes.FromWei(has) / basics.USDCent * basics.USDCent // the dollars in the wallet come along
			}
		}
		q.Lock, q.New, b.At = b.Lock, true, "lock"
		q.Blocks++
		if b.First, q.FirstCents = firstOf(q.Fee); b.First > 0 {
			q.First, q.FirstTicker, b.At = b.First, w.tickerOf(talk.FirstCoin(r.Chain)), "first"
			b.FirstRef, b.FirstMost = basics.NewToken()[:24], q.FirstCents+max(q.FirstCents/50, 1)
			q.FirstMost = b.FirstMost
			q.Blocks++
		}
	} else if o.block && o.pending == 0 || o.why != "" {
		q.Blocks++
	}
	if r.Sats > 0 {
		q.Cost, q.CostMost = basics.TradeCost(true, r.Sats, q.Price), basics.TradeCost(true, r.Sats, q.Most)
		if !swap {
			q.TradeFee, q.TradeFeeMost = rules.FeeOf(q.Cost, rate), rules.FeeOf(q.CostMost, rate)
		}
	}
	pays := q.CostMost + q.TradeFeeMost // at most
	switch {
	case swap && r.Sats <= 0 && r.Give > 0:
		return q, nil, basics.UserErr("That's too little to swap.")
	case swap && r.Give <= 0:
		return q, nil, basics.UserErr("Type how much to swap.")
	case r.Sats <= 0 && basics.IsUSD(r.Chain):
		return q, nil, basics.UserErr("Type how much to move.")
	case r.Sats <= 0:
		return q, nil, basics.UserErr("Type how much to buy.")
	case info.Mode == "offline":
		return q, nil, basics.UserErr("The exchange is offline and isn't accepting orders.")
	case o.fault != "":
		return q, nil, basics.UserErr("Not trading: %s Request an exit.", basics.Dot(o.fault))
	case o.leaving != "":
		return q, nil, basics.UserErr("You can buy again once this vault is closed: %s.", o.leaving)
	case o.closing:
		return q, nil, basics.UserErr("Your last vault is still closing: its payout needs a block first.")
	case cant != "":
		return q, nil, basics.UserErr("%s", cant)
	case swap && (b.Add > most || info.Spare != nil && b.Add > *info.Spare):
		if from := w.tickerOf(r.With); q.Can > 0 && b.Add > most {
			return q, nil, basics.UserErr("The exchange adds at most %s at a time, so that's too much at once. Swap at most %s now, and more after that.", basics.FmtCoin(most, t), basics.FmtCoin(q.Can, from))
		} else if q.Can > 0 {
			return q, nil, basics.UserErr("The exchange doesn't have that much %s right now. The most you can swap is %s.", t, basics.FmtCoin(q.Can, from))
		}
		return q, nil, basics.UserErr("The exchange has no %s to swap right now.", t)
	case b.Add > most:
		return q, nil, basics.UserErr("The exchange adds at most %s at a time, so that's too much at once. Buy at most %s now, and more after that.", basics.FmtCoin(most, t), basics.FmtCoin(max(0, q.Can), t))
	case info.Spare != nil && b.Add > *info.Spare:
		if has+adds == 0 {
			return q, nil, basics.UserErr("The exchange has no %s to sell right now.", t)
		}
		return q, nil, basics.UserErr("The exchange doesn't have that much %s right now. The most you can buy is %s.", t, basics.FmtCoin(has+adds, t))
	case o.Open && o.user >= q.Fee && q.Fee > max(0, o.user-o.hold.Sell):
		return q, nil, basics.UserErr(talk.FeeHeld)
	case o.Open && o.user > 0 && q.Fee > o.user:
		return q, nil, basics.UserErr("The exchange's fee (%s) comes out of your share of the vault, and that's %s. %s less, or settle this vault first: the next %s opens a new one.", basics.FmtCoin(q.Fee, t), basics.FmtCoin(o.user, t), map[bool]string{true: "Swap", false: "Buy"}[swap], map[bool]string{true: "swap", false: "buy"}[swap])
	case swap && r.Give > free:
		return q, nil, basics.UserErr("Your vault has %s to give.", basics.FmtCoin(free, w.tickerOf(r.With)))
	case swap && r.Sats < q.Least:
		return q, nil, underLeast{r.Sats, q.Least, t}
	case swap: // (the cash doesn't matter)
	case q.Most < q.Price:
		return q, nil, basics.OverPrice{Price: q.Price, Most: q.Most}
	case r.With != "" && pays > free:
		q.NeedCash = true
		return q, nil, basics.UserErr("That can cost up to %s, and your vault has %s of dollars. Move more in, or buy less.", basics.FmtCash(pays), basics.FmtCash(free))
	case r.With != "": // (the cash doesn't matter)
	case b.First > 0 && pays <= free && pays+b.FirstMost > free:
		q.NeedCash = true
		return q, nil, basics.UserErr("That can cost up to %s, and %s more for the first %s your wallet needs. You have %s of cash free. Add cash or %s less.",
			basics.FmtCash(pays), basics.FmtCash(b.FirstMost), q.FirstTicker, basics.FmtCash(free), map[bool]string{true: "move", false: "buy"}[basics.IsUSD(r.Chain)])
	case basics.IsUSD(r.Chain) && pays > free && cash.Hold > 0:
		q.NeedCash = true
		return q, nil, basics.UserErr("You have %s free on the exchange: your orders in the order book set %s aside.", basics.FmtCash(free), basics.FmtCash(cash.Hold))
	case basics.IsUSD(r.Chain) && pays > free:
		q.NeedCash = true
		return q, nil, basics.UserErr("You have %s on the exchange.", basics.FmtCash(free))
	case pays > free && cash.Hold > 0:
		q.NeedCash = true
		return q, nil, basics.UserErr("That can cost up to %s, and you have %s of cash free: your orders in the order book set %s aside. Cancel one, add cash or buy less.", basics.FmtCash(pays), basics.FmtCash(free), basics.FmtCash(cash.Hold))
	case pays > cash.CashCents:
		q.NeedCash = true
		return q, nil, basics.UserErr("That can cost up to %s, and you have %s of cash on the exchange. Add cash or buy less.", basics.FmtCash(pays), basics.FmtCash(cash.CashCents))
	}
	if b.First > 0 && r.With != "" && b.FirstMost > max(0, cash.CashCents-cash.Hold) { // (the vault it's paid from can't pay for these)
		q.NeedCoins, q.First, q.FirstCents, q.FirstMost, q.FirstTicker = true, 0, 0, 0, ""
		return q, nil, basics.UserErr("%s The exchange can send it, for %s of the cash you have there: add some first.", basics.Dot(room.why(w).Error()), basics.FmtCash(b.FirstMost))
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
	Have, Soon int64 // in the wallet, and waiting for a block (Bitcoin, Litecoin)
	next       int64 // the fees to count on if it has to get coins first: they may go up meanwhile
}

func (r buyRoom) short() int64 { return max(0, r.lock+r.fee-r.Have) }

func (w *Wallet) BuyRoom(chain string, lock int64) (buyRoom, error) {
	r := buyRoom{chain: chain, lock: lock}
	if we := w.EVM[chain]; we != nil {
		gas := nodes.LamportsWei(basics.SolVaultRent + basics.SolKeep) // (Solana)
		if we.C.Dollars {
			gas = nodes.LamportsWei(nodes.SolOpenUSD + basics.SolKeep)
		}
		if we.C.Sol == nil {
			var err error
			if gas, err = w.OpenFee(we, BuyGas); err != nil {
				return r, err
			}
		}
		bal, err := we.C.Free(we.Addr)
		if err != nil {
			return r, basics.UserErr("Couldn't ask the network for your balance. Try again in a moment.")
		}
		r.fee, r.Have = nodes.FromWei(gas)+1, nodes.FromWei(bal)
		if r.next = r.fee; we.C.Sol == nil {
			r.next += r.fee / 4
		}
		return r, nil
	}
	wc, err := w.chain(chain)
	if err != nil {
		return r, err
	}
	vb := int64(nodes.ChildOverheadB + 2*nodes.ChildOutputVB)
	for _, u := range wc.Coins {
		if !wc.Live(u) { // (one that's spent stays on the list)
			continue
		}
		if n, _ := wc.C.Seen(u.Op.Hash); n > 0 {
			r.Have += u.Amt
			vb += nodes.InputVB(wc.ScriptOf(u))
		} else {
			r.Soon += u.Amt
		}
	}
	r.fee = wc.C.FeeFor(vb)
	r.next = wc.C.FeeFor(vb+nodes.ChildInputVB) * 3 / 2
	return r, nil
}

// OpenFee is the most that the network fees can be (in wei) of opening a vault,
// leaving it alone, and leaving the vaults the wallet has on that network
// already (w.mu held).
func (w *Wallet) OpenFee(we *WEth, gas int64) (*big.Int, error) {
	_, maxFee, err := we.C.FeeCaps()
	if err != nil {
		return nil, basics.UserErr("Couldn't ask the network for its fees. Try again in a moment.")
	}
	fee := new(big.Int).Mul(big.NewInt(gas+w.exitGas(we.id)), maxFee)
	return fee.Add(fee, new(big.Int).Mul(we.C.PostingFee(), big.NewInt(4))), nil
}

// roomToLeave refuses a lock that would leave the wallet too little for the
// network fees of getting out again alone (w.mu held). Solana's is in
// nodes/sol_engine.go.
func (w *Wallet) roomToLeave(we *WEth, sats int64, pq bool) error {
	if we.C.Sol != nil {
		return nil
	}
	gas := int64(BuyGas)
	if pq {
		gas = BuyGasPQ
	}
	fee, err := w.OpenFee(we, gas)
	if err != nil {
		return err
	}
	bal, err := we.C.Free(we.Addr)
	if err != nil {
		return basics.UserErr("Couldn't ask the network for your balance. Try again in a moment.")
	}
	r := buyRoom{chain: we.id, lock: sats, fee: nodes.FromWei(fee) + 1, Have: nodes.FromWei(bal)}
	if basics.IsUSD(we.id) {
		r.lock = 0 // (the deposit is dollars; the wallet's coins pay the fees)
	}
	if room := r.Have - r.fee; r.short() > 0 && room > 0 {
		t := w.tickerOf(talk.FirstCoin(we.id))
		return basics.UserErr("You can lock at most %s: up to %s stays in your wallet for network fees, so you can always get out alone.", basics.FmtCoin(room, t), basics.FmtCoin(r.fee, t))
	}
	return r.why(w)
}

// why says what's missing; nil if nothing is.
func (r buyRoom) why(w *Wallet) error {
	t := w.tickerOf(talk.FirstCoin(r.chain))
	switch {
	case r.short() == 0:
		return nil
	case basics.IsUSD(r.chain):
		return basics.UserErr("You need a little test %s in your wallet first, for %s's network fees: up to %s. It holds %s.", t, nodes.EVMName(basics.NetOf(r.chain)), basics.FmtCoin(r.fee, t), basics.FmtCoin(r.Have, t))
	case w.EVM[r.chain] != nil:
		return basics.UserErr("You need a little %s in your wallet first: %s for the vault, and up to %s for network fees. It holds %s.",
			t, basics.FmtCoin(r.lock, t), basics.FmtCoin(r.fee, t), basics.FmtCoin(r.Have, t))
	case r.Have+r.Soon >= r.lock+r.fee:
		return basics.UserErr("Your coins are still waiting for a block. Once they're in, you can buy.")
	}
	return basics.UserErr("You need a little %s in your wallet first: %s for the vault, and about %s for the network fee. It holds %s.",
		t, basics.FmtCoin(r.lock, t), basics.FmtCoin(r.fee, t), basics.FmtCoin(r.Have, t))
}

// buyCoins checks that the wallet can pay a new vault's deposit (w.mu held).
func (w *Wallet) buyCoins(chain string, lock int64) error {
	if basics.IsUSD(chain) {
		lock = 0 // (its deposit is dollars; the wallet's coins pay the fees)
	}
	r, err := w.BuyRoom(chain, lock)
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
	w.Mu.Lock()
	running := w.Buys[chain] != nil && w.Buys[chain].End == ""
	w.Mu.Unlock()
	if running {
		if basics.IsUSD(chain) {
			return "", basics.UserErr("Your last move is still going. Wait for it, or stop it first.")
		}
		return "", basics.UserErr("Your last buy on this coin is still going. Wait for it, or stop it first.")
	}
	if sats <= 0 && r.Give == 0 && (r.With == "" || basics.IsUSD(r.With)) { // (a swap says so itself)
		return "", basics.UserErr("Type how much to %s.", map[bool]string{true: "move", false: "buy"}[basics.IsUSD(chain)])
	}
	_, b, err := w.buyPlan(r)
	if err != nil {
		return "", err
	}
	if b.Regular = r.regular; r.regular > 0 && b.Rate > r.agreed {
		return "", overFee{b.Rate, r.agreed}
	}
	b.Until, b.quiet = time.Now().Add(buyFor).Unix(), true
	w.Mu.Lock()
	if w.Buys == nil {
		w.Buys = map[string]*WBuy{}
	}
	w.Buys[chain] = b
	w.Mu.Unlock()
	err = w.buyStep(chain, b)
	w.Mu.Lock()
	defer w.Mu.Unlock()
	b.quiet = false
	if err != nil && !IsUnfinished(err) {
		delete(w.Buys, chain)
		w.Keep()
		return "", err
	}
	w.Keep()
	t := w.tickerOf(chain)
	first := ""
	if b.FirstGot {
		first = fmt.Sprintf("the exchange sent your first %s for %s", basics.FmtCoin(b.First, w.tickerOf(talk.FirstCoin(chain))), basics.FmtCash(b.FirstCents))
	}
	switch {
	case err != nil:
		return "", err
	case first != "" && b.End == "" && basics.IsUSD(chain):
		return fmt.Sprintf("Moving %s into your vault: %s. The rest happens by itself", basics.FmtCoin(sats, t), first), nil
	case first != "" && b.End == "" && b.Give > 0:
		return fmt.Sprintf("Swapping %s into %s: %s. The rest happens by itself", basics.FmtCoin(b.Give, w.tickerOf(b.With)), t, first), nil
	case first != "" && b.End == "":
		return fmt.Sprintf("Buying %s: %s. The rest happens by itself", basics.FmtCoin(sats, t), first), nil
	case b.End != "":
		delete(w.Buys, chain) // it needed nothing else, so there's nothing left to show
		w.Keep()
		return b.End, nil
	case b.Give > 0 && b.Lock > 0:
		return fmt.Sprintf("Swapping %s into %s: locked %s in a vault. The rest happens by itself", basics.FmtCoin(b.Give, w.tickerOf(b.With)), t, basics.FmtCoin(b.Lock, t)), nil
	case b.Give > 0:
		return fmt.Sprintf("Swapping %s into %s: the exchange is adding its coins. The rest happens by itself", basics.FmtCoin(b.Give, w.tickerOf(b.With)), t), nil
	case basics.IsUSD(chain):
		return fmt.Sprintf("Moving %s into your vault. The rest happens by itself", basics.FmtCoin(sats, t)), nil
	case b.Lock > 0:
		return fmt.Sprintf("Buying %s: locked %s in a vault. The rest happens by itself", basics.FmtCoin(sats, t), basics.FmtCoin(b.Lock, t)), nil
	}
	return fmt.Sprintf("Buying %s: the exchange is adding its coins. The rest happens by itself", basics.FmtCoin(sats, t)), nil
}

// StopBuy stops a one-step buy, or puts away how the last one ended.
func (w *Wallet) StopBuy(chain string) (string, error) {
	w.buyMu.Lock() // (after the step it's in the middle of)
	defer w.buyMu.Unlock()
	w.Mu.Lock()
	defer w.Mu.Unlock()
	b := w.Buys[chain]
	if b == nil {
		return "", basics.UserErr("There's no buy to stop.")
	}
	if b.End == "" && w.buyInFlight(chain) {
		return "", basics.UserErr("The trade is already signed and waits for the exchange's answer, so it can't be stopped any more.")
	}
	if b.End == "" && b.FirstAsked && time.Now().Unix() <= b.Until {
		return "", basics.UserErr("Your first %s are paid for and wait for the exchange's answer, so it can't be stopped yet.", w.tickerOf(talk.FirstCoin(chain)))
	}
	delete(w.Buys, chain)
	w.Keep()
	if b.End != "" {
		return "", nil
	}
	if b.FirstGot && !b.Locked {
		return "Stopped. " + b.firstLeft(w, chain), nil
	}
	if basics.IsUSD(chain) {
		return "Stopped. Your money is still on the exchange", nil
	}
	if b.Locked {
		return "Stopped. Nothing was bought. Your deposit is in your vault: settle to get it back", nil
	}
	return "Stopped. Nothing was bought", nil
}

// buyInFlight: the trade itself is signed, without the exchange's answer (w.mu held).
func (w *Wallet) buyInFlight(chain string) bool {
	if we := w.EVM[chain]; we != nil {
		return we.Vault != nil && we.Vault.Wait != nil && we.Vault.Wait.Note.Buy
	}
	wc := w.Chains[chain]
	return wc != nil && wc.Vault != nil && wc.Vault.Wait != nil && wc.Vault.Wait.Buy
}

// buyEnd writes down how a buy ended and tells the user (w.mu held).
func (w *Wallet) buyEnd(chain, how string, ok bool) {
	b := w.Buys[chain]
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
	b := w.Buys[chain]
	if b == nil {
		return
	}
	if b.FirstGot && !b.Locked {
		what := "Buying " + basics.FmtCoin(b.Sats, w.tickerOf(chain))
		if basics.IsUSD(chain) {
			what = "Moving " + basics.FmtCoin(b.Sats, "USD") + " into your vault"
		} else if b.Give > 0 {
			what = "Swapping into " + w.tickerOf(chain)
		}
		w.buyEnd(chain, what+" stopped: "+why+". "+b.firstLeft(w, chain), false)
		return
	}
	if basics.IsUSD(chain) {
		w.buyEnd(chain, fmt.Sprintf("Moving %s into your vault stopped: %s. The money is still on the exchange", basics.FmtCoin(w.Buys[chain].Sats, "USD"), why), false)
		return
	}
	if b.Give > 0 {
		from := w.tickerOf(b.With)
		w.buyEnd(chain, fmt.Sprintf("Swapping %s into %s stopped: %s. Your %s wasn't touched", basics.FmtCoin(b.Give, from), w.tickerOf(chain), why, from), false)
		return
	}
	w.buyEnd(chain, fmt.Sprintf("Buying %s stopped: %s. Nothing was bought", basics.FmtCoin(w.Buys[chain].Sats, w.tickerOf(chain)), why), false)
}

// firstLeft says where the first coins of a buy that stopped are.
func (b *WBuy) firstLeft(w *Wallet, chain string) string {
	t := w.tickerOf(talk.FirstCoin(chain))
	where := "are in your wallet"
	if !w.firstIn(chain, b) {
		where = "haven't reached your wallet yet"
	}
	return fmt.Sprintf("The %s you paid %s for %s; nothing else was bought", basics.FmtCoin(b.First, t), basics.FmtCash(b.FirstCents), where)
}

// buyDone: the trade is finished (called by tradeDone, w.mu held).
func (w *Wallet) buyDone(chain string, price, sats, cost, fee int64) {
	if basics.IsUSD(chain) {
		w.buyEnd(chain, "Moved "+basics.FmtCoin(sats, "USD")+" into your vault", true)
		return
	}
	if b := w.Buys[chain]; b != nil && b.Give > 0 {
		w.buyEnd(chain, fmt.Sprintf("Swapped %s for %s", basics.FmtCoin(b.Give, w.tickerOf(b.With)), basics.FmtCoin(sats, w.tickerOf(chain))), true)
		return
	}
	how := fmt.Sprintf("Bought %s at %s, for %s", basics.FmtCoin(sats, w.tickerOf(chain)), basics.FmtPrice(price), basics.FmtCash(cost+fee))
	if fee > 0 {
		how += fmt.Sprintf(" with the %s fee", basics.FmtCash(fee))
	}
	w.regularEnded(w.Buys[chain], how, sats, cost+fee)
	w.buyEnd(chain, how, true)
}

// buyOver: the user settled or left the vault while a buy was going on.
func (w *Wallet) buyOver(chain, action string) {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	w.buyStopped(chain, map[string]string{"settle": "you settled the vault", "exit": "you requested an exit"}[action])
}

// BuyTick carries on with every coin's one-step buy. It runs after each of the
// wallet's ticks, without the wallet's lock: the steps take it themselves.
func (w *Wallet) BuyTick() {
	if !w.buyMu.TryLock() {
		return // the button, or another tick, is at it
	}
	defer w.buyMu.Unlock()
	w.Mu.Lock()
	var chains []string
	for chain, b := range w.Buys {
		if b.End == "" && time.Now().After(b.Next) && (w.EVM[chain] != nil || w.Chains[chain] != nil) {
			chains = append(chains, chain)
		}
	}
	w.Mu.Unlock()
	for _, chain := range chains {
		w.Mu.Lock()
		b := w.Buys[chain]
		w.Mu.Unlock()
		err := w.buyStep(chain, b)
		w.Mu.Lock()
		var over basics.OverPrice
		var under underLeast
		var fee overFee
		switch {
		case err == nil:
			b.fails = 0
		case IsUnfinished(err):
			b.Why = "The exchange's answer hasn't arrived yet. Your wallet keeps asking."
		case errors.As(err, &fee):
			w.buyStopped(chain, fmt.Sprintf("the exchange's fee is %s now, and it was %s when you agreed", basics.FmtRate(fee.now), basics.FmtRate(fee.agreed)))
		case errors.As(err, &over):
			b.Why, b.Next = over.Error()+" It buys once the price is back.", time.Now().Add(BuyRetry)
		case errors.As(err, &under):
			b.Why, b.Next = under.Error()+" It swaps once the prices are back.", time.Now().Add(BuyRetry)
		default:
			b.Why = basics.Dot(strings.TrimPrefix(err.Error(), "The exchange said: ")) + " Your wallet tries again."
			b.Next = time.Now().Add(BuyRetry << min(b.fails, 6))
			b.fails++
		}
		w.Keep()
		w.Mu.Unlock()
	}
}

// buyPick picks the next step, and writes it down before it's asked for.
func (w *Wallet) buyPick(chain string, b *WBuy) (string, error) {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	do := w.BuyNext(chain, b)
	if do == "" {
		return "", nil
	}
	switch do {
	case "lock":
		b.Locked = true
	case "add":
		o := w.buyLook(chain)
		least, _ := rules.AddRange(chain)
		if b.Total = o.user + o.exch; b.Give > 0 {
			b.Add = max(b.Add, b.Sats-o.free(), least)
		} else {
			b.Add = max(b.Sats-o.free(), least)
		}
		b.Asks++
	}
	b.At = do
	return do, w.SaveNow()
}

// buyStep does the next step if it's time for it (w.buyMu held).
func (w *Wallet) buyStep(chain string, b *WBuy) error {
	do, err := w.buyPick(chain, b)
	if do == "" || err != nil {
		return err
	}
	switch do {
	case "first":
		return w.firstGet(chain, b)
	case "lock":
		var err error
		if basics.IsUSD(chain) && b.Lock > 0 { // (the dollars in the wallet come along: some may have left since)
			w.Mu.Lock()
			we := w.EVM[chain]
			if has, err := we.C.FreeDollars(we.Addr); err == nil {
				b.Lock = min(b.Lock, nodes.FromWei(has)/basics.USDCent*basics.USDCent)
			}
			w.Mu.Unlock()
		}
		if nodes.IsEVM(chain) {
			err = w.EthOpen(chain, b.Lock, false)
		} else {
			err = w.Open(chain, b.Lock)
		}
		if err == nil || IsUnfinished(err) {
			if b.Lock > 0 {
				w.NoteEvent("lock", chain, b.Lock, 0)
			}
			w.buySay(b, "", true)
		} else if b.First > 0 {
			// The user agreed a while ago, so a refusal now is tried again. (The
			// first look at the vault says whether a deposit went out after all.)
			w.Mu.Lock()
			b.Locked = !w.noVault(chain) && w.BuyLookVault(chain).Open
			w.Mu.Unlock()
		}
		return err
	case "add":
		err := w.Capacity(chain, b.Add)
		if err == nil {
			if !basics.IsUSD(chain) {
				w.NoteEvent("capacity", chain, b.Add, 0)
			}
			w.buySay(b, "", true)
		} else if !IsUnfinished(err) {
			w.Mu.Lock()
			b.Asks-- // it said no, so there's nothing on its way
			w.Mu.Unlock()
		}
		return err
	}
	if b.Give > 0 {
		var from, to talk.InfoResp
		if w.Look("/v1/info", talk.InfoReq{Chain: b.With}, &from) == nil && w.Look("/v1/info", talk.InfoReq{Chain: chain}, &to) == nil && from.Price > 0 && to.Price > 0 {
			_, gets, _, _ := rules.SwapSums(b.With, b.Give, 0, from.Price, to.Price, min(b.Rate, max(0, from.Fee)))
			if gets < b.Least {
				return underLeast{gets, b.Least, w.tickerOf(chain)}
			}
			w.Mu.Lock()
			o := w.buyLook(chain)
			more := gets > o.free() && !w.buyInFlight(chain)
			if more { // the prices moved: it gets more than the exchange has in there
				b.Sats, b.Add, b.Total = gets, swapRoom(gets)-o.free(), 0
			}
			w.Mu.Unlock()
			if more {
				return nil // the next look asks for the rest
			}
		}
		return w.swapFor(b.With, chain, b.Give, 0, 0, b.Least, b.Rate)
	}
	var info talk.InfoResp // looked at first, so a price that's too high doesn't ask for an offer each time
	if err := w.Look("/v1/info", talk.InfoReq{Chain: chain}, &info); err == nil && info.Price > b.Most {
		return basics.OverPrice{Price: info.Price, Most: b.Most}
	}
	if b.With != "" {
		return w.swapFor(b.With, chain, 0, b.Sats, b.Most, 0, b.Rate)
	}
	return w.orderAt(chain, "buy", b.Sats, b.Most, b.Rate, true)
}

func (w *Wallet) buySay(b *WBuy, why string, block bool) {
	w.Mu.Lock()
	b.Why, b.Block = why, block
	w.Mu.Unlock()
}

// BuyNext is the step to do now: "lock", "add", "buy", or "" to wait (b says
// for what) or because it ended. (w.mu held.)
func (w *Wallet) BuyNext(chain string, b *WBuy) string {
	if b.End != "" {
		return ""
	}
	o := w.buyLook(chain)
	inFlight := w.buyInFlight(chain)
	switch {
	case !o.Open && b.opens() && !b.Locked && b.First > 0 && !b.FirstGot:
		if !b.FirstAsked && time.Now().Unix() > b.Until {
			w.buyStopped(chain, "it took more than "+nodes.DurText(int64(buyFor/time.Second)))
			return ""
		}
		return "first"
	case !o.Open && b.opens() && !b.Locked && b.First > 0:
		if time.Now().Unix() > b.Until {
			w.buyStopped(chain, "it took more than "+nodes.DurText(int64(buyFor/time.Second)))
			return ""
		}
		if b.Why, b.Block = w.firstWait(chain, b); b.Why == "" && !b.Block {
			return "lock"
		}
		return ""
	case !o.Open && b.opens() && !b.Locked:
		return "lock"
	case !o.Open && b.opens() && w.noVault(chain):
		w.buyStopped(chain, "the deposit for the vault didn't go through")
		return ""
	case !o.Open:
		w.buyStopped(chain, o.closed)
		return ""
	case o.leaving != "":
		w.buyStopped(chain, o.leaving)
		return ""
	case o.fault != "":
		w.buyStopped(chain, "there's a problem with the vault ("+o.fault+")")
		return ""
	case !inFlight && time.Now().Unix() > b.Until:
		w.buyStopped(chain, "it took more than "+nodes.DurText(int64(buyFor/time.Second)))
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
			from := w.BuyLookVault(b.With)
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
	case b.Asks >= BuyAsks:
		w.buyStopped(chain, "the exchange's deposit into the vault kept failing")
		return ""
	}
	return "add"
}

// ------------------------------------------------------------------ the page

// BuyView is the coin's one-step buy for the page, nil if there is none (w.mu held).
func (w *Wallet) BuyView(chain string) *talk.BuyView {
	b := w.Buys[chain]
	if b == nil {
		return nil
	}
	t := w.tickerOf(chain)
	out := &talk.BuyView{With: b.With, Give: b.Give, Least: b.Least, Sats: b.Sats, Most: b.Most, Why: b.Why, Block: b.Block, End: b.End, OK: b.OK, Until: b.Until}
	order := map[string]int{"first": 0, "lock": 1, "add": 2, "buy": 3}
	step := func(at, text string) {
		state := "next"
		if n := order[at] - order[b.At]; n < 0 || b.OK {
			state = "done"
		} else if n == 0 && b.End == "" {
			state = "now"
		}
		out.Steps = append(out.Steps, talk.BuyStep{Text: text, State: state})
	}
	if b.First > 0 {
		cost := "up to " + basics.FmtCash(b.FirstMost)
		if b.FirstGot {
			cost = basics.FmtCash(b.FirstCents)
		}
		step("first", fmt.Sprintf("Get %s to start with, for %s of your cash", basics.FmtCoin(b.First, w.tickerOf(talk.FirstCoin(chain))), cost))
	}
	if basics.IsUSD(chain) {
		if b.Lock > 0 {
			step("lock", "Open a vault with the "+basics.FmtCoin(b.Lock, t)+" in your wallet")
		} else if b.New {
			step("lock", "Open a vault")
		}
		if b.Add > 0 {
			step("add", "The exchange puts "+basics.FmtCoin(b.Add, t)+" in")
		}
		step("buy", "Both sign it over to you")
		return out
	}
	if b.Lock > 0 {
		step("lock", "Lock "+basics.FmtCoin(b.Lock, t)+" in a new vault")
	}
	if b.Add > 0 {
		step("add", fmt.Sprintf("The exchange adds %s (fee %s)", basics.FmtCoin(b.Add, t), basics.FmtCoin(rules.CapacityFee(b.Add), t)))
	}
	if b.Give > 0 {
		step("buy", fmt.Sprintf("Swap %s for at least %s", basics.FmtCoin(b.Give, w.tickerOf(b.With)), basics.FmtCoin(b.Least, t)))
		return out
	}
	step("buy", fmt.Sprintf("Buy %s at %s or less", basics.FmtCoin(b.Sats, t), basics.FmtPrice(b.Most)))
	return out
}

// buyAction handles the page's "buy" and "stopbuy" actions, then the order
// book's (bookAction).
func (w *Wallet) buyAction(chain, ticker string, r talk.ActionReq) (string, error, bool) {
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
	return w.BookAction(chain, ticker, r)
}

// BuyAPI is the page's /api/buy: POST a BuyReq for a quote. Buying itself goes
// through /api/action ("buy"), like every other action.
func BuyAPI(w *Wallet) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		var req BuyReq
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&req) != nil {
			door.WriteJSON(rw, BuyQuote{Error: "Send a quote request."})
			return
		}
		q, err := w.BuyQuote(req)
		if err != nil {
			q.Error = err.Error()
			if !errors.Is(err, basics.ErrUser) {
				q.Error = "Something went wrong: " + err.Error()
			}
		}
		door.WriteJSON(rw, q)
	}
}
