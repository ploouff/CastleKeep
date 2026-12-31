//go:build !js

package main

// Sending coins out of the wallet (wallet/send.go). Test networks only.

import (
	"bytes"
	"encoding/json"
	"math/big"
	"net/http/httptest"
	"strings"
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/wallet"

	"github.com/btcsuite/btcd/chaincfg/chainhash"
)

// TestSendBitcoin sends part of the wallet, then everything, on a local
// test chain, and checks what arrives, the fee and the history.
func TestSendBitcoin(t *testing.T) {
	s := newSplit(t, "btc")
	w, wc := s.w, s.w.Chains["btc"]
	params := &s.eng.Cfg.Params
	to := s.x.WalletScript("btc") // another wallet: the exchange's
	addr := nodes.Address(to, params)

	s.refused(sendErr(w.Send(wallet.SendReq{Chain: "btc", Address: addr, Sats: 500, All: false}, false)), "Send more than")
	s.refused(sendErr(w.Send(wallet.SendReq{Chain: "btc", Address: addr, Sats: 3 * basics.Unit, All: false}, false)), "Your wallet holds")
	s.refused(sendErr(w.Send(wallet.SendReq{Chain: "btc", Address: addr, Sats: 2 * basics.Unit, All: false}, false)), "also needs a network fee")
	s.refused(sendErr(w.Send(wallet.SendReq{Chain: "btc", Address: "bc1qar0srrr7xfkvy5l643lydnw9re59gtzzwf5mdq", Sats: basics.Unit / 10, All: false}, false)), "main network")

	// The page's quote, through /api/send.
	rec := httptest.NewRecorder()
	body, _ := json.Marshal(wallet.SendReq{Chain: "btc", Address: addr, Sats: 30_000_000, All: false})
	wallet.SendAPI(w)(rec, httptest.NewRequest("POST", "/api/send", bytes.NewReader(body)))
	var q wallet.SendQuote
	if err := json.NewDecoder(rec.Body).Decode(&q); err != nil || q.Error != "" {
		t.Fatalf("quote: %v %+v", err, q)
	}
	if q.Sats != 30_000_000 || q.Fee < nodes.TxFee || q.Total != q.Sats+q.Fee || q.Left != s.start-q.Total || q.Kind != "Taproot address" || q.Txid != "" {
		t.Fatalf("quote: %+v", q)
	}
	t.Logf("quote: %+v", q)
	if s.w.Balance("btc") != s.start {
		t.Fatal("a quote moved coins")
	}

	sent, err := w.Send(wallet.SendReq{Chain: "btc", Address: addr, Sats: 30_000_000, All: false}, true)
	s.ok(err)
	if sent.Txid == "" || sent.Sats != q.Sats || sent.Fee != q.Fee {
		t.Fatalf("sent: %+v (quote %+v)", sent, q)
	}
	s.mine(1)
	paid := func(txid string, want int64) {
		t.Helper()
		h, _ := chainhash.NewHashFromStr(txid)
		tx, err := wc.C.RPC.GetRawTransaction(h)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range tx.MsgTx().TxOut {
			if bytes.Equal(o.PkScript, to) && o.Value == want {
				return
			}
		}
		t.Fatalf("%s doesn't pay %s to the address", txid, basics.FmtCoin(want, "BTC"))
	}
	paid(sent.Txid, sent.Sats)
	s.balance("after sending 0.3", -sent.Total, 0)
	if e := w.Hist[len(w.Hist)-1]; e.Kind != "send" || e.Chain != "btc" || e.Sats != sent.Sats || e.Note != addr {
		t.Fatalf("history: %+v", e)
	}

	// Max: everything, nothing left behind.
	all, err := w.Send(wallet.SendReq{Chain: "btc", Address: addr, Sats: 0, All: true}, false)
	s.ok(err)
	if all.Left != 0 || all.Total != s.start-sent.Total || all.Most != all.Sats {
		t.Fatalf("max quote: %+v", all)
	}
	all, err = w.Send(wallet.SendReq{Chain: "btc", Address: addr, Sats: 0, All: true}, true)
	s.ok(err)
	s.mine(1)
	paid(all.Txid, all.Sats)
	if b := w.Balance("btc"); b != 0 {
		t.Fatalf("after Max the wallet holds %s", basics.FmtCoin(b, "BTC"))
	}
	s.refused(sendErr(w.Send(wallet.SendReq{Chain: "btc", Address: addr, Sats: basics.Unit / 10, All: false}, false)), "no BTC to send")
}

// TestSendEthereum sends on a local EVM chain, then sends everything while a
// vault is open and checks that what's kept back pays for leaving it alone.
func TestSendEthereum(t *testing.T) {
	s := newSplitEth(t, "eth")
	w, ee := s.w, s.ee
	to := "0x1111111111111111111111111111111111111111"
	we := w.EVM["eth"]

	s.refused(sendErr(w.Send(wallet.SendReq{Chain: "eth", Address: we.Addr, Sats: basics.Unit / 10, All: false}, false)), "your own wallet")
	s.refused(sendErr(w.Send(wallet.SendReq{Chain: "eth", Address: we.C.Contract, Sats: basics.Unit / 10, All: false}, false)), "vault contract")
	s.refused(sendErr(w.Send(wallet.SendReq{Chain: "eth", Address: to, Sats: 3 * basics.Unit, All: false}, false)), "at most")
	s.refused(sendErr(w.Send(wallet.SendReq{Chain: "eth", Address: "tb1qar0srrr7xfkvy5l643lydnw9re59gtzzwf5mdq", Sats: basics.Unit / 10, All: false}, false)), "start with 0x")

	q, err := w.Send(wallet.SendReq{Chain: "eth", Address: to, Sats: basics.Unit / 2, All: false}, false)
	s.ok(err)
	if q.Sats != basics.Unit/2 || q.Fee <= 0 || q.Total != q.Sats+q.Fee || q.Most <= basics.Unit || q.Warn != "" || q.Address != wallet.ChecksumAddr(to) {
		t.Fatalf("quote: %+v", q)
	}
	t.Logf("quote: %+v", q)
	sent, err := w.Send(wallet.SendReq{Chain: "eth", Address: to, Sats: basics.Unit / 2, All: false}, true)
	s.ok(err)
	s.mine(1)
	if got := ee.Balance(to); got.Cmp(nodes.ToWei(basics.Unit/2)) != 0 {
		t.Fatalf("the address got %s wei", got)
	}
	s.within("after sending 0.5", -basics.Unit/2)
	if e := w.Hist[len(w.Hist)-1]; e.Kind != "send" || e.Sats != basics.Unit/2 || e.Note != sent.Address {
		t.Fatalf("history: %+v", e)
	}

	// With a vault open, Max keeps back the gas of leaving it alone.
	s.open()
	all, err := w.Send(wallet.SendReq{Chain: "eth", Address: to, Sats: 0, All: true}, false)
	s.ok(err)
	if !strings.Contains(all.Warn, "vault is open") || all.Sats <= 0 {
		t.Fatalf("max quote with a vault: %+v", all)
	}
	s.refused(sendErr(w.Send(wallet.SendReq{Chain: "eth", Address: to, Sats: all.Sats + basics.Unit/1000, All: false}, false)), "kept back for your vault")
	all, err = w.Send(wallet.SendReq{Chain: "eth", Address: to, Sats: 0, All: true}, true)
	s.ok(err)
	s.mine(1)
	left := ee.Balance(we.Addr)
	if left.Cmp(new(big.Int).Mul(big.NewInt(rules.SendKeepGas/2), big.NewInt(1_000_000_000))) < 0 {
		t.Fatalf("only %s wei left after Max", left)
	}
	t.Logf("left after Max with a vault open: %s wei", left)
	s.ok(w.Exit("eth"))
	s.mine(1)
	s.finish()
	if _, _, _, closed := w.EthVault("eth"); closed == "" {
		t.Fatal("the vault didn't close")
	}
}

// sendErr keeps a Send's error.
func sendErr(_ wallet.SendQuote, err error) error { return err }

// TestLockKeepsFee: a lock leaves enough in the wallet for the network fees of
// getting out alone again, also when you type in everything you have.
func TestLockKeepsFee(t *testing.T) {
	for _, pq := range []bool{false, true} {
		s := newSplitEth(t, "eth")
		w, we := s.w, s.w.EVM["eth"]
		all := w.EthBalance("eth")
		s.refused(w.EthOpen("eth", all, pq), "so you can always get out alone")
		gas := int64(wallet.BuyGas)
		if pq {
			gas = wallet.BuyGasPQ
		}
		fee, err := w.OpenFee(we, gas)
		s.ok(err)
		most := all - nodes.FromWei(fee) - 1
		s.refused(w.EthOpen("eth", most+1, pq), "You can lock at most "+basics.FmtCoin(most, "ETH"))
		if we.Vault != nil {
			t.Fatal("a refused lock left a vault behind")
		}
		s.ok(w.EthOpen("eth", most, pq))
		s.mine(1)
		s.ok(setMode(s.x, "eth", "offline"))
		s.ok(w.Exit("eth"))
		s.mine(1)
		s.finish()
		if _, _, _, closed := w.EthVault("eth"); closed == "" {
			t.Fatalf("quantum %v: the vault didn't close", pq)
		}

		// With next to nothing, a dollar vault can't be opened either: its
		// fees come out of the same coins.
		q, err := w.Send(wallet.SendReq{Chain: "eth", Address: "0x1111111111111111111111111111111111111111", All: true}, true)
		s.ok(err)
		s.mine(1)
		if left := w.EthBalance("eth"); left > all/1000 {
			t.Fatalf("%d left after sending %d", left, q.Sats)
		}
		s.refused(w.EthOpen("eth", 1, pq), "You need a little ETH in your wallet first")
		if u := w.EVM[nodes.USDOn("eth")]; u != nil {
			s.refused(w.EthOpen(nodes.USDOn("eth"), 100*basics.Unit, false), "for Ethereum's network fees")
		}
	}
}
