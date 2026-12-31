//go:build !js

package main

// Swaps in the separate programs, across Bitcoin, Litecoin and Ethereum:
// one exchange server over HTTP, one wallet, three test chains.

import (
	"net/http/httptest"
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/demo"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/wallet"
)

type splitAll struct {
	*splitEnv
	btc, ltc *demo.UTXOEngine
	ee       *nodes.EthEngine
	more     []*nodes.EthEngine // other networks a test attached
}

func newSplitAll(t *testing.T) *splitAll {
	btc := engine(t, "btc").(*demo.UTXOEngine)
	ltc := engine(t, "ltc").(*demo.UTXOEngine)
	ee := engine(t, third).(*demo.EthDemo).EthEngine
	cfgs := map[string]nodes.UTXOConfig{"btc": btc.Cfg, "ltc": ltc.Cfg}
	rpc := map[string]string{"btc": btc.RPCAddr(), "ltc": ltc.RPCAddr()}
	x, err := exchange.NewExchange(cfgs, rpc)
	if err != nil {
		t.Fatal(err)
	}
	xa := x.AttachEVM(third, ee.Endpoint(), ee.Cfg.DefaultPrice)
	srv := httptest.NewServer(x.Handler())
	t.Cleanup(srv.Close)
	w, err := wallet.NewWallet(srv.URL, cfgs, rpc)
	if err != nil {
		t.Fatal(err)
	}
	wa := w.AttachEVM(third, ee.Endpoint())
	for id, e := range map[string]*demo.UTXOEngine{"btc": btc, "ltc": ltc} {
		op, err := e.Faucet(x.WalletScript(id), 10*basics.Unit)
		if err != nil {
			t.Fatal(err)
		}
		x.AddCoins(id, op, 10*basics.Unit)
		if op, err = e.Faucet(w.WalletScript(id), 2*basics.Unit); err != nil {
			t.Fatal(err)
		}
		w.AddCoins(id, op, 2*basics.Unit)
	}
	if err := ee.FundAddress(xa, 10*basics.Unit); err != nil {
		t.Fatal(err)
	}
	if err := ee.FundAddress(wa, 2*basics.Unit); err != nil {
		t.Fatal(err)
	}
	s := &splitAll{splitEnv: &splitEnv{t: t, x: x, w: w}, btc: btc, ltc: ltc, ee: ee}
	s.mineAll()
	return s
}

func (s *splitAll) mineAll() {
	s.t.Helper()
	for _, e := range []*demo.UTXOEngine{s.btc, s.ltc} {
		if err := e.Mine(1); err != nil {
			s.t.Fatal(err)
		}
	}
	for _, ee := range append([]*nodes.EthEngine{s.ee}, s.more...) {
		if err := ee.MineEth(1, 0); err != nil {
			s.t.Fatal(err)
		}
	}
	s.x.Tick()
	s.w.Tick()
}

func (s *splitAll) share(chain string) int64 {
	if nodes.IsEVM(chain) {
		u, _, _, _ := s.w.EthVault(chain)
		return u
	}
	u, _, _, _, _ := s.w.Vault(chain)
	return u
}

func (s *splitAll) states(chain string) int {
	if nodes.IsEVM(chain) {
		_, _, n, _ := s.w.EthVault(chain)
		return n
	}
	_, _, n, _, _ := s.w.Vault(chain)
	return n
}

func (s *splitAll) expectShare(chain string, want int64) {
	s.t.Helper()
	if got := s.share(chain); got != want {
		s.t.Fatalf("%s share %s, want %s", chain, basics.FmtCoin(got, ""), basics.FmtCoin(want, ""))
	}
}

func TestSplitSwap(t *testing.T) {
	s := newSplitAll(t)
	s.ok(s.w.Open("btc", oneCoin))
	s.ok(s.w.Open("ltc", oneCoin))
	s.ok(s.w.EthOpen("eth", oneCoin, false))
	s.mineAll()
	s.ok(s.w.Capacity("eth", oneCoin))
	s.ok(s.w.Capacity("ltc", oneCoin))
	s.mineAll()
	ethShare := oneCoin - rules.CapacityFee(oneCoin)
	ltcShare := oneCoin - rules.CapacityFee(oneCoin)
	s.expectShare("eth", ethShare)
	s.expectShare("ltc", ltcShare)
	cash0 := s.x.Cash(s.w.Account)

	t.Run("BTCForETH", func(t *testing.T) {
		s.t = t
		// 0.04 BTC at $65,000 = $2,600 = 0.86666666 ETH at $3,000.
		s.ok(s.w.Swap("btc", "eth", 4_000_000))
		s.expectShare("btc", 96_000_000)
		s.expectShare("eth", ethShare+86_666_666)
		if c := s.x.Cash(s.w.Account) - cash0; c < 0 || c > 1 {
			t.Fatalf("a completed swap should leave cash unchanged (got %d cents)", c)
		}
	})

	t.Run("ETHForNewLTC", func(t *testing.T) {
		s.t = t
		// 0.01 ETH at $3,000 = $30 = 0.3 LTC at $100, from the exchange's LTC.
		s.ok(s.w.Swap("eth", "ltc", 1_000_000))
		s.expectShare("ltc", ltcShare+30_000_000)
		s.expectShare("eth", ethShare+86_666_666-1_000_000)
	})

	t.Run("LTCForBTCBuyBack", func(t *testing.T) {
		s.t = t
		// 0.65 LTC at $100 = $65 = 0.001 BTC at $65,000 (you sold 0.04 BTC above).
		before := s.share("btc")
		s.ok(s.w.Swap("ltc", "btc", 65_000_000))
		s.expectShare("btc", before+100_000)
	})

	t.Run("PriceMovesWhileSwapping", func(t *testing.T) {
		s.t = t
		moves := 2
		s.x.Mu.Lock()
		s.x.SwapHook = func() { // the price moves between the wallet's look and the swap
			if moves > 0 {
				moves--
				p, _, _ := s.x.PriceOf("ltc")
				s.x.SetPrice("ltc", p+basics.Dollars(1))
			}
		}
		s.x.Mu.Unlock()
		defer func() {
			s.x.Mu.Lock()
			s.x.SwapHook = nil
			s.x.SetPrice("ltc", basics.Dollars(100))
			s.x.Mu.Unlock()
		}()
		before := s.share("ltc")
		s.ok(s.w.Swap("ltc", "btc", 1_000_000)) // asked three times: it moved twice
		if moves != 0 || s.share("ltc") != before-1_000_000 {
			t.Fatalf("moves left %d, LTC share %d", moves, s.share("ltc"))
		}
		// A price that moves every time: refused after three tries, nothing signed.
		moves = 100
		nb, nl, cash := s.states("btc"), s.states("ltc"), s.x.Cash(s.w.Account)
		s.refused(s.w.Swap("ltc", "btc", 1_000_000), "price moved")
		if moves != 97 || s.states("btc") != nb || s.states("ltc") != nl || s.x.Cash(s.w.Account) != cash {
			t.Fatalf("moves left %d; something changed", moves)
		}
	})

	t.Run("RefusedSwapChangesNothing", func(t *testing.T) {
		s.t = t
		nb, ne, cash := s.states("btc"), s.states("eth"), s.x.Cash(s.w.Account)
		// 0.5 BTC = $32,500 = 10.8 ETH, far more than the exchange's ETH side.
		s.refused(s.w.Swap("btc", "eth", 50_000_000), "Can't buy")
		s.refused(s.w.Swap("btc", "btc", 1000), "two different")
		if s.states("btc") != nb || s.states("eth") != ne || s.x.Cash(s.w.Account) != cash {
			t.Fatal("a refused swap changed something")
		}
	})

	t.Run("BadSignatureAfterTheSale", func(t *testing.T) { // (no cash: the selling side goes first)
		s.t = t
		eth, btc, cash := s.share("eth"), s.share("btc"), s.x.Cash(s.w.Account)
		s.x.SwapHook = func() { s.x.TamperSwapBuy = true }
		s.refused(s.w.Swap("eth", "btc", 500_000), "Only half of the swap happened")
		s.x.SwapHook = nil
		s.expectShare("eth", eth-500_000)
		s.expectShare("btc", btc)
		if got := s.x.Cash(s.w.Account); got != cash+basics.OrderCost(500_000, basics.Dollars(3000)) {
			t.Fatalf("cash %s after %s", basics.FmtUSD(got), basics.FmtUSD(cash))
		}
		s.ok(s.w.Order("btc", "sell", 1000)) // it goes on trading
	})

	t.Run("BadSignatureOnBuyingSideNothingSigned", func(t *testing.T) {
		s.t = t
		s.w.AddCash() // (enough for the buying side to go first)
		nb, ne := s.states("btc"), s.states("eth")
		s.x.SetTamper()
		s.refused(s.w.Swap("eth", "btc", 500_000), "doesn't check out")
		if s.states("btc") != nb || s.states("eth") != ne {
			t.Fatal("the wallet signed something after a bad signature")
		}
	})

	t.Run("TradingContinuesAndSettles", func(t *testing.T) {
		s.t = t
		s.ok(s.w.Order("btc", "sell", 1_000_000))
		s.ok(s.w.Order("ltc", "sell", 1_000_000))
		s.ok(s.w.Settle("btc"))
		s.ok(s.w.Settle("ltc"))
		s.ok(s.w.Settle("eth"))
		s.mineAll()
		for _, c := range []string{"btc", "ltc"} {
			if _, _, _, closed, _ := s.w.Vault(c); closed != "settled" {
				t.Fatalf("%s vault: %q", c, closed)
			}
		}
		if _, _, _, closed := s.w.EthVault("eth"); closed != "settled" {
			t.Fatalf("eth vault: %q", closed)
		}
	})
}
