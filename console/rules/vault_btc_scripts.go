package rules

import (
	"crypto/sha256"
	"encoding/hex"
	"math/big"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
)

// numsKey: BIP 341 "nothing up my sleeve" point. No one knows its private
// key, so the Taproot key path is disabled and only the scripts can spend.
var numsKey = func() *btcec.PublicKey {
	b, _ := hex.DecodeString("50929b74c1a04954b78b4b6035e97a5e078a5a0f28ec96d547bfee9ace803ac0")
	k, err := schnorr.ParsePubKey(b)
	if err != nil {
		panic(err)
	}
	return k
}()

// WalletScript is an ordinary BIP 86 Taproot address for a key.
func WalletScript(k *btcec.PrivateKey) []byte {
	s, err := txscript.PayToTaprootScript(txscript.ComputeTaprootKeyNoScript(k.PubKey()))
	if err != nil {
		panic(err)
	}
	return s
}

type TapOutput struct {
	PkScript []byte
	tree     *txscript.IndexedTapScriptTree
	internal *btcec.PublicKey // numsKey (scripts only), or a MuSig2 combined key (rules/vault_btc_musig.go)
}

func NewTapOutput(leaves ...txscript.TapLeaf) *TapOutput { return NewTapOutputKey(numsKey, leaves...) }

// NewTapOutputKey is a Taproot output with these scripts and internal key.
func NewTapOutputKey(internal *btcec.PublicKey, leaves ...txscript.TapLeaf) *TapOutput {
	tree := txscript.AssembleTaprootScriptTree(leaves...)
	root := tree.RootNode.TapHash()
	pk, err := txscript.PayToTaprootScript(txscript.ComputeTaprootOutputKey(internal, root[:]))
	if err != nil {
		panic(err)
	}
	return &TapOutput{PkScript: pk, tree: tree, internal: internal}
}

func (o *TapOutput) Root() []byte { r := o.tree.RootNode.TapHash(); return r[:] }

// KeyPath reports whether the output can be spent with a MuSig2 signature.
func (o *TapOutput) KeyPath() bool { return o.internal != numsKey }

func (o *TapOutput) ControlBlock(leaf txscript.TapLeaf) []byte {
	idx := o.tree.LeafProofIndex[leaf.TapHash()]
	cb := o.tree.LeafMerkleProofs[idx].ToControlBlock(o.internal)
	b, err := cb.ToBytes()
	if err != nil {
		panic(err)
	}
	return b
}

func Disasm(script []byte) string {
	s, err := txscript.DisasmString(script)
	if err != nil {
		return hex.EncodeToString(script)
	}
	return s
}

// SplitPayout is payoutTx without a vault, shared with the two-party code.
func SplitPayout(prev wire.OutPoint, amt int64, userSats, exchSats int64, userScript, exchScript []byte) (tx *wire.MsgTx, ui int, ua int64, ei int, ea int64) {
	tx = wire.NewMsgTx(2)
	tx.AddTxIn(wire.NewTxIn(&prev, nil, nil))
	// Exact integer maths: userSats*amt can pass 2^53, where float64 rounds.
	user := new(big.Int).Div(new(big.Int).Mul(big.NewInt(userSats), big.NewInt(amt)), big.NewInt(userSats+exchSats)).Int64()
	exch := amt - user
	if user > nodes.TxFee+546 {
		user -= nodes.TxFee
	} else {
		exch += user - nodes.TxFee
		user = 0
	}
	ui, ei = -1, -1
	if user > 0 {
		tx.AddTxOut(wire.NewTxOut(user, userScript))
		ui, ua = len(tx.TxOut)-1, user
	}
	if exch > 0 {
		tx.AddTxOut(wire.NewTxOut(exch, exchScript))
		ei, ea = len(tx.TxOut)-1, exch
	}
	return
}

func NewSecret() (secret, hash []byte) {
	secret = basics.Random(32)
	h := sha256.Sum256(secret)
	return secret, h[:]
}
