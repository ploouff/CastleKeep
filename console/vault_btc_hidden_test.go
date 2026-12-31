//go:build !js

package main

// Tests for hidden-key vaults (vault_btc_hidden.go) and the wallet's one-use
// addresses (wallet_addresses.go). Every scenario in runSplit also runs with
// hidden-key vaults, and after each one keysHidden checks the whole chain
// since the test began. Test networks only.

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
)

func TestSplitHiddenBitcoin(t *testing.T)  { runSplit(t, "btc", true) }
func TestSplitHiddenLitecoin(t *testing.T) { runSplit(t, "ltc", true) }

// keysHidden checks what a hidden-key vault promises, on every transaction
// in the blocks since the test began: no output of the wallet or the vault
// was ever a Taproot output (which shows a key), and no output of theirs
// that is still unspent holds a key that has appeared in any witness.
func (s *splitEnv) keysHidden() {
	s.t.Helper()
	if !s.hidden {
		return
	}
	if err := s.keysHiddenErr(); err != nil {
		s.t.Fatal(err)
	}
}

func (s *splitEnv) keysHiddenErr() error {
	wc, v := s.w.chains[s.chain], s.vault()
	if v == nil || !v.def.hidden {
		return fmt.Errorf("no hidden-key vault")
	}
	// Every vault script, by its P2WSH output script.
	known := map[string][]byte{}
	for _, g := range v.gens {
		h := v.def.hgen(g.num)
		known[string(h.vpk)], known[string(h.epk)] = h.vws, h.ews
	}
	for _, st := range v.states {
		known[string(st.R.pk)], known[string(st.U.pk)] = st.R.ws, st.U.ws
	}
	revealed := map[string]bool{} // compressed keys seen in witnesses
	type out struct {
		op wire.OutPoint
		o  *wire.TxOut
	}
	var outs []out
	top := wc.c.height()
	for h := s.from; h <= top; h++ {
		hash, err := s.eng.rpc.GetBlockHash(h)
		s.ok(err)
		blk, err := s.eng.rpc.GetBlock(hash)
		s.ok(err)
		for _, tx := range blk.Transactions {
			for _, in := range tx.TxIn {
				for _, item := range in.Witness {
					if len(item) == 33 {
						revealed[string(item)] = true
					}
					if pushes, err := txscript.PushedData(item); err == nil {
						for _, p := range pushes {
							if len(p) == 33 {
								revealed[string(p)] = true
							}
						}
					}
				}
			}
			for i, o := range tx.TxOut {
				outs = append(outs, out{wire.OutPoint{Hash: tx.TxHash(), Index: uint32(i)}, o})
			}
		}
	}
	revealedHash := map[string]bool{}
	for k := range revealed {
		revealedHash[string(btcutil.Hash160([]byte(k)))] = true
	}
	checked := 0
	for _, o := range outs {
		script := o.o.PkScript
		ws, vaultOut := known[string(script)]
		if !vaultOut && !wc.ours(script) {
			continue // the exchange's, the miner's
		}
		if txscript.IsPayToTaproot(script) {
			return fmt.Errorf("output %v of the wallet or vault is a Taproot output, which shows a key", o.op)
		}
		if _, ok := wc.c.unspent(o.op); !ok {
			continue
		}
		checked++
		if vaultOut {
			pushes, _ := txscript.PushedData(ws)
			for _, p := range pushes {
				if len(p) == 33 && revealed[string(p)] {
					return fmt.Errorf("unspent vault output %v holds key %x, which is already on the chain", o.op, p)
				}
			}
			continue
		}
		if !txscript.IsPayToWitnessPubKeyHash(script) {
			return fmt.Errorf("wallet output %v isn't a SegWit v0 key-hash address", o.op)
		}
		if revealedHash[string(script[2:])] {
			return fmt.Errorf("unspent wallet output %v is at an address whose key is already on the chain", o.op)
		}
	}
	s.t.Logf("no key on the chain for any of %d unspent outputs of the wallet and vault (blocks %d to %d)", checked, s.from, top)
	return nil
}

// TestKeysHiddenNoticesReuse: the check above does fail when a key is on the
// chain while coins remain at its address (two coins at one address, one spent).
func TestKeysHiddenNoticesReuse(t *testing.T) {
	s := newSplitKind(t, "btc", true)
	s.open()
	s.ok(s.keysHiddenErr())
	wc := s.w.chains["btc"]
	s.w.mu.Lock()
	addr := wc.hd.fresh()
	s.w.mu.Unlock()
	op1, err := s.eng.Faucet(addr, unit)
	s.ok(err)
	op2, err := s.eng.Faucet(addr, unit)
	s.ok(err)
	s.mine(1)
	// Spend only the first coin (the wallet itself would take both).
	tx := wire.NewMsgTx(2)
	tx.AddTxIn(wire.NewTxIn(&op1, nil, nil))
	s.w.mu.Lock()
	tx.AddTxOut(wire.NewTxOut(unit-txFee, wc.hd.fresh()))
	s.ok(wc.signInputs(tx, map[wire.OutPoint]*wire.TxOut{op1: wire.NewTxOut(unit, addr)}))
	s.w.mu.Unlock()
	s.ok(wc.c.send(tx))
	s.mine(1)
	if _, ok := wc.c.unspent(op2); !ok {
		t.Fatal("the second coin should still be there")
	}
	if err := s.keysHiddenErr(); err == nil || !strings.Contains(err.Error(), "already on the chain") {
		t.Fatalf("the check didn't notice a key on the chain with a coin still at its address: %v", err)
	}
}

// hiddenPair is a hidden-key vault definition as both sides build it.
func hiddenPair(t *testing.T) (d *vaultDef, uk, xk *btcec.PrivateKey) {
	uk, _ = btcec.NewPrivateKey()
	xk, _ = btcec.NewPrivateKey()
	uc, err := privateChain(uk)
	if err != nil {
		t.Fatal(err)
	}
	xc, err := privateChain(xk)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := btcec.NewPrivateKey()
	b, _ := btcec.NewPrivateKey()
	c, _ := btcec.NewPrivateKey()
	pay := func(k *btcec.PrivateKey) []byte { return p2wpkh(k.PubKey().SerializeCompressed()) }
	d, err = newHiddenDef(uc.public(), xc.public(), pay(a), pay(b), pay(c), walletScript(xk), 144, 6)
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
	var gens []*vgen
	for n := 0; n < 3; n++ {
		g := d.buildGen(n, wire.OutPoint{Index: uint32(n)}, unit, unit, 0)
		gens = append(gens, g)
		h := d.hgen(n)
		add("vault user", h.vu)
		add("vault exch", h.vx)
		add("exit user", h.eu)
		add("exit exch", h.ex)
	}
	for i := 0; i < 5; i++ {
		_, rh := newSecret()
		_, uh := newSecret()
		st, err := d.buildState(gens[0], i, 0, "", unit/2, unit/2, rh, uh)
		if err != nil {
			t.Fatal(err)
		}
		add("R owner", st.R.owner)
		add("R other", st.R.other)
		add("U owner", st.U.owner)
		add("U other", st.U.other)
		// Each side signs with the key the other side expects.
		if p := st.R.ownPath(d, st.rAmt); !p.okIn(st.etx, 0, nil, p.exch, p.sign(st.etx, xk)) {
			t.Fatal("the exchange's R key doesn't match")
		}
		if p := st.R.revPath(d, st.rAmt); !p.okIn(st.etx, 0, nil, p.user, p.sign(st.etx, uk)) {
			t.Fatal("the user's R key doesn't match")
		}
		if p := st.U.ownPath(d, st.uAmt); !p.okIn(st.utx, 0, nil, p.user, p.sign(st.utx, uk)) {
			t.Fatal("the user's U key doesn't match")
		}
		if p := st.U.revPath(d, st.uAmt); !p.okIn(st.utx, 0, nil, p.exch, p.sign(st.utx, xk)) {
			t.Fatal("the exchange's U key doesn't match")
		}
	}
	for _, g := range gens {
		for _, p := range []spendPath{d.vaultPath(g), d.statePath(g), d.refundPath(g)} {
			if !p.okIn(g.exitTx, 0, nil, p.user, p.sign(g.exitTx, uk)) || !p.okIn(g.exitTx, 0, nil, p.exch, p.sign(g.exitTx, xk)) {
				t.Fatalf("generation %d: a side's key doesn't match", g.num)
			}
		}
	}
	// A side can't sign a way of spending that isn't its own.
	defer func() {
		if recover() == nil {
			t.Fatal("the user signed the exchange's own path of R")
		}
	}()
	_, rh := newSecret()
	st, _ := d.buildState(gens[0], 9, 0, "", unit/2, unit/2, rh, rh)
	st.R.ownPath(d, st.rAmt).sign(st.etx, uk)
}

// TestHiddenSignatureChecks: only a strict, low-S, SIGHASH_ALL signature by
// the right key on the right transaction is accepted (anything else couldn't
// be relayed, or isn't the agreed transaction).
func TestHiddenSignatureChecks(t *testing.T) {
	d, uk, xk := hiddenPair(t)
	g := d.buildGen(0, wire.OutPoint{}, unit, unit, 0)
	p := d.vaultPath(g)
	sig := p.sign(g.exitTx, uk)
	if !p.okIn(g.exitTx, 0, nil, p.user, sig) {
		t.Fatal("a good signature was refused")
	}
	if p.okIn(g.exitTx, 0, nil, p.exch, sig) {
		t.Fatal("the user's signature passed as the exchange's")
	}
	if p.okIn(g.refundTx, 0, nil, p.user, sig) {
		t.Fatal("a signature passed for another transaction")
	}
	if d.refundPath(g).okIn(g.exitTx, 0, nil, d.refundPath(g).user, sig) {
		t.Fatal("a signature passed for another output")
	}
	other := append(append([]byte(nil), sig[:len(sig)-1]...), byte(txscript.SigHashSingle))
	if p.okIn(g.exitTx, 0, nil, p.user, other) {
		t.Fatal("a signature with another sighash type passed")
	}
	// The same signature with S replaced by N-S is valid ECDSA but not
	// standard: nodes wouldn't relay a transaction carrying it.
	high := highS(t, sig[:len(sig)-1])
	if p.okIn(g.exitTx, 0, nil, p.user, append(high, byte(txscript.SigHashAll))) {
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

// TestHiddenVaultSavedAndLoaded: a hidden-key vault with a splice and trades
// survives saving and loading on both sides, and still exits after that.
func TestHiddenVaultSavedAndLoaded(t *testing.T) {
	s := newSplitKind(t, "btc", true)
	s.open()
	s.ok(s.w.Order("btc", "sell", 20_000_000))
	s.ok(s.w.Capacity("btc", oneCoin))
	s.mine(1)
	s.cashFor(50_000_000)
	s.ok(s.w.Order("btc", "buy", 50_000_000))
	dir := t.TempDir()
	wf, xf := filepath.Join(dir, "wallet.json"), filepath.Join(dir, "exchange.json")
	s.w.SaveTo(wf)
	s.x.SaveTo(xf)
	before := s.vault()
	cfgs := map[string]UTXOConfig{"btc": s.eng.cfg}
	rpc := map[string]string{"btc": s.eng.RPCAddr()}
	x2, err := NewExchange(cfgs, rpc)
	s.ok(err)
	_, err = x2.Load(xf)
	s.ok(err)
	w2, err := NewWallet(s.w.base, cfgs, rpc)
	s.ok(err)
	_, err = w2.Load(wf)
	s.ok(err)
	after := w2.chains["btc"].vault
	if !after.def.hidden || len(after.gens) != 2 || len(after.states) != len(before.states) {
		t.Fatalf("the vault came back as hidden=%v with %d generations, %d states", after.def.hidden, len(after.gens), len(after.states))
	}
	for i, st := range before.states {
		if after.states[i].etx.TxHash() != st.etx.TxHash() || after.states[i].utx.TxHash() != st.utx.TxHash() {
			t.Fatalf("state #%d rebuilt differently", i)
		}
	}
	if after.gen().exitTx.TxHash() != before.gen().exitTx.TxHash() {
		t.Fatal("the exit request rebuilt differently")
	}
	if !bytes.Equal(w2.chains["btc"].hd.seed, s.w.chains["btc"].hd.seed) || w2.chains["btc"].hd.next != s.w.chains["btc"].hd.next {
		t.Fatal("the wallet's addresses weren't kept")
	}
	if b1, b2 := s.w.Balance("btc"), w2.Balance("btc"); b1 != b2 {
		t.Fatalf("balance %d before saving, %d after loading", b1, b2)
	}
	// The loaded wallet's exit request and latest state still work: it
	// publishes its own copy once the exchange doesn't answer.
	xv := x2.vaults[after.id]
	if xv == nil || !xv.def.hidden {
		t.Fatal("the exchange lost the vault")
	}
	w2.Tick() // it hears from the exchange that its latest state is the newest (wallet_catchup.go)
	s.ok(s.w.Admin("btc", "offline", 0))
	s.w = w2
	s.ok(w2.Exit("btc"))
	s.mine(1)
	if after.publishedBy != "user" {
		t.Fatalf("published by %q", after.publishedBy)
	}
	s.mine(int(after.def.d2) + 1)
	if after.sweepKind != "user" {
		t.Fatalf("sweep %q, want user", after.sweepKind)
	}
	s.keysHidden()
}

// TestWalletAddressesUsedOnce: the wallet hands out a new address once coins
// arrive, change goes to new addresses, and old coins at the first
// (Taproot) address still spend.
func TestWalletAddressesUsedOnce(t *testing.T) {
	s := newSplit(t, "btc")
	wc := s.w.chains["btc"]
	a1 := s.w.WalletScript("btc")
	if !txscript.IsPayToWitnessPubKeyHash(a1) {
		t.Fatalf("the receive address isn't a SegWit v0 key-hash address: %s", hex.EncodeToString(a1))
	}
	if !bytes.Equal(a1, s.w.WalletScript("btc")) {
		t.Fatal("the receive address changed before anything arrived")
	}
	op, err := s.eng.Faucet(a1, unit)
	s.ok(err)
	s.w.AddCoins("btc", op, unit)
	if bytes.Equal(a1, s.w.WalletScript("btc")) {
		t.Fatal("the receive address wasn't replaced once coins arrived")
	}
	// A coin at the first key's Taproot address (wallets made earlier) spends too.
	op, err = s.eng.Faucet(wc.pay, unit)
	s.ok(err)
	s.w.mu.Lock()
	wc.addCoin(op, unit, wc.pay)
	s.w.mu.Unlock()
	s.mine(1)
	total := s.w.Balance("btc")
	s.ok(s.w.Open("btc", total-5000)) // needs every coin, the Taproot one included
	v := s.vault()
	used := false
	for _, in := range v.fund.TxIn {
		used = used || in.PreviousOutPoint == op
	}
	if !used {
		t.Fatal("the deposit didn't use the Taproot coin")
	}
	if s.w.Balance("btc") > 5000 {
		t.Fatalf("the balance still counts spent coins while the deposit waits: %d", s.w.Balance("btc"))
	}
	s.mine(1)
	s.ok(s.w.Settle("btc"))
	s.mine(1)
	// The settlement paid the vault's own new address, which the wallet knows.
	if !wc.ours(v.def.userPay) || bytes.Equal(v.def.userPay, a1) {
		t.Fatal("the vault's payout address isn't a new wallet address")
	}
	if got := s.w.Balance("btc"); got < total-5000-3*txFee {
		t.Fatalf("after settling the wallet holds %d", got)
	}
}

// The watchtower and the order book with hidden-key vaults.
func TestTowerBitcoinHidden(t *testing.T)  { runTower(t, "btc", true) }
func TestTowerLitecoinHidden(t *testing.T) { runTower(t, "ltc", true) }
func TestBookBitcoinHidden(t *testing.T) {
	bookHidden = true
	defer func() { bookHidden = false }()
	runBook(t, "btc")
}
