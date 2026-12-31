package wallet

import (
	"fmt"
	"strings"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
)

// heldVault (wallet/vaults.go) for the EVM chains and Solana: a state is a
// split with a number, signed by both, and the contract lets the highest
// number win.
//
// Test networks only. Not audited.

type EVMHeld struct {
	W  *Wallet
	We *WEth
	*WEthVault
}

func (v EVMHeld) chain() string { return v.We.id }
func (v EVMHeld) vid() string   { return v.Key() }
func (v EVMHeld) known() bool   { return len(v.States) > 0 || v.mined } // (before that its number is still a guess: ethRegister)
func (v EVMHeld) Stuck() bool   { return false }                        // there are no secrets to be missing
func (v EVMHeld) letGo() error  { return nil }

func (v EVMHeld) exitAsked() bool { return v.ExitTx != "" }

func (v EVMHeld) has(off talk.SwapOfferLeg) bool { return off.Eth != nil }

func (v *WEthVault) now() rules.Split {
	if len(v.States) == 0 {
		return rules.Split{Index: -1}
	}
	return v.Latest().Split()
}

func (v EVMHeld) ready() error {
	if len(v.States) == 0 {
		return basics.UserErr("Not yet. %s", v.opening())
	}
	return nil
}

func (v EVMHeld) yours() (int64, bool) {
	if len(v.States) > 0 {
		return v.now().User, true
	}
	if !v.We.holds(v.WEthVault) {
		return 0, false
	}
	cv, err := v.We.Cv(v.WEthVault).ReadVaultID(v.ID)
	return cv.Amount, err == nil
}

func (v EVMHeld) busy() bool {
	return v.Closed == "" && v.ExitTx == "" && (v.Wait != nil || v.CapPending || len(v.States) == 0)
}

func (v EVMHeld) waits() (string, *TradeNote, string) {
	p := v.Wait
	if p == nil {
		return "", nil, ""
	}
	what := map[string]string{"open": "The opening balance", "capacity": addingMore}[p.Note.Kind]
	if what == "" {
		what = lastTrade
	}
	return what, &p.Note, p.Why
}

// ------------------------------------------------------------------ a trade

// NextHash has no secret to ask with: only what's left of an earlier request is
// dropped, so what that needed is free again.
func (v EVMHeld) NextHash() ([]byte, error) {
	if v.Offered && v.Wait == nil {
		return nil, v.drop()
	}
	return nil, nil
}

func (v EVMHeld) ask(side string, sats int64, _ []byte, rate int64) (talk.SwapOfferLeg, int64, error) {
	var off talk.EthStateOffer
	err := v.W.ask(&v.Offered, "/v1/eth/order", talk.EthOrderReq{VaultID: v.Key(), Side: side, Sats: sats, Chain: v.We.id, Fee: rate}, &off)
	return talk.SwapOfferLeg{Eth: &off}, off.Price, err
}

func (v EVMHeld) sign(off talk.SwapOfferLeg, want rules.Split, note TradeNote) (func(), error) {
	if err := rules.EthOffered(off.Eth).Agreed(want); err != nil {
		return nil, err
	}
	sig, err := v.W.EthSign(v.We, v.WEthVault, nodes.ForState, want)
	if err != nil {
		return nil, err
	}
	v.Wait, v.Offered = &EthWait{Off: *off.Eth, Sig: sig, Note: note}, false
	return func() { v.Wait, v.Offered = nil, true }, nil
}

// commit sends the waiting signature (again) and takes the exchange's.
func (v EVMHeld) commit() error {
	p, w := v.Wait, v.W
	if p == nil {
		return nil
	}
	off := p.Off
	var cr talk.EthCommitResp
	if err := w.Call("/v1/eth/commit", talk.EthCommitReq{VaultID: v.Key(), Nonce: off.Nonce, UserSig: p.Sig, Chain: v.We.id}, &cr); err != nil {
		p.Why = err.Error()
		return unfinishedTrade(err)
	}
	v.Wait = nil
	if !v.We.signs(v.WEthVault).Signed(nodes.ForState, rules.EthOffered(&off), cr.ExchSig) {
		// The exchange holds our signature but we don't hold its: our newest
		// fully signed state is the previous one. Stop and exit.
		v.ExchFault = fmt.Sprintf("the exchange's signature on state #%d doesn't check out", off.Nonce)
		v.log("Problem: %s. Request an exit.", v.ExchFault)
		return basics.UserErr("The exchange's signature doesn't check out. Request an exit.")
	}
	v.States = append(v.States, &rules.EthState{Index: off.Nonce, Label: off.Label, UserSats: off.UserSats, ExchSats: off.ExchSats, UserSig: p.Sig, ExchSig: cr.ExchSig})
	v.log("State #%d: %s", off.Nonce, off.Label)
	w.tradeDone(v.We.id, p.Note)
	w.Keep()
	// A separate watchtower gets the new state straight away. (Unlike on
	// Bitcoin, an older state here is never punished, only replaced, so a
	// trade doesn't wait for it; the next tick tries again if this fails.)
	w.TowerSend(true)
	return nil
}

func (v EVMHeld) finish() error { return v.commit() }

// drop: there's no secret to give up.
func (v EVMHeld) drop() error { return v.W.dropOffer(v, nil) }

// ------------------------------------------------------------------ closing

// settle signs the settle message for the latest state, gets the exchange's,
// checks it, and sends settle().
func (v EVMHeld) settle() error {
	w, we := v.W, v.We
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
	var sr talk.EthSettleResp
	if err := w.Call("/v1/eth/settle", talk.EthSettleReq{VaultID: v.Key(), Chain: we.id}, &sr); err != nil {
		if basics.Refused(err) && strings.Contains(err.Error(), "Your settle signature doesn't check out") {
			return basics.UserErr("This exchange is older and wants your signature before it gives its own, which isn't safe for you. Ask whoever runs it to update it, or request an exit instead.")
		}
		return err
	}
	if !we.signs(v.WEthVault).Signed(nodes.ForSettle, l, sr.ExchSig) {
		return basics.UserErr("The exchange's settle signature doesn't check out.")
	}
	v.Settling = true // both signatures exist from here on: this must stay the last split
	us, err := w.EthSign(we, v.WEthVault, nodes.ForSettle, l)
	if err != nil {
		return err
	}
	data := we.Cv(v.WEthVault).SettleCall(v.ID, int64(l.Index), l.User, us, sr.ExchSig)
	if v.PQ != nil {
		data = nodes.PQSettleCall(v.ID, int64(l.Index), l.User, us, sr.ExchSig)
	}
	return v.close("settled", "Settle", "settlement", data)
}

// close sends what closes the vault. How is in the file before that.
func (v EVMHeld) close(how, label, what, data string) error {
	before, reopen := v.W.closeSaved(v.WEthVault, how)
	if _, err := v.We.Cv(v.WEthVault).Send(v.We.Addr, nil, data, &talk.TxInfo{Label: label, Before: before}, "sent", "refused"); err != nil {
		reopen()
		return basics.UserErr("The %s refused the %s: %s", nodes.ContractWord(v.We.id), what, nodes.RevertReason(err))
	}
	return nil
}

func (v EVMHeld) exit() error {
	w, we := v.W, v.We
	if len(v.States) == 0 && w.many.Load() && !we.holds(v.WEthVault) {
		return v.ready() // its number isn't certain before the deposit is in a block
	}
	data := we.Cv(v.WEthVault).ExitCall(we.Addr, v.ID)
	if v.PQ != nil {
		if len(v.States) == 0 && v.OpenTx == "" {
			return basics.UserErr("Your deposit hasn't been found on the chain yet.")
		}
		data = we.pqExit(v.WEthVault) // signed with the book's last page
	}
	was := v.ExitTx
	before := func(hash string) error { v.ExitTx = hash; return w.SaveNow() }
	if _, err := we.Cv(v.WEthVault).Send(we.Addr, nil, data, &talk.TxInfo{Label: "Exit request", Before: before}, "sent", "refused"); err != nil {
		v.ExitTx = was
		w.Keep()
		return basics.UserErr("The %s refused the exit request: %s", nodes.ContractWord(we.id), nodes.RevertReason(err))
	}
	return nil
}

func (v EVMHeld) claim() error {
	return v.close("finalized", "Pay out", "payout", v.We.Cv(v.WEthVault).FinalizeCall(v.ID))
}

// ------------------------------------------------------------------ capacity (the exchange funds the vault)

// capacity asks the exchange to add its own coins. The split that has them is
// agreed once they're in a block (ethCapacityAgree).
func (v EVMHeld) capacity(sats int64) error {
	w, we := v.W, v.We
	if v.Settling {
		return errSettling
	}
	if v.CapPending {
		return basics.UserErr("The exchange's last deposit is still waiting for a block. Once it's in, you can ask for more.")
	}
	if err := w.finishFirst(we.id); err != nil {
		return err
	}
	// Written down first: without an answer the wallet asks later whether the
	// exchange's deposit is on its way (ethCapacityAgree).
	v.CapPending, v.CapUnsure, v.CapSats, v.CapFor = true, true, sats, len(v.States)
	if err := w.SaveNow(); err != nil {
		v.CapPending, v.CapUnsure = false, false
		return err
	}
	if err := w.Call("/v1/eth/capacity", talk.EthCapacityReq{VaultID: v.Key(), Sats: sats, Chain: we.id, Ask: w.CapAsk(we, v.WEthVault, len(v.States), sats)}, nil); basics.Refused(err) {
		v.CapPending, v.CapUnsure = false, false
		return err
	} else if err != nil {
		return unfinishedErr{fmt.Sprintf("The exchange's answer didn't arrive, so it isn't clear yet whether it's adding the buying capacity. Your wallet finds out by itself and tells you. (%v)", err), err}
	}
	v.CapUnsure = false
	v.log("The exchange is locking %s. %s", basics.FmtCoin(sats, we.ticker), we.C.Confirms())
	return nil
}

// ------------------------------------------------------------------ after opening an older file

func (v EVMHeld) catchUp() error { return v.W.ethCatchUp(v.We, v.WEthVault) }

func (v EVMHeld) lookUp(have int) (r talk.LookResp, err error) {
	err = v.W.Call("/v1/vault/look", talk.LookReq{Account: v.W.Account, Chain: v.We.id, VaultID: v.Key(), Have: have}, &r)
	return
}

func (v EVMHeld) showReq(from int) talk.ShowReq {
	return talk.ShowReq{EVM: rules.WEthStateRecs(v.States[from:])}
}
