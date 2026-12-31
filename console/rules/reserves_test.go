//go:build !js

package rules

import (
	"encoding/hex"
	"strings"
	"testing"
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
	var nodes []ResNode
	for _, l := range leaves {
		n, err := ResLeaf(l, cols)
		if err != nil {
			t.Fatal(err)
		}
		nodes = append(nodes, n)
	}
	levels, err := ResTree(nodes, len(cols))
	if err != nil {
		t.Fatal(err)
	}
	root := levels[len(levels)-1][0]
	if want := []int64{12_446, 50_000_001, 100}; root.Sums[0] != want[0] || root.Sums[1] != want[1] || root.Sums[2] != want[2] {
		t.Fatalf("totals %v, want %v", root.Sums, want)
	}
	if len(levels[0]) != 8 {
		t.Fatalf("%d leaves after padding, want 8", len(levels[0]))
	}
	for i := range leaves {
		if err := ResVerify(nodes[i], ResPathOf(levels, i), root); err != nil {
			t.Fatalf("leaf %d: %v", i, err)
		}
	}

	path := ResPathOf(levels, 2)
	refused := func(what string, err error, want string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: want an error with %q, got %v", what, want, err)
		}
	}
	// A changed entry no longer leads to the root.
	l := leaves[2]
	l.Vaults = []ReserveVault{{"btc", "v2", 0, 1}, {"eth", "7", 2, 29}}
	n, _ := ResLeaf(l, cols)
	refused("a changed entry", ResVerify(n, path, root), "doesn't")
	// A branch with a negative total can't hide what another owes.
	bad := append([]ReserveStep{}, path...)
	bad[0].Sums = []int64{-5, 0, 0}
	refused("a negative branch", ResVerify(nodes[2], bad, root), "negative")
	// Another root.
	other := root
	other.Sums = []int64{12_446, 50_000_000, 100}
	refused("other totals", ResVerify(nodes[2], path, other), "doesn't add up")
	refused("an unknown chain", func() error {
		_, err := ResLeaf(ReserveLeaf{Salt: salt(1), Vaults: []ReserveVault{{"ltc", "x", 0, 1}}}, cols)
		return err
	}(), "unknown chain")
	refused("a short salt", func() error { _, err := ResLeaf(ReserveLeaf{Salt: []byte{1}}, cols); return err }(), "salt")
	refused("negative cash", func() error { _, err := ResLeaf(ReserveLeaf{Salt: salt(1), Cash: -1}, cols); return err }(), "negative")

	// One leaf is its own root; no leaves gives the empty one.
	one, _ := ResTree(nodes[:1], len(cols))
	if len(one) != 1 || ResVerify(nodes[0], ResPathOf(one, 0), one[0][0]) != nil {
		t.Fatal("a tree of one")
	}
	none, _ := ResTree(nil, len(cols))
	if e := resEmpty(len(cols)); hex.EncodeToString(none[0][0].Hash) != hex.EncodeToString(e.Hash) {
		t.Fatal("an empty tree")
	}

	// The digest covers every figure on the page.
	s := ReservesSnap{N: 3, Time: "2026-12-08T10:00:00Z", Columns: cols, Root: hex.EncodeToString(root.Hash), Sums: root.Sums, Accounts: 5,
		Assets: []ReserveAsset{{Chain: "btc", Tx: strings.Repeat("ab", 32), Vout: 1, Sats: 60_000_000}, {Chain: "eth", Contract: "0xc0", ID: "7", Sats: 100}}}
	d := hex.EncodeToString(s.CountDigest())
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
		if hex.EncodeToString(c.CountDigest()) == d {
			t.Fatalf("change %d left the digest the same", i)
		}
	}
	if data := AnchorData(s.CountDigest()); !strings.HasPrefix(data, "0x"+hex.EncodeToString([]byte(reservesTag))) || len(data) != 2+2*(len(reservesTag)+32) {
		t.Fatalf("record data %s", data)
	}
}
