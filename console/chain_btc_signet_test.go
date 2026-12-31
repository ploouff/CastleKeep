//go:build !js

package main

// The signet programs find coins sent to them with the node's address index.
// Signet itself can't run in a test (it needs the public network), so this
// checks the same lookup on a private chain with the index switched on.

import (
	"testing"
	"time"

	"castlekeep-console/demo"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/wallet"

	"github.com/btcsuite/btcd/btcec/v2"
)

func TestCoinsToFindsPayments(t *testing.T) {
	cfg := nodes.BTCConfig(goBin("btcd"))
	cfg.AddrIndex = true
	e := startOwn(t, cfg)
	c, err := nodes.DialChain(e.RPCAddr())
	if err != nil {
		t.Fatal(err)
	}
	k, _ := btcec.NewPrivateKey()
	script := rules.WalletScript(k)
	if got := c.CoinsTo(script, &cfg.Params); len(got) != 0 {
		t.Fatalf("found %d coins at a new address", len(got))
	}
	op, err := e.Faucet(script, 30_000_000)
	if err != nil {
		t.Fatal(err)
	}
	check := func(when string) {
		t.Helper()
		got := c.CoinsTo(script, &cfg.Params)
		if len(got) != 1 || got[0].Op != op || got[0].Amt != 30_000_000 {
			t.Fatalf("%s: found %+v, want %v for 0.3", when, got, op)
		}
	}
	check("before a block") // the index covers the mempool too
	e.Mine(1)
	check("after a block")
	coins, added := nodes.AddNew(nil, c.CoinsTo(script, &cfg.Params))
	if _, again := nodes.AddNew(coins, c.CoinsTo(script, &cfg.Params)); added != 30_000_000 || again != 0 {
		t.Fatalf("addNew added %d, then %d again", added, again)
	}

	// A wallet that lost track of its coins finds them again, at every address
	// it ever used, a few at a time.
	s := newSplitOn(t, e, "btc", false)
	s.open()
	s.ok(s.w.Settle("btc"))
	s.mine(1)
	_, err = s.w.Send(wallet.SendReq{Chain: "btc", Address: nodes.Address(s.x.WalletScript("btc"), &cfg.Params), Sats: oneCoin / 10}, true)
	s.ok(err)
	s.mine(1)
	had, wc := s.w.Balance("btc"), s.w.Chains["btc"]
	if had < oneCoin || len(wc.HD.Shown) > 2 {
		t.Fatalf("the wallet holds %d, and showed %d addresses", had, len(wc.HD.Shown))
	}
	wc.Cfg.Network, wc.Coins = "signet", nil
	for i := 0; i <= int(wc.HD.Next)/nodes.ScanOld; i++ {
		wc.LastScan = time.Time{}
		s.w.Mu.Lock()
		s.w.Scan(wc, false)
		s.w.Mu.Unlock()
	}
	if got := s.w.Balance("btc"); got != had {
		t.Fatalf("found %d of %d again", got, had)
	}
	for _, u := range wc.Coins {
		if wc.C.Spent(u.Op) {
			t.Fatalf("a spent coin was added again: %v", u.Op)
		}
	}
	wc.Coins = nil
	if got, err := s.w.CheckCoins("btc"); err != nil || got != had {
		t.Fatalf("Check for coins found %d of %d: %v", got, had, err)
	}
}

// startOwn starts a chain of the test's own, with settings of its own.
func startOwn(t *testing.T, cfg nodes.UTXOConfig) *demo.UTXOEngine {
	t.Helper()
	e := demo.NewUTXOEngine(cfg)
	if !e.Available {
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
