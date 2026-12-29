//go:build !js

package main

// Buying regularly (wallet_regular.go).

import (
	"strings"
	"testing"
	"time"
)

func TestRegularDates(t *testing.T) {
	from := time.Date(2027, 1, 31, 9, 30, 0, 0, time.UTC).Unix()
	for _, c := range []struct {
		every string
		n     int
		want  string
	}{
		{"day", 0, "2027-01-31 09:30"}, {"day", 1, "2027-02-01 09:30"}, {"week", 3, "2027-02-21 09:30"}, {"2weeks", 2, "2027-02-28 09:30"},
		{"month", 0, "2027-01-31 09:30"}, {"month", 1, "2027-02-28 09:30"}, {"month", 2, "2027-03-31 09:30"}, {"month", 13, "2028-02-29 09:30"}, {"month", 12, "2028-01-31 09:30"},
	} {
		if got := regularAt(from, c.every, c.n).Format("2006-01-02 15:04"); got != c.want {
			t.Errorf("%s, %d later: %s, want %s", c.every, c.n, got, c.want)
		}
	}
}

func TestRegularBuys(t *testing.T) {
	buyAtOnce(t)
	was := regularRetry
	regularRetry = 0
	t.Cleanup(func() { regularRetry = was })
	e := newFinish(t)
	fee := int64(50)
	e.fees(50, 10)
	for i := 0; i < 6; i++ {
		e.cash()
	}
	at := func(chain string) *wRegular {
		t.Helper()
		e.w.mu.Lock()
		defer e.w.mu.Unlock()
		for _, p := range e.w.regular {
			if p.Chain == chain {
				return p
			}
		}
		t.Fatalf("no regular buy of %s", chain)
		return nil
	}
	// on is the moment the nth one after the first is due, and a minute.
	on := func(chain string, n int) time.Time {
		p := at(chain)
		return regularAt(p.From, p.Every, n).Add(time.Minute)
	}
	// run lets the wallet look at a moment, and finish what it starts.
	run := func(chain string, now time.Time) {
		t.Helper()
		for i := 0; i < 5; i++ {
			e.w.reads.sent("")
			e.w.regularTick(now)
			if b := e.buyNow(chain); b == nil || b.End != "" {
				break
			}
			e.mineAll()
			e.w.reads.sent("")
			e.w.Tick()
		}
	}
	has := func(chain string, buys, n int) {
		t.Helper()
		if p := at(chain); p.Buys != buys || p.N != n || p.Off != "" {
			t.Fatalf("%s: %d buys, %d due so far (%q, %q; %q), want %d and %d; messages %+v", chain, p.Buys, p.N, p.Off, p.why, p.Last, buys, n, e.w.notices)
		}
	}
	add := func(r regularReq) error { r.Op = "add"; return e.w.regularDo(r) }

	// What it doesn't take.
	for why, r := range map[string]regularReq{
		"Pick a coin":         {Chain: "usd", Cents: 5000, Every: "week", Fee: &fee},
		"how often":           {Chain: "btc", Cents: 5000, Every: "hour", Fee: &fee},
		"how many dollars":    {Chain: "btc", Cents: 99, Every: "week", Fee: &fee},
		"That isn't a price":  {Chain: "btc", Cents: 5000, Every: "week", Most: -1, Fee: &fee},
		"takes a fee of 0.5%": {Chain: "btc", Cents: 5000, Every: "week"},
	} {
		if err := add(r); err == nil || !strings.Contains(err.Error(), why) {
			t.Fatalf("%+v: %v, want %q", r, err, why)
		}
	}
	if n := e.w.NextRegular(); n != 0 || e.w.Busy() {
		t.Fatalf("with none it's needed at %d", n)
	}

	for _, chain := range []string{"btc", third} {
		// The first one is due at once, and opens a vault.
		e.w.notices = nil
		cash := e.x.Cash(e.w.Account)
		e.ok(add(regularReq{Chain: chain, Cents: 40_000, Every: "week", Fee: &fee}))
		if !e.w.Busy() || e.w.NextRegular() == 0 {
			t.Fatal("one is due, and the wallet has nothing to do")
		}
		run(chain, time.Now().Add(time.Second))
		has(chain, 1, 1)
		p, paid := at(chain), cash-e.x.Cash(e.w.Account)
		if p.Spent != paid || paid > 40_000 || paid < 39_990 || p.Got != e.agree(chain)-buyDeposit(capacityFee(p.Got))+capacityFee(p.Got) {
			t.Fatalf("%s: it says it paid %d for %d; the cash went down by %d, the vault has %d", chain, p.Spent, p.Got, paid, e.agree(chain))
		}
		if !p.LastOK || !strings.HasPrefix(p.Last, "Bought ") || e.said("Regular buy: Bought ") != 1 {
			t.Fatalf("%s: it says %q; messages %+v", chain, p.Last, e.w.notices)
		}
		// Not before the next one is due; and then once.
		run(chain, on(chain, 1).Add(-2*time.Minute))
		has(chain, 1, 1)
		run(chain, on(chain, 1))
		run(chain, on(chain, 1).Add(time.Hour))
		has(chain, 2, 2)
		// Three weeks away: one buy.
		run(chain, on(chain, 4))
		run(chain, on(chain, 4).Add(time.Hour))
		has(chain, 3, 5)

		// Above the user's limit it waits, and says so once.
		p.Most, e.w.notices = roundPrice(e.price(chain)*9/10), nil
		run(chain, on(chain, 5))
		run(chain, on(chain, 5).Add(time.Hour))
		if has(chain, 3, 5); e.said("above your limit") != 1 || !strings.Contains(p.why, "above your limit") {
			t.Fatalf("%s: above the limit it says %q, %+v", chain, p.why, e.w.notices)
		}
		if v := e.w.Regulars(); len(v.List) == 0 || v.List[len(v.List)-1].Why != p.why {
			t.Fatalf("the page isn't told: %+v", v)
		}
		was := e.price(chain)
		e.ok(e.w.Admin(chain, "", roundPrice(was*8/10)))
		run(chain, on(chain, 5).Add(2*time.Hour))
		has(chain, 4, 6)
		p.Most = 0
		e.ok(e.w.Admin(chain, "", was))
		// The exchange is away: the next look tries again.
		e.ok(e.w.Admin(chain, "offline", 0))
		run(chain, on(chain, 6))
		has(chain, 4, 6)
		e.ok(e.w.Admin(chain, "honest", 0))
		run(chain, on(chain, 6).Add(time.Hour))
		has(chain, 5, 7)

		// The program stops while the exchange's answer is on its way: the wallet
		// that starts again finishes that buy, and doesn't do another.
		e.line.lose(map[bool]string{true: "/v1/eth/commit", false: "/v1/order/commit"}[isEVM(chain)], 1000, false)
		e.w.reads.sent("")
		e.w.regularTick(on(chain, 7))
		for i := 0; i < 5 && e.line.lost == 0; i++ { // (the exchange's coins come first)
			e.mineAll()
			e.w.reads.sent("")
			e.w.Tick()
		}
		if e.line.lost == 0 {
			t.Fatal("no answer got lost")
		}
		e.restartWallet()
		e.line.lose("", 0, false)
		e.line.lost = 0
		run(chain, on(chain, 7).Add(time.Hour))
		e.mineAll()
		e.w.Tick()
		run(chain, on(chain, 7).Add(2*time.Hour))
		has(chain, 6, 8)

		// A higher fee: it stops until the user agrees.
		e.fees(80, 10)
		e.w.notices = nil
		run(chain, on(chain, 8))
		if p = at(chain); p.Off != "the exchange's fee is 0.8% now, and it was 0.5% when you agreed" || p.Buys != 6 || e.said("is paused: the exchange's fee is 0.8%") != 1 {
			t.Fatalf("%s: a higher fee: %+v, %+v", chain, p, e.w.notices)
		}
		if err := e.w.regularDo(regularReq{Op: "resume", ID: p.ID, Fee: &fee}); err == nil || p.Off == "" {
			t.Fatalf("%s: it went on for a fee nobody agreed to", chain)
		}
		now := int64(80)
		e.ok(e.w.regularDo(regularReq{Op: "resume", ID: p.ID, Fee: &now}))
		run(chain, on(chain, 8))
		has(chain, 7, 9)
		e.fees(50, 10)

		// The user settles: it doesn't open a new vault by itself.
		if isEVM(chain) {
			e.ok(e.w.EthSettle(chain))
		} else {
			e.ok(e.w.Settle(chain))
		}
		e.mineAll()
		e.w.Tick()
		run(chain, on(chain, 9))
		if p.Off == "" || !strings.Contains(p.Off, "no open ") || p.Buys != 7 || e.buyNow(chain) != nil && e.buyNow(chain).End == "" {
			t.Fatalf("%s: with the vault closed: %+v", chain, p)
		}
		// Paused by the user, and taken off.
		e.ok(e.w.regularDo(regularReq{Op: "resume", ID: p.ID, Fee: &now}))
		e.ok(e.w.regularDo(regularReq{Op: "pause", ID: p.ID}))
		run(chain, on(chain, 12))
		if p.Off != youPaused || p.Buys != 7 {
			t.Fatalf("%s: paused: %+v", chain, p)
		}
		e.ok(e.w.regularDo(regularReq{Op: "remove", ID: p.ID}))
		if err := e.w.regularDo(regularReq{Op: "pause", ID: p.ID}); err == nil || len(e.w.Regulars().List) != 0 {
			t.Fatalf("%s: it's still there", chain)
		}
	}
}
