//go:build !js

package main

// Tests for the separate exchange and wallet programs (Bitcoin and
// Litecoin). The exchange runs as a real HTTP server; the wallet talks to it
// over HTTP and both read the same local test node. Neither side has the
// other's private keys. Test networks only.

import (
	"net/http/httptest"
	"strings"
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/demo"
	"castlekeep-console/door"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
)

type splitEnv struct {
	t      *testing.T
	chain  string
	eng    *demo.UTXOEngine
	x      *exchange.Exchange
	w      *wallet.Wallet
	start  int64
	hidden bool  // open hidden-key vaults (rules/vault_btc_hidden.go)
	from   int64 // the height the test's own transactions start at
}

func newSplit(t *testing.T, chain string) *splitEnv { return newSplitKind(t, chain, false) }

func newSplitKind(t *testing.T, chain string, hidden bool) *splitEnv {
	return newSplitOn(t, engine(t, chain).(*demo.UTXOEngine), chain, hidden)
}

func newSplitOn(t *testing.T, e *demo.UTXOEngine, chain string, hidden bool) *splitEnv {
	cfgs := map[string]nodes.UTXOConfig{chain: e.Cfg}
	rpc := map[string]string{chain: e.RPCAddr()}
	x, err := exchange.NewExchange(cfgs, rpc)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(x.Handler())
	t.Cleanup(srv.Close)
	w, err := wallet.NewWallet(srv.URL, cfgs, rpc)
	if err != nil {
		t.Fatal(err)
	}
	s := &splitEnv{t: t, chain: chain, eng: e, x: x, w: w, hidden: hidden}
	s.from = w.Chains[chain].C.Height() + 1
	op, err := e.Faucet(x.WalletScript(chain), 10*basics.Unit)
	if err != nil {
		t.Fatal(err)
	}
	x.AddCoins(chain, op, 10*basics.Unit)
	op, err = e.Faucet(w.WalletScript(chain), 2*basics.Unit)
	if err != nil {
		t.Fatal(err)
	}
	w.AddCoins(chain, op, 2*basics.Unit)
	s.mine(1)
	s.start = w.Balance(chain)
	return s
}

// mine mines n blocks one at a time, letting both watchtowers look after each.
func (s *splitEnv) mine(n int) {
	s.t.Helper()
	for i := 0; i < n; i++ {
		if err := s.eng.Mine(1); err != nil {
			s.t.Fatal(err)
		}
		s.x.Tick()
		s.w.Tick()
	}
}

func (s *splitEnv) ok(err error) {
	s.t.Helper()
	if err != nil {
		s.t.Fatal(err)
	}
}

func (s *splitEnv) refused(err error, contains string) {
	s.t.Helper()
	if err == nil {
		s.t.Fatalf("expected a refusal containing %q, got none", contains)
	}
	if !strings.Contains(err.Error(), contains) {
		s.t.Fatalf("expected a refusal containing %q, got %q", contains, err.Error())
	}
	s.t.Logf("refused as expected: %v", err)
}

func (s *splitEnv) balance(what string, want, tol int64) {
	s.t.Helper()
	got := s.w.Balance(s.chain) - s.start
	if d := got - want; d > tol || d < -tol {
		s.t.Fatalf("%s: wallet change %s, want %s", what, basics.FmtCoin(got, ""), basics.FmtCoin(want, ""))
	}
	s.t.Logf("%s: wallet change %s", what, basics.FmtCoin(got, s.eng.Cfg.Info.Ticker))
}

// lock opens a vault of the test's kind.
func (s *splitEnv) lock(sats int64) error {
	if s.hidden {
		return s.w.OpenHidden(s.chain, sats)
	}
	return s.w.Open(s.chain, sats)
}

func (s *splitEnv) open() {
	s.t.Helper()
	s.ok(s.lock(oneCoin))
	s.refused(s.w.Order(s.chain, "sell", 1000), "hasn't confirmed")
	s.mine(1)
}

func (s *splitEnv) vault() *wallet.WVault { return s.w.Chains[s.chain].Vault }

func (s *splitEnv) cashFor(sats int64) {
	s.t.Helper()
	price := s.x.Chains[s.chain].Price
	for s.x.Cash(s.w.Account) < basics.OrderCost(sats, price) {
		_, err := s.w.AddCash()
		s.ok(err)
	}
}

func TestSplitBitcoin(t *testing.T)  { runSplit(t, "btc", false) }
func TestSplitLitecoin(t *testing.T) { runSplit(t, "ltc", false) }

// runSplit runs every scenario on one chain, with Taproot vaults or with
// hidden-key vaults (vault_btc_hidden_test.go), which also check after each scenario
// that no key of the wallet or the vault is on the chain while coins remain.
func runSplit(t *testing.T, chain string, hidden bool) {
	newSplit := func(t *testing.T, chain string) *splitEnv { return newSplitKind(t, chain, hidden) }
	t.Run("SpeedUpExitRequest", func(t *testing.T) {
		s := newSplit(t, chain)
		s.open()
		g := s.vault().Gen()
		if n := len(g.ExitTx.TxOut); n != 3 {
			t.Fatalf("the exit request has %d outputs, want 3 (with an anchor for each side)", n)
		}
		_, err := s.w.SpeedUp(chain)
		s.refused(err, "waiting")
		s.ok(s.w.Exit(chain))
		msg, err := s.w.SpeedUp(chain)
		s.ok(err)
		t.Log(msg)
		wc := s.w.Chains[chain]
		if len(wc.Bumpable()) != 0 {
			t.Fatal("still listed as waiting after speeding up (the child should not be sped up again)")
		}
		s.mine(1)
		if wc.C.Confs(g.ExitTx) < 1 {
			t.Fatal("the exit request didn't confirm")
		}
		s.keysHidden()
	})

	t.Run("WatchtowerSpeedsUpWaitingExit", func(t *testing.T) {
		s := newSplit(t, chain)
		s.open()
		s.ok(s.w.Exit(chain))
		wc := s.w.Chains[chain]
		s.w.Tick() // first sight of the waiting exit request
		id := s.vault().Gen().ExitTx.TxHash()
		if _, ok := wc.FirstSeen[id]; !ok {
			t.Fatal("the watchtower didn't note the waiting exit request")
		}
		wc.FirstSeen[id] -= nodes.BumpAfter // as if it had waited that many blocks
		s.w.Tick()
		found := false
		for _, e := range s.vault().Events {
			found = found || strings.Contains(e, "watchtower sped up")
		}
		if !found {
			t.Fatalf("no speed-up: %v", s.vault().Events)
		}
		s.mine(1)
		if wc.C.Confs(s.vault().Gen().ExitTx) < 1 {
			t.Fatal("the exit request didn't confirm")
		}
	})

	t.Run("NormalTradeAndSettle", func(t *testing.T) {
		s := newSplit(t, chain)
		s.open()
		s.ok(s.w.Order(chain, "sell", 60_000_000))
		if c := s.x.Cash(s.w.Account); c != basics.OrderCost(60_000_000, s.eng.Cfg.DefaultPrice) {
			t.Fatalf("cash %d after selling 0.6", c)
		}
		s.ok(s.w.Settle(chain))
		s.mine(1)
		s.balance("after settling", -60_000_000-2*nodes.TxFee, 1500)
		s.keysHidden()
	})

	t.Run("ExchangeOfflineExitAndClaim", func(t *testing.T) {
		s := newSplit(t, chain)
		s.open()
		s.ok(s.w.Admin(chain, "offline", 0))
		s.refused(s.w.Settle(chain), "offline")
		s.ok(s.w.Exit(chain))
		s.mine(1)
		s.refused(s.w.Claim(chain), "timelock")
		s.mine(int(s.vault().Def.Delay) - 2)
		s.refused(s.w.Claim(chain), "timelock")
		s.mine(1)
		s.ok(s.w.Claim(chain))
		s.mine(1)
		s.balance("after claiming alone", -3*nodes.TxFee, 1500)
		s.keysHidden()
	})

	t.Run("ReversalAttackExchangePublishes", func(t *testing.T) {
		s := newSplit(t, chain)
		s.open()
		s.ok(s.w.Order(chain, "sell", 60_000_000))
		s.ok(s.w.Exit(chain))
		s.mine(1) // the exchange (a separate program) publishes the sale
		if v := s.vault(); v.PublishedBy != "exchange" || v.Published.Index != 1 {
			t.Fatalf("published by %q", v.PublishedBy)
		}
		s.mine(int(s.vault().Def.D2) + 1)
		if v := s.x.Vaults[s.vault().ID]; v.SweepKind != "exchange" {
			t.Fatalf("the exchange didn't collect its share: %q", v.SweepKind)
		}
		if k := s.vault().SweepKind; k != "exchange" {
			t.Fatalf("the wallet didn't notice the exchange collecting: %q", k)
		}
		s.balance("the sale stands", -60_000_000-3*nodes.TxFee, 1500)
		s.keysHidden()
	})

	t.Run("MaliciousOldStatePenaltySweep", func(t *testing.T) {
		s := newSplit(t, chain)
		s.open()
		s.ok(s.w.Order(chain, "sell", 50_000_000))
		s.ok(s.w.Order(chain, "buy", 50_000_000))
		s.ok(s.w.Admin(chain, "malicious", 0))
		s.refused(s.w.Settle(chain), "won't co-sign")
		s.ok(s.w.Exit(chain))
		s.mine(1) // the exchange publishes old state #1
		if v := s.vault(); v.Published == nil || v.Published.Index != 1 {
			t.Fatal("expected the exchange to publish old state #1")
		}
		s.mine(1) // the wallet's watchtower sweeps with secret #1
		s.mine(1)
		if v := s.vault(); v.SweepKind != "penalty" {
			t.Fatalf("sweep %q, want penalty", v.SweepKind)
		}
		s.balance("whole vault back", -4*nodes.TxFee, 1500)
		s.keysHidden()
	})

	t.Run("UserPublishesOldStatePenalized", func(t *testing.T) {
		s := newSplit(t, chain)
		s.open()
		s.ok(s.w.Order(chain, "sell", 60_000_000))
		s.ok(s.w.Exit(chain))
		s.ok(s.w.Cheat(chain))
		s.mine(1) // the exchange's watchtower sweeps with the wallet's secret #0
		s.mine(1)
		if v := s.x.Vaults[s.vault().ID]; v.SweepKind != "exchange-penalty" {
			t.Fatalf("sweep %q, want exchange-penalty", v.SweepKind)
		}
		s.mine(1) // the sweep confirms; the wallet notices its share is gone
		if k := s.vault().SweepKind; k != "exchange-penalty" {
			t.Fatalf("the wallet didn't notice the penalty: %q", k)
		}
		s.balance("lost the whole vault", -oneCoin-nodes.TxFee, 1500)
		s.keysHidden()
	})

	t.Run("BuyNewCoinsAndKeepThemWhenExchangeVanishes", func(t *testing.T) {
		s := newSplit(t, chain)
		s.open()
		s.ok(s.w.Capacity(chain, oneCoin))
		// The splice isn't confirmed, so state #0 must not be revoked yet:
		// the old vault output could still be the one that confirms.
		if v := s.vault(); v.States[0].Revoked || v.States[0].RSecret != nil {
			t.Fatal("state #0 was revoked before the splice confirmed")
		}
		s.refused(s.w.Order(chain, "buy", 1000), "hasn't confirmed")
		s.mine(1) // splice confirms; the wallet swaps the secrets for #0
		if v := s.vault(); !v.States[0].Revoked || !v.SpliceFinished {
			t.Fatal("state #0 should be revoked once the splice confirmed")
		}
		s.cashFor(80_000_000)
		s.ok(s.w.Order(chain, "buy", 80_000_000))
		if u, _, _, _, _ := s.w.Vault(chain); u != 179_800_000 {
			t.Fatalf("your share %d, want 1.798", u)
		}
		s.ok(s.w.Admin(chain, "offline", 0))
		s.ok(s.w.Exit(chain))
		s.mine(1) // the wallet publishes its latest state
		if v := s.vault(); v.PublishedBy != "user" || v.Published.Index != 2 {
			t.Fatalf("published by %q", v.PublishedBy)
		}
		s.mine(int(s.vault().Def.D2))
		if v := s.vault(); v.SweepKind != "user" {
			t.Fatalf("sweep %q, want user", v.SweepKind)
		}
		s.mine(1)
		s.balance("kept the bought coins", 79_800_000-4*nodes.TxFee, 1500)
		s.keysHidden()
	})

	t.Run("BadSignaturesRefused", func(t *testing.T) {
		s := newSplit(t, chain)
		// A bad exchange signature at opening: the deposit is never sent.
		s.x.SetTamper()
		s.refused(s.lock(oneCoin), "deposit was not sent")
		s.balance("nothing sent", 0, 0)
		s.open()
		// A bad exchange signature on an order: nothing is signed.
		s.x.SetTamper()
		s.refused(s.w.Order(chain, "sell", 10_000_000), "doesn't check out")
		if n := len(s.vault().States); n != 1 {
			t.Fatalf("%d states after a refused order", n)
		}
		// A bad wallet signature: the exchange refuses the commit.
		v := s.vault()
		us, uh := rules.NewSecret()
		var off talk.StateOffer
		s.ok(door.Call(s.w.Base, "/v1/order", talk.OrderReq{VaultID: v.ID, Side: "sell", Sats: 10_000_000, UHash: uh, Fee: 0}, &off))
		err := door.Call(s.w.Base, "/v1/order/commit", talk.CommitReq{VaultID: v.ID, Index: off.Index, UserSigE: make([]byte, 64), USecretPrev: v.Latest().USecret}, nil)
		s.refused(err, "doesn't check out")
		// A wrong secret: refused too.
		sig := v.Def.StatePath(v.Gen()).Sign(v.Latest().Etx, v.Key) // a valid signature, wrong state
		err = door.Call(s.w.Base, "/v1/order/commit", talk.CommitReq{VaultID: v.ID, Index: off.Index, UserSigE: sig, USecretPrev: make([]byte, 32)}, nil)
		s.refused(err, "doesn't check out")
		// The exchange signed the user's copy of that offer, so it makes no
		// other until the secret for it is handed over.
		_, uh2 := rules.NewSecret()
		again := func() error {
			return door.Call(s.w.Base, "/v1/order", talk.OrderReq{VaultID: v.ID, Side: "sell", Sats: 10_000_000, UHash: uh2, Fee: 0}, &off)
		}
		s.refused(again(), "neither finished nor dropped")
		s.ok(door.Call(s.w.Base, "/v1/order/drop", talk.DropReq{Chain: chain, VaultID: v.ID, USecret: make([]byte, 32)}, nil)) // not its secret: nothing changes
		s.refused(again(), "neither finished nor dropped")
		s.ok(door.Call(s.w.Base, "/v1/order/drop", talk.DropReq{Chain: chain, VaultID: v.ID, USecret: us}, nil))
		// The wallet still trades normally afterwards.
		s.ok(s.w.Order(chain, "sell", 10_000_000))
	})

	t.Run("NoTradingAfterSettleSignature", func(t *testing.T) {
		s := newSplit(t, chain)
		s.open()
		// The exchange signed a settlement of state #0. If it kept trading, the
		// wallet could broadcast that old settlement later.
		n, err := rules.NewMusigNonce(s.vault().Key)
		s.ok(err)
		s.ok(door.Call(s.w.Base, "/v1/settle", talk.SettleReq{VaultID: s.vault().ID, UserNonce: n.Pub()}, &talk.SettleResp{}))
		s.refused(s.w.Order(chain, "sell", 10_000_000), "settlement was signed")
		s.refused(s.w.Capacity(chain, oneCoin), "settlement was signed")
	})

	t.Run("ExchangeOfflineAtOpening", func(t *testing.T) {
		s := newSplit(t, chain)
		s.ok(s.w.Admin(chain, "offline", 0))
		s.refused(s.lock(oneCoin), "offline")
		s.balance("nothing sent", 0, 0)
	})
}
