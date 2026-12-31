//go:build !js

package main

// An exchange (and a watchtower) started from a daily copy of its file, as
// after a lost or damaged one (app_put_back.go). Test networks only.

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
)

// dailyCopy makes the exchange's daily copy now, as Tick does, and gives it.
func (e *finishEnv) dailyCopy() []byte {
	e.t.Helper()
	dir := filepath.Join(e.dir, dailyDir)
	os.RemoveAll(dir)
	e.x.mu.Lock()
	e.x.daily = dailyCopies{}
	e.x.mu.Unlock()
	e.x.Tick()
	names := dailyNames(dir, "exchange")
	if len(names) != 1 || e.x.daily.err != "" {
		e.t.Fatalf("no daily copy: %v, %q", names, e.x.daily.err)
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

func (e *finishEnv) xVault(chain string) *xVault { return e.x.vaults[e.w.chains[chain].vault.id] }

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
	if v := e.xVault("btc"); !v.putBack || e.x.putBackAt == 0 {
		t.Fatal("the exchange doesn't know that it was put back")
	}
	if s := e.x.putBackNote(); !strings.Contains(s, "3 open vaults still to hear from") {
		t.Fatalf("the admin page's line: %q", s)
	}
	e.refused(e.trade("btc", "sell", 1000), "put back from an older copy")
	e.refused(e.trade(third, "sell", 1000), "put back from an older copy")
	e.restartExchange() // it still knows after another restart
	if v := e.xVault("btc"); !v.putBack {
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
	if s := e.x.putBackNote(); strings.Contains(s, "hear from") {
		t.Fatalf("the admin page's line: %q", s)
	}
	if again, err := e.w.PlaceOrder("btc", "sell", 2*e.price("btc"), 1_000_000); err != nil || again <= id+idsSkipped {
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
			if v := e.xVault("btc"); v.published != nil {
				t.Fatalf("it published state #%d, from before its copy", v.published.Index)
			}
			e.w.Tick() // sees the exit, and shows what it has
			e.w.Tick()
			if v := e.xVault("btc"); v.putBack || v.latest().Index != e.w.chains["btc"].vault.latest().Index {
				t.Fatalf("the exchange is still at state #%d", v.latest().Index)
			}
			if n := e.said("put back from an older copy"); n != 1 {
				t.Fatalf("told the user %d times", n)
			}
			for i := 0; i < 12; i++ {
				e.mineAll()
			}
			v, xv := e.w.chains["btc"].vault, e.xVault("btc")
			if v.published != v.latest() || xv.sweepKind == "penalty" || xv.sweepKind == "" && v.publishedBy == "exchange" {
				t.Fatalf("published #%d by %q, the exchange's share: %q", v.published.Index, v.publishedBy, xv.sweepKind)
			}
			if d := e.w.Balance("btc") - start - share; d > 0 || d < -6*txFee {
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
			if got := e.xVault("btc").latest().UserSats; got != share {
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
			if d := e.w.Balance("btc") - start - share; d > 0 || d < -6*txFee {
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
		if v := e.xVault("btc"); len(v.gens) != 2 || v.latest().UserSats != share {
			t.Fatalf("%d deposits, %d for the user", len(v.gens), v.latest().UserSats)
		}
		e.ok(e.w.Settle("btc"))
		e.mineAll()
		if d := e.w.Balance("btc") - start - share; d > 0 || d < -6*txFee {
			t.Fatalf("the wallet got %d, not its share of %d", e.w.Balance("btc")-start, share)
		}
	})
	t.Run("SettledSince", func(t *testing.T) {
		e, copy := start(t, false)
		e.ok(e.w.Order("btc", "sell", 10_000_000))
		e.ok(e.w.Settle("btc"))
		e.mineAll()
		e.putBack(copy)
		e.w.showNow.Store(true)
		e.w.Tick()
		e.mineAll()
		if v := e.x.vaults[e.w.chains["btc"].vault.id]; v.closed != "settled" || !v.regained {
			t.Fatalf("closed %q, its coins back: %v", v.closed, v.regained)
		}
	})
	t.Run("Silent", func(t *testing.T) { // a wallet that never says anything
		e, copy := start(t, false)
		e.putBack(copy)
		e.ok(e.w.Exit("btc"))
		half := int(e.xVault("btc").def.delay / 2)
		for i := 0; i < half-1; i++ {
			e.ok(e.btc.Mine(1))
		}
		e.x.Tick()
		if v := e.xVault("btc"); v.published != nil {
			t.Fatal("it didn't wait half the window")
		}
		e.ok(e.btc.Mine(1))
		e.x.Tick()
		if v := e.xVault("btc"); v.published == nil {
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
		key := e.w.evm[third].vault.key()
		used := e.x.evm[third].vaults[key].pq.book.next
		e.putBack(copy)
		if next := e.x.evm[third].vaults[key].pq.book.next; next >= used {
			t.Fatalf("the copy isn't older: %d and %d", next, used)
		}
		if err := e.trade(third, "sell", 1000); err == nil {
			t.Fatal("it signed before it knew which keys were used")
		}
		e.w.Tick()
		if next := e.x.evm[third].vaults[key].pq.book.next; next < used+pagesSkipped {
			t.Fatalf("it goes on at key %d after using %d", next, used)
		}
		e.ok(e.trade(third, "sell", 1_000_000))
		e.agree(third)
	})
}

// cashFor2 adds test cash until it's enough for sats of a coin.
func (e *finishEnv) cashFor2(chain string, sats int64) {
	e.t.Helper()
	for e.x.Cash(e.w.Account) < orderCost(sats, e.price(chain)) {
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
	v, xv := e.w.chains["btc"].vault, e.xVault("btc")
	from := xv.latest().Index
	good := func() ShowReq {
		r := saveVault(v.def, v.gens, v.states)
		return ShowReq{Account: e.w.Account, Chain: "btc", VaultID: v.id, Gens: r.Gens, States: r.States[from:]}
	}
	for _, c := range []struct {
		name string
		lie  func(r *ShowReq)
	}{
		{"more for the user", func(r *ShowReq) { l := &r.States[len(r.States)-1]; l.UserSats += 1000; l.ExchSats -= 1000 }},
		{"no signature of ours", func(r *ShowReq) { r.States[len(r.States)-1].ExchSigU = nil }},
		{"none of the user's", func(r *ShowReq) { r.States[len(r.States)-1].UserSigE = nil }},
		{"a state left out", func(r *ShowReq) { r.States = append(r.States[:1:1], r.States[2:]...) }},
		{"nothing", func(r *ShowReq) { r.States = nil }},
		{"another start", func(r *ShowReq) { r.States[0].UserSats++ }},
		{"a deposit nobody made", func(r *ShowReq) {
			g := r.Gens[len(r.Gens)-1]
			g.Amt, g.ExchDep = g.Amt+1000, g.ExchDep+1000
			r.Gens = append(r.Gens, g)
		}},
		{"negative numbers", func(r *ShowReq) {
			l := &r.States[len(r.States)-1]
			l.UserSats, l.ExchSats = -1, l.UserSats+l.ExchSats+1
		}},
		{"a generation that isn't there", func(r *ShowReq) { r.States[len(r.States)-1].Gen = 9 }},
	} {
		r := good()
		c.lie(&r)
		if err := e.w.call("/v1/vault/show", r, &ShowResp{}); err == nil || !strings.Contains(err.Error(), "doesn't check out") {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !xv.putBack || xv.latest().Index != from {
			t.Fatalf("%s: the exchange took it", c.name)
		}
	}
	ev := e.w.evm[third].vault
	xe := e.x.evm[third].vaults[ev.key()]
	for name, lie := range map[string]func(l *ethStateRec){
		"more":         func(l *ethStateRec) { l.UserSats += 1000; l.ExchSats -= 1000 },
		"no signature": func(l *ethStateRec) { l.ExchSig = nil },
		"not the user": func(l *ethStateRec) { l.UserSig = l.ExchSig },
		"too much":     func(l *ethStateRec) { l.ExchSats += unit },
	} {
		all := ethStateRecs(ev.states[xe.latest().Index:])
		lie(&all[len(all)-1])
		if err := e.w.call("/v1/vault/show", ShowReq{Account: e.w.Account, Chain: third, VaultID: ev.key(), EVM: all}, &ShowResp{}); err == nil || !xe.putBack {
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
	e.w.showNow.Store(true)
	e.w.Tick()
	if xv.putBack || xe.putBack {
		t.Fatal("the true ones weren't taken")
	}
	if s := v.latest().uSecret; seen == "" || strings.Contains(seen, base64.StdEncoding.EncodeToString(s)) || !strings.Contains(seen, base64.StdEncoding.EncodeToString(v.states[from].uSecret)) {
		t.Fatal("the wallet sent the wrong secrets")
	}
	// Once it knows, nobody can show it anything.
	r := good()
	r.States[len(r.States)-1].UserSats += 1000
	var got ShowResp
	e.ok(e.w.call("/v1/vault/show", r, &got))
	if got.Took != 0 || xv.latest().UserSats != v.latest().UserSats {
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
	tw.mu.Lock()
	tw.daily = dailyCopies{}
	tw.mu.Unlock()
	tw.Tick()
	names := dailyNames(filepath.Join(dir, dailyDir), "watchtower")
	if len(names) != 1 || tw.daily.err != "" {
		t.Fatalf("no daily copy: %v, %q", names, tw.daily.err)
	}
	copy, err := os.ReadFile(filepath.Join(dir, dailyDir, names[0]))
	s.ok(err)
	s.ok(s.w.Order("btc", "sell", 50_000_000))
	s.ok(s.w.Order("btc", "buy", 50_000_000))

	s.ok(os.WriteFile(file, copy, 0o600))
	back, err := NewTower(map[string]UTXOConfig{"btc": s.eng.cfg}, map[string]string{"btc": s.eng.RPCAddr()})
	s.ok(err)
	if ok, err := back.Load(file); err != nil || !ok {
		t.Fatalf("the copy can't be opened: %v, %v", ok, err)
	}
	back.SaveTo(file)
	srv.Config.Handler = back.Handler()
	s.w.mu.Lock()
	s.w.towerAt = time.Time{} // the next round
	s.w.mu.Unlock()
	s.w.Tick()
	s.w.Tick()
	st, err := back.status(TowerAuth{s.w.Account, s.w.towerToken})
	s.ok(err)
	if len(st.Newest) == 0 || st.Newest[len(st.Newest)-1].Index != s.vault().latest().Index {
		t.Fatalf("the watchtower is still at %+v, the wallet at #%d", st.Newest, s.vault().latest().Index)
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
