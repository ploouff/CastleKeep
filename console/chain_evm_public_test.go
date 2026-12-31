//go:build !js

package main

// Public EVM test networks (nodes/evm_public.go), tried on a Hardhat node that acts
// like one: it mines each transaction by itself, has the Sepolia chain ID,
// and can't send for the exchange or the wallet (their keys are their own,
// so every transaction is signed by them). The exchange deploys the
// contract, the chains program checks and keeps its address, and the wallet
// checks the code before locking anything.

import (
	"encoding/json"
	"errors"
	"fmt"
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

// publicNode starts a Hardhat node with chainID that mines by itself.
func publicNode(t *testing.T, chainID int64) string {
	t.Helper()
	if !nodes.HardhatInstalled(nodes.DefaultHardhatDir()) {
		t.Skipf("Hardhat isn't installed in %s", nodes.DefaultHardhatDir())
	}
	url := ""
	for try := 1; url == ""; try++ {
		port := basics.FreePort()
		cmd, err := nodes.StartHardhat(nodes.DefaultHardhatDir(), chainID, port)
		if err != nil {
			t.Fatal(err)
		}
		ended := make(chan bool)
		go func() { cmd.Wait(); close(ended) }()
		t.Cleanup(func() { cmd.Process.Kill(); <-ended })
		at := fmt.Sprintf("http://127.0.0.1:%d", port)
	wait:
		for i := 0; url == ""; i++ {
			select {
			case <-ended: // another program took the port in the meantime
				if try == 3 {
					t.Fatal("the Hardhat node stopped right after it started, three times")
				}
				break wait
			case <-time.After(500 * time.Millisecond):
			}
			if ethNodeUp(at) {
				url = at
			} else if i > 120 {
				t.Fatal("the Hardhat node didn't start")
			}
		}
	}
	return url
}

func nodeCall(t *testing.T, url, method string, params ...any) json.RawMessage {
	t.Helper()
	r, err := (&nodes.EthEngine{URL: url}).Call(method, params...)
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	return r
}

func TestPublicChainCheck(t *testing.T) {
	url := publicNode(t, 1) // a node that says it is Ethereum's MAIN network
	eth, pol := nodes.EVMChains[0], nodes.EVMChains[1]
	if err := nodes.CheckTestChain(url, eth); !errors.Is(err, nodes.ErrMainnet) {
		t.Fatalf("a main network wasn't refused: %v", err)
	}
	if err := nodes.CheckTestChain(url, pol); !errors.Is(err, nodes.ErrMainnet) {
		t.Fatalf("a main network wasn't refused for another chain either: %v", err)
	}
	p := nodes.StartPublicEVM(eth, url, 3600, filepath.Join(t.TempDir(), "c.json"))
	for i := 0; ; i++ {
		if st := p.Status(); strings.HasPrefix(st.Progress, "Failed") {
			if st.Ready || st.Eth != nil {
				t.Fatal("a refused network was reported ready")
			}
			t.Logf("refused: %s", st.Progress)
			break
		}
		if i > 50 {
			t.Fatal("the main network wasn't refused")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := nodes.CheckTestChain("http://127.0.0.1:1", eth); err == nil {
		t.Fatal("no node, but no error")
	}
}

// publicEnv is a chains service, an exchange server and a wallet on a node
// that behaves like a public test network.
type publicEnv struct {
	*splitEnv
	url string
	p   *nodes.PublicEVM
	xe  *exchange.XEth
	we  *wallet.WEth
}

func newPublicEnv(t *testing.T, exitSecs int64) *publicEnv {
	t.Helper()
	oldCache, oldSetup, oldLook := nodes.CacheFor, nodes.SetupEvery, nodes.LookEvery
	nodes.CacheFor, nodes.SetupEvery, nodes.LookEvery = 0, 0, 0
	t.Cleanup(func() { nodes.CacheFor, nodes.SetupEvery, nodes.LookEvery = oldCache, oldSetup, oldLook })

	c, _ := nodes.EVMByID(map[bool]string{true: "base", false: "eth"}[third == "base"]) // with its public test network's chain ID
	url := publicNode(t, c.ChainID)
	p := nodes.StartPublicEVM(c, url, exitSecs, filepath.Join(t.TempDir(), "evm-public-eth.json"))
	for i := 0; !p.Status().Ready; i++ {
		if i > 100 {
			t.Fatalf("not ready: %s", p.Status().Progress)
		}
		time.Sleep(100 * time.Millisecond)
	}
	cm := http.NewServeMux()
	cm.Handle("/chains", door.Handle(func(talk.Empty) ([]nodes.ChainStatus, error) { return []nodes.ChainStatus{p.Status()}, nil }))
	cm.Handle("/contract", door.Handle(func(r nodes.ContractReq) (talk.Empty, error) { return talk.Empty{}, p.Register(r.Contracts()) }))
	chains := httptest.NewServer(cm)
	t.Cleanup(chains.Close)

	ep := *p.Status().Eth
	if !ep.Public || ep.Contract != "" {
		t.Fatalf("endpoint: %+v", ep)
	}
	x, err := exchange.NewExchange(map[string]nodes.UTXOConfig{}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	x.AttachEVM(c.ID, ep, basics.Dollars(c.Price))
	x.EVM[c.ID].Announce = nodes.AnnounceContract(chains.URL, c.ID)
	srv := httptest.NewServer(x.Handler())
	t.Cleanup(srv.Close)
	w, err := wallet.NewWallet(srv.URL, map[string]nodes.UTXOConfig{}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	w.AttachEVM(c.ID, ep)
	w.EVM[c.ID].Lookup = nodes.LookupContract(chains.URL, c.ID)
	return &publicEnv{&splitEnv{t: t, chain: c.ID, x: x, w: w}, url, p, x.EVM[c.ID], w.EVM[c.ID]}
}

// faucet stands in for a public faucet: it gives addr coins.
func (s *publicEnv) faucet(addr string, units int64) {
	s.t.Helper()
	nodeCall(s.t, s.url, "hardhat_setBalance", addr, "0x"+nodes.ToWei(units).Text(16))
}

func (s *publicEnv) tick() {
	s.x.Tick()
	s.w.Tick()
}

func TestPublicEVMNetwork(t *testing.T) {
	s := newPublicEnv(t, 120)
	// The node can't send for these addresses: only signed transactions work.
	if _, err := s.we.C.CallStr("eth_sendTransaction", map[string]string{"from": s.we.Addr, "to": s.xe.Addr}); err == nil {
		t.Fatal("the node sent a transaction for the wallet without its signature")
	}

	// No coins yet: no contract, so nothing can be locked.
	s.tick()
	s.refused(s.w.EthOpen("eth", 1_000_000, false), "Not ready to lock yet")
	if !strings.Contains(s.xe.SetupNote, "Waiting for test coins") {
		t.Fatalf("exchange note: %q", s.xe.SetupNote)
	}
	// The admin page's Funds table: address, explorer, faucet and the note.
	fundsRow := func() exchange.XChainView {
		st, err := s.x.State(talk.Empty{})
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range st.Chains {
			if c.ID == "eth" {
				return c
			}
		}
		t.Fatal("no Ethereum row on the admin page")
		return exchange.XChainView{}
	}
	if r := fundsRow(); !strings.EqualFold(r.Address, s.xe.Addr) || r.Explorer != "https://sepolia.etherscan.io" ||
		r.Faucet != nodes.FaucetFor["eth"] || r.Wallet != 0 || !strings.Contains(r.Note, "Waiting for test coins") {
		t.Fatalf("admin page's funds before coins: %+v", r)
	}

	// The exchange gets faucet coins and deploys the contract itself.
	s.faucet(s.xe.Addr, oneCoin)
	s.faucet(s.we.Addr, oneCoin)
	// Then the quantum-resistant one (wallet/eth_quantum.go) and the one for
	// dollars (nodes/evm_dollars.go).
	for i := 0; s.we.C.Contract == "" || !s.we.Checked || !s.we.QChecked || !s.w.EVM[basics.USDID].Checked; i++ {
		if i > 20 {
			t.Fatalf("no contracts: exchange %q, wallet %q", s.xe.SetupNote, s.we.SetupNote)
		}
		s.tick()
	}
	if s.p.Status().Eth.Contract != s.xe.C.Contract || !strings.EqualFold(s.we.C.Contract, s.xe.C.Contract) {
		t.Fatalf("contract: chains %s, exchange %s, wallet %s", s.p.Status().Eth.Contract, s.xe.C.Contract, s.we.C.Contract)
	}
	if s.p.Status().Eth.PQContract != s.xe.Q.Contract || !strings.EqualFold(s.we.Q.Contract, s.xe.Q.Contract) || s.xe.Q.Contract == s.xe.C.Contract {
		t.Fatalf("quantum-resistant contract: chains %s, exchange %s, wallet %s", s.p.Status().Eth.PQContract, s.xe.Q.Contract, s.we.Q.Contract)
	}
	if nodes.KeptContract(s.p.File) != s.xe.C.Contract || nodes.KeptPQContract(s.p.File) != s.xe.Q.Contract {
		t.Fatal("the chains program didn't keep the contract addresses")
	}
	if r := fundsRow(); r.Note != "" || r.Wallet <= 0 || r.Wallet >= oneCoin {
		t.Fatalf("admin page's funds once the contracts are up (some of the coin paid for them): %+v", r)
	}
	// The chains program refuses an address without the right code.
	if err := s.p.Register(nodes.EVMContracts{Main: s.we.Addr}); err == nil {
		t.Fatal("an address with no contract was accepted")
	}
	if err := s.p.Register(nodes.EVMContracts{Main: s.xe.C.Contract, PQ: s.xe.C.Contract}); err == nil {
		t.Fatal("CastleVault was accepted as the quantum-resistant contract")
	}
	if err := s.p.Register(nodes.EVMContracts{Main: s.xe.C.Contract, USD: s.xe.C.Contract}); err == nil {
		t.Fatal("CastleVault was accepted as the dollar contract")
	}

	// Lock, trade, top up twice, settle: every transaction signed locally.
	start := s.w.EthBalance("eth")
	s.ok(s.w.EthOpen("eth", 10_000_000, false)) // 0.1
	s.tick()
	if _, _, n, _ := s.w.EthVault("eth"); n != 1 {
		t.Fatalf("state #0 not agreed (%d states)", n)
	}
	s.ok(s.w.Order("eth", "sell", 4_000_000))
	s.ok(s.w.Capacity("eth", 5_000_000))
	s.tick()
	s.ok(s.w.Capacity("eth", 1_000_000))
	s.tick()
	u, e, _, _ := s.w.EthVault("eth")
	if want := int64(6_000_000) - rules.CapacityFee(5_000_000) - rules.CapacityFee(1_000_000); u != want || e != 16_000_000-u {
		t.Fatalf("split after two top-ups: %d / %d (want yours %d)", u, e, want)
	}
	s.ok(s.w.Settle("eth"))
	s.tick()
	if _, _, _, closed := s.w.EthVault("eth"); closed != "settled" {
		t.Fatalf("not settled: %q", closed)
	}
	var tx struct{ Type, From string }
	json.Unmarshal(nodeCall(t, s.url, "eth_getTransactionByHash", s.we.Vault.CloseTx), &tx)
	if tx.Type != "0x2" || !strings.EqualFold(tx.From, s.we.Addr) {
		t.Fatalf("settlement: type %s from %s", tx.Type, tx.From)
	}
	got := s.w.EthBalance("eth") - start
	if want := u - 10_000_000; got > want || got < want-ethGas {
		t.Fatalf("wallet change %d, want %d less gas", got, want)
	}

	// The exit window is the chains program's (here 2 minutes), on the
	// chain's own clock.
	s.ok(s.w.EthOpen("eth", 10_000_000, false))
	s.tick()
	s.ok(s.w.Admin("eth", "offline", 0))
	s.ok(s.w.Exit("eth"))
	s.tick()
	s.refused(s.w.Claim("eth"), "window is still running")
	nodeCall(t, s.url, "evm_increaseTime", 121)
	nodeCall(t, s.url, "evm_mine")
	s.ok(s.w.Claim("eth"))
	s.tick()
	if _, _, _, closed := s.w.EthVault("eth"); closed != "finalized" {
		t.Fatalf("not paid out: %q", closed)
	}

	// A quantum-resistant vault: lock, trade, settle, all signed locally.
	s.ok(s.w.Admin("eth", "honest", 0))
	start = s.w.EthBalance("eth")
	s.ok(s.w.EthOpen("eth", 10_000_000, true))
	s.tick()
	if _, _, n, _ := s.w.EthVault("eth"); n != 1 || s.we.Vault.PQ == nil {
		t.Fatalf("quantum-resistant state #0 not agreed (%d states)", n)
	}
	s.ok(s.w.Order("eth", "sell", 3_000_000))
	s.ok(s.w.Settle("eth"))
	s.tick()
	if _, _, _, closed := s.w.EthVault("eth"); closed != "settled" {
		t.Fatalf("quantum-resistant vault not settled: %q", closed)
	}
	if got := s.w.EthBalance("eth") - start; got > -3_000_000 || got < -3_000_000-ethGas {
		t.Fatalf("quantum-resistant vault: wallet change %d, want -3000000 less gas", got)
	}
}

// TestPublicEVMRestart: after a restart the chains program, the exchange and
// the wallet all come back to the same contract and vault.
func TestPublicEVMRestart(t *testing.T) {
	s := newPublicEnv(t, 3600)
	s.faucet(s.xe.Addr, oneCoin)
	s.faucet(s.we.Addr, oneCoin)
	for i := 0; !s.we.Checked; i++ {
		if i > 10 {
			t.Fatal("no contract")
		}
		s.tick()
	}
	s.ok(s.w.EthOpen("eth", 10_000_000, false))
	s.tick()
	dir := t.TempDir()
	xf, wf := filepath.Join(dir, "exchange.json"), filepath.Join(dir, "wallet.json")
	s.x.SaveTo(xf)
	s.w.SaveTo(wf)

	// The chains program starts again and finds its saved contract.
	p2 := nodes.StartPublicEVM(nodes.EVMChains[0], s.url, 3600, s.p.File)
	for i := 0; !p2.Status().Ready; i++ {
		if i > 100 {
			t.Fatal("not ready")
		}
		time.Sleep(100 * time.Millisecond)
	}
	ep := *p2.Status().Eth
	if ep.Contract != s.xe.C.Contract {
		t.Fatalf("contract after restart: %q, want %s", ep.Contract, s.xe.C.Contract)
	}
	nx, _ := exchange.NewExchange(map[string]nodes.UTXOConfig{}, map[string]string{})
	nx.AttachEVM("eth", ep, basics.Dollars(3000))
	if _, err := nx.Load(xf); err != nil {
		t.Fatal(err)
	}
	sameRecord(t, "exchange", s.x.Record(), nx.Record())
	nw, _ := wallet.NewWallet("http://127.0.0.1:1", map[string]nodes.UTXOConfig{}, map[string]string{})
	nw.AttachEVM("eth", ep)
	if _, err := nw.Load(wf); err != nil {
		t.Fatal(err)
	}
	sameRecord(t, "wallet", s.w.Record(), nw.Record())

	// A chains program that lost its file: the saved address comes back from
	// the exchange's and the wallet's own files, and the wallet checks it.
	ep.Contract = ""
	nw2, _ := wallet.NewWallet("http://127.0.0.1:1", map[string]nodes.UTXOConfig{}, map[string]string{})
	nw2.AttachEVM("eth", ep)
	if _, err := nw2.Load(wf); err != nil {
		t.Fatal(err)
	}
	nw2.Tick()
	if !nw2.EVM["eth"].Checked || nw2.EVM["eth"].Vault == nil {
		t.Fatal("the wallet didn't come back to its contract and vault")
	}
}
