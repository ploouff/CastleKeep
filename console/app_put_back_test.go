//go:build !js

package main

// An exchange (and a watchtower) started from a daily copy of its file, as
// after a lost or damaged one (exchange/put_back.go). Test networks only.

import (
	"bytes"
	"encoding/base64"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/store"
	"castlekeep-console/talk"
	"castlekeep-console/watchtower"
)

// dailyCopy makes the exchange's daily copy now, as Tick does, and gives it.
func (e *finishEnv) dailyCopy() []byte {
	e.t.Helper()
	dir := filepath.Join(e.dir, store.DailyDir)
	os.RemoveAll(dir)
	e.x.Mu.Lock()
	e.x.Daily = store.DailyCopies{}
	e.x.Mu.Unlock()
	e.x.Tick()
	names := store.DailyNames(dir, "exchange")
	if len(names) != 1 || e.x.Daily.Err != "" {
		e.t.Fatalf("no daily copy: %v, %q", names, e.x.Daily.Err)
	}
	data, err := os.ReadFile(filepath.Join(dir, names[0]))
	e.ok(err)
	return data
}

// putBack does what SERVER.md says: the copy takes the file's place while the
// program is stopped. (Its changes file is left where it is.)
func (e *finishEnv) putBack(copy []byte) {
	e.t.Helper()
	e.ok(os.WriteFile(filepath.Join(e.dir, "exchange.json"), copy, 0o600))
	e.restartExchange()
}

func (e *finishEnv) xVault(chain string) *exchange.XVault {
	return e.x.Vaults[e.w.Chains[chain].Vault.ID]
}

// TestPutBack: nothing had changed since the copy, except that a limit order
// is cancelled. Trading goes on as soon as the wallet has been in touch.
func TestPutBack(t *testing.T) {
	e := newFinish(t)
	chains := []string{"btc", "ltc", third}
	e.ready(chains...)
	for _, c := range chains {
		e.ok(e.trade(c, "sell", 1_000_000))
	}
	id, err := e.w.PlaceOrder("btc", "sell", 2*e.price("btc"), 1_000_000)
	e.ok(err)
	copy := e.dailyCopy()
	e.putBack(copy)
	if v := e.xVault("btc"); !v.PutBack || e.x.PutBackAt == 0 {
		t.Fatal("the exchange doesn't know that it was put back")
	}
	if s := e.x.PutBackNote(); !strings.Contains(s, "3 open vaults still to hear from") {
		t.Fatalf("the admin page's line: %q", s)
	}
	e.refused(e.trade("btc", "sell", 1000), "put back from an older copy")
	e.refused(e.trade(third, "sell", 1000), "put back from an older copy")
	e.restartExchange() // it still knows after another restart
	if v := e.xVault("btc"); !v.PutBack {
		t.Fatal("forgotten after a restart")
	}
	e.w.Tick()
	for _, c := range chains {
		share := e.agree(c)
		e.ok(e.trade(c, "sell", 1_000_000))
		e.ok(e.trade(c, "buy", 500_000))
		if got := e.agree(c); got != share-500_000 {
			t.Fatalf("%s: share %d after trading on, was %d", c, got, share)
		}
	}
	b, err := e.w.Book("btc")
	e.ok(err)
	for _, m := range b.Mine {
		if m.ID == id && (m.Status != "cancelled" || !strings.Contains(m.Note, "older copy")) {
			t.Fatalf("the limit order: %+v", m)
		}
	}
	if s := e.x.PutBackNote(); strings.Contains(s, "hear from") {
		t.Fatalf("the admin page's line: %q", s)
	}
	if again, err := e.w.PlaceOrder("btc", "sell", 2*e.price("btc"), 1_000_000); err != nil || again <= id+exchange.IdsSkipped {
		t.Fatalf("an order number that was used before: %v, %v", again, err)
	}
	if n := e.said("gave it your newest balance"); n != 0 {
		t.Fatal("the user was told, although nothing was missing")
	}
}

// TestPutBackBehind: trades after the copy was made.
func TestPutBackBehind(t *testing.T) {
	start := func(t *testing.T, hidden bool) (*finishEnv, []byte) {
		e := newFinish(t)
		if hidden {
			e.ok(e.w.OpenHidden("btc", oneCoin))
			e.mineAll()
			e.ok(e.w.Capacity("btc", oneCoin))
			e.mineAll()
			e.cashFor2("btc", 2*oneCoin)
		} else {
			e.ready("btc", third)
		}
		return e, e.dailyCopy()
	}
	for _, hidden := range []bool{false, true} {
		name := map[bool]string{false: "Taproot", true: "Hidden"}[hidden]
		t.Run(name+"Exit", func(t *testing.T) {
			e, copy := start(t, hidden)
			e.ok(e.w.Order("btc", "sell", 10_000_000))
			e.ok(e.w.Order("btc", "buy", 30_000_000))
			e.ok(e.w.Order("btc", "sell", 50_000_000))
			share, start := e.agree("btc"), e.w.Balance("btc")
			e.putBack(copy)
			e.ok(e.w.Exit("btc"))
			// The exchange looks first, and holds back: the state it knows was
			// replaced, and the wallet could take everything for it.
			e.ok(e.btc.Mine(1))
			e.x.Tick()
			if v := e.xVault("btc"); v.Published != nil {
				t.Fatalf("it published state #%d, from before its copy", v.Published.Index)
			}
			e.w.Tick() // sees the exit, and shows what it has
			e.w.Tick()
			if v := e.xVault("btc"); v.PutBack || v.Latest().Index != e.w.Chains["btc"].Vault.Latest().Index {
				t.Fatalf("the exchange is still at state #%d", v.Latest().Index)
			}
			if n := e.said("put back from an older copy"); n != 1 {
				t.Fatalf("told the user %d times", n)
			}
			for i := 0; i < 12; i++ {
				e.mineAll()
			}
			v, xv := e.w.Chains["btc"].Vault, e.xVault("btc")
			if v.Published != v.Latest() || xv.SweepKind == "penalty" || xv.SweepKind == "" && v.PublishedBy == "exchange" {
				t.Fatalf("published #%d by %q, the exchange's share: %q", v.Published.Index, v.PublishedBy, xv.SweepKind)
			}
			if d := e.w.Balance("btc") - start - share; d > 0 || d < -6*nodes.TxFee {
				t.Fatalf("the wallet got %d, not its share of %d", e.w.Balance("btc")-start, share)
			}
		})
		t.Run(name+"Settle", func(t *testing.T) {
			e, copy := start(t, hidden)
			for i := 0; i < 6; i++ { // (more than the wallet's file keeps signatures for)
				e.ok(e.w.Order("btc", "sell", 10_000_000))
			}
			share, start := e.agree("btc"), e.w.Balance("btc")
			e.restartWallet()
			e.putBack(copy)
			e.w.Tick()
			e.w.Tick()
			if got := e.xVault("btc").Latest().UserSats; got != share {
				t.Fatalf("the exchange has %d for the user, not %d", got, share)
			}
			e.refused(e.w.Order("btc", "sell", 1000), "can't trade in this vault any more")
			if _, err := e.w.PlaceOrder("btc", "sell", 2*e.price("btc"), 1_000_000); err == nil || !strings.Contains(err.Error(), "can't trade in this vault any more") {
				t.Fatalf("a limit order: %v", err)
			}
			e.refused(e.w.Capacity("btc", oneCoin), "can't trade in this vault any more")
			before := e.ownCoins("btc")
			e.ok(e.w.Settle("btc"))
			e.mineAll()
			e.mineAll()
			if d := e.w.Balance("btc") - start - share; d > 0 || d < -6*nodes.TxFee {
				t.Fatalf("the wallet got %d, not its share of %d", e.w.Balance("btc")-start, share)
			}
			if d := e.ownCoins("btc") - before; d < oneCoin+50_000_000 {
				t.Fatalf("the exchange got %d back", d)
			}
			// And all over again.
			if hidden {
				e.ok(e.w.OpenHidden("btc", oneCoin))
			} else {
				e.ok(e.w.Open("btc", oneCoin))
			}
			e.mineAll()
			e.ok(e.w.Order("btc", "sell", 1_000_000))
			e.agree("btc")
		})
	}
	t.Run("Capacity", func(t *testing.T) {
		e := newFinish(t)
		e.ok(e.w.Open("btc", oneCoin))
		e.mineAll()
		e.cashFor2("btc", 2*oneCoin)
		e.ok(e.w.Order("btc", "sell", 10_000_000))
		copy := e.dailyCopy()
		e.ok(e.w.Order("btc", "sell", 10_000_000))
		e.ok(e.w.Capacity("btc", oneCoin))
		e.mineAll()
		e.mineAll()
		e.ok(e.w.Order("btc", "buy", 50_000_000))
		share, start := e.agree("btc"), e.w.Balance("btc")
		e.putBack(copy)
		e.w.Tick()
		e.w.Tick()
		if v := e.xVault("btc"); len(v.Gens) != 2 || v.Latest().UserSats != share {
			t.Fatalf("%d deposits, %d for the user", len(v.Gens), v.Latest().UserSats)
		}
		e.ok(e.w.Settle("btc"))
		e.mineAll()
		if d := e.w.Balance("btc") - start - share; d > 0 || d < -6*nodes.TxFee {
			t.Fatalf("the wallet got %d, not its share of %d", e.w.Balance("btc")-start, share)
		}
	})
	t.Run("SettledSince", func(t *testing.T) {
		e, copy := start(t, false)
		e.ok(e.w.Order("btc", "sell", 10_000_000))
		e.ok(e.w.Settle("btc"))
		e.mineAll()
		e.putBack(copy)
		e.w.ShowNow.Store(true)
		e.w.Tick()
		e.mineAll()
		if v := e.x.Vaults[e.w.Chains["btc"].Vault.ID]; v.Closed != "settled" || !v.Regained {
			t.Fatalf("closed %q, its coins back: %v", v.Closed, v.Regained)
		}
	})
	t.Run("Silent", func(t *testing.T) { // a wallet that never says anything
		e, copy := start(t, false)
		e.putBack(copy)
		e.ok(e.w.Exit("btc"))
		half := int(e.xVault("btc").Def.Delay / 2)
		for i := 0; i < half-1; i++ {
			e.ok(e.btc.Mine(1))
		}
		e.x.Tick()
		if v := e.xVault("btc"); v.Published != nil {
			t.Fatal("it didn't wait half the window")
		}
		e.ok(e.btc.Mine(1))
		e.x.Tick()
		if v := e.xVault("btc"); v.Published == nil {
			t.Fatal("it never published what it knows")
		}
	})
	t.Run("EVMRestarted", func(t *testing.T) { // the wallet too, in the meantime
		e, copy := start(t, false)
		for i := 0; i < 3; i++ {
			e.ok(e.trade(third, "sell", 1_000_000))
		}
		share := e.agree(third)
		e.putBack(copy)
		e.restartWallet()
		for i := 0; i < 3; i++ {
			e.w.Tick()
		}
		if got := e.agree(third); got != share {
			t.Fatalf("share %d, was %d", got, share)
		}
		e.ok(e.trade(third, "sell", 1_000_000))
	})
	t.Run("EVM", func(t *testing.T) {
		e, copy := start(t, false)
		for i := 0; i < 6; i++ {
			e.ok(e.trade(third, "sell", 1_000_000))
		}
		share := e.agree(third)
		e.putBack(copy)
		e.w.Tick()
		e.w.Tick()
		if got := e.agree(third); got != share {
			t.Fatalf("share %d, was %d", got, share)
		}
		e.ok(e.trade(third, "sell", 1_000_000)) // it goes on there
		if got := e.agree(third); got != share-1_000_000 {
			t.Fatalf("share %d after one more trade", got)
		}
		e.ok(e.w.Settle(third))
	})
	t.Run("Quantum", func(t *testing.T) {
		e := newFinish(t)
		e.ok(e.w.EthOpen(third, oneCoin, true))
		e.mineAll()
		copy := e.dailyCopy()
		for i := 0; i < 3; i++ {
			e.ok(e.trade(third, "sell", 1_000_000))
		}
		key := e.w.EVM[third].Vault.Key()
		used := e.x.EVM[third].Vaults[key].PQ.Book.Next
		e.putBack(copy)
		if next := e.x.EVM[third].Vaults[key].PQ.Book.Next; next >= used {
			t.Fatalf("the copy isn't older: %d and %d", next, used)
		}
		if err := e.trade(third, "sell", 1000); err == nil {
			t.Fatal("it signed before it knew which keys were used")
		}
		e.w.Tick()
		if next := e.x.EVM[third].Vaults[key].PQ.Book.Next; next < used+exchange.PagesSkipped {
			t.Fatalf("it goes on at key %d after using %d", next, used)
		}
		e.ok(e.trade(third, "sell", 1_000_000))
		e.agree(third)
	})
}

// cashFor2 adds test cash until it's enough for sats of a coin.
func (e *finishEnv) cashFor2(chain string, sats int64) {
	e.t.Helper()
	for e.x.Cash(e.w.Account) < basics.OrderCost(sats, e.price(chain)) {
		_, err := e.w.AddCash()
		e.ok(err)
	}
}

// TestPutBackLies: what a wallet shows counts only if the exchange signed it.
func TestPutBackLies(t *testing.T) {
	e := newFinish(t)
	e.ready("btc", third)
	copy := e.dailyCopy()
	e.ok(e.trade("btc", "sell", 20_000_000))
	e.ok(e.trade("btc", "buy", 10_000_000))
	e.ok(e.trade(third, "sell", 2_000_000))
	e.ok(e.trade(third, "sell", 1_000_000))
	e.putBack(copy)
	v, xv := e.w.Chains["btc"].Vault, e.xVault("btc")
	from := xv.Latest().Index
	good := func() talk.ShowReq {
		r := rules.SaveVault(v.Def, v.Gens, v.States)
		return talk.ShowReq{Account: e.w.Account, Chain: "btc", VaultID: v.ID, Gens: r.Gens, States: r.States[from:]}
	}
	for _, c := range []struct {
		name string
		lie  func(r *talk.ShowReq)
	}{
		{"more for the user", func(r *talk.ShowReq) { l := &r.States[len(r.States)-1]; l.UserSats += 1000; l.ExchSats -= 1000 }},
		{"no signature of ours", func(r *talk.ShowReq) { r.States[len(r.States)-1].ExchSigU = nil }},
		{"none of the user's", func(r *talk.ShowReq) { r.States[len(r.States)-1].UserSigE = nil }},
		{"a state left out", func(r *talk.ShowReq) { r.States = append(r.States[:1:1], r.States[2:]...) }},
		{"nothing", func(r *talk.ShowReq) { r.States = nil }},
		{"another start", func(r *talk.ShowReq) { r.States[0].UserSats++ }},
		{"a deposit nobody made", func(r *talk.ShowReq) {
			g := r.Gens[len(r.Gens)-1]
			g.Amt, g.ExchDep = g.Amt+1000, g.ExchDep+1000
			r.Gens = append(r.Gens, g)
		}},
		{"negative numbers", func(r *talk.ShowReq) {
			l := &r.States[len(r.States)-1]
			l.UserSats, l.ExchSats = -1, l.UserSats+l.ExchSats+1
		}},
		{"a generation that isn't there", func(r *talk.ShowReq) { r.States[len(r.States)-1].Gen = 9 }},
	} {
		r := good()
		c.lie(&r)
		if err := e.w.Call("/v1/vault/show", r, &talk.ShowResp{}); err == nil || !strings.Contains(err.Error(), "doesn't check out") {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !xv.PutBack || xv.Latest().Index != from {
			t.Fatalf("%s: the exchange took it", c.name)
		}
	}
	ev := e.w.EVM[third].Vault
	xe := e.x.EVM[third].Vaults[ev.Key()]
	for name, lie := range map[string]func(l *talk.EthStateRec){
		"more":         func(l *talk.EthStateRec) { l.UserSats += 1000; l.ExchSats -= 1000 },
		"no signature": func(l *talk.EthStateRec) { l.ExchSig = nil },
		"not the user": func(l *talk.EthStateRec) { l.UserSig = l.ExchSig },
		"too much":     func(l *talk.EthStateRec) { l.ExchSats += basics.Unit },
	} {
		all := rules.EthStateRecs(ev.States[xe.Latest().Index:])
		lie(&all[len(all)-1])
		if err := e.w.Call("/v1/vault/show", talk.ShowReq{Account: e.w.Account, Chain: third, VaultID: ev.Key(), EVM: all}, &talk.ShowResp{}); err == nil || !xe.PutBack {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// The wallet never gives away its secret for a state that still counts.
	seen := ""
	h := e.line.h
	e.line.h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/vault/show" {
			b, _ := io.ReadAll(r.Body)
			seen += string(b)
			r.Body = io.NopCloser(bytes.NewReader(b))
		}
		h.ServeHTTP(w, r)
	})
	e.w.ShowNow.Store(true)
	e.w.Tick()
	if xv.PutBack || xe.PutBack {
		t.Fatal("the true ones weren't taken")
	}
	if s := v.Latest().USecret; seen == "" || strings.Contains(seen, base64.StdEncoding.EncodeToString(s)) || !strings.Contains(seen, base64.StdEncoding.EncodeToString(v.States[from].USecret)) {
		t.Fatal("the wallet sent the wrong secrets")
	}
	// Once it knows, nobody can show it anything.
	r := good()
	r.States[len(r.States)-1].UserSats += 1000
	var got talk.ShowResp
	e.ok(e.w.Call("/v1/vault/show", r, &got))
	if got.Took != 0 || xv.Latest().UserSats != v.Latest().UserSats {
		t.Fatal("it took a state it hadn't asked for")
	}
}

// TestPutBackTower: a watchtower started from its daily copy hears from the
// wallets by itself, and still punishes an old state from after the copy.
func TestPutBackTower(t *testing.T) {
	s := newSplit(t, "btc")
	tw, srv := s.withTower()
	dir := t.TempDir()
	file := filepath.Join(dir, "watchtower.json")
	tw.SaveTo(file)
	s.open()
	s.cashFor(oneCoin)
	s.w.Tick()
	tw.Mu.Lock()
	tw.Daily = store.DailyCopies{}
	tw.Mu.Unlock()
	tw.Tick()
	names := store.DailyNames(filepath.Join(dir, store.DailyDir), "watchtower")
	if len(names) != 1 || tw.Daily.Err != "" {
		t.Fatalf("no daily copy: %v, %q", names, tw.Daily.Err)
	}
	copy, err := os.ReadFile(filepath.Join(dir, store.DailyDir, names[0]))
	s.ok(err)
	s.ok(s.w.Order("btc", "sell", 50_000_000))
	s.ok(s.w.Order("btc", "buy", 50_000_000))

	s.ok(os.WriteFile(file, copy, 0o600))
	back, err := watchtower.NewTower(map[string]nodes.UTXOConfig{"btc": s.eng.Cfg}, map[string]string{"btc": s.eng.RPCAddr()})
	s.ok(err)
	if ok, err := back.Load(file); err != nil || !ok {
		t.Fatalf("the copy can't be opened: %v, %v", ok, err)
	}
	back.SaveTo(file)
	srv.Config.Handler = back.Handler()
	s.w.Mu.Lock()
	s.w.TowerAt = time.Time{} // the next round
	s.w.Mu.Unlock()
	s.w.Tick()
	s.w.Tick()
	st, err := back.Status(talk.TowerAuth{Wallet: s.w.Account, Token: s.w.TowerToken})
	s.ok(err)
	if len(st.Newest) == 0 || st.Newest[len(st.Newest)-1].Index != s.vault().Latest().Index {
		t.Fatalf("the watchtower is still at %+v, the wallet at #%d", st.Newest, s.vault().Latest().Index)
	}
	s.ok(s.w.Admin("btc", "malicious", 0))
	s.ok(s.w.Exit("btc"))
	for i := 0; i < 4; i++ { // the wallet is off from here on
		s.mineAway(back, 1)
	}
	if !towerSaid(back, s.w.Account, "enalty") {
		t.Fatal("no penalty sweep")
	}
}
