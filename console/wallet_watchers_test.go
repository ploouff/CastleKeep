//go:build !js

package main

// Several watchtowers for one wallet (wallet/watchers.go).

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	http "castlekeep-console/nethttp"
	"castlekeep-console/nodes"
	"castlekeep-console/wallet"
	"castlekeep-console/watchtower"
)

// moreNow tells the other watchtowers what's new and waits for them.
func moreNow(w *wallet.Wallet) {
	for _, e := range w.Everywhere() {
		for {
			w.Mu.Lock()
			var runs []func()
			busy := false
			for _, m := range e.More {
				busy = busy || m.Busy
				if run := e.MoreAsk(m, time.Now(), true); run != nil {
					runs = append(runs, run)
				}
			}
			w.Mu.Unlock()
			for _, run := range runs {
				run()
			}
			if !busy {
				break
			}
			time.Sleep(time.Millisecond)
		}
	}
}

// practiceWallet is a wallet with a vault on the practice chain, and what it
// takes to give it watchtowers.
func practiceWallet(t *testing.T) *bhnGame {
	g := quietGame(t, 'x', false)
	g.net.Mine(1)
	g.look()
	return g
}

func (g *bhnGame) towerAt(t *testing.T, at string) (*watchtower.Tower, insideOf) {
	t.Helper()
	tw, err := watchtower.NewTower(map[string]nodes.UTXOConfig{"btc": nodes.BTCConfig("")}, map[string]string{"btc": "practice"})
	if err != nil {
		t.Fatal(err)
	}
	tw.Chains["btc"].C.RPC.Here = g.net
	return tw, insideOf{h: tw.Handler()}
}

// A second watchtower gets the penalties and nothing else, and catches the
// exchange with an old balance while the wallet and the first one are off.
func TestSecondWatchtower(t *testing.T) {
	g := practiceWallet(t)
	mainT, mainAt := g.towerAt(t, "http://main")
	g.w.TowerHere = mainAt
	if err := g.w.UseTower("http://main"); err != nil {
		t.Fatal(err)
	}
	other, at := g.towerAt(t, "http://other")
	if err := g.w.AddTower("http://other", at); err != nil {
		t.Fatal(err)
	}
	for _, again := range []string{"http://other", "http://main"} {
		if err := g.w.AddTower(again, at); err == nil {
			t.Fatalf("%s was added twice", again)
		}
	}
	g.mustOrder(t, "sell", 600_000)
	if err := g.w.Capacity("btc", 20_000_000); err != nil {
		t.Fatal(err)
	}
	g.net.Mine(1)
	g.look()
	g.w.TickOne()
	g.mustOrder(t, "buy", 5_000_000)
	g.mustOrder(t, "buy", 100_000)
	moreNow(g.w)
	l := g.mine().Latest()
	if l.UserSats <= g.mine().Gen().UserDep {
		t.Fatal("the test needs a balance above the deposit")
	}
	first, second := mainT.Wallets[g.w.Account], other.Wallets[g.w.Account]
	if first == nil || second == nil || first.TokenHash == second.TokenHash {
		t.Fatal("each watchtower has a token of its own")
	}
	published := func(tw *watchtower.TowerWallet) (n int) {
		for _, v := range tw.UTXO {
			for _, x := range v.Gens {
				if x.Latest != "" {
					n++
				}
			}
		}
		return
	}
	if published(first) == 0 || published(second) != 0 {
		t.Fatalf("balances to publish: %d at the main one, %d at the other", published(first), published(second))
	}
	v := g.w.WatchersView()
	if len(v.List) != 2 || !v.List[0].Main || v.List[1].Main || !v.List[1].OK || v.List[1].Vaults != 1 || v.List[1].Ready != len(g.mine().States)-2 { // (nothing to take in #0)
		t.Fatalf("the page's list: %+v", v.List)
	}

	// The exchange publishes the balance before the last one; only the second
	// watchtower is on.
	x := g.theirs()
	s := x.States[len(x.States)-2]
	n := x.Gens[s.Gen]
	p := x.Def.StatePath(n)
	if !pushIn(g.net, x.Def.SignedExit(n)) {
		t.Fatal("no exit")
	}
	g.net.Mine(1)
	other.Tick()
	if !pushIn(g.net, p.Both(s.Etx, s.UserSigE, p.Sign(s.Etx, x.Key))) {
		t.Fatal("the old balance wasn't taken")
	}
	g.net.Mine(1)
	other.Tick()
	if !towerSaid(other, g.w.Account, "Sent the penalty sweep") {
		t.Fatalf("the second watchtower did nothing: %v", second.Events)
	}
	g.net.Mine(1)
	g.w.TickOne()
	if got := g.mine().SweepKind; got != "penalty" {
		t.Fatalf("the wallet didn't recognise the penalty: %q", got)
	}
}

// One that can't be reached never holds up a trade, and is told later; the
// list is kept in the wallet's file.
func TestWatchtowerThatIsOff(t *testing.T) {
	g := practiceWallet(t)
	other, at := g.towerAt(t, "http://other")
	off := true
	flaky := insideOf{h: http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if off {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		at.h.ServeHTTP(w, q)
	})}
	if err := g.w.AddTower("http://other", flaky); err != nil {
		t.Fatal(err)
	}
	g.mustOrder(t, "sell", 600_000)
	g.mustOrder(t, "sell", 500_000)
	moreNow(g.w)
	if v := g.w.WatchersView().List; len(v) != 1 || v[0].OK || v[0].Note == "" {
		t.Fatalf("the page's list: %+v", v)
	}
	off = false
	moreNow(g.w)
	if n := len(other.Wallets[g.w.Account].UTXO["btc/"+g.mine().ID].Breaches); n != 1 { // (#1; in #0 the exchange had nothing)
		t.Fatalf("it has %d penalties, not 1", n)
	}

	file := filepath.Join(t.TempDir(), "wallet.json")
	g.w.SaveTo(file)
	w2, err := wallet.NewWallet("http://exchange", map[string]nodes.UTXOConfig{"btc": nodes.BTCConfig("")}, map[string]string{"btc": "practice"})
	if err != nil {
		t.Fatal(err)
	}
	w2.Chains["btc"].C.RPC.Here = g.net
	w2.ExchHere = g.w.ExchHere
	if _, err := w2.Load(file); err != nil {
		t.Fatal(err)
	}
	if len(w2.More) != 1 || w2.More[0].URL != "http://other" || w2.More[0].Token != g.w.More[0].Token {
		t.Fatalf("the saved wallet has other watchtowers: %+v", w2.More)
	}

	if err := g.w.RemoveWatcher("http://other"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 500; i++ {
		other.Mu.Lock()
		n := len(other.Wallets)
		other.Mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("it was removed, but still knows the wallet")
}

// Another main watchtower: the one so far forgets the wallet first. If it can't
// be told, it stays, unless it has nothing that a later trade makes wrong.
func TestChangingTheMainWatchtower(t *testing.T) {
	g := practiceWallet(t)
	towers, on := map[string]*watchtower.Tower{}, map[string]bool{"a": true, "b": true}
	g.w.TowerHere = askerFor(func(q *http.Request) (*http.Response, error) {
		name := q.URL.Host
		if towers[name] == nil {
			towers[name], _ = g.towerAt(t, name)
		}
		if !on[name] {
			return insideOf{h: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) })}.Do(q)
		}
		return insideOf{h: towers[name].Handler()}.Do(q)
	})
	knows := func(name string) bool { return towers[name] != nil && towers[name].Wallets[g.w.Account] != nil }
	use := func(name string) error {
		err := g.w.UseTower("http://" + name)
		g.w.Mu.Lock()
		g.w.TowerSend(true)
		g.w.Mu.Unlock()
		return err
	}
	if err := use("a"); err != nil || !knows("a") {
		t.Fatal(err, "the first one")
	}
	if err := use("b"); err != nil || knows("a") || !knows("b") {
		t.Fatal(err, "the second one, in place of the first")
	}
	g.mustOrder(t, "sell", 600_000)
	on["b"] = false
	if err := use("a"); err != nil || g.w.TowerURL() != "http://a" {
		t.Fatalf("it had nothing to publish, so it could be left: %v", err)
	}
	if err := g.w.Capacity("btc", 20_000_000); err != nil {
		t.Fatal(err)
	}
	g.net.Mine(1)
	g.w.TickOne()
	g.mustOrder(t, "buy", 5_000_000)
	on["a"], on["b"] = false, true
	if err := use("b"); err == nil || g.w.TowerURL() != "http://a" {
		t.Fatalf("it could still publish the newest balance, so it can't be left like that: %v", err)
	}
	on["a"] = true
	if err := use("b"); err != nil || knows("a") || !knows("b") {
		t.Fatal(err, "it's back, so it can")
	}
}

type askerFor func(*http.Request) (*http.Response, error)

func (f askerFor) Do(q *http.Request) (*http.Response, error) { return f(q) }

// Only a real watchtower at a safe address is taken.
func TestAddWatcherAddress(t *testing.T) {
	g := practiceWallet(t)
	tw, _ := g.towerAt(t, "")
	srv := httptest.NewServer(http.StripPrefix("/tower", tw.Handler()))
	defer srv.Close()
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("hello")) }))
	defer web.Close()
	for at, want := range map[string]string{
		"":                              "web address",
		"http://user:pw@127.0.0.1:9400": "web address",
		"http://127.0.0.1:9400/?a=b":    "web address",
		"http://192.168.1.5:9400":       "https://",
		"javascript:alert(1)":           "web address",
		web.URL:                         "No watchtower answers",
	} {
		if err := g.w.AddWatcher(at); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", at, err)
		}
	}
	if err := g.w.AddWatcher(srv.URL + "/"); err != nil { // a server's address: its watchtower is under /tower
		t.Fatal(err)
	}
	if got := g.w.Watchers(); len(got) != 1 || got[0] != srv.URL+"/tower" {
		t.Fatal(got)
	}
	if !g.w.WatchedBy(srv.URL) || !g.w.WatchedBy(srv.URL+"/tower") || g.w.WatchedBy("https://example.com") {
		t.Fatal("watchedBy")
	}
}
