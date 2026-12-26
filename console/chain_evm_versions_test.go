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
)

// putOld deploys the first versions of the two contracts on a test node.
func putOld(t *testing.T, ee *EthEngine) (main, pq string) {
	t.Helper()
	put := func(bin string) string {
		hash, err := ee.callStr("eth_sendTransaction", map[string]string{"from": ee.faucetAddr, "data": "0x" + strings.TrimSpace(bin), "gas": "0x2dc6c0"})
		if err != nil {
			t.Fatal(err)
		}
		if err := ee.MineEth(1, 0); err != nil {
			t.Fatal(err)
		}
		at := ee.createdAt(hash)
		if !ee.codeIs(at, bin) {
			t.Fatalf("no contract at %q", at)
		}
		return at
	}
	return put(castleVaultOldBin), put(castleVaultPQOldBin)
}

// asBefore makes the exchange and the wallet use the first contracts, as the
// programs from before the new ones did.
func (s *splitEth) asBefore(main, pq string) {
	xe, we := s.x.evm[s.chain], s.w.evm[s.chain]
	for _, c := range []*EthEngine{xe.c, we.c} {
		c.contract, c.older = main, nil
	}
	for _, c := range []*EthEngine{xe.q, we.q} {
		c.contract, c.older = pq, nil
	}
}

// An address that refuses its coins must not hold up the other side's: not
// when a vault is settled, and not after an exit. (With the first contracts
// it did, for good.)
func TestAttackRefusingAddress(t *testing.T) {
	codes := map[string]string{"refuses": "0x60006000fd", "burns the gas": "0xfe", "never ends": "0x5b600056"}
	setCode := func(s *splitEth, addr, code string) {
		s.t.Helper()
		if _, err := s.ee.call(s.ee.client+"_setCode", addr, code); err != nil {
			s.t.Fatal(err)
		}
	}
	owed := func(s *splitEth, c *EthEngine, addr string) int64 {
		s.t.Helper()
		b, err := c.ethCall(calldata("owed(address)", wordAddr(addr)))
		s.ok(err)
		return fromWei(new(big.Int).SetBytes(b))
	}
	for _, pq := range []bool{false, true} {
		name := map[bool]string{false: "", true: "Quantum"}[pq]
		t.Run("Settle"+name, func(t *testing.T) {
			for what, code := range codes {
				s := newSplitEth(t, "eth")
				s.pq = pq
				s.open()
				s.ok(s.w.EthOrder("eth", "sell", 40_000_000))
				xe := s.x.evm["eth"]
				setCode(s, xe.addr, code)
				s.ok(s.w.EthSettle("eth"))
				s.mine(1)
				s.within("settled with an exchange that "+what, -40_000_000)
				c := s.w.evm["eth"].cv(s.w.evm["eth"].vault)
				if got := owed(s, c, xe.addr); got != 40_000_000 {
					t.Fatalf("%s: the exchange is owed %d", what, got)
				}
				// It can still collect its coins.
				setCode(s, xe.addr, "0x")
				before := xe.c.balance(xe.addr)
				if _, err := c.callStr("eth_sendTransaction", map[string]string{"from": xe.addr, "to": c.contract,
					"data": calldata("withdraw(address)", wordAddr(xe.addr)), "gas": "0x186a0"}); err != nil {
					t.Fatal(err)
				}
				s.mine(1)
				if got := fromWei(new(big.Int).Sub(xe.c.balance(xe.addr), before)); got < 39_900_000 || owed(s, c, xe.addr) != 0 {
					t.Fatalf("%s: the exchange collected %d and is owed %d", what, got, owed(s, c, xe.addr))
				}
			}
		})
		t.Run("Exit"+name, func(t *testing.T) {
			s := newSplitEth(t, "eth")
			s.pq = pq
			s.open()
			s.ok(s.w.EthCapacity("eth", oneCoin)) // so an exit pays both sides
			s.mine(1)
			setCode(s, s.x.evm["eth"].addr, codes["refuses"])
			defer setCode(s, s.x.evm["eth"].addr, "0x")
			s.ok(s.w.Admin("eth", "offline", 0))
			s.ok(s.w.EthExit("eth"))
			s.mine(1)
			s.finish()
			s.within("exit with an exchange that refuses its coins", 0)
		})
		t.Run("FirstContract"+name, func(t *testing.T) { // the attack is real
			s := newSplitEth(t, "eth")
			s.pq = pq
			s.asBefore(putOld(t, s.ee))
			s.open()
			s.ok(s.w.EthOrder("eth", "sell", 40_000_000))
			setCode(s, s.x.evm["eth"].addr, codes["refuses"])
			defer setCode(s, s.x.evm["eth"].addr, "0x")
			s.w.EthSettle("eth")
			s.mine(1)
			we := s.w.evm["eth"]
			if cv, err := we.cv(we.vault).readVaultID(we.vault.id); err != nil || cv.closed {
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
			s.ok(s.w.EthOrder("eth", "sell", 40_000_000))
			dir := t.TempDir()
			xf, wf := filepath.Join(dir, "exchange.json"), filepath.Join(dir, "wallet.json")
			s.x.SaveTo(xf)
			s.w.SaveTo(wf)
			s.ok(s.x.saveNow())
			s.ok(s.w.saveNow())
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
			x, err := NewExchange(map[string]UTXOConfig{}, map[string]string{})
			s.ok(err)
			x.AttachEVM("eth", ep, s.ee.cfg.DefaultPrice)
			_, err = x.Load(xf)
			s.ok(err)
			srv := httptest.NewServer(x.Handler())
			t.Cleanup(srv.Close)
			w, err := NewWallet(srv.URL, map[string]UTXOConfig{}, map[string]string{})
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
			we := s.w.evm["eth"]
			if we.vault == nil || !strings.EqualFold(we.cv(we.vault).contract, want) || len(we.vault.states) == 0 {
				s.t.Fatalf("the vault on the first contract isn't there: %+v", we.vault)
			}
		}
		t.Run("Settle"+name, func(t *testing.T) {
			s, main, old := update(t, nil)
			onOld(s, main, old)
			s.ok(s.w.EthOrder("eth", "buy", 10_000_000))
			s.ok(s.w.EthCapacity("eth", oneCoin/2))
			s.mine(1)
			s.ok(s.w.EthOrder("eth", "sell", 5_000_000))
			// Once more, now from files this version wrote.
			b, _ := json.Marshal(s.w.record())
			var rec wSave
			s.ok(json.Unmarshal(b, &rec))
			if e := rec.EVM["eth"]; e.Ver != contractsVer || !strings.EqualFold(e.OldContract, main) || !strings.EqualFold(e.OldPQ, old) {
				t.Fatalf("saved as %+v", e)
			}
			s.ok(s.w.EthSettle("eth"))
			s.mine(1)
			s.within("settled on the first contract", -35_000_000-capacityFee(oneCoin/2))
			s.ok(s.w.EthOpen("eth", oneCoin/10, pq))
			s.mine(1)
			we := s.w.evm["eth"]
			if onOldContract(we.vault.id) || len(we.vault.states) != 1 || strings.EqualFold(we.cv(we.vault).contract, main) || strings.EqualFold(we.cv(we.vault).contract, old) {
				t.Fatalf("a new vault: %s on %s, %d states", we.vault.id, we.cv(we.vault).contract, len(we.vault.states))
			}
		})
		t.Run("Exit"+name, func(t *testing.T) {
			s, main, old := update(t, nil)
			onOld(s, main, old)
			tw, err := NewTower(nil, nil)
			s.ok(err)
			ep := s.ee.Endpoint()
			ep.OldContract, ep.OldPQ = main, old
			s.ok(s.ee.FundAddress(tw.AttachEVM("eth", ep), unit))
			srv := httptest.NewServer(tw.Handler())
			t.Cleanup(srv.Close)
			s.w.UseTower(srv.URL)
			s.ok(s.w.EthOrder("eth", "buy", 40_000_000))
			s.ok(s.w.Admin("eth", "malicious", 0))
			s.ok(s.w.EthExit("eth"))
			for i := 0; i < 3; i++ { // the wallet is away; the exchange sends old state #1
				s.ok(s.ee.MineEth(1, 0))
				s.x.Tick()
				tw.Tick()
			}
			we := s.w.evm["eth"]
			if cv, err := we.cv(we.vault).readVaultID(we.vault.id); err != nil || !cv.hasBest || cv.bestNonce != 2 {
				t.Fatalf("the contract holds state #%d, want #2 (%v)", cv.bestNonce, err)
			}
			s.finish()
			s.within("exit on the first contract", 0)
		})
		t.Run("Found"+name, func(t *testing.T) { // a wallet whose copy doesn't know of the vault
			s, main, old := update(t, func(evm map[string]any) { delete(evm, "Vault") })
			if s.w.evm["eth"].vault != nil {
				t.Fatal("the vault is still in the file")
			}
			s.mine(1)
			onOld(s, main, old)
		})
	}

	t.Run("ChainsFile", func(t *testing.T) {
		f := filepath.Join(t.TempDir(), "evm-public-eth.json")
		b, _ := json.Marshal(contractRec{Contract: "0x01", Code: binHash(castleVaultOldBin), PQ: "0x02", PQCode: binHash(castleVaultPQOldBin)})
		if err := os.WriteFile(f, b, 0o600); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			if a, b := keptOld(f); a != "0x01" || b != "0x02" {
				t.Fatalf("the first contracts: %q %q", a, b)
			}
			if a, b := keptContract(f), keptPQContract(f); i == 0 && a+b != "" || i == 1 && a+b != "0x030x04" {
				t.Fatalf("the new contracts: %q %q", a, b)
			}
			if err := saveContract(f, evmContracts{Main: "0x03", PQ: "0x04", Old: "0x01", OldPQ: "0x02"}); err != nil {
				t.Fatal(err)
			}
		}
	})
	t.Run("OlderWallets", func(t *testing.T) { // they read the first contract's address where it always was
		b, _ := json.Marshal(EthEndpoint{Contract: "0x03", PQContract: "0x04", OldContract: "0x01", OldPQ: "0x02"})
		var before struct{ Contract, PQContract string }
		if err := json.Unmarshal(b, &before); err != nil || before.Contract != "0x01" || before.PQContract != "0x02" {
			t.Fatalf("%s: %+v %v", b, before, err)
		}
		var now EthEndpoint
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
	for _, bin := range []string{castleVaultBin, castleVaultPQBin, castleVaultUSDBin, castleVaultOldBin, castleVaultPQOldBin} {
		code := chainCode(bin)
		if len(code) < 8000 {
			t.Fatalf("the code on the chain wasn't found (%d)", len(code)/2)
		}
		for _, c := range []struct {
			code string
			want bool
		}{{code, true}, {code[:len(code)-600], false}, {code[600:], false}, {code[:200], false}} {
			if _, err := s.ee.call(s.ee.client+"_setCode", at, "0x"+c.code); err != nil {
				t.Fatal(err)
			}
			if got := s.ee.codeIs(at, bin); got != c.want {
				t.Errorf("%d of %d bytes: %v", len(c.code)/2, len(code)/2, got)
			}
		}
	}
}
