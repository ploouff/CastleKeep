//go:build !js

package exchange

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/health"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"
)

// TestHealth checks the admin page's activity counts and health warnings.
func TestHealth(t *testing.T) {
	x, err := NewExchange(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	x.Chains["btc"] = &XChain{Purse: &nodes.Purse{ID: "btc"}, XCoin: XCoin{Price: basics.Dollars(60000), Mode: "honest"}}

	// Trades and wallets, today and on an older day.
	x.Mu.Lock()
	x.candleTrade("btc", 10_000_000) // 0.1 BTC at $60,000
	x.candleTrade("btc", -5_000_000)
	delete(x.Chains, "btc") // a stand-in without a node can't be saved
	old := x.statsFor(time.Now().Add(-3 * 24 * time.Hour))
	old.Trades["btc"], old.Cents["btc"], old.Active = 2, 100, []string{"carol"}
	ancient := time.Now().Add(-40 * 24 * time.Hour)
	x.stats[statsDay(ancient)] = &dayStats{Active: []string{"dan"}}
	x.Mu.Unlock()
	x.noteActive("alice-1")
	x.noteActive("alice-1")
	x.noteActive("bob-2")
	x.noteActive("")

	x.Mu.Lock()
	x.statsTrim(time.Now())
	s := x.statsView(time.Now())
	x.Mu.Unlock()
	file := filepath.Join(t.TempDir(), "exchange.json")
	x.SaveTo(file)
	today := s.Days[0]
	if today.Trades != 2 || today.Cents != basics.OrderCost(15_000_000, basics.Dollars(60000)) || today.Active != 2 || len(today.Coins) != 1 || today.Coins[0].Sats != 15_000_000 {
		t.Fatalf("today: %+v", today)
	}
	if s.ActiveWeek != 3 || s.TradesWeek != 4 || len(s.Days) != 14 || s.Days[3].Trades != 2 {
		t.Fatalf("the week: %+v", s)
	}
	if _, kept := x.stats[statsDay(ancient)]; kept {
		t.Fatal("a day older than statsKeep was kept")
	}

	// Saved with the exchange.
	x2, _ := NewExchange(nil, nil)
	if ok, err := x2.Load(file); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if v := x2.statsView(time.Now()); v.Days[0].Trades != 2 || v.ActiveWeek != 3 {
		t.Fatalf("loaded: %+v", v.Days[0])
	}

	// Saved on a day with wallets but no trades yet (the counts are left out of
	// the file while empty): the first trade after loading must still count.
	quiet, _ := NewExchange(nil, nil)
	quiet.noteActive("alice-1")
	file = filepath.Join(t.TempDir(), "exchange.json")
	quiet.SaveTo(file)
	x3, _ := NewExchange(nil, nil)
	if ok, err := x3.Load(file); !ok || err != nil {
		t.Fatal(ok, err)
	}
	x3.Chains["btc"] = &XChain{Purse: &nodes.Purse{ID: "btc"}, XCoin: XCoin{Price: basics.Dollars(60000), Mode: "honest"}}
	x3.Mu.Lock()
	x3.candleTrade("btc", 10_000_000)
	v3 := x3.statsView(time.Now())
	x3.Mu.Unlock()
	if v3.Days[0].Trades != 1 || v3.Days[0].Active != 1 {
		t.Fatalf("a trade after loading a day without trades: %+v", v3.Days[0])
	}

	// Health: what this computer says, and the warnings.
	h, err := x.healthView(talk.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	if h.Started == 0 || h.MemSelf == 0 || h.DiskTotal == 0 || h.DiskFree == 0 || h.Folder == "" {
		t.Fatalf("health: %+v", h)
	}
	now := time.Now()
	ws := basics.WarnTexts(health.ChainWarnings([]health.XChainHealth{
		{Chain: "btc", Height: 5, Since: now.Add(-2 * time.Hour).Unix(), Public: true},
		{Chain: "eth", Height: 9, Since: now.Add(-5 * time.Minute).Unix(), Public: true},
		{Chain: "ltc", Height: 9, Since: now.Add(-48 * time.Hour).Unix()}, // a private chain: blocks when mined
		{Chain: "pol", Err: "connection refused"},
		{Chain: "base", Height: 7, Looked: now.Add(-20 * time.Minute).Unix(), Public: true}, // stuck since the program started
		{Chain: "bnb", Height: 7, Looked: now.Add(-time.Minute).Unix(), Public: true},
	}, now))
	if len(ws) != 3 || !strings.Contains(ws[0], "No new Bitcoin block for 2 hours") || !strings.Contains(ws[1], "Can't reach the Polygon node") ||
		!strings.Contains(ws[2], "No new Base block for 20 minutes") {
		t.Fatalf("warnings: %q", ws)
	}
	x.Mu.Lock()
	x.Daily.Made = now.Add(-4 * 24 * time.Hour)
	x.Mu.Unlock()
	if h := x.healthNow(); !strings.Contains(strings.Join(h.Warnings, " | "), "newest daily copy of the exchange's file is 4 days old") {
		t.Fatalf("an old daily copy: %q", h.Warnings)
	}
}
