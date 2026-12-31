package wallet

import (
	"fmt"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/chaincfg/chainhash"
)

// heldVault (wallet/vaults.go) for Bitcoin and Litecoin: every state has a
// secret on each side, and giving up the old one is what makes a trade count.
//
// Test networks only. Not audited.

type BTCHeld struct {
	W  *Wallet
	Wc *wChain
	*WVault
}

func (v BTCHeld) chain() string { return v.Wc.ID }
func (v BTCHeld) vid() string   { return v.ID }
func (v BTCHeld) ready() error  { return nil }
func (v BTCHeld) known() bool   { return len(v.States) > 0 }

func (v BTCHeld) exitAsked() bool { return v.ExitSent }

func (v BTCHeld) has(off talk.SwapOfferLeg) bool { return off.UTXO != nil }

func (v *WVault) now() rules.Split {
	if len(v.States) == 0 {
		return rules.Split{Index: -1}
	}
	return v.Latest().Split()
}

func (v BTCHeld) yours() (int64, bool) { return max(0, v.now().User), len(v.States) > 0 }

func (v BTCHeld) busy() bool {
	what, _, _ := v.waits()
	return v.Closed == "" && !v.Stuck() && what != ""
}

func (v BTCHeld) waits() (string, *TradeNote, string) {
	if v.Wait != nil {
		return lastTrade, v.Wait, v.WaitWhy
	}
	if n := len(v.Splices); n > 0 {
		return addingMore, nil, v.Splices[n-1].why
	}
	return "", nil, ""
}

// ------------------------------------------------------------------ a trade

// NextHash returns the hash of the wallet's secret for the next state on a
// Bitcoin/Litecoin vault. The secret is saved before its hash goes out. If an
// earlier request with it may have left an offer behind, that's dropped first:
// the exchange gets the secret, which is what makes that offer worthless.
func (v BTCHeld) NextHash() ([]byte, error) {
	if v.Stuck() {
		return nil, basics.UserErr("This copy of your wallet was from before your last trades here. %s", settleOnly)
	}
	if v.SpliceTx != nil && !v.SpliceFinished && v.Wc.C.Confs(v.SpliceTx) == 0 {
		// (The exchange says so as well. But if it lies, what was bought here
		// could never be taken out.)
		return nil, laterErr{basics.UserErr("The latest deposit into this vault hasn't confirmed yet: it needs a block first.")}
	}
	if v.Offered {
		if err := v.drop(); err != nil {
			return nil, err
		}
	}
	if v.Next == nil {
		v.Next = v.secrets.secret(v.Key, len(v.States)) // (wallet/catchup.go)
		if err := v.W.SaveNow(); err != nil {
			v.Next = nil
			return nil, err
		}
	}
	v.Offered = true
	return basics.Hash32(v.Next), nil
}

func (v BTCHeld) ask(side string, sats int64, hash []byte, rate int64) (talk.SwapOfferLeg, int64, error) {
	var off talk.StateOffer
	err := v.W.ask(&v.Offered, "/v1/order", talk.OrderReq{VaultID: v.ID, Side: side, Sats: sats, UHash: hash, Fee: rate}, &off)
	return talk.SwapOfferLeg{UTXO: &off}, off.Price, err
}

// sign checks the split and the exchange's signature on our copy of the state,
// and signs its copy. The offer was made with the hash of v.next.
func (v BTCHeld) sign(off talk.SwapOfferLeg, want rules.Split, note TradeNote) (func(), error) {
	g := v.Gen()
	st, err := v.Def.TakeOffer(g, g.Num, *off.UTXO, want, v.Next)
	if err != nil {
		return nil, err
	}
	st.UserSigE = v.Def.SignState(rules.TheUser, g, st, v.Key)
	// A separate watchtower must hold the new state before we hand over our
	// secret for the old one. Otherwise, after an exit, it could still publish
	// the old state for us, and the exchange would take our share with that
	// secret. If it can't be reached, stop here: nothing has been given up.
	if err := v.W.TowerBefore(v.WVault, st); err != nil {
		return nil, basics.UserErr("Your watchtower couldn't be reached, so the trade was stopped before anything was handed over. Start it again and retry. (%v)", err)
	}
	v.States = append(v.States, st)
	v.Next, v.Offered, v.towerOffer, v.Wait = nil, false, false, &note
	return func() {
		v.States = v.States[:len(v.States)-1]
		v.Next, v.Offered, v.towerOffer, v.Wait = st.USecret, true, true, nil
	}, nil
}

// commit sends the newest state's signature and our secret for the old one
// (again), and takes the exchange's secret for that one.
func (v BTCHeld) commit() error {
	n := len(v.States)
	if v.Wait == nil || n < 2 {
		return nil
	}
	st, l := v.States[n-1], v.States[n-2]
	var cr talk.CommitResp
	if err := v.W.Call("/v1/order/commit", talk.CommitReq{VaultID: v.ID, Index: st.Index, UserSigE: st.UserSigE, USecretPrev: l.USecret}, &cr); err != nil {
		v.WaitWhy = err.Error()
		return unfinishedTrade(err)
	}
	note := *v.Wait
	v.Wait, v.WaitWhy = nil, ""
	if err := v.gotSecret(l, cr.RSecretPrev); err != nil {
		return err
	}
	v.log("State #%d: %s", st.Index, st.Label)
	v.W.tradeDone(v.Wc.ID, note)
	v.W.Keep()
	v.W.TowerSend(true) // the penalty sweep for the old state (retried on the next tick if this fails)
	return nil
}

// gotSecret takes the exchange's secret for state s, which our own is gone for.
// Without it the exchange didn't revoke its copy: stop trading. The safe move
// is to exit with the latest state.
func (v *WVault) gotSecret(s *rules.Pstate, secret []byte) error {
	if s.End(rules.TheExchange, secret) {
		return nil
	}
	v.ExchFault = fmt.Sprintf("the exchange didn't hand over its secret for state #%d", s.Index)
	v.log("Problem: %s. Request an exit.", v.ExchFault)
	return basics.UserErr("The exchange didn't revoke state #%d. Request an exit.", s.Index)
}

func (v BTCHeld) finish() error {
	if v.Closed != "" {
		return basics.UserErr("This vault was settled already.")
	}
	if v.Wait != nil {
		return v.commit()
	}
	return v.W.spliceFinish(v.Wc, v.WVault)
}

// drop drops the offer the next secret was used for. A separate watchtower may
// already hold that offer's state (towerBefore), and once the exchange has the
// secret, publishing it would cost the user their share: so the watchtower gets
// the real newest state in its place first. If it can't be reached, nothing is
// dropped.
func (v BTCHeld) drop() error {
	if v.Next == nil {
		v.Offered = false
		return nil
	}
	if v.towerOffer && v.W.Tower != "" {
		v.towerOver = true
		err := v.W.TowerSend(true)
		v.towerOver = false
		if err != nil {
			return basics.UserErr("Your last request on this coin left an offer to drop, and that waits for your watchtower, which can't be reached. (%v)", err)
		}
	}
	v.towerOffer, v.towerHigh = false, false
	if err := v.W.dropOffer(v, v.Next); err != nil {
		return err
	}
	v.Next = nil
	return nil
}

// ------------------------------------------------------------------ closing

// settle asks the exchange to co-sign the latest split, checks its signature on
// a transaction the wallet built itself, then broadcasts.
func (v BTCHeld) settle() error {
	w := v.W
	if err := w.spliceStuck(v.Wc.ID, v.WVault); err != nil {
		return err
	}
	req := talk.SettleReq{VaultID: v.ID}
	var nonce *rules.MusigNonce
	if v.Def.Musig {
		// A fresh nonce for this settlement only; it is never saved.
		var err error
		if nonce, err = rules.NewMusigNonce(v.Key); err != nil {
			return err
		}
		req.UserNonce = nonce.Pub()
	}
	var sr talk.SettleResp
	if err := w.Call("/v1/settle", req, &sr); err != nil {
		return err
	}
	full, err := v.Def.TakeSettle(v.Gen(), v.Latest(), v.Key, nonce, sr)
	if err != nil {
		return err
	}
	return w.post(v.Wc, full, func() func() {
		v.SettleTx, v.CloseTx, v.Closed, v.Settling = full, full, "settled", true
		return v.Reopen
	})
}

// exit broadcasts the pre-signed exit request.
func (v BTCHeld) exit() error {
	v.W.spliceSeen(v.Wc, v.WVault) // which vault output there is to exit from
	err := v.sendExit(v.Wc)
	if n := len(v.Gens); err != nil && !v.Sure && v.W.SureOf(v, true) == nil && len(v.Gens) > n {
		err = v.sendExit(v.Wc) // the file didn't have the newest deposit
	}
	return err
}

// claim broadcasts the pre-signed pay-back of deposits (after the delay).
func (v BTCHeld) claim() error {
	for _, g := range v.Gens {
		if v.Wc.C.IsSeen(g.ExitTx) {
			tx := v.Def.SignedRefund(g)
			return v.W.post(v.Wc, tx, func() func() {
				v.CloseTx, v.Closed = tx, "claimed"
				return v.Reopen
			})
		}
	}
	return basics.UserErr("Request an exit first.")
}

// ------------------------------------------------------------------ capacity (splice)

// capacity asks the exchange to add its own coins. The wallet checks the
// splice (same vault script, exactly sats more, spends our vault once) and
// every exchange signature before signing. Our secret for the last state
// before the splice is only handed over once the splice confirms.
func (v BTCHeld) capacity(sats int64) error {
	w, wc := v.W, v.Wc
	if v.Settling {
		return errSettling
	}
	if err := w.spliceStuck(wc.ID, v.WVault); err != nil {
		return err
	}
	// The secrets the last splice still has to swap come first (Tick usually
	// did it already): afterwards nobody asks for them any more.
	if w.finishSplice(wc, v.WVault); v.SpliceTx != nil && !v.SpliceFinished && v.ExchFault == "" && wc.C.Confs(v.SpliceTx) > 0 {
		return basics.UserErr("Your wallet is still finishing the last buying capacity with the exchange. Try again in a moment.")
	}
	uh, err := v.NextHash()
	if err != nil {
		return err
	}
	req := talk.CapacityReq{VaultID: v.ID, Sats: sats, UHash: uh, Proto: talk.SafeProto}
	var nonce *rules.MusigNonce
	if v.Def.Musig {
		// A fresh nonce for this splice only; it is never saved.
		if nonce, err = rules.NewMusigNonce(v.Key); err != nil {
			return err
		}
		req.UserNonce = nonce.Pub()
	}
	var off talk.CapacityOffer
	if err := w.ask(&v.Offered, "/v1/capacity", req, &off); err != nil {
		return err
	}
	v.Offered = false // the exchange's signatures here are worth nothing until it sends the splice
	g := v.Gen()
	var before []chainhash.Hash
	for _, c := range v.Splices {
		before = append(before, c.Tx.TxHash())
	}
	ng, st, tx, fetch, err := v.Def.TakeSplice(g, v.now(), sats, off, v.Next, before, wc.coinAt)
	if err != nil {
		return err
	}
	// The splice spends the vault: through the key path on a MuSig2 vault (our
	// partial signature), otherwise through the 2-of-2 script. The exchange
	// adds its own half and sends it.
	c := &wSplice{Gen: ng, St: st, Tx: tx, Sats: sats}
	if v.Def.Musig {
		ks, err := v.Def.VaultSpend(tx, 0, fetch)
		if err != nil {
			return err
		}
		mine, err := ks.Sign(v.Key, nonce, off.SpliceNonce)
		if err != nil {
			return basics.UserErr("The exchange's MuSig2 nonce doesn't work: %v", err)
		}
		c.Partial = rules.EncodePartial(mine)
	} else {
		c.Sig = v.Def.VaultPath(g).SignIn(tx, 0, fetch, v.Key)
	}
	ng.ExitSigU, ng.RefundSigU = v.Def.SignGen(ng, v.Key)
	st.UserSigE = v.Def.SignState(rules.TheUser, ng, st, v.Key)
	// Saved before it's sent: once the exchange has it, the coins may move to
	// the new vault output, and only these signatures get them out of there.
	v.Splices, v.Next = append(v.Splices, c), nil
	if err := w.SaveSafe(); err != nil {
		v.Splices, v.Next = v.Splices[:len(v.Splices)-1], st.USecret
		w.Keep()
		return err
	}
	err = askTwice(func() error { return w.spliceFinish(wc, v.WVault) })
	c.late = IsUnfinished(err)
	return err
}

// ------------------------------------------------------------------ after opening an older file

func (v BTCHeld) catchUp() error { return v.W.catchUp(v.Wc, v.WVault) }
func (v BTCHeld) letGo() error   { return v.W.letGo(v.Wc, v.WVault) }

func (v BTCHeld) lookUp(have int) (r talk.LookResp, err error) {
	err = v.W.Call("/v1/vault/look", talk.LookReq{Account: v.W.Account, Chain: v.Wc.ID, VaultID: v.ID, Have: have, Gens: len(v.Gens)}, &r)
	return
}

func (v BTCHeld) showReq(from int) talk.ShowReq {
	rec := rules.SaveVault(v.Def, v.Gens, v.States)
	req := talk.ShowReq{Gens: rec.Gens, States: rec.States[from:]}
	for i := range req.States {
		if !req.States[i].Revoked {
			req.States[i].USecret = nil // ours until the exchange has given up its own
		}
		if i < len(req.States)-1 { // (a request has a size limit, and only the newest one's count)
			req.States[i].UserSigE, req.States[i].ExchSigU = nil, nil
		}
	}
	if v.SpliceTx != nil && !v.SpliceFinished {
		req.Splice = nodes.TxRec(v.SpliceTx)
	}
	return req
}
