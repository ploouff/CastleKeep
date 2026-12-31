//go:build !js

package main

// Solana's public set-up (nodes/sol_public.go), tried on a private Solana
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

	"castlekeep-console/basics"
	"castlekeep-console/door"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
)

func TestSolanaPublic(t *testing.T) {
	node := startSolana(t, nodes.SolAddr{7, 7, 7}, "--ticks-per-slot", "16") // (blocks four times as fast)
	was := []time.Duration{nodes.CacheFor, nodes.SetupEvery, nodes.LookEvery, nodes.SendAgainEvery}
	nodes.CacheFor, nodes.SetupEvery, nodes.LookEvery, nodes.SendAgainEvery = 300*time.Millisecond, 100*time.Millisecond, 0, time.Second
	t.Cleanup(func() {
		nodes.CacheFor, nodes.SetupEvery, nodes.LookEvery, nodes.SendAgainEvery = was[0], was[1], was[2], was[3]
	})

	// Only devnet will do: this chain is none of the known ones, until the test says so.
	c := nodes.SolChain()
	var first string
	if err := node.Ask("getGenesisHash", &first); err != nil {
		t.Fatal(err)
	}
	if err := nodes.CheckTestChain(node.URL, c); err == nil || errors.Is(err, nodes.ErrMainnet) {
		t.Fatalf("an unknown network: %v", err)
	}
	t.Cleanup(func() { delete(nodes.SolGenesis, first) })
	nodes.SolGenesis[first] = "mainnet"
	if err := nodes.CheckTestChain(node.URL, c); !errors.Is(err, nodes.ErrMainnet) {
		t.Fatalf("the main network: %v", err)
	}
	nodes.SolGenesis[first] = "testnet"
	if err := nodes.CheckTestChain(node.URL, c); err == nil {
		t.Fatal("another test network")
	}
	nodes.SolGenesis[first] = "devnet"

	dir := t.TempDir()
	file := filepath.Join(dir, "evm-public-sol.json")
	p := nodes.StartPublicEVM(c, node.URL, 60, file)
	until := func(what string, most time.Duration, ok func() bool) {
		t.Helper()
		for at := time.Now(); !ok(); time.Sleep(150 * time.Millisecond) {
			if time.Since(at) > most {
				t.Fatalf("still waiting: %s", what)
			}
		}
	}
	until("the chains program", 10*time.Second, func() bool { return p.Status().Ready })
	cm := http.NewServeMux()
	cm.Handle("/chains", door.Handle(func(talk.Empty) ([]nodes.ChainStatus, error) { return []nodes.ChainStatus{p.Status()}, nil }))
	cm.Handle("/contract", door.Handle(func(r nodes.ContractReq) (talk.Empty, error) { return talk.Empty{}, p.Register(r.Contracts()) }))
	chains := httptest.NewServer(cm)
	t.Cleanup(chains.Close)

	exchange := func(file string) (*exchange.Exchange, *exchange.XEth) {
		x, err := exchange.NewExchange(map[string]nodes.UTXOConfig{}, map[string]string{})
		if err != nil {
			t.Fatal(err)
		}
		x.AttachEVM(basics.SolID, *p.Status().Eth, basics.Dollars(c.Price))
		xe := x.EVM[basics.SolID]
		xe.Announce, xe.Lookup = nodes.AnnounceContract(chains.URL, basics.SolID), nodes.LookupContract(chains.URL, basics.SolID)
		if _, err := x.Load(file); err != nil {
			t.Fatal(err)
		}
		x.SaveTo(file)
		return x, x.EVM[basics.SolID]
	}
	x, xe := exchange(filepath.Join(dir, "exchange.json"))
	h := x.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { h.ServeHTTP(rw, r) }))
	t.Cleanup(srv.Close)
	w, err := wallet.NewWallet(srv.URL, map[string]nodes.UTXOConfig{}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	w.AttachEVM(basics.SolID, *p.Status().Eth)
	we := w.EVM[basics.SolID]
	we.Lookup = nodes.LookupContract(chains.URL, basics.SolID)
	tick := func() { x.Tick(); w.Tick() }
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	tick()
	if !strings.Contains(xe.SetupNote, "Waiting for test coins") || !strings.Contains(we.SetupNote, "hasn't put the program") {
		t.Fatalf("notes before coins: %q, %q", xe.SetupNote, we.SetupNote)
	}
	if err := w.EthOpen(basics.SolID, basics.Unit/10, false); err == nil {
		t.Fatal("locked coins without a program")
	}
	give := func(addr string, sol uint64) {
		ok(node.Ask("requestAirdrop", nil, addr, sol*1_000_000_000))
	}
	give(xe.Addr, 5)
	give(we.Addr, 5)

	// The exchange stops half way, and another program with its file goes on.
	until("some of the program", 40*time.Second, func() bool { tick(); return strings.Contains(xe.SetupNote, "parts written") })
	x, xe = exchange(filepath.Join(dir, "exchange.json"))
	h = x.Handler()
	at := time.Now()
	xu, wu := x.EVM[nodes.USDOn(basics.SolID)], w.EVM[nodes.USDOn(basics.SolID)]
	until("the programs", 120*time.Second, func() bool { tick(); return we.Checked && wu.Checked })
	t.Logf("the programs are at %s and %s after %s", xe.C.Contract, xu.C.Contract, time.Since(at).Round(time.Second))
	if p.Status().Eth.Contract != xe.C.Contract || we.C.Contract != xe.C.Contract || nodes.KeptContract(file) != xe.C.Contract {
		t.Fatalf("addresses: %s %s %s", p.Status().Eth.Contract, xe.C.Contract, we.C.Contract)
	}
	spent := 5*basics.Unit - xe.C.Coins(xe.Addr)
	if t.Logf("both cost %s", basics.FmtCoin(spent, "SOL")); spent < basics.Unit/5 || spent > basics.Unit*3/5 {
		t.Fatal("not what it should be")
	}
	if p.Status().Eth.USDContract != xu.C.Contract || wu.C.Contract != xu.C.Contract || nodes.KeptUSDContract(file) != xu.C.Contract || xu.C.Contract == xe.C.Contract {
		t.Fatalf("the dollar program's addresses: %s %s %s", p.Status().Eth.USDContract, xu.C.Contract, wu.C.Contract)
	}
	// Nobody can change it, and an address with something else is refused.
	if err := p.Register(nodes.EVMContracts{Main: we.Addr}); err == nil {
		t.Fatal("an ordinary address was taken for the program")
	}
	if err := p.Register(nodes.EVMContracts{Main: (nodes.SolAddr{7, 7, 7}).String()}); err == nil {
		t.Fatal("a program somebody can still change was taken")
	}
	for _, bad := range []string{xe.C.Contract, nodes.SolSimDollars.String()} {
		if err := p.Register(nodes.EVMContracts{Main: xe.C.Contract, USD: bad}); err == nil {
			t.Fatalf("%s was taken for the dollar program", bad)
		}
	}
	// A second exchange uses the same one.
	x2, xe2 := exchange(filepath.Join(dir, "exchange2.json"))
	x2.Tick()
	x2.Tick()
	if got := x2.EVM[xu.ID].C.Contract; xe2.C.Contract != xe.C.Contract || got != xu.C.Contract {
		t.Fatalf("a second exchange: %q, %q %q", xe2.C.Contract, got, xe2.SetupNote)
	}

	// Lock, trade, buying capacity, settle.
	states := func(n int) func() bool {
		return func() bool {
			tick()
			return we.Vault != nil && len(we.Vault.States) == n && we.Vault.CapPending == false
		}
	}
	ok(w.EthOpen(basics.SolID, basics.Unit/2, false))
	until("state #0", 30*time.Second, states(1))
	ok(w.Order(basics.SolID, "sell", basics.Unit/10))
	ok(w.Capacity(basics.SolID, basics.Unit/10))
	until("the exchange's coins", 30*time.Second, states(3))
	ok(w.Order(basics.SolID, "buy", basics.Unit/20))
	ok(w.Settle(basics.SolID))
	until("the settlement", 30*time.Second, func() bool { tick(); _, _, _, closed := w.EthVault(basics.SolID); return closed == "settled" })
	have := 5*basics.Unit - basics.Unit/20 - rules.CapacityFee(basics.Unit/10)
	until("the payment", 10*time.Second, func() bool {
		got := w.EthBalance(basics.SolID)
		return got <= have && got > have-nodes.SolUnits(basics.SolVaultRent)-nodes.SolUnits(40*basics.SolSignFee)
	})

	// Dollars: into a new vault, out into the wallet, and into the next one.
	buyAtOnce(t)
	move := func(cents int64) {
		t.Helper()
		w.Reads.Sent("")
		_, err := w.Buy(xu.ID, cents*basics.USDCent, 0)
		ok(err)
		until("the dollars", 40*time.Second, func() bool { tick(); return w.Buys[xu.ID].End != "" })
		if !w.Buys[xu.ID].OK {
			t.Fatalf("%+v", w.Buys[xu.ID])
		}
	}
	until("the exchange's dollars", 30*time.Second, func() bool { tick(); return xu.Stocked })
	_, err = w.AddCash()
	ok(err)
	move(250_25)
	ok(w.Order(xu.ID, "sell", 50*basics.Unit))
	ok(w.Settle(xu.ID))
	until("the dollars in the wallet", 30*time.Second, func() bool { tick(); return wu.C.Coins(wu.Addr) == 200*basics.Unit+25*basics.USDCent })
	_, to := solKey()
	q, err := w.Send(wallet.SendReq{Chain: xu.ID, Address: to.String(), Sats: 25 * basics.USDCent, All: false}, true)
	ok(err)
	if q.Fee < nodes.SolUnits(nodes.SolTokenRent) {
		t.Fatalf("%+v", q)
	}
	until("the payment", 30*time.Second, func() bool { tick(); return wu.C.Coins(to.String()) == 25*basics.USDCent })
	move(100_00)
	if u, _, _, _ := w.EthVault(xu.ID); u != 300*basics.Unit || wu.C.Coins(wu.Addr) != 0 {
		t.Fatalf("%s in the vault, %s beside it", basics.FmtCoin(u, "USD"), basics.FmtCoin(wu.C.Coins(wu.Addr), "USD"))
	}

	// An exit without the exchange, after a real minute.
	ok(w.EthOpen(basics.SolID, basics.Unit/2, false))
	until("state #0 of the second vault", 30*time.Second, states(1))
	ok(w.Admin(basics.SolID, "offline", 0))
	ok(w.Exit(xu.ID))
	ok(w.Exit(basics.SolID))
	until("the exits", 30*time.Second, func() bool {
		tick()
		cv, err := we.C.ReadVaultID(we.Vault.ID)
		cu, err2 := wu.C.ReadVaultID(wu.Vault.ID)
		return err == nil && cv.ExitStart != 0 && err2 == nil && cu.ExitStart != 0
	})
	if err := w.Claim(basics.SolID); err == nil || !strings.Contains(err.Error(), "window is still running") {
		t.Fatalf("too early: %v", err)
	}
	until("the exit window", 100*time.Second, func() bool { tick(); return w.Claim(basics.SolID) == nil })
	until("the payout", 30*time.Second, func() bool { tick(); _, _, _, closed := w.EthVault(basics.SolID); return closed == "finalized" })
	until("the exit window of the dollars", 30*time.Second, func() bool { tick(); return w.Claim(xu.ID) == nil })
	until("the dollars after the exit", 30*time.Second, func() bool { tick(); return wu.C.Coins(wu.Addr) == 300*basics.Unit })
}
