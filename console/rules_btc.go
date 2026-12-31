package main

// The rules for Bitcoin and Litecoin vaults (rules.go): who has to have signed
// what before a side signs, gives up a secret, or lets its coins go. How the
// signatures themselves are made is in vault_btc.go, vault_btc_hidden.go and
// vault_btc_musig.go.

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr/musig2"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
)

const badExchSig = "A signature from the exchange doesn't check out. Nothing was signed."

// ------------------------------------------------------------------ signatures and secrets

// genSigned: by signed a deposit's exit request and its pay-back.
func (d *vaultDef) genSigned(by party, g *vgen, exit, refund []byte) bool {
	vp, rp := d.vaultPath(g), d.refundPath(g)
	return vp.okIn(g.exitTx, 0, nil, vp.keyOf(by), exit) && rp.okIn(g.refundTx, 0, nil, rp.keyOf(by), refund)
}

// signGen makes those signatures for the side with vault key k.
func (d *vaultDef) signGen(g *vgen, k *btcec.PrivateKey) (exit, refund []byte) {
	return d.vaultPath(g).sign(g.exitTx, k), d.refundPath(g).sign(g.refundTx, k)
}

// copyFor is the transaction of a state that by signs: the other side's copy.
func (s *pstate) copyFor(by party) *wire.MsgTx {
	if by == theUser {
		return s.etx
	}
	return s.utx
}

// stateSigned: by signed the other side's copy of a state of generation g.
func (d *vaultDef) stateSigned(by party, g *vgen, s *pstate, sig []byte) bool {
	sp := d.statePath(g)
	return sp.okIn(s.copyFor(by), 0, nil, sp.keyOf(by), sig)
}

// signState makes that signature with by's vault key.
func (d *vaultDef) signState(by party, g *vgen, s *pstate, k *btcec.PrivateKey) []byte {
	return d.statePath(g).sign(s.copyFor(by), k)
}

func hash32(b []byte) []byte { h := sha256.Sum256(b); return h[:] }

// secretMatches checks a revealed secret against the hash agreed earlier.
func secretMatches(secret, hash []byte) bool {
	return len(secret) == 32 && bytes.Equal(hash32(secret), hash)
}

// ends: this is by's secret for the state. Whoever gave it up can't publish
// the state any more without losing its share of it.
func (s *pstate) ends(by party, secret []byte) bool {
	if by == theUser {
		return secretMatches(secret, s.uHash)
	}
	return secretMatches(secret, s.rHash)
}

// end takes that secret, if it's the right one: a newer state replaced this one.
func (s *pstate) end(by party, secret []byte) bool {
	if !s.ends(by, secret) {
		return false
	}
	if by == theUser {
		s.uSecret = secret
	} else {
		s.rSecret = secret
	}
	s.revoked = true
	return true
}

// ------------------------------------------------------------------ opening

// usualTerms: a vault has the waiting times this wallet knows and payouts that
// the network passes on. They're the wallet's rules, not the exchange's.
func usualTerms(delay, d2, wantDelay, wantD2 int64, exchPay []byte) error {
	if delay != wantDelay || d2 != wantD2 {
		return userErr("The exchange asked for different exit delays (%d/%d). Refusing.", delay, d2)
	}
	if !payable(exchPay) { // our copy of a state couldn't be relayed
		return userErr("The exchange's payout address isn't a standard one. Refusing.")
	}
	return nil
}

// takeTerms checks the exchange's answer to a wallet that wants a vault.
func takeTerms(k OpenKeysResp, hidden bool, delay, d2 int64) error {
	if err := usualTerms(k.Delay, k.D2, delay, d2, k.ExchPay); err != nil {
		return err
	}
	if k.Hidden != hidden {
		return userErr("The exchange opened a different kind of vault than asked for. Refusing.")
	}
	if !hidden && !k.Anchors {
		return userErr("The exchange left out the small outputs that speed an exit up, so yours couldn't be sped up when fees go up. Refusing.")
	}
	return nil
}

// takeGen takes by's signatures on everything that can follow a deposit: the
// exit request, the pay-back and its first balance. Nobody's coins go in
// before the other side has given these.
func (d *vaultDef) takeGen(by party, g *vgen, first *pstate, exit, refund, state []byte) bool {
	if !d.genSigned(by, g, exit, refund) || !d.stateSigned(by, g, first, state) {
		return false
	}
	if by == theUser {
		g.exitSigU, g.refundSigU, first.userSigE = exit, refund, state
	} else {
		g.exitSigX, g.refundSigX, first.exchSigU = exit, refund, state
	}
	return true
}

// ------------------------------------------------------------------ a new state

func (s *pstate) split() split    { return split{s.Index, s.UserSats, s.ExchSats} }
func (o StateOffer) split() split { return split{o.Index, o.UserSats, o.ExchSats} }

// takeOffer is the wallet's check of a state the exchange offers for
// generation g (the vault's number gen): exactly the split that was asked
// for, of all the coins in the vault, publishable, and signed by the exchange.
// secret is the wallet's own for it.
func (d *vaultDef) takeOffer(g *vgen, gen int, off StateOffer, want split, secret []byte) (*pstate, error) {
	if err := off.split().agreed(want); err != nil {
		return nil, err
	}
	if len(secret) != 32 || want.total() != g.vaultAmt {
		return nil, userErr("The exchange offered a different split than agreed. Refusing.")
	}
	st, err := d.buildState(g, off.Index, gen, off.Label, off.UserSats, off.ExchSats, off.RHash, hash32(secret))
	if err != nil {
		return nil, err
	}
	if err := tooSmall(st.utx); err != nil {
		return nil, err
	}
	if !d.stateSigned(theExchange, g, st, off.ExchSigU) {
		return nil, userErr("The exchange's signature on the new state doesn't check out. Nothing was signed.")
	}
	st.exchSigU, st.uSecret = off.ExchSigU, secret
	return st, nil
}

// tooSmall: the network wouldn't pass tx on, because of an output that small.
// Only an exchange from before noDust, or one that says it is, offers a state
// like that: our copy of it could never be published.
func tooSmall(tx *wire.MsgTx) error {
	for _, o := range tx.TxOut {
		if o.Value <= sendDust {
			return userErr("This would leave the exchange a share that's too little for the network to pass on, so you could never publish your new balance yourself. Buy a little less, or all there is.")
		}
	}
	return nil
}

// takeCommit is the exchange's check of the wallet's answer to an offer: its
// signature on the exchange's copy of the new state st, and its secret for the
// old one, prev. Nothing changes yet.
func (d *vaultDef) takeCommit(g *vgen, st, prev *pstate, sig, secret []byte) error {
	if !d.stateSigned(theUser, g, st, sig) {
		return userErr("Your signature on the new state doesn't check out.")
	}
	return takeSecret(prev, secret)
}

func takeSecret(prev *pstate, secret []byte) error {
	if !prev.ends(theUser, secret) {
		return userErr("That isn't your secret for state #%d.", prev.Index)
	}
	return nil
}

// ------------------------------------------------------------------ settling

// settleSide is one side's part of the signature that closes a vault with
// both signing, on the settlement each of them builds itself.
//
// signSettle is the exchange's. On a MuSig2 vault it signs with a fresh nonce,
// whose secret half is gone once it has signed (vault_btc_musig.go).
func (d *vaultDef) signSettle(g *vgen, l *pstate, k *btcec.PrivateKey, userNonce []byte) (*wire.MsgTx, SettleResp, error) {
	tx, vp := d.settleTx(g, l), d.vaultPath(g)
	if !d.musig {
		return tx, SettleResp{ExchSig: vp.sign(tx, k)}, nil
	}
	ks, err := d.vaultSpend(tx, 0, vp.fetch())
	if err != nil {
		return nil, SettleResp{}, err
	}
	n, err := newMusigNonce(k)
	if err != nil {
		return nil, SettleResp{}, err
	}
	ps, err := ks.sign(k, n, userNonce)
	if err != nil {
		return nil, SettleResp{}, userErr("Couldn't make the MuSig2 signature: %v", err)
	}
	return tx, SettleResp{ExchNonce: n.pub(), ExchPartial: encodePartial(ps)}, nil
}

// takeSettle is the wallet's: it checks the exchange's part on the settlement
// it built itself, signs, and checks the result. nonce is the one it sent.
func (d *vaultDef) takeSettle(g *vgen, l *pstate, k *btcec.PrivateKey, nonce *musigNonce, r SettleResp) (*wire.MsgTx, error) {
	tx, vp := d.settleTx(g, l), d.vaultPath(g)
	if !d.musig {
		if !vp.okIn(tx, 0, nil, vp.exch, r.ExchSig) {
			return nil, userErr("The exchange's settlement signature doesn't check out.")
		}
		return vp.both(tx, vp.sign(tx, k), r.ExchSig), nil
	}
	ks, err := d.vaultSpend(tx, 0, vp.fetch())
	if err != nil {
		return nil, err
	}
	theirs, ok := ks.verifyPartial(r.ExchPartial, d.exch, r.ExchNonce, nonce.pub())
	if !ok {
		return nil, userErr("The exchange's MuSig2 signature for the settlement doesn't check out.")
	}
	mine, err := ks.sign(k, nonce, r.ExchNonce)
	if err != nil {
		return nil, err
	}
	sig, err := ks.combine(mine, theirs)
	if err != nil {
		return nil, userErr("The settlement signature doesn't check out: %v", err)
	}
	return withKeySig(tx, sig), nil
}

// ------------------------------------------------------------------ adding coins (a splice)

// checkSplice is the user's check that a splice the exchange built does
// what was agreed: input 0 is the vault, output 0 is the next generation's
// vault script holding exactly sats more, and nothing else of the vault's
// goes anywhere.
func (d *vaultDef) checkSplice(g *vgen, tx *wire.MsgTx, sats int64) error {
	if len(tx.TxIn) < 2 || tx.TxIn[0].PreviousOutPoint != g.vaultOut {
		return errors.New("the splice doesn't spend the vault as its first input")
	}
	for _, in := range tx.TxIn[1:] {
		if in.PreviousOutPoint == g.vaultOut {
			return errors.New("the splice spends the vault twice")
		}
	}
	next := d.vaultScript(g.num + 1)
	if len(tx.TxOut) < 1 || !bytes.Equal(tx.TxOut[0].PkScript, next) || tx.TxOut[0].Value != g.vaultAmt+sats {
		return fmt.Errorf("the splice's first output isn't the vault with %d more", sats)
	}
	for _, o := range tx.TxOut[1:] {
		if bytes.Equal(o.PkScript, next) {
			return errors.New("the splice has a second vault output")
		}
	}
	return nil
}

// newCoin is one of the exchange's coins as the wallet's own node knows it.
type newCoin struct {
	amt    int64
	script []byte
}

// checkTheirs checks the coins the exchange wants to add to the vault (all but
// the first of what the splice spends) against the wallet's own node. They
// must be of the kind (SegWit) that's signed outside the transaction's id.
// With older kinds the exchange could sign after the wallet did and so change
// the id: the coins would be in a vault output that the signed exit request
// isn't for, and nobody could leave alone.
func checkTheirs(tx *wire.MsgTx, all []spliceIn, look func(wire.OutPoint) (newCoin, error)) error {
	for i, p := range all {
		if len(tx.TxIn[i].SignatureScript) > 0 {
			return userErr("The exchange's transaction could still be changed after you sign it. Nothing was signed.")
		}
		if i == 0 {
			continue // the vault
		}
		is, err := look(p.Op)
		if err != nil {
			return err
		}
		if is.amt != p.Amt || !bytes.Equal(is.script, p.Script) {
			return userErr("The coins that the exchange wants to add aren't what it said they are. Nothing was signed.")
		}
		if !txscript.IsWitnessProgram(is.script) {
			return userErr("The exchange's transaction could still be changed after you sign it. Nothing was signed.")
		}
	}
	return nil
}

// takeSplice is the wallet's check of the splice that adds sats to generation
// g, of the exchange's own coins and for the usual fee: the transaction, the
// coins it spends, the split that follows, and the exchange's signatures on
// everything that can come after it. before are the splices signed earlier for
// the same deposit, look asks the wallet's own node about a coin, and secret is
// the wallet's own for the new state. It returns the deposit and the state that
// follow, and the splice with what it spends.
func (d *vaultDef) takeSplice(g *vgen, now split, sats int64, off CapacityOffer, secret []byte, before []chainhash.Hash, look func(wire.OutPoint) (newCoin, error)) (ng *vgen, st *pstate, tx *wire.MsgTx, fetch txscript.PrevOutputFetcher, err error) {
	no := func(err error) (*vgen, *pstate, *wire.MsgTx, txscript.PrevOutputFetcher, error) {
		return nil, nil, nil, nil, err
	}
	if tx, err = parseTxHex(off.SpliceTx); err != nil {
		return no(userErr("The exchange sent a splice that can't be read."))
	}
	if err := d.checkSplice(g, tx, sats); err != nil {
		return no(userErr("Refusing the splice: %v", err))
	}
	for _, h := range before { // (spliceNumber, vault_btc.go)
		if h == tx.TxHash() {
			return no(userErr("The exchange offered the same transaction as for your earlier request. With both signed, one of the two splits could never be given up. Nothing was signed; ask again in a moment."))
		}
	}
	other := userErr("The splice's inputs don't match what the exchange described.")
	if len(off.Prevouts) != len(tx.TxIn) || off.Prevouts[0].Op != g.vaultOut || off.Prevouts[0].Amt != g.vaultAmt {
		return no(other)
	}
	prevs := map[wire.OutPoint]*wire.TxOut{}
	for i, p := range off.Prevouts {
		if tx.TxIn[i].PreviousOutPoint != p.Op {
			return no(other)
		}
		prevs[p.Op] = wire.NewTxOut(p.Amt, p.Script)
	}
	if err := checkTheirs(tx, off.Prevouts, look); err != nil {
		return no(err)
	}
	prevs[g.vaultOut] = wire.NewTxOut(g.vaultAmt, d.vaultScript(g.num))
	ng = d.buildGen(g.num+1, wire.OutPoint{Hash: tx.TxHash(), Index: 0}, g.vaultAmt+sats, g.userDep, g.exchDep+sats)
	o := off.State
	o.RHash, o.ExchSigU = off.RHash, off.ExchSigU
	if st, err = d.takeOffer(ng, ng.num, o, now.grown(sats, capacityFee(sats)), secret); err != nil {
		return no(err)
	}
	// Everything that can follow the splice must be signed by the exchange
	// before we sign anything.
	if !d.takeGen(theExchange, ng, st, off.ExitSig, off.RefundSig, off.ExchSigU) {
		return no(userErr(badExchSig))
	}
	return ng, st, tx, txscript.NewMultiPrevOutFetcher(prevs), nil
}

// spliceHalf is what the exchange keeps while it waits for the wallet's half
// of the signature that spends the vault in a splice.
type spliceHalf struct {
	splice    *wire.MsgTx
	fetch     txscript.PrevOutputFetcher
	spliceSig []byte
	// MuSig2 vaults: the key-path signing (no secret nonce is kept)
	ks                   *keySpend
	xPartial             *musig2.PartialSignature
	userNonce, exchNonce []byte
}

// signSplice signs the vault's part of the splice tx for the exchange.
func (d *vaultDef) signSplice(g *vgen, tx *wire.MsgTx, fetch txscript.PrevOutputFetcher, k *btcec.PrivateKey, userNonce []byte) (h spliceHalf, err error) {
	h = spliceHalf{splice: tx, fetch: fetch}
	if !d.musig {
		h.spliceSig = d.vaultPath(g).signIn(tx, 0, fetch, k)
		return h, nil
	}
	// Key path: a fresh nonce signs our partial signature once and its secret
	// half is gone (vault_btc_musig.go). We keep only the public parts.
	if h.ks, err = d.vaultSpend(tx, 0, fetch); err != nil {
		return h, err
	}
	n, err := newMusigNonce(k)
	if err != nil {
		return h, err
	}
	if h.xPartial, err = h.ks.sign(k, n, userNonce); err != nil {
		return h, userErr("Couldn't make the MuSig2 signature: %v", err)
	}
	h.userNonce, h.exchNonce = userNonce, n.pub()
	return h, nil
}

// takeSpliceSig is the exchange's check of the wallet's half: the whole
// signature that sends the splice, nil if it doesn't check out.
func (d *vaultDef) takeSpliceSig(g *vgen, h *spliceHalf, sig, partial []byte) wire.TxWitness {
	if h.ks == nil {
		if vp := d.vaultPath(g); vp.okIn(h.splice, 0, h.fetch, vp.user, sig) {
			return vp.bothWitness(sig, h.spliceSig)
		}
		return nil
	}
	theirs, ok := h.ks.verifyPartial(partial, d.user, h.userNonce, h.exchNonce)
	if !ok {
		return nil
	}
	whole, err := h.ks.combine(h.xPartial, theirs)
	if err != nil {
		return nil
	}
	return wire.TxWitness{whole}
}

// ------------------------------------------------------------------ the other side's record

// After a copy of a file that's too old, the wallet takes what it misses from
// the exchange (wallet_catchup.go), or the exchange from the wallet
// (app_put_back.go). Nothing in such a record is believed: its deposits and
// states have to follow from what this side has, with the signatures on them.

var (
	errAddUp   = errors.New("deposits that don't add up")
	errOwnDep  = errors.New("it says the deposit was its own")
	errMissing = errors.New("a state is missing")
	errNoState = errors.New("a deposit without a balance")
)

// nextGen reads the record of the deposit that comes after gens. The first is
// all the user's, and the exchange adds to it later: the pay-back goes by this.
// Everyone in by has to have signed it.
func (d *vaultDef) nextGen(gens []*vgen, r genRec, by ...party) (*vgen, error) {
	if r.Amt <= 0 || r.UserDep < 0 || r.ExchDep < 0 || r.UserDep+r.ExchDep != r.Amt {
		return nil, errAddUp
	}
	if n := len(gens); n == 0 && r.ExchDep != 0 || n > 0 && r.UserDep != gens[n-1].userDep {
		return nil, errOwnDep
	}
	g := d.loadGen(len(gens), r)
	for _, p := range by {
		exit, refund := g.exitSigX, g.refundSigX
		if p == theUser {
			exit, refund = g.exitSigU, g.refundSigU
		}
		if !d.genSigned(p, g, exit, refund) {
			return nil, errors.New("the exit request isn't signed as it should be")
		}
	}
	return g, nil
}

// nextState reads the record of the state that comes after last (nil: the
// first), for one of these deposits. Its signatures and secrets are whatever
// the record says: stateSigned and ends tell.
func (d *vaultDef) nextState(gens []*vgen, last *pstate, r stateRec) (*pstate, error) {
	index, gen := 0, 0
	if last != nil {
		index, gen = last.Index+1, last.Gen
	}
	if r.Index != index || r.Gen < 0 || r.Gen >= len(gens) {
		return nil, errMissing
	}
	if r.Gen != gen && (last == nil || r.Gen != gen+1) {
		return nil, errNoState
	}
	return d.loadState(gens[r.Gen], r)
}

// wholeRecord: every deposit comes with a balance that both signed. One
// without could be anything: the user would ask for an exit from it, and
// trade on nothing.
func wholeRecord(gens []*vgen, last *pstate) error {
	if last.Gen != len(gens)-1 {
		return errNoState
	}
	return nil
}

// sameState: a record says the same as this side's own state.
func sameState(s *pstate, r stateRec) bool {
	return s.Index == r.Index && s.Gen == r.Gen && s.UserSats == r.UserSats && s.ExchSats == r.ExchSats &&
		bytes.Equal(s.rHash, r.RHash) && bytes.Equal(s.uHash, r.UHash)
}
