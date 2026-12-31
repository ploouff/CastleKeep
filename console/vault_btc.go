package main

// Two-party version of the Bitcoin/Litecoin vault, for the separate exchange
// and wallet programs. Each side holds only its own private key; everything
// here is built from public keys, so both sides can build the same
// transactions independently and check the other side's signatures.
//
// The scripts and transactions are the same as in console_btc_vault.go:
//
//	V:   <user> CHECKSIGVERIFY <exch> CHECKSIG
//	E:   same 2-of-2, or <delay> CSV DROP <user> CHECKSIGVERIFY <exch> CHECKSIG (pay-back of deposits)
//	R_n: <D2> CSV DROP <exch> CHECKSIG, or SHA256 <H(r_n)> EQUALVERIFY <user> CHECKSIG
//	U_n: <D2> CSV DROP <user> CHECKSIG, or SHA256 <H(u_n)> EQUALVERIFY <exch> CHECKSIG
//
// A "generation" is one vault output with its exit request and pay-back.
// Adding exchange coins (a splice) starts a new generation.
//
// Two kinds: Taproot (the scripts are leaves, one key per side for the whole
// vault) and hidden keys (vault_btc_hidden.go: the same rules as SegWit v0 scripts,
// with new keys for every output). spendPath hides the difference from the
// rest of the code.

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
)

// vaultDef is everything both sides agree on when a vault opens.
type vaultDef struct {
	user, exch       []byte // Taproot: x-only public keys (hidden keys: unused)
	userPay, exchPay []byte // where each side's coins are paid
	userAnchor       []byte // the user's anchor output on the exit request (Taproot vaults: userPay)
	userSweep        []byte // where the user's penalty sweep pays (Taproot vaults: userPay)
	delay, d2        int64
	anchors          bool // exit requests carry an anchor output for each side (vaults opened since chain_btc_fees.go)
	musig            bool // the vault output has the MuSig2 combined key: settle and splice use the key path (vault_btc_musig.go)
	noDust           bool // an exchange's share too small for the network to pass on goes to the user (split; vaults opened since)
	ms, dl           txscript.TapLeaf
	V, E             *tapOutput

	// hidden keys (vault_btc_hidden.go)
	hidden       bool
	uc, xc       *keyChain // each side's public key chain
	ucRaw, xcRaw []byte    // the same, as sent (saved)
	hgens        map[int]*hiddenGen
	mine         map[*btcec.PrivateKey]*keyChain // private chains made from vault keys, so far
}

func newVaultDef(user, exch, userPay, exchPay []byte, delay, d2 int64) (*vaultDef, error) {
	for _, k := range [][]byte{user, exch} {
		if _, err := schnorr.ParsePubKey(k); err != nil {
			return nil, fmt.Errorf("bad public key: %v", err)
		}
	}
	ms, err := txscript.NewScriptBuilder().
		AddData(user).AddOp(txscript.OP_CHECKSIGVERIFY).
		AddData(exch).AddOp(txscript.OP_CHECKSIG).Script()
	if err != nil {
		return nil, err
	}
	dl, err := txscript.NewScriptBuilder().
		AddInt64(delay).AddOp(txscript.OP_CHECKSEQUENCEVERIFY).AddOp(txscript.OP_DROP).
		AddData(user).AddOp(txscript.OP_CHECKSIGVERIFY).
		AddData(exch).AddOp(txscript.OP_CHECKSIG).Script()
	if err != nil {
		return nil, err
	}
	d := &vaultDef{user: user, exch: exch, userPay: userPay, exchPay: exchPay, userAnchor: userPay, userSweep: userPay,
		delay: delay, d2: d2, ms: txscript.NewBaseTapLeaf(ms), dl: txscript.NewBaseTapLeaf(dl)}
	d.V = newTapOutput(d.ms)
	d.E = newTapOutput(d.ms, d.dl)
	return d, nil
}

// setMuSig2 gives the vault output the MuSig2 combined key of both sides, so
// a settlement or a splice can use the key path. The scripts stay the same.
// Vaults opened before vault_btc_musig.go keep the key path switched off.
func (d *vaultDef) setMuSig2(on bool) error {
	if d.hidden {
		if on {
			return errors.New("a hidden-key vault has no MuSig2 key path")
		}
		return nil
	}
	d.musig = on
	if !on {
		d.V = newTapOutput(d.ms)
		return nil
	}
	k, err := musigInternal(d.user, d.exch)
	if err != nil {
		return err
	}
	d.V = newTapOutputKey(k, d.ms)
	return nil
}

// vaultSpend is the key-path signing data for input idx (the vault) of tx.
func (d *vaultDef) vaultSpend(tx *wire.MsgTx, idx int, fetch txscript.PrevOutputFetcher) (*keySpend, error) {
	return newKeySpend(d.user, d.exch, d.V, tx, idx, fetch)
}

// withKeySig returns a copy of tx with a key-path witness (one signature) on input 0.
func withKeySig(tx *wire.MsgTx, sig []byte) *wire.MsgTx {
	c := tx.Copy()
	c.TxIn[0].Witness = wire.TxWitness{sig}
	return c
}

// vaultScript is generation num's vault output script.
func (d *vaultDef) vaultScript(num int) []byte {
	if d.hidden {
		return d.hgen(num).vpk
	}
	return d.V.pkScript
}

// exitScript is generation num's exit output script.
func (d *vaultDef) exitOutScript(num int) []byte {
	if d.hidden {
		return d.hgen(num).epk
	}
	return d.E.pkScript
}

// vgen is one generation: the vault output, its exit request and pay-back.
type vgen struct {
	num              int // 0 for the opening deposit, then one more for each splice
	vaultOut         wire.OutPoint
	vaultAmt         int64
	userDep, exchDep int64
	exitTx           *wire.MsgTx
	exitAmt          int64
	refundTx         *wire.MsgTx
	// signatures, filled in as they are exchanged
	exitSigU, exitSigX     []byte
	refundSigU, refundSigX []byte

	there bool // the exchange: vaultOut is on the chain and pays the vault vaultAmt (tradable)
}

func (d *vaultDef) buildGen(num int, out wire.OutPoint, amt, userDep, exchDep int64) *vgen {
	g := &vgen{num: num, vaultOut: out, vaultAmt: amt, userDep: userDep, exchDep: exchDep}
	g.exitTx = wire.NewMsgTx(2)
	g.exitTx.AddTxIn(wire.NewTxIn(&out, nil, nil))
	g.exitAmt = amt - txFee
	if d.anchors {
		g.exitAmt -= 2 * anchorAmt
	}
	g.exitTx.AddTxOut(wire.NewTxOut(g.exitAmt, d.exitOutScript(num)))
	if d.anchors {
		// One small output for each side, so either can speed the exit
		// request up with a child transaction (child pays for parent).
		g.exitTx.AddTxOut(wire.NewTxOut(anchorAmt, d.userAnchor))
		g.exitTx.AddTxOut(wire.NewTxOut(anchorAmt, d.exchPay))
	}
	g.refundTx, _, _, _, _ = d.split(g.exitOut(), g.exitAmt, userDep, exchDep, d.userPay, d.exchPay)
	g.refundTx.TxIn[0].Sequence = uint32(d.delay)
	return g
}

// split is splitPayout under this vault's rules. The network doesn't pass on a
// transaction with an output as small as sendDust, so a state that leaves the
// exchange so little could never be published: it goes to the user instead.
// (The user's share never comes out that small: see splitPayout.)
func (d *vaultDef) split(prev wire.OutPoint, amt, user, exch int64, us, xs []byte) (tx *wire.MsgTx, ui int, ua int64, ei int, ea int64) {
	tx, ui, ua, ei, ea = splitPayout(prev, amt, user, exch, us, xs)
	if d.noDust && ui >= 0 && ei >= 0 && ea <= sendDust {
		return splitPayout(prev, amt, user+exch, 0, us, xs)
	}
	return
}

func (g *vgen) exitOut() wire.OutPoint { return wire.OutPoint{Hash: g.exitTx.TxHash(), Index: 0} }

// revOut is a revocable output: its owner after D2 blocks, or the other side
// with the owner's secret for that state.
type revOut struct {
	pk       []byte // the output script
	own, rev txscript.TapLeaf
	out      *tapOutput // Taproot
	ws       []byte     // hidden keys: the witness script
	kind, n  uint32     // hidden keys: which keys
	owner    []byte     // hidden keys: the owner's key
	other    []byte     // hidden keys: the other side's key
}

func (d *vaultDef) revOutput(kind uint32, n int, owner, other, hash []byte) (revOut, error) {
	if d.hidden {
		var o, x []byte
		switch kind {
		case kcR: // the exchange's share: the exchange owns it
			o, x = d.xc.pub(kcR, uint32(n)), d.uc.pub(kcR, uint32(n))
		default: // kcU: the user's share
			o, x = d.uc.pub(kcU, uint32(n)), d.xc.pub(kcU, uint32(n))
		}
		ws := revScript(d.d2, o, x, hash)
		return revOut{pk: p2wsh(ws), ws: ws, kind: kind, n: uint32(n), owner: o, other: x}, nil
	}
	ol, err := txscript.NewScriptBuilder().
		AddInt64(d.d2).AddOp(txscript.OP_CHECKSEQUENCEVERIFY).AddOp(txscript.OP_DROP).
		AddData(owner).AddOp(txscript.OP_CHECKSIG).Script()
	if err != nil {
		return revOut{}, err
	}
	rl, err := txscript.NewScriptBuilder().
		AddOp(txscript.OP_SHA256).AddData(hash).AddOp(txscript.OP_EQUALVERIFY).
		AddData(other).AddOp(txscript.OP_CHECKSIG).Script()
	if err != nil {
		return revOut{}, err
	}
	r := revOut{own: txscript.NewBaseTapLeaf(ol), rev: txscript.NewBaseTapLeaf(rl)}
	r.out = newTapOutput(r.own, r.rev)
	r.pk = r.out.pkScript
	return r, nil
}

// pstate is one signed split. Both copies pay out from the generation's
// exit output: the exchange's copy (etx: user share to the user's wallet,
// exchange share to R) and the user's copy (utx: exchange share to the
// exchange, user share to U).
type pstate struct {
	Index, Gen         int
	Label              string
	UserSats, ExchSats int64
	rHash, uHash       []byte
	R, U               revOut
	etx, utx           *wire.MsgTx
	rIdx, uIdx         int
	rAmt, uAmt         int64
	userSigE           []byte // the user's signature on the exchange's copy
	exchSigU           []byte // the exchange's signature on the user's copy
	rSecret, uSecret   []byte // each side knows its own; the other's once revoked
	revoked            bool
}

func (d *vaultDef) buildState(g *vgen, idx, gen int, label string, user, exch int64, rHash, uHash []byte) (*pstate, error) {
	if len(rHash) != 32 || len(uHash) != 32 {
		return nil, errors.New("revocation hashes must be 32 bytes")
	}
	if user < 0 || exch < 0 || user+exch != g.vaultAmt {
		return nil, fmt.Errorf("split %d + %d doesn't add up to the vault's %d", user, exch, g.vaultAmt)
	}
	if idx < 0 {
		return nil, errors.New("bad state number")
	}
	s := &pstate{Index: idx, Gen: gen, Label: label, UserSats: user, ExchSats: exch, rHash: rHash, uHash: uHash}
	var err error
	if s.R, err = d.revOutput(kcR, idx, d.exch, d.user, rHash); err != nil {
		return nil, err
	}
	if s.U, err = d.revOutput(kcU, idx, d.user, d.exch, uHash); err != nil {
		return nil, err
	}
	s.etx, _, _, s.rIdx, s.rAmt = d.split(g.exitOut(), g.exitAmt, user, exch, d.userPay, s.R.pk)
	s.utx, s.uIdx, s.uAmt, _, _ = d.split(g.exitOut(), g.exitAmt, user, exch, s.U.pk, d.exchPay)
	return s, nil
}

func (s *pstate) rOut() wire.OutPoint {
	return wire.OutPoint{Hash: s.etx.TxHash(), Index: uint32(s.rIdx)}
}
func (s *pstate) uOut() wire.OutPoint {
	return wire.OutPoint{Hash: s.utx.TxHash(), Index: uint32(s.uIdx)}
}

// ------------------------------------------------------------------ spending

// spendPath is one way to spend a vault output: what a signature covers,
// whose keys sign, and how the witness is put together. A Taproot vault
// spends through a script leaf; a hidden-key vault through a SegWit v0
// script, choosing an IF branch where the script has two ways.
type spendPath struct {
	d          *vaultDef
	pkScript   []byte // the output being spent
	amt        int64
	user, exch []byte // the keys this path checks (Taproot: x-only; hidden: compressed)
	// Taproot
	tap  *tapOutput
	leaf txscript.TapLeaf
	// hidden keys
	ws                   []byte // the witness script
	sel                  []byte // the IF branch (nil: the script has no IF)
	userKind, exchKind   uint32 // which key of each side's chain signs
	userIndex, exchIndex uint32
}

// vaultPath: both sides spend generation g's vault output (exit request,
// settlement, splice).
func (d *vaultDef) vaultPath(g *vgen) spendPath {
	p := spendPath{d: d, pkScript: d.vaultScript(g.num), amt: g.vaultAmt}
	if d.hidden {
		h := d.hgen(g.num)
		p.user, p.exch, p.ws = h.vu, h.vx, h.vws
		p.userKind, p.exchKind, p.userIndex, p.exchIndex = kcVault, kcVault, uint32(g.num), uint32(g.num)
		return p
	}
	p.user, p.exch, p.tap, p.leaf = d.user, d.exch, d.V, d.ms
	return p
}

// exitPath: both sides spend generation g's exit output, as a state payout
// (refund false) or as the pay-back after the delay (refund true).
func (d *vaultDef) exitPath(g *vgen, refund bool) spendPath {
	p := spendPath{d: d, pkScript: d.exitOutScript(g.num), amt: g.exitAmt}
	if d.hidden {
		h := d.hgen(g.num)
		p.user, p.exch, p.ws, p.sel = h.eu, h.ex, h.ews, branchSecond
		if refund {
			p.sel = branchFirst
		}
		p.userKind, p.exchKind, p.userIndex, p.exchIndex = kcExit, kcExit, uint32(g.num), uint32(g.num)
		return p
	}
	p.user, p.exch, p.tap, p.leaf = d.user, d.exch, d.E, d.ms
	if refund {
		p.leaf = d.dl
	}
	return p
}

func (d *vaultDef) statePath(g *vgen) spendPath  { return d.exitPath(g, false) }
func (d *vaultDef) refundPath(g *vgen) spendPath { return d.exitPath(g, true) }

// ownPath: the owner takes a revocable output alone after D2 blocks.
// revPath: the other side takes it with the owner's secret.
func (r revOut) ownPath(d *vaultDef, amt int64) spendPath { return r.path(d, amt, true) }
func (r revOut) revPath(d *vaultDef, amt int64) spendPath { return r.path(d, amt, false) }

func (r revOut) path(d *vaultDef, amt int64, own bool) spendPath {
	p := spendPath{d: d, pkScript: r.pk, amt: amt}
	if !d.hidden {
		p.tap, p.leaf = r.out, r.own
		if !own {
			p.leaf = r.rev
		}
		return p
	}
	p.ws, p.sel = r.ws, branchFirst
	// The one key that signs, for whichever side it belongs to.
	ownerIsExch := r.kind == kcR
	signerIsExch := ownerIsExch == own
	key := r.owner
	if !own {
		p.sel, key = branchSecond, r.other
	}
	if signerIsExch {
		p.exch, p.exchKind, p.exchIndex = key, r.kind, r.n
	} else {
		p.user, p.userKind, p.userIndex = key, r.kind, r.n
	}
	return p
}

func (p spendPath) fetch() txscript.PrevOutputFetcher {
	return txscript.NewCannedPrevOutputFetcher(p.pkScript, p.amt)
}

func (p spendPath) sigHash(tx *wire.MsgTx, idx int, fetch txscript.PrevOutputFetcher) ([]byte, error) {
	if fetch == nil {
		fetch = p.fetch()
	}
	hashes := txscript.NewTxSigHashes(tx, fetch)
	if p.tap != nil {
		return txscript.CalcTapscriptSignaturehash(hashes, txscript.SigHashDefault, tx, idx, fetch, p.leaf)
	}
	return txscript.CalcWitnessSigHash(p.ws, hashes, txscript.SigHashAll, tx, idx, p.amt)
}

// signer is the private key that signs this path for the side whose vault
// key is k: k itself (Taproot), or the key from its chain (hidden keys).
func (p spendPath) signer(k *btcec.PrivateKey) *btcec.PrivateKey {
	if p.tap != nil {
		return k
	}
	c := p.d.mine[k]
	if c == nil {
		var err error
		if c, err = privateChain(k); err != nil {
			panic(err)
		}
		if p.d.mine == nil {
			p.d.mine = map[*btcec.PrivateKey]*keyChain{}
		}
		p.d.mine[k] = c
	}
	// Which side k belongs to: the one whose chain it makes. A side whose
	// key isn't part of this path can't sign it.
	switch {
	case bytes.Equal(c.public(), p.d.ucRaw) && p.user != nil:
		return c.priv(p.userKind, p.userIndex)
	case bytes.Equal(c.public(), p.d.xcRaw) && p.exch != nil:
		return c.priv(p.exchKind, p.exchIndex)
	}
	panic("this key can't sign this way of spending the output")
}

// signIn is the signature of the side with vault key k on input idx of tx
// (fetch: every input's previous output; nil for a one-input transaction).
func (p spendPath) signIn(tx *wire.MsgTx, idx int, fetch txscript.PrevOutputFetcher, k *btcec.PrivateKey) []byte {
	h, err := p.sigHash(tx, idx, fetch)
	if err != nil {
		panic(err)
	}
	key := p.signer(k)
	if p.tap == nil {
		return ecdsaSig(key, h)
	}
	sig, err := schnorr.Sign(key, h)
	if err != nil {
		panic(err)
	}
	return sig.Serialize()
}

// sign signs input 0 of tx.
func (p spendPath) sign(tx *wire.MsgTx, k *btcec.PrivateKey) []byte { return p.signIn(tx, 0, nil, k) }

// okIn reports whether sig is pub's valid signature on input idx of tx.
func (p spendPath) okIn(tx *wire.MsgTx, idx int, fetch txscript.PrevOutputFetcher, pub, sig []byte) bool {
	if len(pub) == 0 {
		return false
	}
	h, err := p.sigHash(tx, idx, fetch)
	if err != nil {
		return false
	}
	if p.tap == nil {
		return ecdsaOK(pub, sig, h)
	}
	if len(sig) != 64 {
		return false
	}
	pk, err := schnorr.ParsePubKey(pub)
	if err != nil {
		return false
	}
	s, err := schnorr.ParseSignature(sig)
	return err == nil && s.Verify(h, pk)
}

// keyOf is the key that checks one side's signature on this path.
func (p spendPath) keyOf(by party) []byte {
	if by == theUser {
		return p.user
	}
	return p.exch
}

// bothWitness is the witness when both sides sign.
func (p spendPath) bothWitness(userSig, exchSig []byte) wire.TxWitness {
	if p.tap != nil {
		return wire.TxWitness{exchSig, userSig, p.leaf.Script, p.tap.controlBlock(p.leaf)}
	}
	w := wire.TxWitness{exchSig, userSig}
	if p.sel != nil {
		w = append(w, p.sel)
	}
	return append(w, p.ws)
}

// aloneWitness is the witness when one side signs a revocable output (extra:
// the secret, on the revocation path).
func (p spendPath) aloneWitness(sig []byte, extra ...[]byte) wire.TxWitness {
	w := append(wire.TxWitness{sig}, extra...)
	if p.tap != nil {
		return append(w, p.leaf.Script, p.tap.controlBlock(p.leaf))
	}
	return append(w, p.sel, p.ws)
}

// both returns a copy of tx with both signatures on input 0.
func (p spendPath) both(tx *wire.MsgTx, userSig, exchSig []byte) *wire.MsgTx {
	c := tx.Copy()
	c.TxIn[0].Witness = p.bothWitness(userSig, exchSig)
	return c
}

// sweepTx spends a revocable output alone through p after seq blocks,
// paying payTo; extra is the secret on the revocation path.
func (p spendPath) sweepTx(prev wire.OutPoint, seq int64, k *btcec.PrivateKey, payTo []byte, extra ...[]byte) *wire.MsgTx {
	tx := wire.NewMsgTx(2)
	in := wire.NewTxIn(&prev, nil, nil)
	if seq > 0 {
		in.Sequence = uint32(seq)
	}
	tx.AddTxIn(in)
	tx.AddTxOut(wire.NewTxOut(p.amt-txFee, payTo))
	tx.TxIn[0].Witness = p.aloneWitness(p.sign(tx, k), extra...)
	return tx
}

func (d *vaultDef) signedExit(g *vgen) *wire.MsgTx {
	return d.vaultPath(g).both(g.exitTx, g.exitSigU, g.exitSigX)
}
func (d *vaultDef) signedRefund(g *vgen) *wire.MsgTx {
	return d.refundPath(g).both(g.refundTx, g.refundSigU, g.refundSigX)
}

// signedState is by's own copy of a state (the other side signed it when it was
// agreed), signed with by's vault key and ready to send.
func (d *vaultDef) signedState(by party, g *vgen, s *pstate, k *btcec.PrivateKey) *wire.MsgTx {
	sp := d.statePath(g)
	if by == theUser {
		return sp.both(s.utx, sp.sign(s.utx, k), s.exchSigU)
	}
	return sp.both(s.etx, s.userSigE, sp.sign(s.etx, k))
}

// settleTx is the cooperative close: the vault output pays the latest split directly.
func (d *vaultDef) settleTx(g *vgen, s *pstate) *wire.MsgTx {
	tx, _, _, _, _ := d.split(g.vaultOut, g.vaultAmt, s.UserSats, s.ExchSats, d.userPay, d.exchPay)
	return tx
}

// ------------------------------------------------------------------ splice

// spliceIn is one of the exchange's wallet coins going into a splice.
type spliceIn struct {
	Op     wire.OutPoint
	Amt    int64
	Script []byte
}

// buildSplice spends the vault output and the exchange's coins into a bigger
// vault output for the next generation (the same scripts on a Taproot vault;
// new keys on a hidden-key vault). The exchange pays the fee.
func (d *vaultDef) buildSplice(g *vgen, ins []spliceIn, change []byte, sats int64) (*wire.MsgTx, txscript.PrevOutputFetcher, error) {
	tx := wire.NewMsgTx(2)
	tx.AddTxIn(wire.NewTxIn(&g.vaultOut, nil, nil))
	prevs := map[wire.OutPoint]*wire.TxOut{g.vaultOut: wire.NewTxOut(g.vaultAmt, d.vaultScript(g.num))}
	var in int64
	for _, u := range ins {
		op := u.Op
		tx.AddTxIn(wire.NewTxIn(&op, nil, nil))
		prevs[op] = wire.NewTxOut(u.Amt, u.Script)
		in += u.Amt
	}
	if in < sats+txFee {
		return nil, nil, fmt.Errorf("the exchange's coins (%d) don't cover %d plus the fee", in, sats)
	}
	tx.AddTxOut(wire.NewTxOut(g.vaultAmt+sats, d.vaultScript(g.num+1)))
	if ch := in - sats - txFee; ch > 546 {
		tx.AddTxOut(wire.NewTxOut(ch, change))
	}
	return tx, txscript.NewMultiPrevOutFetcher(prevs), nil
}

// spliceNumber goes into a splice's lock time, where it changes nothing but
// the transaction's number: a time long past, different for every request. If
// the exchange forgets a request (it was restarted) and gets the same one
// again, the new splice would otherwise be the very same transaction, with
// two different states signed for it. Only one of them would ever be given up,
// so the wallet doesn't sign such a pair (Capacity).
var spliceNumber = func() uint32 {
	var b [4]byte
	rand.Read(b[:])
	return 500_000_000 + binary.BigEndian.Uint32(b[:])%1_000_000_000 // 1985 to 2017
}

// ------------------------------------------------------------------ what came of its outputs

// never: nobody can leave the vault from generation g's output any more.
// Either a block has something else that spent that output, or the splice that
// makes it can't come any more, because a block has something else that spent
// the output before it (or what makes that one, and so on). missed can't tell
// the second for a payment further down such a chain: when the first of them is
// thrown out, the node forgets them all, and doesn't know what the later ones
// were to spend.
func never(c *chainConn, gens []*vgen, g int) bool {
	if g < 0 || g >= len(gens) {
		return false
	}
	if c.missed(gens[g].exitTx) {
		return true
	}
	for ; g > 0; g-- {
		splice, before := gens[g].vaultOut.Hash, gens[g-1].vaultOut
		if !c.unknownID(splice) {
			return false
		}
		if n, _ := c.seen(before.Hash); n > 0 && c.spent(before) && c.unknownID(splice) {
			return true
		}
	}
	return false
}

// undone: what closed a vault, from generation g's output, isn't there any more
// and hasn't been in a block: something else came first, or nobody sends it.
// What this program sent itself it sends again (sendAgain), so that only counts
// as undone when it can't come any more. The vault is as it was before, then,
// and if that payment does come back, it's noticed like the first time.
func undone(c *chainConn, tx *wire.MsgTx, gens []*vgen, g int) bool {
	if tx == nil || !c.unknown(tx) {
		return false
	}
	if c.missed(tx) || never(c, gens, g) {
		return true
	}
	hash := tx.TxHash()
	for _, t := range c.sent {
		if t.TxHash() == hash {
			return false
		}
	}
	return c.unknown(tx)
}
