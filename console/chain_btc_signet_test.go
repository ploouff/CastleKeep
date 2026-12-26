//go:build !js

package main

// The signet programs find coins sent to them with the node's address index.
// Signet itself can't run in a test (it needs the public network), so this
// checks the same lookup on a private chain with the index switched on.

import (
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
)

func TestCoinsToFindsPayments(t *testing.T) {
	cfg := btcConfig(goBin("btcd"))
	cfg.AddrIndex = true
	e := startOwn(t, cfg)
	c, err := dialChain(e.RPCAddr())
	if err != nil {
		t.Fatal(err)
	}
	k, _ := btcec.NewPrivateKey()
	script := walletScript(k)
	if got := c.coinsTo(script, &cfg.Params); len(got) != 0 {
		t.Fatalf("found %d coins at a new address", len(got))
	}
	op, err := e.Faucet(script, 30_000_000)
	if err != nil {
		t.Fatal(err)
	}
	check := func(when string) {
		t.Helper()
		got := c.coinsTo(script, &cfg.Params)
		if len(got) != 1 || got[0].op != op || got[0].amt != 30_000_000 {
			t.Fatalf("%s: found %+v, want %v for 0.3", when, got, op)
		}
	}
	check("before a block") // the index covers the mempool too
	e.Mine(1)
	check("after a block")
	coins, added := addNew(nil, c.coinsTo(script, &cfg.Params))
	if _, again := addNew(coins, c.coinsTo(script, &cfg.Params)); added != 30_000_000 || again != 0 {
		t.Fatalf("addNew added %d, then %d again", added, again)
	}

	// A wallet that lost track of its coins finds them again, at every address
	// it ever used, a few at a time.
	s := newSplitOn(t, e, "btc", false)
	s.open()
	s.ok(s.w.Settle("btc"))
	s.mine(1)
	_, err = s.w.Send(SendReq{Chain: "btc", Address: address(s.x.WalletScript("btc"), &cfg.Params), Sats: oneCoin / 10}, true)
	s.ok(err)
	s.mine(1)
	had, wc := s.w.Balance("btc"), s.w.chains["btc"]
	if had < oneCoin || len(wc.hd.shown) > 2 {
		t.Fatalf("the wallet holds %d, and showed %d addresses", had, len(wc.hd.shown))
	}
	wc.cfg.Network, wc.coins = "signet", nil
	for i := 0; i <= int(wc.hd.next)/scanOld; i++ {
		wc.lastScan = time.Time{}
		s.w.mu.Lock()
		s.w.scan(wc, false)
		s.w.mu.Unlock()
	}
	if got := s.w.Balance("btc"); got != had {
		t.Fatalf("found %d of %d again", got, had)
	}
	for _, u := range wc.coins {
		if wc.c.spent(u.op) {
			t.Fatalf("a spent coin was added again: %v", u.op)
		}
	}
	wc.coins = nil
	if got, err := s.w.CheckCoins("btc"); err != nil || got != had {
		t.Fatalf("Check for coins found %d of %d: %v", got, had, err)
	}
}

// startOwn starts a chain of the test's own, with settings of its own.
func startOwn(t *testing.T, cfg UTXOConfig) *UTXOEngine {
	t.Helper()
	e := NewUTXOEngine(cfg)
	if !e.available {
		t.Skip("btcd isn't installed")
	}
	e.Start()
	t.Cleanup(e.Stop)
	for i := 0; !e.Snapshot().Ready; i++ {
		if s := e.Snapshot(); s.InitErr != "" || i > 600 {
			t.Fatalf("the chain didn't start: %s", s.InitErr)
		}
		time.Sleep(200 * time.Millisecond)
	}
	return e
}
