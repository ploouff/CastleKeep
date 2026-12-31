//go:build !js

package main

// One-step buys (wallet/buy.go): the wallet locks a deposit, asks for the
// exchange's coins and buys, as the blocks come; also when answers get lost,
// programs start again, or something makes it wait or stop.

import (
	"strings"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
)

// buyAtOnce makes the wallet try again without a pause.
func buyAtOnce(t *testing.T) {
	retry, spare := wallet.BuyRetry, exchange.SpareEvery
	wallet.BuyRetry, exchange.SpareEvery = 0, 0
	t.Cleanup(func() { wallet.BuyRetry, exchange.SpareEvery = retry, spare })
}

func (s *splitEnv) buyNow(chain string) *wallet.WBuy {
	s.w.Mu.Lock()
	defer s.w.Mu.Unlock()
	if b := s.w.Buys[chain]; b != nil {
		c := *b
		return &c
	}
	return nil
}

func (s *splitEnv) cash() {
	s.t.Helper()
	_, err := s.w.AddCash()
	s.ok(err)
	s.w.Reads.Sent("") // what the page reads next is asked for again
}

// histOf counts the wallet's history entries of a kind.
func (s *splitEnv) histOf(kind string) (n int, sats int64) {
	s.w.Mu.Lock()
	defer s.w.Mu.Unlock()
	for _, h := range s.w.Hist {
		if h.Kind == kind {
			n, sats = n+1, sats+h.Sats
		}
	}
	return
}

// TestBuyLive: on a network that makes its own blocks, with nothing but a
// little of the coin and some cash.
func TestBuyLive(t *testing.T) {
	l := newLiveSite(t, 60)
	page := func() talk.Snapshot { return l.page.Snapshot() }
	time.Sleep(700 * time.Millisecond)

	q, err := l.w.BuyQuote(wallet.BuyReq{Chain: "eth", Sats: 5_000_000})
	if err == nil || !q.NeedCash || !strings.Contains(err.Error(), "of cash on the exchange") {
		t.Fatalf("without cash: %+v, %v", q, err)
	}
	l.cash()
	q, err = l.w.BuyQuote(wallet.BuyReq{Chain: "eth", Sats: 5_000_000})
	l.ok(err)
	fee := rules.CapacityFee(5_000_000)
	if q.Lock != wallet.BuyDeposit(fee) || q.Add != 5_000_000 || q.Fee != fee || q.Blocks != 2 || q.Most != basics.RoundPrice(q.Price+q.Price/100) || q.Cost != basics.TradeCost(true, 5_000_000, q.Price) {
		t.Fatalf("the quote: %+v", q)
	}
	if v := page(); v.Vault != nil || v.Buy != nil || !v.CanBuy {
		t.Fatalf("the quote did something: %+v", v)
	}

	l.do(talk.ActionReq{Action: "buy", Sats: 5_000_000, Price: q.Most})
	b := page().Buy
	if b == nil || len(b.Steps) != 3 || b.Steps[0].State != "now" || b.Steps[2].State != "next" || !b.Block {
		t.Fatalf("just started: %+v", b)
	}
	if err := l.page.Do(talk.ActionReq{Action: "buy", Sats: 1_000_000}); err == nil || !strings.Contains(err.Error(), "still going") {
		t.Fatalf("a second buy: %v", err)
	}
	seen := map[string]bool{}
	for at := time.Now(); page().Buy.End == ""; time.Sleep(50 * time.Millisecond) {
		for _, s := range page().Buy.Steps {
			if s.State == "now" {
				seen[strings.Fields(s.Text)[0]] = true
			}
		}
		if time.Since(at) > 20*time.Second {
			t.Fatalf("still going: %+v", page().Buy)
		}
	}
	if b = page().Buy; !b.OK || b.Steps[0].State != "done" || b.Steps[2].State != "done" || !strings.HasPrefix(b.End, "Bought 0.05 ETH at ") {
		t.Fatalf("how it ended: %+v", b)
	}
	if !seen["Lock"] || !seen["The"] {
		t.Fatalf("the page showed only the steps %v", seen)
	}
	v := l.wait("open")
	if want := q.Lock - fee + 5_000_000; v.UserSats != want || v.ExchSats != fee {
		t.Fatalf("yours %d, the exchange's %d, want %d and %d", v.UserSats, v.ExchSats, want, fee)
	}
	if got := l.x.Cash(l.w.Account); got != talk.TestCashCents-q.Cost {
		t.Fatalf("cash %d, want %d", got, talk.TestCashCents-q.Cost)
	}
	for kind, sats := range map[string]int64{"lock": q.Lock, "capacity": 5_000_000, "buy": 5_000_000} {
		if n, got := l.histOf(kind); n != 1 || got != sats {
			t.Fatalf("history: %d %q of %d, want one of %d", n, kind, got, sats)
		}
	}
	if n := len(l.w.NoticeList); n != 1 || !strings.HasPrefix(l.w.NoticeList[0].Text, "Bought 0.05 ETH") {
		t.Fatalf("messages: %+v", l.w.NoticeList)
	}
	l.do(talk.ActionReq{Action: "stopbuy"}) // puts the card away
	if page().Buy != nil {
		t.Fatal("the finished buy is still shown")
	}

	// The next one goes into the same vault: only the exchange's coins are missing.
	q, err = l.w.BuyQuote(wallet.BuyReq{Chain: "eth", Sats: 2_000_000})
	l.ok(err)
	if q.Lock != 0 || q.Add != 2_000_000-fee || q.Blocks != 1 {
		t.Fatalf("the second quote: %+v", q)
	}
	l.do(talk.ActionReq{Action: "buy", Sats: 2_000_000, Price: q.Most})
	for at := time.Now(); page().Buy.End == ""; time.Sleep(50 * time.Millisecond) {
		if time.Since(at) > 20*time.Second {
			t.Fatalf("the second one is still going: %+v", page().Buy)
		}
	}
	if b := page().Buy; !b.OK || len(b.Steps) != 2 {
		t.Fatalf("how the second one ended: %+v", b)
	}
	for _, e := range page().Events {
		if e.Kind == "bad" && !strings.Contains(e.Detail, "still going") {
			t.Fatalf("a problem in the activity list: %+v", e)
		}
	}
}

// TestBuyAllChains: on Bitcoin, Litecoin and Ethereum it takes two blocks,
// and leaves exactly what the three steps by hand would.
func TestBuyAllChains(t *testing.T) {
	buyAtOnce(t)
	e := newFinish(t)
	e.cash()
	for i := 0; i < 4; i++ {
		e.cash()
	}
	for _, chain := range []string{"btc", "ltc", "eth"} {
		cash := e.x.Cash(e.w.Account)
		q, err := e.w.BuyQuote(wallet.BuyReq{Chain: chain, Sats: 10_000_000})
		e.ok(err)
		if q.Blocks != 2 || q.Lock == 0 || q.Can < 10_000_000 {
			t.Fatalf("%s: %+v", chain, q)
		}
		if _, err := e.w.Buy(chain, 10_000_000, 0); err != nil {
			t.Fatalf("%s: %v", chain, err)
		}
		for n := 0; e.buyNow(chain).End == ""; n++ {
			if n == 2 {
				t.Fatalf("%s: not bought after two blocks: %+v", chain, e.buyNow(chain))
			}
			e.mineAll()
			e.w.Tick()
		}
		if b := e.buyNow(chain); !b.OK {
			t.Fatalf("%s: %+v", chain, b)
		}
		if got, want := e.agree(chain), q.Lock-q.Fee+10_000_000; got != want {
			t.Fatalf("%s: share %d, want %d", chain, got, want)
		}
		if got := cash - e.x.Cash(e.w.Account); got != q.Cost {
			t.Fatalf("%s: paid %d cents, want %d", chain, got, q.Cost)
		}

		// With enough of the exchange's coins there it's one trade, at once.
		_, err = e.w.StopBuy(chain)
		e.ok(err)
		e.ok(e.trade(chain, "sell", 1_000_000))
		say, err := e.w.Buy(chain, 1_000_000, 0)
		e.ok(err)
		if !strings.HasPrefix(say, "Bought 0.01 ") || e.buyNow(chain) != nil {
			t.Fatalf("%s: a direct buy said %q and left %+v", chain, say, e.buyNow(chain))
		}
		e.agree(chain)
	}
}

// TestBuyInterrupted: requests and answers get lost at each step, and either
// program starts again. It always ends with one deposit, one trade and the
// coins asked for.
func TestBuyInterrupted(t *testing.T) {
	buyAtOnce(t)
	e := newFinish(t)
	for i := 0; i < 5; i++ {
		e.cash()
	}
	paths := map[string][]string{
		"btc": {"/v1/capacity", "/v1/capacity/commit", "/v1/capacity/finish", "/v1/order", "/v1/order/commit"},
		"eth": {"/v1/eth/open", "/v1/eth/capacity", "/v1/eth/capacity/offer", "/v1/eth/order", "/v1/eth/commit"},
	}
	const sats = 2_000_000
	turn := 0
	for _, chain := range []string{"btc", "eth"} {
		for _, path := range paths[chain] {
			for _, request := range []bool{true, false} {
				who := restarts[turn%len(restarts)]
				turn++
				what := chain + " " + path + map[bool]string{true: " request", false: " answer"}[request] + " lost, restarted: " + who
				e.w.Reads.Sent("")
				q, err := e.w.BuyQuote(wallet.BuyReq{Chain: chain, Sats: sats})
				if err != nil || q.Lock == 0 {
					t.Fatalf("%s: the quote: %+v, %v", what, q, err)
				}
				buys, _ := e.histOf("buy")
				cash := e.x.Cash(e.w.Account)
				_, err = e.w.Buy(chain, sats, q.Most)
				e.ok(err)
				lost := e.line.lost
				e.line.lose(path, 2, request)
				for n := 0; e.buyNow(chain).End == ""; n++ {
					if n == 12 {
						t.Fatalf("%s: not finished: %+v (%s)", what, e.buyNow(chain), e.note(chain))
					}
					e.mineAll()
					if e.line.lost > lost {
						e.restart(who)
						who = "" // once
					}
				}
				if b := e.buyNow(chain); !b.OK || e.line.lost == lost {
					t.Fatalf("%s: %+v, %d lost", what, b, e.line.lost-lost)
				}
				e.line.lose("", 0, false)
				if got, want := e.agree(chain), q.Lock-q.Fee+sats; got != want {
					t.Fatalf("%s: share %d, want %d", what, got, want)
				}
				if n, _ := e.histOf("buy"); n != buys+1 {
					t.Fatalf("%s: %d trades in the history, want one more than %d", what, n, buys)
				}
				if got := cash - e.x.Cash(e.w.Account); got != q.Cost {
					t.Fatalf("%s: paid %d cents, want %d", what, got, q.Cost)
				}
				if e.said("Bought 0.02") != 1 {
					t.Fatalf("%s: messages %+v", what, e.w.NoticeList)
				}
				e.w.NoticeList = nil
				// Out again, for the next round's new vault.
				if chain == "eth" {
					e.ok(e.w.Settle(chain))
				} else {
					e.ok(e.w.Settle(chain))
				}
				e.mineAll()
				_, err = e.w.StopBuy(chain)
				e.ok(err)
			}
		}
	}
}

// TestBuyWaitsAndStops: what makes it wait, and what ends it.
func TestBuyWaitsAndStops(t *testing.T) {
	buyAtOnce(t)
	e := newFinish(t)
	for i := 0; i < 5; i++ {
		e.cash()
	}
	const sats = 2_000_000
	start := func(chain string, most int64) *wallet.WBuy {
		t.Helper()
		e.w.NoticeList = nil
		e.w.Reads.Sent("")
		_, err := e.w.Buy(chain, sats, most)
		e.ok(err)
		return e.buyNow(chain)
	}
	waits := func(chain, why string) {
		t.Helper()
		for i := 0; i < 2; i++ {
			e.mineAll()
			e.w.Reads.Sent("")
			e.w.Tick()
		}
		if b := e.buyNow(chain); b == nil || b.End != "" || !strings.Contains(b.Why, why) {
			t.Fatalf("%s: expected it to wait for %q: %+v", chain, why, b)
		}
	}
	ends := func(chain, how string, ok bool) {
		t.Helper()
		for i := 0; i < 3; i++ {
			e.mineAll()
			e.w.Reads.Sent("")
			e.w.Tick()
		}
		b := e.buyNow(chain)
		if b == nil || b.OK != ok || !strings.Contains(b.End, how) || e.said(how) != 1 {
			t.Fatalf("%s: expected it to end with %q: %+v, messages %+v", chain, how, b, e.w.NoticeList)
		}
	}
	settle := func(chain string) {
		t.Helper()
		if nodes.IsEVM(chain) {
			e.ok(e.w.Settle(chain))
		} else {
			e.ok(e.w.Settle(chain))
		}
	}

	for _, chain := range []string{"btc", "eth"} {
		p := e.price(chain)
		// The price runs away and comes back; the exchange is away for a while.
		start(chain, 0)
		e.ok(e.w.Admin(chain, "", basics.RoundPrice(p*2)))
		waits(chain, "above the most you set")
		e.ok(e.w.Admin(chain, "offline", p))
		waits(chain, "offline")
		e.ok(e.w.Admin(chain, "honest", 0))
		ends(chain, "Bought 0.02", true)
		share := e.agree(chain)

		// Settling the vault ends the next one, and nothing more is bought.
		start(chain, 0)
		e.ok(e.w.Admin(chain, "", basics.RoundPrice(p*2)))
		e.mineAll()
		e.w.Tick()
		if got := e.agree(chain); got >= share {
			t.Fatalf("%s: bought above the limit", chain)
		}
		settle(chain)
		ends(chain, "you settled the vault", false)
		e.ok(e.w.Admin(chain, "", p))

		// An exit, seen only by the tick (another page, or another program, did it).
		start(chain, 0)
		if chain == "btc" {
			e.mineAll()
			e.ok(e.w.Exit(chain))
		} else {
			e.ee.MineEth(1, 0)
			e.w.TickOne()
			e.ok(e.w.Exit(chain))
		}
		n, _ := e.histOf("buy")
		ends(chain, "you requested an exit", false)
		if m, _ := e.histOf("buy"); m != n {
			t.Fatalf("%s: bought during an exit", chain)
		}
	}

	// Stopping it, and a day going by. (Litecoin: the other two are being exited.)
	start("ltc", 0)
	say, err := e.w.StopBuy("ltc")
	e.ok(err)
	if !strings.Contains(say, "Your deposit is in your vault") || e.buyNow("ltc") != nil {
		t.Fatalf("stopped: %q, %+v", say, e.buyNow("ltc"))
	}
	e.mineAll()
	e.mineAll()
	if n := e.states("ltc"); n != 1 {
		t.Fatalf("it went on after it was stopped: %d states", n)
	}
	e.x.SetPrice("ltc", e.price("ltc"))
	b := start("ltc", 0)
	if b.Lock != 0 || b.Total == 0 {
		t.Fatalf("with the vault open: %+v", b)
	}
	e.ok(e.w.Admin("ltc", "offline", 0))
	waits("ltc", "offline")
	e.w.Buys["ltc"].Until = time.Now().Unix() - 1
	e.w.Keep()
	e.restartWallet()
	ends("ltc", "it took more than 24 hours", false)
	e.ok(e.w.Admin("ltc", "honest", 0))

	// What's refused before anything happens.
	e.w.Reads.Sent("")
	for _, c := range []struct {
		sats, most int64
		says       string
	}{
		{0, 0, "how much"},
		{6 * basics.Unit, 0, "at most 5 LTC at a time"},
		{sats, e.price("ltc") / 2, "above the most you set"},
	} {
		if _, err := e.w.Buy("ltc", c.sats, c.most); err == nil || !strings.Contains(err.Error(), c.says) || e.w.Buys["ltc"] != nil && e.w.Buys["ltc"].End == "" {
			t.Fatalf("%+v: %v", c, err)
		}
	}
}

// TestBuyRefused: what's said before anything is locked or asked for, and
// vaults the user locked (quantum-resistant, hidden keys, or a small one).
func TestBuyRefused(t *testing.T) {
	buyAtOnce(t)
	e := newFinish(t)
	for i := 0; i < 5; i++ {
		e.cash()
	}
	refused := func(chain string, sats int64, says string) wallet.BuyQuote {
		t.Helper()
		e.w.Reads.Sent("")
		q, err := e.w.BuyQuote(wallet.BuyReq{Chain: chain, Sats: sats})
		if err == nil || !strings.Contains(err.Error(), says) {
			t.Fatalf("%s: expected %q, got %v", chain, says, err)
		}
		if _, err := e.w.Buy(chain, sats, 0); err == nil || !strings.Contains(err.Error(), says) || e.buyNow(chain) != nil {
			t.Fatalf("%s: expected buying to be refused with %q, got %v, %+v", chain, says, err, e.buyNow(chain))
		}
		return q
	}
	const sats = 2_000_000

	// The first step doesn't go through: nothing is left behind.
	e.line.lose("/v1/open/start", 1, true)
	if _, err := e.w.Buy("btc", sats, 0); err == nil || e.buyNow("btc") != nil || e.w.Chains["btc"].Vault != nil {
		t.Fatalf("a refused first step: %v, %+v", err, e.buyNow("btc"))
	}
	if n, _ := e.histOf("lock"); n != 0 {
		t.Fatal("it's in the history")
	}

	// The exchange has too few coins, or none.
	xc := e.x.Chains["ltc"]
	e.x.Mu.Lock()
	kept := xc.Coins
	xc.Coins = nil
	e.x.Mu.Unlock()
	e.x.Tick()
	refused("ltc", sats, "has no LTC to sell")
	e.x.Mu.Lock()
	xc.Coins = kept
	e.x.Mu.Unlock()
	e.x.Tick()
	few := int64(50_000_000)
	e.x.Mu.Lock()
	xc.Spare, xc.SpareAt = &few, time.Now().Add(time.Hour)
	e.x.Mu.Unlock()
	if q := refused("ltc", oneCoin, "The most you can buy is 0.5 LTC"); q.Can != few {
		t.Fatalf("the most it can be: %+v", q)
	}
	// One that doesn't say (an older exchange) is simply asked.
	e.x.Mu.Lock()
	xc.Spare = nil
	e.x.Mu.Unlock()
	e.w.Reads.Sent("")
	if q, err := e.w.BuyQuote(wallet.BuyReq{Chain: "ltc", Sats: sats}); err != nil || q.Lock == 0 {
		t.Fatalf("an older exchange: %+v, %v", q, err)
	}

	// Without coins for the deposit.
	wc := e.w.Chains["ltc"]
	coins := wc.Coins
	wc.Coins = nil
	e.w.Reads.Sent("")
	if q, err := e.w.BuyQuote(wallet.BuyReq{Chain: "ltc", Sats: sats}); err != nil || q.First == 0 { // the exchange sends them (exchange_first_test.go)
		t.Fatalf("no coins: %+v, %v", q, err)
	}
	wc.Coins = coins

	// A small vault of your own can't pay the fee of a big buy.
	e.ok(e.w.Open("ltc", 100_000))
	e.mineAll()
	refused("ltc", oneCoin, "settle this vault first")

	// Vaults the user locked are used as they are.
	e.ok(e.w.OpenHidden("btc", 1_000_000))
	e.ok(e.w.EthOpen("eth", 1_000_000, true))
	e.mineAll()
	for _, chain := range []string{"btc", "eth"} {
		e.w.Reads.Sent("")
		q, err := e.w.BuyQuote(wallet.BuyReq{Chain: chain, Sats: sats})
		if err != nil || q.Lock != 0 || q.Blocks != 1 {
			t.Fatalf("%s: %+v, %v", chain, q, err)
		}
		_, err = e.w.Buy(chain, sats, 0)
		e.ok(err)
	}
	for i := 0; i < 2; i++ {
		e.mineAll()
	}
	for _, chain := range []string{"btc", "eth"} {
		if b := e.buyNow(chain); !b.OK {
			t.Fatalf("%s: %+v", chain, b)
		}
		if got, want := e.agree(chain), 1_000_000-rules.CapacityFee(sats)+sats; got != want {
			t.Fatalf("%s: share %d, want %d", chain, got, want)
		}
	}

	// The exchange's coins came and were used by another trade, or never come.
	for _, c := range []struct {
		b    wallet.WBuy
		says string
	}{
		{wallet.WBuy{Sats: oneCoin, Most: 1, Add: oneCoin, Asks: 1, Total: 500_000}, "another trade used the coins"},
		{wallet.WBuy{Sats: oneCoin, Most: 1, Add: oneCoin, Asks: wallet.BuyAsks, Total: 3_000_000}, "kept failing"},
	} {
		b := c.b
		b.Until = time.Now().Add(time.Hour).Unix()
		e.w.Mu.Lock()
		e.w.Buys["eth"] = &b
		if do := e.w.BuyNext("eth", &b); do != "" || !strings.Contains(b.End, c.says) {
			t.Fatalf("expected %q: %q, %+v", c.says, do, b)
		}
		e.w.Mu.Unlock()
	}
}
