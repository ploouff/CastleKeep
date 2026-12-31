package main

import (
	"fmt"

	"github.com/btcsuite/btcd/chaincfg/chainhash"
)

// heldVault (wallet_vaults.go) for Bitcoin and Litecoin: every state has a
// secret on each side, and giving up the old one is what makes a trade count.
//
// Test networks only. Not audited.

type btcHeld struct {
	w  *Wallet
	wc *wChain
	*wVault
}

func (v btcHeld) chain() string { return v.wc.id }
func (v btcHeld) vid() string   { return v.id }
func (v btcHeld) ready() error  { return nil }
func (v btcHeld) known() bool   { return len(v.states) > 0 }

func (v btcHeld) exitAsked() bool { return v.exitSent }

func (v btcHeld) has(off SwapOfferLeg) bool { return off.UTXO != nil }

func (v *wVault) now() split {
	if len(v.states) == 0 {
		return split{Index: -1}
	}
	return v.latest().split()
}

func (v btcHeld) yours() (int64, bool) { return max(0, v.now().User), len(v.states) > 0 }

func (v btcHeld) busy() bool {
	what, _, _ := v.waits()
	return v.closed == "" && !v.stuck() && what != ""
}

func (v btcHeld) waits() (string, *tradeNote, string) {
	if v.wait != nil {
		return lastTrade, v.wait, v.waitWhy
	}
	if n := len(v.splices); n > 0 {
		return addingMore, nil, v.splices[n-1].why
	}
	return "", nil, ""
}

// ------------------------------------------------------------------ a trade

// nextHash returns the hash of the wallet's secret for the next state on a
// Bitcoin/Litecoin vault. The secret is saved before its hash goes out. If an
// earlier request with it may have left an offer behind, that's dropped first:
// the exchange gets the secret, which is what makes that offer worthless.
func (v btcHeld) nextHash() ([]byte, error) {
	if v.stuck() {
		return nil, userErr("This copy of your wallet was from before your last trades here. %s", settleOnly)
	}
	if v.spliceTx != nil && !v.spliceFinished && v.wc.c.confs(v.spliceTx) == 0 {
		// (The exchange says so as well. But if it lies, what was bought here
		// could never be taken out.)
		return nil, laterErr{userErr("The latest deposit into this vault hasn't confirmed yet: it needs a block first.")}
	}
	if v.offered {
		if err := v.drop(); err != nil {
			return nil, err
		}
	}
	if v.next == nil {
		v.next = v.secrets.secret(v.key, len(v.states)) // (wallet_catchup.go)
		if err := v.w.saveNow(); err != nil {
			v.next = nil
			return nil, err
		}
	}
	v.offered = true
	return hash32(v.next), nil
}

func (v btcHeld) ask(side string, sats int64, hash []byte, rate int64) (SwapOfferLeg, int64, error) {
	var off StateOffer
	err := v.w.ask(&v.offered, "/v1/order", OrderReq{v.id, side, sats, hash, rate}, &off)
	return SwapOfferLeg{UTXO: &off}, off.Price, err
}

// sign checks the split and the exchange's signature on our copy of the state,
// and signs its copy. The offer was made with the hash of v.next.
func (v btcHeld) sign(off SwapOfferLeg, want split, note tradeNote) (func(), error) {
	g := v.gen()
	st, err := v.def.takeOffer(g, g.num, *off.UTXO, want, v.next)
	if err != nil {
		return nil, err
	}
	st.userSigE = v.def.signState(theUser, g, st, v.key)
	// A separate watchtower must hold the new state before we hand over our
	// secret for the old one. Otherwise, after an exit, it could still publish
	// the old state for us, and the exchange would take our share with that
	// secret. If it can't be reached, stop here: nothing has been given up.
	if err := v.w.towerBefore(v.wVault, st); err != nil {
		return nil, userErr("Your watchtower couldn't be reached, so the trade was stopped before anything was handed over. Start it again and retry. (%v)", err)
	}
	v.states = append(v.states, st)
	v.next, v.offered, v.towerOffer, v.wait = nil, false, false, &note
	return func() {
		v.states = v.states[:len(v.states)-1]
		v.next, v.offered, v.towerOffer, v.wait = st.uSecret, true, true, nil
	}, nil
}

// commit sends the newest state's signature and our secret for the old one
// (again), and takes the exchange's secret for that one.
func (v btcHeld) commit() error {
	n := len(v.states)
	if v.wait == nil || n < 2 {
		return nil
	}
	st, l := v.states[n-1], v.states[n-2]
	var cr CommitResp
	if err := v.w.call("/v1/order/commit", CommitReq{v.id, st.Index, st.userSigE, l.uSecret}, &cr); err != nil {
		v.waitWhy = err.Error()
		return unfinishedTrade(err)
	}
	note := *v.wait
	v.wait, v.waitWhy = nil, ""
	if err := v.gotSecret(l, cr.RSecretPrev); err != nil {
		return err
	}
	v.log("State #%d: %s", st.Index, st.Label)
	v.w.tradeDone(v.wc.id, note)
	v.w.save()
	v.w.towerSend(true) // the penalty sweep for the old state (retried on the next tick if this fails)
	return nil
}

// gotSecret takes the exchange's secret for state s, which our own is gone for.
// Without it the exchange didn't revoke its copy: stop trading. The safe move
// is to exit with the latest state.
func (v *wVault) gotSecret(s *pstate, secret []byte) error {
	if s.end(theExchange, secret) {
		return nil
	}
	v.exchFault = fmt.Sprintf("the exchange didn't hand over its secret for state #%d", s.Index)
	v.log("Problem: %s. Request an exit.", v.exchFault)
	return userErr("The exchange didn't revoke state #%d. Request an exit.", s.Index)
}

func (v btcHeld) finish() error {
	if v.closed != "" {
		return userErr("This vault was settled already.")
	}
	if v.wait != nil {
		return v.commit()
	}
	return v.w.spliceFinish(v.wc, v.wVault)
}

// drop drops the offer the next secret was used for. A separate watchtower may
// already hold that offer's state (towerBefore), and once the exchange has the
// secret, publishing it would cost the user their share: so the watchtower gets
// the real newest state in its place first. If it can't be reached, nothing is
// dropped.
func (v btcHeld) drop() error {
	if v.next == nil {
		v.offered = false
		return nil
	}
	if v.towerOffer && v.w.tower != "" {
		v.towerOver = true
		err := v.w.towerSend(true)
		v.towerOver = false
		if err != nil {
			return userErr("Your last request on this coin left an offer to drop, and that waits for your watchtower, which can't be reached. (%v)", err)
		}
	}
	v.towerOffer, v.towerHigh = false, false
	if err := v.w.dropOffer(v, v.next); err != nil {
		return err
	}
	v.next = nil
	return nil
}

// ------------------------------------------------------------------ closing

// settle asks the exchange to co-sign the latest split, checks its signature on
// a transaction the wallet built itself, then broadcasts.
func (v btcHeld) settle() error {
	w := v.w
	if err := w.spliceStuck(v.wc.id, v.wVault); err != nil {
		return err
	}
	req := SettleReq{VaultID: v.id}
	var nonce *musigNonce
	if v.def.musig {
		// A fresh nonce for this settlement only; it is never saved.
		var err error
		if nonce, err = newMusigNonce(v.key); err != nil {
			return err
		}
		req.UserNonce = nonce.pub()
	}
	var sr SettleResp
	if err := w.call("/v1/settle", req, &sr); err != nil {
		return err
	}
	full, err := v.def.takeSettle(v.gen(), v.latest(), v.key, nonce, sr)
	if err != nil {
		return err
	}
	return w.post(v.wc, full, func() func() {
		v.settleTx, v.closeTx, v.closed, v.settling = full, full, "settled", true
		return v.reopen
	})
}

// exit broadcasts the pre-signed exit request.
func (v btcHeld) exit() error {
	v.w.spliceSeen(v.wc, v.wVault) // which vault output there is to exit from
	err := v.sendExit(v.wc)
	if n := len(v.gens); err != nil && !v.sure && v.w.sureOf(v, true) == nil && len(v.gens) > n {
		err = v.sendExit(v.wc) // the file didn't have the newest deposit
	}
	return err
}

// claim broadcasts the pre-signed pay-back of deposits (after the delay).
func (v btcHeld) claim() error {
	for _, g := range v.gens {
		if v.wc.c.isSeen(g.exitTx) {
			tx := v.def.signedRefund(g)
			return v.w.post(v.wc, tx, func() func() {
				v.closeTx, v.closed = tx, "claimed"
				return v.reopen
			})
		}
	}
	return userErr("Request an exit first.")
}

// ------------------------------------------------------------------ capacity (splice)

// capacity asks the exchange to add its own coins. The wallet checks the
// splice (same vault script, exactly sats more, spends our vault once) and
// every exchange signature before signing. Our secret for the last state
// before the splice is only handed over once the splice confirms.
func (v btcHeld) capacity(sats int64) error {
	w, wc := v.w, v.wc
	if v.settling {
		return errSettling
	}
	if err := w.spliceStuck(wc.id, v.wVault); err != nil {
		return err
	}
	// The secrets the last splice still has to swap come first (Tick usually
	// did it already): afterwards nobody asks for them any more.
	if w.finishSplice(wc, v.wVault); v.spliceTx != nil && !v.spliceFinished && v.exchFault == "" && wc.c.confs(v.spliceTx) > 0 {
		return userErr("Your wallet is still finishing the last buying capacity with the exchange. Try again in a moment.")
	}
	uh, err := v.nextHash()
	if err != nil {
		return err
	}
	req := CapacityReq{VaultID: v.id, Sats: sats, UHash: uh, Proto: safeProto}
	var nonce *musigNonce
	if v.def.musig {
		// A fresh nonce for this splice only; it is never saved.
		if nonce, err = newMusigNonce(v.key); err != nil {
			return err
		}
		req.UserNonce = nonce.pub()
	}
	var off CapacityOffer
	if err := w.ask(&v.offered, "/v1/capacity", req, &off); err != nil {
		return err
	}
	v.offered = false // the exchange's signatures here are worth nothing until it sends the splice
	g := v.gen()
	var before []chainhash.Hash
	for _, c := range v.splices {
		before = append(before, c.tx.TxHash())
	}
	ng, st, tx, fetch, err := v.def.takeSplice(g, v.now(), sats, off, v.next, before, wc.coinAt)
	if err != nil {
		return err
	}
	// The splice spends the vault: through the key path on a MuSig2 vault (our
	// partial signature), otherwise through the 2-of-2 script. The exchange
	// adds its own half and sends it.
	c := &wSplice{gen: ng, st: st, tx: tx, sats: sats}
	if v.def.musig {
		ks, err := v.def.vaultSpend(tx, 0, fetch)
		if err != nil {
			return err
		}
		mine, err := ks.sign(v.key, nonce, off.SpliceNonce)
		if err != nil {
			return userErr("The exchange's MuSig2 nonce doesn't work: %v", err)
		}
		c.partial = encodePartial(mine)
	} else {
		c.sig = v.def.vaultPath(g).signIn(tx, 0, fetch, v.key)
	}
	ng.exitSigU, ng.refundSigU = v.def.signGen(ng, v.key)
	st.userSigE = v.def.signState(theUser, ng, st, v.key)
	// Saved before it's sent: once the exchange has it, the coins may move to
	// the new vault output, and only these signatures get them out of there.
	v.splices, v.next = append(v.splices, c), nil
	if err := w.saveSafe(); err != nil {
		v.splices, v.next = v.splices[:len(v.splices)-1], st.uSecret
		w.save()
		return err
	}
	err = askTwice(func() error { return w.spliceFinish(wc, v.wVault) })
	c.late = isUnfinished(err)
	return err
}

// ------------------------------------------------------------------ after opening an older file

func (v btcHeld) catchUp() error { return v.w.catchUp(v.wc, v.wVault) }
func (v btcHeld) letGo() error   { return v.w.letGo(v.wc, v.wVault) }

func (v btcHeld) lookUp(have int) (r LookResp, err error) {
	err = v.w.call("/v1/vault/look", LookReq{Account: v.w.Account, Chain: v.wc.id, VaultID: v.id, Have: have, Gens: len(v.gens)}, &r)
	return
}

func (v btcHeld) showReq(from int) ShowReq {
	rec := saveVault(v.def, v.gens, v.states)
	req := ShowReq{Gens: rec.Gens, States: rec.States[from:]}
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
	return req
}
