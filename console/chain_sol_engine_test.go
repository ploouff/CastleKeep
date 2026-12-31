//go:build !js

package main

// What's different about Solana in the wallet and the exchange, on the
// stand-in chain (nodes/sol_sim.go).

import (
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
)

// solPay is a wallet with an exchange, and coins on Solana.
func newSolSplit(t *testing.T) *splitEth {
	s := newSplitEth(t, basics.SolID)
	was := nodes.SendAgainEvery
	nodes.SendAgainEvery = 0
	t.Cleanup(func() { nodes.SendAgainEvery = was })
	return s
}

func (s *splitEth) sol() *wallet.WEth { return s.w.EVM[basics.SolID] }

// tidyNow lets the wallet look at its closed vaults right away.
func (s *splitEth) tidyNow() {
	s.sol().C.Sol.Tidy = time.Time{}
	s.w.Tick()
	s.mine(1)
}

// Solana's test network asks less rent than a new private chain does. The vault
// program goes by what the network says; everything else has to cope with it.
func TestSolanaLowRent(t *testing.T) {
	was := nodes.SolRentByte
	nodes.SolRentByte = 2575 // devnet on 2026-12-25
	t.Cleanup(func() { nodes.SolRentByte = was })
	for _, c := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"Split", func(t *testing.T) { runSplitEVM(t, basics.SolID, false) }},
		{"Tower", func(t *testing.T) { runTowerEVM(t, basics.SolID, false) }},
		{"Save", func(t *testing.T) { runSave(t, basics.SolID) }},
	} {
		t.Run(c.name, c.run)
	}
}

func TestSolanaRentBack(t *testing.T) {
	s := newSolSplit(t)
	s.open()
	s.ok(s.w.Order(basics.SolID, "sell", 60_000_000))
	s.ok(s.w.Settle(basics.SolID))
	s.mine(1)
	me := s.w.EthAddress(basics.SolID)
	count := func() int {
		v, err := s.sol().C.SolOwned(map[int]string{8: me})
		s.ok(err)
		return len(v)
	}
	s.tidyNow()
	if count() != 1 {
		t.Fatal("the closed vault's account should stay for an exit window")
	}
	s.skipDay()
	s.tidyNow()
	if count() != 0 {
		t.Fatal("the closed vault's account is still there")
	}
	// Everything but the coins sold and a few signature fees is back.
	got, want := s.w.EthBalance(basics.SolID)-s.start, int64(-60_000_000)
	if got > want || got < want-nodes.SolUnits(20*basics.SolSignFee) {
		t.Fatalf("the wallet changed by %d, want %d less small fees", got, want)
	}
	// The vault's number stays a closed vault for good, and a new one can open.
	if cv, err := s.sol().C.ReadVaultID(s.sol().Vault.ID); err != nil || !cv.Closed || !cv.Gone {
		t.Fatalf("%+v %v", cv, err)
	}
	s.open()
}

func TestSolanaSend(t *testing.T) {
	s := newSolSplit(t)
	_, to := solKey()
	send := func(addr string, sats int64, all bool) (wallet.SendQuote, error) {
		q, err := s.w.Send(wallet.SendReq{Chain: basics.SolID, Address: addr, Sats: sats, All: all}, true)
		s.mine(1)
		return q, err
	}
	no := func(what, addr string, sats int64, all bool, says string) {
		t.Helper()
		if _, err := send(addr, sats, all); !errors.Is(err, basics.ErrUser) || !strings.Contains(err.Error(), says) {
			t.Fatalf("%s: %v", what, err)
		}
	}
	no("an Ethereum address", "0x00000000000000000000000000000000000000aa", 1e6, false, "Ethereum address")
	no("half an address", to.String()[:20], 1e6, false, "isn't a Solana address")
	no("its own address", s.w.EthAddress(basics.SolID), 1e6, false, "your own wallet")
	no("the program", nodes.SolSimProgram.String(), 1e6, false, "")
	no("a vault", nodes.SolVaultAddr(nodes.SolSimProgram, to, to, 1).String(), 1e6, false, "belongs to a program")
	no("too little for an empty address", to.String(), 1000, false, "send 0.00089088 SOL or more")
	no("nearly everything", to.String(), 2*basics.Unit-1000, false, "Max")
	no("too much", to.String(), 3*basics.Unit, false, "at most")
	q, err := send(to.String(), basics.Unit/2, false)
	s.ok(err)
	if got := s.sol().C.Coins(to.String()); got != basics.Unit/2 || q.Txid == "" {
		t.Fatalf("%d arrived", got)
	}
	_, err = send(to.String(), 1000, false) // now it isn't empty any more
	s.ok(err)
	_, err = send(to.String(), 0, true)
	s.ok(err)
	if bal := s.sol().C.Balance(s.w.EthAddress(basics.SolID)); bal.Sign() != 0 {
		t.Fatalf("Max left %s", bal)
	}
	if h := s.w.Hist[len(s.w.Hist)-1]; h.Kind != "send" || h.Chain != basics.SolID || h.Note != to.String() {
		t.Fatalf("%+v", h)
	}
}

func TestSolanaLockMost(t *testing.T) {
	s := newSolSplit(t)
	s.refused(s.w.EthOpen(basics.SolID, 2*basics.Unit, false), "You can lock at most")
	most := 2*basics.Unit - nodes.SolUnits(basics.SolVaultRent+basics.SolKeep)
	s.ok(s.w.EthOpen(basics.SolID, most, false))
	s.mine(1)
	// With nothing else left it still gets out alone.
	s.ok(s.w.Admin(basics.SolID, "offline", 0))
	s.ok(s.w.Exit(basics.SolID))
	s.mine(1)
	s.finish()
	s.within("everything back", 0)
}

// TestSolanaTooOld: a deposit that never reached the network can't happen any
// more after a while, and the wallet says so; one that only waited gets sent
// again.
func TestSolanaTooOld(t *testing.T) {
	for _, late := range []bool{true, false} {
		s := newSolSplit(t)
		n := s.sol().C.Sol.Node
		ask, quiet := n.Via, true
		n.Via = func(method string, params []any) (json.RawMessage, error) {
			if method == "sendTransaction" && quiet {
				return nil, nodes.NodeGone(errors.New("the node didn't answer"))
			}
			return ask(method, params)
		}
		s.ok(s.w.EthOpen(basics.SolID, oneCoin, false))
		s.mine(3)
		if s.sol().Vault == nil || len(s.sol().Vault.States) != 0 {
			t.Fatal("the vault should wait for its deposit")
		}
		if free, _ := s.sol().C.Free(s.w.EthAddress(basics.SolID)); nodes.FromWei(free) >= oneCoin {
			t.Fatal("the coins of a waiting deposit count as free")
		}
		if late {
			quiet = false
			s.mine(2)
			if v := s.sol().Vault; v == nil || len(v.States) != 1 {
				t.Fatal("the deposit wasn't sent again")
			}
			s.ok(s.w.Order(basics.SolID, "sell", 1_000_000))
			continue
		}
		s.ok(s.ee.MineEth(nodes.SolBlocksOld+5, 0))
		s.w.Tick()
		if s.sol().Vault == nil {
			t.Fatal("given up too early")
		}
		quiet = false // (too old now: sending it again does nothing)
		s.ok(s.ee.MineEth(nodes.SolBlocksOld+5, 0))
		s.mine(2)
		if s.sol().Vault != nil || !strings.Contains(s.w.NoticeList[len(s.w.NoticeList)-1].Text, "didn't go through") {
			t.Fatalf("%+v %+v", s.sol().Vault, s.w.NoticeList)
		}
		if got := s.w.EthBalance(basics.SolID); got != s.start {
			t.Fatalf("the wallet holds %d, want %d", got, s.start)
		}
		s.open()
	}
}

// TestSolanaNumbers: a number is one vault for good, also when the same
// address is used again.
func TestSolanaNumbers(t *testing.T) {
	s := newSolSplit(t)
	s.open()
	xe, v := s.x.EVM[basics.SolID], s.sol().Vault
	at, opened := nodes.SolVaultOf(v.ID)
	if opened == 0 {
		t.Fatal("the vault's number has no slot")
	}
	for _, id := range []*big.Int{nodes.SolVaultID(at, 0), nodes.SolVaultID(at, opened+1), nodes.SolVaultID(at, opened-1), new(big.Int).SetBytes(at[:])} {
		r := talk.EthOpenReq{Account: s.w.Account, VaultID: id.String(), Chain: basics.SolID, Claim: s.sol().C.SignClaim(s.sol().Key, id, s.w.Account)}
		if _, err := s.x.EthOpen(r); err == nil || xe.Vaults[id.String()] != nil {
			t.Fatalf("the exchange took vault %s: %v", id, err)
		}
	}
	if _, err := s.sol().C.SignFor(s.sol().Key, "castlekeep-state", nodes.SolVaultID(at, 0), 1, 5); err == nil {
		t.Fatal("signed for a vault that isn't in a block")
	}
	// Signatures are for one vault, one kind of message and one split.
	l := v.Latest()
	by := func(addr string, id *big.Int, what string, n int, user int64, sig []byte) bool {
		return rules.EthSigns{C: xe.C, ID: id, Theirs: addr}.Signed(what, rules.Split{Index: n, User: user, Exch: 0}, sig)
	}
	if !by(xe.Addr, v.ID, "castlekeep-state", 0, l.UserSats, l.ExchSig) {
		t.Fatal("the exchange's own signature")
	}
	for what, ok := range map[string]bool{
		"another split":   by(xe.Addr, v.ID, "castlekeep-state", 0, l.UserSats-1, l.ExchSig),
		"another number":  by(xe.Addr, v.ID, "castlekeep-state", 1, l.UserSats, l.ExchSig),
		"a settlement":    by(xe.Addr, v.ID, "castlekeep-settle", 0, l.UserSats, l.ExchSig),
		"another opening": by(xe.Addr, nodes.SolVaultID(at, opened+1), "castlekeep-state", 0, l.UserSats, l.ExchSig),
		"somebody else":   by(s.w.EthAddress(basics.SolID), v.ID, "castlekeep-state", 0, l.UserSats, l.ExchSig),
		"below zero":      by(xe.Addr, v.ID, "castlekeep-state", -1, l.UserSats, l.ExchSig),
		"cut short":       by(xe.Addr, v.ID, "castlekeep-state", 0, l.UserSats, l.ExchSig[:63]),
	} {
		if ok {
			t.Errorf("a signature also counts for %s", what)
		}
	}
	if _, ok := nodes.VaultNumber("eth", v.ID.String()); ok {
		t.Error("a Solana number on Ethereum")
	}
}

// TestSolanaPage drives Solana the way the page does.
func TestSolanaPage(t *testing.T) {
	s := newSolSplit(t)
	e := wallet.NewWalletEngine(s.w, basics.SolID, nodes.EVMConfig(nodes.SolChain(), "", "", "").Info, "")
	do := func(r talk.ActionReq) {
		t.Helper()
		s.ok(e.Do(r))
		s.mine(1)
	}
	do(talk.ActionReq{Action: "lock", Sats: basics.Unit})
	do(talk.ActionReq{Action: "order", Side: "sell", Sats: basics.Unit / 4})
	do(talk.ActionReq{Action: "capacity", Sats: basics.Unit / 2})
	snap := e.Snapshot()
	v := snap.Vault
	if v == nil || v.Status != "open" || v.Locked != basics.Unit*3/2 || len(v.States) != 3 || snap.PQReady || snap.WalletSats == 0 || snap.Height == 0 {
		t.Fatalf("%+v %+v", snap, v)
	}
	if strings.Contains(v.Address, v.CloseTxid+"0000") || len(v.Address) > 200 {
		t.Fatalf("the vault's address on the page: %s", v.Address)
	}
	do(talk.ActionReq{Action: "exit"})
	if v = e.Snapshot().Vault; v.Status != "exit_window" {
		t.Fatal(v.Status)
	}
	s.skipDay()
	do(talk.ActionReq{Action: "claim"})
	if v = e.Snapshot().Vault; v.Status != "closed" {
		t.Fatal(v.Status)
	}
	if err := e.Do(talk.ActionReq{Action: "lock", Sats: basics.Unit / 4, PQ: true}); err == nil {
		t.Fatal("a quantum-resistant vault on Solana")
	}
}

func TestSolanaStarter(t *testing.T) {
	was := nodes.StarterLocal
	nodes.StarterLocal = true
	t.Cleanup(func() { nodes.StarterLocal = was })
	s := newSolSplit(t)
	set := func(sats int64) {
		_, err := s.x.StarterSet(exchange.StarterSetReq{Chain: basics.SolID, Sats: &sats})
		s.ok(err)
	}
	set(basics.Unit / 100)
	got, err := s.w.Starter(basics.SolID)
	s.ok(err)
	s.mine(1)
	if got != basics.Unit/100 || s.w.EthBalance(basics.SolID)-s.start != basics.Unit/100 {
		t.Fatalf("got %d; the wallet went up by %d", got, s.w.EthBalance(basics.SolID)-s.start)
	}
	// Less than an address has to hold can't start a new one.
	set(1000)
	_, fresh := solKey()
	if _, err := s.x.StarterGive(talk.StarterReq{Account: "friend", Chain: basics.SolID, Addr: fresh.String()}, ""); err == nil || !strings.Contains(err.Error(), "0.00089088") {
		t.Fatalf("too little: %v", err)
	}
	if _, err := s.x.StarterGive(talk.StarterReq{Account: "other", Chain: basics.SolID, Addr: s.x.EVM["sol"].C.Contract}, ""); err == nil {
		t.Fatal("paid the program")
	}
}
