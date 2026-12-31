//go:build !js

package main

// What's different about Solana in the wallet and the exchange, on the
// stand-in chain (chain_sol_sim.go).

import (
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"
)

// solPay is a wallet with an exchange, and coins on Solana.
func newSolSplit(t *testing.T) *splitEth {
	s := newSplitEth(t, solID)
	was := sendAgainEvery
	sendAgainEvery = 0
	t.Cleanup(func() { sendAgainEvery = was })
	return s
}

func (s *splitEth) sol() *wEth { return s.w.evm[solID] }

// tidyNow lets the wallet look at its closed vaults right away.
func (s *splitEth) tidyNow() {
	s.sol().c.sol.tidy = time.Time{}
	s.w.Tick()
	s.mine(1)
}

// Solana's test network asks less rent than a new private chain does. The vault
// program goes by what the network says; everything else has to cope with it.
func TestSolanaLowRent(t *testing.T) {
	was := solRentByte
	solRentByte = 2575 // devnet on 2026-12-25
	t.Cleanup(func() { solRentByte = was })
	for _, c := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"Split", func(t *testing.T) { runSplitEVM(t, solID, false) }},
		{"Tower", func(t *testing.T) { runTowerEVM(t, solID, false) }},
		{"Save", func(t *testing.T) { runSave(t, solID) }},
	} {
		t.Run(c.name, c.run)
	}
}

func TestSolanaRentBack(t *testing.T) {
	s := newSolSplit(t)
	s.open()
	s.ok(s.w.Order(solID, "sell", 60_000_000))
	s.ok(s.w.Settle(solID))
	s.mine(1)
	me := s.w.EthAddress(solID)
	count := func() int {
		v, err := s.sol().c.solOwned(map[int]string{8: me})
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
	got, want := s.w.EthBalance(solID)-s.start, int64(-60_000_000)
	if got > want || got < want-solUnits(20*solSignFee) {
		t.Fatalf("the wallet changed by %d, want %d less small fees", got, want)
	}
	// The vault's number stays a closed vault for good, and a new one can open.
	if cv, err := s.sol().c.readVaultID(s.sol().vault.id); err != nil || !cv.closed || !cv.gone {
		t.Fatalf("%+v %v", cv, err)
	}
	s.open()
}

func TestSolanaSend(t *testing.T) {
	s := newSolSplit(t)
	_, to := solKey()
	send := func(addr string, sats int64, all bool) (SendQuote, error) {
		q, err := s.w.Send(SendReq{Chain: solID, Address: addr, Sats: sats, All: all}, true)
		s.mine(1)
		return q, err
	}
	no := func(what, addr string, sats int64, all bool, says string) {
		t.Helper()
		if _, err := send(addr, sats, all); !errors.Is(err, errUser) || !strings.Contains(err.Error(), says) {
			t.Fatalf("%s: %v", what, err)
		}
	}
	no("an Ethereum address", "0x00000000000000000000000000000000000000aa", 1e6, false, "Ethereum address")
	no("half an address", to.String()[:20], 1e6, false, "isn't a Solana address")
	no("its own address", s.w.EthAddress(solID), 1e6, false, "your own wallet")
	no("the program", solSimProgram.String(), 1e6, false, "")
	no("a vault", solVaultAddr(solSimProgram, to, to, 1).String(), 1e6, false, "belongs to a program")
	no("too little for an empty address", to.String(), 1000, false, "send 0.00089088 SOL or more")
	no("nearly everything", to.String(), 2*unit-1000, false, "Max")
	no("too much", to.String(), 3*unit, false, "at most")
	q, err := send(to.String(), unit/2, false)
	s.ok(err)
	if got := s.sol().c.coins(to.String()); got != unit/2 || q.Txid == "" {
		t.Fatalf("%d arrived", got)
	}
	_, err = send(to.String(), 1000, false) // now it isn't empty any more
	s.ok(err)
	_, err = send(to.String(), 0, true)
	s.ok(err)
	if bal := s.sol().c.balance(s.w.EthAddress(solID)); bal.Sign() != 0 {
		t.Fatalf("Max left %s", bal)
	}
	if h := s.w.hist[len(s.w.hist)-1]; h.Kind != "send" || h.Chain != solID || h.Note != to.String() {
		t.Fatalf("%+v", h)
	}
}

func TestSolanaLockMost(t *testing.T) {
	s := newSolSplit(t)
	s.refused(s.w.EthOpen(solID, 2*unit, false), "You can lock at most")
	most := 2*unit - solUnits(solVaultRent+solKeep)
	s.ok(s.w.EthOpen(solID, most, false))
	s.mine(1)
	// With nothing else left it still gets out alone.
	s.ok(s.w.Admin(solID, "offline", 0))
	s.ok(s.w.Exit(solID))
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
		n := s.sol().c.sol.node
		ask, quiet := n.via, true
		n.via = func(method string, params []any) (json.RawMessage, error) {
			if method == "sendTransaction" && quiet {
				return nil, nodeGone(errors.New("the node didn't answer"))
			}
			return ask(method, params)
		}
		s.ok(s.w.EthOpen(solID, oneCoin, false))
		s.mine(3)
		if s.sol().vault == nil || len(s.sol().vault.states) != 0 {
			t.Fatal("the vault should wait for its deposit")
		}
		if free, _ := s.sol().c.free(s.w.EthAddress(solID)); fromWei(free) >= oneCoin {
			t.Fatal("the coins of a waiting deposit count as free")
		}
		if late {
			quiet = false
			s.mine(2)
			if v := s.sol().vault; v == nil || len(v.states) != 1 {
				t.Fatal("the deposit wasn't sent again")
			}
			s.ok(s.w.Order(solID, "sell", 1_000_000))
			continue
		}
		s.ok(s.ee.MineEth(solBlocksOld+5, 0))
		s.w.Tick()
		if s.sol().vault == nil {
			t.Fatal("given up too early")
		}
		quiet = false // (too old now: sending it again does nothing)
		s.ok(s.ee.MineEth(solBlocksOld+5, 0))
		s.mine(2)
		if s.sol().vault != nil || !strings.Contains(s.w.notices[len(s.w.notices)-1].Text, "didn't go through") {
			t.Fatalf("%+v %+v", s.sol().vault, s.w.notices)
		}
		if got := s.w.EthBalance(solID); got != s.start {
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
	xe, v := s.x.evm[solID], s.sol().vault
	at, opened := solVaultOf(v.id)
	if opened == 0 {
		t.Fatal("the vault's number has no slot")
	}
	for _, id := range []*big.Int{solVaultID(at, 0), solVaultID(at, opened+1), solVaultID(at, opened-1), new(big.Int).SetBytes(at[:])} {
		r := EthOpenReq{Account: s.w.Account, VaultID: id.String(), Chain: solID, Claim: s.sol().c.signClaim(s.sol().key, id, s.w.Account)}
		if _, err := s.x.ethOpen(r); err == nil || xe.vaults[id.String()] != nil {
			t.Fatalf("the exchange took vault %s: %v", id, err)
		}
	}
	if _, err := s.sol().c.signFor(s.sol().key, "castlekeep-state", solVaultID(at, 0), 1, 5); err == nil {
		t.Fatal("signed for a vault that isn't in a block")
	}
	// Signatures are for one vault, one kind of message and one split.
	l := v.latest()
	by := func(addr string, id *big.Int, what string, n int, user int64, sig []byte) bool {
		return ethSigns{c: xe.c, id: id, theirs: addr}.signed(what, split{n, user, 0}, sig)
	}
	if !by(xe.addr, v.id, "castlekeep-state", 0, l.UserSats, l.exchSig) {
		t.Fatal("the exchange's own signature")
	}
	for what, ok := range map[string]bool{
		"another split":   by(xe.addr, v.id, "castlekeep-state", 0, l.UserSats-1, l.exchSig),
		"another number":  by(xe.addr, v.id, "castlekeep-state", 1, l.UserSats, l.exchSig),
		"a settlement":    by(xe.addr, v.id, "castlekeep-settle", 0, l.UserSats, l.exchSig),
		"another opening": by(xe.addr, solVaultID(at, opened+1), "castlekeep-state", 0, l.UserSats, l.exchSig),
		"somebody else":   by(s.w.EthAddress(solID), v.id, "castlekeep-state", 0, l.UserSats, l.exchSig),
		"below zero":      by(xe.addr, v.id, "castlekeep-state", -1, l.UserSats, l.exchSig),
		"cut short":       by(xe.addr, v.id, "castlekeep-state", 0, l.UserSats, l.exchSig[:63]),
	} {
		if ok {
			t.Errorf("a signature also counts for %s", what)
		}
	}
	if _, ok := vaultNumber("eth", v.id.String()); ok {
		t.Error("a Solana number on Ethereum")
	}
}

// TestSolanaPage drives Solana the way the page does.
func TestSolanaPage(t *testing.T) {
	s := newSolSplit(t)
	e := newWalletEngine(s.w, solID, evmConfig(solChain(), "", "", "").Info, "")
	do := func(r ActionReq) {
		t.Helper()
		s.ok(e.Do(r))
		s.mine(1)
	}
	do(ActionReq{Action: "lock", Sats: unit})
	do(ActionReq{Action: "order", Side: "sell", Sats: unit / 4})
	do(ActionReq{Action: "capacity", Sats: unit / 2})
	snap := e.Snapshot()
	v := snap.Vault
	if v == nil || v.Status != "open" || v.Locked != unit*3/2 || len(v.States) != 3 || snap.PQReady || snap.WalletSats == 0 || snap.Height == 0 {
		t.Fatalf("%+v %+v", snap, v)
	}
	if strings.Contains(v.Address, v.CloseTxid+"0000") || len(v.Address) > 200 {
		t.Fatalf("the vault's address on the page: %s", v.Address)
	}
	do(ActionReq{Action: "exit"})
	if v = e.Snapshot().Vault; v.Status != "exit_window" {
		t.Fatal(v.Status)
	}
	s.skipDay()
	do(ActionReq{Action: "claim"})
	if v = e.Snapshot().Vault; v.Status != "closed" {
		t.Fatal(v.Status)
	}
	if err := e.Do(ActionReq{Action: "lock", Sats: unit / 4, PQ: true}); err == nil {
		t.Fatal("a quantum-resistant vault on Solana")
	}
}

func TestSolanaStarter(t *testing.T) {
	was := starterLocal
	starterLocal = true
	t.Cleanup(func() { starterLocal = was })
	s := newSolSplit(t)
	set := func(sats int64) {
		_, err := s.x.starterSet(StarterSetReq{Chain: solID, Sats: &sats})
		s.ok(err)
	}
	set(unit / 100)
	got, err := s.w.Starter(solID)
	s.ok(err)
	s.mine(1)
	if got != unit/100 || s.w.EthBalance(solID)-s.start != unit/100 {
		t.Fatalf("got %d; the wallet went up by %d", got, s.w.EthBalance(solID)-s.start)
	}
	// Less than an address has to hold can't start a new one.
	set(1000)
	_, fresh := solKey()
	if _, err := s.x.starterGive(StarterReq{Account: "friend", Chain: solID, Addr: fresh.String()}, ""); err == nil || !strings.Contains(err.Error(), "0.00089088") {
		t.Fatalf("too little: %v", err)
	}
	if _, err := s.x.starterGive(StarterReq{Account: "other", Chain: solID, Addr: s.x.evm["sol"].c.contract}, ""); err == nil {
		t.Fatal("paid the program")
	}
}
