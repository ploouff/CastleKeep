//go:build !js

package main

// Ethereum in the separate exchange and wallet programs: the exchange runs
// as a real HTTP server, the wallet talks to it over HTTP, and both use the
// CastleVault contract on the Hardhat node with their own keys.
// Skipped if no Ethereum node is reachable. Test networks only.

import (
	"net/http/httptest"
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

type splitEth struct {
	*splitEnv
	ee    *nodes.EthEngine
	start int64
	pq    bool // open quantum-resistant vaults (wallet/eth_quantum.go)
}

func newSplitEth(t *testing.T, chain string) *splitEth {
	ee := engine(t, chain).(*demo.EthDemo).EthEngine
	x, err := exchange.NewExchange(map[string]nodes.UTXOConfig{}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	ep := ee.Endpoint()
	xa := x.AttachEVM(chain, ep, ee.Cfg.DefaultPrice)
	srv := httptest.NewServer(x.Handler())
	t.Cleanup(srv.Close)
	w, err := wallet.NewWallet(srv.URL, map[string]nodes.UTXOConfig{}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	wa := w.AttachEVM(chain, ep)
	if err := ee.FundAddress(xa, 10*basics.Unit); err != nil {
		t.Fatal(err)
	}
	if err := ee.FundAddress(wa, 2*basics.Unit); err != nil {
		t.Fatal(err)
	}
	s := &splitEth{splitEnv: &splitEnv{t: t, chain: chain, x: x, w: w}, ee: ee}
	s.mine(1)
	s.start = w.EthBalance(chain)
	return s
}

func (s *splitEth) mine(n int) {
	s.t.Helper()
	for i := 0; i < n; i++ {
		if err := s.ee.MineEth(1, 0); err != nil {
			s.t.Fatal(err)
		}
		s.x.Tick()
		s.w.Tick()
	}
}

func (s *splitEth) skipDay() {
	s.t.Helper()
	if err := s.ee.MineEth(0, 86400); err != nil {
		s.t.Fatal(err)
	}
	s.x.Tick()
	s.w.Tick()
}

// within: the wallet changed by want, less at most ethGas of gas.
func (s *splitEth) within(what string, want int64) {
	s.t.Helper()
	got, gas := s.w.EthBalance(s.chain)-s.start, int64(ethGas)
	if s.chain == basics.SolID {
		gas = nodes.SolUnits(basics.SolVaultRent + 20*basics.SolSignFee) // the vault's account comes back later (solTidy)
	}
	if got > want || got < want-gas {
		s.t.Fatalf("%s: wallet change %s, want %s minus gas", what, basics.FmtCoin(got, s.x.EVM[s.chain].Ticker), basics.FmtCoin(want, s.x.EVM[s.chain].Ticker))
	}
	s.t.Logf("%s: wallet change %s", what, basics.FmtCoin(got, s.x.EVM[s.chain].Ticker))
}

func (s *splitEth) open() {
	s.t.Helper()
	s.ok(s.w.EthOpen(s.chain, oneCoin, s.pq))
	s.refused(s.w.Order(s.chain, "sell", 1000), "hasn't confirmed")
	s.mine(1) // the deposit confirms; the wallet agrees state #0 with the exchange
	if _, _, n, _ := s.w.EthVault(s.chain); n != 1 {
		s.t.Fatalf("state #0 wasn't agreed (%d states)", n)
	}
}

func (s *splitEth) finish() {
	s.t.Helper()
	s.skipDay()
	s.ok(s.w.Claim(s.chain))
	s.mine(1)
}

func TestSplitEthereum(t *testing.T)  { runSplitEVM(t, "eth", false) }
func TestSplitPolygon(t *testing.T)   { runSplitEVM(t, "pol", false) }
func TestSplitBase(t *testing.T)      { runSplitEVM(t, "base", false) }
func TestSplitBNBChain(t *testing.T)  { runSplitEVM(t, "bnb", false) }
func TestSplitAvalanche(t *testing.T) { runSplitEVM(t, "avax", false) }
func TestSplitSolana(t *testing.T)    { runSplitEVM(t, "sol", false) }

// The same runs with quantum-resistant vaults (CastleVaultPQ).
func TestSplitEthereumQuantum(t *testing.T)  { runSplitEVM(t, "eth", true) }
func TestSplitAvalancheQuantum(t *testing.T) { runSplitEVM(t, "avax", true) }

func runSplitEVM(t *testing.T, chain string, pq bool) {
	newSplitEth := func(t *testing.T, chain string) *splitEth {
		s := newSplitEth(t, chain)
		s.pq = pq
		return s
	}
	t.Run("NormalTradeAndSettle", func(t *testing.T) {
		s := newSplitEth(t, chain)
		s.open()
		s.ok(s.w.Order(s.chain, "sell", 60_000_000))
		s.ok(s.w.Settle(s.chain))
		s.mine(1)
		s.within("after settling", -60_000_000)
	})

	t.Run("NoTradingAfterSettleSignature", func(t *testing.T) {
		s := newSplitEth(t, chain)
		s.open()
		// The exchange gave a settle signature for state #0. If it kept
		// trading, the wallet could settle later with that old split.
		we, v := s.w.EVM[s.chain], s.w.EVM[s.chain].Vault
		us, err := s.w.EthSign(we, v, nodes.ForSettle, v.Latest().Split())
		s.ok(err)
		s.ok(door.Call(s.w.Base, "/v1/eth/settle", talk.EthSettleReq{VaultID: v.Key(), UserSig: us, Chain: s.chain}, &talk.EthSettleResp{}))
		s.refused(s.w.Order(s.chain, "sell", 10_000_000), "settlement was signed")
	})

	t.Run("ExchangeOfflineExitAndPayout", func(t *testing.T) {
		s := newSplitEth(t, chain)
		s.open()
		s.ok(s.w.Admin(s.chain, "offline", 0))
		s.refused(s.w.Settle(s.chain), "offline")
		s.ok(s.w.Exit(s.chain))
		s.mine(1)
		s.refused(s.w.Claim(s.chain), "still running")
		s.finish()
		s.within("deposit back", 0)
	})

	t.Run("ReversalAttackExchangeSubmits", func(t *testing.T) {
		s := newSplitEth(t, chain)
		s.open()
		s.ok(s.w.Order(s.chain, "sell", 60_000_000))
		s.ok(s.w.Exit(s.chain))
		s.mine(2) // the exit confirms, then the exchange's submission does
		s.finish()
		s.within("the sale stands", -60_000_000)
	})

	t.Run("MaliciousOldStateWatchtowerWins", func(t *testing.T) {
		s := newSplitEth(t, chain)
		s.open()
		s.ok(s.w.Order(s.chain, "sell", 50_000_000))
		for s.x.Cash(s.w.Account) < basics.OrderCost(50_000_000, s.x.EVM[s.chain].Price) {
			_, err := s.w.AddCash()
			s.ok(err)
		}
		s.ok(s.w.Order(s.chain, "buy", 50_000_000))
		s.ok(s.w.Admin(s.chain, "malicious", 0))
		s.refused(s.w.Settle(s.chain), "won't co-sign")
		s.ok(s.w.Exit(s.chain))
		s.mine(3) // exit; the exchange submits old #1; the wallet submits #2
		s.finish()
		s.within("whole vault back", 0)
	})

	t.Run("BuyNewETHAndKeepItWhenExchangeVanishes", func(t *testing.T) {
		s := newSplitEth(t, chain)
		s.open()
		s.ok(s.w.Capacity(s.chain, oneCoin))
		s.mine(1) // deposit confirms; the wallet agrees the new split
		if u, e, _, _ := s.w.EthVault(s.chain); u != oneCoin-rules.CapacityFee(oneCoin) || e != oneCoin+rules.CapacityFee(oneCoin) {
			t.Fatalf("split after the exchange's deposit: %d / %d", u, e)
		}
		// Ask again for more; a second request waits for the first.
		s.ok(s.w.Capacity(s.chain, oneCoin/2))
		s.refused(s.w.Capacity(s.chain, oneCoin/2), "still waiting for a block")
		s.mine(1)
		if u, _, _, _ := s.w.EthVault(s.chain); u != oneCoin-rules.CapacityFee(oneCoin)-rules.CapacityFee(oneCoin/2) {
			t.Fatalf("your share after a second top-up: %d", u)
		}
		for s.x.Cash(s.w.Account) < basics.OrderCost(80_000_000, s.x.EVM[s.chain].Price) {
			_, err := s.w.AddCash()
			s.ok(err)
		}
		s.ok(s.w.Order(s.chain, "buy", 80_000_000))
		s.ok(s.w.Admin(s.chain, "offline", 0))
		s.ok(s.w.Exit(s.chain))
		s.mine(2) // the exit confirms; the wallet submits its latest state
		s.finish()
		s.within("kept the bought ETH (less two capacity fees)", 79_800_000-rules.CapacityFee(oneCoin/2))
	})

	t.Run("BadSignaturesRefused", func(t *testing.T) {
		s := newSplitEth(t, chain)
		s.open()
		// A bad wallet signature: the exchange refuses it.
		v := s.w.EVM[s.chain].Vault
		var off talk.EthStateOffer
		s.ok(door.Call(s.w.Base, "/v1/eth/order", talk.EthOrderReq{VaultID: v.Key(), Side: "sell", Sats: 10_000_000, Chain: s.chain, Fee: 0}, &off))
		bad := make([]byte, 65)
		if s.pq {
			bad = make([]byte, rules.PQSigLen)
		}
		err := door.Call(s.w.Base, "/v1/eth/commit", talk.EthCommitReq{VaultID: v.Key(), Nonce: off.Nonce, UserSig: bad, Chain: s.chain}, nil)
		s.refused(err, "doesn't check out")
		// A bad exchange signature: the wallet stops trading.
		s.x.SetTamper()
		s.refused(s.w.Order(s.chain, "sell", 10_000_000), "doesn't check out")
		s.refused(s.w.Order(s.chain, "sell", 10_000_000), "Not trading")
		if _, _, n, _ := s.w.EthVault(s.chain); n != 1 {
			t.Fatalf("%d states; the tampered one must not count", n)
		}
	})
}
