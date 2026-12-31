//go:build !js

package rules

import (
	"bytes"
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
)

// hiddenPair is a hidden-key vault definition as both sides build it.
func hiddenPair(t *testing.T) (d *VaultDef, uk, xk *btcec.PrivateKey) {
	uk, _ = btcec.NewPrivateKey()
	xk, _ = btcec.NewPrivateKey()
	uc, err := PrivateChain(uk)
	if err != nil {
		t.Fatal(err)
	}
	xc, err := PrivateChain(xk)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := btcec.NewPrivateKey()
	b, _ := btcec.NewPrivateKey()
	c, _ := btcec.NewPrivateKey()
	pay := func(k *btcec.PrivateKey) []byte { return nodes.P2wpkh(k.PubKey().SerializeCompressed()) }
	d, err = NewHiddenDef(uc.Public(), xc.Public(), pay(a), pay(b), pay(c), WalletScript(xk), 144, 6)
	if err != nil {
		t.Fatal(err)
	}
	return d, uk, xk
}

// TestHiddenKeysAllDifferent: every output of a hidden-key vault has its own
// keys, both sides derive the same ones, and the private keys match.
func TestHiddenKeysAllDifferent(t *testing.T) {
	d, uk, xk := hiddenPair(t)
	seen := map[string]string{}
	add := func(what string, k []byte) {
		if prev, ok := seen[string(k)]; ok {
			t.Fatalf("%s uses the same key as %s", what, prev)
		}
		seen[string(k)] = what
	}
	var gens []*Vgen
	for n := 0; n < 3; n++ {
		g := d.BuildGen(n, wire.OutPoint{Index: uint32(n)}, basics.Unit, basics.Unit, 0)
		gens = append(gens, g)
		h := d.Hgen(n)
		add("vault user", h.vu)
		add("vault exch", h.vx)
		add("exit user", h.eu)
		add("exit exch", h.ex)
	}
	for i := 0; i < 5; i++ {
		_, rh := NewSecret()
		_, uh := NewSecret()
		st, err := d.BuildState(gens[0], i, 0, "", basics.Unit/2, basics.Unit/2, rh, uh)
		if err != nil {
			t.Fatal(err)
		}
		add("R owner", st.R.owner)
		add("R other", st.R.other)
		add("U owner", st.U.owner)
		add("U other", st.U.other)
		// Each side signs with the key the other side expects.
		if p := st.R.OwnPath(d, st.RAmt); !p.OkIn(st.Etx, 0, nil, p.Exch, p.Sign(st.Etx, xk)) {
			t.Fatal("the exchange's R key doesn't match")
		}
		if p := st.R.RevPath(d, st.RAmt); !p.OkIn(st.Etx, 0, nil, p.User, p.Sign(st.Etx, uk)) {
			t.Fatal("the user's R key doesn't match")
		}
		if p := st.U.OwnPath(d, st.UAmt); !p.OkIn(st.Utx, 0, nil, p.User, p.Sign(st.Utx, uk)) {
			t.Fatal("the user's U key doesn't match")
		}
		if p := st.U.RevPath(d, st.UAmt); !p.OkIn(st.Utx, 0, nil, p.Exch, p.Sign(st.Utx, xk)) {
			t.Fatal("the exchange's U key doesn't match")
		}
	}
	for _, g := range gens {
		for _, p := range []SpendPath{d.VaultPath(g), d.StatePath(g), d.RefundPath(g)} {
			if !p.OkIn(g.ExitTx, 0, nil, p.User, p.Sign(g.ExitTx, uk)) || !p.OkIn(g.ExitTx, 0, nil, p.Exch, p.Sign(g.ExitTx, xk)) {
				t.Fatalf("generation %d: a side's key doesn't match", g.Num)
			}
		}
	}
	// A side can't sign a way of spending that isn't its own.
	defer func() {
		if recover() == nil {
			t.Fatal("the user signed the exchange's own path of R")
		}
	}()
	_, rh := NewSecret()
	st, _ := d.BuildState(gens[0], 9, 0, "", basics.Unit/2, basics.Unit/2, rh, rh)
	st.R.OwnPath(d, st.RAmt).Sign(st.Etx, uk)
}

// TestHiddenSignatureChecks: only a strict, low-S, SIGHASH_ALL signature by
// the right key on the right transaction is accepted (anything else couldn't
// be relayed, or isn't the agreed transaction).
func TestHiddenSignatureChecks(t *testing.T) {
	d, uk, xk := hiddenPair(t)
	g := d.BuildGen(0, wire.OutPoint{}, basics.Unit, basics.Unit, 0)
	p := d.VaultPath(g)
	sig := p.Sign(g.ExitTx, uk)
	if !p.OkIn(g.ExitTx, 0, nil, p.User, sig) {
		t.Fatal("a good signature was refused")
	}
	if p.OkIn(g.ExitTx, 0, nil, p.Exch, sig) {
		t.Fatal("the user's signature passed as the exchange's")
	}
	if p.OkIn(g.RefundTx, 0, nil, p.User, sig) {
		t.Fatal("a signature passed for another transaction")
	}
	if d.RefundPath(g).OkIn(g.ExitTx, 0, nil, d.RefundPath(g).User, sig) {
		t.Fatal("a signature passed for another output")
	}
	other := append(append([]byte(nil), sig[:len(sig)-1]...), byte(txscript.SigHashSingle))
	if p.OkIn(g.ExitTx, 0, nil, p.User, other) {
		t.Fatal("a signature with another sighash type passed")
	}
	// The same signature with S replaced by N-S is valid ECDSA but not
	// standard: nodes wouldn't relay a transaction carrying it.
	high := highS(t, sig[:len(sig)-1])
	if p.OkIn(g.ExitTx, 0, nil, p.User, append(high, byte(txscript.SigHashAll))) {
		t.Fatal("a high-S signature passed")
	}
	_ = xk
}

// highS rewrites a DER signature with S replaced by N-S.
func highS(t *testing.T, der []byte) []byte {
	rLen := int(der[3])
	r := der[4 : 4+rLen]
	s := der[4+rLen+2:]
	var sc btcec.ModNScalar
	sc.SetByteSlice(s)
	sc.Negate()
	sb := sc.Bytes()
	hs := sb[:]
	for len(hs) > 1 && hs[0] == 0 && hs[1] < 0x80 {
		hs = hs[1:]
	}
	if hs[0] >= 0x80 {
		hs = append([]byte{0}, hs...)
	}
	out := []byte{0x30, byte(4 + len(r) + len(hs)), 0x02, byte(len(r))}
	out = append(out, r...)
	out = append(out, 0x02, byte(len(hs)))
	out = append(out, hs...)
	if bytes.Equal(out, der) {
		t.Fatal("highS didn't change the signature")
	}
	return out
}
