//go:build !js

package main

// MuSig2 key-path spends of the vault (rules/vault_btc_musig.go): settling and splices look
// like an ordinary single-key Taproot payment on the chain, still need both
// sides, refuse a bad partial signature, never sign twice with one nonce,
// and leave vaults opened without MuSig2 working as before.

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"testing"

	"castlekeep-console/demo"
	"castlekeep-console/door"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"

	"github.com/btcsuite/btcd/btcec/v2/schnorr/musig2"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
)

// onChain fetches a transaction from the node.
func onChain(t *testing.T, c *nodes.ChainConn, txid string) *wire.MsgTx {
	t.Helper()
	h, err := chainhash.NewHashFromStr(txid)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := c.RPC.GetRawTransaction(h)
	if err != nil {
		t.Fatalf("transaction %s not found: %v", txid, err)
	}
	return tx.MsgTx()
}

// keyPathWitness: one 64-byte signature, as for any single-key Taproot payment.
func keyPathWitness(t *testing.T, what string, tx *wire.MsgTx) {
	t.Helper()
	if w := tx.TxIn[0].Witness; len(w) != 1 || len(w[0]) != 64 {
		t.Fatalf("%s: witness has %d items, want one 64-byte signature", what, len(w))
	}
}

func TestMuSig2SplitBitcoin(t *testing.T)  { runMuSig2Split(t, "btc") }
func TestMuSig2SplitLitecoin(t *testing.T) { runMuSig2Split(t, "ltc") }

func runMuSig2Split(t *testing.T, chain string) {
	t.Run("SettleUsesKeyPath", func(t *testing.T) {
		s := newSplit(t, chain)
		s.open()
		if !s.vault().Def.Musig || !s.vault().Def.V.KeyPath() {
			t.Fatal("a new vault has no MuSig2 key path")
		}
		s.ok(s.w.Order(chain, "sell", 60_000_000))
		s.ok(s.w.Settle(chain))
		s.mine(1)
		tx := onChain(t, s.w.Chains[chain].C, s.vault().CloseTx.TxHash().String())
		keyPathWitness(t, "settlement", tx)
		if s.w.Chains[chain].C.Confs(tx) < 1 {
			t.Fatal("the settlement didn't confirm")
		}
		s.balance("after settling", -60_000_000-2*nodes.TxFee, 1500)
	})

	t.Run("SpliceUsesKeyPath", func(t *testing.T) {
		s := newSplit(t, chain)
		s.open()
		s.ok(s.w.Capacity(chain, oneCoin))
		s.mine(1)
		keyPathWitness(t, "splice", onChain(t, s.w.Chains[chain].C, s.vault().SpliceTx.TxHash().String()))
		if !s.vault().SpliceFinished {
			t.Fatal("the splice didn't finish")
		}
		s.cashFor(80_000_000)
		s.ok(s.w.Order(chain, "buy", 80_000_000))
		// A second splice, then settle: all through the key path.
		s.ok(s.w.Capacity(chain, oneCoin/2))
		s.mine(1)
		keyPathWitness(t, "second splice", onChain(t, s.w.Chains[chain].C, s.vault().SpliceTx.TxHash().String()))
		s.ok(s.w.Settle(chain))
		s.mine(1)
		keyPathWitness(t, "settlement after splices", onChain(t, s.w.Chains[chain].C, s.vault().CloseTx.TxHash().String()))
		s.balance("bought 0.8 and settled", 79_800_000-rules.CapacityFee(oneCoin/2)-2*nodes.TxFee, 1500)
	})

	t.Run("BadPartialSignatureRefused", func(t *testing.T) {
		s := newSplit(t, chain)
		s.open()
		s.x.Tamper = true // the exchange's next partial signature is damaged
		s.refused(s.w.Settle(chain), "MuSig2 signature")
		if s.vault().Closed != "" {
			t.Fatal("the vault was closed with a bad signature")
		}
		// Asking again uses new nonces on both sides and works.
		s.ok(s.w.Settle(chain))
		s.mine(1)
		keyPathWitness(t, "settlement", onChain(t, s.w.Chains[chain].C, s.vault().CloseTx.TxHash().String()))
		s.balance("settled", -2*nodes.TxFee, 1500)
	})

	t.Run("NoNoncesSaved", func(t *testing.T) {
		s := newSplit(t, chain)
		s.open()
		// A splice the wallet never finishes: the exchange has signed its
		// part. Its saved file holds none of it, and after a restart the
		// half-done splice is gone.
		n, err := rules.NewMusigNonce(s.vault().Key)
		s.ok(err)
		_, uh := rules.NewSecret()
		var off talk.CapacityOffer
		s.ok(door.Call(s.w.Base, "/v1/capacity", talk.CapacityReq{VaultID: s.vault().ID, Sats: oneCoin, UHash: uh, UserNonce: n.Pub(), Proto: talk.SafeProto}, &off))
		if len(off.SpliceNonce) != musig2.PubNonceSize {
			t.Fatalf("offer: nonce %d bytes", len(off.SpliceNonce))
		}
		// Nor does the wallet get what would send the splice before it has signed.
		if tx, err := nodes.ParseTxHex(off.SpliceTx); err != nil || tx.HasWitness() {
			t.Fatal("the offer's splice already has signatures")
		}
		data, _ := json.Marshal(s.x.Record())
		for _, b := range [][]byte{off.SpliceNonce, rules.EncodePartial(s.x.Vaults[s.vault().ID].Pend.XPartial), n.Pub()} {
			if bytes.Contains(data, []byte(base64.StdEncoding.EncodeToString(b))) {
				t.Fatal("the exchange's saved data holds a nonce or partial signature")
			}
		}
		file := t.TempDir() + "/exchange.json"
		s.x.SaveTo(file)
		nx, _ := exchange.NewExchange(map[string]nodes.UTXOConfig{chain: s.eng.Cfg}, map[string]string{chain: s.eng.RPCAddr()})
		if _, err := nx.Load(file); err != nil {
			t.Fatal(err)
		}
		if v := nx.Vaults[s.vault().ID]; v == nil || v.Pend != nil || !v.Def.Musig {
			t.Fatal("after loading: the vault is missing, still has a half-done splice, or lost MuSig2")
		}
	})

	t.Run("OldVaultsUseTheScript", func(t *testing.T) {
		rules.NewVaultsMuSig2 = false // an exchange from before MuSig2
		defer func() { rules.NewVaultsMuSig2 = true }()
		s := newSplit(t, chain)
		s.open()
		if s.vault().Def.Musig || s.vault().Def.V.KeyPath() {
			t.Fatal("an old-style vault has a key path")
		}
		s.ok(s.w.Capacity(chain, oneCoin/2))
		s.mine(1)
		if w := onChain(t, s.w.Chains[chain].C, s.vault().SpliceTx.TxHash().String()).TxIn[0].Witness; len(w) != 4 {
			t.Fatalf("old-style splice: %d witness items, want 4 (two signatures, script, control block)", len(w))
		}
		// Saved and loaded, it stays an old-style vault.
		file := t.TempDir() + "/wallet.json"
		s.w.SaveTo(file)
		nw, _ := wallet.NewWallet(s.w.Base, map[string]nodes.UTXOConfig{chain: s.eng.Cfg}, map[string]string{chain: s.eng.RPCAddr()})
		if _, err := nw.Load(file); err != nil {
			t.Fatal(err)
		}
		if v := nw.Chains[chain].Vault; v == nil || v.Def.Musig || !bytes.Equal(v.Def.V.PkScript, s.vault().Def.V.PkScript) {
			t.Fatal("the loaded old-style vault changed")
		}
		s.ok(s.w.Settle(chain))
		s.mine(1)
		if w := onChain(t, s.w.Chains[chain].C, s.vault().CloseTx.TxHash().String()).TxIn[0].Witness; len(w) != 4 {
			t.Fatalf("old-style settlement: %d witness items, want 4", len(w))
		}
		s.balance("settled", -rules.CapacityFee(oneCoin/2)-2*nodes.TxFee, 1500)
	})
}

// TestMuSig2Console: the one-program console settles and splices through
// the key path too.
func TestMuSig2Console(t *testing.T) {
	for _, chain := range []string{"btc", "ltc"} {
		t.Run(chain, func(t *testing.T) {
			h := newHarness(t, chain)
			e := h.e.(*demo.UTXOEngine)
			utxoLock(h)
			h.do(talk.ActionReq{Action: "capacity", Sats: oneCoin / 2})
			h.mine(1)
			splice := e.Vault.FundTxid
			h.order("sell", 30_000_000)
			h.do(talk.ActionReq{Action: "settle"})
			h.expectAccepted("cooperative settlement")
			h.mine(1)
			h.expectStatus("closed")
			c := &nodes.ChainConn{RPC: e.RPC}
			keyPathWitness(t, "console splice", onChain(t, c, splice))
			keyPathWitness(t, "console settlement", onChain(t, c, e.Vault.CloseTxid))
			if !e.Vault.V.KeyPath() {
				t.Fatal("the console's vault has no key path")
			}
			// The exit request still uses the 2-of-2 script (pre-signed).
			if w := e.Vault.ExitTx.TxIn[0].Witness; len(w) != 4 {
				t.Fatalf("exit request: %d witness items, want the script path", len(w))
			}
		})
	}
}
