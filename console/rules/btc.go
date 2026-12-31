package rules

// The rules for Bitcoin and Litecoin vaults (rules/rules.go): who has to have signed
// what before a side signs, gives up a secret, or lets its coins go. How the
// signatures themselves are made is in rules/vault_btc.go, rules/vault_btc_hidden.go and
// rules/vault_btc_musig.go.

import (
	"bytes"
	"errors"
	"fmt"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr/musig2"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
)

const badExchSig = "A signature from the exchange doesn't check out. Nothing was signed."

// ------------------------------------------------------------------ signatures and secrets

// genSigned: by signed a deposit's exit request and its pay-back.
func (d *VaultDef) genSigned(by party, g *Vgen, exit, refund []byte) bool {
	vp, rp := d.VaultPath(g), d.RefundPath(g)
	return vp.OkIn(g.ExitTx, 0, nil, vp.keyOf(by), exit) && rp.OkIn(g.RefundTx, 0, nil, rp.keyOf(by), refund)
}

// SignGen makes those signatures for the side with vault key k.
func (d *VaultDef) SignGen(g *Vgen, k *btcec.PrivateKey) (exit, refund []byte) {
	return d.VaultPath(g).Sign(g.ExitTx, k), d.RefundPath(g).Sign(g.RefundTx, k)
}

// copyFor is the transaction of a state that by signs: the other side's copy.
func (s *Pstate) copyFor(by party) *wire.MsgTx {
	if by == TheUser {
		return s.Etx
	}
	return s.Utx
}

// StateSigned: by signed the other side's copy of a state of generation g.
func (d *VaultDef) StateSigned(by party, g *Vgen, s *Pstate, sig []byte) bool {
	sp := d.StatePath(g)
	return sp.OkIn(s.copyFor(by), 0, nil, sp.keyOf(by), sig)
}

// SignState makes that signature with by's vault key.
func (d *VaultDef) SignState(by party, g *Vgen, s *Pstate, k *btcec.PrivateKey) []byte {
	return d.StatePath(g).Sign(s.copyFor(by), k)
}

// SecretMatches checks a revealed secret against the hash agreed earlier.
func SecretMatches(secret, hash []byte) bool {
	return len(secret) == 32 && bytes.Equal(basics.Hash32(secret), hash)
}

// Ends: this is by's secret for the state. Whoever gave it up can't publish
// the state any more without losing its share of it.
func (s *Pstate) Ends(by party, secret []byte) bool {
	if by == TheUser {
		return SecretMatches(secret, s.UHash)
	}
	return SecretMatches(secret, s.RHash)
}

// End takes that secret, if it's the right one: a newer state replaced this one.
func (s *Pstate) End(by party, secret []byte) bool {
	if !s.Ends(by, secret) {
		return false
	}
	if by == TheUser {
		s.USecret = secret
	} else {
		s.RSecret = secret
	}
	s.Revoked = true
	return true
}

// ------------------------------------------------------------------ opening

// UsualTerms: a vault has the waiting times this wallet knows and payouts that
// the network passes on. They're the wallet's rules, not the exchange's.
func UsualTerms(delay, d2, wantDelay, wantD2 int64, exchPay []byte) error {
	if delay != wantDelay || d2 != wantD2 {
		return basics.UserErr("The exchange asked for different exit delays (%d/%d). Refusing.", delay, d2)
	}
	if !Payable(exchPay) { // our copy of a state couldn't be relayed
		return basics.UserErr("The exchange's payout address isn't a standard one. Refusing.")
	}
	return nil
}

// TakeTerms checks the exchange's answer to a wallet that wants a vault.
func TakeTerms(k talk.OpenKeysResp, hidden bool, delay, d2 int64) error {
	if err := UsualTerms(k.Delay, k.D2, delay, d2, k.ExchPay); err != nil {
		return err
	}
	if k.Hidden != hidden {
		return basics.UserErr("The exchange opened a different kind of vault than asked for. Refusing.")
	}
	if !hidden && !k.Anchors {
		return basics.UserErr("The exchange left out the small outputs that speed an exit up, so yours couldn't be sped up when fees go up. Refusing.")
	}
	return nil
}

// TakeGen takes by's signatures on everything that can follow a deposit: the
// exit request, the pay-back and its first balance. Nobody's coins go in
// before the other side has given these.
func (d *VaultDef) TakeGen(by party, g *Vgen, first *Pstate, exit, refund, state []byte) bool {
	if !d.genSigned(by, g, exit, refund) || !d.StateSigned(by, g, first, state) {
		return false
	}
	if by == TheUser {
		g.ExitSigU, g.RefundSigU, first.UserSigE = exit, refund, state
	} else {
		g.ExitSigX, g.RefundSigX, first.ExchSigU = exit, refund, state
	}
	return true
}

// ------------------------------------------------------------------ a new state

func (s *Pstate) Split() Split        { return Split{s.Index, s.UserSats, s.ExchSats} }
func offered(o talk.StateOffer) Split { return Split{o.Index, o.UserSats, o.ExchSats} }

// TakeOffer is the wallet's check of a state the exchange offers for
// generation g (the vault's number gen): exactly the split that was asked
// for, of all the coins in the vault, publishable, and signed by the exchange.
// secret is the wallet's own for it.
func (d *VaultDef) TakeOffer(g *Vgen, gen int, off talk.StateOffer, want Split, secret []byte) (*Pstate, error) {
	if err := offered(off).Agreed(want); err != nil {
		return nil, err
	}
	if len(secret) != 32 || want.total() != g.VaultAmt {
		return nil, basics.UserErr("The exchange offered a different split than agreed. Refusing.")
	}
	st, err := d.BuildState(g, off.Index, gen, off.Label, off.UserSats, off.ExchSats, off.RHash, basics.Hash32(secret))
	if err != nil {
		return nil, err
	}
	if err := tooSmall(st.Utx); err != nil {
		return nil, err
	}
	if !d.StateSigned(TheExchange, g, st, off.ExchSigU) {
		return nil, basics.UserErr("The exchange's signature on the new state doesn't check out. Nothing was signed.")
	}
	st.ExchSigU, st.USecret = off.ExchSigU, secret
	return st, nil
}

// tooSmall: the network wouldn't pass tx on, because of an output that small.
// Only an exchange from before noDust, or one that says it is, offers a state
// like that: our copy of it could never be published.
func tooSmall(tx *wire.MsgTx) error {
	for _, o := range tx.TxOut {
		if o.Value <= SendDust {
			return basics.UserErr("This would leave the exchange a share that's too little for the network to pass on, so you could never publish your new balance yourself. Buy a little less, or all there is.")
		}
	}
	return nil
}

// TakeCommit is the exchange's check of the wallet's answer to an offer: its
// signature on the exchange's copy of the new state st, and its secret for the
// old one, prev. Nothing changes yet.
func (d *VaultDef) TakeCommit(g *Vgen, st, prev *Pstate, sig, secret []byte) error {
	if !d.StateSigned(TheUser, g, st, sig) {
		return basics.UserErr("Your signature on the new state doesn't check out.")
	}
	return TakeSecret(prev, secret)
}

func TakeSecret(prev *Pstate, secret []byte) error {
	if !prev.Ends(TheUser, secret) {
		return basics.UserErr("That isn't your secret for state #%d.", prev.Index)
	}
	return nil
}

// ------------------------------------------------------------------ settling

// settleSide is one side's part of the signature that closes a vault with
// both signing, on the settlement each of them builds itself.
//
// signSettle is the exchange's. On a MuSig2 vault it signs with a fresh nonce,
// whose secret half is gone once it has signed (rules/vault_btc_musig.go).
func (d *VaultDef) SignSettle(g *Vgen, l *Pstate, k *btcec.PrivateKey, userNonce []byte) (*wire.MsgTx, talk.SettleResp, error) {
	tx, vp := d.SettleTx(g, l), d.VaultPath(g)
	if !d.Musig {
		return tx, talk.SettleResp{ExchSig: vp.Sign(tx, k)}, nil
	}
	ks, err := d.VaultSpend(tx, 0, vp.Fetch())
	if err != nil {
		return nil, talk.SettleResp{}, err
	}
	n, err := NewMusigNonce(k)
	if err != nil {
		return nil, talk.SettleResp{}, err
	}
	ps, err := ks.Sign(k, n, userNonce)
	if err != nil {
		return nil, talk.SettleResp{}, basics.UserErr("Couldn't make the MuSig2 signature: %v", err)
	}
	return tx, talk.SettleResp{ExchNonce: n.Pub(), ExchPartial: EncodePartial(ps)}, nil
}

// TakeSettle is the wallet's: it checks the exchange's part on the settlement
// it built itself, signs, and checks the result. nonce is the one it sent.
func (d *VaultDef) TakeSettle(g *Vgen, l *Pstate, k *btcec.PrivateKey, nonce *MusigNonce, r talk.SettleResp) (*wire.MsgTx, error) {
	tx, vp := d.SettleTx(g, l), d.VaultPath(g)
	if !d.Musig {
		if !vp.OkIn(tx, 0, nil, vp.Exch, r.ExchSig) {
			return nil, basics.UserErr("The exchange's settlement signature doesn't check out.")
		}
		return vp.Both(tx, vp.Sign(tx, k), r.ExchSig), nil
	}
	ks, err := d.VaultSpend(tx, 0, vp.Fetch())
	if err != nil {
		return nil, err
	}
	theirs, ok := ks.verifyPartial(r.ExchPartial, d.exch, r.ExchNonce, nonce.Pub())
	if !ok {
		return nil, basics.UserErr("The exchange's MuSig2 signature for the settlement doesn't check out.")
	}
	mine, err := ks.Sign(k, nonce, r.ExchNonce)
	if err != nil {
		return nil, err
	}
	sig, err := ks.combine(mine, theirs)
	if err != nil {
		return nil, basics.UserErr("The settlement signature doesn't check out: %v", err)
	}
	return withKeySig(tx, sig), nil
}

// ------------------------------------------------------------------ adding coins (a splice)

// CheckSplice is the user's check that a splice the exchange built does
// what was agreed: input 0 is the vault, output 0 is the next generation's
// vault script holding exactly sats more, and nothing else of the vault's
// goes anywhere.
func (d *VaultDef) CheckSplice(g *Vgen, tx *wire.MsgTx, sats int64) error {
	if len(tx.TxIn) < 2 || tx.TxIn[0].PreviousOutPoint != g.VaultOut {
		return errors.New("the splice doesn't spend the vault as its first input")
	}
	for _, in := range tx.TxIn[1:] {
		if in.PreviousOutPoint == g.VaultOut {
			return errors.New("the splice spends the vault twice")
		}
	}
	next := d.VaultScript(g.Num + 1)
	if len(tx.TxOut) < 1 || !bytes.Equal(tx.TxOut[0].PkScript, next) || tx.TxOut[0].Value != g.VaultAmt+sats {
		return fmt.Errorf("the splice's first output isn't the vault with %d more", sats)
	}
	for _, o := range tx.TxOut[1:] {
		if bytes.Equal(o.PkScript, next) {
			return errors.New("the splice has a second vault output")
		}
	}
	return nil
}

// NewCoin is one of the exchange's coins as the wallet's own node knows it.
type NewCoin struct {
	Amt    int64
	Script []byte
}

// checkTheirs checks the coins the exchange wants to add to the vault (all but
// the first of what the splice spends) against the wallet's own node. They
// must be of the kind (SegWit) that's signed outside the transaction's id.
// With older kinds the exchange could sign after the wallet did and so change
// the id: the coins would be in a vault output that the signed exit request
// isn't for, and nobody could leave alone.
func checkTheirs(tx *wire.MsgTx, all []talk.SpliceIn, look func(wire.OutPoint) (NewCoin, error)) error {
	for i, p := range all {
		if len(tx.TxIn[i].SignatureScript) > 0 {
			return basics.UserErr("The exchange's transaction could still be changed after you sign it. Nothing was signed.")
		}
		if i == 0 {
			continue // the vault
		}
		is, err := look(p.Op)
		if err != nil {
			return err
		}
		if is.Amt != p.Amt || !bytes.Equal(is.Script, p.Script) {
			return basics.UserErr("The coins that the exchange wants to add aren't what it said they are. Nothing was signed.")
		}
		if !txscript.IsWitnessProgram(is.Script) {
			return basics.UserErr("The exchange's transaction could still be changed after you sign it. Nothing was signed.")
		}
	}
	return nil
}

// TakeSplice is the wallet's check of the splice that adds sats to generation
// g, of the exchange's own coins and for the usual fee: the transaction, the
// coins it spends, the split that follows, and the exchange's signatures on
// everything that can come after it. before are the splices signed earlier for
// the same deposit, look asks the wallet's own node about a coin, and secret is
// the wallet's own for the new state. It returns the deposit and the state that
// follow, and the splice with what it spends.
func (d *VaultDef) TakeSplice(g *Vgen, now Split, sats int64, off talk.CapacityOffer, secret []byte, before []chainhash.Hash, look func(wire.OutPoint) (NewCoin, error)) (ng *Vgen, st *Pstate, tx *wire.MsgTx, fetch txscript.PrevOutputFetcher, err error) {
	no := func(err error) (*Vgen, *Pstate, *wire.MsgTx, txscript.PrevOutputFetcher, error) {
		return nil, nil, nil, nil, err
	}
	if tx, err = nodes.ParseTxHex(off.SpliceTx); err != nil {
		return no(basics.UserErr("The exchange sent a splice that can't be read."))
	}
	if err := d.CheckSplice(g, tx, sats); err != nil {
		return no(basics.UserErr("Refusing the splice: %v", err))
	}
	for _, h := range before { // (SpliceNumber, rules/vault_btc.go)
		if h == tx.TxHash() {
			return no(basics.UserErr("The exchange offered the same transaction as for your earlier request. With both signed, one of the two splits could never be given up. Nothing was signed; ask again in a moment."))
		}
	}
	other := basics.UserErr("The splice's inputs don't match what the exchange described.")
	if len(off.Prevouts) != len(tx.TxIn) || off.Prevouts[0].Op != g.VaultOut || off.Prevouts[0].Amt != g.VaultAmt {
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
	prevs[g.VaultOut] = wire.NewTxOut(g.VaultAmt, d.VaultScript(g.Num))
	ng = d.BuildGen(g.Num+1, wire.OutPoint{Hash: tx.TxHash(), Index: 0}, g.VaultAmt+sats, g.UserDep, g.ExchDep+sats)
	o := off.State
	o.RHash, o.ExchSigU = off.RHash, off.ExchSigU
	if st, err = d.TakeOffer(ng, ng.Num, o, now.Grown(sats, CapacityFee(sats)), secret); err != nil {
		return no(err)
	}
	// Everything that can follow the splice must be signed by the exchange
	// before we sign anything.
	if !d.TakeGen(TheExchange, ng, st, off.ExitSig, off.RefundSig, off.ExchSigU) {
		return no(basics.UserErr(badExchSig))
	}
	return ng, st, tx, txscript.NewMultiPrevOutFetcher(prevs), nil
}

// SpliceHalf is what the exchange keeps while it waits for the wallet's half
// of the signature that spends the vault in a splice.
type SpliceHalf struct {
	Splice    *wire.MsgTx
	fetch     txscript.PrevOutputFetcher
	spliceSig []byte
	// MuSig2 vaults: the key-path signing (no secret nonce is kept)
	ks                   *keySpend
	XPartial             *musig2.PartialSignature
	userNonce, ExchNonce []byte
}

// SignSplice signs the vault's part of the splice tx for the exchange.
func (d *VaultDef) SignSplice(g *Vgen, tx *wire.MsgTx, fetch txscript.PrevOutputFetcher, k *btcec.PrivateKey, userNonce []byte) (h SpliceHalf, err error) {
	h = SpliceHalf{Splice: tx, fetch: fetch}
	if !d.Musig {
		h.spliceSig = d.VaultPath(g).SignIn(tx, 0, fetch, k)
		return h, nil
	}
	// Key path: a fresh nonce signs our partial signature once and its secret
	// half is gone (rules/vault_btc_musig.go). We keep only the public parts.
	if h.ks, err = d.VaultSpend(tx, 0, fetch); err != nil {
		return h, err
	}
	n, err := NewMusigNonce(k)
	if err != nil {
		return h, err
	}
	if h.XPartial, err = h.ks.Sign(k, n, userNonce); err != nil {
		return h, basics.UserErr("Couldn't make the MuSig2 signature: %v", err)
	}
	h.userNonce, h.ExchNonce = userNonce, n.Pub()
	return h, nil
}

// TakeSpliceSig is the exchange's check of the wallet's half: the whole
// signature that sends the splice, nil if it doesn't check out.
func (d *VaultDef) TakeSpliceSig(g *Vgen, h *SpliceHalf, sig, partial []byte) wire.TxWitness {
	if h.ks == nil {
		if vp := d.VaultPath(g); vp.OkIn(h.Splice, 0, h.fetch, vp.User, sig) {
			return vp.BothWitness(sig, h.spliceSig)
		}
		return nil
	}
	theirs, ok := h.ks.verifyPartial(partial, d.User, h.userNonce, h.ExchNonce)
	if !ok {
		return nil
	}
	whole, err := h.ks.combine(h.XPartial, theirs)
	if err != nil {
		return nil
	}
	return wire.TxWitness{whole}
}

// ------------------------------------------------------------------ the other side's record

// After a copy of a file that's too old, the wallet takes what it misses from
// the exchange (wallet/catchup.go), or the exchange from the wallet
// (exchange/put_back.go). Nothing in such a record is believed: its deposits and
// states have to follow from what this side has, with the signatures on them.

var (
	errAddUp   = errors.New("deposits that don't add up")
	errOwnDep  = errors.New("it says the deposit was its own")
	errMissing = errors.New("a state is missing")
	errNoState = errors.New("a deposit without a balance")
)

// NextGen reads the record of the deposit that comes after gens. The first is
// all the user's, and the exchange adds to it later: the pay-back goes by this.
// Everyone in by has to have signed it.
func (d *VaultDef) NextGen(gens []*Vgen, r talk.GenRec, by ...party) (*Vgen, error) {
	if r.Amt <= 0 || r.UserDep < 0 || r.ExchDep < 0 || r.UserDep+r.ExchDep != r.Amt {
		return nil, errAddUp
	}
	if n := len(gens); n == 0 && r.ExchDep != 0 || n > 0 && r.UserDep != gens[n-1].UserDep {
		return nil, errOwnDep
	}
	g := d.LoadGen(len(gens), r)
	for _, p := range by {
		exit, refund := g.ExitSigX, g.RefundSigX
		if p == TheUser {
			exit, refund = g.ExitSigU, g.RefundSigU
		}
		if !d.genSigned(p, g, exit, refund) {
			return nil, errors.New("the exit request isn't signed as it should be")
		}
	}
	return g, nil
}

// NextState reads the record of the state that comes after last (nil: the
// first), for one of these deposits. Its signatures and secrets are whatever
// the record says: stateSigned and ends tell.
func (d *VaultDef) NextState(gens []*Vgen, last *Pstate, r talk.StateRec) (*Pstate, error) {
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
	return d.LoadState(gens[r.Gen], r)
}

// WholeRecord: every deposit comes with a balance that both signed. One
// without could be anything: the user would ask for an exit from it, and
// trade on nothing.
func WholeRecord(gens []*Vgen, last *Pstate) error {
	if last.Gen != len(gens)-1 {
		return errNoState
	}
	return nil
}

// SameState: a record says the same as this side's own state.
func SameState(s *Pstate, r talk.StateRec) bool {
	return s.Index == r.Index && s.Gen == r.Gen && s.UserSats == r.UserSats && s.ExchSats == r.ExchSats &&
		bytes.Equal(s.RHash, r.RHash) && bytes.Equal(s.UHash, r.UHash)
}
