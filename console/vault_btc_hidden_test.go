//go:build !js

package main

// Tests for hidden-key vaults (rules/vault_btc_hidden.go) and the wallet's one-use
// addresses (nodes/addresses.go). Every scenario in runSplit also runs with
// hidden-key vaults, and after each one keysHidden checks the whole chain
// since the test began. Test networks only.

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/wallet"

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
	wc, v := s.w.Chains[s.chain], s.vault()
	if v == nil || !v.Def.Hidden {
		return fmt.Errorf("no hidden-key vault")
	}
	// Every vault script, by its P2WSH output script.
	known := map[string][]byte{}
	for _, g := range v.Gens {
		h := v.Def.Hgen(g.Num)
		known[string(h.Vpk)], known[string(h.Epk)] = h.Vws, h.Ews
	}
	for _, st := range v.States {
		known[string(st.R.Pk)], known[string(st.U.Pk)] = st.R.Ws, st.U.Ws
	}
	revealed := map[string]bool{} // compressed keys seen in witnesses
	type out struct {
		op wire.OutPoint
		o  *wire.TxOut
	}
	var outs []out
	top := wc.C.Height()
	for h := s.from; h <= top; h++ {
		hash, err := s.eng.RPC.GetBlockHash(h)
		s.ok(err)
		blk, err := s.eng.RPC.GetBlock(hash)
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
		if !vaultOut && !wc.Ours(script) {
			continue // the exchange's, the miner's
		}
		if txscript.IsPayToTaproot(script) {
			return fmt.Errorf("output %v of the wallet or vault is a Taproot output, which shows a key", o.op)
		}
		if _, ok := wc.C.Unspent(o.op); !ok {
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
	wc := s.w.Chains["btc"]
	s.w.Mu.Lock()
	addr := wc.HD.Fresh()
	s.w.Mu.Unlock()
	op1, err := s.eng.Faucet(addr, basics.Unit)
	s.ok(err)
	op2, err := s.eng.Faucet(addr, basics.Unit)
	s.ok(err)
	s.mine(1)
	// Spend only the first coin (the wallet itself would take both).
	tx := wire.NewMsgTx(2)
	tx.AddTxIn(wire.NewTxIn(&op1, nil, nil))
	s.w.Mu.Lock()
	tx.AddTxOut(wire.NewTxOut(basics.Unit-nodes.TxFee, wc.HD.Fresh()))
	s.ok(wc.SignInputs(tx, map[wire.OutPoint]*wire.TxOut{op1: wire.NewTxOut(basics.Unit, addr)}))
	s.w.Mu.Unlock()
	s.ok(wc.C.Send(tx))
	s.mine(1)
	if _, ok := wc.C.Unspent(op2); !ok {
		t.Fatal("the second coin should still be there")
	}
	if err := s.keysHiddenErr(); err == nil || !strings.Contains(err.Error(), "already on the chain") {
		t.Fatalf("the check didn't notice a key on the chain with a coin still at its address: %v", err)
	}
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
	cfgs := map[string]nodes.UTXOConfig{"btc": s.eng.Cfg}
	rpc := map[string]string{"btc": s.eng.RPCAddr()}
	x2, err := exchange.NewExchange(cfgs, rpc)
	s.ok(err)
	_, err = x2.Load(xf)
	s.ok(err)
	w2, err := wallet.NewWallet(s.w.Base, cfgs, rpc)
	s.ok(err)
	_, err = w2.Load(wf)
	s.ok(err)
	after := w2.Chains["btc"].Vault
	if !after.Def.Hidden || len(after.Gens) != 2 || len(after.States) != len(before.States) {
		t.Fatalf("the vault came back as hidden=%v with %d generations, %d states", after.Def.Hidden, len(after.Gens), len(after.States))
	}
	for i, st := range before.States {
		if after.States[i].Etx.TxHash() != st.Etx.TxHash() || after.States[i].Utx.TxHash() != st.Utx.TxHash() {
			t.Fatalf("state #%d rebuilt differently", i)
		}
	}
	if after.Gen().ExitTx.TxHash() != before.Gen().ExitTx.TxHash() {
		t.Fatal("the exit request rebuilt differently")
	}
	if !bytes.Equal(w2.Chains["btc"].HD.Seed, s.w.Chains["btc"].HD.Seed) || w2.Chains["btc"].HD.Next != s.w.Chains["btc"].HD.Next {
		t.Fatal("the wallet's addresses weren't kept")
	}
	if b1, b2 := s.w.Balance("btc"), w2.Balance("btc"); b1 != b2 {
		t.Fatalf("balance %d before saving, %d after loading", b1, b2)
	}
	// The loaded wallet's exit request and latest state still work: it
	// publishes its own copy once the exchange doesn't answer.
	xv := x2.Vaults[after.ID]
	if xv == nil || !xv.Def.Hidden {
		t.Fatal("the exchange lost the vault")
	}
	w2.Tick() // it hears from the exchange that its latest state is the newest (wallet/catchup.go)
	s.ok(s.w.Admin("btc", "offline", 0))
	s.w = w2
	s.ok(w2.Exit("btc"))
	s.mine(1)
	if after.PublishedBy != "user" {
		t.Fatalf("published by %q", after.PublishedBy)
	}
	s.mine(int(after.Def.D2) + 1)
	if after.SweepKind != "user" {
		t.Fatalf("sweep %q, want user", after.SweepKind)
	}
	s.keysHidden()
}

// TestWalletAddressesUsedOnce: the wallet hands out a new address once coins
// arrive, change goes to new addresses, and old coins at the first
// (Taproot) address still spend.
func TestWalletAddressesUsedOnce(t *testing.T) {
	s := newSplit(t, "btc")
	wc := s.w.Chains["btc"]
	a1 := s.w.WalletScript("btc")
	if !txscript.IsPayToWitnessPubKeyHash(a1) {
		t.Fatalf("the receive address isn't a SegWit v0 key-hash address: %s", hex.EncodeToString(a1))
	}
	if !bytes.Equal(a1, s.w.WalletScript("btc")) {
		t.Fatal("the receive address changed before anything arrived")
	}
	op, err := s.eng.Faucet(a1, basics.Unit)
	s.ok(err)
	s.w.AddCoins("btc", op, basics.Unit)
	if bytes.Equal(a1, s.w.WalletScript("btc")) {
		t.Fatal("the receive address wasn't replaced once coins arrived")
	}
	// A coin at the first key's Taproot address (wallets made earlier) spends too.
	op, err = s.eng.Faucet(wc.Pay, basics.Unit)
	s.ok(err)
	s.w.Mu.Lock()
	wc.AddCoin(op, basics.Unit, wc.Pay)
	s.w.Mu.Unlock()
	s.mine(1)
	total := s.w.Balance("btc")
	s.ok(s.w.Open("btc", total-5000)) // needs every coin, the Taproot one included
	v := s.vault()
	used := false
	for _, in := range v.Fund.TxIn {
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
	if !wc.Ours(v.Def.UserPay) || bytes.Equal(v.Def.UserPay, a1) {
		t.Fatal("the vault's payout address isn't a new wallet address")
	}
	if got := s.w.Balance("btc"); got < total-5000-3*nodes.TxFee {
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
