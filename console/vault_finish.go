package main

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
//     until it's signed too (vault_swap.go).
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
	http "castlekeep-console/nethttp"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/btcsuite/btcd/wire"
)

// safeProto says a wallet takes the exchange's signature on an EVM chain with
// the answer to its own (never before), and the exchange's part of a splice
// once it has signed itself. An older one is asked to update.
const safeProto = 2

// swapProto says a wallet can sign a swap's selling side first (vault_swap.go).
const swapProto = 3

// centProto says a wallet rounds a trade's cents the way the exchange does
// (tradeCost), and checks what it says a fill comes to.
const centProto = 4

const oldWallet = "This wallet is older than the exchange. Reload the page, or update your wallet or the extension, and try again."

const noCapacity = "No buying capacity is being added."

// capacityFailed is the exchange's answer when its deposit didn't make it.
const capacityFailed = "The exchange's deposit failed."

// capacityWaits is its answer while the deposit waits for a block.
const capacityWaits = "The exchange's deposit hasn't confirmed yet."

// alreadyOpen is its answer when asked to register a vault it knows.
const alreadyOpen = "This vault is already registered."

// ------------------------------------------------------------------ answers

// saidErr is an answer other than yes, with its HTTP status.
type saidErr struct {
	code int
	error
}

func (e saidErr) Unwrap() error { return e.error }

// lostErr is a request without an answer: it may or may not have been carried out.
type lostErr struct{ error }

func (e lostErr) Unwrap() error { return e.error }

// refused says whether the other program clearly said no, so what was asked
// didn't happen. No answer isn't a no, and nor is a web server's "try later".
func refused(err error) bool {
	var s saidErr
	return errors.As(err, &s) && s.code >= 400 && s.code < 500
}

// lost says whether no answer came.
func lost(err error) bool {
	var l lostErr
	var s saidErr
	return errors.As(err, &l) || errors.As(err, &s) && s.code >= 500
}

// unfinishedErr: what was asked may have happened. The wallet finds out by
// itself, so it isn't a refusal.
type unfinishedErr struct {
	msg string
	why error
}

func (e unfinishedErr) Error() string   { return e.msg }
func (e unfinishedErr) Unwrap() []error { return []error{errUser, e.why} }

func isUnfinished(err error) bool {
	var u unfinishedErr
	return errors.As(err, &u)
}

func unfinishedTrade(why error) error {
	if refused(why) {
		return unfinishedErr{fmt.Sprintf("This trade isn't finished. %s Your wallet keeps asking; if it stays like this, request an exit.", dot(why.Error())), why}
	}
	return unfinishedErr{fmt.Sprintf("The exchange's answer didn't arrive, so this trade isn't finished yet. Your wallet keeps asking and tells you once it is. (%v)", why), why}
}

// dot ends a sentence that may already have ended.
func dot(s string) string {
	if strings.HasSuffix(s, ".") {
		return s
	}
	return s + "."
}

// askAgain is the pause before asking a second time (tests shorten it).
var askAgain = 300 * time.Millisecond

// askTwice asks again straight away if no answer came: usually a connection
// that dropped. Only for requests that are safe to repeat.
func askTwice(ask func() error) error {
	at := time.Now()
	err := ask()
	if lost(err) && time.Since(at) < 5*time.Second {
		time.Sleep(askAgain)
		if again := ask(); !tooOften(again) { // (that wouldn't say what became of the first one)
			err = again
		}
	}
	return err
}

// tooOften: a shared server turned the request away without looking at it
// (app_limits.go).
func tooOften(err error) bool {
	var s saidErr
	return errors.As(err, &s) && s.code == http.StatusTooManyRequests
}

// lastOfGen is the last state of generation g, nil if it has none.
func lastOfGen(states []*pstate, g int) *pstate {
	for i := len(states) - 1; i >= 0; i-- {
		if states[i].Gen == g {
			return states[i]
		}
	}
	return nil
}

// ------------------------------------------------------------------ exchange side

// paysSide: the user pays cash on this side of a trade.
func paysSide(side string) bool { return side == "buy" || side == "fill-buy" || side == "swap-buy" }

// vaultKey names a vault on any chain.
func vaultKey(chain, id string) string { return chain + "/" + id }

// cashHeld is the cash an account's unfinished buys need, except on the vault
// skip; without fills, the order book's own count (cashReserved) has those.
func (x *Exchange) cashHeld(account, skip string, fills bool) (cents int64) {
	for _, v := range x.vaults {
		if p := v.pend; p != nil && p.kind == "order" && p.after == "" && v.account == account && paysSide(p.side) && (fills || p.leg == nil) && vaultKey(v.chain, v.id) != skip {
			cents += p.cost
		}
	}
	for chain, xe := range x.evm {
		for id, v := range xe.vaults {
			if p := v.pend; p != nil && p.kind == "order" && p.after == "" && v.account == account && paysSide(p.side) && (fills || p.leg == nil) && vaultKey(chain, id) != skip {
				cents += p.cost
			}
		}
	}
	return
}

// feeHeld: the fee for buying capacity would come out of coins the user's
// orders have set aside.
const feeHeld = "The fee comes out of your share of the vault, and your orders in the order book need all of that. Cancel an order first."

// canPay checks, before an offer to buy is made on a vault, that the account
// has the cash for it beside what its other unfinished buys need. A fill's
// cash was set aside with its order; any other trade leaves alone what the
// account's orders have set aside.
func (x *Exchange) canPay(account, vault string, cost int64, fill bool) error {
	held, orders := x.cashHeld(account, vault, true), int64(0)
	if !fill {
		orders = x.cashReserved(account)
		held = x.cashHeld(account, vault, false)
	}
	switch free := x.cash[account] - held - orders; {
	case cost <= free:
		return nil
	case orders > 0:
		return userErr("That costs %s and you have %s of cash free: your orders in the order book set %s aside. Cancel one, add cash or buy less.", fmtUSD(cost), fmtUSD(max(0, free)), fmtUSD(orders))
	case held > 0:
		return userErr("That costs %s and you have %s of cash free (%s is set aside for a trade that isn't finished yet).", fmtUSD(cost), fmtUSD(max(0, free)), fmtUSD(held))
	}
	return userErr("That costs %s and you have %s in cash.", fmtUSD(cost), fmtUSD(x.cash[account]))
}

// tradeCash moves a recorded trade's cash (the fee is in it) and ticks off the
// fill it was for.
func (x *Exchange) tradeCash(account, chain, side string, cost, fee int64, leg *fillLeg) {
	if paysSide(side) {
		cost = -cost
	}
	x.cashMove(account, cost)
	x.statFee(chain, fee)
	if leg != nil {
		leg.done = true
	}
}

// recordTrade makes a pending Bitcoin/Litecoin trade the vault's newest
// state, with its cash. Nothing in it can be refused any more.
func (x *Exchange) recordTrade(v *xVault, p *xPending) {
	was := v.latest().UserSats
	v.states = append(v.states, p.st)
	v.pend = nil
	x.tradeCash(v.account, v.chain, p.side, p.cost, p.fee, p.leg)
	x.saleSigned(p.sale)
	v.log("State #%d signed: %s", p.st.Index, p.st.Label)
	if p.leg == nil { // (a fill from the book was counted when it matched)
		x.candleTrade(v.chain, p.st.UserSats-was)
	}
}

// couldntSave: the trade is recorded but isn't in the file, so the wallet
// doesn't get the answer yet. It asks again.
func couldntSave() error {
	return userErr("The exchange couldn't save the trade yet, so it hasn't answered it.")
}

// committed is the answer to a wallet's commit, the first time and any other.
func (x *Exchange) committed(v *xVault, prev *pstate, r CommitReq) (CommitResp, error) {
	prev.uSecret, prev.revoked = r.USecretPrev, true
	if last := v.latest(); last.userSigE == nil && v.def.statePath(v.gens[last.Gen]).userOK(last.etx, r.UserSigE) {
		last.userSigE = r.UserSigE
	}
	if x.saveNow() != nil {
		return CommitResp{}, couldntSave()
	}
	return CommitResp{RSecretPrev: prev.rSecret, CashCents: x.cash[v.account]}, nil
}

// ethRecord makes a signed EVM state the vault's newest, with its cash.
func (x *Exchange) ethRecord(xe *xEth, id string, v *xEthVault, p *xEthPend) {
	var was int64
	if len(v.states) > 0 {
		was = v.latest().UserSats
	}
	v.states = append(v.states, p.st)
	v.pend = nil
	if p.kind == "order" {
		x.tradeCash(v.account, xe.id, p.side, p.cost, p.fee, p.leg)
		x.saleSigned(p.sale)
	}
	v.log("State #%d signed: %s", p.st.Index, p.st.Label)
	if p.kind == "order" && p.leg == nil {
		x.candleTrade(xe.id, p.st.UserSats-was)
	}
}

func (x *Exchange) ethCommitted(v *xEthVault) (EthCommitResp, error) {
	if x.saveNow() != nil {
		return EthCommitResp{}, couldntSave()
	}
	return EthCommitResp{x.maybeTamper(v.latest().exchSig), x.cash[v.account]}, nil
}

// offer is the pending state as the wallet is asked to sign it.
func (p *xEthPend) offer(vault string) EthStateOffer {
	return EthStateOffer{vault, p.st.Index, p.st.Label, p.st.UserSats, p.st.ExchSats, 0, ""}
}

// droppedMost is how many offers a wallet can give up on in one vault output.
const droppedMost = 1000

// freeToOffer: no offer is waiting on the vault. The exchange signs the
// user's copy of a state when it offers it, so there's only ever one out.
func (v *xVault) freeToOffer() error {
	if v.settleOnly() {
		return userErr(putBackOnly)
	}
	if v.pend != nil && v.pend.kind == "order" {
		return userErr("An earlier offer on this vault was neither finished nor dropped. Your wallet does that by itself; if this doesn't go away, update the wallet, or settle this vault and open a new one.")
	}
	if len(v.dropped) >= droppedMost {
		return userErr("Too many offers on this vault were never finished. Settle it and open a new one.")
	}
	return nil
}

// drop gives up on a vault's pending offer.
func (x *Exchange) drop(r DropReq) (empty, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if isEVM(r.Chain) {
		_, v, err := x.ethVault(r.Chain, r.VaultID)
		if err == nil && v.pend != nil && v.pend.kind == "order" {
			v.pend = nil // the exchange hadn't signed it
		}
		return empty{}, err
	}
	v, _, err := x.vault(r.VaultID)
	if err != nil {
		return empty{}, err
	}
	if p := v.pend; p != nil && p.kind == "order" && secretMatches(r.USecret, p.st.uHash) {
		p.st.uSecret, p.st.revoked = r.USecret, true
		v.dropped, v.pend = append(v.dropped, p.st), nil
	}
	return empty{}, x.saveNow()
}

// watchOffers looks, during an exit, for a state the wallet published without
// ever finishing it, once a block has it (one that only waits can still be
// replaced by the state before it, which would leave the user the coins and
// the cash). The pending one then counts as if it had been finished, cash and
// all. A dropped one is an old state: the exchange has its secret, so watch
// sweeps the user's share of it.
func (x *Exchange) watchOffers(v *xVault, gen int, c *chainConn) {
	if p := v.pend; p != nil && p.kind == "order" && p.st.Gen == gen && c.confs(p.st.utx) > 0 {
		x.recordTrade(v, p)
	}
	for i, s := range v.dropped {
		if s.Gen == gen && c.confs(s.utx) > 0 {
			v.states = append(v.states, s)
			v.dropped = append(v.dropped[:i:i], v.dropped[i+1:]...)
			return
		}
	}
}

// promisedCoins are the exchange's coins in other vaults' splices offered in
// the last minute, so two wallets asking at once don't get the same ones.
func (x *Exchange) promisedCoins(but *xVault) map[wire.OutPoint]bool {
	out := map[wire.OutPoint]bool{}
	for _, v := range x.vaults {
		if p := v.pend; v != but && p != nil && p.kind == "splice" && time.Since(p.at) < time.Minute {
			for _, in := range p.splice.TxIn[1:] {
				out[in.PreviousOutPoint] = true
			}
		}
	}
	return out
}

// Pending offers in the exchange's file.
type xPendRec struct {
	Side       string
	Sats, Cost int64
	State      stateRec
	Leg        int    `json:",omitempty"` // which of the coin's order book fills it's for, from 1
	After      string `json:",omitempty"`
	Fee        int64  `json:",omitempty"`
	Sale       string `json:",omitempty"`
}

type xEthPendRec struct {
	Kind, Side string
	Cost       int64
	State      *ethStateRec `json:",omitempty"`
	Leg        int          `json:",omitempty"`
	After      string       `json:",omitempty"`
	Fee        int64        `json:",omitempty"`
	Sale       string       `json:",omitempty"`
}

func (x *Exchange) legNo(chain string, leg *fillLeg) int {
	if b := x.books[chain]; b != nil && leg != nil {
		for i, l := range b.legs {
			if l == leg {
				return i + 1
			}
		}
	}
	return 0
}

func legAt(legs []*fillLeg, n int) *fillLeg {
	if n < 1 || n > len(legs) {
		return nil
	}
	return legs[n-1]
}

func (x *Exchange) pendRecord(v *xVault) *xPendRec {
	p := v.pend
	if p == nil || p.kind != "order" { // a splice isn't saved: its nonces never are (vault_btc_musig.go)
		return nil
	}
	return &xPendRec{p.side, p.sats, p.cost, stateRecOf(p.st), x.legNo(v.chain, p.leg), p.after, p.fee, p.sale}
}

func droppedRecs(ss []*pstate) (out []stateRec) {
	for _, s := range ss {
		out = append(out, stateRecOf(s))
	}
	return
}

func (v *xVault) loadOffers(p *xPendRec, dropped []stateRec) error {
	load := func(sr stateRec) (*pstate, error) {
		if sr.Gen < 0 || sr.Gen >= len(v.gens) {
			return nil, errors.New("a saved offer points at a missing generation")
		}
		return v.def.loadState(v.gens[sr.Gen], sr)
	}
	if p != nil {
		st, err := load(p.State)
		if err != nil {
			return err
		}
		v.pend = &xPending{kind: "order", side: p.Side, sats: p.Sats, cost: p.Cost, fee: p.Fee, st: st, after: p.After, sale: p.Sale}
	}
	for _, sr := range dropped {
		st, err := load(sr)
		if err != nil {
			return err
		}
		v.dropped = append(v.dropped, st)
	}
	return nil
}

func (x *Exchange) ethPendRecord(chain string, v *xEthVault) *xEthPendRec {
	p := v.pend
	if p == nil {
		return nil
	}
	r := &xEthPendRec{Kind: p.kind, Side: p.side, Cost: p.cost, Leg: x.legNo(chain, p.leg), After: p.after, Fee: p.fee, Sale: p.sale}
	if p.st != nil {
		st := ethStateRecOf(p.st)
		r.State = &st
	}
	return r
}

func (r *xEthPendRec) load() *xEthPend {
	if r == nil {
		return nil
	}
	p := &xEthPend{kind: r.Kind, side: r.Side, cost: r.Cost, fee: r.Fee, after: r.After, sale: r.Sale}
	if r.State != nil {
		p.st = r.State.load()
	}
	return p
}

// ------------------------------------------------------------------ wallet side

// tradeNote is what the wallet writes down once a trade is finished.
type tradeNote struct {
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
	Buy         bool   `json:",omitempty"` // the trade of a one-step buy (wallet_buy.go)
}

// cents is what the trade moved, before the fee.
func (n tradeNote) cents() int64 {
	if n.Priced {
		return n.Cost
	}
	return tradeCost(n.Side == "buy", n.Sats, n.Price)
}

// late: the wallet was started again since, so the user hears how it ended.
func (n *tradeNote) late() *tradeNote {
	if n != nil {
		n.Late = true
	}
	return n
}

// ethWait is a state the wallet signed on an EVM chain and sent, without the
// exchange's answer so far. The same signature is sent again until it comes.
type ethWait struct {
	Off  EthStateOffer
	Sig  []byte
	Note tradeNote
	why  string
}

// tradeDone writes a finished trade down (w.mu held).
func (w *Wallet) tradeDone(chain string, n tradeNote) {
	t := w.tickerOf(chain)
	switch n.Kind {
	case "now":
		w.noteTrade(chain, n, "Trade now")
		if n.Buy {
			w.buyDone(chain, n.Price, n.Sats, n.cents(), n.Fee)
		} else if n.Late && isUSD(chain) {
			w.notify(chain, map[string]string{"buy": fmtCoin(n.Sats, t) + " moved into your vault.", "sell": fmtCoin(n.Sats, t) + " moved to the exchange."}[n.Side])
		} else if n.Late {
			w.notify(chain, fmt.Sprintf("Your trade is finished: you %s %s at %s.", map[string]string{"buy": "bought", "sell": "sold"}[n.Side], fmtCoin(n.Sats, t), fmtPrice(n.Price)))
		}
	case "fill":
		if n.With != "" {
			defer w.swapBought() // paid from the dollar vault
		}
		if o := w.orders[n.Order]; o != nil {
			o.Left -= n.Sats
			if l := w.orders[o.Link]; l != nil && o.Link != 0 {
				l.over(l.Left, time.Now()) // one of the two fills, never both
			}
			if n.Priced {
				o.Over = n.Over
			}
			if gets := n.cents() - n.Fee; o.Side == "sell" && isUSD(o.With) && gets > 0 {
				if w.intoVault == nil {
					w.intoVault = map[string]int64{}
				}
				w.intoVault[o.With] += gets // the money goes on into the dollar vault (moveInTick)
			}
			w.noteTrade(chain, n, fmt.Sprintf("order #%d", o.ID))
			w.noteFill(o, FillOffer{OrderID: o.ID, Side: n.Side, Price: n.Price, Sats: n.Sats}) // wallet_notices.go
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
		if we := w.evm[chain]; we != nil && we.vault != nil {
			we.vault.capPending, we.vault.capUnsure = false, false
		}
	}
}

// tradeVoid: the vault closed without the trade the wallet was waiting for.
func (w *Wallet) tradeVoid(chain string, n tradeNote) {
	if n.Kind == "open" || n.Kind == "capacity" {
		return
	}
	w.notify(chain, "Your last trade didn't happen: the vault closed before the exchange finished it.")
}

// nextHash is the hash of the wallet's secret for a Bitcoin/Litecoin vault's
// next state, for a request that may bring an offer. If an earlier request
// may have left one behind, that one is dropped first and gets no second use
// of its secret. (w.mu held.)
func (w *Wallet) nextHash(chain string, v *wVault) ([]byte, error) {
	if v.stuck() {
		return nil, userErr("This copy of your wallet was from before your last trades here. %s", settleOnly)
	}
	if wc := w.chains[chain]; v.spliceTx != nil && !v.spliceFinished && wc != nil && wc.c.confs(v.spliceTx) == 0 {
		// (The exchange says so as well. But if it lies, what was bought here
		// could never be taken out.)
		return nil, laterErr{userErr("The latest deposit into this vault hasn't confirmed yet: it needs a block first.")}
	}
	if v.offered && v.next != nil {
		if err := w.dropUTXO(chain, v); err != nil {
			return nil, err
		}
	}
	if v.next == nil {
		v.next = v.secrets.secret(v.key, len(v.states)) // (wallet_catchup.go)
		if err := w.saveNow(); err != nil {
			v.next = nil
			return nil, err
		}
	}
	v.offered = true
	return hash32(v.next), nil
}

// dropUTXO drops the offer a Bitcoin/Litecoin vault's next secret was used
// for. A separate watchtower may already hold that offer's state
// (towerBefore), and once the exchange has the secret, publishing it would
// cost the user their share: so the watchtower gets the real newest state in
// its place first. If it can't be reached, nothing is dropped.
func (w *Wallet) dropUTXO(chain string, v *wVault) error {
	if v.towerOffer && w.tower != "" {
		v.towerOver = true
		err := w.towerSend(true)
		v.towerOver = false
		if err != nil {
			return userErr("Your last request on this coin left an offer to drop, and that waits for your watchtower, which can't be reached. (%v)", err)
		}
	}
	v.towerOffer, v.towerHigh = false, false
	if err := w.unsaid(&v.looks); err != nil {
		return err
	}
	if err := w.dropOffer(chain, v.id, v.next); err != nil {
		return err
	}
	v.next, v.offered = nil, false
	return nil
}

// dropEVM is the same for an EVM vault, where there's no secret to give up.
// But a file that still says the offer was signed would make the wallet, when
// it's opened from it, wait for an answer that never comes.
func (w *Wallet) dropEVM(we *wEth, v *wEthVault) error {
	if err := w.unsaid(&v.looks); err != nil {
		return err
	}
	if err := w.dropOffer(we.id, v.key(), nil); err != nil {
		return err
	}
	v.offered = false
	return nil
}

// unsaid: the wallet's file and the server's copy of it may hold a state that
// wasn't agreed after all. They're put right before its offer is dropped.
func (w *Wallet) unsaid(l *looks) error {
	if !l.copied {
		return nil
	}
	if err := w.saveSafe(); err != nil {
		return err
	}
	l.copied = false
	return nil
}

// dropNow drops an offer the wallet turned down, so what it needs isn't set
// aside any longer. If that doesn't work now, the next request does it.
func (w *Wallet) dropNow(chain string) {
	if isEVM(chain) {
		if we, v, err := w.ethVault(chain); err == nil && v.offered && v.wait == nil {
			w.dropEVM(we, v)
		}
		return
	}
	if _, v, err := w.openVault(chain); err == nil && v.offered && v.next != nil && w.dropUTXO(chain, v) == nil {
		w.save()
	}
}

// dropLeft drops offers that couldn't be dropped when they should have been,
// because the watchtower, the server's copy or the exchange couldn't be
// reached. The next request on that coin would do it, but until then the
// exchange keeps the offer's cash or coins set aside. Only while the wallet is
// sure of its newest state: the secret in an older copy of its file can be
// that state's. (w.mu held.)
func (w *Wallet) dropLeft(now time.Time) {
	ready := func(chain string, l *looks, offered bool) bool {
		if !offered || !l.sure || l.blocked || now.Sub(l.dropped) < 3*lookAgain || w.swap != nil && (w.swap.From == chain || w.swap.To == chain) {
			return false
		}
		l.dropped = now
		return true
	}
	for id, wc := range w.chains {
		if v := wc.vault; v != nil && v.closed == "" && v.next != nil && v.wait == nil && len(v.splices) == 0 && !v.stuck() && ready(id, &v.looks, v.offered) {
			w.dropNow(id)
		}
	}
	for id, we := range w.evm {
		if v := we.vault; v != nil && v.closed == "" && len(v.states) > 0 && v.wait == nil && ready(id, &v.looks, v.offered) {
			w.dropNow(id)
		}
	}
}

func (w *Wallet) dropOffer(chain, vault string, secret []byte) error {
	err := w.call("/v1/order/drop", DropReq{chain, vault, secret}, nil)
	var s saidErr
	if errors.As(err, &s) && s.code == http.StatusNotFound {
		return nil // an exchange from before this file: it forgets offers by itself
	}
	return err
}

// ask sends a request that may bring an offer for v. A clear no means there
// is none, so there's nothing to drop.
func (w *Wallet) ask(offered *bool, path string, req, resp any) error {
	*offered = true
	err := w.call(path, req, resp)
	if refused(err) {
		*offered = false
	}
	return err
}

// utxoFinish sends the newest state's commit (again) and takes the exchange's
// secret for the old one. (w.mu held.)
func (w *Wallet) utxoFinish(chain string, v *wVault) error {
	n := len(v.states)
	if v.wait == nil || n < 2 {
		return nil
	}
	st, l := v.states[n-1], v.states[n-2]
	var cr CommitResp
	if err := w.call("/v1/order/commit", CommitReq{v.id, st.Index, st.userSigE, l.uSecret}, &cr); err != nil {
		v.waitWhy = err.Error()
		return unfinishedTrade(err)
	}
	note := *v.wait
	v.wait, v.waitWhy = nil, ""
	if !secretMatches(cr.RSecretPrev, l.rHash) {
		// We already revoked our old copy but the exchange didn't revoke its
		// own. Stop trading; the safe move is to exit with the latest state.
		v.exchFault = fmt.Sprintf("the exchange didn't hand over its secret for state #%d", l.Index)
		v.log("Problem: %s. Request an exit.", v.exchFault)
		return userErr("The exchange didn't revoke state #%d. Request an exit.", l.Index)
	}
	l.rSecret, l.revoked = cr.RSecretPrev, true
	v.log("State #%d: %s", st.Index, st.Label)
	w.tradeDone(chain, note)
	w.save()
	w.towerSend(true) // the penalty sweep for the old state (retried on the next tick if this fails)
	return nil
}

// ethFinish sends the waiting signature (again) and takes the exchange's.
func (w *Wallet) ethFinish(we *wEth, v *wEthVault) error {
	p := v.wait
	if p == nil {
		return nil
	}
	off := p.Off
	var cr EthCommitResp
	if err := w.call("/v1/eth/commit", EthCommitReq{v.key(), off.Nonce, p.Sig, we.id}, &cr); err != nil {
		p.why = err.Error()
		return unfinishedTrade(err)
	}
	v.wait = nil
	if !we.exchSigOK(v, "castlekeep-state", off.Nonce, off.UserSats, cr.ExchSig) {
		// The exchange holds our signature but we don't hold its: our newest
		// fully signed state is the previous one. Stop and exit.
		v.exchFault = fmt.Sprintf("the exchange's signature on state #%d doesn't check out", off.Nonce)
		v.log("Problem: %s. Request an exit.", v.exchFault)
		return userErr("The exchange's signature doesn't check out. Request an exit.")
	}
	v.states = append(v.states, &ethState{Index: off.Nonce, Label: off.Label, UserSats: off.UserSats, ExchSats: off.ExchSats, userSig: p.Sig, exchSig: cr.ExchSig})
	v.log("State #%d: %s", off.Nonce, off.Label)
	w.tradeDone(we.id, p.Note)
	w.save()
	// A separate watchtower gets the new state straight away. (Unlike on
	// Bitcoin, an older state here is never punished, only replaced, so a
	// trade doesn't wait for it; the next tick tries again if this fails.)
	w.towerSend(true)
	return nil
}

// finishVault finishes what one vault is waiting for (w.mu held).
func (w *Wallet) finishVault(chain string) error {
	if isEVM(chain) {
		we, v, err := w.ethVault(chain)
		if err != nil {
			return nil
		}
		if err := w.ethSureOf(we, v, false); err != nil {
			if v.wait != nil {
				return unfinishedTrade(err)
			}
			return err
		}
		return w.ethFinish(we, v)
	}
	wc, v, err := w.openVault(chain)
	if err != nil {
		return nil
	}
	if err := w.sureOf(wc, v, false); err != nil {
		if v.wait != nil {
			return unfinishedTrade(err)
		}
		return err
	}
	if v.closed != "" {
		return userErr("This vault was settled already.")
	}
	if v.wait != nil {
		return w.utxoFinish(chain, v)
	}
	return w.spliceFinish(wc, v)
}

// finishFirst finishes what an earlier request left unfinished on a coin,
// before anything new is asked for there. (w.mu held.)
func (w *Wallet) finishFirst(chain string) error {
	chain = w.chainOf(chain)
	if s := w.swap; s != nil && (s.From == chain || s.To == chain) {
		if err := w.swapFinish(); err != nil {
			return err
		}
	}
	return w.finishVault(chain)
}

// chainOf: an empty chain has always meant Ethereum.
func (w *Wallet) chainOf(chain string) string {
	if chain == "" {
		return evmID(chain)
	}
	return chain
}

// closedUnfinished: a Bitcoin/Litecoin vault closed while a trade on it was
// unfinished. If the new state is the one published it counts (the exchange
// sees it too, watchOffers); otherwise it never happened. Only once a block has
// what closed the vault: until then something else may close it, and the newest
// state and the splices signed so far may still be needed.
func (w *Wallet) closedUnfinished(chain string, v *wVault) {
	if !v.closeSure {
		return
	}
	v.splices = nil
	if v.wait == nil {
		return
	}
	note := *v.wait
	v.wait, v.waitWhy = nil, ""
	if v.published == v.latest() {
		w.tradeDone(chain, note)
		return
	}
	v.log("State #%d never counted: the vault closed first", v.latest().Index)
	v.states = v.states[:len(v.states)-1]
	w.tradeVoid(chain, note)
}

// ethClosedUnfinished is the same on an EVM chain: the contract says which
// state was paid out.
func (w *Wallet) ethClosedUnfinished(we *wEth, v *wEthVault) {
	cv, err := we.cv(v).readVaultID(v.id)
	if v.wait == nil || err != nil || !cv.closed {
		return
	}
	p := v.wait
	v.wait = nil
	if cv.hasBest && cv.bestNonce == int64(p.Off.Nonce) {
		w.tradeDone(we.id, p.Note)
		return
	}
	w.tradeVoid(we.id, p.Note)
}

// faultOn: the exchange broke a rule on this coin's open vault, which only gets
// an exit now; "" if not, or once that's asked for. (w.mu held.)
func (w *Wallet) faultOn(chain string) string {
	if we := w.evm[chain]; we != nil && we.vault != nil && we.vault.closed == "" && we.vault.exitTx == "" {
		return we.vault.exchFault
	}
	if wc := w.chains[chain]; wc != nil && wc.vault != nil && wc.vault.closed == "" && !wc.vault.exitSent {
		return wc.vault.exchFault
	}
	return ""
}

// unfinishedNote is what the page says while a coin's last step is
// unfinished; "" when nothing is. (w.mu held.)
func (w *Wallet) unfinishedNote(chain string) string {
	why, what := "", ""
	if f := w.faultOn(chain); f != "" {
		return "Not trading: " + dot(f) + " Request an exit."
	}
	if we := w.evm[chain]; we != nil && we.vault != nil && we.vault.wait != nil && we.vault.closed == "" {
		what, why = "Your last trade on this coin", we.vault.wait.why
		switch we.vault.wait.Note.Kind {
		case "open":
			return "" // the page says the deposit is being registered
		case "capacity":
			what = "Adding buying capacity"
		}
	}
	if wc := w.chains[chain]; wc != nil && wc.vault != nil && wc.vault.closed == "" {
		if v := wc.vault; v.wait != nil {
			what, why = "Your last trade on this coin", v.waitWhy
		} else if n := len(v.splices); n > 0 {
			what, why = "Adding buying capacity", v.splices[n-1].why
		} else if v.stuck() {
			return "This copy of your wallet was from before your last trades here. " + settleOnly
		}
	}
	if s := w.swap; s != nil && (s.From == chain || s.To == chain) {
		what = "Your last swap"
	}
	if what == "" {
		return ""
	}
	out := what + " isn't finished: the exchange's answer hasn't arrived. Your wallet keeps asking, and trading on this coin waits until then. You can still request an exit."
	if why != "" {
		out += " (" + dot(why) + ")"
	}
	return out
}

// ---- the deposit into a Bitcoin or Litecoin vault

// sendDeposit saves a new vault, then sends its deposit: once the coins are
// in the vault, only its keys and the exchange's signatures get them out.
// before is the vault the wallet had until now (nil or closed). If there's
// still something to collect from it, the wallet keeps it as well.
func (w *Wallet) sendDeposit(wc *wChain, before *wVault) error {
	if err := w.saveSafe(); err != nil { // wallet_catchup.go
		wc.vault = before
		w.save()
		return err
	}
	err := wc.post(wc.vault.fund, func() func() {
		old := wc.old
		if before != nil && !before.over() {
			wc.old = append(append([]*wVault(nil), old...), before)
		}
		return func() { wc.vault, wc.old = before, old }
	}, w.saveNow, w.save)
	if err == errQuiet {
		return unfinishedErr{fmt.Sprintf("Your deposit is signed, but the %s node didn't answer, so it isn't clear yet whether it was sent. Your wallet sends it again once the node is back.", wc.cfg.Info.Name), err}
	}
	return err
}

// resendDeposit: the wallet stopped before it sent a new vault's deposit, or
// before it wrote down that it had, or the node has forgotten it.
func (w *Wallet) resendDeposit(wc *wChain) {
	v := wc.vault
	if v == nil || v.fund == nil || v.closed != "" || len(v.states) != 1 {
		return
	}
	for _, in := range v.fund.TxIn {
		if i := indexCoin(wc.coins, in.PreviousOutPoint); i >= 0 && !wc.spent[in.PreviousOutPoint] {
			wc.learn(v.fund)
		}
	}
	if wc.c.isSeen(v.fund) || wc.c.height() <= 0 {
		return
	}
	if wc.c.missed(v.fund) {
		wc.vault = nil
		w.notify(wc.id, fmt.Sprintf("Your deposit of %s didn't go through: another transaction spent those coins first. Nothing was locked.", fmtCoin(v.gen().vaultAmt, wc.cfg.Info.Ticker)))
		return
	}
	wc.c.send(v.fund)
}

func indexCoin(coins []utxo, op wire.OutPoint) int {
	for i, u := range coins {
		if u.op == op {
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
	gen          *vgen
	st           *pstate
	tx           *wire.MsgTx // without signatures: it's recognised by its number
	partial, sig []byte      // the wallet's signature that spends the vault
	sats         int64
	late         bool
	why          string
	no           bool // the exchange refused it, the last time it was asked
}

type wSpliceRec struct {
	Gen          genRec
	State        stateRec
	Tx           string
	Partial, Sig []byte `json:",omitempty"`
	Sats         int64
}

func spliceRecs(cs []*wSplice) (out []wSpliceRec) {
	for _, c := range cs {
		out = append(out, wSpliceRec{genRecOf(c.gen), stateRecOf(c.st), txRec(c.tx), c.partial, c.sig, c.sats})
	}
	return
}

func (v *wVault) loadSplices(rs []wSpliceRec) error {
	for _, r := range rs {
		g := v.def.loadGen(len(v.gens), r.Gen)
		st, err := v.def.loadState(g, r.State)
		if err != nil {
			return err
		}
		tx, err := txLoad(r.Tx)
		if err != nil || tx == nil {
			return errors.New("a saved splice can't be read")
		}
		v.splices = append(v.splices, &wSplice{gen: g, st: st, tx: tx, partial: r.Partial, sig: r.Sig, sats: r.Sats, late: true})
	}
	return nil
}

// spliceSeen takes over a waiting splice that's on the chain (or waiting for
// a block), and forgets one that can't get there any more because a block has
// the exchange's coins in it spent elsewhere. (A coin the node doesn't show
// says nothing while the payment that made it isn't in a block either: that
// payment can come back, and the exchange has what the wallet signed.)
func (w *Wallet) spliceSeen(wc *wChain, v *wVault) bool {
	if len(v.splices) == 0 || wc.c.height() == 0 {
		return false
	}
	var live []*wSplice
	for i := len(v.splices) - 1; i >= 0; i-- { // the newest first: older versions could sign the same transaction twice, once the exchange had forgotten the first
		if wc.c.isSeen(v.splices[i].tx) {
			w.spliceAdopt(wc, v, v.splices[i])
			return true
		}
	}
	for _, c := range v.splices {
		theirs := &wire.MsgTx{TxIn: c.tx.TxIn[1:]}
		if wc.c.unknown(c.tx) && wc.c.overtaken(theirs) && wc.c.unknown(c.tx) {
			v.log("The splice for %s of buying capacity can't confirm any more: the exchange's coins in it were spent elsewhere", fmtCoin(c.sats, wc.cfg.Info.Ticker))
			continue
		}
		live = append(live, c)
	}
	v.splices = live
	return false
}

// spliceAdopt makes a splice's vault output and state the newest ones.
func (w *Wallet) spliceAdopt(wc *wChain, v *wVault, c *wSplice) {
	l := v.latest()
	v.gens = append(v.gens, c.gen)
	v.states = append(v.states, c.st)
	v.spliceTx, v.spliceFinished, v.splices, v.exitSent = c.tx, false, nil, false
	amount := fmtCoin(c.sats, wc.cfg.Info.Ticker)
	v.log("The exchange is adding %s; secrets for state #%d are swapped once the splice confirms", amount, l.Index)
	if c.late {
		w.addHist(hEntry{Kind: "capacity", Chain: wc.id, Sats: c.sats})
		w.notify(wc.id, fmt.Sprintf("The exchange is adding %s of buying capacity after all. It's yours to use once a block has confirmed it.", amount))
	}
}

// spliceFinish sends the newest waiting splice's signatures (again).
func (w *Wallet) spliceFinish(wc *wChain, v *wVault) error {
	if w.spliceSeen(wc, v) || len(v.splices) == 0 {
		return nil
	}
	c := v.splices[len(v.splices)-1]
	req := CapacityCommitReq{VaultID: v.id, SpliceSig: c.sig, ExitSig: c.gen.exitSigU, RefundSig: c.gen.refundSigU, UserSigE: c.st.userSigE, SplicePartial: c.partial}
	err := w.call("/v1/capacity/commit", req, nil)
	if err == nil {
		w.spliceAdopt(wc, v, c)
		return nil
	}
	c.why, c.no = err.Error(), refused(err)
	if c.no {
		return unfinishedErr{fmt.Sprintf("Adding buying capacity didn't go through. %s Ask for it again; until then nothing else can be signed on this vault, since the exchange could still use what your wallet signed. You can also settle or request an exit.", dot(err.Error())), err}
	}
	return unfinishedErr{fmt.Sprintf("The exchange's answer didn't arrive, so it isn't clear yet whether it's adding the buying capacity. Your wallet keeps asking. (%v)", err), err}
}

// spliceStuck finishes what's unfinished, except that a splice the exchange
// clearly refused doesn't stop another splice or a settlement: each spends
// the same vault output, so only one of them can ever confirm.
func (w *Wallet) spliceStuck(chain string, v *wVault) error {
	err := w.finishFirst(chain)
	if err != nil && len(v.splices) > 0 && refused(err) {
		return nil
	}
	return err
}

// ---- swaps

// wSwap is a swap that isn't finished. One side is signed, then the other
// (vault_swap.go says which goes first).
type wSwap struct {
	From, To           string
	Sats, Got          int64
	PriceFrom, PriceTo int64
	Fee                int64        `json:",omitempty"` // in cents (swapSums, exchange_fee.go)
	Sell               SwapOfferLeg // the exchange's offer for the selling side
	Want               int64        // the wallet's share of From after it
	Buy                SwapOfferLeg // the same for the buying side
	WantBuy            int64        `json:",omitempty"`
	SellFirst          bool         `json:",omitempty"`
	Bought             bool         // the buying side is finished
	Sold               bool         `json:",omitempty"` // the selling side is
	Late               bool         `json:",omitempty"`
	Order              int          `json:",omitempty"` // it's a fill of this order, paid from the dollar vault
	Priced             bool         `json:",omitempty"` // that fill: what the coins cost is as the exchange said,
	Over               int64        `json:",omitempty"` // which leaves this in wOrder.Over
	OneStep            bool         `json:",omitempty"` // it's the trade of a one-step buy (wallet_buy.go)
}

// halfHist puts the history right once only half of a swap with dollars
// happened: a swap's entry says the dollars moved too.
func (w *Wallet) halfHist(s *wSwap) {
	first, side, sats, price := s.From, "sell", s.Sats, s.PriceFrom
	if !s.SellFirst {
		first, side, sats, price = s.To, "buy", s.Got, s.PriceTo
	}
	if isUSD(first) {
		w.noteTrade(first, tradeNote{Side: side, Price: price, Sats: sats}, "")
		return
	}
	hist, at := w.first().hist, ""
	if w.main != nil {
		at = w.key
	}
	for i := len(hist) - 1; i >= 0; i-- {
		if e := &hist[i]; e.At == at && e.Chain == first && e.Kind == side && e.Sats == sats && e.Note == "swap" && isUSD(e.With) {
			e.Note, e.With = "Trade now", ""
			return
		}
	}
}

// second is the side that's signed last: its coin, the exchange's offer for
// it and the wallet's share after it.
func (s *wSwap) second() (chain string, off SwapOfferLeg, want int64) {
	if s.SellFirst {
		return s.To, s.Buy, s.WantBuy
	}
	return s.From, s.Sell, s.Want
}

// half: the first side is finished.
func (s *wSwap) half() bool { return s.Bought || s.Sold }

// note is what's written down once a side is finished.
func (s *wSwap) note(buy bool) tradeNote {
	fee := s.Fee
	if buy != (isUSD(s.From)) { // it's on the coin's side, and with two coins on the sale
		fee = 0
	}
	switch {
	case !buy:
		return tradeNote{Kind: "swap-sell", Side: "sell", Price: s.PriceFrom, Sats: s.Sats, Fee: fee, With: s.To}
	case s.Order != 0:
		return tradeNote{Kind: "fill", Side: "buy", Price: s.PriceTo, Sats: s.Got, Fee: fee, With: s.From, Order: s.Order, Priced: s.Priced, Cost: s.Sats/usdCent - fee, Over: s.Over}
	}
	return tradeNote{Kind: "swap-buy", Side: "buy", Price: s.PriceTo, Sats: s.Got, Fee: fee, With: s.From, Buy: s.OneStep}
}

// halfText is what happened if the second side never does.
func (w *Wallet) halfText(s *wSwap) string {
	sold, bought := fmtCoin(s.Sats, w.tickerOf(s.From)), fmtCoin(s.Got, w.tickerOf(s.To))
	switch {
	case !s.SellFirst:
		return fmt.Sprintf("you bought %s with your cash, but the %s wasn't sold.", bought, sold)
	case isUSD(s.From):
		return fmt.Sprintf("the %s you paid is cash on the exchange now, but the %s wasn't bought.", sold, bought)
	}
	return fmt.Sprintf("you sold %s for cash, but the %s wasn't bought.", sold, bought)
}

func (w *Wallet) swapBought() {
	if s := w.swap; s != nil {
		if s.Bought = true; s.SellFirst {
			w.swapDone()
		}
	}
}

func (w *Wallet) swapSold() {
	if s := w.swap; s != nil {
		if s.Sold = true; !s.SellFirst {
			w.swapDone()
		}
	}
}

func (w *Wallet) swapDone() {
	s := w.swap
	if s.Late && s.Order == 0 && !s.OneStep { // (those say so themselves)
		w.notify(s.From, fmt.Sprintf("Your swap is finished: %s for %s.", fmtCoin(s.Sats, w.tickerOf(s.From)), fmtCoin(s.Got, w.tickerOf(s.To))))
	}
	w.swap = nil
}

// swapStart signs both sides of a new swap, one after the other. What's left
// to do is kept (and saved along with the first signature), so a swap that
// stops in the middle carries on. (w.mu held.)
func (w *Wallet) swapStart(s *wSwap) error {
	w.swap = s
	err := w.swapSide(!s.SellFirst)
	if isUnfinished(err) {
		s.Late = true
		return err
	}
	if err != nil {
		w.swap = nil // nothing was traded
		w.dropNow(s.To)
		w.dropNow(s.From)
		return err
	}
	return w.swapRest()
}

// swapFinish carries on with a swap that stopped in the middle (w.mu held).
func (w *Wallet) swapFinish() error {
	s := w.swap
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
			w.swap = nil
			return nil
		}
	}
	if err := w.finishVault(last); err != nil { // the second side is signed but not answered
		return err
	}
	if w.swap == nil {
		return nil
	}
	return w.swapRest()
}

// swapSide signs one side of the swap.
func (w *Wallet) swapSide(buy bool) error {
	s := w.swap
	if !buy {
		return w.swapAgree(s.From, s.Sell, s.Want, s.note(false))
	}
	off := s.Buy
	if s.SellFirst && off.UTXO != nil && len(off.UTXO.ExchSigU) == 0 {
		// The exchange kept its signature back until the sale was signed.
		id, err := w.vaultID(s.To)
		if err != nil {
			return err
		}
		var r SwapBuyResp
		if err := w.call("/v1/swap/buy", SwapBuyReq{w.Account, s.To, id, off.UTXO.Index}, &r); refused(err) && !tooOften(err) {
			return err
		} else if err != nil {
			return unfinishedErr{fmt.Sprintf("You sold the %s, but the exchange's answer for the %s didn't arrive. Your wallet keeps asking. (%v)", fmtCoin(s.Sats, w.tickerOf(s.From)), fmtCoin(s.Got, w.tickerOf(s.To)), err), err}
		}
		u := *off.UTXO
		u.ExchSigU = r.ExchSigU
		off.UTXO = &u
	}
	return w.swapAgree(s.To, off, s.WantBuy, s.note(true))
}

// swapRest signs a swap's second side, once the first is finished.
func (w *Wallet) swapRest() error {
	s := w.swap
	err := w.swapSide(s.SellFirst)
	have, left := "You have the "+fmtCoin(s.Got, w.tickerOf(s.To)), fmt.Sprintf("the %s isn't sold yet", fmtCoin(s.Sats, w.tickerOf(s.From)))
	if s.SellFirst {
		have, left = "You sold the "+fmtCoin(s.Sats, w.tickerOf(s.From)), fmt.Sprintf("the %s isn't bought yet", fmtCoin(s.Got, w.tickerOf(s.To)))
		if isUSD(s.From) {
			have = "You paid the " + fmtCoin(s.Sats, "USD")
		}
	}
	switch {
	case err == nil || w.swap == nil:
		return err
	case isUnfinished(err):
		s.Late = true
		return err
	case isLater(err): // the wallet's file or the server's copy of it (saveSafe)
		s.Late = true
		return unfinishedErr{fmt.Sprintf("%s, but %s. Your wallet tries again by itself. (%v)", have, left, err), err}
	case w.tower != "" && w.towerErr != "":
		s.Late = true
		return unfinishedErr{fmt.Sprintf("%s, but %s: that waits for your watchtower, which can't be reached. Your wallet tries again by itself. (%v)", have, left, err), err}
	}
	// It can't be signed, now or later: then it was only a purchase, or a sale.
	w.swap = nil
	w.halfHist(s)
	last, _, _ := s.second()
	w.dropNow(last)
	msg := fmt.Sprintf("Only half of the swap happened: %s %s", w.halfText(s), dot(err.Error()))
	if s.Order != 0 {
		msg = fmt.Sprintf("A fill of order #%d stopped halfway: %s %s", s.Order, w.halfText(s), dot(err.Error()))
	}
	if s.OneStep && s.SellFirst { // (trying again would pay a second time)
		w.buyEnd(s.To, strings.TrimSuffix(msg, "."), false)
	} else if s.Late {
		w.notify(s.From, msg)
	}
	return userErr("%s", msg)
}

// ---- placing an order

// wAsked is an order the wallet asked for without hearing back.
type wAsked struct {
	Ref, Chain string
	Spec       OrderSpec
	At         int64
}

// askedFor is how long the wallet looks for such an order at the exchange
// before it says it wasn't placed (seconds): longer than a request can take.
const askedFor = 60

func (w *Wallet) forgetAsked(ref string) {
	var keep []wAsked
	for _, a := range w.asked {
		if a.Ref != ref {
			keep = append(keep, a)
		}
	}
	w.asked = keep
}

// checkAsked looks in the exchange's book for orders the wallet asked for
// without hearing back (w.mu held).
func (w *Wallet) checkAsked(now time.Time) {
	for _, a := range append([]wAsked(nil), w.asked...) {
		var b BookResp
		if w.call("/v1/book", BookReq{a.Chain, w.Account}, &b) != nil {
			continue
		}
		found := false
		for _, m := range b.Mine {
			if m.Ref == a.Ref {
				found = true
				o := w.addOrder(m.ID, a.Chain, a.Spec, m.Status)
				if m.Status == "cancelled" {
					o.over(m.Left, now)
				}
				w.notify(a.Chain, fmt.Sprintf("%s was placed after all: %s %s at %s.", orderName(o), a.Spec.Side, fmtCoin(a.Spec.Sats, w.tickerOf(a.Chain)), fmtPrice(a.Spec.Price)))
			}
		}
		switch {
		case found:
			w.forgetAsked(a.Ref)
		case now.Unix()-a.At > askedFor:
			w.forgetAsked(a.Ref)
			w.notify(a.Chain, fmt.Sprintf("Your order to %s %s at %s wasn't placed: it never reached the exchange. Place it again if you still want it.",
				a.Spec.Side, fmtCoin(a.Spec.Sats, w.tickerOf(a.Chain)), fmtPrice(a.Spec.Price)))
		}
	}
}

// Finished orders the wallet keeps in its file.
var (
	wOrdersMost = 500 // it clears some out when there are more orders than this
	wOrdersKeep = 300 // the newest finished ones that stay
)

// tidyOrders forgets the wallet's oldest finished orders (what they did stays
// in its history).
func (w *Wallet) tidyOrders() {
	if len(w.orders) <= wOrdersMost {
		return
	}
	var over []int
	for id, o := range w.orders {
		if o.Left <= 0 || o.Seen == "cancelled" {
			over = append(over, id)
		}
	}
	sort.Ints(over)
	for i := 0; i < len(over)-wOrdersKeep; i++ {
		delete(w.orders, over[i])
	}
}

// addOrder remembers an order the exchange has placed.
func (w *Wallet) addOrder(id int, chain string, s OrderSpec, seen string) *wOrder {
	if w.orders == nil {
		w.orders = map[int]*wOrder{}
	}
	o := &wOrder{ID: id, Chain: chain, Side: s.Side, Price: s.Price, Sats: s.Sats, Left: s.Sats,
		Trigger: s.Trigger, Above: s.Above, Trail: s.Trail, Link: s.Link, Until: s.Until, Seen: seen, With: s.With, Fee: s.Fee}
	w.orders[id] = o
	w.tidyOrders()
	if p := w.orders[s.Link]; p != nil && s.Link != 0 {
		p.Link = id
	}
	return o
}
