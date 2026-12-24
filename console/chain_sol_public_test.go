package main

// Solana's public set-up (chain_sol_public.go), tried on a private Solana
// chain that acts like a public one: nothing is put there for us, and only
// what can't be undone any more counts. Skipped without Solana's tools.

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSolanaPublic(t *testing.T) {
	node := startSolana(t, solAddr{7, 7, 7}, "--ticks-per-slot", "16") // (blocks four times as fast)
	was := []time.Duration{cacheFor, setupEvery, lookEvery, sendAgainEvery}
	cacheFor, setupEvery, lookEvery, sendAgainEvery = 300*time.Millisecond, 100*time.Millisecond, 0, time.Second
	t.Cleanup(func() { cacheFor, setupEvery, lookEvery, sendAgainEvery = was[0], was[1], was[2], was[3] })

	// Only devnet will do: this chain is none of the known ones, until the test says so.
	c := solChain()
	var first string
	if err := node.ask("getGenesisHash", &first); err != nil {
		t.Fatal(err)
	}
	if err := checkTestChain(node.url, c); err == nil || errors.Is(err, errMainnet) {
		t.Fatalf("an unknown network: %v", err)
	}
	t.Cleanup(func() { delete(solGenesis, first) })
	solGenesis[first] = "mainnet"
	if err := checkTestChain(node.url, c); !errors.Is(err, errMainnet) {
		t.Fatalf("the main network: %v", err)
	}
	solGenesis[first] = "testnet"
	if err := checkTestChain(node.url, c); err == nil {
		t.Fatal("another test network")
	}
	solGenesis[first] = "devnet"

	dir := t.TempDir()
	file := filepath.Join(dir, "evm-public-sol.json")
	p := startPublicEVM(c, node.url, 60, file)
	until := func(what string, most time.Duration, ok func() bool) {
		t.Helper()
		for at := time.Now(); !ok(); time.Sleep(150 * time.Millisecond) {
			if time.Since(at) > most {
				t.Fatalf("still waiting: %s", what)
			}
		}
	}
	until("the chains program", 10*time.Second, func() bool { return p.status().Ready })
	cm := http.NewServeMux()
	cm.Handle("/chains", handle(func(empty) ([]ChainStatus, error) { return []ChainStatus{p.status()}, nil }))
	cm.Handle("/contract", handle(func(r ContractReq) (empty, error) { return empty{}, p.register(r.contracts()) }))
	chains := httptest.NewServer(cm)
	t.Cleanup(chains.Close)

	exchange := func(file string) (*Exchange, *xEth) {
		x, err := NewExchange(map[string]UTXOConfig{}, map[string]string{})
		if err != nil {
			t.Fatal(err)
		}
		x.AttachEVM(solID, *p.status().Eth, dollars(c.Price))
		xe := x.evm[solID]
		xe.announce, xe.lookup = announceContract(chains.URL, solID), lookupContract(chains.URL, solID)
		if _, err := x.Load(file); err != nil {
			t.Fatal(err)
		}
		x.SaveTo(file)
		return x, x.evm[solID]
	}
	x, xe := exchange(filepath.Join(dir, "exchange.json"))
	h := x.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { h.ServeHTTP(rw, r) }))
	t.Cleanup(srv.Close)
	w, err := NewWallet(srv.URL, map[string]UTXOConfig{}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	w.AttachEVM(solID, *p.status().Eth)
	we := w.evm[solID]
	we.lookup = lookupContract(chains.URL, solID)
	tick := func() { x.Tick(); w.Tick() }
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	tick()
	if !strings.Contains(xe.setupNote, "Waiting for test coins") || !strings.Contains(we.setupNote, "hasn't put the program") {
		t.Fatalf("notes before coins: %q, %q", xe.setupNote, we.setupNote)
	}
	if err := w.EthOpen(solID, unit/10, false); err == nil {
		t.Fatal("locked coins without a program")
	}
	give := func(addr string, sol uint64) {
		ok(node.ask("requestAirdrop", nil, addr, sol*1_000_000_000))
	}
	give(xe.addr, 5)
	give(we.addr, 5)

	// The exchange stops half way, and another program with its file goes on.
	until("some of the program", 40*time.Second, func() bool { tick(); return strings.Contains(xe.setupNote, "parts written") })
	x, xe = exchange(filepath.Join(dir, "exchange.json"))
	h = x.Handler()
	at := time.Now()
	until("the program", 90*time.Second, func() bool { tick(); return we.checked })
	t.Logf("the program is at %s after %s", xe.c.contract, time.Since(at).Round(time.Second))
	if p.status().Eth.Contract != xe.c.contract || we.c.contract != xe.c.contract || keptContract(file) != xe.c.contract {
		t.Fatalf("addresses: %s %s %s", p.status().Eth.Contract, xe.c.contract, we.c.contract)
	}
	spent := 5*unit - xe.c.coins(xe.addr)
	if spent < unit/10 || spent > unit/4 {
		t.Fatalf("putting it there cost %s", fmtCoin(spent, "SOL"))
	}
	// Nobody can change it, and an address with something else is refused.
	if err := p.register(evmContracts{Main: we.addr}); err == nil {
		t.Fatal("an ordinary address was taken for the program")
	}
	if err := p.register(evmContracts{Main: (solAddr{7, 7, 7}).String()}); err == nil {
		t.Fatal("a program somebody can still change was taken")
	}
	// A second exchange uses the same one.
	x2, xe2 := exchange(filepath.Join(dir, "exchange2.json"))
	x2.Tick()
	if xe2.c.contract != xe.c.contract {
		t.Fatalf("a second exchange: %q %q", xe2.c.contract, xe2.setupNote)
	}

	// Lock, trade, buying capacity, settle.
	states := func(n int) func() bool {
		return func() bool {
			tick()
			return we.vault != nil && len(we.vault.states) == n && we.vault.capPending == false
		}
	}
	ok(w.EthOpen(solID, unit/2, false))
	until("state #0", 30*time.Second, states(1))
	ok(w.EthOrder(solID, "sell", unit/10))
	ok(w.EthCapacity(solID, unit/10))
	until("the exchange's coins", 30*time.Second, states(3))
	ok(w.EthOrder(solID, "buy", unit/20))
	ok(w.EthSettle(solID))
	until("the settlement", 30*time.Second, func() bool { tick(); _, _, _, closed := w.EthVault(solID); return closed == "settled" })
	have := 5*unit - unit/20 - capacityFee(unit/10)
	until("the payment", 10*time.Second, func() bool {
		got := w.EthBalance(solID)
		return got <= have && got > have-solUnits(solVaultRent)-solUnits(40*solSignFee)
	})

	// An exit without the exchange, after a real minute.
	ok(w.EthOpen(solID, unit/2, false))
	until("state #0 of the second vault", 30*time.Second, states(1))
	ok(w.Admin(solID, "offline", 0))
	ok(w.EthExit(solID))
	until("the exit", 30*time.Second, func() bool { tick(); cv, err := we.c.readVaultID(we.vault.id); return err == nil && cv.exitStart != 0 })
	if err := w.EthClaim(solID); err == nil || !strings.Contains(err.Error(), "window is still running") {
		t.Fatalf("too early: %v", err)
	}
	until("the exit window", 100*time.Second, func() bool { tick(); return w.EthClaim(solID) == nil })
	until("the payout", 30*time.Second, func() bool { tick(); _, _, _, closed := w.EthVault(solID); return closed == "finalized" })
}
