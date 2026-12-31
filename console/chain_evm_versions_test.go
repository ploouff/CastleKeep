//go:build !js

package main

import (
	"encoding/json"
	"math/big"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/wallet"
	"castlekeep-console/watchtower"
)

// putOld deploys the first versions of the two contracts on a test node.
func putOld(t *testing.T, ee *nodes.EthEngine) (main, pq string) {
	t.Helper()
	put := func(bin string) string {
		hash, err := ee.CallStr("eth_sendTransaction", map[string]string{"from": ee.FaucetAddr, "data": "0x" + strings.TrimSpace(bin), "gas": "0x2dc6c0"})
		if err != nil {
			t.Fatal(err)
		}
		if err := ee.MineEth(1, 0); err != nil {
			t.Fatal(err)
		}
		at := ee.CreatedAt(hash)
		if !ee.CodeIs(at, bin) {
			t.Fatalf("no contract at %q", at)
		}
		return at
	}
	return put(nodes.CastleVaultOldBin), put(nodes.CastleVaultPQOldBin)
}

// asBefore makes the exchange and the wallet use the first contracts, as the
// programs from before the new ones did.
func (s *splitEth) asBefore(main, pq string) {
	xe, we := s.x.EVM[s.chain], s.w.EVM[s.chain]
	for _, c := range []*nodes.EthEngine{xe.C, we.C} {
		c.Contract, c.Older = main, nil
	}
	for _, c := range []*nodes.EthEngine{xe.Q, we.Q} {
		c.Contract, c.Older = pq, nil
	}
}

// An address that refuses its coins must not hold up the other side's: not
// when a vault is settled, and not after an exit. (With the first contracts
// it did, for good.)
func TestAttackRefusingAddress(t *testing.T) {
	codes := map[string]string{"refuses": "0x60006000fd", "burns the gas": "0xfe", "never ends": "0x5b600056"}
	setCode := func(s *splitEth, addr, code string) {
		s.t.Helper()
		if _, err := s.ee.Call(s.ee.Client+"_setCode", addr, code); err != nil {
			s.t.Fatal(err)
		}
	}
	owed := func(s *splitEth, c *nodes.EthEngine, addr string) int64 {
		s.t.Helper()
		b, err := c.EthCall(nodes.Calldata("owed(address)", nodes.WordAddr(addr)))
		s.ok(err)
		return nodes.FromWei(new(big.Int).SetBytes(b))
	}
	for _, pq := range []bool{false, true} {
		name := map[bool]string{false: "", true: "Quantum"}[pq]
		t.Run("Settle"+name, func(t *testing.T) {
			for what, code := range codes {
				s := newSplitEth(t, "eth")
				s.pq = pq
				s.open()
				s.ok(s.w.Order("eth", "sell", 40_000_000))
				xe := s.x.EVM["eth"]
				setCode(s, xe.Addr, code)
				s.ok(s.w.Settle("eth"))
				s.mine(1)
				s.within("settled with an exchange that "+what, -40_000_000)
				c := s.w.EVM["eth"].Cv(s.w.EVM["eth"].Vault)
				if got := owed(s, c, xe.Addr); got != 40_000_000 {
					t.Fatalf("%s: the exchange is owed %d", what, got)
				}
				// It can still collect its coins.
				setCode(s, xe.Addr, "0x")
				before := xe.C.Balance(xe.Addr)
				if _, err := c.CallStr("eth_sendTransaction", map[string]string{"from": xe.Addr, "to": c.Contract,
					"data": nodes.Calldata("withdraw(address)", nodes.WordAddr(xe.Addr)), "gas": "0x186a0"}); err != nil {
					t.Fatal(err)
				}
				s.mine(1)
				if got := nodes.FromWei(new(big.Int).Sub(xe.C.Balance(xe.Addr), before)); got < 39_900_000 || owed(s, c, xe.Addr) != 0 {
					t.Fatalf("%s: the exchange collected %d and is owed %d", what, got, owed(s, c, xe.Addr))
				}
			}
		})
		t.Run("Exit"+name, func(t *testing.T) {
			s := newSplitEth(t, "eth")
			s.pq = pq
			s.open()
			s.ok(s.w.Capacity("eth", oneCoin)) // so an exit pays both sides
			s.mine(1)
			setCode(s, s.x.EVM["eth"].Addr, codes["refuses"])
			defer setCode(s, s.x.EVM["eth"].Addr, "0x")
			s.ok(s.w.Admin("eth", "offline", 0))
			s.ok(s.w.Exit("eth"))
			s.mine(1)
			s.finish()
			s.within("exit with an exchange that refuses its coins", 0)
		})
		t.Run("FirstContract"+name, func(t *testing.T) { // the attack is real
			s := newSplitEth(t, "eth")
			s.pq = pq
			s.asBefore(putOld(t, s.ee))
			s.open()
			s.ok(s.w.Order("eth", "sell", 40_000_000))
			setCode(s, s.x.EVM["eth"].Addr, codes["refuses"])
			defer setCode(s, s.x.EVM["eth"].Addr, "0x")
			s.w.Settle("eth")
			s.mine(1)
			we := s.w.EVM["eth"]
			if cv, err := we.Cv(we.Vault).ReadVaultID(we.Vault.ID); err != nil || cv.Closed {
				t.Fatalf("the first contract paid out after all: %+v %v", cv, err)
			}
		})
	}
}

// A vault opened on the first contract keeps working after an update to the
// new ones: trades, buying capacity, settling, exits and the watchtower. New
// vaults go on the new contract.
func TestContractVersions(t *testing.T) {
	for _, pq := range []bool{false, true} {
		name := map[bool]string{false: "", true: "Quantum"}[pq]
		// update restarts the exchange and the wallet as this version, from
		// files as the version before wrote them.
		update := func(t *testing.T, change func(evm map[string]any)) (s *splitEth, main, old string) {
			s = newSplitEth(t, "eth")
			s.pq = pq
			main, old = putOld(t, s.ee)
			s.asBefore(main, old)
			s.open()
			s.ok(s.w.Order("eth", "sell", 40_000_000))
			dir := t.TempDir()
			xf, wf := filepath.Join(dir, "exchange.json"), filepath.Join(dir, "wallet.json")
			s.x.SaveTo(xf)
			s.w.SaveTo(wf)
			s.ok(s.x.SaveNow())
			s.ok(s.w.SaveNow())
			for _, f := range []string{xf, wf} {
				b, err := os.ReadFile(f)
				s.ok(err)
				var all map[string]any
				s.ok(json.Unmarshal(b, &all))
				evm := all["EVM"].(map[string]any)["eth"].(map[string]any)
				delete(evm, "Ver")
				if evm["OldContract"] != nil || !strings.EqualFold(evm["Contract"].(string), main) {
					t.Fatalf("not a file from before: %v", evm)
				}
				if f == wf && change != nil {
					change(evm)
				}
				b, _ = json.Marshal(all)
				s.ok(os.WriteFile(f, b, 0o600))
			}
			ep := s.ee.Endpoint()
			ep.OldContract, ep.OldPQ = main, old
			x, err := exchange.NewExchange(map[string]nodes.UTXOConfig{}, map[string]string{})
			s.ok(err)
			x.AttachEVM("eth", ep, s.ee.Cfg.DefaultPrice)
			_, err = x.Load(xf)
			s.ok(err)
			srv := httptest.NewServer(x.Handler())
			t.Cleanup(srv.Close)
			w, err := wallet.NewWallet(srv.URL, map[string]nodes.UTXOConfig{}, map[string]string{})
			s.ok(err)
			w.AttachEVM("eth", ep)
			_, err = w.Load(wf)
			s.ok(err)
			s.x, s.w = x, w
			return s, main, old
		}
		onOld := func(s *splitEth, main, old string) {
			s.t.Helper()
			want := main
			if pq {
				want = old
			}
			we := s.w.EVM["eth"]
			if we.Vault == nil || !strings.EqualFold(we.Cv(we.Vault).Contract, want) || len(we.Vault.States) == 0 {
				s.t.Fatalf("the vault on the first contract isn't there: %+v", we.Vault)
			}
		}
		t.Run("Settle"+name, func(t *testing.T) {
			s, main, old := update(t, nil)
			onOld(s, main, old)
			s.ok(s.w.Order("eth", "buy", 10_000_000))
			s.ok(s.w.Capacity("eth", oneCoin/2))
			s.mine(1)
			s.ok(s.w.Order("eth", "sell", 5_000_000))
			// Once more, now from files this version wrote.
			b, _ := json.Marshal(s.w.Record())
			var rec wallet.WSave
			s.ok(json.Unmarshal(b, &rec))
			if e := rec.EVM["eth"]; e.Ver != nodes.ContractsVer || !strings.EqualFold(e.OldContract, main) || !strings.EqualFold(e.OldPQ, old) {
				t.Fatalf("saved as %+v", e)
			}
			s.ok(s.w.Settle("eth"))
			s.mine(1)
			s.within("settled on the first contract", -35_000_000-rules.CapacityFee(oneCoin/2))
			s.ok(s.w.EthOpen("eth", oneCoin/10, pq))
			s.mine(1)
			we := s.w.EVM["eth"]
			if nodes.OnOldContract(we.Vault.ID) || len(we.Vault.States) != 1 || strings.EqualFold(we.Cv(we.Vault).Contract, main) || strings.EqualFold(we.Cv(we.Vault).Contract, old) {
				t.Fatalf("a new vault: %s on %s, %d states", we.Vault.ID, we.Cv(we.Vault).Contract, len(we.Vault.States))
			}
		})
		t.Run("Exit"+name, func(t *testing.T) {
			s, main, old := update(t, nil)
			onOld(s, main, old)
			tw, err := watchtower.NewTower(nil, nil)
			s.ok(err)
			ep := s.ee.Endpoint()
			ep.OldContract, ep.OldPQ = main, old
			s.ok(s.ee.FundAddress(tw.AttachEVM("eth", ep), basics.Unit))
			srv := httptest.NewServer(tw.Handler())
			t.Cleanup(srv.Close)
			s.w.UseTower(srv.URL)
			s.ok(s.w.Order("eth", "buy", 40_000_000))
			s.ok(s.w.Admin("eth", "malicious", 0))
			s.ok(s.w.Exit("eth"))
			for i := 0; i < 3; i++ { // the wallet is away; the exchange sends old state #1
				s.ok(s.ee.MineEth(1, 0))
				s.x.Tick()
				tw.Tick()
			}
			we := s.w.EVM["eth"]
			if cv, err := we.Cv(we.Vault).ReadVaultID(we.Vault.ID); err != nil || !cv.HasBest || cv.BestNonce != 2 {
				t.Fatalf("the contract holds state #%d, want #2 (%v)", cv.BestNonce, err)
			}
			s.finish()
			s.within("exit on the first contract", 0)
		})
		t.Run("Found"+name, func(t *testing.T) { // a wallet whose copy doesn't know of the vault
			s, main, old := update(t, func(evm map[string]any) { delete(evm, "Vault") })
			if s.w.EVM["eth"].Vault != nil {
				t.Fatal("the vault is still in the file")
			}
			s.mine(1)
			onOld(s, main, old)
		})
	}

	t.Run("ChainsFile", func(t *testing.T) {
		f := filepath.Join(t.TempDir(), "evm-public-eth.json")
		b, _ := json.Marshal(nodes.ContractRec{Contract: "0x01", Code: nodes.BinHash(nodes.CastleVaultOldBin), PQ: "0x02", PQCode: nodes.BinHash(nodes.CastleVaultPQOldBin)})
		if err := os.WriteFile(f, b, 0o600); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			if a, b := nodes.KeptOld(f); a != "0x01" || b != "0x02" {
				t.Fatalf("the first contracts: %q %q", a, b)
			}
			if a, b := nodes.KeptContract(f), nodes.KeptPQContract(f); i == 0 && a+b != "" || i == 1 && a+b != "0x030x04" {
				t.Fatalf("the new contracts: %q %q", a, b)
			}
			if err := nodes.SaveContract(f, nodes.EVMContracts{Main: "0x03", PQ: "0x04", Old: "0x01", OldPQ: "0x02"}); err != nil {
				t.Fatal(err)
			}
		}
	})
	t.Run("OlderWallets", func(t *testing.T) { // they read the first contract's address where it always was
		b, _ := json.Marshal(nodes.EthEndpoint{Contract: "0x03", PQContract: "0x04", OldContract: "0x01", OldPQ: "0x02"})
		var before struct{ Contract, PQContract string }
		if err := json.Unmarshal(b, &before); err != nil || before.Contract != "0x01" || before.PQContract != "0x02" {
			t.Fatalf("%s: %+v %v", b, before, err)
		}
		var now nodes.EthEndpoint
		if err := json.Unmarshal(b, &now); err != nil || now.Contract != "0x03" || now.OldPQ != "0x02" {
			t.Fatalf("%s: %+v %v", b, now, err)
		}
	})
}

// The code at a contract's address must be all of it. With the end missing, a
// contract could take a deposit and never be able to pay it out.
func TestAttackCutContract(t *testing.T) {
	s := newSplitEth(t, "eth")
	at := "0x00000000000000000000000000000000000c07ed"
	for _, bin := range []string{nodes.CastleVaultBin, nodes.CastleVaultPQBin, nodes.CastleVaultUSDBin, nodes.CastleVaultOldBin, nodes.CastleVaultPQOldBin} {
		code := nodes.ChainCode(bin)
		if len(code) < 8000 {
			t.Fatalf("the code on the chain wasn't found (%d)", len(code)/2)
		}
		for _, c := range []struct {
			code string
			want bool
		}{{code, true}, {code[:len(code)-600], false}, {code[600:], false}, {code[:200], false}} {
			if _, err := s.ee.Call(s.ee.Client+"_setCode", at, "0x"+c.code); err != nil {
				t.Fatal(err)
			}
			if got := s.ee.CodeIs(at, bin); got != c.want {
				t.Errorf("%d of %d bytes: %v", len(c.code)/2, len(code)/2, got)
			}
		}
	}
}
