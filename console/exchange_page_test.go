//go:build !js

package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
	"castlekeep-console/watchtower"
)

// Several reads in one request say what each says on its own, and nobody
// reads another wallet's that way.
func TestPageReads(t *testing.T) {
	s := newSplit(t, "btc")
	s.x.Shared()
	s.open()
	s.ok(s.w.Order("btc", "sell", 10_000_000))
	id, err := s.w.PlaceOrder("btc", "sell", basics.Dollars(9_000_000), 10_000)
	s.ok(err)
	read := func(path string, req any) talk.PageRead {
		b, _ := json.Marshal(req)
		return talk.PageRead{Path: path, Body: b}
	}
	r, err := s.w.AskPage([]talk.PageRead{read("/v1/info", talk.InfoReq{Chain: "btc"}), read("/v1/cashbalance", talk.CashReq{Account: s.w.Account}),
		read("/v1/book", talk.BookReq{Chain: "btc", Account: s.w.Account}), read("/v1/info", talk.InfoReq{Chain: "nosuch"}), read(talk.MarketsPath, talk.Empty{})})
	s.ok(err)
	if len(r.Answers) != 5 || r.Again != talk.ReadCacheFor.Milliseconds() {
		t.Fatalf("%d answers, again in %d ms", len(r.Answers), r.Again)
	}
	var info, info2 talk.InfoResp
	var cash, cash2 talk.CashResp
	var book talk.BookResp
	s.ok(json.Unmarshal(r.Answers[0].Body, &info))
	s.ok(json.Unmarshal(r.Answers[1].Body, &cash))
	s.ok(json.Unmarshal(r.Answers[2].Body, &book))
	s.ok(s.w.Call("/v1/info", talk.InfoReq{Chain: "btc"}, &info2))
	s.ok(s.w.Call("/v1/cashbalance", talk.CashReq{Account: s.w.Account}, &cash2))
	if !reflect.DeepEqual(info, info2) || !reflect.DeepEqual(cash, cash2) || cash.CashCents == 0 || len(book.Mine) != 1 || book.Mine[0].ID != id {
		t.Fatalf("together: %+v %+v %+v\nalone: %+v %+v", info, cash, book.Mine, info2, cash2)
	}
	if !r.Answers[3].No || r.Answers[3].Body != nil || r.Answers[4].No {
		t.Fatalf("an unknown coin and the markets: %+v", r.Answers[3:])
	}

	mallory, err := wallet.NewWallet(s.w.Base, nil, nil)
	s.ok(err)
	mallory.SetName("mallory")
	for _, a := range []talk.PageRead{read("/v1/cashbalance", talk.CashReq{Account: s.w.Account}), read("/v1/book", talk.BookReq{Chain: "btc", Account: s.w.Account}),
		read("/v1/starter/info", talk.StarterInfoReq{Account: s.w.Account, Chain: "btc"})} {
		_, err := mallory.AskPage([]talk.PageRead{read("/v1/info", talk.InfoReq{Chain: "btc"}), a})
		expectRefused(t, err, "isn't yours")
	}
	_, err = mallory.AskPage([]talk.PageRead{read("/v1/cash", talk.CashReq{Account: mallory.Account})})
	expectRefused(t, err, "isn't something a page reads")
	expectRefused(t, mallory.Call(talk.PagePath, talk.PageReq{Account: s.w.Account}, &talk.PageResp{}), "isn't yours")
	_, err = mallory.AskPage(make([]talk.PageRead, talk.PageReadsN+1))
	expectRefused(t, err, "too much at once")

	// A request full of reads counts as several.
	lim := door.DefaultLimits()
	lim.PerAccount, lim.PerAccountBurst = 0.0001, 2+2
	s.x.SetLimits(lim)
	many := make([]talk.PageRead, 8)
	for i := range many {
		many[i] = read("/v1/info", talk.InfoReq{Chain: "btc"})
	}
	_, err = mallory.AskPage(many)
	s.ok(err)
	_, err = mallory.AskPage(many)
	expectRefused(t, err, "Too many requests from your wallet")
	s.x.SetLimits(door.DefaultLimits())
}

// Everyone's data together has a ceiling; small ones still fit then.
func TestTowerNearlyFull(t *testing.T) {
	tw, err := watchtower.NewTower(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tw.Shared()
	lim := door.DefaultLimits()
	lim.TowerAll, lim.BackupAll = 1<<20, 1<<20
	tw.SetLimits(lim)
	put := func(name string, n int) error {
		v := &talk.TowerUTXOVault{Chain: "btc", VaultID: name, Breaches: []*talk.TowerBreach{{Index: 1, StateTxid: strings.Repeat("0", 64), Sweep: strings.Repeat("0", n)}}}
		w := &watchtower.TowerWallet{UTXO: map[string]*talk.TowerUTXOVault{name: v}}
		err := tw.TowerRoom(nil, talk.TowerUpdate{UTXO: []*talk.TowerUTXOVault{v}})
		if err == nil {
			tw.Wallets[name] = w
		}
		return err
	}
	if err := put("a", 900<<10); err != nil {
		t.Fatal(err)
	}
	expectRefused(t, put("b", 600<<10), "nearly full")
	if err := put("c", 200<<10); err != nil {
		t.Fatal(err)
	}
	tw.KeptAt = time.Time{} // counted again
	expectRefused(t, put("b", 600<<10), "nearly full")
	back := func(name string, isNew bool, seq int64, n int) error {
		k, _ := wallet.NewBackupKey(name, testBackupPass)
		_, err := tw.BackupPut("", talk.BackupPutReq{ID: k.ID, Token: k.Token, New: isNew, Seq: seq, Nonce: []byte("n"), Data: make([]byte, n)})
		return err
	}
	for i, n := range []int{400, 400} {
		if err := back("alice", i == 0, int64(i+1), n<<10); err != nil {
			t.Fatal(err)
		}
	}
	if err := back("alice", false, 3, 400<<10); err != nil { // the oldest goes, so it still fits
		t.Fatal(err)
	}
	expectRefused(t, back("bob", true, 1, 400<<10), "nearly full")
	if err := back("bob", true, 1, 50<<10); err != nil {
		t.Fatal(err)
	}
}
