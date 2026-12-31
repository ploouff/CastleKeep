//go:build !js

package main

// Proof of reserves (exchange/reserves.go): the sum tree by itself, then an
// exchange taking snapshots and a wallet checking them on every kind of
// vault, with the exchange honest and then lying in different ways.

import (
	"encoding/hex"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
)

func TestReservesBitcoin(t *testing.T)  { runReserves(t, "btc") }
func TestReservesLitecoin(t *testing.T) { runReserves(t, "ltc") }
func TestReservesEthereum(t *testing.T) { runReserves(t, "eth") }

func TestReservesBitcoinHidden(t *testing.T) {
	bookHidden = true
	defer func() { bookHidden = false }()
	runReserves(t, "btc")
}

func TestReservesEthereumQuantum(t *testing.T) {
	bookPQ = true
	defer func() { bookPQ = false }()
	runReserves(t, "eth")
}

func runReserves(t *testing.T, chain string) {
	e := newBookEnv(t, chain)
	e.open(e.alice)
	e.open(e.bob)
	e.mine()
	e.cash(e.bob, 1)
	// Alice sells a little to the exchange, so her vault has a later state and she has cash.
	e.ok(e.x.SetMaker(exchange.MakerSetReq{On: true, Levels: []int64{50}, USD: 1000}))
	_, err := e.alice.PlaceOrder(chain, "sell", exchange.QuotePrice(e.price, 50, "buy")-1, 1_000_000)
	e.ok(err)
	e.mine()
	evm := nodes.IsEVM(chain)
	on, rec := true, ""
	if evm {
		rec = chain
	}
	_, err = e.x.ReservesSet(exchange.ReservesSetReq{On: &on, Chain: &rec})
	e.ok(err)

	check := func(t *testing.T) *wallet.ReservesCheck {
		t.Helper()
		e.alice.CheckReserves()
		v := e.alice.Reserves()
		if v.Check == nil || v.Err != "" || !v.On {
			t.Fatalf("no check: %+v", v)
		}
		return v.Check
	}
	find := func(t *testing.T, c *wallet.ReservesCheck, what string) wallet.ReserveItem {
		t.Helper()
		for _, it := range c.Items {
			if it.What == what || strings.HasPrefix(what, " ") && strings.HasSuffix(it.What, what) || strings.HasSuffix(what, " ") && strings.HasPrefix(it.What, what) {
				return it
			}
		}
		t.Fatalf("no %q in %+v", what, c.Items)
		return wallet.ReserveItem{}
	}
	expect := func(t *testing.T, c *wallet.ReservesCheck, what, result, note string) {
		t.Helper()
		if it := find(t, c, what); it.Result != result || !strings.Contains(it.Note, note) {
			t.Fatalf("%s: want %s with %q, got %+v\nall: %+v", what, result, note, it, c.Items)
		}
	}
	snap := func(t *testing.T) rules.ReservesSnap {
		t.Helper()
		s, err := e.x.ReservesNow()
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	t.Run("CountsEveryone", func(t *testing.T) {
		e.t = t
		s := snap(t)
		col := rules.ResCol(s.Columns, chain)
		if s.N != 1 || s.Accounts != 2 || col < 1 || s.Sums[0] != e.x.Cash(e.alice.Account)+e.x.Cash(e.bob.Account) || s.Sums[0] == 0 {
			t.Fatalf("snapshot %+v", s)
		}
		if want := e.share(e.alice) + e.share(e.bob); s.Sums[col] != want {
			t.Fatalf("users' side %d, want %d", s.Sums[col], want)
		}
		var held int64
		for _, a := range s.Assets {
			held += a.Sats
		}
		if len(s.Assets) != 2 || held < s.Sums[col] {
			t.Fatalf("vault coins %+v for %d", s.Assets, s.Sums[col])
		}
		if evm != (s.Anchor != nil && s.Anchor.Status == "waiting" && s.Anchor.Tx != "") {
			t.Fatalf("record %+v", s.Anchor)
		}

		// Anyone may read the public part, without signing.
		r, err := http.Get(e.alice.Base + talk.ReservesPath)
		e.ok(err)
		var pub rules.ReservesResp
		json.NewDecoder(r.Body).Decode(&pub)
		r.Body.Close()
		if len(pub.Snaps) != 1 || pub.Snaps[0].Digest != s.Digest || pub.Tickers[chain] == "" {
			t.Fatalf("public: %+v", pub)
		}
		if b, _ := json.Marshal(pub); strings.Contains(string(b), e.alice.Account) {
			t.Fatal("the public part names an account")
		}
	})

	t.Run("WalletChecks", func(t *testing.T) {
		e.t = t
		c := check(t)
		if c.N != 1 || c.Bad != 0 {
			t.Fatalf("%+v", c)
		}
		expect(t, c, "Your entry", "ok", "leads to the published root")
		expect(t, c, "Cash", "ok", "the same as the exchange shows you")
		expect(t, c, " vault", "ok", "as in the state you signed")
		expect(t, c, " vault's coins", "ok", "listed with the reserves")
		expect(t, c, "Vault coins", "ok", "at least")
		if evm {
			expect(t, c, "Record on ", "skip", "waiting for a block")
			e.mine()
			expect(t, check(t), "Record on ", "ok", "in block")
		} else {
			expect(t, c, "Record on a chain", "skip", "doesn't record")
		}

		snap(t)
		c = check(t)
		if c.N != 2 || c.Bad != 0 {
			t.Fatalf("%+v", c)
		}
		expect(t, c, " vault", "ok", "as in the state you signed")
		expect(t, c, " vault's coins", "ok", "listed with the reserves")
	})

	lie := func(t *testing.T, how func(map[string]*rules.ReserveLeaf, *[]rules.ReserveAsset)) *wallet.ReservesCheck {
		t.Helper()
		e.x.Mu.Lock()
		e.x.Snaps.Cheat = how
		e.x.Mu.Unlock()
		defer func() {
			e.x.Mu.Lock()
			e.x.Snaps.Cheat = nil
			e.x.Mu.Unlock()
		}()
		snap(t)
		c := check(t)
		if c.Bad == 0 {
			t.Fatalf("the wallet found nothing wrong: %+v", c.Items)
		}
		return c
	}
	alice := func(l map[string]*rules.ReserveLeaf) *rules.ReserveLeaf { return l[e.alice.Account] }

	t.Run("LessCash", func(t *testing.T) {
		e.t = t
		c := lie(t, func(l map[string]*rules.ReserveLeaf, _ *[]rules.ReserveAsset) { alice(l).Cash /= 2 })
		expect(t, c, "Your entry", "ok", "leads to the published root") // a consistent tree: the lie is in the entry
		expect(t, c, "Cash", "bad", "but the exchange shows you")
	})
	t.Run("LessInTheVault", func(t *testing.T) {
		e.t = t
		c := lie(t, func(l map[string]*rules.ReserveLeaf, _ *[]rules.ReserveAsset) { alice(l).Vaults[0].User -= 1000 })
		expect(t, c, " vault", "bad", "but the state you signed gives you")
	})
	t.Run("AStateNotInTheWalletYet", func(t *testing.T) {
		e.t = t
		e.x.Mu.Lock()
		e.x.Snaps.Cheat = func(l map[string]*rules.ReserveLeaf, _ *[]rules.ReserveAsset) { alice(l).Vaults[0].State += 1_000 }
		e.x.Mu.Unlock()
		snap(t)
		e.x.Mu.Lock()
		e.x.Snaps.Cheat = nil
		e.x.Mu.Unlock()
		c := check(t)
		// A later state may simply not have reached the wallet yet: checked again later, not a problem.
		expect(t, c, " vault", "skip", "doesn't have yet")
		if c.Bad != 0 {
			t.Fatalf("%+v", c.Items)
		}
	})
	t.Run("VaultLeftOut", func(t *testing.T) {
		e.t = t
		c := lie(t, func(l map[string]*rules.ReserveLeaf, _ *[]rules.ReserveAsset) { alice(l).Vaults = nil })
		expect(t, c, " vault", "bad", "Not counted")
	})
	t.Run("VaultOpenedAfterTheSnapshot", func(t *testing.T) {
		e.t = t
		// As if the wallet had never seen its vault open before this snapshot:
		// a vault left out then may simply have opened after it was taken.
		e.alice.Mu.Lock()
		e.alice.Res.SeenOpen = map[string]int{}
		e.alice.Mu.Unlock()
		e.x.Mu.Lock()
		e.x.Snaps.Cheat = func(l map[string]*rules.ReserveLeaf, a *[]rules.ReserveAsset) { alice(l).Vaults = nil; *a = (*a)[:0] }
		e.x.Mu.Unlock()
		snap(t)
		e.x.Mu.Lock()
		e.x.Snaps.Cheat = nil
		e.x.Mu.Unlock()
		c := check(t)
		expect(t, c, " vault", "skip", "Opened after the snapshot")
		expect(t, c, " vault's coins", "skip", "Opened after the snapshot")
		for _, it := range c.Items {
			if it.Result == "bad" && it.What != "Vault coins" { // the emptied list no longer covers Bob's side: that one is right
				t.Fatalf("%+v", c.Items)
			}
		}
	})
	t.Run("CoinsLeftOut", func(t *testing.T) {
		e.t = t

		c := lie(t, func(_ map[string]*rules.ReserveLeaf, a *[]rules.ReserveAsset) { *a = (*a)[:0] })
		expect(t, c, " vault's coins", "bad", "Not in the list")
		expect(t, c, "Vault coins", "bad", "hold less")
	})
	t.Run("AccountLeftOut", func(t *testing.T) {
		e.t = t
		c := lie(t, func(l map[string]*rules.ReserveLeaf, _ *[]rules.ReserveAsset) { delete(l, e.alice.Account) })
		expect(t, c, "Your entry", "ok", "counts you as owed nothing")
		expect(t, c, "Cash", "bad", "before the snapshot")
		expect(t, c, " vault", "bad", "Not counted")
	})
	t.Run("LowerTotalsOnThePage", func(t *testing.T) {
		e.t = t
		snap(t)
		e.x.Mu.Lock()
		p := &e.x.Snaps.Snaps[len(e.x.Snaps.Snaps)-1].Pub
		p.Sums[0]--
		p.Digest = hex.EncodeToString(p.CountDigest())
		e.x.Mu.Unlock()
		c := check(t)
		expect(t, c, "Your entry", "bad", "doesn't add up")
	})
	t.Run("PageDoesntMatchItsDigest", func(t *testing.T) {
		e.t = t
		snap(t)
		e.x.Mu.Lock()
		e.x.Snaps.Snaps[len(e.x.Snaps.Snaps)-1].Pub.Accounts++
		e.x.Mu.Unlock()
		expect(t, check(t), "The snapshot", "bad", "digest")
	})
	if evm {
		t.Run("RecordFromAnotherAddress", func(t *testing.T) {
			e.t = t
			snap(t)
			e.x.Mu.Lock()
			e.x.Snaps.Snaps[len(e.x.Snaps.Snaps)-1].Pub.Anchor.Tx = e.alice.EVM[chain].Vault.OpenTx
			e.x.Mu.Unlock()
			expect(t, check(t), "Record on ", "bad", "isn't from the exchange's own address")
		})
	}

	t.Run("HonestAgain", func(t *testing.T) {
		e.t = t
		snap(t)
		e.mine()
		c := check(t)
		if c.Bad != 0 || evm && c.Skipped != 0 {
			t.Fatalf("%+v", c.Items)
		}
	})

	t.Run("ProofOnlyForItsOwner", func(t *testing.T) {
		e.t = t
		e.x.Shared()
		defer func() {
			e.x.Mu.Lock()
			e.x.IsShared = false
			e.x.Mu.Unlock()
		}()
		var p rules.ReservesProofResp
		e.ok(e.alice.Call(talk.ReservesProof, rules.ReservesProofReq{Account: e.alice.Account, N: 0}, &p))
		if !p.Found || p.Leaf.Account != e.alice.Account {
			t.Fatalf("%+v", p)
		}
		e.refused(e.alice.Call(talk.ReservesProof, rules.ReservesProofReq{Account: e.bob.Account, N: 0}, &p), "isn't yours")
		r, err := http.Get(e.alice.Base + talk.ReservesPath)
		e.ok(err)
		r.Body.Close()
		if r.StatusCode != 200 {
			t.Fatalf("the public part needs no signature, got %d", r.StatusCode)
		}
	})

	t.Run("HourlyWhenSomethingChanged", func(t *testing.T) {
		e.t = t
		defer func(d time.Duration) { exchange.ReservesEvery = d }(exchange.ReservesEvery)
		exchange.ReservesEvery = time.Millisecond
		count := func() int { e.x.Mu.Lock(); defer e.x.Mu.Unlock(); return len(e.x.Snaps.Snaps) }
		n := count()
		time.Sleep(5 * time.Millisecond)
		e.x.Tick()
		if count() != n {
			t.Fatal("a snapshot with nothing changed")
		}
		e.cash(e.bob, e.x.Cash(e.bob.Account)+1)
		time.Sleep(5 * time.Millisecond)
		e.x.Tick()
		if count() != n+1 {
			t.Fatal("no snapshot after a change")
		}
		off := false
		_, err := e.x.ReservesSet(exchange.ReservesSetReq{On: &off})
		e.ok(err)
		e.cash(e.bob, e.x.Cash(e.bob.Account)+1)
		time.Sleep(5 * time.Millisecond)
		e.x.Tick()
		if count() != n+1 {
			t.Fatal("a snapshot while off")
		}
		_, err = e.x.ReservesSet(exchange.ReservesSetReq{On: &on})
		e.ok(err)
	})

	t.Run("SavedAndLoaded", func(t *testing.T) {
		e.t = t
		for i := 0; i < exchange.ReservesKeep+2; i++ {
			snap(t)
		}
		file := filepath.Join(t.TempDir(), "exchange.json")
		e.x.SaveTo(file)
		e.x.Mu.Lock()
		last := e.x.Snaps.Snaps[len(e.x.Snaps.Snaps)-1].Pub
		kept := len(e.x.Snaps.Snaps)
		seq := e.x.CashSeq[e.alice.Account]
		e.x.Mu.Unlock()
		if kept != exchange.ReservesKeep {
			t.Fatalf("%d snapshots kept", kept)
		}
		x2, err := exchange.NewExchange(map[string]nodes.UTXOConfig{}, map[string]string{})
		e.ok(err)
		if ok, err := x2.Load(file); !ok || err != nil {
			t.Fatal(ok, err)
		}
		x2.Mu.Lock()
		got, n, s2 := x2.Snaps, len(x2.Snaps.Snaps), x2.CashSeq[e.alice.Account]
		x2.Mu.Unlock()
		if !got.On || got.Chain != rec || n != exchange.ReservesKeep || got.Snaps[n-1].Pub.Digest != last.Digest || s2 != seq {
			t.Fatalf("loaded %+v, %d snapshots, cash count %d (want %d)", got.On, n, s2, seq)
		}
		p, err := x2.ReservesProofFor(rules.ReservesProofReq{Account: e.alice.Account, N: last.N})
		e.ok(err)
		root, _ := last.CountRoot()
		leaf, _ := rules.ResLeaf(p.Leaf, last.Columns)
		if !p.Found || rules.ResVerify(leaf, p.Path, root) != nil {
			t.Fatalf("a proof from the loaded snapshot: %+v", p)
		}
	})
}
