//go:build !js

package main

// Scenario tests. Each test starts a real local test chain (btcd, ltcd, or
// the Ethereum node at CASTLEKEEP_ETH_RPC, default http://127.0.0.1:8545)
// and drives the engine through Do(ActionReq), the same call the console's
// /api/action endpoint makes. Accept/reject decisions come from the node.
//
//	go test -v -timeout 30m
//
// A chain whose node isn't installed or reachable is skipped with a message.
// Test networks only.

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/demo"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/wire"
)

// ------------------------------------------------------------------ shared engines

var (
	engMu    sync.Mutex
	engines_ = map[string]talk.Engine{}
	// testAcct is the one account every chain shares, as in the console.
	testAcct = talk.NewAccount()
)

func TestMain(m *testing.M) {
	code := m.Run()
	stopEngines()
	os.Exit(code)
}

// stopEngines stops the test chains' nodes, which would otherwise stay
// behind when a test program ends.
func stopEngines() {
	for _, e := range engines_ {
		e.Stop()
	}
}

func ethRPCURL() string {
	if u := os.Getenv("CASTLEKEEP_ETH_RPC"); u != "" {
		return u
	}
	return "http://127.0.0.1:8545"
}

func ethReachable(url string) bool {
	c := http.Client{Timeout: 3 * time.Second}
	r, err := c.Post(url, "application/json", bytes.NewReader([]byte(`{"jsonrpc":"2.0","id":1,"method":"eth_chainId","params":[]}`)))
	if err != nil {
		return false
	}
	r.Body.Close()
	return r.StatusCode == 200
}

// engine returns a started, ready engine for the chain, shared by all tests.
func engine(t *testing.T, chain string) talk.Engine {
	t.Helper()
	engMu.Lock()
	defer engMu.Unlock()
	e, ok := engines_[chain]
	if ok && chain == basics.SolID {
		return e
	}
	if !ok {
		switch chain {
		case "btc":
			e = demo.NewUTXOEngine(nodes.BTCConfig(goBin("btcd")))
		case "ltc":
			e = demo.NewUTXOEngine(nodes.LtcConfig(goBin("ltcd")))
		case "eth":
			url := ethRPCURL()
			switch {
			case ethReachable(url):
				e = demo.NewEthDemo(withPQ(nodes.EthNodeConfig("", url)))
			case nodes.HardhatInstalled(nodes.DefaultHardhatDir()):
				e = demo.NewEthDemo(withPQ(nodes.EVMConfig(nodes.EVMChains[0], "", nodes.DefaultHardhatDir(), "")))
			default:
				t.Skipf("no Ethereum node at %s and no Hardhat in %s; start Hardhat (npx hardhat node) to run the Ethereum tests", url, nodes.DefaultHardhatDir())
			}
		case basics.SolID:
			sim := nodes.NewSolSim()
			sol := nodes.SolLight(nodes.SolEndpoint(httptest.NewServer(sim).URL, 86400))
			sol.Sol.Sim, sol.Cfg.DefaultPrice = sim, basics.Dollars(nodes.EVMChains[0].Price) // (the same numbers as on Ethereum)
			sol.Cfg.Info.ID = basics.SolID
			engines_[chain] = &demo.EthDemo{EthEngine: sol}
			return engines_[chain]
		default:
			c, ok := nodes.EVMByID(chain)
			if !ok {
				t.Fatalf("unknown chain %s", chain)
			}
			if !nodes.HardhatInstalled(nodes.DefaultHardhatDir()) {
				t.Skipf("Hardhat isn't installed in %s, needed to start a %s test node", nodes.DefaultHardhatDir(), c.Name)
			}
			e = demo.NewEthDemo(withPQ(nodes.EVMConfig(c, "", nodes.DefaultHardhatDir(), "")))
		}
		if s := e.Snapshot(); !s.Available {
			t.Skipf("%s not available: %s", chain, s.Unavailable)
		}
		e.UseAccount(testAcct)
		e.Start()
		engines_[chain] = e
	}
	deadline := time.Now().Add(5 * time.Minute)
	for {
		s := e.Snapshot()
		if s.InitErr != "" {
			t.Fatalf("%s failed to start: %s", chain, s.InitErr)
		}
		if s.Ready {
			return e
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s didn't become ready: %s", chain, s.Progress)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// ------------------------------------------------------------------ harness

type harness struct {
	t     *testing.T
	e     talk.Engine
	chain string
}

func newHarness(t *testing.T, chain string) *harness {
	h := &harness{t: t, e: engine(t, chain), chain: chain}
	h.fresh()
	return h
}

// fresh forgets any vault left by an earlier (possibly failed) scenario,
// resets the exchange, and makes sure the wallet holds at least 1.5 coins.
func (h *harness) fresh() {
	switch e := h.e.(type) {
	case *demo.UTXOEngine:
		e.Mu.Lock()
		e.Vault, e.Mode, e.Price, e.UserWT = nil, "honest", e.Cfg.DefaultPrice, true
		e.Acct.Set(0)
		e.Events = nil
		e.Mu.Unlock()
	case *demo.EthDemo:
		e.Mu.Lock()
		e.Vault, e.Mode, e.Price, e.UserWT = nil, "honest", e.Cfg.DefaultPrice, true
		e.Acct.Set(0)
		e.Events = nil
		e.Mu.Unlock()
	}
	for i := 0; i < 3 && h.wallet() < 3*basics.Unit/2; i++ {
		h.do(talk.ActionReq{Action: "faucet"})
		h.mine(1)
	}
	if h.wallet() < 3*basics.Unit/2 {
		h.t.Fatalf("couldn't fund the test wallet (has %d)", h.wallet())
	}
}

func (h *harness) do(r talk.ActionReq) talk.Snapshot {
	h.t.Helper()
	r.Chain = h.chain
	if err := h.e.Do(r); err != nil {
		h.t.Fatalf("%s %+v: unexpected error: %v", h.chain, r, err)
	}
	return h.e.Snapshot()
}

// doUserErr expects the engine itself to refuse the action with a message.
func (h *harness) doUserErr(r talk.ActionReq, contains string) {
	h.t.Helper()
	r.Chain = h.chain
	err := h.e.Do(r)
	if err == nil {
		h.t.Fatalf("%+v: expected a refusal containing %q, got none", r, contains)
	}
	if !strings.Contains(err.Error(), contains) {
		h.t.Fatalf("%+v: expected refusal containing %q, got %q", r, contains, err.Error())
	}
}

func (h *harness) mine(n int)          { h.t.Helper(); h.do(talk.ActionReq{Action: "mine", N: n}) }
func (h *harness) skip(secs int64)     { h.t.Helper(); h.do(talk.ActionReq{Action: "mine", Secs: secs}) }
func (h *harness) snap() talk.Snapshot { return h.e.Snapshot() }
func (h *harness) wallet() int64       { s := h.snap(); return s.WalletSats + s.WalletPend }
func (h *harness) order(side string, sats int64) {
	h.t.Helper()
	h.do(talk.ActionReq{Action: "order", Side: side, Sats: sats})
}

// lastTx is the most recent transaction the engine tried to send.
func (h *harness) lastTx() *talk.TxInfo {
	h.t.Helper()
	s := h.snap()
	if len(s.Txs) == 0 {
		h.t.Fatal("no transactions yet")
	}
	return s.Txs[0]
}

func (h *harness) expectRejected(what, errContains string) {
	h.t.Helper()
	tx := h.lastTx()
	if tx.Status != "rejected" {
		h.t.Fatalf("%s: expected the chain to refuse it, but status is %q (%s)", what, tx.Status, tx.Label)
	}
	if errContains != "" && !strings.Contains(strings.ToLower(tx.Error), strings.ToLower(errContains)) {
		h.t.Fatalf("%s: refused for the wrong reason: %q (want %q)", what, tx.Error, errContains)
	}
	h.t.Logf("refused as expected: %s: %s", tx.Label, tx.Error)
}

func (h *harness) expectAccepted(what string) {
	h.t.Helper()
	tx := h.lastTx()
	if tx.Status == "rejected" {
		h.t.Fatalf("%s: refused: %s", what, tx.Error)
	}
}

func (h *harness) vault() *talk.VaultView {
	h.t.Helper()
	v := h.snap().Vault
	if v == nil {
		h.t.Fatal("no vault")
	}
	return v
}

func (h *harness) expectStatus(want string) {
	h.t.Helper()
	if got := h.vault().Status; got != want {
		h.t.Fatalf("vault status %q, want %q", got, want)
	}
}

func (h *harness) hasEvent(sub string) bool {
	for _, e := range h.snap().Events {
		if strings.Contains(e.Title, sub) {
			return true
		}
	}
	return false
}

func (h *harness) expectEvent(sub string) {
	h.t.Helper()
	if !h.hasEvent(sub) {
		h.t.Fatalf("expected an activity log entry containing %q", sub)
	}
}

// approx checks got is within tol of want (all in base units).
func (h *harness) approx(what string, got, want, tol int64) {
	h.t.Helper()
	d := got - want
	if d < 0 {
		d = -d
	}
	if d > tol {
		h.t.Fatalf("%s: got %s, want %s (±%s)", what, basics.FmtCoin(got, ""), basics.FmtCoin(want, ""), basics.FmtCoin(tol, ""))
	}
	h.t.Logf("%s: %s (expected about %s)", what, basics.FmtCoin(got, h.e.Info().Ticker), basics.FmtCoin(want, h.e.Info().Ticker))
}

const (
	oneCoin = basics.Unit
	ethGas  = 200_000 // 0.002 ETH: generous allowance for gas across a scenario
)

// ------------------------------------------------------------------ Bitcoin / Litecoin

func TestBitcoin(t *testing.T)  { runUTXOScenarios(t, "btc") }
func TestLitecoin(t *testing.T) { runUTXOScenarios(t, "ltc") }

func runUTXOScenarios(t *testing.T, chain string) {
	t.Run("NormalTradeAndSettle", func(t *testing.T) { utxoNormal(newHarness(t, chain)) })
	t.Run("ExchangeOfflineExitAndClaim", func(t *testing.T) { utxoOffline(newHarness(t, chain)) })
	t.Run("ReversalAttack", func(t *testing.T) { utxoReversal(newHarness(t, chain)) })
	t.Run("MaliciousOldStatePenaltySweep", func(t *testing.T) { utxoMaliciousOldState(newHarness(t, chain)) })
	t.Run("MaliciousOldStateWatchtowerOff", func(t *testing.T) { utxoMaliciousWatchtowerOff(newHarness(t, chain)) })
	t.Run("TheftRefused", func(t *testing.T) { utxoTheft(newHarness(t, chain)) })
	t.Run("UserPublishesOldStatePenalized", func(t *testing.T) { utxoUserCheats(newHarness(t, chain)) })
	t.Run("UserOldStateExchangeNotWatching", func(t *testing.T) { utxoUserCheatsUnwatched(newHarness(t, chain)) })
	t.Run("BuyNewCoins", func(t *testing.T) { utxoBuyNew(newHarness(t, chain)) })
	t.Run("BoughtCoinsKeptWhenExchangeOffline", func(t *testing.T) { utxoBoughtOffline(newHarness(t, chain)) })
	t.Run("BoughtCoinsLostWithWatchtowerOff", func(t *testing.T) { utxoBoughtWatchtowerOff(newHarness(t, chain)) })
	t.Run("DepositsPaidBackBeforeBuying", func(t *testing.T) { utxoDepositsBack(newHarness(t, chain)) })
	t.Run("MaliciousAfterCapacityPenalty", func(t *testing.T) { utxoMaliciousAfterCapacity(newHarness(t, chain)) })
}

func utxoLock(h *harness) {
	h.do(talk.ActionReq{Action: "lock", Sats: oneCoin})
	h.expectStatus("funding")
	h.mine(1)
	h.expectStatus("open")
}

func utxoNormal(h *harness) {
	w0 := h.wallet()
	utxoLock(h)
	h.order("sell", 60_000_000)
	h.do(talk.ActionReq{Action: "settle"})
	h.expectAccepted("cooperative settlement")
	h.mine(1)
	h.expectStatus("closed")
	if k := h.vault().CloseKind; k != "settled" {
		h.t.Fatalf("close kind %q, want settled", k)
	}
	// Lock fee + settlement fee; 0.4 comes back.
	h.approx("wallet change", h.wallet()-w0, -60_000_000-2*nodes.TxFee, 1500)
}

func utxoOffline(h *harness) {
	w0 := h.wallet()
	utxoLock(h)
	h.do(talk.ActionReq{Action: "mode", Mode: "offline"})
	h.do(talk.ActionReq{Action: "settle"})
	h.expectEvent("Settlement request got no answer")
	h.do(talk.ActionReq{Action: "exit"})
	h.expectAccepted("exit request")
	h.doUserErr(talk.ActionReq{Action: "cheat"}, "nothing to gain")
	h.mine(1)
	h.expectStatus("exit_window")
	delay := int(h.vault().ClockTotal)

	h.do(talk.ActionReq{Action: "claim"})
	h.expectRejected("claim right after the exit", "timelock")
	h.mine(delay - 2) // one block short of the window
	h.do(talk.ActionReq{Action: "claim"})
	h.expectRejected("claim one block early", "timelock")
	h.mine(1)
	h.expectStatus("ready")
	h.do(talk.ActionReq{Action: "claim"})
	h.expectAccepted("claim after the window")
	h.mine(1)
	h.expectStatus("closed")
	if k := h.vault().CloseKind; k != "claimed" {
		h.t.Fatalf("close kind %q, want claimed", k)
	}
	// Lock fee, exit fee, claim fee: everything else comes back.
	h.approx("wallet change", h.wallet()-w0, -3*nodes.TxFee, 1500)
}

func utxoReversal(h *harness) {
	w0 := h.wallet()
	utxoLock(h)
	h.order("sell", 60_000_000)
	price := h.snap().Price
	h.do(talk.ActionReq{Action: "price", Price: price * 2}) // the price doubles
	h.do(talk.ActionReq{Action: "exit"})                    // the user tries to leave with the coins
	h.mine(1)                                               // exit confirms; the exchange answers
	h.expectEvent("Exchange watchtower published state #1")
	h.doUserErr(talk.ActionReq{Action: "claim"}, "already closed")
	h.mine(1)
	h.expectStatus("closed")
	if k := h.vault().CloseKind; k != "published" {
		h.t.Fatalf("close kind %q, want published", k)
	}
	h.finishPenaltyWindow()
	// The sale stands: only 0.4 comes back (less lock, exit and payout fees).
	h.approx("wallet change", h.wallet()-w0, -60_000_000-3*nodes.TxFee, 1500)
}

func utxoTheft(h *harness) {
	w0 := h.wallet()
	utxoLock(h)
	h.do(talk.ActionReq{Action: "steal"})
	h.expectRejected("exchange spending the vault alone", "signature")
	h.do(talk.ActionReq{Action: "mode", Mode: "offline"})
	h.do(talk.ActionReq{Action: "exit"})
	h.mine(1)
	h.do(talk.ActionReq{Action: "steal"})
	h.expectRejected("exchange spending the exit output alone", "signature")
	h.mine(int(h.vault().ClockTotal))
	h.do(talk.ActionReq{Action: "claim"})
	h.expectAccepted("claim after the window")
	h.mine(1)
	h.approx("wallet change", h.wallet()-w0, -3*nodes.TxFee, 1500)
}

// ------------------------------------------------------------------ Ethereum

func TestEthereum(t *testing.T)  { runEVMScenarios(t, "eth") }
func TestPolygon(t *testing.T)   { runEVMScenarios(t, "pol") }
func TestBase(t *testing.T)      { runEVMScenarios(t, "base") }
func TestBNBChain(t *testing.T)  { runEVMScenarios(t, "bnb") }
func TestAvalanche(t *testing.T) { runEVMScenarios(t, "avax") }

func runEVMScenarios(t *testing.T, chain string) {
	t.Run("NormalTradeAndSettle", func(t *testing.T) { ethNormal(newHarness(t, chain)) })
	t.Run("ExchangeOfflineExitAndClaim", func(t *testing.T) { ethOffline(newHarness(t, chain)) })
	t.Run("ReversalAttack", func(t *testing.T) { ethReversal(newHarness(t, chain)) })
	t.Run("MaliciousOldStateWatchtowerOn", func(t *testing.T) { ethMalicious(newHarness(t, chain), true) })
	t.Run("MaliciousOldStateWatchtowerOff", func(t *testing.T) { ethMalicious(newHarness(t, chain), false) })
	t.Run("MaliciousOldStateDaySkippedAtOnce", func(t *testing.T) { ethMaliciousSkip(newHarness(t, chain)) })
	t.Run("TheftRefused", func(t *testing.T) { ethTheft(newHarness(t, chain)) })
	t.Run("BuyingCapacity", func(t *testing.T) { ethCapacity(newHarness(t, chain)) })
	t.Run("WatchtowerKeepsBoughtCoins", func(t *testing.T) { ethCapacityExit(newHarness(t, chain)) })
	t.Run("OldStateCantSettle", func(t *testing.T) { ethOldStateCantSettle(newHarness(t, chain)) })
}

func ethLock(h *harness) {
	h.do(talk.ActionReq{Action: "lock", Sats: oneCoin})
	h.expectAccepted("lock")
	h.expectStatus("funding")
	h.mine(1)
	h.expectStatus("open")
}

// ethWithin checks a wallet change is `want` less at most ethGas of gas.
func (h *harness) ethWithin(what string, got, want int64) {
	h.t.Helper()
	if got > want || got < want-ethGas {
		h.t.Fatalf("%s: got %s, want %s minus gas (at most %s)", what, basics.FmtCoin(got, h.e.Info().Ticker), basics.FmtCoin(want, h.e.Info().Ticker), basics.FmtCoin(ethGas, h.e.Info().Ticker))
	}
	h.t.Logf("%s: %s (expected %s minus gas)", what, basics.FmtCoin(got, h.e.Info().Ticker), basics.FmtCoin(want, h.e.Info().Ticker))
}

func ethNormal(h *harness) {
	w0 := h.wallet()
	ethLock(h)
	h.order("sell", 60_000_000)
	h.do(talk.ActionReq{Action: "settle"})
	h.expectAccepted("settle")
	h.mine(1)
	h.expectStatus("closed")
	h.ethWithin("wallet change", h.wallet()-w0, -60_000_000)
}

func ethOffline(h *harness) {
	w0 := h.wallet()
	ethLock(h)
	h.do(talk.ActionReq{Action: "mode", Mode: "offline"})
	h.do(talk.ActionReq{Action: "exit"})
	h.mine(1)
	h.expectStatus("exit_window")
	h.do(talk.ActionReq{Action: "claim"})
	h.expectRejected("payout during the window", "window")
	h.skip(3600)
	h.do(talk.ActionReq{Action: "claim"})
	h.expectRejected("payout after 1 hour", "window")
	h.skip(86400)
	h.expectStatus("ready")
	h.do(talk.ActionReq{Action: "claim"})
	h.expectAccepted("payout after the window")
	h.mine(1)
	h.expectStatus("closed")
	h.ethWithin("wallet change", h.wallet()-w0, 0)
}

func ethReversal(h *harness) {
	w0 := h.wallet()
	ethLock(h)
	h.order("sell", 60_000_000)
	h.do(talk.ActionReq{Action: "price", Price: h.snap().Price * 2})
	h.do(talk.ActionReq{Action: "exit"})
	h.mine(1) // exit confirms; the honest exchange submits state #1
	h.expectEvent("Exchange submitted state #1")
	h.mine(1)
	if b := h.vault().BestState; b != 1 {
		h.t.Fatalf("best submitted state %d, want 1", b)
	}
	h.skip(86400)
	h.do(talk.ActionReq{Action: "claim"})
	h.mine(1)
	h.expectStatus("closed")
	h.ethWithin("wallet change", h.wallet()-w0, -60_000_000)
}

func ethMalicious(h *harness, watchtower bool) {
	w0 := h.wallet()
	ethLock(h)
	h.order("sell", 50_000_000)
	h.order("buy", 50_000_000)
	if !watchtower {
		h.do(talk.ActionReq{Action: "watchtower", On: false})
	}
	h.do(talk.ActionReq{Action: "mode", Mode: "malicious"})
	h.do(talk.ActionReq{Action: "settle"})
	h.expectEvent("refused to settle")
	h.do(talk.ActionReq{Action: "exit"})
	h.mine(1) // exit confirms; the exchange submits old state #1
	h.expectEvent("Malicious exchange submitted an OLD state (#1, not #2)")
	h.mine(1) // old state confirms; the watchtower (if on) answers with #2
	h.mine(1)
	want, best := int64(0), 2
	if !watchtower {
		want, best = -50_000_000, 1
	} else {
		h.expectEvent("Your watchtower spotted an old state")
	}
	if b := h.vault().BestState; b != best {
		h.t.Fatalf("best submitted state %d, want %d", b, best)
	}
	h.skip(86400)
	h.do(talk.ActionReq{Action: "claim"})
	h.mine(1)
	h.expectStatus("closed")
	h.ethWithin("wallet change", h.wallet()-w0, want)
}

// ethMaliciousSkip: the day is skipped while the exchange's old state is still
// on its way. On a real network your watchtower's answer has thousands of
// blocks to get into, so it gets one here too.
func ethMaliciousSkip(h *harness) {
	for blocks := 1; blocks <= 2; blocks++ { // skipped before, and right after, the old state is in
		w0 := h.wallet()
		h.do(talk.ActionReq{Action: "mode", Mode: "honest"})
		ethLock(h)
		h.order("sell", 50_000_000)
		h.order("buy", 30_000_000)
		h.do(talk.ActionReq{Action: "mode", Mode: "malicious"})
		h.do(talk.ActionReq{Action: "exit"})
		h.mine(blocks)
		h.expectEvent("Malicious exchange submitted an OLD state (#1, not #2)")
		h.skip(86400)
		if b := h.vault().BestState; b != 2 {
			h.t.Fatalf("skipped %d blocks after the exit: best submitted state %d, want 2", blocks, b)
		}
		h.do(talk.ActionReq{Action: "claim"})
		h.mine(1)
		h.expectStatus("closed")
		h.ethWithin("wallet change", h.wallet()-w0, -20_000_000)
	}
}

func ethTheft(h *harness) {
	w0 := h.wallet()
	ethLock(h)
	h.do(talk.ActionReq{Action: "steal"})
	h.expectRejected("exchange settling alone", "user signature")
	h.do(talk.ActionReq{Action: "mode", Mode: "offline"})
	h.do(talk.ActionReq{Action: "exit"})
	h.mine(1)
	h.do(talk.ActionReq{Action: "steal"})
	h.expectRejected("exchange submitting a state alone", "user signature")
	h.skip(86400)
	h.do(talk.ActionReq{Action: "claim"})
	h.mine(1)
	h.expectStatus("closed")
	h.ethWithin("wallet change", h.wallet()-w0, 0)
}

func ethFundCapacityAndBuy(h *harness) {
	ethLock(h)
	h.do(talk.ActionReq{Action: "capacity", Sats: oneCoin})
	h.expectAccepted("exchange deposit")
	h.mine(1)
	v := h.vault()
	if v.ExchDeposit != oneCoin || v.Locked != 2*oneCoin {
		h.t.Fatalf("after funding: exchange deposit %d, locked %d", v.ExchDeposit, v.Locked)
	}
	for cost := basics.OrderCost(80_000_000, h.snap().Price); testAcct.Cash() < cost; {
		h.do(talk.ActionReq{Action: "cash"})
	}
	h.order("buy", 80_000_000)
	if u := h.vault().UserSats; u != 179_800_000 {
		h.t.Fatalf("your share after buying: %s, want 1.798", basics.FmtCoin(u, h.e.Info().Ticker))
	}
}

func ethCapacity(h *harness) {
	ethFundCapacityAndBuy(h)
	// Ask again for more: refused while the request waits for a block, then added.
	h.do(talk.ActionReq{Action: "capacity", Sats: oneCoin / 2})
	h.doUserErr(talk.ActionReq{Action: "capacity", Sats: oneCoin / 2}, "still waiting for a block")
	h.mine(1)
	if v := h.vault(); v.ExchDeposit != 3*oneCoin/2 || v.Locked != 5*oneCoin/2 || v.UserSats != 179_800_000-rules.CapacityFee(oneCoin/2) {
		h.t.Fatalf("after a second top-up: exchange deposit %d, locked %d, yours %d", v.ExchDeposit, v.Locked, v.UserSats)
	}
	w1 := h.wallet()
	h.do(talk.ActionReq{Action: "settle"})
	h.mine(1)
	h.expectStatus("closed")
	h.ethWithin("paid back on settlement", h.wallet()-w1, 179_800_000-rules.CapacityFee(oneCoin/2))
}

func ethCapacityExit(h *harness) {
	ethFundCapacityAndBuy(h)
	w1 := h.wallet()
	h.do(talk.ActionReq{Action: "mode", Mode: "offline"})
	h.do(talk.ActionReq{Action: "exit"})
	h.mine(1) // exit confirms; nobody else submits, so your watchtower does
	h.expectEvent("Your watchtower is submitting your latest state")
	h.mine(1)
	if b := h.vault().BestState; b != 2 {
		h.t.Fatalf("best submitted state %d, want 2", b)
	}
	h.skip(86400)
	h.do(talk.ActionReq{Action: "claim"})
	h.mine(1)
	h.expectStatus("closed")
	h.ethWithin("paid back after the window", h.wallet()-w1, 179_800_000)
}

// ------------------------------------------------------------------ revocation (Bitcoin / Litecoin)

// utxoEngine gives tests direct access to the UTXO engine.
func (h *harness) utxoEngine() *demo.UTXOEngine { return h.e.(*demo.UTXOEngine) }

// tryUTXO builds a transaction from the current vault and sends it to the
// node, for checking what the scripts themselves allow.
func (h *harness) tryUTXO(label string, build func(v *demo.Vault) *wire.MsgTx) {
	e := h.utxoEngine()
	e.Mu.Lock()
	defer e.Mu.Unlock()
	e.Broadcast(build(e.Vault), label, "Built by the test", nil, label+" accepted", label+" rejected")
}

func (h *harness) published() *demo.State {
	h.t.Helper()
	e := h.utxoEngine()
	e.Mu.Lock()
	defer e.Mu.Unlock()
	if e.Vault == nil || e.Vault.Published == nil {
		h.t.Fatal("no state has been published")
	}
	return e.Vault.Published
}

// finishPenaltyWindow runs after the exchange published the LATEST state. It
// checks the rules on the exchange's share R_n: the user can't sweep it
// without the real secret, the exchange can't take it before D2, and the
// exchange does take it once D2 has passed.
func (h *harness) finishPenaltyWindow() {
	h.t.Helper()
	v := h.vault()
	s := h.published()
	if v.PublishedState != s.Index || s.Revealed {
		h.t.Fatalf("published state #%d should be the latest, unrevoked state", v.PublishedState)
	}
	if v.States[s.Index].Secret != "" {
		h.t.Fatal("the user should not hold the secret for the latest state")
	}
	h.tryUTXO("Sweep with a made-up secret", func(vt *demo.Vault) *wire.MsgTx {
		return vt.PenaltySweep(s, bytes.Repeat([]byte{7}, 32))
	})
	h.expectRejected("penalty sweep without the real secret", "")
	h.tryUTXO("Exchange collects too early", func(vt *demo.Vault) *wire.MsgTx { return vt.ExchangeClaim(s) })
	h.expectRejected("exchange collecting before D2", "timelock")

	exch0 := h.snap().ExchSats
	h.mine(int(v.PenaltyDelay)) // exchangeCollect fires once D2 has passed
	h.expectEvent(fmt.Sprintf("The exchange claimed its %s share", basics.FmtCoin(s.RAmt, h.e.Info().Ticker)))
	h.mine(1)
	if k := h.vault().SweepKind; k != "exchange" {
		h.t.Fatalf("sweep kind %q, want exchange", k)
	}
	if h.hasEvent("Penalty sweep") {
		h.t.Fatal("no penalty sweep should happen for the latest state")
	}
	h.approx("exchange collected", h.snap().ExchSats-exch0, s.RAmt-nodes.TxFee, 0)
}

// maliciousSetup: sell 0.5, buy it back, the exchange turns malicious, the
// user requests an exit, and the exchange publishes the older "sold 0.5"
// state (#1) instead of the latest (#2).
func maliciousSetup(h *harness) {
	utxoLock(h)
	h.order("sell", 50_000_000)
	h.order("buy", 50_000_000)
	h.expectEvent("The exchange handed you revocation secret #1")
	v := h.vault()
	if v.States[0].Secret == "" || v.States[1].Secret == "" || v.States[2].Secret != "" {
		h.t.Fatal("the user should hold secrets #0 and #1 but not #2")
	}
	h.do(talk.ActionReq{Action: "mode", Mode: "malicious"})
	h.do(talk.ActionReq{Action: "settle"})
	h.expectEvent("refused to co-sign your settlement")
	h.do(talk.ActionReq{Action: "exit"})
	h.mine(1) // exit confirms; the exchange publishes old state #1
	h.expectEvent("Malicious exchange published an OLD state (#1, not #2)")
	h.expectEvent("You hold revocation secret #1 for that state")
}

// utxoMaliciousOldState: with revocation, publishing the old state costs the
// exchange its whole share, so the user ends up with the entire vault.
func utxoMaliciousOldState(h *harness) {
	w0, exch0 := h.wallet(), h.snap().ExchSats
	maliciousSetup(h)
	h.mine(1) // old state confirms; the watchtower sweeps with secret #1
	h.expectEvent("Your watchtower spotted revoked state #1")
	h.expectEvent("Penalty sweep: your watchtower took the exchange's")
	h.expectAccepted("penalty sweep")
	h.mine(1)
	v := h.vault()
	if v.Status != "closed" || v.SweepKind != "penalty" {
		h.t.Fatalf("status %q, sweep %q; want closed and penalty", v.Status, v.SweepKind)
	}
	// The exchange can't collect afterwards: mine past D2 and check.
	h.mine(int(v.PenaltyDelay) + 1)
	if h.hasEvent("The exchange claimed its") {
		h.t.Fatal("the exchange collected its share after a penalty sweep")
	}
	// The whole vault, less four flat fees (lock, exit, state payout, sweep).
	h.approx("wallet change", h.wallet()-w0, -4*nodes.TxFee, 1500)
	h.approx("exchange wallet change", h.snap().ExchSats-exch0, 0, 0)
}

// utxoMaliciousWatchtowerOff: nobody uses the secret, so after D2 the
// exchange collects its share and the old state stands.
func utxoMaliciousWatchtowerOff(h *harness) {
	w0 := h.wallet()
	h.do(talk.ActionReq{Action: "watchtower", On: false})
	maliciousSetup(h)
	h.mine(1)
	if h.hasEvent("Penalty sweep") {
		h.t.Fatal("penalty sweep happened with the watchtower off")
	}
	h.mine(int(h.vault().PenaltyDelay))
	h.expectEvent("The exchange claimed its")
	h.expectEvent("Nobody used your revocation secret in time")
	h.mine(1)
	if k := h.vault().SweepKind; k != "exchange" {
		h.t.Fatalf("sweep kind %q, want exchange", k)
	}
	// Turning the watchtower on now is too late: the share is gone.
	h.do(talk.ActionReq{Action: "watchtower", On: true})
	h.mine(1)
	if h.hasEvent("Penalty sweep") {
		h.t.Fatal("penalty sweep after the exchange already collected")
	}
	h.approx("wallet change", h.wallet()-w0, -50_000_000-3*nodes.TxFee, 1500)
}

// utxoUserCheats: revocation works both ways. The user publishes their copy
// of state #0 (before the sale); the exchange's watchtower holds the user's
// secret #0 and takes the user's whole share.
func utxoUserCheats(h *harness) {
	w0, exch0 := h.wallet(), h.snap().ExchSats
	utxoLock(h)
	h.doUserErr(talk.ActionReq{Action: "cheat"}, "Request an exit first")
	h.order("sell", 60_000_000)
	h.do(talk.ActionReq{Action: "exit"})
	h.do(talk.ActionReq{Action: "cheat"}) // published in the same block as the exit
	h.expectAccepted("user publishing old state #0")
	h.expectEvent("You published an OLD state (#0, not #1)")
	h.expectEvent("The exchange holds your revocation secret #0")
	h.mine(1)
	h.expectEvent("Penalty sweep: the exchange's watchtower took your")
	if h.hasEvent("Exchange watchtower published") {
		h.t.Fatal("the exchange published after the user already had")
	}
	h.mine(1)
	v := h.vault()
	if v.Status != "closed" || v.SweepKind != "exchange-penalty" || v.PublishedBy != "user" {
		h.t.Fatalf("status %q, sweep %q, published by %q", v.Status, v.SweepKind, v.PublishedBy)
	}
	// The user loses the whole vault; the exchange gets it less three fees.
	h.approx("wallet change", h.wallet()-w0, -oneCoin-nodes.TxFee, 1500)
	h.approx("exchange wallet change", h.snap().ExchSats-exch0, oneCoin-3*nodes.TxFee, 0)
}

// utxoUserCheatsUnwatched: with the exchange offline, nobody uses the
// user's secret, so after D2 the user collects and the old state stands.
// It shows the exchange has to watch the chain too.
func utxoUserCheatsUnwatched(h *harness) {
	w0 := h.wallet()
	utxoLock(h)
	h.order("sell", 60_000_000)
	h.do(talk.ActionReq{Action: "mode", Mode: "offline"})
	h.do(talk.ActionReq{Action: "exit"})
	h.do(talk.ActionReq{Action: "cheat"})
	h.expectAccepted("user publishing old state #0")
	h.mine(1)
	if h.hasEvent("Penalty sweep") {
		h.t.Fatal("an offline exchange swept the user's share")
	}
	h.mine(int(h.vault().PenaltyDelay) - 1)
	h.expectEvent("You collected your")
	h.expectEvent("The exchange didn't use your revocation secret in time")
	h.mine(1)
	if k := h.vault().SweepKind; k != "user" {
		h.t.Fatalf("sweep kind %q, want user", k)
	}
	// The whole vault comes back, less lock, exit, payout and collect fees.
	h.approx("wallet change", h.wallet()-w0, -4*nodes.TxFee, 1500)
}

// ------------------------------------------------------------------ buying new coins (BTC/LTC)

// utxoFund opens a 1-coin vault and has the exchange add 1 coin of its own
// (a splice). Your share becomes 0.998 after the 0.2% fee.
func utxoFund(h *harness) {
	h.t.Helper()
	utxoLock(h)
	h.do(talk.ActionReq{Action: "capacity", Sats: oneCoin})
	h.expectAccepted("exchange adding coins")
	h.expectStatus("funding")
	h.mine(1)
	h.expectStatus("open")
	v := h.vault()
	if v.ExchDeposit != oneCoin || v.UserDeposit != oneCoin || v.Locked != 2*oneCoin {
		h.t.Fatalf("after the splice: deposits %d/%d, locked %d", v.UserDeposit, v.ExchDeposit, v.Locked)
	}
	if v.UserSats != oneCoin-rules.CapacityFee(oneCoin) {
		h.t.Fatalf("your share after the fee: %d", v.UserSats)
	}
}

func (h *harness) buy08() {
	h.t.Helper()
	for cost := basics.OrderCost(80_000_000, h.snap().Price); testAcct.Cash() < cost; {
		h.do(talk.ActionReq{Action: "cash"})
	}
	h.order("buy", 80_000_000)
	if u := h.vault().UserSats; u != 179_800_000 {
		h.t.Fatalf("your share after buying 0.8: %d, want 1.798", u)
	}
}

func utxoBuyNew(h *harness) {
	w0, x0 := h.wallet(), h.snap().ExchSats
	utxoLock(h)
	h.doUserErr(talk.ActionReq{Action: "order", Side: "buy", Sats: 10_000_000}, "Ask the exchange to lock buying capacity")
	h.do(talk.ActionReq{Action: "capacity", Sats: oneCoin})
	h.mine(1)
	h.buy08()
	h.doUserErr(talk.ActionReq{Action: "order", Side: "buy", Sats: 30_000_000}, "the most you can buy")
	// A state from before the splice spends an exit output that can't exist.
	h.tryUTXO("Publish a state from before the splice", func(v *demo.Vault) *wire.MsgTx { return v.PublishState(v.States[0]) })
	h.expectRejected("pre-splice state", "")
	// A second top-up works too.
	h.do(talk.ActionReq{Action: "capacity", Sats: oneCoin / 2})
	h.mine(1)
	if v := h.vault(); v.ExchDeposit != 3*oneCoin/2 || v.ExchSats != 20_200_000+oneCoin/2+rules.CapacityFee(oneCoin/2) {
		h.t.Fatalf("after a second top-up: exchange deposit %d, exchange side %d", v.ExchDeposit, v.ExchSats)
	}
	h.do(talk.ActionReq{Action: "settle"})
	h.expectAccepted("settlement")
	h.mine(1)
	// You get 1.797 back for the 1 you locked (1.798 less the second 0.001
	// fee), less lock and settle fees.
	h.approx("wallet change", h.wallet()-w0, 79_700_000-2*nodes.TxFee, 1500)
	// The exchange sold 0.8 and earned 0.003 in fees (and paid two splice fees).
	h.approx("exchange wallet change", h.snap().ExchSats-x0, -79_700_000-2*nodes.TxFee, 1500)
}

// utxoBoughtOffline: the exchange disappears after you bought. The pay-back
// would only return deposits, so your watchtower publishes your latest state.
func utxoBoughtOffline(h *harness) {
	w0 := h.wallet()
	utxoFund(h)
	h.buy08()
	h.do(talk.ActionReq{Action: "mode", Mode: "offline"})
	h.do(talk.ActionReq{Action: "exit"})
	h.mine(1)
	h.expectEvent("Your watchtower is publishing your latest state")
	h.expectEvent("Your watchtower published your latest state #2")
	h.mine(int(h.vault().PenaltyDelay))
	h.expectEvent("You collected your")
	h.mine(1)
	v := h.vault()
	if v.PublishedBy != "user" || v.SweepKind != "user" {
		h.t.Fatalf("published by %q, sweep %q", v.PublishedBy, v.SweepKind)
	}
	// 1.798 for the 1 locked, less lock, exit, payout and collect fees.
	h.approx("wallet change", h.wallet()-w0, 79_800_000-4*nodes.TxFee, 1500)
}

// utxoBoughtWatchtowerOff: with nobody publishing, the pay-back returns
// deposits and the coins you bought go back to the exchange.
func utxoBoughtWatchtowerOff(h *harness) {
	w0 := h.wallet()
	utxoFund(h)
	h.buy08()
	h.do(talk.ActionReq{Action: "watchtower", On: false})
	h.do(talk.ActionReq{Action: "mode", Mode: "offline"})
	h.do(talk.ActionReq{Action: "exit"})
	h.mine(1)
	if h.hasEvent("Your watchtower published") {
		h.t.Fatal("published with the watchtower off")
	}
	h.mine(int(h.vault().ClockTotal))
	h.do(talk.ActionReq{Action: "claim"})
	h.expectAccepted("pay-back of deposits")
	h.expectEvent("went back to the exchange")
	h.mine(1)
	h.approx("wallet change", h.wallet()-w0, -3*nodes.TxFee, 1500)
}

// utxoDepositsBack: the exchange disappears before you bought anything, so
// each side simply gets its deposit back. The exchange's coins are safe.
func utxoDepositsBack(h *harness) {
	w0, x0 := h.wallet(), h.snap().ExchSats
	utxoFund(h)
	h.do(talk.ActionReq{Action: "mode", Mode: "offline"})
	h.do(talk.ActionReq{Action: "exit"})
	h.mine(1)
	if h.hasEvent("Your watchtower published") {
		h.t.Fatal("nothing to publish: your latest share is below your deposit")
	}
	h.mine(int(h.vault().ClockTotal))
	h.do(talk.ActionReq{Action: "claim"})
	h.expectAccepted("pay-back of deposits")
	h.mine(1)
	h.approx("wallet change", h.wallet()-w0, -3*nodes.TxFee, 1500)
	h.approx("exchange wallet change", h.snap().ExchSats-x0, -nodes.TxFee, 1500)
}

// utxoMaliciousAfterCapacity: the exchange publishes the old state from
// right after its deposit (where its share was largest). Your watchtower
// takes that share with the revocation secret, so you get the whole vault,
// including the exchange's deposit.
func utxoMaliciousAfterCapacity(h *harness) {
	w0 := h.wallet()
	utxoFund(h)
	h.buy08()
	h.do(talk.ActionReq{Action: "mode", Mode: "malicious"})
	h.do(talk.ActionReq{Action: "exit"})
	h.mine(1)
	h.expectEvent("Malicious exchange published an OLD state (#1, not #2)")
	h.mine(1)
	h.expectEvent("Penalty sweep: your watchtower took the exchange's")
	h.mine(1)
	// Both coins come back, less lock, exit, payout and sweep fees.
	h.approx("wallet change", h.wallet()-w0, oneCoin-4*nodes.TxFee, 1500)
}

// ethOldStateCantSettle: signatures on an old trade state can't be used to
// settle (close at once). Settling needs both sides to sign a separate settle
// message for the latest state.
func ethOldStateCantSettle(h *harness) {
	w0 := h.wallet()
	ethLock(h)
	h.order("sell", 60_000_000)
	e := h.e.(*demo.EthDemo)
	e.Mu.Lock()
	s0 := e.Vault.States[0] // you owned everything before the sale
	e.Send(e.UserAddr, nil, e.StateCall("settle", s0, s0.UserSig), &talk.TxInfo{Label: "Settle with old state #0"},
		"Settled with an old state", "Settling with an old state was refused")
	e.Mu.Unlock()
	h.expectRejected("settling with old trade signatures", "user signature")
	h.do(talk.ActionReq{Action: "settle"})
	h.expectAccepted("settling the latest state")
	h.mine(1)
	h.expectStatus("closed")
	h.ethWithin("wallet change", h.wallet()-w0, -60_000_000)
}

// withPQ also puts CastleVaultPQ on a test node, as the chains program does
// (the one-program console doesn't use it).
func withPQ(c nodes.EthConfig) nodes.EthConfig {
	c.PQ = true
	return c
}
