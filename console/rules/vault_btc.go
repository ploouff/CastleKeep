package rules

// Two-party version of the Bitcoin/Litecoin vault, for the separate exchange
// and wallet programs. Each side holds only its own private key; everything
// here is built from public keys, so both sides can build the same
// transactions independently and check the other side's signatures.
//
// The scripts and transactions are the same as in demo/btc_vault.go:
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
// vault) and hidden keys (rules/vault_btc_hidden.go: the same rules as SegWit v0 scripts,
// with new keys for every output). SpendPath hides the difference from the
// rest of the code.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
)

// VaultDef is everything both sides agree on when a vault opens.
type VaultDef struct {
	User, exch       []byte // Taproot: x-only public keys (hidden keys: unused)
	UserPay, ExchPay []byte // where each side's coins are paid
	UserAnchor       []byte // the user's anchor output on the exit request (Taproot vaults: userPay)
	UserSweep        []byte // where the user's penalty sweep pays (Taproot vaults: userPay)
	Delay, D2        int64
	Anchors          bool // exit requests carry an anchor output for each side (vaults opened since nodes/btc_fees.go)
	Musig            bool // the vault output has the MuSig2 combined key: settle and splice use the key path (rules/vault_btc_musig.go)
	NoDust           bool // an exchange's share too small for the network to pass on goes to the user (split; vaults opened since)
	ms, dl           txscript.TapLeaf
	V, E             *TapOutput

	// hidden keys (rules/vault_btc_hidden.go)
	Hidden       bool
	uc, xc       *keyChain // each side's public key chain
	UcRaw, xcRaw []byte    // the same, as sent (saved)
	hgens        map[int]*hiddenGen
	mine         map[*btcec.PrivateKey]*keyChain // private chains made from vault keys, so far
}

func NewVaultDef(user, exch, userPay, exchPay []byte, delay, d2 int64) (*VaultDef, error) {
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
	d := &VaultDef{User: user, exch: exch, UserPay: userPay, ExchPay: exchPay, UserAnchor: userPay, UserSweep: userPay,
		Delay: delay, D2: d2, ms: txscript.NewBaseTapLeaf(ms), dl: txscript.NewBaseTapLeaf(dl)}
	d.V = NewTapOutput(d.ms)
	d.E = NewTapOutput(d.ms, d.dl)
	return d, nil
}

// SetMuSig2 gives the vault output the MuSig2 combined key of both sides, so
// a settlement or a splice can use the key path. The scripts stay the same.
// Vaults opened before rules/vault_btc_musig.go keep the key path switched off.
func (d *VaultDef) SetMuSig2(on bool) error {
	if d.Hidden {
		if on {
			return errors.New("a hidden-key vault has no MuSig2 key path")
		}
		return nil
	}
	d.Musig = on
	if !on {
		d.V = NewTapOutput(d.ms)
		return nil
	}
	k, err := MusigInternal(d.User, d.exch)
	if err != nil {
		return err
	}
	d.V = NewTapOutputKey(k, d.ms)
	return nil
}

// VaultSpend is the key-path signing data for input idx (the vault) of tx.
func (d *VaultDef) VaultSpend(tx *wire.MsgTx, idx int, fetch txscript.PrevOutputFetcher) (*keySpend, error) {
	return NewKeySpend(d.User, d.exch, d.V, tx, idx, fetch)
}

// withKeySig returns a copy of tx with a key-path witness (one signature) on input 0.
func withKeySig(tx *wire.MsgTx, sig []byte) *wire.MsgTx {
	c := tx.Copy()
	c.TxIn[0].Witness = wire.TxWitness{sig}
	return c
}

// VaultScript is generation num's vault output script.
func (d *VaultDef) VaultScript(num int) []byte {
	if d.Hidden {
		return d.Hgen(num).Vpk
	}
	return d.V.PkScript
}

// exitScript is generation num's exit output script.
func (d *VaultDef) ExitOutScript(num int) []byte {
	if d.Hidden {
		return d.Hgen(num).Epk
	}
	return d.E.PkScript
}

// Vgen is one generation: the vault output, its exit request and pay-back.
type Vgen struct {
	Num              int // 0 for the opening deposit, then one more for each splice
	VaultOut         wire.OutPoint
	VaultAmt         int64
	UserDep, ExchDep int64
	ExitTx           *wire.MsgTx
	ExitAmt          int64
	RefundTx         *wire.MsgTx
	// signatures, filled in as they are exchanged
	ExitSigU, ExitSigX     []byte
	RefundSigU, RefundSigX []byte

	There bool // the exchange: vaultOut is on the chain and pays the vault vaultAmt (tradable)
}

func (d *VaultDef) BuildGen(num int, out wire.OutPoint, amt, userDep, exchDep int64) *Vgen {
	g := &Vgen{Num: num, VaultOut: out, VaultAmt: amt, UserDep: userDep, ExchDep: exchDep}
	g.ExitTx = wire.NewMsgTx(2)
	g.ExitTx.AddTxIn(wire.NewTxIn(&out, nil, nil))
	g.ExitAmt = amt - nodes.TxFee
	if d.Anchors {
		g.ExitAmt -= 2 * nodes.AnchorAmt
	}
	g.ExitTx.AddTxOut(wire.NewTxOut(g.ExitAmt, d.ExitOutScript(num)))
	if d.Anchors {
		// One small output for each side, so either can speed the exit
		// request up with a child transaction (child pays for parent).
		g.ExitTx.AddTxOut(wire.NewTxOut(nodes.AnchorAmt, d.UserAnchor))
		g.ExitTx.AddTxOut(wire.NewTxOut(nodes.AnchorAmt, d.ExchPay))
	}
	g.RefundTx, _, _, _, _ = d.split(g.ExitOut(), g.ExitAmt, userDep, exchDep, d.UserPay, d.ExchPay)
	g.RefundTx.TxIn[0].Sequence = uint32(d.Delay)
	return g
}

// split is SplitPayout under this vault's rules. The network doesn't pass on a
// transaction with an output as small as SendDust, so a state that leaves the
// exchange so little could never be published: it goes to the user instead.
// (The user's share never comes out that small: see SplitPayout.)
func (d *VaultDef) split(prev wire.OutPoint, amt, user, exch int64, us, xs []byte) (tx *wire.MsgTx, ui int, ua int64, ei int, ea int64) {
	tx, ui, ua, ei, ea = SplitPayout(prev, amt, user, exch, us, xs)
	if d.NoDust && ui >= 0 && ei >= 0 && ea <= SendDust {
		return SplitPayout(prev, amt, user+exch, 0, us, xs)
	}
	return
}

func (g *Vgen) ExitOut() wire.OutPoint { return wire.OutPoint{Hash: g.ExitTx.TxHash(), Index: 0} }

// revOut is a revocable output: its owner after D2 blocks, or the other side
// with the owner's secret for that state.
type revOut struct {
	Pk       []byte // the output script
	own, rev txscript.TapLeaf
	out      *TapOutput // Taproot
	Ws       []byte     // hidden keys: the witness script
	kind, n  uint32     // hidden keys: which keys
	owner    []byte     // hidden keys: the owner's key
	other    []byte     // hidden keys: the other side's key
}

func (d *VaultDef) revOutput(kind uint32, n int, owner, other, hash []byte) (revOut, error) {
	if d.Hidden {
		var o, x []byte
		switch kind {
		case kcR: // the exchange's share: the exchange owns it
			o, x = d.xc.pub(kcR, uint32(n)), d.uc.pub(kcR, uint32(n))
		default: // kcU: the user's share
			o, x = d.uc.pub(kcU, uint32(n)), d.xc.pub(kcU, uint32(n))
		}
		ws := revScript(d.D2, o, x, hash)
		return revOut{Pk: P2wsh(ws), Ws: ws, kind: kind, n: uint32(n), owner: o, other: x}, nil
	}
	ol, err := txscript.NewScriptBuilder().
		AddInt64(d.D2).AddOp(txscript.OP_CHECKSEQUENCEVERIFY).AddOp(txscript.OP_DROP).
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
	r.out = NewTapOutput(r.own, r.rev)
	r.Pk = r.out.PkScript
	return r, nil
}

// Pstate is one signed split. Both copies pay out from the generation's
// exit output: the exchange's copy (etx: user share to the user's wallet,
// exchange share to R) and the user's copy (utx: exchange share to the
// exchange, user share to U).
type Pstate struct {
	Index, Gen         int
	Label              string
	UserSats, ExchSats int64
	RHash, UHash       []byte
	R, U               revOut
	Etx, Utx           *wire.MsgTx
	RIdx, UIdx         int
	RAmt, UAmt         int64
	UserSigE           []byte // the user's signature on the exchange's copy
	ExchSigU           []byte // the exchange's signature on the user's copy
	RSecret, USecret   []byte // each side knows its own; the other's once revoked
	Revoked            bool
}

func (d *VaultDef) BuildState(g *Vgen, idx, gen int, label string, user, exch int64, rHash, uHash []byte) (*Pstate, error) {
	if len(rHash) != 32 || len(uHash) != 32 {
		return nil, errors.New("revocation hashes must be 32 bytes")
	}
	if user < 0 || exch < 0 || user+exch != g.VaultAmt {
		return nil, fmt.Errorf("split %d + %d doesn't add up to the vault's %d", user, exch, g.VaultAmt)
	}
	if idx < 0 {
		return nil, errors.New("bad state number")
	}
	s := &Pstate{Index: idx, Gen: gen, Label: label, UserSats: user, ExchSats: exch, RHash: rHash, UHash: uHash}
	var err error
	if s.R, err = d.revOutput(kcR, idx, d.exch, d.User, rHash); err != nil {
		return nil, err
	}
	if s.U, err = d.revOutput(kcU, idx, d.User, d.exch, uHash); err != nil {
		return nil, err
	}
	s.Etx, _, _, s.RIdx, s.RAmt = d.split(g.ExitOut(), g.ExitAmt, user, exch, d.UserPay, s.R.Pk)
	s.Utx, s.UIdx, s.UAmt, _, _ = d.split(g.ExitOut(), g.ExitAmt, user, exch, s.U.Pk, d.ExchPay)
	return s, nil
}

func (s *Pstate) ROut() wire.OutPoint {
	return wire.OutPoint{Hash: s.Etx.TxHash(), Index: uint32(s.RIdx)}
}
func (s *Pstate) UOut() wire.OutPoint {
	return wire.OutPoint{Hash: s.Utx.TxHash(), Index: uint32(s.UIdx)}
}

// ------------------------------------------------------------------ spending

// SpendPath is one way to spend a vault output: what a signature covers,
// whose keys sign, and how the witness is put together. A Taproot vault
// spends through a script leaf; a hidden-key vault through a SegWit v0
// script, choosing an IF branch where the script has two ways.
type SpendPath struct {
	d          *VaultDef
	PkScript   []byte // the output being spent
	Amt        int64
	User, Exch []byte // the keys this path checks (Taproot: x-only; hidden: compressed)
	// Taproot
	Tap  *TapOutput
	Leaf txscript.TapLeaf
	// hidden keys
	Ws                   []byte // the witness script
	sel                  []byte // the IF branch (nil: the script has no IF)
	userKind, exchKind   uint32 // which key of each side's chain signs
	userIndex, exchIndex uint32
}

// VaultPath: both sides spend generation g's vault output (exit request,
// settlement, splice).
func (d *VaultDef) VaultPath(g *Vgen) SpendPath {
	p := SpendPath{d: d, PkScript: d.VaultScript(g.Num), Amt: g.VaultAmt}
	if d.Hidden {
		h := d.Hgen(g.Num)
		p.User, p.Exch, p.Ws = h.vu, h.vx, h.Vws
		p.userKind, p.exchKind, p.userIndex, p.exchIndex = kcVault, kcVault, uint32(g.Num), uint32(g.Num)
		return p
	}
	p.User, p.Exch, p.Tap, p.Leaf = d.User, d.exch, d.V, d.ms
	return p
}

// ExitPath: both sides spend generation g's exit output, as a state payout
// (refund false) or as the pay-back after the delay (refund true).
func (d *VaultDef) ExitPath(g *Vgen, refund bool) SpendPath {
	p := SpendPath{d: d, PkScript: d.ExitOutScript(g.Num), Amt: g.ExitAmt}
	if d.Hidden {
		h := d.Hgen(g.Num)
		p.User, p.Exch, p.Ws, p.sel = h.eu, h.ex, h.Ews, branchSecond
		if refund {
			p.sel = branchFirst
		}
		p.userKind, p.exchKind, p.userIndex, p.exchIndex = kcExit, kcExit, uint32(g.Num), uint32(g.Num)
		return p
	}
	p.User, p.Exch, p.Tap, p.Leaf = d.User, d.exch, d.E, d.ms
	if refund {
		p.Leaf = d.dl
	}
	return p
}

func (d *VaultDef) StatePath(g *Vgen) SpendPath  { return d.ExitPath(g, false) }
func (d *VaultDef) RefundPath(g *Vgen) SpendPath { return d.ExitPath(g, true) }

// OwnPath: the owner takes a revocable output alone after D2 blocks.
// revPath: the other side takes it with the owner's secret.
func (r revOut) OwnPath(d *VaultDef, amt int64) SpendPath { return r.Path(d, amt, true) }
func (r revOut) RevPath(d *VaultDef, amt int64) SpendPath { return r.Path(d, amt, false) }

func (r revOut) Path(d *VaultDef, amt int64, own bool) SpendPath {
	p := SpendPath{d: d, PkScript: r.Pk, Amt: amt}
	if !d.Hidden {
		p.Tap, p.Leaf = r.out, r.own
		if !own {
			p.Leaf = r.rev
		}
		return p
	}
	p.Ws, p.sel = r.Ws, branchFirst
	// The one key that signs, for whichever side it belongs to.
	ownerIsExch := r.kind == kcR
	signerIsExch := ownerIsExch == own
	key := r.owner
	if !own {
		p.sel, key = branchSecond, r.other
	}
	if signerIsExch {
		p.Exch, p.exchKind, p.exchIndex = key, r.kind, r.n
	} else {
		p.User, p.userKind, p.userIndex = key, r.kind, r.n
	}
	return p
}

func (p SpendPath) Fetch() txscript.PrevOutputFetcher {
	return txscript.NewCannedPrevOutputFetcher(p.PkScript, p.Amt)
}

func (p SpendPath) sigHash(tx *wire.MsgTx, idx int, fetch txscript.PrevOutputFetcher) ([]byte, error) {
	if fetch == nil {
		fetch = p.Fetch()
	}
	hashes := txscript.NewTxSigHashes(tx, fetch)
	if p.Tap != nil {
		return txscript.CalcTapscriptSignaturehash(hashes, txscript.SigHashDefault, tx, idx, fetch, p.Leaf)
	}
	return txscript.CalcWitnessSigHash(p.Ws, hashes, txscript.SigHashAll, tx, idx, p.Amt)
}

// Signer is the private key that signs this path for the side whose vault
// key is k: k itself (Taproot), or the key from its chain (hidden keys).
func (p SpendPath) Signer(k *btcec.PrivateKey) *btcec.PrivateKey {
	if p.Tap != nil {
		return k
	}
	c := p.d.mine[k]
	if c == nil {
		var err error
		if c, err = PrivateChain(k); err != nil {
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
	case bytes.Equal(c.Public(), p.d.UcRaw) && p.User != nil:
		return c.priv(p.userKind, p.userIndex)
	case bytes.Equal(c.Public(), p.d.xcRaw) && p.Exch != nil:
		return c.priv(p.exchKind, p.exchIndex)
	}
	panic("this key can't sign this way of spending the output")
}

// SignIn is the signature of the side with vault key k on input idx of tx
// (fetch: every input's previous output; nil for a one-input transaction).
func (p SpendPath) SignIn(tx *wire.MsgTx, idx int, fetch txscript.PrevOutputFetcher, k *btcec.PrivateKey) []byte {
	h, err := p.sigHash(tx, idx, fetch)
	if err != nil {
		panic(err)
	}
	key := p.Signer(k)
	if p.Tap == nil {
		return EcdsaSig(key, h)
	}
	sig, err := schnorr.Sign(key, h)
	if err != nil {
		panic(err)
	}
	return sig.Serialize()
}

// Sign signs input 0 of tx.
func (p SpendPath) Sign(tx *wire.MsgTx, k *btcec.PrivateKey) []byte { return p.SignIn(tx, 0, nil, k) }

// OkIn reports whether sig is pub's valid signature on input idx of tx.
func (p SpendPath) OkIn(tx *wire.MsgTx, idx int, fetch txscript.PrevOutputFetcher, pub, sig []byte) bool {
	if len(pub) == 0 {
		return false
	}
	h, err := p.sigHash(tx, idx, fetch)
	if err != nil {
		return false
	}
	if p.Tap == nil {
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
func (p SpendPath) keyOf(by party) []byte {
	if by == TheUser {
		return p.User
	}
	return p.Exch
}

// BothWitness is the witness when both sides sign.
func (p SpendPath) BothWitness(userSig, exchSig []byte) wire.TxWitness {
	if p.Tap != nil {
		return wire.TxWitness{exchSig, userSig, p.Leaf.Script, p.Tap.ControlBlock(p.Leaf)}
	}
	w := wire.TxWitness{exchSig, userSig}
	if p.sel != nil {
		w = append(w, p.sel)
	}
	return append(w, p.Ws)
}

// AloneWitness is the witness when one side signs a revocable output (extra:
// the secret, on the revocation path).
func (p SpendPath) AloneWitness(sig []byte, extra ...[]byte) wire.TxWitness {
	w := append(wire.TxWitness{sig}, extra...)
	if p.Tap != nil {
		return append(w, p.Leaf.Script, p.Tap.ControlBlock(p.Leaf))
	}
	return append(w, p.sel, p.Ws)
}

// Both returns a copy of tx with both signatures on input 0.
func (p SpendPath) Both(tx *wire.MsgTx, userSig, exchSig []byte) *wire.MsgTx {
	c := tx.Copy()
	c.TxIn[0].Witness = p.BothWitness(userSig, exchSig)
	return c
}

// SweepTx spends a revocable output alone through p after seq blocks,
// paying payTo; extra is the secret on the revocation path.
func (p SpendPath) SweepTx(prev wire.OutPoint, seq int64, k *btcec.PrivateKey, payTo []byte, extra ...[]byte) *wire.MsgTx {
	tx := wire.NewMsgTx(2)
	in := wire.NewTxIn(&prev, nil, nil)
	if seq > 0 {
		in.Sequence = uint32(seq)
	}
	tx.AddTxIn(in)
	tx.AddTxOut(wire.NewTxOut(p.Amt-nodes.TxFee, payTo))
	tx.TxIn[0].Witness = p.AloneWitness(p.Sign(tx, k), extra...)
	return tx
}

func (d *VaultDef) SignedExit(g *Vgen) *wire.MsgTx {
	return d.VaultPath(g).Both(g.ExitTx, g.ExitSigU, g.ExitSigX)
}
func (d *VaultDef) SignedRefund(g *Vgen) *wire.MsgTx {
	return d.RefundPath(g).Both(g.RefundTx, g.RefundSigU, g.RefundSigX)
}

// SignedState is by's own copy of a state (the other side signed it when it was
// agreed), signed with by's vault key and ready to send.
func (d *VaultDef) SignedState(by party, g *Vgen, s *Pstate, k *btcec.PrivateKey) *wire.MsgTx {
	sp := d.StatePath(g)
	if by == TheUser {
		return sp.Both(s.Utx, sp.Sign(s.Utx, k), s.ExchSigU)
	}
	return sp.Both(s.Etx, s.UserSigE, sp.Sign(s.Etx, k))
}

// SettleTx is the cooperative close: the vault output pays the latest split directly.
func (d *VaultDef) SettleTx(g *Vgen, s *Pstate) *wire.MsgTx {
	tx, _, _, _, _ := d.split(g.VaultOut, g.VaultAmt, s.UserSats, s.ExchSats, d.UserPay, d.ExchPay)
	return tx
}

// BuildSplice spends the vault output and the exchange's coins into a bigger
// vault output for the next generation (the same scripts on a Taproot vault;
// new keys on a hidden-key vault). The exchange pays the fee.
func (d *VaultDef) BuildSplice(g *Vgen, ins []talk.SpliceIn, change []byte, sats int64) (*wire.MsgTx, txscript.PrevOutputFetcher, error) {
	tx := wire.NewMsgTx(2)
	tx.AddTxIn(wire.NewTxIn(&g.VaultOut, nil, nil))
	prevs := map[wire.OutPoint]*wire.TxOut{g.VaultOut: wire.NewTxOut(g.VaultAmt, d.VaultScript(g.Num))}
	var in int64
	for _, u := range ins {
		op := u.Op
		tx.AddTxIn(wire.NewTxIn(&op, nil, nil))
		prevs[op] = wire.NewTxOut(u.Amt, u.Script)
		in += u.Amt
	}
	if in < sats+nodes.TxFee {
		return nil, nil, fmt.Errorf("the exchange's coins (%d) don't cover %d plus the fee", in, sats)
	}
	tx.AddTxOut(wire.NewTxOut(g.VaultAmt+sats, d.VaultScript(g.Num+1)))
	if ch := in - sats - nodes.TxFee; ch > 546 {
		tx.AddTxOut(wire.NewTxOut(ch, change))
	}
	return tx, txscript.NewMultiPrevOutFetcher(prevs), nil
}

// SpliceNumber goes into a splice's lock time, where it changes nothing but
// the transaction's number: a time long past, different for every request. If
// the exchange forgets a request (it was restarted) and gets the same one
// again, the new splice would otherwise be the very same transaction, with
// two different states signed for it. Only one of them would ever be given up,
// so the wallet doesn't sign such a pair (Capacity).
var SpliceNumber = func() uint32 {
	return 500_000_000 + binary.BigEndian.Uint32(basics.Random(4))%1_000_000_000 // 1985 to 2017
}

// ------------------------------------------------------------------ what came of its outputs

// never: nobody can leave the vault from generation g's output any more.
// Either a block has something else that spent that output, or the splice that
// makes it can't come any more, because a block has something else that spent
// the output before it (or what makes that one, and so on). missed can't tell
// the second for a payment further down such a chain: when the first of them is
// thrown out, the node forgets them all, and doesn't know what the later ones
// were to spend.
func never(c *nodes.ChainConn, gens []*Vgen, g int) bool {
	if g < 0 || g >= len(gens) {
		return false
	}
	if c.Missed(gens[g].ExitTx) {
		return true
	}
	for ; g > 0; g-- {
		splice, before := gens[g].VaultOut.Hash, gens[g-1].VaultOut
		if !c.UnknownID(splice) {
			return false
		}
		if n, _ := c.Seen(before.Hash); n > 0 && c.Spent(before) && c.UnknownID(splice) {
			return true
		}
	}
	return false
}

// Undone: what closed a vault, from generation g's output, isn't there any more
// and hasn't been in a block: something else came first, or nobody sends it.
// What this program sent itself it sends again (sendAgain), so that only counts
// as undone when it can't come any more. The vault is as it was before, then,
// and if that payment does come back, it's noticed like the first time.
func Undone(c *nodes.ChainConn, tx *wire.MsgTx, gens []*Vgen, g int) bool {
	if tx == nil || !c.Unknown(tx) {
		return false
	}
	if c.Missed(tx) || never(c, gens, g) {
		return true
	}
	hash := tx.TxHash()
	for _, t := range c.Sent {
		if t.TxHash() == hash {
			return false
		}
	}
	return c.Unknown(tx)
}

// LastOfGen is the last state of generation g, nil if it has none.
func LastOfGen(states []*Pstate, g int) *Pstate {
	for i := len(states) - 1; i >= 0; i-- {
		if states[i].Gen == g {
			return states[i]
		}
	}
	return nil
}
