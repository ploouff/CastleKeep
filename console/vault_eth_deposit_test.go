//go:build !js

package main

// A deposit on a public EVM test network, when the reads around it are out of
// date: the wallet keeps answers for a few seconds, and a public node can be
// a block behind. The vault must open anyway, and never get stuck.

import (
	"bytes"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// openReady is a public test network with the contracts on it and coins in
// the wallet, and the page that shows the vault.
func openReady(t *testing.T, exitSecs int64) (*publicEnv, *walletEthEngine) {
	t.Helper()
	s := newPublicEnv(t, exitSecs)
	s.faucet(s.xe.addr, oneCoin)
	s.faucet(s.we.addr, oneCoin)
	for i := 0; !s.we.checked || !s.we.qChecked; i++ {
		if i > 20 {
			t.Fatalf("no contracts: exchange %q, wallet %q", s.xe.setupNote, s.we.setupNote)
		}
		s.tick()
	}
	return s, &walletEthEngine{w: s.w, id: "eth", info: publicInfo(evmChains[0], exitSecs)}
}

func (s *publicEnv) states() int {
	_, _, n, _ := s.w.EthVault("eth")
	return n
}

func (s *publicEnv) automine(on bool) { nodeCall(s.t, s.url, "evm_setAutomine", on) }
func (s *publicEnv) mine()            { nodeCall(s.t, s.url, "evm_mine") }

// TestDepositReadTooEarly: the page looked at the vault just before the block
// came, so the wallet still has "no such vault" in hand when it sees the
// deposit's receipt. (Until 2026-12-23 it then gave the vault up for good.)
func TestDepositReadTooEarly(t *testing.T) {
	for _, pq := range []bool{false, true} {
		name := map[bool]string{false: "Ordinary", true: "Quantum"}[pq]
		t.Run(name, func(t *testing.T) {
			s, page := openReady(t, 3600)
			cacheFor = time.Hour // (newPublicEnv puts it back)
			s.automine(false)
			s.ok(s.w.EthOpen("eth", 10_000_000, pq))
			v := page.Snapshot().Vault
			if v == nil || v.Status != "funding" || v.Locked != 0 {
				t.Fatalf("before the block: %+v", v)
			}
			if n := page.Snapshot().Mempool; n != 1 {
				t.Fatalf("the page says %d transactions are waiting for a block, want 1", n)
			}
			s.mine()
			s.tick()
			if s.states() != 1 {
				t.Fatalf("the deposit is in a block, but there's no state #0 (fault %q)", s.we.vault.exchFault)
			}
			if sn := page.Snapshot(); sn.Vault.Status != "open" || sn.Vault.UserSats != 10_000_000 || sn.Mempool != 0 {
				t.Fatalf("after the block: %+v, %d waiting", sn.Vault, sn.Mempool)
			}
		})
	}
}

// behindNode passes everything on to the node, but while behind is on it
// answers contract reads as they were at block at.
func behindNode(t *testing.T, node string, behind *atomic.Bool, at string) string {
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var q struct {
			Method string `json:"method"`
		}
		json.Unmarshal(b, &q)
		if behind.Load() && q.Method == "eth_call" {
			b = bytes.Replace(b, []byte(`"latest"`), []byte(`"`+at+`"`), 1)
		}
		resp, err := http.Post(node, "application/json", bytes.NewReader(b))
		if err != nil {
			rw.WriteHeader(http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		io.Copy(rw, resp.Body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestDepositNodeBehind: the receipt says the deposit is in, but the node that
// answers the next question hasn't seen that block. First the wallet's node,
// then the exchange's.
func TestDepositNodeBehind(t *testing.T) {
	for _, who := range []string{"wallet", "exchange"} {
		t.Run(who, func(t *testing.T) {
			s, page := openReady(t, 3600)
			var at string
			json.Unmarshal(nodeCall(t, s.url, "eth_blockNumber"), &at)
			var behind atomic.Bool
			url := behindNode(t, s.url, &behind, at)
			if who == "wallet" {
				s.we.c.url, s.we.q.url = url, url
			} else {
				s.xe.c.url, s.xe.q.url = url, url
			}
			s.ok(s.w.EthOpen("eth", 10_000_000, false))
			behind.Store(true)
			for i := 0; i < 3; i++ {
				s.tick()
			}
			v := page.Snapshot().Vault
			if s.states() != 0 || v.Status != "agreeing" || v.Waiting == "" {
				t.Fatalf("with a node that's behind: %d states, %+v", s.states(), v)
			}
			t.Logf("the page says: %s", v.Waiting)
			behind.Store(false)
			s.tick()
			if s.states() != 1 || page.Snapshot().Vault.Status != "open" {
				t.Fatalf("the node caught up, but the vault isn't open (fault %q)", s.we.vault.exchFault)
			}
			s.ok(s.w.EthOrder("eth", "sell", 1_000_000))
		})
	}
}

// TestDepositStuckBefore: vaults that older versions left stuck open again.
func TestDepositStuckBefore(t *testing.T) {
	t.Run("Wallet gave up", func(t *testing.T) {
		s, _ := openReady(t, 3600)
		s.ok(s.w.EthOpen("eth", 10_000_000, false))
		s.we.vault.exchFault = "the vault on the chain isn't ours"
		s.tick()
		if s.states() != 1 || s.we.vault.exchFault != "" {
			t.Fatalf("still stuck: %d states, %q", s.states(), s.we.vault.exchFault)
		}
		s.ok(s.w.EthOrder("eth", "sell", 1_000_000))
	})
	t.Run("Exchange forgot its offer", func(t *testing.T) {
		s, _ := openReady(t, 3600)
		s.ok(s.w.EthOpen("eth", 10_000_000, false))
		id := s.we.vault.key()
		s.xe.vaults[id] = &xEthVault{id: s.we.vault.id, vaultBase: vaultBase{account: s.w.Account, chain: "eth"}, user: s.we.addr, exchLast: -1}
		s.tick()
		if s.states() != 1 || len(s.xe.vaults[id].states) != 1 {
			t.Fatalf("still stuck: %d states", s.states())
		}
		s.ok(s.w.EthOrder("eth", "sell", 1_000_000))
	})
	t.Run("Signed, then the exchange forgot", func(t *testing.T) {
		s, _ := openReady(t, 3600)
		s.ok(s.w.EthOpen("eth", 10_000_000, false))
		off := EthStateOffer{VaultID: s.we.vault.key(), Label: "Opening balance", UserSats: 10_000_000}
		sig, err := s.w.ethSign(s.we, s.we.vault, forState, off.split())
		s.ok(err)
		s.we.vault.wait = &ethWait{Off: off, Sig: sig, Note: tradeNote{Kind: "open"}}
		s.tick()
		if s.states() != 1 || s.we.vault.wait != nil {
			t.Fatalf("still stuck: %d states", s.states())
		}
	})
	t.Run("Someone else's account", func(t *testing.T) {
		s, _ := openReady(t, 3600)
		s.ok(s.w.EthOpen("eth", 10_000_000, false))
		s.xe.vaults[s.we.vault.key()] = &xEthVault{id: s.we.vault.id, vaultBase: vaultBase{account: "somebody", chain: "eth"}, user: s.we.addr, exchLast: -1}
		s.tick()
		if s.states() != 0 {
			t.Fatal("the exchange handed a vault to another account")
		}
	})
}

// TestDepositExchangeGone: the exchange never agrees state #0. The page says
// why, and the user gets everything back alone after the exit window.
func TestDepositExchangeGone(t *testing.T) {
	s, page := openReady(t, 120)
	start := s.w.EthBalance("eth")
	s.ok(s.w.EthOpen("eth", 10_000_000, false))
	s.ok(s.w.Admin("eth", "offline", 0))
	s.tick()
	v := page.Snapshot().Vault
	if v.Status != "agreeing" || !strings.Contains(v.Waiting, "offline") {
		t.Fatalf("the exchange is offline: %+v", v)
	}
	s.ok(page.Do(ActionReq{Action: "exit"}))
	s.tick()
	if v = page.Snapshot().Vault; v.Status != "exit_window" {
		t.Fatalf("after the exit request: %+v", v)
	}
	if h := s.w.hist[len(s.w.hist)-1]; h.Kind != "exit" || h.Sats != 10_000_000 {
		t.Fatalf("in the history: %+v", h)
	}
	nodeCall(t, s.url, "evm_increaseTime", 121)
	s.mine()
	if v = page.Snapshot().Vault; v.Status != "ready" {
		t.Fatalf("after the window: %+v", v)
	}
	s.ok(page.Do(ActionReq{Action: "claim"}))
	s.tick()
	if v = page.Snapshot().Vault; v.Status != "closed" {
		t.Fatalf("after the claim: %+v", v)
	}
	if lost := start - s.w.EthBalance("eth"); lost > ethGas {
		t.Fatalf("the deposit didn't come back whole: %d gone", lost)
	}
	// And the next vault opens, with its own steps in the activity list.
	s.ok(s.w.Admin("eth", "honest", 0))
	s.ok(s.w.EthOpen("eth", 5_000_000, false))
	s.tick()
	if s.states() != 1 {
		t.Fatal("no new vault after the exit")
	}
	said := 0
	for _, ev := range page.Snapshot().Events {
		if strings.HasPrefix(ev.Title, "State #0") {
			said++
		}
	}
	if said != 1 {
		t.Fatalf("the activity list shows the second vault's state #0 %d times", said)
	}
}

// TestEVMFailedWhenMined: a transaction that was accepted but failed in its
// block. The wallet notices and carries on.
func TestEVMFailedWhenMined(t *testing.T) {
	t.Run("Deposit", func(t *testing.T) {
		s, page := openReady(t, 3600)
		s.ok(s.w.EthOpen("eth", 10_000_000, false))
		s.we.c.cache.setFinal(true, s.we.vault.openTx, -1)
		s.tick()
		if s.we.vault != nil || page.Snapshot().Vault != nil {
			t.Fatal("a deposit that failed still counts as a vault")
		}
		if n := s.w.notices; len(n) != 1 || !strings.Contains(n[0].Text, "deposit") {
			t.Fatalf("the user wasn't told: %+v", n)
		}
		s.ok(s.w.EthOpen("eth", 10_000_000, false))
		s.tick()
		if s.states() != 1 {
			t.Fatal("couldn't lock again")
		}
	})
	t.Run("Settlement", func(t *testing.T) {
		s, page := openReady(t, 120)
		s.ok(s.w.EthOpen("eth", 10_000_000, false))
		s.tick()
		s.ok(s.w.EthOrder("eth", "sell", 4_000_000))
		// The exchange's exit request gets into the block before the settlement.
		s.automine(false)
		s.ok(s.w.EthSettle("eth"))
		_, err := s.xe.c.sendAs(map[string]string{"from": s.xe.addr, "to": s.xe.c.contract, "gas": "0x30d40",
			"maxPriorityFeePerGas": "0x2540be400", "maxFeePerGas": "0x4a817c800",
			"data": calldata("requestExit(uint256)", wordInt(s.we.vault.id))}, nil, &TxInfo{}, "", "")
		s.ok(err)
		if v := page.Snapshot().Vault; v.Status != "closing" {
			t.Fatalf("settlement sent: %+v", v)
		}
		s.refused(s.w.EthOpen("eth", 10_000_000, false), "still closing")
		s.mine()
		s.automine(true)
		s.tick()
		if v := page.Snapshot().Vault; v.Status != "exit_window" || v.CloseTxid != "" {
			t.Fatalf("the settlement failed, but the page says %+v", v)
		}
		nodeCall(t, s.url, "evm_increaseTime", 121)
		s.mine()
		s.ok(s.w.EthClaim("eth"))
		s.tick()
		if v := page.Snapshot().Vault; v.Status != "closed" {
			t.Fatalf("after the claim: %+v", v)
		}
	})
}

// TestWatchtowersTryAgain: during an exit both watchtowers think they have
// submitted the newest state, but the network lost it. They submit it again.
func TestWatchtowersTryAgain(t *testing.T) {
	old := sendAgainEvery
	sendAgainEvery = 0
	defer func() { sendAgainEvery = old }()
	never := "0x" + strings.Repeat("ab", 32)
	for _, who := range []string{"exchange", "wallet"} {
		t.Run(who, func(t *testing.T) {
			s, page := openReady(t, 3600)
			s.ok(s.w.EthOpen("eth", 10_000_000, false))
			s.tick()
			s.ok(s.w.EthCapacity("eth", 5_000_000))
			s.tick()
			s.ok(s.w.EthOrder("eth", "sell", 1_000_000))
			_, err := s.w.AddCash()
			s.ok(err)
			s.ok(s.w.EthOrder("eth", "buy", 4_000_000))
			tick := s.x.Tick
			if xv := s.xe.vaults[s.we.vault.key()]; who == "exchange" {
				xv.exchLast, xv.exchPend = xv.latest().Index, never
			} else {
				tick = s.w.Tick
				s.we.vault.userLast, s.we.vault.userPend = s.we.vault.latest().Index, never
			}
			s.ok(s.w.EthExit("eth"))
			for i := 0; i < 3; i++ {
				tick()
			}
			st, err := s.x.state(empty{})
			if s.ok(err); who == "exchange" && st.Vaults[0].Status != "exiting" {
				t.Fatalf("the admin page says the vault is %q", st.Vaults[0].Status)
			}
			if v := page.Snapshot().Vault; v.BestState != s.states()-1 {
				t.Fatalf("the contract holds state %d, want %d", v.BestState, s.states()-1)
			}
		})
	}
}

// TestDepositSentAgain: a public node forgot the deposit before it was mined.
// The wallet sends the same transaction again, also after a restart.
func TestDepositSentAgain(t *testing.T) {
	s, _ := openReady(t, 3600)
	old := sendAgainEvery
	sendAgainEvery = 0
	defer func() { sendAgainEvery = old }()
	s.automine(false)
	s.ok(s.w.EthOpen("eth", 10_000_000, false))
	hash := s.we.vault.openTx
	nodeCall(t, s.url, "hardhat_dropTransaction", hash)
	if r := nodeCall(t, s.url, "eth_getTransactionByHash", hash); string(r) != "null" {
		t.Fatalf("the node still knows it: %s", r)
	}
	s.we.c.sentLoad(s.w.record().EVM["eth"].Sent) // what a restart reads back
	s.tick()
	s.tick()
	s.mine()
	s.tick()
	if s.states() != 1 || s.we.vault.openTx != hash {
		t.Fatalf("the deposit wasn't sent again: %d states", s.states())
	}
}

// TestPostingFee: on Base a payment also pays for being written to Ethereum,
// so "send all" has to leave that. Nothing extra elsewhere.
func TestPostingFee(t *testing.T) {
	var data string
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var q struct {
			Params []json.RawMessage `json:"params"`
		}
		json.NewDecoder(r.Body).Decode(&q)
		var tx struct{ Data string }
		json.Unmarshal(q.Params[0], &tx)
		data = tx.Data
		json.NewEncoder(rw).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": "0x618c9ab"})
	}))
	defer srv.Close()
	if fee := (&EthEngine{url: srv.URL, public: true, chainID: big.NewInt(baseSepolia)}).postingFee(); fee.Int64() != 2*0x618c9ab {
		t.Fatalf("Base's posting fee: %v", fee)
	}
	if !strings.HasPrefix(data, "0xf1c7a58b") { // getL1FeeUpperBound(uint256)
		t.Fatalf("asked %s", data)
	}
	if fee := (&EthEngine{url: srv.URL, public: true, chainID: big.NewInt(11155111)}).postingFee(); fee.Sign() != 0 {
		t.Fatalf("a posting fee on Sepolia: %v", fee)
	}
}

// TestTipFloor: a public node may suggest a tip of nearly nothing. The wallet
// offers a little more, so a busy block doesn't leave it out.
func TestTipFloor(t *testing.T) {
	suggested := "0x2"
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var q struct {
			Method string `json:"method"`
		}
		json.NewDecoder(r.Body).Decode(&q)
		res := map[string]any{"eth_getBlockByNumber": map[string]string{"baseFeePerGas": "0x32dcd5a"},
			"eth_maxPriorityFeePerGas": suggested, "eth_gasPrice": "0x32dcd5c"}[q.Method]
		json.NewEncoder(rw).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": res})
	}))
	defer srv.Close()
	tip, most, err := (&EthEngine{url: srv.URL, public: true}).feeCaps()
	if err != nil || tip.Cmp(minTip) != 0 || most.Cmp(new(big.Int).Add(minTip, big.NewInt(2*0x32dcd5a))) != 0 {
		t.Fatalf("tip %v, at most %v (%v)", tip, most, err)
	}
	// And one that asks for a fortune doesn't get it.
	suggested = "0xde0b6b3a7640000" // a whole coin per unit of gas
	if tip, _, err := (&EthEngine{url: srv.URL, public: true}).feeCaps(); err != nil || tip.Cmp(tipMost) != 0 {
		t.Fatalf("a tip of %v (%v)", tip, err)
	}
}
