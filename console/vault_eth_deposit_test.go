//go:build !js

package main

// A deposit on a public EVM test network, when the reads around it are out of
// date: the wallet keeps answers for a few seconds, and a public node can be
// a block behind. The vault must open anyway, and never get stuck.

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
)

// openReady is a public test network with the contracts on it and coins in
// the wallet, and the page that shows the vault.
func openReady(t *testing.T, exitSecs int64) (*publicEnv, *wallet.WalletEngine) {
	t.Helper()
	s := newPublicEnv(t, exitSecs)
	s.faucet(s.xe.Addr, oneCoin)
	s.faucet(s.we.Addr, oneCoin)
	for i := 0; !s.we.Checked || !s.we.QChecked; i++ {
		if i > 20 {
			t.Fatalf("no contracts: exchange %q, wallet %q", s.xe.SetupNote, s.we.SetupNote)
		}
		s.tick()
	}
	return s, wallet.NewWalletEngine(s.w, "eth", nodes.PublicInfo(nodes.EVMChains[0], exitSecs), "")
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
			nodes.CacheFor = time.Hour // (newPublicEnv puts it back)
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
				t.Fatalf("the deposit is in a block, but there's no state #0 (fault %q)", s.we.Vault.ExchFault)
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
				s.we.C.URL, s.we.Q.URL = url, url
			} else {
				s.xe.C.URL, s.xe.Q.URL = url, url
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
				t.Fatalf("the node caught up, but the vault isn't open (fault %q)", s.we.Vault.ExchFault)
			}
			s.ok(s.w.Order("eth", "sell", 1_000_000))
		})
	}
}

// TestDepositStuckBefore: vaults that older versions left stuck open again.
func TestDepositStuckBefore(t *testing.T) {
	t.Run("Wallet gave up", func(t *testing.T) {
		s, _ := openReady(t, 3600)
		s.ok(s.w.EthOpen("eth", 10_000_000, false))
		s.we.Vault.ExchFault = "the vault on the chain isn't ours"
		s.tick()
		if s.states() != 1 || s.we.Vault.ExchFault != "" {
			t.Fatalf("still stuck: %d states, %q", s.states(), s.we.Vault.ExchFault)
		}
		s.ok(s.w.Order("eth", "sell", 1_000_000))
	})
	t.Run("Exchange forgot its offer", func(t *testing.T) {
		s, _ := openReady(t, 3600)
		s.ok(s.w.EthOpen("eth", 10_000_000, false))
		id := s.we.Vault.Key()
		s.xe.Vaults[id] = &exchange.XEthVault{ID: s.we.Vault.ID, VaultBase: exchange.VaultBase{Account: s.w.Account, Chain: "eth"}, User: s.we.Addr, ExchLast: -1}
		s.tick()
		if s.states() != 1 || len(s.xe.Vaults[id].States) != 1 {
			t.Fatalf("still stuck: %d states", s.states())
		}
		s.ok(s.w.Order("eth", "sell", 1_000_000))
	})
	t.Run("Signed, then the exchange forgot", func(t *testing.T) {
		s, _ := openReady(t, 3600)
		s.ok(s.w.EthOpen("eth", 10_000_000, false))
		off := talk.EthStateOffer{VaultID: s.we.Vault.Key(), Label: "Opening balance", UserSats: 10_000_000}
		sig, err := s.w.EthSign(s.we, s.we.Vault, nodes.ForState, rules.EthOffered(&off))
		s.ok(err)
		s.we.Vault.Wait = &wallet.EthWait{Off: off, Sig: sig, Note: wallet.TradeNote{Kind: "open"}}
		s.tick()
		if s.states() != 1 || s.we.Vault.Wait != nil {
			t.Fatalf("still stuck: %d states", s.states())
		}
	})
	t.Run("Someone else's account", func(t *testing.T) {
		s, _ := openReady(t, 3600)
		s.ok(s.w.EthOpen("eth", 10_000_000, false))
		s.xe.Vaults[s.we.Vault.Key()] = &exchange.XEthVault{ID: s.we.Vault.ID, VaultBase: exchange.VaultBase{Account: "somebody", Chain: "eth"}, User: s.we.Addr, ExchLast: -1}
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
	s.ok(page.Do(talk.ActionReq{Action: "exit"}))
	s.tick()
	if v = page.Snapshot().Vault; v.Status != "exit_window" {
		t.Fatalf("after the exit request: %+v", v)
	}
	if h := s.w.Hist[len(s.w.Hist)-1]; h.Kind != "exit" || h.Sats != 10_000_000 {
		t.Fatalf("in the history: %+v", h)
	}
	nodeCall(t, s.url, "evm_increaseTime", 121)
	s.mine()
	if v = page.Snapshot().Vault; v.Status != "ready" {
		t.Fatalf("after the window: %+v", v)
	}
	s.ok(page.Do(talk.ActionReq{Action: "claim"}))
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
		s.we.C.Cache.SetFinal(true, s.we.Vault.OpenTx, -1)
		s.tick()
		if s.we.Vault != nil || page.Snapshot().Vault != nil {
			t.Fatal("a deposit that failed still counts as a vault")
		}
		if n := s.w.NoticeList; len(n) != 1 || !strings.Contains(n[0].Text, "deposit") {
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
		s.ok(s.w.Order("eth", "sell", 4_000_000))
		// The exchange's exit request gets into the block before the settlement.
		s.automine(false)
		s.ok(s.w.Settle("eth"))
		_, err := s.xe.C.SendAs(map[string]string{"from": s.xe.Addr, "to": s.xe.C.Contract, "gas": "0x30d40",
			"maxPriorityFeePerGas": "0x2540be400", "maxFeePerGas": "0x4a817c800",
			"data": nodes.Calldata("requestExit(uint256)", nodes.WordInt(s.we.Vault.ID))}, nil, &talk.TxInfo{}, "", "")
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
		s.ok(s.w.Claim("eth"))
		s.tick()
		if v := page.Snapshot().Vault; v.Status != "closed" {
			t.Fatalf("after the claim: %+v", v)
		}
	})
}

// TestWatchtowersTryAgain: during an exit both watchtowers think they have
// submitted the newest state, but the network lost it. They submit it again.
func TestWatchtowersTryAgain(t *testing.T) {
	old := nodes.SendAgainEvery
	nodes.SendAgainEvery = 0
	defer func() { nodes.SendAgainEvery = old }()
	never := "0x" + strings.Repeat("ab", 32)
	for _, who := range []string{"exchange", "wallet"} {
		t.Run(who, func(t *testing.T) {
			s, page := openReady(t, 3600)
			s.ok(s.w.EthOpen("eth", 10_000_000, false))
			s.tick()
			s.ok(s.w.Capacity("eth", 5_000_000))
			s.tick()
			s.ok(s.w.Order("eth", "sell", 1_000_000))
			_, err := s.w.AddCash()
			s.ok(err)
			s.ok(s.w.Order("eth", "buy", 4_000_000))
			tick := s.x.Tick
			if xv := s.xe.Vaults[s.we.Vault.Key()]; who == "exchange" {
				xv.ExchLast, xv.ExchPend = xv.Latest().Index, never
			} else {
				tick = s.w.Tick
				s.we.Vault.UserLast, s.we.Vault.UserPend = s.we.Vault.Latest().Index, never
			}
			s.ok(s.w.Exit("eth"))
			for i := 0; i < 3; i++ {
				tick()
			}
			st, err := s.x.State(talk.Empty{})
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
	old := nodes.SendAgainEvery
	nodes.SendAgainEvery = 0
	defer func() { nodes.SendAgainEvery = old }()
	s.automine(false)
	s.ok(s.w.EthOpen("eth", 10_000_000, false))
	hash := s.we.Vault.OpenTx
	nodeCall(t, s.url, "hardhat_dropTransaction", hash)
	if r := nodeCall(t, s.url, "eth_getTransactionByHash", hash); string(r) != "null" {
		t.Fatalf("the node still knows it: %s", r)
	}
	s.we.C.SentLoad(s.w.Record().EVM["eth"].Sent) // what a restart reads back
	s.tick()
	s.tick()
	s.mine()
	s.tick()
	if s.states() != 1 || s.we.Vault.OpenTx != hash {
		t.Fatalf("the deposit wasn't sent again: %d states", s.states())
	}
}
