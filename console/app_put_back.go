package main

// An exchange put back from a daily copy of its file (app_save_daily.go) is
// behind on every vault that traded after the copy was made. On Bitcoin and
// Litecoin that's dangerous for it: the newest state it knows may have been
// replaced since, and its secret given to the wallet. Publishing it when the
// user leaves would cost the exchange its whole share. So:
//
//   - A daily copy says that it's one (xSave.Copy). An exchange that starts from
//     one marks every open vault: until its wallet has been in touch, nothing
//     new is agreed there, and an exit waits half its window before the
//     exchange publishes the state it knows.
//   - Open limit orders are cancelled: they may have been filled since.
//   - A wallet that hears of it (FillOffer.PutBack, or a refusal with askShow)
//     shows the exchange what it's missing (/v1/vault/show): the vault outputs and
//     states since. The exchange believes only what carries its own signature,
//     and the user's.
//
// After that an EVM vault trades on. A Bitcoin or Litecoin vault that had moved
// on can only be settled: the exchange has lost its secret for the newest
// state, so it can't give it up for a next one.
//
// What nobody can bring back: cash that changed after the copy, and vaults
// opened after it (their wallets can still leave alone, as with an exchange
// that's gone). And a wallet can keep quiet about newer states, or show one
// that isn't the newest: the wait during an exit limits that, nothing more.
//
// Test networks only. Not audited.

import (
	"fmt"
	"strings"
	"time"
)

// askShow is the refusal that makes a wallet show what it has.
const askShow = "The exchange was put back from an older copy of its records. Your wallet is showing it your newest balance: try again in a moment."

// putBackOnly: see above.
const putBackOnly = "The exchange was put back from an older copy of its records, so it can't trade in this vault any more. Press Settle to get your share back, then lock your coins again."

// putBackWhy is why its limit orders are cancelled.
const putBackWhy = "the exchange was put back from an older copy of its records"

const (
	idsSkipped   = 1000 // order numbers the wallets may have had since the copy
	pagesSkipped = 32   // one-time keys the exchange may have used without the wallet hearing of it
)

// ShowReq is what a wallet has of a vault: everything from the exchange's
// newest state on.
type ShowReq struct {
	Account, Chain, VaultID string
	Gens                    []genRec      `json:",omitempty"` // Bitcoin and Litecoin: every vault output
	States                  []stateRec    `json:",omitempty"`
	Splice                  string        `json:",omitempty"` // the last buying capacity, if the old state's secrets aren't swapped yet
	EVM                     []ethStateRec `json:",omitempty"`
}

type ShowResp struct {
	Took       int  // how many states the exchange didn't have
	SettleOnly bool `json:",omitempty"`
}

// ------------------------------------------------------------------ the exchange's side

// putBackFrom marks what an exchange that starts from a copy can't be sure of
// (x.mu held, everything loaded). at is when the copy was made.
func (x *Exchange) putBackFrom(at int64) {
	n := 0
	for _, v := range x.vaults {
		if v.closed == "" && len(v.states) > 0 {
			v.putBack, v.touched = true, true
			n++
		}
	}
	for _, xe := range x.evm {
		for _, v := range xe.vaults {
			if !v.closed && len(v.states) > 0 {
				v.putBack, v.touched = true, true
				n++
			}
		}
	}
	x.putBackAt = at
	x.orderSeq += idsSkipped
	x.endOrders()
	fmt.Printf("This exchange starts from the daily copy of %s. Trades and cash from after that are missing. %s: nothing new happens in one until its wallet has shown what it has, which it does by itself. Open limit orders are cancelled.\n",
		time.Unix(at, 0).Format("2 Jan 15:04"), plural(n, "open vault"))
}

// putBackNote is the admin page's line about it.
func (x *Exchange) putBackNote() string {
	if x.putBackAt == 0 {
		return ""
	}
	n := 0
	for _, v := range x.vaults {
		if v.putBack && v.closed == "" {
			n++
		}
	}
	for _, xe := range x.evm {
		for _, v := range xe.vaults {
			if v.putBack && !v.closed {
				n++
			}
		}
	}
	s := "This exchange was put back from its copy of " + time.Unix(x.putBackAt, 0).Format("2 Jan 15:04") + "."
	if n > 0 {
		s += " " + plural(n, "open vault") + " still to hear from: trading there goes on once the wallet has been in touch."
	}
	return s
}

// asksToShow: a vault of this account on this coin is still to hear from.
func (x *Exchange) asksToShow(account, chain string) bool {
	if x.putBackAt == 0 {
		return false
	}
	if xe := x.evm[chain]; xe != nil {
		for _, v := range xe.vaults {
			if v.putBack && !v.closed && v.account == account {
				return true
			}
		}
		return false
	}
	for _, v := range x.vaults {
		if v.putBack && v.closed == "" && v.chain == chain && v.account == account {
			return true
		}
	}
	return false
}

// settleOnly: the exchange has no secret for the newest state.
func (v *xVault) settleOnly() bool { return len(v.states) > 0 && v.latest().rSecret == nil }

func notTheirs(f string, a ...any) error {
	return userErr("What your wallet has of this vault doesn't check out: %s.", fmt.Sprintf(f, a...))
}

// show takes over what a wallet has and the exchange, put back from a copy,
// doesn't. Nothing changes unless all of it checks out.
func (x *Exchange) show(r ShowReq) (ShowResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if isEVM(r.Chain) {
		return x.showEVM(r)
	}
	v, xc, err := x.vault(r.VaultID)
	if err != nil {
		return ShowResp{}, err
	}
	if v.account != r.Account || v.chain != r.Chain || len(v.states) == 0 {
		return ShowResp{}, userErr(unknownVault)
	}
	if !v.putBack {
		return ShowResp{SettleOnly: v.settleOnly()}, nil
	}
	have := v.latest()
	if len(r.States) == 0 || !sameState(have, r.States[0]) || len(r.Gens) < len(v.gens) {
		return ShowResp{}, notTheirs("state #%d isn't the one the exchange has", have.Index)
	}
	gens := append([]*vgen(nil), v.gens...)
	for i, gr := range r.Gens {
		if i < len(gens) {
			if gens[i].vaultOut != gr.Out {
				return ShowResp{}, notTheirs("another deposit")
			}
			continue
		}
		if gr.Amt <= 0 || gr.ExchDep < 0 || gr.UserDep != gens[i-1].userDep || gr.UserDep+gr.ExchDep != gr.Amt {
			return ShowResp{}, notTheirs("deposits that don't add up")
		}
		g := v.def.loadGen(i, gr)
		vp, rp := v.def.vaultPath(g), v.def.refundPath(g)
		if !vp.exchOK(g.exitTx, g.exitSigX) || !rp.exchOK(g.refundTx, g.refundSigX) || !vp.userOK(g.exitTx, g.exitSigU) || !rp.userOK(g.refundTx, g.refundSigU) {
			return ShowResp{}, notTheirs("a deposit isn't signed by both sides")
		}
		gens = append(gens, g)
	}
	states := append([]*pstate(nil), v.states...)
	var gaveUp []byte // the wallet's secret for the newest state the exchange has
	for i, sr := range r.States {
		if i == 0 {
			gaveUp = sr.USecret
			continue
		}
		last := states[len(states)-1]
		if sr.Index != last.Index+1 || sr.Gen < last.Gen || sr.Gen > last.Gen+1 || sr.Gen >= len(gens) {
			return ShowResp{}, notTheirs("a state is missing")
		}
		s, err := v.def.loadState(gens[sr.Gen], sr)
		if err != nil {
			return ShowResp{}, notTheirs("%v", err)
		}
		if s.revoked = secretMatches(s.uSecret, s.uHash); !s.revoked {
			s.uSecret = nil
		}
		if !secretMatches(s.rSecret, s.rHash) {
			s.rSecret = nil
		}
		states = append(states, s)
	}
	l := states[len(states)-1]
	if sp := v.def.statePath(gens[l.Gen]); l != have && (!sp.exchOK(l.utx, l.exchSigU) || !sp.userOK(l.etx, l.userSigE)) {
		return ShowResp{}, notTheirs("state #%d isn't signed by both sides", l.Index)
	}
	if l.Gen != len(gens)-1 {
		return ShowResp{}, notTheirs("a deposit without a balance")
	}
	splice, err := txLoad(r.Splice)
	if err != nil {
		return ShowResp{}, notTheirs("its last deposit can't be read")
	}

	// All of it checks out.
	took := len(states) - len(v.states)
	if took > 0 {
		if secretMatches(gaveUp, have.uHash) {
			have.uSecret, have.revoked = gaveUp, true
		}
		if len(gens) > len(v.gens) {
			v.spliceTx, v.spliceFinished = splice, splice == nil
		}
		v.gens, v.states, v.pend = gens, states, nil
		v.log("The wallet showed %s from after the exchange's copy; the newest is #%d (%s)", plural(took, "state"), l.Index, l.Label)
	}
	if tx := v.def.settleTx(v.gen(), l); v.settleTx == nil && xc.c.isSeen(tx) {
		v.settleTx, v.settling = tx, true // since the copy
	}
	v.putBack = false
	x.endOrders()
	return ShowResp{took, v.settleOnly()}, x.saveNow()
}

func (x *Exchange) showEVM(r ShowReq) (ShowResp, error) {
	xe, v, err := x.ethVault(r.Chain, r.VaultID)
	if err != nil {
		return ShowResp{}, err
	}
	if v.account != r.Account || len(v.states) == 0 {
		return ShowResp{}, userErr(unknownVault)
	}
	if !v.putBack {
		return ShowResp{}, nil
	}
	have, shown := v.latest(), ethStatesLoad(r.EVM)
	if len(shown) == 0 || shown[0].Index != have.Index || shown[0].UserSats != have.UserSats || shown[0].ExchSats != have.ExchSats {
		return ShowResp{}, notTheirs("state #%d isn't the one the exchange has", have.Index)
	}
	for i, s := range shown {
		if s.Index != have.Index+i || s.UserSats < 0 || s.ExchSats < 0 {
			return ShowResp{}, notTheirs("a state is missing")
		}
	}
	c, l, took := xe.cv(v), shown[len(shown)-1], len(shown)-1
	if took > 0 {
		cv, err := c.readVaultID(v.id)
		if err != nil {
			return ShowResp{}, err
		}
		if !cv.closed && l.UserSats+l.ExchSats > cv.amount {
			return ShowResp{}, notTheirs("its newest state is for more than the vault holds")
		}
		ours, theirs := false, false
		if v.pq == nil {
			ours = c.signedBy(xe.addr, "castlekeep-state", v.id, int64(l.Index), l.UserSats, l.exchSig)
			theirs = c.signedBy(v.user, "castlekeep-state", v.id, int64(l.Index), l.UserSats, l.userSig)
		} else {
			msg := c.message("castlekeep-state", v.id, int64(l.Index), l.UserSats)
			ours, theirs = pqVerify(v.pq.book.Key(), msg, l.exchSig), pqVerify(v.pq.theirKey, msg, l.userSig)
		}
		if !ours || !theirs {
			return ShowResp{}, notTheirs("state #%d isn't signed by both sides", l.Index)
		}
		v.states = append(v.states, shown[1:]...)
		if v.pend != nil {
			v.pend = nil
		}
		v.log("The wallet showed %s from after the exchange's copy; the newest is #%d (%s)", plural(took, "state"), l.Index, l.Label)
	}
	if v.pq != nil { // no one-time key may sign twice
		b := v.pq.book
		for _, s := range shown {
			b.next, v.pq.theirMax = max(b.next, pqPage(s.exchSig)+1), max(v.pq.theirMax, pqPage(s.userSig))
		}
		b.next = min(b.next+pagesSkipped, pqExitPage)
	}
	v.putBack = false
	x.endOrders()
	return ShowResp{Took: took}, x.saveNow()
}

// ------------------------------------------------------------------ the wallet's side

// showEvery is how often the wallet asks during an exit whether the exchange
// needs to be shown its newest state.
const showEvery = time.Minute

// heardShow notes that the exchange asked for it.
func (w *Wallet) heardShow(err error) {
	if err != nil && strings.Contains(err.Error(), askShow) {
		w.showNow.Store(true)
	}
}

// showTick shows the exchange what it's missing, if it asked. During an exit
// it doesn't ask by itself: then the wallet looks now and then. (w.mu held.)
func (w *Wallet) showTick(now time.Time) {
	asked := w.showNow.Swap(false)
	for _, wc := range w.chains {
		for _, v := range wc.vaults() {
			if !asked && (v.closed != "" || !v.exitSeen || now.Sub(v.shown) < showEvery) {
				continue
			}
			v.shown = now
			w.showUTXO(wc, v)
		}
	}
	for _, we := range w.evm {
		if v := we.vault; asked && v != nil && v.mined && len(v.states) > 0 {
			w.showEVM(we, v)
		}
	}
}

func (w *Wallet) showUTXO(wc *wChain, v *wVault) {
	if len(v.states) == 0 {
		return
	}
	var r LookResp
	if w.call("/v1/vault/look", LookReq{Account: w.Account, Chain: wc.id, VaultID: v.id, Have: v.latest().Index, Gens: len(v.gens)}, &r) != nil || !r.PutBack {
		return
	}
	if r.Index > v.latest().Index { // this wallet's file is even older
		v.sure = false
		w.showNow.Store(true)
		return
	}
	rec := saveVault(v.def, v.gens, v.states)
	req := ShowReq{Account: w.Account, Chain: wc.id, VaultID: v.id, Gens: rec.Gens, States: rec.States[max(0, r.Index):]}
	for i := range req.States {
		if !req.States[i].Revoked {
			req.States[i].USecret = nil // ours until the exchange has given up its own
		}
		if i < len(req.States)-1 { // (a request has a size limit, and only the newest one's count)
			req.States[i].UserSigE, req.States[i].ExchSigU = nil, nil
		}
	}
	if v.spliceTx != nil && !v.spliceFinished {
		req.Splice = txRec(v.spliceTx)
	}
	w.shownTo(wc.id, req, v.log)
}

func (w *Wallet) showEVM(we *wEth, v *wEthVault) {
	var r LookResp
	if w.call("/v1/vault/look", LookReq{Account: w.Account, Chain: we.id, VaultID: v.key(), Have: v.latest().Index}, &r) != nil || !r.PutBack {
		return
	}
	if r.Index > v.latest().Index {
		v.sure = false
		w.showNow.Store(true)
		return
	}
	w.shownTo(we.id, ShowReq{Account: w.Account, Chain: we.id, VaultID: v.key(), EVM: wEthStateRecs(v.states[max(0, r.Index):])}, v.log)
}

func (w *Wallet) shownTo(chain string, req ShowReq, log func(string, ...any)) {
	var r ShowResp
	if err := w.call("/v1/vault/show", req, &r); err != nil {
		log("The exchange was put back from an older copy of its records and didn't take what your wallet has: %v", err)
		return
	}
	if r.Took == 0 {
		return
	}
	msg := "The exchange was put back from an older copy of its records. Your wallet gave it your newest balance in this vault. Cash from trades since that copy may be missing."
	if r.SettleOnly {
		msg += " This vault can't trade any more: press Settle to get your share back, then lock your coins again."
	}
	log("%s", msg)
	w.notify(chain, msg)
}
