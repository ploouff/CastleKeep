//go:build !js

package main

// Buying regularly (wallet/regular.go).

import (
	"strings"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/wallet"
)

func TestRegularBuys(t *testing.T) {
	buyAtOnce(t)
	was := wallet.RegularRetry
	wallet.RegularRetry = 0
	t.Cleanup(func() { wallet.RegularRetry = was })
	e := newFinish(t)
	fee := int64(50)
	e.fees(50, 10)
	for i := 0; i < 6; i++ {
		e.cash()
	}
	at := func(chain string) *wallet.WRegular {
		t.Helper()
		e.w.Mu.Lock()
		defer e.w.Mu.Unlock()
		for _, p := range e.w.Regular {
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
		return wallet.RegularAt(p.From, p.Every, n).Add(time.Minute)
	}
	// run lets the wallet look at a moment, and finish what it starts.
	run := func(chain string, now time.Time) {
		t.Helper()
		for i := 0; i < 5; i++ {
			e.w.Reads.Sent("")
			e.w.RegularTick(now)
			if b := e.buyNow(chain); b == nil || b.End != "" {
				break
			}
			e.mineAll()
			e.w.Reads.Sent("")
			e.w.Tick()
		}
	}
	has := func(chain string, buys, n int) {
		t.Helper()
		if p := at(chain); p.Buys != buys || p.N != n || p.Off != "" {
			t.Fatalf("%s: %d buys, %d due so far (%q, %q; %q), want %d and %d; messages %+v", chain, p.Buys, p.N, p.Off, p.Why, p.Last, buys, n, e.w.NoticeList)
		}
	}
	add := func(r wallet.RegularReq) error { r.Op = "add"; return e.w.RegularDo(r) }

	// What it doesn't take.
	for why, r := range map[string]wallet.RegularReq{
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
		e.w.NoticeList = nil
		cash := e.x.Cash(e.w.Account)
		e.ok(add(wallet.RegularReq{Chain: chain, Cents: 40_000, Every: "week", Fee: &fee}))
		if !e.w.Busy() || e.w.NextRegular() == 0 {
			t.Fatal("one is due, and the wallet has nothing to do")
		}
		run(chain, time.Now().Add(time.Second))
		has(chain, 1, 1)
		p, paid := at(chain), cash-e.x.Cash(e.w.Account)
		if p.Spent != paid || paid > 40_000 || paid < 39_990 || p.Got != e.agree(chain)-wallet.BuyDeposit(rules.CapacityFee(p.Got))+rules.CapacityFee(p.Got) {
			t.Fatalf("%s: it says it paid %d for %d; the cash went down by %d, the vault has %d", chain, p.Spent, p.Got, paid, e.agree(chain))
		}
		if !p.LastOK || !strings.HasPrefix(p.Last, "Bought ") || e.said("Regular buy: Bought ") != 1 {
			t.Fatalf("%s: it says %q; messages %+v", chain, p.Last, e.w.NoticeList)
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
		p.Most, e.w.NoticeList = basics.RoundPrice(e.price(chain)*9/10), nil
		run(chain, on(chain, 5))
		run(chain, on(chain, 5).Add(time.Hour))
		if has(chain, 3, 5); e.said("above your limit") != 1 || !strings.Contains(p.Why, "above your limit") {
			t.Fatalf("%s: above the limit it says %q, %+v", chain, p.Why, e.w.NoticeList)
		}
		if v := e.w.Regulars(); len(v.List) == 0 || v.List[len(v.List)-1].Why != p.Why {
			t.Fatalf("the page isn't told: %+v", v)
		}
		was := e.price(chain)
		e.ok(e.w.Admin(chain, "", basics.RoundPrice(was*8/10)))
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
		e.line.lose(map[bool]string{true: "/v1/eth/commit", false: "/v1/order/commit"}[nodes.IsEVM(chain)], 1000, false)
		e.w.Reads.Sent("")
		e.w.RegularTick(on(chain, 7))
		for i := 0; i < 5 && e.line.lost == 0; i++ { // (the exchange's coins come first)
			e.mineAll()
			e.w.Reads.Sent("")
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
		e.w.NoticeList = nil
		run(chain, on(chain, 8))
		if p = at(chain); p.Off != "the exchange's fee is 0.8% now, and it was 0.5% when you agreed" || p.Buys != 6 || e.said("is paused: the exchange's fee is 0.8%") != 1 {
			t.Fatalf("%s: a higher fee: %+v, %+v", chain, p, e.w.NoticeList)
		}
		if err := e.w.RegularDo(wallet.RegularReq{Op: "resume", ID: p.ID, Fee: &fee}); err == nil || p.Off == "" {
			t.Fatalf("%s: it went on for a fee nobody agreed to", chain)
		}
		now := int64(80)
		e.ok(e.w.RegularDo(wallet.RegularReq{Op: "resume", ID: p.ID, Fee: &now}))
		run(chain, on(chain, 8))
		has(chain, 7, 9)
		e.fees(50, 10)

		// The user settles: it doesn't open a new vault by itself.
		if nodes.IsEVM(chain) {
			e.ok(e.w.Settle(chain))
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
		e.ok(e.w.RegularDo(wallet.RegularReq{Op: "resume", ID: p.ID, Fee: &now}))
		e.ok(e.w.RegularDo(wallet.RegularReq{Op: "pause", ID: p.ID}))
		run(chain, on(chain, 12))
		if p.Off != wallet.YouPaused || p.Buys != 7 {
			t.Fatalf("%s: paused: %+v", chain, p)
		}
		e.ok(e.w.RegularDo(wallet.RegularReq{Op: "remove", ID: p.ID}))
		if err := e.w.RegularDo(wallet.RegularReq{Op: "pause", ID: p.ID}); err == nil || len(e.w.Regulars().List) != 0 {
			t.Fatalf("%s: it's still there", chain)
		}
	}
}
