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
	"net/http"
	"strings"
	"time"

	"github.com/btcsuite/btcd/wire"
)

// safeProto says a wallet takes the exchange's signature on an EVM chain with
// the answer to its own (never before), and the exchange's part of a splice
// once it has signed itself. An older one is asked to update.
const safeProto = 2

const oldWallet = "This wallet is older than the exchange, which now finishes trades in a safer order. Update the wallet (git pull) and try again."

const noCapacity = "No buying capacity is being added."

// capacityFailed is the exchange's answer when its deposit didn't make it.
const capacityFailed = "The exchange's deposit failed."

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
		err = ask()
	}
	return err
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
		if p := v.pend; p != nil && p.kind == "order" && v.account == account && paysSide(p.side) && (fills || p.leg == nil) && vaultKey(v.chain, v.id) != skip {
			cents += p.cost
		}
	}
	for chain, xe := range x.evm {
		for id, v := range xe.vaults {
			if p := v.pend; p != nil && p.kind == "order" && v.account == account && paysSide(p.side) && (fills || p.leg == nil) && vaultKey(chain, id) != skip {
				cents += p.cost
			}
		}
	}
	return
}

// canPay checks, before an offer to buy is made on a vault, that the account
// has the cash for it beside what its other unfinished buys need.
func (x *Exchange) canPay(account, vault string, cost int64) error {
	held := x.cashHeld(account, vault, true)
	switch free := x.cash[account] - held; {
	case cost <= free:
		return nil
	case held > 0:
		return userErr("That costs %s and you have %s of cash free (%s is set aside for a trade that isn't finished yet).", fmtUSD(cost), fmtUSD(max(0, free)), fmtUSD(held))
	}
	return userErr("That costs %s and you have %s in cash.", fmtUSD(cost), fmtUSD(x.cash[account]))
}

// tradeCash moves a recorded trade's cash and ticks off the fill it was for.
func (x *Exchange) tradeCash(account, side string, cost int64, leg *fillLeg) {
	if paysSide(side) {
		cost = -cost
	}
	x.cashMove(account, cost)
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
	x.tradeCash(v.account, p.side, p.cost, p.leg)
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
func (x *Exchange) ethRecord(xe *xEth, v *xEthVault, p *xEthPend) {
	var was int64
	if len(v.states) > 0 {
		was = v.latest().UserSats
	}
	v.states = append(v.states, p.st)
	v.pend = nil
	if p.kind == "order" {
		x.tradeCash(v.account, p.side, p.cost, p.leg)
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
	return EthStateOffer{vault, p.st.Index, p.st.Label, p.st.UserSats, p.st.ExchSats, 0}
}

// droppedMost is how many offers a wallet can give up on in one vault output.
const droppedMost = 1000

// freeToOffer: no offer is waiting on the vault. The exchange signs the
// user's copy of a state when it offers it, so there's only ever one out.
func (v *xVault) freeToOffer() error {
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
// ever finishing it. The pending one counts as if it had been finished, cash
// and all. A dropped one is an old state: the exchange has its secret, so
// watch sweeps the user's share of it.
func (x *Exchange) watchOffers(v *xVault, gen int, c *chainConn) {
	if p := v.pend; p != nil && p.kind == "order" && p.st.Gen == gen && c.isSeen(p.st.utx) {
		x.recordTrade(v, p)
	}
	for i, s := range v.dropped {
		if s.Gen == gen && c.isSeen(s.utx) {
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
	Leg        int `json:",omitempty"` // which of the coin's order book fills it's for, from 1
}

type xEthPendRec struct {
	Kind, Side string
	Cost       int64
	State      *ethStateRec `json:",omitempty"`
	Leg        int          `json:",omitempty"`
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
	return &xPendRec{p.side, p.sats, p.cost, stateRecOf(p.st), x.legNo(v.chain, p.leg)}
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
		v.pend = &xPending{kind: "order", side: p.Side, sats: p.Sats, cost: p.Cost, st: st}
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
	r := &xEthPendRec{Kind: p.kind, Side: p.side, Cost: p.cost, Leg: x.legNo(chain, p.leg)}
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
	p := &xEthPend{kind: r.Kind, side: r.Side, cost: r.Cost}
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
	Order       int    `json:",omitempty"` // a fill's order
	With        string `json:",omitempty"` // a swap's other coin
	Late        bool   `json:",omitempty"` // the user was told it isn't finished, so tell them when it is
	Buy         bool   `json:",omitempty"` // the trade of a one-step buy (wallet_buy.go)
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
		w.noteTrade(chain, n.Side, n.Price, n.Sats, "Trade now", "")
		if n.Buy {
			w.buyDone(chain, n.Price, n.Sats)
		} else if n.Late {
			w.notify(chain, fmt.Sprintf("Your trade is finished: you %s %s at %s.", map[string]string{"buy": "bought", "sell": "sold"}[n.Side], fmtCoin(n.Sats, t), fmtPrice(n.Price)))
		}
	case "fill":
		if o := w.orders[n.Order]; o != nil {
			o.Left -= n.Sats
			w.noteTrade(chain, n.Side, n.Price, n.Sats, fmt.Sprintf("order #%d", o.ID), "")
			w.noteFill(o, FillOffer{OrderID: o.ID, Side: n.Side, Price: n.Price, Sats: n.Sats}) // wallet_notices.go
		}
	case "swap-buy":
		w.noteTrade(chain, "buy", n.Price, n.Sats, "swap", n.With)
		if w.swap != nil {
			w.swap.Bought = true
		}
	case "swap-sell":
		w.noteTrade(chain, "sell", n.Price, n.Sats, "swap", n.With)
		if s := w.swap; s != nil && s.Late {
			w.notify(chain, fmt.Sprintf("Your swap is finished: %s for %s.", fmtCoin(s.Sats, w.tickerOf(s.From)), fmtCoin(s.Got, w.tickerOf(s.To))))
		}
		w.swap = nil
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
	if v.offered && v.next != nil {
		if err := w.dropUTXO(chain, v); err != nil {
			return nil, err
		}
	}
	if v.next == nil {
		v.next, _ = newSecret()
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
	v.towerOffer = false
	if err := w.dropOffer(chain, v.id, v.next); err != nil {
		return err
	}
	v.next, v.offered = nil, false
	return nil
}

// dropNow drops an offer the wallet turned down, so what it needs isn't set
// aside any longer. If that doesn't work now, the next request does it.
func (w *Wallet) dropNow(chain string) {
	if isEVM(chain) {
		if we, v, err := w.ethVault(chain); err == nil && v.offered && v.wait == nil && w.dropOffer(we.id, v.key(), nil) == nil {
			v.offered = false
		}
		return
	}
	if _, v, err := w.openVault(chain); err == nil && v.offered && v.next != nil && w.dropUTXO(chain, v) == nil {
		w.save()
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
		return w.ethFinish(we, v)
	}
	wc, v, err := w.openVault(chain)
	if err != nil {
		return nil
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
// sees it too, watchOffers); otherwise it never happened.
func (w *Wallet) closedUnfinished(chain string, v *wVault) {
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

// unfinishedNote is what the page says while a coin's last step is
// unfinished; "" when nothing is. (w.mu held.)
func (w *Wallet) unfinishedNote(chain string) string {
	why, what := "", ""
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
// before is the vault the wallet had until now (nil or closed).
func (w *Wallet) sendDeposit(wc *wChain, before *wVault) error {
	fund := wc.vault.fund
	if err := w.saveNow(); err != nil {
		wc.vault = before
		return err
	}
	err := wc.c.send(fund)
	if err != nil && !wc.c.isSeen(fund) && wc.c.height() > 0 { // the node said no
		wc.vault = before
		w.save()
		return err
	}
	wc.learn(fund)
	if err != nil && !wc.c.isSeen(fund) {
		return unfinishedErr{fmt.Sprintf("Your deposit is signed, but the %s node didn't answer, so it isn't clear yet whether it was sent. Your wallet sends it again once the node is back.", wc.cfg.Info.Name), err}
	}
	return nil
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
	if !wc.c.isSeen(v.fund) && wc.c.height() > 0 {
		wc.c.send(v.fund)
	}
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
// a block), and forgets one that can't get there any more because the
// exchange's coins in it were spent elsewhere.
func (w *Wallet) spliceSeen(wc *wChain, v *wVault) bool {
	if len(v.splices) == 0 || wc.c.height() == 0 {
		return false
	}
	var live []*wSplice
	for _, c := range v.splices {
		if wc.c.isSeen(c.tx) {
			w.spliceAdopt(wc, v, c)
			return true
		}
		dead := false
		for _, in := range c.tx.TxIn[1:] {
			r, err := wc.c.rpc.GetTxOut(&in.PreviousOutPoint.Hash, in.PreviousOutPoint.Index, true)
			dead = dead || err == nil && r == nil
		}
		if dead && !wc.c.isSeen(c.tx) {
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

// wSwap is a swap that isn't finished: the buying side is signed first, then
// the selling side.
type wSwap struct {
	From, To           string
	Sats, Got          int64
	PriceFrom, PriceTo int64
	Sell               SwapOfferLeg // the exchange's offer for the selling side
	Want               int64        // the wallet's share of From after it
	Bought             bool         // the buying side is finished
	Late               bool         `json:",omitempty"`
}

// swapFinish carries on with a swap that stopped in the middle (w.mu held).
func (w *Wallet) swapFinish() error {
	s := w.swap
	if s == nil {
		return nil
	}
	if !s.Bought {
		if err := w.finishVault(s.To); err != nil {
			return err
		}
		if !s.Bought { // the vault closed, or the program stopped, before it was signed
			w.swap = nil
			return nil
		}
	}
	if err := w.finishVault(s.From); err != nil { // the selling side is signed but not answered
		return err
	}
	if w.swap == nil {
		return nil
	}
	return w.swapSell()
}

// swapSell signs a swap's selling side, once the buying side is finished.
func (w *Wallet) swapSell() error {
	s := w.swap
	err := w.swapAgree(s.From, s.Sell, s.Want, tradeNote{Kind: "swap-sell", Side: "sell", Price: s.PriceFrom, Sats: s.Sats, With: s.To})
	switch {
	case err == nil || w.swap == nil:
		return err
	case isUnfinished(err):
		s.Late = true
		return err
	case w.tower != "" && w.towerErr != "":
		s.Late = true
		return unfinishedErr{fmt.Sprintf("You have the %s, but selling the %s waits for your watchtower, which can't be reached. Your wallet tries again by itself. (%v)",
			fmtCoin(s.Got, w.tickerOf(s.To)), fmtCoin(s.Sats, w.tickerOf(s.From)), err), err}
	}
	// It can't be signed, now or later: then it was a purchase with cash.
	w.swap = nil
	w.dropNow(s.From)
	msg := fmt.Sprintf("Only half of the swap happened: you bought %s with your cash, but the %s wasn't sold. %s",
		fmtCoin(s.Got, w.tickerOf(s.To)), fmtCoin(s.Sats, w.tickerOf(s.From)), dot(err.Error()))
	if s.Late {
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

// addOrder remembers an order the exchange has placed.
func (w *Wallet) addOrder(id int, chain string, s OrderSpec, seen string) *wOrder {
	if w.orders == nil {
		w.orders = map[int]*wOrder{}
	}
	o := &wOrder{ID: id, Chain: chain, Side: s.Side, Price: s.Price, Sats: s.Sats, Left: s.Sats,
		Trigger: s.Trigger, Above: s.Above, Trail: s.Trail, Link: s.Link, Until: s.Until, Seen: seen}
	w.orders[id] = o
	if p := w.orders[s.Link]; p != nil && s.Link != 0 {
		p.Link = id
	}
	return o
}
