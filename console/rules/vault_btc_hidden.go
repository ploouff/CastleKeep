package rules

// Hidden-key vaults for Bitcoin and Litecoin (separate programs and the
// browser wallet). The vault rules are the same as the Taproot vault in
// rules/vault_btc.go, but every output is the older SegWit kind (P2WSH for the
// vault's scripts, P2WPKH for the user's wallet addresses), so the chain
// shows only a hash of each script until that output is spent. A Taproot
// output always shows a key.
//
// Each side gives the other a public key chain (BIP32, non-hardened) once,
// when the vault opens. Every output then gets its own new keys from it:
//
//	V_g:  <user> CHECKSIGVERIFY <exch> CHECKSIG                          keys 0/g
//	E_g:  IF <delay> CSV DROP ENDIF <user> CHECKSIGVERIFY <exch> CHECKSIG keys 1/g
//	      (first branch: the pay-back after the delay; second: a state payout)
//	R_n:  IF <d2> CSV DROP <exch> CHECKSIG ELSE SHA256 <H(r_n)> EQUALVERIFY <user> CHECKSIG ENDIF   keys 2/n
//	U_n:  IF <d2> CSV DROP <user> CHECKSIG ELSE SHA256 <H(u_n)> EQUALVERIFY <exch> CHECKSIG ENDIF   keys 3/n
//
// so a key appears on the chain only when the output holding it is spent,
// and no unspent output of the vault holds a key that has appeared. The
// user's payouts go to new wallet addresses (one for the state payout and
// pay-back, one for the exit request's anchor, one for a penalty sweep).
//
// What this does not hide: keys show while a spending transaction waits for
// a block; the exchange knows the user's public keys (it checks the user's
// signatures); and with non-hardened derivation, someone who had a side's
// public chain (only the two sides have it) and one of its keys broken could
// work out the rest of that side's keys for that vault. No MuSig2 here, so
// settling and splicing show both signatures, and fees are a little higher.
//
// Test networks only. Not audited.

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"

	"castlekeep-console/nodes"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/ecdsa"
	"github.com/btcsuite/btcd/btcutil/hdkeychain"
	"github.com/btcsuite/btcd/txscript"
)

// Key chain branches: one per kind of output.
const (
	kcVault uint32 = iota // V_g, by generation
	kcExit                // E_g, by generation
	kcR                   // R_n, by state
	kcU                   // U_n, by state
)

// keyChainLen is a public key chain as sent: a compressed key and the chain code.
const keyChainLen = 33 + 32

// keyChain is one side's keys for a hidden-key vault. The private chain is
// made from the vault key's 32 bytes (saved as the vault key), so nothing new
// has to be saved; the other side's chain is public only.
type keyChain struct {
	root     *hdkeychain.ExtendedKey
	branches map[uint32]*hdkeychain.ExtendedKey
	pubs     map[[2]uint32][]byte
	raw      []byte // public()
}

func newKeyChain(root *hdkeychain.ExtendedKey) *keyChain {
	return &keyChain{root: root, branches: map[uint32]*hdkeychain.ExtendedKey{}, pubs: map[[2]uint32][]byte{}}
}

// PrivateChain is the key chain made from a vault key.
func PrivateChain(k *btcec.PrivateKey) (*keyChain, error) {
	root, err := hdkeychain.NewMaster(k.Serialize(), nodes.ChainParams)
	if err != nil {
		return nil, err
	}
	return newKeyChain(root), nil
}

// publicChain reads the other side's key chain.
func publicChain(b []byte) (*keyChain, error) {
	if len(b) != keyChainLen {
		return nil, fmt.Errorf("a key chain is %d bytes, not %d", keyChainLen, len(b))
	}
	if _, err := btcec.ParsePubKey(b[:33]); err != nil {
		return nil, fmt.Errorf("bad key chain: %v", err)
	}
	root := hdkeychain.NewExtendedKey(nodes.ChainParams.HDPublicKeyID[:], b[:33], b[33:], []byte{0, 0, 0, 0}, 0, 0, false)
	return newKeyChain(root), nil
}

// Public is the chain to send to the other side.
func (c *keyChain) Public() []byte {
	if c.raw == nil {
		pk, err := c.root.ECPubKey()
		if err != nil {
			panic(err)
		}
		c.raw = append(pk.SerializeCompressed(), c.root.ChainCode()...)
	}
	return c.raw
}

func (c *keyChain) child(kind, n uint32) (*hdkeychain.ExtendedKey, error) {
	b, ok := c.branches[kind]
	if !ok {
		var err error
		if b, err = c.root.Derive(kind); err != nil {
			return nil, err
		}
		c.branches[kind] = b
	}
	return b.Derive(n)
}

// pub is the compressed public key kind/n.
func (c *keyChain) pub(kind, n uint32) []byte {
	if p, ok := c.pubs[[2]uint32{kind, n}]; ok {
		return p
	}
	k, err := c.child(kind, n)
	if err != nil {
		panic(err) // an invalid child: about 1 in 2^127
	}
	pk, err := k.ECPubKey()
	if err != nil {
		panic(err)
	}
	p := pk.SerializeCompressed()
	c.pubs[[2]uint32{kind, n}] = p
	return p
}

// priv is the private key kind/n (a private chain only).
func (c *keyChain) priv(kind, n uint32) *btcec.PrivateKey {
	k, err := c.child(kind, n)
	if err != nil {
		panic(err)
	}
	pk, err := k.ECPrivKey()
	if err != nil {
		panic(err)
	}
	return pk
}

// ------------------------------------------------------------------ scripts

func P2wsh(ws []byte) []byte {
	h := sha256.Sum256(ws)
	s, err := txscript.NewScriptBuilder().AddOp(txscript.OP_0).AddData(h[:]).Script()
	if err != nil {
		panic(err)
	}
	return s
}

func mustScript(b *txscript.ScriptBuilder) []byte {
	s, err := b.Script()
	if err != nil {
		panic(err)
	}
	return s
}

// twoOfTwo is V_g: both sign.
func twoOfTwo(user, exch []byte) []byte {
	return mustScript(txscript.NewScriptBuilder().
		AddData(user).AddOp(txscript.OP_CHECKSIGVERIFY).
		AddData(exch).AddOp(txscript.OP_CHECKSIG))
}

// exitScript is E_g: both sign a state payout, or the pay-back after delay.
func exitScript(delay int64, user, exch []byte) []byte {
	return mustScript(txscript.NewScriptBuilder().
		AddOp(txscript.OP_IF).
		AddInt64(delay).AddOp(txscript.OP_CHECKSEQUENCEVERIFY).AddOp(txscript.OP_DROP).
		AddOp(txscript.OP_ENDIF).
		AddData(user).AddOp(txscript.OP_CHECKSIGVERIFY).
		AddData(exch).AddOp(txscript.OP_CHECKSIG))
}

// revScript is R_n or U_n: the owner after d2 blocks, or the other side with
// the owner's secret for that state.
func revScript(d2 int64, owner, other, hash []byte) []byte {
	return mustScript(txscript.NewScriptBuilder().
		AddOp(txscript.OP_IF).
		AddInt64(d2).AddOp(txscript.OP_CHECKSEQUENCEVERIFY).AddOp(txscript.OP_DROP).
		AddData(owner).AddOp(txscript.OP_CHECKSIG).
		AddOp(txscript.OP_ELSE).
		AddOp(txscript.OP_SHA256).AddData(hash).AddOp(txscript.OP_EQUALVERIFY).
		AddData(other).AddOp(txscript.OP_CHECKSIG).
		AddOp(txscript.OP_ENDIF))
}

// Branch selectors for a script with IF (MINIMALIF: exactly 1 or empty).
var (
	branchFirst  = []byte{1}
	branchSecond = []byte{}
)

// hiddenGen is one generation's vault and exit scripts.
type hiddenGen struct {
	Vws, Vpk, Ews, Epk []byte
	vu, vx, eu, ex     []byte // the keys in them (user, exchange)
}

func (d *VaultDef) Hgen(num int) *hiddenGen {
	if h, ok := d.hgens[num]; ok {
		return h
	}
	n := uint32(num)
	h := &hiddenGen{vu: d.uc.pub(kcVault, n), vx: d.xc.pub(kcVault, n), eu: d.uc.pub(kcExit, n), ex: d.xc.pub(kcExit, n)}
	h.Vws = twoOfTwo(h.vu, h.vx)
	h.Ews = exitScript(d.Delay, h.eu, h.ex)
	h.Vpk, h.Epk = P2wsh(h.Vws), P2wsh(h.Ews)
	d.hgens[num] = h
	return h
}

// NewHiddenDef is a hidden-key vault from both sides' public key chains and
// the user's three payout addresses.
func NewHiddenDef(userChain, exchChain, userPay, userAnchor, userSweep, exchPay []byte, delay, d2 int64) (*VaultDef, error) {
	uc, err := publicChain(userChain)
	if err != nil {
		return nil, err
	}
	xc, err := publicChain(exchChain)
	if err != nil {
		return nil, err
	}
	if bytes.Equal(userChain, exchChain) {
		return nil, errors.New("both sides sent the same key chain")
	}
	for _, s := range [][]byte{userPay, userAnchor, userSweep, exchPay} {
		if !Payable(s) {
			return nil, errors.New("a payout address isn't a standard SegWit or Taproot address")
		}
	}
	if bytes.Equal(userPay, userAnchor) || bytes.Equal(userPay, userSweep) || bytes.Equal(userAnchor, userSweep) {
		return nil, errors.New("the vault's three payout addresses must all be different")
	}
	return &VaultDef{Hidden: true, uc: uc, xc: xc, UcRaw: userChain, xcRaw: exchChain,
		UserPay: userPay, UserAnchor: userAnchor, UserSweep: userSweep, ExchPay: exchPay,
		Delay: delay, D2: d2, Anchors: true, hgens: map[int]*hiddenGen{}}, nil
}

// Payable: a script the vault may pay (a SegWit v0 or Taproot address), so
// every payout stays standard and can be relayed.
func Payable(s []byte) bool {
	return txscript.IsPayToTaproot(s) || txscript.IsPayToWitnessPubKeyHash(s) || txscript.IsPayToWitnessScriptHash(s)
}

// ------------------------------------------------------------------ signatures

// EcdsaSig is k's SegWit v0 signature on hash, with SIGHASH_ALL.
func EcdsaSig(k *btcec.PrivateKey, hash []byte) []byte {
	return append(ecdsa.Sign(k, hash).Serialize(), byte(txscript.SigHashAll))
}

// ecdsaOK checks a SegWit v0 signature: strict DER with a low S (as nodes
// require to relay it), SIGHASH_ALL, valid for pub on hash.
func ecdsaOK(pub, sig, hash []byte) bool {
	if len(sig) < 9 || sig[len(sig)-1] != byte(txscript.SigHashAll) {
		return false
	}
	der := sig[:len(sig)-1]
	s, err := ecdsa.ParseDERSignature(der)
	if err != nil || !bytes.Equal(s.Serialize(), der) { // Serialize gives the low-S form
		return false
	}
	pk, err := btcec.ParsePubKey(pub)
	return err == nil && s.Verify(hash, pk)
}

// ScriptsView lists the ways generation g's coins can move, for the page.
func (d *VaultDef) ScriptsView(g *Vgen) []talk.Labelled {
	if !d.Hidden {
		return append(KeyPathNote(d.V), []talk.Labelled{{Label: "Both must sign (vault and exit output)", Text: Disasm(d.ms.Script)},
			{Label: fmt.Sprintf("Pay-back of deposits, %d blocks after the exit request", d.Delay), Text: Disasm(d.dl.Script)}}...)
	}
	h := d.Hgen(g.Num)
	return []talk.Labelled{
		{Label: "Vault output: both must sign (new keys each time the exchange adds coins)", Text: Disasm(h.Vws)},
		{Label: fmt.Sprintf("Exit output: both sign a state payout, or the pay-back of deposits %d blocks after the exit request", d.Delay), Text: Disasm(h.Ews)},
	}
}
