//go:build !js

package main

// The separate watchtower: the wallet keeps it up to date while trading, then
// the wallet "closes" (it stops looking at the chain) and the watchtower alone
// has to protect it. Test networks only.

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
	"castlekeep-console/watchtower"
)

// withTower starts a watchtower for the split test's chain and points the
// wallet at it.
func (s *splitEnv) withTower() (*watchtower.Tower, *httptest.Server) {
	s.t.Helper()
	tw, err := watchtower.NewTower(map[string]nodes.UTXOConfig{s.chain: s.eng.Cfg}, map[string]string{s.chain: s.eng.RPCAddr()})
	s.ok(err)
	srv := httptest.NewServer(tw.Handler())
	s.t.Cleanup(srv.Close)
	s.w.UseTower(srv.URL)
	return tw, srv
}

// mineAway mines n blocks while the wallet is closed: only the exchange and
// the watchtower look.
func (s *splitEnv) mineAway(tw *watchtower.Tower, n int) {
	s.t.Helper()
	for i := 0; i < n; i++ {
		if err := s.eng.Mine(1); err != nil {
			s.t.Fatal(err)
		}
		s.x.Tick()
		tw.Tick()
	}
}

func towerSaid(tw *watchtower.Tower, wallet, contains string) bool {
	tw.Mu.Lock()
	defer tw.Mu.Unlock()
	if w := tw.Wallets[wallet]; w != nil {
		for _, e := range w.Events {
			if strings.Contains(e, contains) {
				return true
			}
		}
	}
	return false
}

func TestTowerBitcoin(t *testing.T)  { runTower(t, "btc", false) }
func TestTowerLitecoin(t *testing.T) { runTower(t, "ltc", false) }

// runTower: with hidden set, the vaults are hidden-key vaults (vault_btc_hidden_test.go).
func runTower(t *testing.T, chain string, hidden bool) {
	newSplit := func(t *testing.T, chain string) *splitEnv { return newSplitKind(t, chain, hidden) }
	t.Run("PenaltySweepWhileWalletClosed", func(t *testing.T) {
		s := newSplit(t, chain)
		tw, _ := s.withTower()
		file := filepath.Join(t.TempDir(), "watchtower.json")
		tw.SaveTo(file)
		s.open()
		s.ok(s.w.Order(chain, "sell", 50_000_000))
		s.ok(s.w.Order(chain, "buy", 50_000_000))
		// State #1 (after the sale) is revoked: the watchtower holds its sweep.
		if st := s.w.TowerStat; st == nil || st.Vaults != 1 || st.Ready != 1 {
			t.Fatalf("the watchtower's status: %+v", st)
		}
		if note := s.w.TowerNote(chain); !strings.Contains(note, "watching 1 vault") {
			t.Fatalf("page note: %q", note)
		}
		s.ok(s.w.Admin(chain, "malicious", 0))
		s.ok(s.w.Exit(chain))
		// The wallet closes here. The watchtower restarts from its file too.
		tw2, err := watchtower.NewTower(map[string]nodes.UTXOConfig{chain: s.eng.Cfg}, map[string]string{chain: s.eng.RPCAddr()})
		s.ok(err)
		loaded, err := tw2.Load(file)
		s.ok(err)
		if !loaded {
			t.Fatal("the watchtower's file wasn't there")
		}
		s.mineAway(tw2, 1) // the exit confirms; the exchange publishes old state #1
		if v := s.x.Vaults[s.vault().ID]; v.Published == nil || v.Published.Index != 1 {
			t.Fatal("expected the exchange to publish old state #1")
		}
		s.mineAway(tw2, 1) // old state #1 confirms; the watchtower sends the penalty sweep
		if !towerSaid(tw2, s.w.Account, "penalty sweep") {
			t.Fatalf("the watchtower didn't sweep: %v", tw2.Wallets[s.w.Account].Events)
		}
		s.mineAway(tw2, 1)
		// The wallet comes back and sees what happened.
		s.w.Tick()
		if v := s.vault(); v.SweepKind != "penalty" {
			t.Fatalf("sweep %q, want penalty", v.SweepKind)
		}
		s.mine(int(s.vault().Def.D2)) // the exchange can't take its share any more
		s.balance("whole vault back", -4*nodes.TxFee, 1500)
		s.keysHidden()
	})

	t.Run("PublishesNewestStateWhileWalletClosed", func(t *testing.T) {
		s := newSplit(t, chain)
		tw, _ := s.withTower()
		s.open()
		s.ok(s.w.Capacity(chain, oneCoin))
		s.mine(1) // the splice confirms
		s.cashFor(80_000_000)
		s.ok(s.w.Order(chain, "buy", 80_000_000)) // 1.798 now, more than the 1 deposited
		s.ok(s.w.Admin(chain, "offline", 0))
		s.ok(s.w.Exit(chain))
		s.mineAway(tw, 1) // the exit confirms; nobody publishes, so the watchtower does
		if !towerSaid(tw, s.w.Account, "published your newest state #2") {
			t.Fatalf("the watchtower didn't publish: %v", tw.Wallets[s.w.Account].Events)
		}
		s.mineAway(tw, 1)
		s.w.Tick() // back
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

	t.Run("NoTradeWhileWatchtowerDown", func(t *testing.T) {
		s := newSplit(t, chain)
		_, srv := s.withTower()
		s.open()
		srv.Close()
		s.refused(s.w.Order(chain, "sell", 10_000_000), "watchtower couldn't be reached")
		if n := len(s.vault().States); n != 1 {
			t.Fatalf("%d states after a stopped trade", n)
		}
		if x := s.x.Vaults[s.vault().ID]; x.States[0].USecret != nil {
			t.Fatal("the wallet handed over its secret for state #0 although the watchtower didn't have the new state")
		}
		s.refused(s.w.Swap(chain, "eth", 1000), "swap wasn't started") // checked before anything else is asked
		// A watchtower again: trading carries on.
		tw2, err := watchtower.NewTower(map[string]nodes.UTXOConfig{chain: s.eng.Cfg}, map[string]string{chain: s.eng.RPCAddr()})
		s.ok(err)
		srv2 := httptest.NewServer(tw2.Handler())
		t.Cleanup(srv2.Close)
		s.w.UseTower(srv2.URL)
		s.ok(s.w.Order(chain, "sell", 10_000_000))
		// The wallet remembers its watchtower and token.
		file := filepath.Join(t.TempDir(), "wallet.json")
		s.w.SaveTo(file)
		w2, err := wallet.NewWallet(s.w.Base, map[string]nodes.UTXOConfig{chain: s.eng.Cfg}, map[string]string{chain: s.eng.RPCAddr()})
		s.ok(err)
		_, err = w2.Load(file)
		s.ok(err)
		if w2.TowerURL() != srv2.URL || w2.TowerToken != s.w.TowerToken {
			t.Fatal("the saved wallet forgot its watchtower")
		}
		// Stopping: the watchtower forgets the wallet, and trading no longer waits for it.
		s.ok(s.w.StopTower())
		if len(tw2.View().Wallets) != 0 {
			t.Fatal("the watchtower still holds the wallet's data")
		}
		srv2.Close()
		s.ok(s.w.Order(chain, "sell", 10_000_000))
	})
}

// A wallet with no vault yet signs up on its first tick, and the page says so
// (it used to only ask for its status, which a new watchtower refused).
func TestTowerSignsUpNewWallet(t *testing.T) {
	s := newSplit(t, "btc")
	tw, srv := s.withTower()
	s.w.Tick()
	if s.w.TowerErr != "" || s.w.TowerStat == nil {
		t.Fatalf("not signed up: %q", s.w.TowerErr)
	}
	if len(tw.View().Wallets) != 1 {
		t.Fatal("the watchtower doesn't list the wallet")
	}
	if note := s.w.TowerNote("btc"); !strings.Contains(note, "nothing to watch") {
		t.Fatalf("page note: %q", note)
	}
	// Down: the page says it can't be reached. Refused: it says so instead.
	srv.Close()
	s.w.TowerSend(true)
	if note := s.w.TowerNote("btc"); !strings.Contains(note, "can't be reached") {
		t.Fatalf("page note while down: %q", note)
	}
	s.w.TowerErr = "The watchtower said: Wrong token for this wallet"
	if note := s.w.TowerNote("btc"); !strings.Contains(note, "refused the last update") {
		t.Fatalf("page note after a refusal: %q", note)
	}
}

func TestTowerEthereum(t *testing.T)        { runTowerEVM(t, "eth", false) }
func TestTowerBase(t *testing.T)            { runTowerEVM(t, "base", false) }
func TestTowerSolana(t *testing.T)          { runTowerEVM(t, "sol", false) }
func TestTowerEthereumQuantum(t *testing.T) { runTowerEVM(t, "eth", true) }

// A settlement is sent and the wallet closes. The node forgets the settlement,
// and the exchange starts an exit with an old state instead. The watchtower
// goes on watching until the vault is closed on the chain. (It used to stop as
// soon as the wallet had sent the settlement.)
func TestTowerSettlementDropped(t *testing.T) {
	for _, pq := range []bool{false, true} {
		s := newSplitEth(t, "eth")
		s.pq = pq
		tw, err := watchtower.NewTower(nil, nil)
		s.ok(err)
		s.ok(s.ee.FundAddress(tw.AttachEVM("eth", s.ee.Endpoint()), basics.Unit))
		srv := httptest.NewServer(tw.Handler())
		t.Cleanup(srv.Close)
		s.w.UseTower(srv.URL)
		s.open()
		s.ok(s.w.Order("eth", "sell", 50_000_000))
		s.ok(s.w.Order("eth", "buy", 50_000_000))
		s.ok(s.w.Settle("eth"))
		s.w.Tick() // (it tells the watchtower)
		v := s.w.EVM["eth"].Vault
		if s.w.Lookout()[0].Going {
			t.Fatal("the extension wouldn't say that an exit began instead")
		}
		_, err = s.ee.Call("hardhat_dropTransaction", v.CloseTx)
		s.ok(err)
		// The wallet closes here.
		xe := s.x.EVM["eth"]
		xv := xe.Vaults[v.Key()]
		c := xe.Cv(xv)
		data := c.ExitCall(xe.Addr, v.ID)
		if pq {
			data = nodes.PQExitCall(v.ID, true, xv.PQ.Book.SignPage(rules.PQExitPage, c.ExitMessage(v.ID)))
		}
		_, err = c.Send(xe.Addr, nil, data, &talk.TxInfo{}, "", "")
		s.ok(err)
		s.ok(s.ee.MineEth(1, 0))
		s.ok(s.w.Admin("eth", "malicious", 0))
		for i := 0; i < 3; i++ { // old state #1, which pays the exchange most; then the watchtower's answer
			s.x.Tick()
			tw.Tick()
			s.ok(s.ee.MineEth(1, 0))
		}
		cv, err := c.ReadVaultID(v.ID)
		s.ok(err)
		if !cv.HasBest || cv.BestNonce != 2 {
			t.Fatalf("quantum %v: the contract holds state #%d, want #2: %v", pq, cv.BestNonce, tw.Wallets[s.w.Account].Events)
		}
	}
}

func runTowerEVM(t *testing.T, chain string, pq bool) {
	s := newSplitEth(t, chain)
	s.pq = pq
	tw, err := watchtower.NewTower(nil, nil)
	s.ok(err)
	s.ok(s.ee.FundAddress(tw.AttachEVM(chain, s.ee.Endpoint()), basics.Unit))
	srv := httptest.NewServer(tw.Handler())
	t.Cleanup(srv.Close)
	s.w.UseTower(srv.URL)
	s.open()
	s.ok(s.w.Order(chain, "sell", 50_000_000))
	s.ok(s.w.Order(chain, "buy", 50_000_000))
	s.ok(s.w.Admin(chain, "malicious", 0))
	s.ok(s.w.Exit(chain))
	// The wallet closes here.
	away := func() {
		s.ok(s.ee.MineEth(1, 0))
		s.x.Tick()
		tw.Tick()
	}
	away() // the exit request is in; the exchange submits old state #1, which pays it most
	away() // that's in; the watchtower submits state #2
	if !towerSaid(tw, s.w.Account, "submitted your newest state #2") {
		t.Fatalf("the watchtower didn't submit: %v", tw.Wallets[s.w.Account].Events)
	}
	away()
	we := s.w.EVM[chain]
	cv, err := we.Cv(we.Vault).ReadVaultID(we.Vault.ID)
	s.ok(err)
	if !cv.HasBest || cv.BestNonce != 2 {
		t.Fatalf("the contract holds state #%d, want #2", cv.BestNonce)
	}
	// The wallet comes back after the window and takes its money.
	s.finish()
	s.within("kept the newest state", 0)
}
