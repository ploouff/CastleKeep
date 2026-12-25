//go:build !js

package main

// Proof of reserves (exchange_reserves.go): the sum tree by itself, then an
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
)

func TestReservesTree(t *testing.T) {
	cols := []string{"cash", "btc", "eth"}
	salt := func(b byte) []byte { s := make([]byte, 32); s[0] = b; return s }
	leaves := []ReserveLeaf{
		{Salt: salt(1), Account: "alice", CashSeq: 3, Cash: 12_345},
		{Salt: salt(2), Account: "bob", Vaults: []ReserveVault{{"btc", "v1", 4, 50_000_000}}},
		{Salt: salt(3), Account: "carol", CashSeq: 1, Cash: 100, Vaults: []ReserveVault{{"btc", "v2", 0, 1}, {"eth", "7", 2, 30}}},
		{Salt: salt(4), Account: "dave", CashSeq: 9},
		{Salt: salt(5), Account: "erin", Cash: 1, Vaults: []ReserveVault{{"eth", "q3", 1, 70}}},
	}
	var nodes []resNode
	for _, l := range leaves {
		n, err := resLeaf(l, cols)
		if err != nil {
			t.Fatal(err)
		}
		nodes = append(nodes, n)
	}
	levels, err := resTree(nodes, len(cols))
	if err != nil {
		t.Fatal(err)
	}
	root := levels[len(levels)-1][0]
	if want := []int64{12_446, 50_000_001, 100}; root.sums[0] != want[0] || root.sums[1] != want[1] || root.sums[2] != want[2] {
		t.Fatalf("totals %v, want %v", root.sums, want)
	}
	if len(levels[0]) != 8 {
		t.Fatalf("%d leaves after padding, want 8", len(levels[0]))
	}
	for i := range leaves {
		if err := resVerify(nodes[i], resPathOf(levels, i), root); err != nil {
			t.Fatalf("leaf %d: %v", i, err)
		}
	}

	path := resPathOf(levels, 2)
	refused := func(what string, err error, want string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: want an error with %q, got %v", what, want, err)
		}
	}
	// A changed entry no longer leads to the root.
	l := leaves[2]
	l.Vaults = []ReserveVault{{"btc", "v2", 0, 1}, {"eth", "7", 2, 29}}
	n, _ := resLeaf(l, cols)
	refused("a changed entry", resVerify(n, path, root), "doesn't")
	// A branch with a negative total can't hide what another owes.
	bad := append([]ReserveStep{}, path...)
	bad[0].Sums = []int64{-5, 0, 0}
	refused("a negative branch", resVerify(nodes[2], bad, root), "negative")
	// Another root.
	other := root
	other.sums = []int64{12_446, 50_000_000, 100}
	refused("other totals", resVerify(nodes[2], path, other), "doesn't add up")
	refused("an unknown chain", func() error {
		_, err := resLeaf(ReserveLeaf{Salt: salt(1), Vaults: []ReserveVault{{"ltc", "x", 0, 1}}}, cols)
		return err
	}(), "unknown chain")
	refused("a short salt", func() error { _, err := resLeaf(ReserveLeaf{Salt: []byte{1}}, cols); return err }(), "salt")
	refused("negative cash", func() error { _, err := resLeaf(ReserveLeaf{Salt: salt(1), Cash: -1}, cols); return err }(), "negative")

	// One leaf is its own root; no leaves gives the empty one.
	one, _ := resTree(nodes[:1], len(cols))
	if len(one) != 1 || resVerify(nodes[0], resPathOf(one, 0), one[0][0]) != nil {
		t.Fatal("a tree of one")
	}
	none, _ := resTree(nil, len(cols))
	if e := resEmpty(len(cols)); hex.EncodeToString(none[0][0].hash) != hex.EncodeToString(e.hash) {
		t.Fatal("an empty tree")
	}

	// The digest covers every figure on the page.
	s := ReservesSnap{N: 3, Time: "2026-12-08T10:00:00Z", Columns: cols, Root: hex.EncodeToString(root.hash), Sums: root.sums, Accounts: 5,
		Assets: []ReserveAsset{{Chain: "btc", Tx: strings.Repeat("ab", 32), Vout: 1, Sats: 60_000_000}, {Chain: "eth", Contract: "0xc0", ID: "7", Sats: 100}}}
	d := hex.EncodeToString(s.digest())
	for i, change := range []func(*ReservesSnap){
		func(s *ReservesSnap) { s.N++ },
		func(s *ReservesSnap) { s.Time = "2026-12-08T10:00:01Z" },
		func(s *ReservesSnap) { s.Sums = []int64{12_446, 50_000_001, 99} },
		func(s *ReservesSnap) { s.Accounts = 4 },
		func(s *ReservesSnap) { s.Assets = s.Assets[:1] },
		func(s *ReservesSnap) {
			s.Assets = []ReserveAsset{s.Assets[0], {Chain: "eth", Contract: "0xc0", ID: "8", Sats: 100}}
		},
	} {
		c := s
		change(&c)
		if hex.EncodeToString(c.digest()) == d {
			t.Fatalf("change %d left the digest the same", i)
		}
	}
	if data := anchorData(s.digest()); !strings.HasPrefix(data, "0x"+hex.EncodeToString([]byte(reservesTag))) || len(data) != 2+2*(len(reservesTag)+32) {
		t.Fatalf("record data %s", data)
	}
}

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
	e.ok(e.x.SetMaker(MakerSetReq{On: true, Levels: []int64{50}, USD: 1000}))
	_, err := e.alice.PlaceOrder(chain, "sell", quotePrice(e.price, 50, "buy")-1, 1_000_000)
	e.ok(err)
	e.mine()
	evm := isEVM(chain)
	on, rec := true, ""
	if evm {
		rec = chain
	}
	_, err = e.x.reservesSet(ReservesSetReq{On: &on, Chain: &rec})
	e.ok(err)

	check := func(t *testing.T) *ReservesCheck {
		t.Helper()
		e.alice.CheckReserves()
		v := e.alice.Reserves()
		if v.Check == nil || v.Err != "" || !v.On {
			t.Fatalf("no check: %+v", v)
		}
		return v.Check
	}
	find := func(t *testing.T, c *ReservesCheck, what string) ReserveItem {
		t.Helper()
		for _, it := range c.Items {
			if it.What == what || strings.HasPrefix(what, " ") && strings.HasSuffix(it.What, what) || strings.HasSuffix(what, " ") && strings.HasPrefix(it.What, what) {
				return it
			}
		}
		t.Fatalf("no %q in %+v", what, c.Items)
		return ReserveItem{}
	}
	expect := func(t *testing.T, c *ReservesCheck, what, result, note string) {
		t.Helper()
		if it := find(t, c, what); it.Result != result || !strings.Contains(it.Note, note) {
			t.Fatalf("%s: want %s with %q, got %+v\nall: %+v", what, result, note, it, c.Items)
		}
	}
	snap := func(t *testing.T) ReservesSnap {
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
		col := resCol(s.Columns, chain)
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
		r, err := http.Get(e.alice.base + reservesPath)
		e.ok(err)
		var pub ReservesResp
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

	lie := func(t *testing.T, how func(map[string]*ReserveLeaf, *[]ReserveAsset)) *ReservesCheck {
		t.Helper()
		e.x.mu.Lock()
		e.x.reserves.cheat = how
		e.x.mu.Unlock()
		defer func() {
			e.x.mu.Lock()
			e.x.reserves.cheat = nil
			e.x.mu.Unlock()
		}()
		snap(t)
		c := check(t)
		if c.Bad == 0 {
			t.Fatalf("the wallet found nothing wrong: %+v", c.Items)
		}
		return c
	}
	alice := func(l map[string]*ReserveLeaf) *ReserveLeaf { return l[e.alice.Account] }

	t.Run("LessCash", func(t *testing.T) {
		e.t = t
		c := lie(t, func(l map[string]*ReserveLeaf, _ *[]ReserveAsset) { alice(l).Cash /= 2 })
		expect(t, c, "Your entry", "ok", "leads to the published root") // a consistent tree: the lie is in the entry
		expect(t, c, "Cash", "bad", "but the exchange shows you")
	})
	t.Run("LessInTheVault", func(t *testing.T) {
		e.t = t
		c := lie(t, func(l map[string]*ReserveLeaf, _ *[]ReserveAsset) { alice(l).Vaults[0].User -= 1000 })
		expect(t, c, " vault", "bad", "but the state you signed gives you")
	})
	t.Run("AStateNotInTheWalletYet", func(t *testing.T) {
		e.t = t
		e.x.mu.Lock()
		e.x.reserves.cheat = func(l map[string]*ReserveLeaf, _ *[]ReserveAsset) { alice(l).Vaults[0].State += 1_000 }
		e.x.mu.Unlock()
		snap(t)
		e.x.mu.Lock()
		e.x.reserves.cheat = nil
		e.x.mu.Unlock()
		c := check(t)
		// A later state may simply not have reached the wallet yet: checked again later, not a problem.
		expect(t, c, " vault", "skip", "doesn't have yet")
		if c.Bad != 0 {
			t.Fatalf("%+v", c.Items)
		}
	})
	t.Run("VaultLeftOut", func(t *testing.T) {
		e.t = t
		c := lie(t, func(l map[string]*ReserveLeaf, _ *[]ReserveAsset) { alice(l).Vaults = nil })
		expect(t, c, " vault", "bad", "Not counted")
	})
	t.Run("VaultOpenedAfterTheSnapshot", func(t *testing.T) {
		e.t = t
		// As if the wallet had never seen its vault open before this snapshot:
		// a vault left out then may simply have opened after it was taken.
		e.alice.mu.Lock()
		e.alice.res.seenOpen = map[string]int{}
		e.alice.mu.Unlock()
		e.x.mu.Lock()
		e.x.reserves.cheat = func(l map[string]*ReserveLeaf, a *[]ReserveAsset) { alice(l).Vaults = nil; *a = (*a)[:0] }
		e.x.mu.Unlock()
		snap(t)
		e.x.mu.Lock()
		e.x.reserves.cheat = nil
		e.x.mu.Unlock()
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

		c := lie(t, func(_ map[string]*ReserveLeaf, a *[]ReserveAsset) { *a = (*a)[:0] })
		expect(t, c, " vault's coins", "bad", "Not in the list")
		expect(t, c, "Vault coins", "bad", "hold less")
	})
	t.Run("AccountLeftOut", func(t *testing.T) {
		e.t = t
		c := lie(t, func(l map[string]*ReserveLeaf, _ *[]ReserveAsset) { delete(l, e.alice.Account) })
		expect(t, c, "Your entry", "ok", "counts you as owed nothing")
		expect(t, c, "Cash", "bad", "before the snapshot")
		expect(t, c, " vault", "bad", "Not counted")
	})
	t.Run("LowerTotalsOnThePage", func(t *testing.T) {
		e.t = t
		snap(t)
		e.x.mu.Lock()
		p := &e.x.reserves.snaps[len(e.x.reserves.snaps)-1].Pub
		p.Sums[0]--
		p.Digest = hex.EncodeToString(p.digest())
		e.x.mu.Unlock()
		c := check(t)
		expect(t, c, "Your entry", "bad", "doesn't add up")
	})
	t.Run("PageDoesntMatchItsDigest", func(t *testing.T) {
		e.t = t
		snap(t)
		e.x.mu.Lock()
		e.x.reserves.snaps[len(e.x.reserves.snaps)-1].Pub.Accounts++
		e.x.mu.Unlock()
		expect(t, check(t), "The snapshot", "bad", "digest")
	})
	if evm {
		t.Run("RecordFromAnotherAddress", func(t *testing.T) {
			e.t = t
			snap(t)
			e.x.mu.Lock()
			e.x.reserves.snaps[len(e.x.reserves.snaps)-1].Pub.Anchor.Tx = e.alice.evm[chain].vault.openTx
			e.x.mu.Unlock()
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
			e.x.mu.Lock()
			e.x.shared = false
			e.x.mu.Unlock()
		}()
		var p ReservesProofResp
		e.ok(e.alice.call(reservesProof, ReservesProofReq{e.alice.Account, 0}, &p))
		if !p.Found || p.Leaf.Account != e.alice.Account {
			t.Fatalf("%+v", p)
		}
		e.refused(e.alice.call(reservesProof, ReservesProofReq{e.bob.Account, 0}, &p), "isn't yours")
		r, err := http.Get(e.alice.base + reservesPath)
		e.ok(err)
		r.Body.Close()
		if r.StatusCode != 200 {
			t.Fatalf("the public part needs no signature, got %d", r.StatusCode)
		}
	})

	t.Run("HourlyWhenSomethingChanged", func(t *testing.T) {
		e.t = t
		defer func(d time.Duration) { reservesEvery = d }(reservesEvery)
		reservesEvery = time.Millisecond
		count := func() int { e.x.mu.Lock(); defer e.x.mu.Unlock(); return len(e.x.reserves.snaps) }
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
		_, err := e.x.reservesSet(ReservesSetReq{On: &off})
		e.ok(err)
		e.cash(e.bob, e.x.Cash(e.bob.Account)+1)
		time.Sleep(5 * time.Millisecond)
		e.x.Tick()
		if count() != n+1 {
			t.Fatal("a snapshot while off")
		}
		_, err = e.x.reservesSet(ReservesSetReq{On: &on})
		e.ok(err)
	})

	t.Run("SavedAndLoaded", func(t *testing.T) {
		e.t = t
		for i := 0; i < reservesKeep+2; i++ {
			snap(t)
		}
		file := filepath.Join(t.TempDir(), "exchange.json")
		e.x.SaveTo(file)
		e.x.mu.Lock()
		last := e.x.reserves.snaps[len(e.x.reserves.snaps)-1].Pub
		kept := len(e.x.reserves.snaps)
		seq := e.x.cashSeq[e.alice.Account]
		e.x.mu.Unlock()
		if kept != reservesKeep {
			t.Fatalf("%d snapshots kept", kept)
		}
		x2, err := NewExchange(map[string]UTXOConfig{}, map[string]string{})
		e.ok(err)
		if ok, err := x2.Load(file); !ok || err != nil {
			t.Fatal(ok, err)
		}
		x2.mu.Lock()
		got, n, s2 := x2.reserves, len(x2.reserves.snaps), x2.cashSeq[e.alice.Account]
		x2.mu.Unlock()
		if !got.On || got.Chain != rec || n != reservesKeep || got.snaps[n-1].Pub.Digest != last.Digest || s2 != seq {
			t.Fatalf("loaded %+v, %d snapshots, cash count %d (want %d)", got.On, n, s2, seq)
		}
		p, err := x2.reservesProofFor(ReservesProofReq{e.alice.Account, last.N})
		e.ok(err)
		root, _ := last.root()
		leaf, _ := resLeaf(p.Leaf, last.Columns)
		if !p.Found || resVerify(leaf, p.Path, root) != nil {
			t.Fatalf("a proof from the loaded snapshot: %+v", p)
		}
	})
}

// The first snapshot comes within a minute of someone having something,
// not an hour after the exchange's first look found no one.
func TestReservesFirstSnapshot(t *testing.T) {
	x, err := NewExchange(map[string]UTXOConfig{}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	x.DefaultReserves()
	start := time.Now()
	x.mu.Lock()
	defer x.mu.Unlock()
	if !x.reserves.On || x.reserves.Chain != "" {
		t.Fatalf("default with no EVM chain: %+v", x.reserves)
	}
	x.reservesTick(start)
	if len(x.reserves.snaps) != 0 {
		t.Fatal("a snapshot with no one in it")
	}
	x.cashMove("alice-1", 500)
	x.reservesTick(start.Add(30 * time.Second))
	if len(x.reserves.snaps) != 0 {
		t.Fatal("looked again before a minute")
	}
	x.reservesTick(start.Add(61 * time.Second))
	if len(x.reserves.snaps) != 1 || x.reserves.snaps[0].Pub.Sums[0] != 500 || x.reserves.snaps[0].Pub.Anchor != nil {
		t.Fatalf("snapshots %d", len(x.reserves.snaps))
	}
	// After that, once an hour at most.
	x.cashMove("alice-1", 1)
	x.reservesTick(start.Add(10 * time.Minute))
	if len(x.reserves.snaps) != 1 {
		t.Fatal("a second snapshot within the hour")
	}
}
