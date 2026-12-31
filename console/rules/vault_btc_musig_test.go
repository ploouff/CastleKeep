//go:build !js

package rules

import (
	"bytes"
	"testing"

	"castlekeep-console/basics"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
	"github.com/btcsuite/btcd/btcec/v2/schnorr/musig2"
	"github.com/btcsuite/btcd/wire"
)

func TestMuSig2Keys(t *testing.T) {
	for i := 0; i < 64; i++ {
		k, _ := btcec.NewPrivateKey()
		e := evenKey(k)
		want, _ := schnorr.ParsePubKey(basics.Xonly(k))
		if !e.PubKey().IsEqual(want) {
			t.Fatal("evenKey doesn't match the x-only key")
		}
		if !bytes.Equal(basics.Xonly(e), basics.Xonly(k)) {
			t.Fatal("evenKey changed the x-only key")
		}
	}
	u, _ := btcec.NewPrivateKey()
	x, _ := btcec.NewPrivateKey()
	a, err := MusigInternal(basics.Xonly(u), basics.Xonly(x))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := MusigInternal(basics.Xonly(x), basics.Xonly(u))
	if !a.IsEqual(b) {
		t.Fatal("the combined key depends on the order of the keys")
	}
	// The output key both sides build is the one MuSig2 signs for.
	d, err := NewVaultDef(basics.Xonly(u), basics.Xonly(x), WalletScript(u), WalletScript(x), 144, 6)
	if err != nil {
		t.Fatal(err)
	}
	if d.V.KeyPath() {
		t.Fatal("a vault without MuSig2 has a key path")
	}
	if err := d.SetMuSig2(true); err != nil {
		t.Fatal(err)
	}
	keys, _ := musigKeys(d.User, d.exch)
	agg, _, _, _ := musig2.AggregateKeys(keys, true, musig2.WithTaprootKeyTweak(d.V.Root()))
	if !bytes.Equal(schnorr.SerializePubKey(agg.FinalKey), d.V.PkScript[2:]) {
		t.Fatal("the vault's output key isn't the MuSig2 key with the Taproot tweak")
	}
}

// TestMuSig2NonceOnce: a nonce signs once; its secret half is wiped.
func TestMuSig2NonceOnce(t *testing.T) {
	u, _ := btcec.NewPrivateKey()
	x, _ := btcec.NewPrivateKey()
	d, _ := NewVaultDef(basics.Xonly(u), basics.Xonly(x), WalletScript(u), WalletScript(x), 144, 6)
	d.SetMuSig2(true)
	tx := wire.NewMsgTx(2)
	tx.AddTxIn(wire.NewTxIn(&wire.OutPoint{Index: 0}, nil, nil))
	tx.AddTxOut(wire.NewTxOut(1000, WalletScript(u)))
	ks, err := d.VaultSpend(tx, 0, SpendPath{PkScript: d.V.PkScript, Amt: 5000}.Fetch())
	if err != nil {
		t.Fatal(err)
	}
	un, _ := NewMusigNonce(u)
	xn, _ := NewMusigNonce(x)
	us, err := ks.Sign(u, un, xn.Pub())
	if err != nil {
		t.Fatal(err)
	}
	if un.n.SecNonce != ([musig2.SecNonceSize]byte{}) {
		t.Fatal("the secret nonce wasn't wiped after signing")
	}
	if _, err := ks.Sign(u, un, xn.Pub()); err == nil {
		t.Fatal("a nonce signed twice")
	}
	xs, err := ks.Sign(x, xn, un.Pub())
	if err != nil {
		t.Fatal(err)
	}
	// Each side checks the other's partial signature; a wrong one fails.
	theirs, ok := ks.verifyPartial(EncodePartial(xs), d.exch, xn.Pub(), un.Pub())
	if !ok {
		t.Fatal("a good partial signature was refused")
	}
	if _, ok := ks.verifyPartial(EncodePartial(xs), d.User, xn.Pub(), un.Pub()); ok {
		t.Fatal("a partial signature was accepted for the wrong key")
	}
	bad := EncodePartial(xs)
	bad[5] ^= 1
	if _, ok := ks.verifyPartial(bad, d.exch, xn.Pub(), un.Pub()); ok {
		t.Fatal("a damaged partial signature was accepted")
	}
	if _, err := ks.combine(us, theirs); err != nil {
		t.Fatal(err)
	}
	// One side alone can't make a valid key-path signature.
	alone, _ := schnorr.Sign(x, ks.msg[:])
	if pk, _ := schnorr.ParsePubKey(ks.out); alone.Verify(ks.msg[:], pk) {
		t.Fatal("one key alone signed for the vault")
	}
}
