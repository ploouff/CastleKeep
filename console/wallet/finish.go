package wallet

// Trades that happen completely or not at all (separate programs + browser
// wallet), even when an answer gets lost on the way or a program stops in the
// middle.
//
// The exchange:
//   - keeps each offer it made (saved too) until the wallet finishes it, drops
//     it or, on an EVM chain, asks for another. The cash a buy needs is set
//     aside with the offer, so finishing can't fail for lack of it.
//   - checks everything first when the wallet's signature arrives. Then the
//     coins and the cash change together, the file is saved, and only then the
//     answer leaves. Counting the trade for the charts comes last and can't
//     stop it.
//   - gives the same answer to the same request, without doing it twice.
//
// The wallet:
//   - saves the new state before it hands over its secret for the old one
//     (Bitcoin, Litecoin) or its signature (EVM). From then on the trade is
//     "unfinished" until the exchange's answer is in: the wallet keeps asking,
//     starts nothing new on that coin, and says so on the page. An exit is
//     always possible: on Bitcoin and Litecoin the new state is already signed
//     by the exchange, and on an EVM chain the older one still counts.
//   - signs a swap's two sides one after the other, and keeps the second one
//     until it's signed too (exchange/swap.go).
//   - drops an offer it won't finish. On Bitcoin and Litecoin the exchange has
//     then already signed the user's copy, so the wallet hands over its secret
//     for it: published after all, it's swept like any old state.
//   - does the same for buying capacity, for placing an order (Ref) and for
//     the second half of a swap.
//
// What it doesn't change: until the exchange answers, only the exchange knows
// whether it recorded the trade, so a dishonest one could still sit on the
// answer. The user then exits. Test networks only. Not audited.

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"castlekeep-console/basics"
	http "castlekeep-console/nethttp"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/wire"
)

// unfinishedErr: what was asked may have happened. The wallet finds out by
// itself, so it isn't a refusal.
type unfinishedErr struct {
	msg string
	why error
}

func (e unfinishedErr) Error() string   { return e.msg }
func (e unfinishedErr) Unwrap() []error { return []error{basics.ErrUser, e.why} }

func IsUnfinished(err error) bool {
	var u unfinishedErr
	return errors.As(err, &u)
}

func unfinishedTrade(why error) error {
	if basics.Refused(why) {
		return unfinishedErr{fmt.Sprintf("This trade isn't finished. %s Your wallet keeps asking; if it stays like this, request an exit.", basics.Dot(why.Error())), why}
	}
	return unfinishedErr{fmt.Sprintf("The exchange's answer didn't arrive, so this trade isn't finished yet. Your wallet keeps asking and tells you once it is. (%v)", why), why}
}

// AskAgain is the pause before asking a second time (tests shorten it).
var AskAgain = 300 * time.Millisecond

// askTwice asks again straight away if no answer came: usually a connection
// that dropped. Only for requests that are safe to repeat.
func askTwice(ask func() error) error {
	at := time.Now()
	err := ask()
	if basics.Lost(err) && time.Since(at) < 5*time.Second {
		time.Sleep(AskAgain)
		if again := ask(); !tooOften(again) { // (that wouldn't say what became of the first one)
			err = again
		}
	}
	return err
}

// tooOften: a shared server turned the request away without looking at it
// (door/limits.go).
func tooOften(err error) bool {
	var s basics.SaidErr
	return errors.As(err, &s) && s.Code == http.StatusTooManyRequests
}

// ------------------------------------------------------------------ wallet side

// TradeNote is what the wallet writes down once a trade is finished.
type TradeNote struct {
	Kind        string // "now", "fill", "swap-buy", "swap-sell"; "open", "capacity" on an EVM chain
	Side        string `json:",omitempty"`
	Price, Sats int64  `json:",omitempty"`
	Fee         int64  `json:",omitempty"` // in cents
	Order       int    `json:",omitempty"` // a fill's order
	Priced      bool   `json:",omitempty"` // a fill: Cost is what it came to before the fee, in cents,
	Cost        int64  `json:",omitempty"`
	Over        int64  `json:",omitempty"` // and wOrder.Over after it
	With        string `json:",omitempty"` // a swap's other coin
	Late        bool   `json:",omitempty"` // the user was told it isn't finished, so tell them when it is
	Buy         bool   `json:",omitempty"` // the trade of a one-step buy (wallet/buy.go)
}

// cents is what the trade moved, before the fee.
func (n TradeNote) cents() int64 {
	if n.Priced {
		return n.Cost
	}
	return basics.TradeCost(n.Side == "buy", n.Sats, n.Price)
}

// late: the wallet was started again since, so the user hears how it ended.
func (n *TradeNote) late() *TradeNote {
	if n != nil {
		n.Late = true
	}
	return n
}

// EthWait is a state the wallet signed on an EVM chain and sent, without the
// exchange's answer so far. The same signature is sent again until it comes.
type EthWait struct {
	Off  talk.EthStateOffer
	Sig  []byte
	Note TradeNote
	Why  string `json:"-"`
}

// tradeDone writes a finished trade down (w.mu held).
func (w *Wallet) tradeDone(chain string, n TradeNote) {
	t := w.tickerOf(chain)
	switch n.Kind {
	case "now":
		w.noteTrade(chain, n, "Trade now")
		if n.Buy {
			w.buyDone(chain, n.Price, n.Sats, n.cents(), n.Fee)
		} else if n.Late && basics.IsUSD(chain) {
			w.notify(chain, map[string]string{"buy": basics.FmtCoin(n.Sats, t) + " moved into your vault.", "sell": basics.FmtCoin(n.Sats, t) + " moved to the exchange."}[n.Side])
		} else if n.Late {
			w.notify(chain, fmt.Sprintf("Your trade is finished: you %s %s at %s.", map[string]string{"buy": "bought", "sell": "sold"}[n.Side], basics.FmtCoin(n.Sats, t), basics.FmtPrice(n.Price)))
		}
	case "fill":
		if n.With != "" {
			defer w.swapBought() // paid from the dollar vault
		}
		if o := w.Placed[n.Order]; o != nil {
			o.Left -= n.Sats
			if l := w.Placed[o.Link]; l != nil && o.Link != 0 {
				l.over(l.Left, time.Now()) // one of the two fills, never both
			}
			if n.Priced {
				o.Over = n.Over
			}
			if gets := n.cents() - n.Fee; o.Side == "sell" && basics.IsUSD(o.With) && gets > 0 {
				if w.IntoVault == nil {
					w.IntoVault = map[string]int64{}
				}
				w.IntoVault[o.With] += gets // the money goes on into the dollar vault (moveInTick)
			}
			w.noteTrade(chain, n, fmt.Sprintf("order #%d", o.ID))
			w.noteFill(o, talk.FillOffer{OrderID: o.ID, Side: n.Side, Price: n.Price, Sats: n.Sats}) // wallet/notices.go
		}
	case "swap-buy":
		w.noteTrade(chain, n, "swap")
		w.swapBought()
		if n.Buy { // a one-step buy, paid from the dollar vault
			w.buyDone(chain, n.Price, n.Sats, n.cents(), n.Fee)
		}
	case "swap-sell":
		w.noteTrade(chain, n, "swap")
		w.swapSold()
	case "capacity":
		if we := w.EVM[chain]; we != nil && we.Vault != nil {
			we.Vault.CapPending, we.Vault.CapUnsure = false, false
		}
	}
}

// tradeVoid: the vault closed without the trade the wallet was waiting for.
func (w *Wallet) tradeVoid(chain string, n TradeNote) {
	if n.Kind == "open" || n.Kind == "capacity" {
		return
	}
	w.notify(chain, "Your last trade didn't happen: the vault closed before the exchange finished it.")
}

// closedUnfinished: a Bitcoin/Litecoin vault closed while a trade on it was
// unfinished. If the new state is the one published it counts (the exchange
// sees it too, watchOffers); otherwise it never happened. Only once a block has
// what closed the vault: until then something else may close it, and the newest
// state and the splices signed so far may still be needed.
func (w *Wallet) closedUnfinished(chain string, v *WVault) {
	if !v.CloseSure {
		return
	}
	v.Splices = nil
	if v.Wait == nil {
		return
	}
	note := *v.Wait
	v.Wait, v.WaitWhy = nil, ""
	if v.Published == v.Latest() {
		w.tradeDone(chain, note)
		return
	}
	v.log("State #%d never counted: the vault closed first", v.Latest().Index)
	v.States = v.States[:len(v.States)-1]
	w.tradeVoid(chain, note)
}

// ethClosedUnfinished is the same on an EVM chain: the contract says which
// state was paid out.
func (w *Wallet) ethClosedUnfinished(we *WEth, v *WEthVault) {
	cv, err := we.Cv(v).ReadVaultID(v.ID)
	if v.Wait == nil || err != nil || !cv.Closed {
		return
	}
	p := v.Wait
	v.Wait = nil
	if cv.HasBest && cv.BestNonce == int64(p.Off.Nonce) {
		w.tradeDone(we.id, p.Note)
		return
	}
	w.tradeVoid(we.id, p.Note)
}

// ---- the deposit into a Bitcoin or Litecoin vault

// sendDeposit saves a new vault, then sends its deposit: once the coins are
// in the vault, only its keys and the exchange's signatures get them out.
// before is the vault the wallet had until now (nil or closed). If there's
// still something to collect from it, the wallet keeps it as well.
func (w *Wallet) sendDeposit(wc *wChain, before *WVault) error {
	if err := w.SaveSafe(); err != nil { // wallet/catchup.go
		wc.Vault = before
		w.Keep()
		return err
	}
	err := wc.Post(wc.Vault.Fund, func() func() {
		old := wc.Old
		if before != nil && !before.over() {
			wc.Old = append(append([]*WVault(nil), old...), before)
		}
		return func() { wc.Vault, wc.Old = before, old }
	}, w.SaveNow, w.Keep)
	if err == nodes.ErrQuiet {
		return unfinishedErr{fmt.Sprintf("Your deposit is signed, but the %s node didn't answer, so it isn't clear yet whether it was sent. Your wallet sends it again once the node is back.", wc.Cfg.Info.Name), err}
	}
	return err
}

// resendDeposit: the wallet stopped before it sent a new vault's deposit, or
// before it wrote down that it had, or the node has forgotten it.
func (w *Wallet) resendDeposit(wc *wChain) {
	v := wc.Vault
	if v == nil || v.Fund == nil || v.Closed != "" || len(v.States) != 1 {
		return
	}
	for _, in := range v.Fund.TxIn {
		if i := indexCoin(wc.Coins, in.PreviousOutPoint); i >= 0 && !wc.Spent[in.PreviousOutPoint] {
			wc.Learn(v.Fund)
		}
	}
	if wc.C.IsSeen(v.Fund) || wc.C.Height() <= 0 {
		return
	}
	if wc.C.Missed(v.Fund) {
		wc.Vault = nil
		w.notify(wc.ID, fmt.Sprintf("Your deposit of %s didn't go through: another transaction spent those coins first. Nothing was locked.", basics.FmtCoin(v.Gen().VaultAmt, wc.Cfg.Info.Ticker)))
		return
	}
	wc.C.Send(v.Fund)
}

func indexCoin(coins []nodes.UTXO, op wire.OutPoint) int {
	for i, u := range coins {
		if u.Op == op {
			return i
		}
	}
	return -1
}

// ---- buying capacity on Bitcoin and Litecoin

// wSplice is a splice the wallet signed and sent, without the exchange's
// answer so far. The exchange could send it to the chain at any time, so
// until it has (or can't any more) nothing else is signed on this vault,
// except another splice from the same state.
type wSplice struct {
	Gen          *rules.Vgen
	St           *rules.Pstate
	Tx           *wire.MsgTx // without signatures: it's recognised by its number
	Partial, Sig []byte      // the wallet's signature that spends the vault
	Sats         int64
	late         bool
	why          string
	No           bool // the exchange refused it, the last time it was asked
}

type wSpliceRec struct {
	Gen          talk.GenRec
	State        talk.StateRec
	Tx           string
	Partial, Sig []byte `json:",omitempty"`
	Sats         int64
}

func spliceRecs(cs []*wSplice) (out []wSpliceRec) {
	for _, c := range cs {
		out = append(out, wSpliceRec{rules.GenRecOf(c.Gen), rules.StateRecOf(c.St), nodes.TxRec(c.Tx), c.Partial, c.Sig, c.Sats})
	}
	return
}

func (v *WVault) loadSplices(rs []wSpliceRec) error {
	for _, r := range rs {
		g := v.Def.LoadGen(len(v.Gens), r.Gen)
		st, err := v.Def.LoadState(g, r.State)
		if err != nil {
			return err
		}
		tx, err := nodes.TxLoad(r.Tx)
		if err != nil || tx == nil {
			return errors.New("a saved splice can't be read")
		}
		v.Splices = append(v.Splices, &wSplice{Gen: g, St: st, Tx: tx, Partial: r.Partial, Sig: r.Sig, Sats: r.Sats, late: true})
	}
	return nil
}

// spliceSeen takes over a waiting splice that's on the chain (or waiting for
// a block), and forgets one that can't get there any more because a block has
// the exchange's coins in it spent elsewhere. (A coin the node doesn't show
// says nothing while the payment that made it isn't in a block either: that
// payment can come back, and the exchange has what the wallet signed.)
func (w *Wallet) spliceSeen(wc *wChain, v *WVault) bool {
	if len(v.Splices) == 0 || wc.C.Height() == 0 {
		return false
	}
	var live []*wSplice
	for i := len(v.Splices) - 1; i >= 0; i-- { // the newest first: older versions could sign the same transaction twice, once the exchange had forgotten the first
		if wc.C.IsSeen(v.Splices[i].Tx) {
			w.spliceAdopt(wc, v, v.Splices[i])
			return true
		}
	}
	for _, c := range v.Splices {
		theirs := &wire.MsgTx{TxIn: c.Tx.TxIn[1:]}
		if wc.C.Unknown(c.Tx) && wc.C.Overtaken(theirs) && wc.C.Unknown(c.Tx) {
			v.log("The splice for %s of buying capacity can't confirm any more: the exchange's coins in it were spent elsewhere", basics.FmtCoin(c.Sats, wc.Cfg.Info.Ticker))
			continue
		}
		live = append(live, c)
	}
	v.Splices = live
	return false
}

// spliceAdopt makes a splice's vault output and state the newest ones.
func (w *Wallet) spliceAdopt(wc *wChain, v *WVault, c *wSplice) {
	l := v.Latest()
	v.Gens = append(v.Gens, c.Gen)
	v.States = append(v.States, c.St)
	v.SpliceTx, v.SpliceFinished, v.Splices, v.ExitSent = c.Tx, false, nil, false
	amount := basics.FmtCoin(c.Sats, wc.Cfg.Info.Ticker)
	v.log("The exchange is adding %s; secrets for state #%d are swapped once the splice confirms", amount, l.Index)
	if c.late {
		w.addHist(HEntry{Kind: "capacity", Chain: wc.ID, Sats: c.Sats})
		w.notify(wc.ID, fmt.Sprintf("The exchange is adding %s of buying capacity after all. It's yours to use once a block has confirmed it.", amount))
	}
}

// spliceFinish sends the newest waiting splice's signatures (again).
func (w *Wallet) spliceFinish(wc *wChain, v *WVault) error {
	if w.spliceSeen(wc, v) || len(v.Splices) == 0 {
		return nil
	}
	c := v.Splices[len(v.Splices)-1]
	req := talk.CapacityCommitReq{VaultID: v.ID, SpliceSig: c.Sig, ExitSig: c.Gen.ExitSigU, RefundSig: c.Gen.RefundSigU, UserSigE: c.St.UserSigE, SplicePartial: c.Partial}
	err := w.Call("/v1/capacity/commit", req, nil)
	if err == nil {
		w.spliceAdopt(wc, v, c)
		return nil
	}
	c.why, c.No = err.Error(), basics.Refused(err)
	if c.No {
		return unfinishedErr{fmt.Sprintf("Adding buying capacity didn't go through. %s Ask for it again; until then nothing else can be signed on this vault, since the exchange could still use what your wallet signed. You can also settle or request an exit.", basics.Dot(err.Error())), err}
	}
	return unfinishedErr{fmt.Sprintf("The exchange's answer didn't arrive, so it isn't clear yet whether it's adding the buying capacity. Your wallet keeps asking. (%v)", err), err}
}

// spliceStuck finishes what's unfinished, except that a splice the exchange
// clearly refused doesn't stop another splice or a settlement: each spends
// the same vault output, so only one of them can ever confirm.
func (w *Wallet) spliceStuck(chain string, v *WVault) error {
	err := w.finishFirst(chain)
	if err != nil && len(v.Splices) > 0 && basics.Refused(err) {
		return nil
	}
	return err
}

// ---- swaps

// wSwap is a swap that isn't finished. One side is signed, then the other
// (exchange/swap.go says which goes first).
type wSwap struct {
	From, To           string
	Sats, Got          int64
	PriceFrom, PriceTo int64
	Fee                int64             `json:",omitempty"` // in cents (SwapSums, exchange/fee.go)
	Sell               talk.SwapOfferLeg // the exchange's offer for the selling side
	Want               int64             // the wallet's share of From after it
	Buy                talk.SwapOfferLeg // the same for the buying side
	WantBuy            int64             `json:",omitempty"`
	SellFirst          bool              `json:",omitempty"`
	Bought             bool              // the buying side is finished
	Sold               bool              `json:",omitempty"` // the selling side is
	Late               bool              `json:",omitempty"`
	Order              int               `json:",omitempty"` // it's a fill of this order, paid from the dollar vault
	Priced             bool              `json:",omitempty"` // that fill: what the coins cost is as the exchange said,
	Over               int64             `json:",omitempty"` // which leaves this in wOrder.Over
	OneStep            bool              `json:",omitempty"` // it's the trade of a one-step buy (wallet/buy.go)
}

// halfHist puts the history right once only half of a swap with dollars
// happened: a swap's entry says the dollars moved too.
func (w *Wallet) halfHist(s *wSwap) {
	first, side, sats, price := s.From, "sell", s.Sats, s.PriceFrom
	if !s.SellFirst {
		first, side, sats, price = s.To, "buy", s.Got, s.PriceTo
	}
	if basics.IsUSD(first) {
		w.noteTrade(first, TradeNote{Side: side, Price: price, Sats: sats}, "")
		return
	}
	hist, at := w.First().Hist, ""
	if w.main != nil {
		at = w.Key
	}
	for i := len(hist) - 1; i >= 0; i-- {
		if e := &hist[i]; e.At == at && e.Chain == first && e.Kind == side && e.Sats == sats && e.Note == "swap" && basics.IsUSD(e.With) {
			e.Note, e.With = "Trade now", ""
			return
		}
	}
}

// second is the side that's signed last: its coin, the exchange's offer for
// it and the wallet's share after it.
func (s *wSwap) second() (chain string, off talk.SwapOfferLeg, want int64) {
	if s.SellFirst {
		return s.To, s.Buy, s.WantBuy
	}
	return s.From, s.Sell, s.Want
}

// half: the first side is finished.
func (s *wSwap) half() bool { return s.Bought || s.Sold }

// note is what's written down once a side is finished.
func (s *wSwap) note(buy bool) TradeNote {
	fee := s.Fee
	if buy != (basics.IsUSD(s.From)) { // it's on the coin's side, and with two coins on the sale
		fee = 0
	}
	switch {
	case !buy:
		return TradeNote{Kind: "swap-sell", Side: "sell", Price: s.PriceFrom, Sats: s.Sats, Fee: fee, With: s.To}
	case s.Order != 0:
		return TradeNote{Kind: "fill", Side: "buy", Price: s.PriceTo, Sats: s.Got, Fee: fee, With: s.From, Order: s.Order, Priced: s.Priced, Cost: s.Sats/basics.USDCent - fee, Over: s.Over}
	}
	return TradeNote{Kind: "swap-buy", Side: "buy", Price: s.PriceTo, Sats: s.Got, Fee: fee, With: s.From, Buy: s.OneStep}
}

// halfText is what happened if the second side never does.
func (w *Wallet) halfText(s *wSwap) string {
	sold, bought := basics.FmtCoin(s.Sats, w.tickerOf(s.From)), basics.FmtCoin(s.Got, w.tickerOf(s.To))
	switch {
	case !s.SellFirst:
		return fmt.Sprintf("you bought %s with your cash, but the %s wasn't sold.", bought, sold)
	case basics.IsUSD(s.From):
		return fmt.Sprintf("the %s you paid is cash on the exchange now, but the %s wasn't bought.", sold, bought)
	}
	return fmt.Sprintf("you sold %s for cash, but the %s wasn't bought.", sold, bought)
}

func (w *Wallet) swapBought() {
	if s := w.SwapOpen; s != nil {
		if s.Bought = true; s.SellFirst {
			w.swapDone()
		}
	}
}

func (w *Wallet) swapSold() {
	if s := w.SwapOpen; s != nil {
		if s.Sold = true; !s.SellFirst {
			w.swapDone()
		}
	}
}

func (w *Wallet) swapDone() {
	s := w.SwapOpen
	if s.Late && s.Order == 0 && !s.OneStep { // (those say so themselves)
		w.notify(s.From, fmt.Sprintf("Your swap is finished: %s for %s.", basics.FmtCoin(s.Sats, w.tickerOf(s.From)), basics.FmtCoin(s.Got, w.tickerOf(s.To))))
	}
	w.SwapOpen = nil
}

// swapStart signs both sides of a new swap, one after the other. What's left
// to do is kept (and saved along with the first signature), so a swap that
// stops in the middle carries on. (w.mu held.)
func (w *Wallet) swapStart(s *wSwap) error {
	w.SwapOpen = s
	err := w.swapSide(!s.SellFirst)
	if IsUnfinished(err) {
		s.Late = true
		return err
	}
	if err != nil {
		w.SwapOpen = nil // nothing was traded
		w.DropNow(s.To)
		w.DropNow(s.From)
		return err
	}
	return w.swapRest()
}

// swapFinish carries on with a swap that stopped in the middle (w.mu held).
func (w *Wallet) swapFinish() error {
	s := w.SwapOpen
	if s == nil {
		return nil
	}
	last, _, _ := s.second()
	if !s.half() {
		first := s.To
		if s.SellFirst {
			first = s.From
		}
		if err := w.finishVault(first); err != nil {
			return err
		}
		if !s.half() { // the vault closed, or the program stopped, before it was signed
			w.SwapOpen = nil
			return nil
		}
	}
	if err := w.finishVault(last); err != nil { // the second side is signed but not answered
		return err
	}
	if w.SwapOpen == nil {
		return nil
	}
	return w.swapRest()
}

// swapSide signs one side of the swap.
func (w *Wallet) swapSide(buy bool) error {
	s := w.SwapOpen
	if !buy {
		return w.AgreeTo(s.From, s.Sell, s.Want, s.note(false))
	}
	off := s.Buy
	if s.SellFirst && off.UTXO != nil && len(off.UTXO.ExchSigU) == 0 {
		// The exchange kept its signature back until the sale was signed.
		id, err := w.VaultID(s.To)
		if err != nil {
			return err
		}
		var r talk.SwapBuyResp
		if err := w.Call("/v1/swap/buy", talk.SwapBuyReq{Account: w.Account, Chain: s.To, VaultID: id, Index: off.UTXO.Index}, &r); basics.Refused(err) && !tooOften(err) {
			return err
		} else if err != nil {
			return unfinishedErr{fmt.Sprintf("You sold the %s, but the exchange's answer for the %s didn't arrive. Your wallet keeps asking. (%v)", basics.FmtCoin(s.Sats, w.tickerOf(s.From)), basics.FmtCoin(s.Got, w.tickerOf(s.To)), err), err}
		}
		u := *off.UTXO
		u.ExchSigU = r.ExchSigU
		off.UTXO = &u
	}
	return w.AgreeTo(s.To, off, s.WantBuy, s.note(true))
}

// swapRest signs a swap's second side, once the first is finished.
func (w *Wallet) swapRest() error {
	s := w.SwapOpen
	err := w.swapSide(s.SellFirst)
	have, left := "You have the "+basics.FmtCoin(s.Got, w.tickerOf(s.To)), fmt.Sprintf("the %s isn't sold yet", basics.FmtCoin(s.Sats, w.tickerOf(s.From)))
	if s.SellFirst {
		have, left = "You sold the "+basics.FmtCoin(s.Sats, w.tickerOf(s.From)), fmt.Sprintf("the %s isn't bought yet", basics.FmtCoin(s.Got, w.tickerOf(s.To)))
		if basics.IsUSD(s.From) {
			have = "You paid the " + basics.FmtCoin(s.Sats, "USD")
		}
	}
	switch {
	case err == nil || w.SwapOpen == nil:
		return err
	case IsUnfinished(err):
		s.Late = true
		return err
	case isLater(err): // the wallet's file or the server's copy of it (saveSafe)
		s.Late = true
		return unfinishedErr{fmt.Sprintf("%s, but %s. Your wallet tries again by itself. (%v)", have, left, err), err}
	case w.Tower != "" && w.TowerErr != "":
		s.Late = true
		return unfinishedErr{fmt.Sprintf("%s, but %s: that waits for your watchtower, which can't be reached. Your wallet tries again by itself. (%v)", have, left, err), err}
	}
	// It can't be signed, now or later: then it was only a purchase, or a sale.
	w.SwapOpen = nil
	w.halfHist(s)
	last, _, _ := s.second()
	w.DropNow(last)
	msg := fmt.Sprintf("Only half of the swap happened: %s %s", w.halfText(s), basics.Dot(err.Error()))
	if s.Order != 0 {
		msg = fmt.Sprintf("A fill of order #%d stopped halfway: %s %s", s.Order, w.halfText(s), basics.Dot(err.Error()))
	}
	if s.OneStep && s.SellFirst { // (trying again would pay a second time)
		w.buyEnd(s.To, strings.TrimSuffix(msg, "."), false)
	} else if s.Late {
		w.notify(s.From, msg)
	}
	return basics.UserErr("%s", msg)
}

// ---- placing an order

// wAsked is an order the wallet asked for without hearing back.
type wAsked struct {
	Ref, Chain string
	Spec       OrderSpec
	At         int64
}

// AskedFor is how long the wallet looks for such an order at the exchange
// before it says it wasn't placed (seconds): longer than a request can take.
const AskedFor = 60

func (w *Wallet) forgetAsked(ref string) {
	var keep []wAsked
	for _, a := range w.Asked {
		if a.Ref != ref {
			keep = append(keep, a)
		}
	}
	w.Asked = keep
}

// CheckAsked looks in the exchange's book for orders the wallet asked for
// without hearing back (w.mu held).
func (w *Wallet) CheckAsked(now time.Time) {
	for _, a := range append([]wAsked(nil), w.Asked...) {
		var b talk.BookResp
		if w.Call("/v1/book", talk.BookReq{Chain: a.Chain, Account: w.Account}, &b) != nil {
			continue
		}
		found := false
		for _, m := range b.Mine {
			if m.Ref == a.Ref {
				found = true
				o := w.AddOrder(m.ID, a.Chain, a.Spec, m.Status)
				if m.Status == "cancelled" {
					o.over(m.Left, now)
				}
				w.notify(a.Chain, fmt.Sprintf("%s was placed after all: %s %s at %s.", orderName(o), a.Spec.Side, basics.FmtCoin(a.Spec.Sats, w.tickerOf(a.Chain)), basics.FmtPrice(a.Spec.Price)))
			}
		}
		switch {
		case found:
			w.forgetAsked(a.Ref)
		case now.Unix()-a.At > AskedFor:
			w.forgetAsked(a.Ref)
			w.notify(a.Chain, fmt.Sprintf("Your order to %s %s at %s wasn't placed: it never reached the exchange. Place it again if you still want it.",
				a.Spec.Side, basics.FmtCoin(a.Spec.Sats, w.tickerOf(a.Chain)), basics.FmtPrice(a.Spec.Price)))
		}
	}
}

// Finished orders the wallet keeps in its file.
var (
	WOrdersMost = 500 // it clears some out when there are more orders than this
	WOrdersKeep = 300 // the newest finished ones that stay
)

// tidyOrders forgets the wallet's oldest finished orders (what they did stays
// in its history).
func (w *Wallet) tidyOrders() {
	if len(w.Placed) <= WOrdersMost {
		return
	}
	var over []int
	for id, o := range w.Placed {
		if o.Left <= 0 || o.Seen == "cancelled" {
			over = append(over, id)
		}
	}
	sort.Ints(over)
	for i := 0; i < len(over)-WOrdersKeep; i++ {
		delete(w.Placed, over[i])
	}
}

// AddOrder remembers an order the exchange has placed.
func (w *Wallet) AddOrder(id int, chain string, s OrderSpec, seen string) *wOrder {
	if w.Placed == nil {
		w.Placed = map[int]*wOrder{}
	}
	o := &wOrder{ID: id, Chain: chain, Side: s.Side, Price: s.Price, Sats: s.Sats, Left: s.Sats,
		Trigger: s.Trigger, Above: s.Above, Trail: s.Trail, Link: s.Link, Until: s.Until, Seen: seen, With: s.With, Fee: s.Fee}
	w.Placed[id] = o
	w.tidyOrders()
	if p := w.Placed[s.Link]; p != nil && s.Link != 0 {
		p.Link = id
	}
	return o
}
