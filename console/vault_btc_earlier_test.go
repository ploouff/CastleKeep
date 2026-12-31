//go:build !js

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"castlekeep-console/nodes"
	"castlekeep-console/rules"
)

// TestEarlierVault: a new vault opened before everything from the last one
// has arrived. The wallet keeps the last one's keys and collects the rest by
// itself, also after it's been closed and opened again.
func TestEarlierVault(t *testing.T) {
	for _, k := range []struct {
		name, chain string
		hidden      bool
	}{{"Bitcoin", "btc", false}, {"Litecoin", "ltc", false}, {"BitcoinHidden", "btc", true}} {
		k := k
		// again closes the wallet and opens it from its file.
		again := func(s *splitEnv) {
			t.Helper()
			file := filepath.Join(t.TempDir(), "wallet.json")
			s.w.SaveTo(file)
			data, err := os.ReadFile(file)
			s.ok(err)
			s.from2(data, nil)
		}
		const next = oneCoin / 4 // locked into the new vault
		free := func(s *splitEnv) {
			t.Helper()
			wc := s.w.Chains[k.chain]
			if len(wc.Old) != 0 || s.w.OldNote(wc) != "" {
				t.Fatalf("%d earlier vaults are still kept: %q", len(wc.Old), s.w.OldNote(wc))
			}
			if _, _, _, closed, _ := s.w.Vault(k.chain); closed != "" {
				t.Fatalf("the new vault is %q", closed)
			}
			// The new vault works.
			s.ok(s.w.Order(k.chain, "sell", next/2))
			s.ok(s.w.Settle(k.chain))
			s.mine(1)
		}
		told := func(s *splitEnv, text string) {
			t.Helper()
			for _, n := range s.w.NoticeList {
				if strings.Contains(n.Text, text) {
					return
				}
			}
			t.Fatalf("no message about it: %+v", s.w.NoticeList)
		}

		t.Run(k.name+"/OwnShare", func(t *testing.T) {
			s := newSplitKind(t, k.chain, k.hidden)
			s.open()
			s.cashFor(oneCoin)
			s.ok(s.w.Capacity(k.chain, oneCoin))
			s.mine(1)
			s.ok(s.w.Order(k.chain, "buy", oneCoin/2))
			s.ok(s.w.Admin(k.chain, "offline", 0)) // or the exchange would publish it
			s.ok(s.w.Exit(k.chain))
			s.mine(1) // the wallet's watchtower publishes the newest state: it pays more than the deposit
			if v := s.vault(); v.Closed != "published" || v.PublishedBy != "user" {
				t.Fatalf("the vault is %q by %q", v.Closed, v.PublishedBy)
			}
			s.ok(s.w.Admin(k.chain, "honest", 0))
			s.ok(s.lock(next)) // straight away
			wc := s.w.Chains[k.chain]
			if note := s.w.OldNote(wc); len(wc.Old) != 1 || !strings.Contains(note, "Still to come from an earlier vault: 1.49") {
				t.Fatalf("%d earlier vaults, note %q", len(wc.Old), note)
			}
			again(s)
			s.mine(int(s.vault().Def.D2) + 2)
			told(s, "Collected your share of your earlier vault: 1.49")
			free(s)
			s.balance("both vaults back", oneCoin/2-next/2-rules.CapacityFee(oneCoin), 12_000)
		})

		t.Run(k.name+"/OldState", func(t *testing.T) {
			s := newSplitKind(t, k.chain, k.hidden)
			s.open()
			s.ok(s.w.Order(k.chain, "sell", oneCoin/2))
			s.ok(s.w.Order(k.chain, "buy", oneCoin/2))
			s.ok(s.w.Admin(k.chain, "malicious", 0))
			s.ok(s.w.Exit(k.chain))
			s.mine(1) // the exchange publishes old state #1
			s.w.Tick()
			if v := s.vault(); v.Closed != "published" || v.PublishedBy != "exchange" || v.SweepKind != "" {
				t.Fatalf("the vault is %q by %q, sweep %q", v.Closed, v.PublishedBy, v.SweepKind)
			}
			s.ok(s.w.Admin(k.chain, "honest", 0))
			s.ok(s.lock(next))
			again(s)
			s.mine(3)
			told(s, "published an old state of your earlier vault")
			free(s)
			s.balance("the whole vault back", -next/2, 12_000)
		})

		t.Run(k.name+"/Overtaken", func(t *testing.T) {
			s := newSplitKind(t, k.chain, k.hidden)
			s.open()
			s.ok(s.w.Order(k.chain, "sell", oneCoin/2))
			file := filepath.Join(t.TempDir(), "wallet.json")
			s.w.SaveTo(file)
			copied, err := os.ReadFile(file)
			s.ok(err)
			// The settlement never reaches the node, and a new vault opens.
			lc, err := nodes.DialChain(lostLine(t, s.eng, "sendrawtransaction", false))
			s.ok(err)
			wc := s.w.Chains[k.chain]
			rpc := wc.C.RPC
			wc.C.RPC = lc.RPC
			s.ok(s.w.Settle(k.chain))
			wc.C.RPC = rpc
			s.ok(s.w.Open(k.chain, next))
			if len(wc.Old) != 1 {
				t.Fatalf("%d earlier vaults", len(wc.Old))
			}
			// Meanwhile an older copy of the wallet asks for an exit.
			first := s.w
			s.from2(copied, nil)
			s.ok(s.w.Exit(k.chain))
			s.eng.Mine(1)
			s.w = first
			s.x.Chains[k.chain].Mode = "offline"
			s.mine(int(s.vault().Def.D2) + 4)
			s.x.Chains[k.chain].Mode = "honest"
			told(s, "Collected your share of your earlier vault: 0.49")
			free(s)
			s.balance("both vaults back", -oneCoin/2-next/2, 12_000)
		})
	}
}
