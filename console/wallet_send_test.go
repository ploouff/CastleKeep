//go:build !js

package main

// Sending coins out of the wallet (wallet_send.go). Test networks only.

import (
	"bytes"
	"encoding/json"
	"math/big"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/btcsuite/btcd/btcutil/bech32"
	"github.com/btcsuite/btcd/chaincfg"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
)

// TestSendAddresses checks which addresses the wallet sends to (no node needed).
func TestSendAddresses(t *testing.T) {
	reg, sig := &chaincfg.RegressionNetParams, &chaincfg.SigNetParams
	ltc := ltcConfig("").Params
	prog20, prog32 := bytes.Repeat([]byte{7}, 20), bytes.Repeat([]byte{9}, 32)
	scripts := map[string][]byte{
		"SegWit address":        append([]byte{0x00, 20}, prog20...),
		"SegWit script address": append([]byte{0x00, 32}, prog32...),
		"Taproot address":       append([]byte{0x51, 32}, prog32...),
	}
	for kind, want := range scripts {
		for _, p := range []*chaincfg.Params{reg, sig, &ltc} {
			a := address(want, p)
			for _, typed := range []string{a, " " + strings.ToUpper(a) + "\n"} {
				got, k, err := sendScript(typed, p, "Bitcoin")
				if err != nil || !bytes.Equal(got, want) || k != kind {
					t.Fatalf("%s on %s (%q): got %x %q %v", kind, p.Name, typed, got, k, err)
				}
			}
		}
	}
	refused := func(text string, p *chaincfg.Params, contains string) {
		t.Helper()
		if _, _, err := sendScript(text, p, "Bitcoin"); err == nil || !strings.Contains(err.Error(), contains) {
			t.Fatalf("%q on %s: want a refusal with %q, got %v", text, p.Name, contains, err)
		}
	}
	tb := address(scripts["SegWit address"], sig)
	refused(tb, reg, "another test network")
	refused(address(scripts["SegWit address"], reg), sig, "another test network")
	refused(tb, &ltc, "another test network")
	refused(address(scripts["Taproot address"], &chaincfg.MainNetParams), sig, "main network")
	refused("1BoatSLRHtKNngkdXEeobR76b53LETtpyT", reg, "main network")
	refused("ltc1qg82tyjkdj5w5m7ynzp0hz7ls6ztsre6ydzsxgy", sig, "main network")
	refused(tb[:len(tb)-1]+map[bool]string{true: "q", false: "p"}[tb[len(tb)-1] != 'q'], sig, "doesn't check out")
	refused("0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed", sig, "EVM chain")
	refused("", sig, "Type or paste")
	refused("hello", sig, "isn't a Bitcoin test-network address")
	// Taproot written with the old checksum (bech32, not bech32m) isn't valid.
	conv, _ := bech32.ConvertBits(prog32, 8, 5, true)
	old, _ := bech32.Encode("tb", append([]byte{1}, conv...))
	refused(old, sig, "doesn't check out")
	// Older-style test-network addresses are fine.
	if _, k, err := sendScript("mipcBbFg9gMiCh81Kj8tqqdgoZub1ZJRfn", sig, "Bitcoin"); err != nil || k != "older-style address" {
		t.Fatalf("older-style address: %q %v", k, err)
	}

	// EVM: any case is fine, mixed case must match its checksum (EIP-55).
	good := "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed"
	for _, typed := range []string{good, strings.ToLower(good), "0x" + strings.ToUpper(good[2:]), "  " + good} {
		if got, err := evmAddress(typed, "Ethereum"); err != nil || got != good {
			t.Fatalf("%q: got %q %v", typed, got, err)
		}
	}
	for text, contains := range map[string]string{
		"0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAeD": "doesn't check out",
		"0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAe":  "whole address",
		tb: "isn't an address on Ethereum",
		"": "Type or paste",
	} {
		if _, err := evmAddress(text, "Ethereum"); err == nil || !strings.Contains(err.Error(), contains) {
			t.Fatalf("%q: want a refusal with %q, got %v", text, contains, err)
		}
	}
}

// TestSendBitcoin sends part of the wallet, then everything, on a local
// test chain, and checks what arrives, the fee and the history.
func TestSendBitcoin(t *testing.T) {
	s := newSplit(t, "btc")
	w, wc := s.w, s.w.chains["btc"]
	params := &s.eng.cfg.Params
	to := s.x.WalletScript("btc") // another wallet: the exchange's
	addr := address(to, params)

	s.refused(sendErr(w.Send(SendReq{Chain: "btc", Address: addr, Sats: 500, All: false}, false)), "Send more than")
	s.refused(sendErr(w.Send(SendReq{Chain: "btc", Address: addr, Sats: 3 * unit, All: false}, false)), "Your wallet holds")
	s.refused(sendErr(w.Send(SendReq{Chain: "btc", Address: addr, Sats: 2 * unit, All: false}, false)), "also needs a network fee")
	s.refused(sendErr(w.Send(SendReq{Chain: "btc", Address: "bc1qar0srrr7xfkvy5l643lydnw9re59gtzzwf5mdq", Sats: unit / 10, All: false}, false)), "main network")

	// The page's quote, through /api/send.
	rec := httptest.NewRecorder()
	body, _ := json.Marshal(SendReq{Chain: "btc", Address: addr, Sats: 30_000_000, All: false})
	sendAPI(w)(rec, httptest.NewRequest("POST", "/api/send", bytes.NewReader(body)))
	var q SendQuote
	if err := json.NewDecoder(rec.Body).Decode(&q); err != nil || q.Error != "" {
		t.Fatalf("quote: %v %+v", err, q)
	}
	if q.Sats != 30_000_000 || q.Fee < txFee || q.Total != q.Sats+q.Fee || q.Left != s.start-q.Total || q.Kind != "Taproot address" || q.Txid != "" {
		t.Fatalf("quote: %+v", q)
	}
	t.Logf("quote: %+v", q)
	if s.w.Balance("btc") != s.start {
		t.Fatal("a quote moved coins")
	}

	sent, err := w.Send(SendReq{Chain: "btc", Address: addr, Sats: 30_000_000, All: false}, true)
	s.ok(err)
	if sent.Txid == "" || sent.Sats != q.Sats || sent.Fee != q.Fee {
		t.Fatalf("sent: %+v (quote %+v)", sent, q)
	}
	s.mine(1)
	paid := func(txid string, want int64) {
		t.Helper()
		h, _ := chainhash.NewHashFromStr(txid)
		tx, err := wc.c.rpc.GetRawTransaction(h)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range tx.MsgTx().TxOut {
			if bytes.Equal(o.PkScript, to) && o.Value == want {
				return
			}
		}
		t.Fatalf("%s doesn't pay %s to the address", txid, fmtCoin(want, "BTC"))
	}
	paid(sent.Txid, sent.Sats)
	s.balance("after sending 0.3", -sent.Total, 0)
	if e := w.hist[len(w.hist)-1]; e.Kind != "send" || e.Chain != "btc" || e.Sats != sent.Sats || e.Note != addr {
		t.Fatalf("history: %+v", e)
	}

	// Max: everything, nothing left behind.
	all, err := w.Send(SendReq{Chain: "btc", Address: addr, Sats: 0, All: true}, false)
	s.ok(err)
	if all.Left != 0 || all.Total != s.start-sent.Total || all.Most != all.Sats {
		t.Fatalf("max quote: %+v", all)
	}
	all, err = w.Send(SendReq{Chain: "btc", Address: addr, Sats: 0, All: true}, true)
	s.ok(err)
	s.mine(1)
	paid(all.Txid, all.Sats)
	if b := w.Balance("btc"); b != 0 {
		t.Fatalf("after Max the wallet holds %s", fmtCoin(b, "BTC"))
	}
	s.refused(sendErr(w.Send(SendReq{Chain: "btc", Address: addr, Sats: unit / 10, All: false}, false)), "no BTC to send")
}

// TestSendEthereum sends on a local EVM chain, then sends everything while a
// vault is open and checks that what's kept back pays for leaving it alone.
func TestSendEthereum(t *testing.T) {
	s := newSplitEth(t, "eth")
	w, ee := s.w, s.ee
	to := "0x1111111111111111111111111111111111111111"
	we := w.evm["eth"]

	s.refused(sendErr(w.Send(SendReq{Chain: "eth", Address: we.addr, Sats: unit / 10, All: false}, false)), "your own wallet")
	s.refused(sendErr(w.Send(SendReq{Chain: "eth", Address: we.c.contract, Sats: unit / 10, All: false}, false)), "vault contract")
	s.refused(sendErr(w.Send(SendReq{Chain: "eth", Address: to, Sats: 3 * unit, All: false}, false)), "at most")
	s.refused(sendErr(w.Send(SendReq{Chain: "eth", Address: "tb1qar0srrr7xfkvy5l643lydnw9re59gtzzwf5mdq", Sats: unit / 10, All: false}, false)), "start with 0x")

	q, err := w.Send(SendReq{Chain: "eth", Address: to, Sats: unit / 2, All: false}, false)
	s.ok(err)
	if q.Sats != unit/2 || q.Fee <= 0 || q.Total != q.Sats+q.Fee || q.Most <= unit || q.Warn != "" || q.Address != checksumAddr(to) {
		t.Fatalf("quote: %+v", q)
	}
	t.Logf("quote: %+v", q)
	sent, err := w.Send(SendReq{Chain: "eth", Address: to, Sats: unit / 2, All: false}, true)
	s.ok(err)
	s.mine(1)
	if got := ee.balance(to); got.Cmp(toWei(unit/2)) != 0 {
		t.Fatalf("the address got %s wei", got)
	}
	s.within("after sending 0.5", -unit/2)
	if e := w.hist[len(w.hist)-1]; e.Kind != "send" || e.Sats != unit/2 || e.Note != sent.Address {
		t.Fatalf("history: %+v", e)
	}

	// With a vault open, Max keeps back the gas of leaving it alone.
	s.open()
	all, err := w.Send(SendReq{Chain: "eth", Address: to, Sats: 0, All: true}, false)
	s.ok(err)
	if !strings.Contains(all.Warn, "vault is open") || all.Sats <= 0 {
		t.Fatalf("max quote with a vault: %+v", all)
	}
	s.refused(sendErr(w.Send(SendReq{Chain: "eth", Address: to, Sats: all.Sats + unit/1000, All: false}, false)), "kept back for your vault")
	all, err = w.Send(SendReq{Chain: "eth", Address: to, Sats: 0, All: true}, true)
	s.ok(err)
	s.mine(1)
	left := ee.balance(we.addr)
	if left.Cmp(new(big.Int).Mul(big.NewInt(sendKeepGas/2), big.NewInt(1_000_000_000))) < 0 {
		t.Fatalf("only %s wei left after Max", left)
	}
	t.Logf("left after Max with a vault open: %s wei", left)
	s.ok(w.EthExit("eth"))
	s.mine(1)
	s.finish()
	if _, _, _, closed := w.EthVault("eth"); closed == "" {
		t.Fatal("the vault didn't close")
	}
}

// sendErr keeps a Send's error.
func sendErr(_ SendQuote, err error) error { return err }

// TestLockKeepsFee: a lock leaves enough in the wallet for the network fees of
// getting out alone again, also when you type in everything you have.
func TestLockKeepsFee(t *testing.T) {
	for _, pq := range []bool{false, true} {
		s := newSplitEth(t, "eth")
		w, we := s.w, s.w.evm["eth"]
		all := w.EthBalance("eth")
		s.refused(w.EthOpen("eth", all, pq), "so you can always get out alone")
		gas := int64(buyGas)
		if pq {
			gas = buyGasPQ
		}
		fee, err := w.openFee(we, gas)
		s.ok(err)
		most := all - fromWei(fee) - 1
		s.refused(w.EthOpen("eth", most+1, pq), "You can lock at most "+fmtCoin(most, "ETH"))
		if we.vault != nil {
			t.Fatal("a refused lock left a vault behind")
		}
		s.ok(w.EthOpen("eth", most, pq))
		s.mine(1)
		s.ok(s.x.setMode("eth", "offline"))
		s.ok(w.EthExit("eth"))
		s.mine(1)
		s.finish()
		if _, _, _, closed := w.EthVault("eth"); closed == "" {
			t.Fatalf("quantum %v: the vault didn't close", pq)
		}

		// With next to nothing, a dollar vault can't be opened either: its
		// fees come out of the same coins.
		q, err := w.Send(SendReq{Chain: "eth", Address: "0x1111111111111111111111111111111111111111", All: true}, true)
		s.ok(err)
		s.mine(1)
		if left := w.EthBalance("eth"); left > all/1000 {
			t.Fatalf("%d left after sending %d", left, q.Sats)
		}
		s.refused(w.EthOpen("eth", 1, pq), "You need a little ETH in your wallet first")
		if u := w.evm[usdOn("eth")]; u != nil {
			s.refused(w.EthOpen(usdOn("eth"), 100*unit, false), "for Ethereum's network fees")
		}
	}
}
