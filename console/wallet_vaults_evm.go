package main

import (
	"fmt"
	"strings"
)

// heldVault (wallet_vaults.go) for the EVM chains and Solana: a state is a
// split with a number, signed by both, and the contract lets the highest
// number win.
//
// Test networks only. Not audited.

type evmHeld struct {
	w  *Wallet
	we *wEth
	*wEthVault
}

func (v evmHeld) chain() string { return v.we.id }
func (v evmHeld) vid() string   { return v.key() }
func (v evmHeld) known() bool   { return len(v.states) > 0 || v.mined } // (before that its number is still a guess: ethRegister)
func (v evmHeld) stuck() bool   { return false }                        // there are no secrets to be missing
func (v evmHeld) letGo() error  { return nil }

func (v evmHeld) exitAsked() bool { return v.exitTx != "" }

func (v evmHeld) has(off SwapOfferLeg) bool { return off.Eth != nil }

func (v *wEthVault) now() split {
	if len(v.states) == 0 {
		return split{Index: -1}
	}
	return v.latest().split()
}

func (v evmHeld) ready() error {
	if len(v.states) == 0 {
		return userErr("Not yet. %s", v.opening())
	}
	return nil
}

func (v evmHeld) yours() (int64, bool) {
	if len(v.states) > 0 {
		return v.now().User, true
	}
	if !v.we.holds(v.wEthVault) {
		return 0, false
	}
	cv, err := v.we.cv(v.wEthVault).readVaultID(v.id)
	return cv.amount, err == nil
}

func (v evmHeld) busy() bool {
	return v.closed == "" && v.exitTx == "" && (v.wait != nil || v.capPending || len(v.states) == 0)
}

func (v evmHeld) waits() (string, *tradeNote, string) {
	p := v.wait
	if p == nil {
		return "", nil, ""
	}
	what := map[string]string{"open": "The opening balance", "capacity": addingMore}[p.Note.Kind]
	if what == "" {
		what = lastTrade
	}
	return what, &p.Note, p.why
}

// ------------------------------------------------------------------ a trade

// nextHash has no secret to ask with: only what's left of an earlier request is
// dropped, so what that needed is free again.
func (v evmHeld) nextHash() ([]byte, error) {
	if v.offered && v.wait == nil {
		return nil, v.drop()
	}
	return nil, nil
}

func (v evmHeld) ask(side string, sats int64, _ []byte, rate int64) (SwapOfferLeg, int64, error) {
	var off EthStateOffer
	err := v.w.ask(&v.offered, "/v1/eth/order", EthOrderReq{v.key(), side, sats, v.we.id, rate}, &off)
	return SwapOfferLeg{Eth: &off}, off.Price, err
}

func (v evmHeld) sign(off SwapOfferLeg, want split, note tradeNote) (func(), error) {
	if err := ethOffered(off.Eth).agreed(want); err != nil {
		return nil, err
	}
	sig, err := v.w.ethSign(v.we, v.wEthVault, forState, want)
	if err != nil {
		return nil, err
	}
	v.wait, v.offered = &ethWait{Off: *off.Eth, Sig: sig, Note: note}, false
	return func() { v.wait, v.offered = nil, true }, nil
}

// commit sends the waiting signature (again) and takes the exchange's.
func (v evmHeld) commit() error {
	p, w := v.wait, v.w
	if p == nil {
		return nil
	}
	off := p.Off
	var cr EthCommitResp
	if err := w.call("/v1/eth/commit", EthCommitReq{v.key(), off.Nonce, p.Sig, v.we.id}, &cr); err != nil {
		p.why = err.Error()
		return unfinishedTrade(err)
	}
	v.wait = nil
	if !v.we.signs(v.wEthVault).signed(forState, ethOffered(&off), cr.ExchSig) {
		// The exchange holds our signature but we don't hold its: our newest
		// fully signed state is the previous one. Stop and exit.
		v.exchFault = fmt.Sprintf("the exchange's signature on state #%d doesn't check out", off.Nonce)
		v.log("Problem: %s. Request an exit.", v.exchFault)
		return userErr("The exchange's signature doesn't check out. Request an exit.")
	}
	v.states = append(v.states, &ethState{Index: off.Nonce, Label: off.Label, UserSats: off.UserSats, ExchSats: off.ExchSats, userSig: p.Sig, exchSig: cr.ExchSig})
	v.log("State #%d: %s", off.Nonce, off.Label)
	w.tradeDone(v.we.id, p.Note)
	w.save()
	// A separate watchtower gets the new state straight away. (Unlike on
	// Bitcoin, an older state here is never punished, only replaced, so a
	// trade doesn't wait for it; the next tick tries again if this fails.)
	w.towerSend(true)
	return nil
}

func (v evmHeld) finish() error { return v.commit() }

// drop: there's no secret to give up.
func (v evmHeld) drop() error { return v.w.dropOffer(v, nil) }

// ------------------------------------------------------------------ closing

// settle signs the settle message for the latest state, gets the exchange's,
// checks it, and sends settle().
func (v evmHeld) settle() error {
	w, we := v.w, v.we
	if err := v.ready(); err != nil {
		return err
	}
	if err := w.finishFirst(we.id); err != nil {
		return err
	}
	// The exchange signs first. It used to get our signature with the request:
	// it could have said no, kept it, and closed the vault with it at this
	// split later, after we had bought more.
	l := v.now()
	var sr EthSettleResp
	if err := w.call("/v1/eth/settle", EthSettleReq{VaultID: v.key(), Chain: we.id}, &sr); err != nil {
		if refused(err) && strings.Contains(err.Error(), "Your settle signature doesn't check out") {
			return userErr("This exchange is older and wants your signature before it gives its own, which isn't safe for you. Ask whoever runs it to update it, or request an exit instead.")
		}
		return err
	}
	if !we.signs(v.wEthVault).signed(forSettle, l, sr.ExchSig) {
		return userErr("The exchange's settle signature doesn't check out.")
	}
	v.settling = true // both signatures exist from here on: this must stay the last split
	us, err := w.ethSign(we, v.wEthVault, forSettle, l)
	if err != nil {
		return err
	}
	data := we.cv(v.wEthVault).settleCall(v.id, int64(l.Index), l.User, us, sr.ExchSig)
	if v.pq != nil {
		data = pqSettleCall(v.id, int64(l.Index), l.User, us, sr.ExchSig)
	}
	return v.close("settled", "Settle", "settlement", data)
}

// close sends what closes the vault. How is in the file before that.
func (v evmHeld) close(how, label, what, data string) error {
	before, reopen := v.w.closeSaved(v.wEthVault, how)
	if _, err := v.we.cv(v.wEthVault).send(v.we.addr, nil, data, &TxInfo{Label: label, before: before}, "sent", "refused"); err != nil {
		reopen()
		return userErr("The %s refused the %s: %s", contractWord(v.we.id), what, revertReason(err))
	}
	return nil
}

func (v evmHeld) exit() error {
	w, we := v.w, v.we
	if len(v.states) == 0 && w.many.Load() && !we.holds(v.wEthVault) {
		return v.ready() // its number isn't certain before the deposit is in a block
	}
	data := we.cv(v.wEthVault).exitCall(we.addr, v.id)
	if v.pq != nil {
		if len(v.states) == 0 && v.openTx == "" {
			return userErr("Your deposit hasn't been found on the chain yet.")
		}
		data = we.pqExit(v.wEthVault) // signed with the book's last page
	}
	was := v.exitTx
	before := func(hash string) error { v.exitTx = hash; return w.saveNow() }
	if _, err := we.cv(v.wEthVault).send(we.addr, nil, data, &TxInfo{Label: "Exit request", before: before}, "sent", "refused"); err != nil {
		v.exitTx = was
		w.save()
		return userErr("The %s refused the exit request: %s", contractWord(we.id), revertReason(err))
	}
	return nil
}

func (v evmHeld) claim() error {
	return v.close("finalized", "Pay out", "payout", v.we.cv(v.wEthVault).finalizeCall(v.id))
}

// ------------------------------------------------------------------ capacity (the exchange funds the vault)

// capacity asks the exchange to add its own coins. The split that has them is
// agreed once they're in a block (ethCapacityAgree).
func (v evmHeld) capacity(sats int64) error {
	w, we := v.w, v.we
	if v.settling {
		return errSettling
	}
	if v.capPending {
		return userErr("The exchange's last deposit is still waiting for a block. Once it's in, you can ask for more.")
	}
	if err := w.finishFirst(we.id); err != nil {
		return err
	}
	// Written down first: without an answer the wallet asks later whether the
	// exchange's deposit is on its way (ethCapacityAgree).
	v.capPending, v.capUnsure, v.capSats, v.capFor = true, true, sats, len(v.states)
	if err := w.saveNow(); err != nil {
		v.capPending, v.capUnsure = false, false
		return err
	}
	if err := w.call("/v1/eth/capacity", EthCapacityReq{v.key(), sats, we.id, w.capAsk(we, v.wEthVault, len(v.states), sats)}, nil); refused(err) {
		v.capPending, v.capUnsure = false, false
		return err
	} else if err != nil {
		return unfinishedErr{fmt.Sprintf("The exchange's answer didn't arrive, so it isn't clear yet whether it's adding the buying capacity. Your wallet finds out by itself and tells you. (%v)", err), err}
	}
	v.capUnsure = false
	v.log("The exchange is locking %s. %s", fmtCoin(sats, we.ticker), we.c.confirms())
	return nil
}

// ------------------------------------------------------------------ after opening an older file

func (v evmHeld) catchUp() error { return v.w.ethCatchUp(v.we, v.wEthVault) }

func (v evmHeld) lookUp(have int) (r LookResp, err error) {
	err = v.w.call("/v1/vault/look", LookReq{Account: v.w.Account, Chain: v.we.id, VaultID: v.key(), Have: have}, &r)
	return
}

func (v evmHeld) showReq(from int) ShowReq { return ShowReq{EVM: wEthStateRecs(v.states[from:])} }
