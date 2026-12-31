//go:build !js

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/store"
	"castlekeep-console/wallet"
)

// TestSaveWithPassword: a wallet and an exchange with passwords trade, save,
// and load again; the files don't show their contents; a wrong or missing
// password loads nothing.
func TestSaveWithPassword(t *testing.T) {
	s := newSplit(t, "btc")
	dir := t.TempDir()
	xk, _ := store.NewSealKey([]byte("exchange-pass"))
	wk, _ := store.NewSealKey([]byte("wallet-pass"))
	s.x.Seal, s.w.Seal = xk, wk
	xf, wf := filepath.Join(dir, "exchange.json"), filepath.Join(dir, "wallet.json")
	s.x.SaveTo(xf)
	s.w.SaveTo(wf)
	s.open()
	s.ok(s.w.Order("btc", "sell", 30_000_000))
	s.w.Save()
	s.x.Tick()

	for _, f := range []string{xf, wf} {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := store.AsSealed(data); !ok {
			t.Fatalf("%s isn't sealed", f)
		}
		if bytes.Contains(data, []byte(s.w.Account)) {
			t.Fatalf("%s shows the account in plain text", f)
		}
	}

	cfgs := map[string]nodes.UTXOConfig{"btc": s.eng.Cfg}
	rpc := map[string]string{"btc": s.eng.RPCAddr()}
	load := func(k *store.SealKey) (*wallet.Wallet, error) {
		nw, err := wallet.NewWallet("http://127.0.0.1:1", cfgs, rpc)
		if err != nil {
			t.Fatal(err)
		}
		nw.Seal = k
		_, err = nw.Load(wf)
		return nw, err
	}
	if _, err := load(nil); err == nil || !strings.Contains(err.Error(), "password") {
		t.Fatalf("no password: %v", err)
	}
	bad, _ := store.NewSealKey([]byte("not-the-one"))
	if _, err := load(bad); !errors.Is(err, store.ErrWrongPassword) {
		t.Fatalf("wrong password: %v", err)
	}
	nw, err := load(&store.SealKey{Pass: []byte("wallet-pass")})
	if err != nil {
		t.Fatal(err)
	}
	sameRecord(t, "wallet", s.w.Record(), nw.Record())

	nx, err := exchange.NewExchange(cfgs, rpc)
	if err != nil {
		t.Fatal(err)
	}
	nx.Seal = &store.SealKey{Pass: []byte("exchange-pass")}
	if _, err := nx.Load(xf); err != nil {
		t.Fatal(err)
	}
	sameRecord(t, "exchange", s.x.Record(), nx.Record())
}
