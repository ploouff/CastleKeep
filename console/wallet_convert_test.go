//go:build !js

package main

// Swaps in one step (wallet/buy.go, "convert"): the coin that's given isn't
// touched before the other side is ready.

import (
	"strings"
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/wallet"
)

func (s *finishEnv) convert(from, to string, give, least int64) (string, error) {
	s.w.Reads.Sent("")
	return s.w.BuyWith(wallet.BuyReq{Chain: to, With: from, Give: give, Least: least})
}

// convertEnd mines until the swap into chain has ended.
func (s *finishEnv) convertEnd(chain string, most int) *wallet.WBuy {
	s.t.Helper()
	for n := 0; s.buyNow(chain) != nil && s.buyNow(chain).End == ""; n++ {
		if n == most {
			s.t.Fatalf("%s: not finished after %d blocks: %+v", chain, most, s.buyNow(chain))
		}
		s.mineAll()
		s.w.Reads.Sent("")
		s.w.Tick()
	}
	return s.buyNow(chain)
}

// TestConvertAllWays: each pair of coins, first with no vault for the coin
// it's swapped into, then again with both there.
func TestConvertAllWays(t *testing.T) {
	buyAtOnce(t)
	e := newFinish(t)
	const lock, give = 20_000_000, 1_000_000
	e.ok(e.w.Open("btc", lock))
	e.mineAll()
	cash := e.x.Cash(e.w.Account)
	for _, p := range [][2]string{{"btc", "eth"}, {"eth", "ltc"}, {"ltc", "btc"}, {"btc", "ltc"}} {
		from, to := p[0], p[1]
		give := int64(give)
		if from != "btc" { // what the swap before left there, but for a bit
			give = e.agree(from) / 2
		}
		had, was := e.agree(from), int64(0)
		if e.buyNowOpen(to) {
			was = e.agree(to)
		}
		e.w.Reads.Sent("")
		q, err := e.w.BuyQuote(wallet.BuyReq{Chain: to, With: from, Give: give})
		e.ok(err)
		if want := basics.CoinsFor(basics.OrderCost(give, e.price(from)), e.price(to)); q.Sats != want || q.Give != give || q.Least != want-want/100 || q.PriceFrom != e.price(from) || q.Price != e.price(to) {
			t.Fatalf("%s into %s: want %d, got %+v", from, to, want, q)
		}
		if q.Can < give || q.Can > had {
			t.Fatalf("%s into %s: can give %d of %d", from, to, q.Can, had)
		}
		if _, err = e.convert(from, to, give, q.Least); err != nil {
			t.Fatalf("%s into %s: %v", from, to, err)
		}
		if b := e.buyNow(to); b != nil && b.End == "" {
			if got := e.agree(from); got != had {
				t.Fatalf("%s into %s: gave %d before the other side was ready", from, to, had-got)
			}
		}
		if b := e.convertEnd(to, 3); b != nil && (!b.OK || !strings.HasPrefix(b.End, "Swapped ")) {
			t.Fatalf("%s into %s: %+v", from, to, b)
		}
		if got := e.agree(from); got != had-give {
			t.Fatalf("%s into %s: %d left, want %d", from, to, got, had-give)
		}
		if got, want := e.agree(to), was+q.Lock-q.Fee+q.Sats; got != want {
			t.Fatalf("%s into %s: got %d, want %d (%+v)", from, to, got, want, q)
		}
		// (what's left of a cent when the coin is rounded down goes to the cash)
		if got := e.x.Cash(e.w.Account); got < cash || got > cash+1 {
			t.Fatalf("%s into %s: the cash went from %d to %d", from, to, cash, got)
		} else {
			cash = got
		}
		if e.buyNow(to) != nil {
			_, err = e.w.StopBuy(to)
			e.ok(err)
		}
	}

	// With both sides there and enough in them, it's done at once.
	had := e.agree("btc")
	say, err := e.convert("ltc", "btc", e.agree("ltc")/20, 0)
	e.ok(err)
	if !strings.HasPrefix(say, "Swapped ") || e.buyNow("btc") != nil || e.agree("btc") <= had {
		t.Fatalf("a direct swap said %q and left %+v", say, e.buyNow("btc"))
	}
}

func (s *finishEnv) buyNowOpen(chain string) bool {
	s.w.Mu.Lock()
	defer s.w.Mu.Unlock()
	return s.w.BuyLookVault(chain).Open
}

// TestConvertWaitsAndStops: prices that move, a vault that closes, programs
// that start again and requests that get lost.
func TestConvertWaitsAndStops(t *testing.T) {
	buyAtOnce(t)
	e := newFinish(t)
	const lock, give = 20_000_000, 1_000_000
	refused := func(from, to string, give, least int64, says string) {
		t.Helper()
		if _, err := e.convert(from, to, give, least); err == nil || !strings.Contains(err.Error(), says) || e.buyNow(to) != nil {
			t.Fatalf("%s into %s: expected %q, got %v, %+v", from, to, says, err, e.buyNow(to))
		}
	}
	refused("btc", "eth", give, 0, "You have no BTC in a vault")
	e.ok(e.w.Open("btc", lock))
	refused("btc", "eth", give, 0, "waiting for a block")
	e.mineAll()
	refused("btc", "btc", give, 0, "two different coins")
	refused("", "eth", give, 0, "two different coins")
	refused("usd", "eth", give, 0, "two different coins")
	refused("btc", "eth", 0, 0, "how much to swap")
	refused("btc", "eth", -5, 0, "how much to swap")
	refused("btc", "eth", 1, 0, "too little")
	refused("btc", "eth", lock+1, 0, "Your vault has 0.2 BTC to give")
	refused("btc", "eth", give, 100*basics.Unit, "want at least 100 ETH")
	refused("btc", "ltc", lock/2, 0, "at most 5 LTC at a time, so that's too much at once. Swap at most 0.0")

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
		if got := e.agree("btc"); got != lock {
			t.Fatalf("%s: the BTC went from %d to %d while it waited", chain, lock, got)
		}
	}

	// The coin gets dearer on the way: it waits, also over a restart, and
	// swaps once the price is back.
	p := e.price("eth")
	_, err := e.convert("btc", "eth", give, 0)
	e.ok(err)
	e.ok(e.w.Admin("eth", "", basics.RoundPrice(p*2)))
	waits("eth", "It swaps once the prices are back")
	e.restartWallet()
	waits("eth", "It swaps once the prices are back")
	e.ok(e.w.Admin("eth", "", p))
	if b := e.convertEnd("eth", 3); !b.OK || e.agree("btc") != lock-give {
		t.Fatalf("with the price back: %+v, %d BTC", b, e.agree("btc"))
	}
	if e.said("Swapped 0.01 BTC for") != 1 {
		t.Fatalf("messages: %+v", e.w.NoticeList)
	}
	_, err = e.w.StopBuy("eth")
	e.ok(err)

	// It gets cheaper: more of it than the exchange put in. The
	// exchange is asked for the rest first.
	pl := e.price("ltc")
	const some = give / 5
	_, err = e.convert("btc", "ltc", some, 0)
	e.ok(err)
	e.ok(e.w.Admin("ltc", "", basics.RoundPrice(pl*9/10)))
	want := basics.CoinsFor(basics.OrderCost(some, e.price("btc")), e.price("ltc"))
	had := e.agree("btc")
	if b := e.convertEnd("ltc", 6); !b.OK || e.agree("btc") != had-some || e.agree("ltc") < want {
		t.Fatalf("at a lower price: %+v, %d LTC, want at least %d", b, e.agree("ltc"), want)
	}
	if n, sats := e.histOf("capacity"); n != 3 || sats < want {
		t.Fatalf("the exchange was asked %d times, for %d", n, sats)
	}
	_, err = e.w.StopBuy("ltc")
	e.ok(err)

	// Settling the vault it gives from ends it, with the other side as it is.
	eth := e.agree("eth")
	_, err = e.convert("btc", "eth", 10*give, 0)
	e.ok(err)
	if b := e.buyNow("eth"); b == nil || b.End != "" {
		t.Fatalf("it should wait for the exchange's coins: %+v", b)
	}
	e.ok(e.w.Settle("btc"))
	if b := e.convertEnd("eth", 3); b.OK || !strings.Contains(b.End, "your BTC vault closed. Your BTC wasn't touched") {
		t.Fatalf("after settling: %+v", b)
	}
	if got := e.agree("eth"); got > eth {
		t.Fatalf("it got %d ETH for nothing", got-eth)
	}
}
