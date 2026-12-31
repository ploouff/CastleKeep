//go:build !js

package main

// Several watchtowers for one wallet (wallet_watchers.go).

import (
	http "castlekeep-console/nethttp"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// moreNow tells the other watchtowers what's new and waits for them.
func moreNow(w *Wallet) {
	for _, e := range w.everywhere() {
		for {
			w.mu.Lock()
			var runs []func()
			busy := false
			for _, m := range e.more {
				busy = busy || m.busy
				if run := e.moreAsk(m, time.Now(), true); run != nil {
					runs = append(runs, run)
				}
			}
			w.mu.Unlock()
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
	g.net.mine(1)
	g.look()
	return g
}

func (g *bhnGame) towerAt(t *testing.T, at string) (*Tower, insideOf) {
	t.Helper()
	tw, err := NewTower(map[string]UTXOConfig{"btc": btcConfig("")}, map[string]string{"btc": "practice"})
	if err != nil {
		t.Fatal(err)
	}
	tw.chains["btc"].c.rpc.here = g.net
	return tw, insideOf{h: tw.Handler()}
}

// A second watchtower gets the penalties and nothing else, and catches the
// exchange with an old balance while the wallet and the first one are off.
func TestSecondWatchtower(t *testing.T) {
	g := practiceWallet(t)
	mainT, mainAt := g.towerAt(t, "http://main")
	g.w.towerHere = mainAt
	if err := g.w.UseTower("http://main"); err != nil {
		t.Fatal(err)
	}
	other, at := g.towerAt(t, "http://other")
	if err := g.w.addWatcher("http://other", at); err != nil {
		t.Fatal(err)
	}
	for _, again := range []string{"http://other", "http://main"} {
		if err := g.w.addWatcher(again, at); err == nil {
			t.Fatalf("%s was added twice", again)
		}
	}
	g.mustOrder(t, "sell", 600_000)
	if err := g.w.Capacity("btc", 20_000_000); err != nil {
		t.Fatal(err)
	}
	g.net.mine(1)
	g.look()
	g.w.tick()
	g.mustOrder(t, "buy", 5_000_000)
	g.mustOrder(t, "buy", 100_000)
	moreNow(g.w)
	l := g.mine().latest()
	if l.UserSats <= g.mine().gen().userDep {
		t.Fatal("the test needs a balance above the deposit")
	}
	first, second := mainT.wallets[g.w.Account], other.wallets[g.w.Account]
	if first == nil || second == nil || first.TokenHash == second.TokenHash {
		t.Fatal("each watchtower has a token of its own")
	}
	published := func(tw *towerWallet) (n int) {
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
	v := g.w.watchersView()
	if len(v.List) != 2 || !v.List[0].Main || v.List[1].Main || !v.List[1].OK || v.List[1].Vaults != 1 || v.List[1].Ready != len(g.mine().states)-2 { // (nothing to take in #0)
		t.Fatalf("the page's list: %+v", v.List)
	}

	// The exchange publishes the balance before the last one; only the second
	// watchtower is on.
	x := g.theirs()
	s := x.states[len(x.states)-2]
	n := x.gens[s.Gen]
	p := x.def.statePath(n)
	if !pushIn(g.net, x.def.signedExit(n)) {
		t.Fatal("no exit")
	}
	g.net.mine(1)
	other.Tick()
	if !pushIn(g.net, p.both(s.etx, s.userSigE, p.sign(s.etx, x.key))) {
		t.Fatal("the old balance wasn't taken")
	}
	g.net.mine(1)
	other.Tick()
	if !towerSaid(other, g.w.Account, "Sent the penalty sweep") {
		t.Fatalf("the second watchtower did nothing: %v", second.Events)
	}
	g.net.mine(1)
	g.w.tick()
	if got := g.mine().sweepKind; got != "penalty" {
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
	if err := g.w.addWatcher("http://other", flaky); err != nil {
		t.Fatal(err)
	}
	g.mustOrder(t, "sell", 600_000)
	g.mustOrder(t, "sell", 500_000)
	moreNow(g.w)
	if v := g.w.watchersView().List; len(v) != 1 || v[0].OK || v[0].Note == "" {
		t.Fatalf("the page's list: %+v", v)
	}
	off = false
	moreNow(g.w)
	if n := len(other.wallets[g.w.Account].UTXO["btc/"+g.mine().id].Breaches); n != 1 { // (#1; in #0 the exchange had nothing)
		t.Fatalf("it has %d penalties, not 1", n)
	}

	file := filepath.Join(t.TempDir(), "wallet.json")
	g.w.SaveTo(file)
	w2, err := NewWallet("http://exchange", map[string]UTXOConfig{"btc": btcConfig("")}, map[string]string{"btc": "practice"})
	if err != nil {
		t.Fatal(err)
	}
	w2.chains["btc"].c.rpc.here = g.net
	w2.exchHere = g.w.exchHere
	if _, err := w2.Load(file); err != nil {
		t.Fatal(err)
	}
	if len(w2.more) != 1 || w2.more[0].URL != "http://other" || w2.more[0].Token != g.w.more[0].Token {
		t.Fatalf("the saved wallet has other watchtowers: %+v", w2.more)
	}

	if err := g.w.RemoveWatcher("http://other"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 500; i++ {
		other.mu.Lock()
		n := len(other.wallets)
		other.mu.Unlock()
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
	towers, on := map[string]*Tower{}, map[string]bool{"a": true, "b": true}
	g.w.towerHere = askerFor(func(q *http.Request) (*http.Response, error) {
		name := q.URL.Host
		if towers[name] == nil {
			towers[name], _ = g.towerAt(t, name)
		}
		if !on[name] {
			return insideOf{h: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) })}.Do(q)
		}
		return insideOf{h: towers[name].Handler()}.Do(q)
	})
	knows := func(name string) bool { return towers[name] != nil && towers[name].wallets[g.w.Account] != nil }
	use := func(name string) error {
		err := g.w.UseTower("http://" + name)
		g.w.mu.Lock()
		g.w.towerSend(true)
		g.w.mu.Unlock()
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
	g.net.mine(1)
	g.w.tick()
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
	if !g.w.watchedBy(srv.URL) || !g.w.watchedBy(srv.URL+"/tower") || g.w.watchedBy("https://example.com") {
		t.Fatal("watchedBy")
	}
}
