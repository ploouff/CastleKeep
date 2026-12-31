//go:build !js

package main

// Prices with decimals, the price history, and real-world prices from a
// stand-in price source (the tests never ask the real ones).

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPriceUnits(t *testing.T) {
	for p, want := range map[int64]string{
		dollars(65000): "$65,000.00", 47_589_020_000: "$47,589.02", 60_910: "$0.06091", 35_109_000: "$35.109",
		1: "$0.000001", 0: "$0.00", dollars(1_234_567): "$1,234,567.00", -1_500_000: "-$1.50",
	} {
		if got := fmtPrice(p); got != want {
			t.Errorf("fmtPrice(%d) = %s, want %s", p, got, want)
		}
	}
	for s, want := range map[string]int64{
		"47589.02": 47_589_020_000, "0.06091": 60_910, ".5": 500_000, "1.23456789": 1_234_567, "65000": dollars(65000),
		"abc": 0, "-3": 0, "1e5": 0, "": 0,
	} {
		if got := parsePrice(s); got != want {
			t.Errorf("parsePrice(%q) = %d, want %d", s, got, want)
		}
	}
	for p, want := range map[int64]int64{
		47_589_024_999: 47_589_020_000, 47_589_025_000: 47_589_030_000, // to the cent
		35_109_499: 35_109_000, 5_589_049: 5_589_000, 60_910: 60_910, 1: 1, // about five digits
	} {
		if got := roundPrice(p); got != want {
			t.Errorf("roundPrice(%d) = %d, want %d", p, got, want)
		}
	}
	if c := orderCost(unit, dollars(65000)); c != 6_500_000 {
		t.Errorf("a coin at $65,000 costs %d cents", c)
	}
	if c := orderCost(10_000*unit, dollars(10_000_000)); c != 10_000*10_000_000*100 {
		t.Errorf("10,000 coins at $10,000,000 cost %d cents (overflow?)", c)
	}
	if c := orderCost(-unit, dollars(2)); c != -200 {
		t.Errorf("minus a coin at $2 is %d cents", c)
	}
	if s := coinsFor(6_500_000, dollars(65000)); s != unit {
		t.Errorf("$65,000 buys %d at $65,000", s)
	}
	for _, p := range []int64{60_910, 35_109_000, dollars(65000), 3} {
		for _, cents := range []int64{1, 99, 100_000, 123_456_789} {
			if s := coinsFor(cents, p); orderCost(s, p) > cents {
				t.Errorf("coinsFor(%d, %d) = %d, which costs %d", cents, p, s, orderCost(s, p))
			}
		}
	}
	if priceOK(0) == nil || priceOK(dollars(10_000_000)+1) == nil || priceOK(1) != nil || priceOK(dollars(10_000_000)) != nil {
		t.Error("priceOK's limits")
	}
}

func TestOldPricesConverted(t *testing.T) {
	s := xSave{
		Chains: map[string]xChainRec{"btc": {Price: 65000}},
		EVM:    map[string]*xEthRec{"eth": {Price: 3000}},
		Books: map[string]bookRec{"btc": {Orders: []orderRec{{ID: 1, Price: 64000}}, Legs: []legRec{{Order: 1, Price: 64000}},
			Trades: []BookTrade{{Price: 64500}}}},
	}
	s.oldPrices()
	b := s.Books["btc"]
	if s.Chains["btc"].Price != dollars(65000) || s.EVM["eth"].Price != dollars(3000) || b.Orders[0].Price != dollars(64000) ||
		b.Legs[0].Price != dollars(64000) || b.Trades[0].Price != dollars(64500) || s.PriceUnit != perDollar {
		t.Fatalf("converted: %+v", s)
	}
}

func TestCandles(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 12, 0, 30, 0, time.UTC)
	s := candleSet{}
	s.sample(100, t0)
	s.sample(120, t0.Add(20*time.Second))
	s.sample(90, t0.Add(40*time.Second)) // 12:01:10
	m := s["1m"]
	if len(m) != 2 || m[0] != (candle{t0.Unix() - 30, 100, 120, 100, 120, 0}) || m[1] != (candle{t0.Unix() + 30, 90, 90, 90, 90, 0}) {
		t.Fatalf("1m candles: %+v", m)
	}
	if h := s["1h"]; len(h) != 1 || h[0].O != 100 || h[0].H != 120 || h[0].L != 90 || h[0].C != 90 {
		t.Fatalf("1h candles: %+v", h)
	}
	s.traded(95, 5000, t0.Add(41*time.Second))
	if s["1m"][1].V != 5000 || s["1d"][0].V != 5000 || s["1m"][1].C != 95 {
		t.Fatalf("after a trade: %+v %+v", s["1m"], s["1d"])
	}
	// A source fills in the two minutes before and combines with the one
	// made from samples part way through 12:00.
	iv, _ := ivByName("1m")
	t12 := t0.Unix() - 30
	added := s.fill(iv, []candle{{t12, 98, 130, 80, 99, 7}, {t12 - 60, 97, 99, 96, 98, 7}, {t12 - 120, 96, 98, 95, 97, 7}, {t12 + 15, 1, 1, 1, 1, 0}})
	m = s["1m"]
	if added != 2 || len(m) != 4 || m[0].T != t12-120 || m[0].V != 0 || m[2] != (candle{t12, 98, 130, 80, 120, 0}) {
		t.Fatalf("filled (%d): %+v", added, m)
	}
	data, err := json.Marshal(m[2])
	if err != nil || string(data) != fmt.Sprintf("[%d,98,130,80,120,0]", t12) {
		t.Fatalf("JSON: %s %v", data, err)
	}
	var back candle
	if json.Unmarshal(data, &back) != nil || back != m[2] {
		t.Fatalf("back from JSON: %+v", back)
	}
	// What's missing: the rest of the last 1,440 minutes, newest first.
	gaps := s.missing(iv, t0.Add(41*time.Second), 300, 0)
	if len(gaps) != 5 || gaps[0][1] != t12+120 || gaps[4][0] != t12+120-1440*60 {
		t.Fatalf("gaps: %v", gaps)
	}
	all := candleSet{}
	for tt := t12 + 120 - 1440*60; tt < t12+120; tt += 60 {
		all.fill(iv, []candle{{tt, 1, 1, 1, 1, 0}})
	}
	if g := all.missing(iv, t0.Add(41*time.Second), 300, 0); len(g) != 0 || len(all["1m"]) != 1440 {
		t.Fatalf("still missing %v (%d)", g, len(all["1m"]))
	}
	all.sample(2, t0.Add(24*time.Hour)) // a new day: the oldest minute goes
	if len(all["1m"]) != 1440 {
		t.Fatalf("kept %d minutes", len(all["1m"]))
	}
}

// fakeSource stands in for Coinbase and Kraken.
type fakeSource struct {
	mu     sync.Mutex
	prices map[string]int64
	fail   bool
	asked  int // candle requests
}

func (f *fakeSource) name() string { return "Test source" }
func (f *fakeSource) most() int    { return 300 }
func (f *fakeSource) depth() int   { return 0 }

func (f *fakeSource) price(sym string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail || f.prices[sym] == 0 {
		return 0, errors.New("no answer")
	}
	return f.prices[sym], nil
}

func (f *fakeSource) candles(sym string, iv candleIv, from, to int64) ([]candle, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	if f.fail {
		return nil, errors.New("no answer")
	}
	p := f.prices[sym]
	var out []candle
	for t := from; t < to && len(out) < f.most(); t += iv.Secs {
		out = append(out, candle{T: t, O: p, H: p + p/100, L: p - p/100, C: p})
	}
	return out, nil
}

func (f *fakeSource) set(sym string, p int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.prices[sym] = p
}

func TestPricesBitcoin(t *testing.T)  { runPrices(t, "btc") }
func TestPricesEthereum(t *testing.T) { runPrices(t, "eth") }

func runPrices(t *testing.T, chain string) {
	oldPause := feedPause
	feedPause = 0
	defer func() { feedPause = oldPause }()
	e := newBookEnv(t, chain)
	e.open(e.alice)
	e.open(e.bob)
	e.mine()
	e.capacity(e.bob) // Bob needs the exchange's coins in his vault to buy
	e.mine()
	e.mine()
	e.ok(e.x.SetMaker(MakerSetReq{On: true, Levels: []int64{50, 100, 200}, USD: 1000, Step: 20}))
	sym := marketSymbol[chain]
	real := e.price * 3 / 4 // the real market is 25% below the test price
	src := &fakeSource{prices: map[string]int64{sym: real}}
	e.x.UsePriceSources(src)
	const lot = 1_000_000
	price := func() int64 { p, _, _ := e.x.priceOf(chain); return p }
	houseQuotes := func() bool { e.x.mu.Lock(); defer e.x.mu.Unlock(); return e.x.hasHouseQuotes(chain) }

	var far, near, stop int
	bobAt := real - real/50
	volume := func(iv string) (v int64) {
		c, err := e.alice.Candles(chain, iv, 0)
		e.ok(err)
		for _, k := range c.Candles {
			v += k.V
		}
		return
	}
	t.Run("TestPricesFirst", func(t *testing.T) {
		e.t = t
		if price() != e.price {
			t.Fatalf("price %s before the switch", fmtPrice(price()))
		}
		e.x.feedOnce(time.Now()) // off: nothing asked
		if price() != e.price || src.asked != 0 {
			t.Fatal("the feed ran while off")
		}
		// Alice's sale waits far above where the real price will be, Bob's
		// purchase a little below it.
		var err error
		far, err = e.alice.PlaceOrder(chain, "sell", e.price, lot)
		e.ok(err)
		// A stop-loss whose trigger the real price is already under.
		stop, err = e.alice.PlaceStop(chain, "sell", roundPrice(e.price*85/100), lot, roundPrice(e.price*9/10), false)
		e.ok(err)
		e.cash(e.bob, orderCost(lot, real))
		near, err = e.bob.PlaceOrder(chain, "buy", bobAt, lot)
		e.ok(err)
	})

	t.Run("SwitchToRealPrices", func(t *testing.T) {
		e.t = t
		e.x.SetPrices(true)
		e.x.feedOnce(time.Now())
		if price() != real {
			t.Fatalf("price %s, want %s", fmtPrice(price()), fmtPrice(real))
		}
		b, err := e.alice.Book(chain)
		e.ok(err)
		var cancelled, stopCancelled bool
		for _, o := range b.Mine {
			if o.ID == far {
				cancelled = o.Status == "cancelled" && strings.Contains(o.Note, "real-world prices")
			}
			if o.ID == stop {
				stopCancelled = o.Status == "cancelled" && strings.Contains(o.Note, "passed its trigger")
			}
		}
		if !cancelled || !stopCancelled {
			t.Fatalf("Alice's orders far from the new price: %+v", b.Mine)
		}
		b, err = e.bob.Book(chain)
		e.ok(err)
		if len(b.Mine) != 1 || b.Mine[0].ID != near || b.Mine[0].Status != "open" {
			t.Fatalf("Bob's order near the new price: %+v", b.Mine)
		}
		if len(b.Asks) == 0 || b.Asks[0].Price != quotePrice(real, 50, "sell") || !strings.Contains(b.Maker, "real market") {
			t.Fatalf("the exchange's quotes don't follow the real price: %+v %q", b.Asks, b.Maker)
		}
		// The history is the source's, filled in for every interval.
		e.x.mu.Lock()
		s := e.x.candles[chain]
		for _, iv := range candleIvs {
			if len(s[iv.Name]) != iv.Keep {
				t.Errorf("%s: %d candles, want %d", iv.Name, len(s[iv.Name]), iv.Keep)
			}
			for _, c := range s[iv.Name] {
				if c.O != real || c.C != real {
					t.Fatalf("%s: a candle from before the switch: %+v", iv.Name, c)
				}
			}
		}
		filled := e.x.feed.filled[chain]
		e.x.mu.Unlock()
		if !filled {
			t.Fatal("not marked filled")
		}
		asked := src.asked
		e.x.feedOnce(time.Now())
		if src.asked != asked {
			t.Fatal("filled in again")
		}
	})

	t.Run("PriceFollowsTheSource", func(t *testing.T) {
		e.t = t
		up := roundPrice(real + real/100)
		src.set(sym, up)
		e.x.feedOnce(time.Now())
		if price() != up {
			t.Fatalf("price %s, want %s", fmtPrice(price()), fmtPrice(up))
		}
		b, err := e.bob.Book(chain)
		e.ok(err)
		if b.Asks[0].Price != quotePrice(up, 50, "sell") {
			t.Fatalf("best ask %s, want %s", fmtPrice(b.Asks[0].Price), fmtPrice(quotePrice(up, 50, "sell")))
		}
		// The maker's random step leaves it alone.
		e.x.mu.Lock()
		e.x.maker.last = time.Time{}
		e.x.makerTick(time.Now())
		e.x.mu.Unlock()
		if price() != up {
			t.Fatal("the random step moved a real price")
		}
		e.refused(func() error { _, err := e.x.admin(AdminReq{Chain: chain, Price: dollars(1)}); return err }(), "follows the real market")
		var info InfoResp
		e.ok(e.alice.call("/v1/info", InfoReq{chain}, &info))
		if !info.Live || !strings.Contains(info.Note, "Test source") || !strings.Contains(info.Note, "worth nothing") {
			t.Fatalf("info: %+v", info)
		}
		real = up
	})

	t.Run("FriendsTradeDoesntSetThePrice", func(t *testing.T) {
		e.t = t
		e.ok(e.x.SetMaker(MakerSetReq{On: false, Levels: []int64{50}, USD: 1000}))
		at := bobAt
		_, err := e.alice.PlaceOrder(chain, "sell", at, lot) // meets Bob's order
		e.ok(err)
		e.mine()
		e.bob.Tick()
		e.expectShare("Bob", e.bob, oneCoin-capacityFee(oneCoin)+lot)
		if price() != real {
			t.Fatalf("a trade between friends moved the real price to %s", fmtPrice(price()))
		}
		c, err := e.alice.Candles(chain, "1m", 0)
		e.ok(err)
		last := c.Candles[len(c.Candles)-1]
		if !c.Live || c.Source != "Test source" || c.Price != real || volume("1m") != lot {
			t.Fatalf("candles: live %v source %q price %d volume %d", c.Live, c.Source, c.Price, volume("1m"))
		}
		if len(c.Mine) != 1 || c.Mine[0].Side != "sell" || c.Mine[0].Price != at || c.Mine[0].Sats != lot {
			t.Fatalf("Alice's trades on the chart: %+v", c.Mine)
		}
		// Asking from the newest candle gives just that one.
		c2, err := e.alice.Candles(chain, "1m", last.T)
		e.ok(err)
		if len(c2.Candles) != 1 {
			t.Fatalf("%d candles from the newest", len(c2.Candles))
		}
		e.ok(e.x.SetMaker(MakerSetReq{On: true, Levels: []int64{50, 100, 200}, USD: 1000, Step: 20}))
	})

	t.Run("TradeNowOnTheChart", func(t *testing.T) {
		e.t = t
		if isEVM(chain) {
			e.ok(e.alice.EthOrder(chain, "sell", lot))
		} else {
			e.ok(e.alice.Order(chain, "sell", lot))
		}
		c, err := e.alice.Candles(chain, "1h", 0)
		e.ok(err)
		if n := len(c.Mine); n != 2 || c.Mine[1].Price != real {
			t.Fatalf("Alice's trades: %+v", c.Mine)
		}
		if v := volume("1h"); v != 2*lot {
			t.Fatalf("volume %d, want %d", v, 2*lot)
		}
		// Both sales are in Alice's history with what they brought in, and
		// her result is what they brought in less what the coins are worth now.
		h := e.alice.History(AccountView{Holdings: []Holding{{Chain: chain, Price: real}}})
		var sells []hEntry
		for _, x := range h.Entries {
			if x.Kind == "sell" {
				sells = append(sells, x)
			}
		}
		if len(sells) != 2 || !strings.HasPrefix(sells[0].Note, "order #") || sells[1].Note != "Trade now" || sells[1].Cents != orderCost(lot, real) {
			t.Fatalf("Alice's history: %+v", h.Entries)
		}
		want := sells[0].Cents + sells[1].Cents - orderCost(2*lot, real)
		if len(h.Coins) != 1 || h.Coins[0].Result != want || h.Result != want || h.Coins[0].Sold != 2*lot {
			t.Fatalf("result %+v, want %d", h.Coins, want)
		}
		e.alice.mu.Lock()
		rec := e.alice.record()
		e.alice.mu.Unlock()
		if len(rec.History) != len(h.Entries) || rec.Trades != nil {
			t.Fatalf("saved %d entries of %d", len(rec.History), len(h.Entries))
		}
	})

	t.Run("SourceQuiet", func(t *testing.T) {
		e.t = t
		src.mu.Lock()
		src.fail = true
		src.mu.Unlock()
		e.x.feedOnce(time.Now())
		if !houseQuotes() {
			t.Fatal("quotes gone after one missed answer")
		}
		e.x.mu.Lock()
		e.x.feed.coins[chain].at = time.Now().Add(-feedStale - time.Minute)
		e.x.mu.Unlock()
		e.x.feedOnce(time.Now())
		if houseQuotes() {
			t.Fatal("still quoting with no price for over five minutes")
		}
		var info InfoResp
		e.ok(e.alice.call("/v1/info", InfoReq{chain}, &info))
		if price() != real || !strings.Contains(info.Note, "haven't answered") {
			t.Fatalf("price %s, note %q", fmtPrice(price()), info.Note)
		}
		src.mu.Lock()
		src.fail = false
		src.mu.Unlock()
		e.x.feedOnce(time.Now())
		if !houseQuotes() {
			t.Fatal("no quotes once the source answers again")
		}
	})

	t.Run("SavedAndLoaded", func(t *testing.T) {
		e.t = t
		dir := t.TempDir()
		e.x.mu.Lock()
		rec := e.x.record()
		e.x.file = filepath.Join(dir, "exchange.json")
		e.x.saveCandles(time.Now(), true)
		e.x.file = ""
		want := len(e.x.candles[chain]["1m"])
		e.x.mu.Unlock()
		if p := rec.Prices; p == nil || !p.On || len(p.Live) != 1 || p.Live[0] != chain || rec.PriceUnit != perDollar {
			t.Fatalf("saved: %+v %d", rec.Prices, rec.PriceUnit)
		}
		x2 := &Exchange{chains: e.x.chains, evm: e.x.evm}
		x2.feedLoad(rec.Prices)
		x2.loadCandles(filepath.Join(dir, "exchange.json"))
		if !x2.feedLive(chain) || len(x2.candles[chain]["1m"]) != want || !x2.feedStale(chain, time.Now()) {
			t.Fatalf("loaded: live %v, %d candles", x2.feedLive(chain), len(x2.candles[chain]["1m"]))
		}
		x3 := &Exchange{chains: e.x.chains, evm: e.x.evm}
		x3.feedLoad(&feedRec{On: false})
		x3.DefaultPrices() // doesn't replace what the operator chose
		if x3.feed.On {
			t.Fatal("DefaultPrices replaced the operator's choice")
		}
		// Saved while the coin had test prices (the program stopped after the
		// switch, before the next save) and loaded while it follows the real
		// market: those candles go, as at the switch.
		e.x.mu.Lock()
		live := e.x.feed.live
		e.x.feed.live = map[string]bool{}
		e.x.file = filepath.Join(dir, "exchange.json")
		e.x.saveCandles(time.Now(), true)
		e.x.file, e.x.feed.live = "", live
		e.x.mu.Unlock()
		x4 := &Exchange{chains: e.x.chains, evm: e.x.evm}
		x4.feedLoad(rec.Prices)
		x4.loadCandles(filepath.Join(dir, "exchange.json"))
		if len(x4.candles[chain]) != 0 {
			t.Fatal("test-price candles kept for a coin that now follows the real market")
		}
	})

	t.Run("BackToTestPrices", func(t *testing.T) {
		e.t = t
		e.x.SetPrices(false)
		if price() != real {
			t.Fatal("the price jumped when switching off")
		}
		e.ok(func() error { _, err := e.x.admin(AdminReq{Chain: chain, Price: real * 2}); return err }())
		if price() != real*2 {
			t.Fatal("the operator can't set the price by hand")
		}
		var info InfoResp
		e.ok(e.alice.call("/v1/info", InfoReq{chain}, &info))
		if info.Live || !strings.Contains(info.Note, "Test prices") {
			t.Fatalf("info: %+v", info)
		}
		asked := src.asked
		e.x.feedOnce(time.Now())
		if src.asked != asked || price() != real*2 {
			t.Fatal("the feed ran while off")
		}
	})

	t.Run("OldWalletRefused", func(t *testing.T) {
		e.t = t
		id, err := e.alice.vaultID(chain)
		e.ok(err)
		e.refused(e.alice.call("/v1/book/place", PlaceReq{Account: e.alice.Account, Chain: chain, VaultID: id, Side: "sell", Price: 65000, Sats: lot}, &PlaceResp{}), "older than the exchange")
	})
}

// slowHistory answers prices at once but holds every candle request until
// released, like a slow first download of the history.
type slowHistory struct {
	fakeSource
	release chan struct{}
}

func (s *slowHistory) candles(sym string, iv candleIv, from, to int64) ([]candle, error) {
	<-s.release
	return s.fakeSource.candles(sym, iv, from, to)
}

// TestPricesWhileFilling: the feed loop keeps the price up to date while the
// history is still downloading.
func TestPricesWhileFilling(t *testing.T) {
	x, err := NewExchange(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	x.chains["btc"] = &xChain{purse: &purse{id: "btc"}, xCoin: xCoin{price: dollars(65000), mode: "honest"}}
	src := &slowHistory{fakeSource: fakeSource{prices: map[string]int64{"BTC": dollars(47000)}}, release: make(chan struct{})}
	defer x.SetPrices(false) // the loop then does nothing
	defer close(src.release)
	x.SetPrices(true)
	x.StartPrices(src)
	price := func() int64 { x.mu.Lock(); defer x.mu.Unlock(); p, _, _ := x.priceOf("btc"); return p }
	waitFor := func(want int64) {
		for end := time.Now().Add(5 * time.Second); price() != want; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("price %s, want %s", fmtPrice(price()), fmtPrice(want))
			}
		}
	}
	waitFor(dollars(47000)) // the first real price
	src.set("BTC", dollars(47100))
	x.feed.kick <- struct{}{} // ask again now rather than in feedEvery
	waitFor(dollars(47100))   // while the history is still waiting
}

// listedSource has history only from listed on (a coin listed then).
type listedSource struct {
	fakeSource
	listed int64
}

func (s *listedSource) candles(sym string, iv candleIv, from, to int64) ([]candle, error) {
	if to <= s.listed {
		s.mu.Lock()
		s.asked++
		s.mu.Unlock()
		return nil, nil
	}
	return s.fakeSource.candles(sym, iv, max(from, (s.listed+iv.Secs-1)/iv.Secs*iv.Secs), to)
}

// TestCandleWeeksMonths: weeks and months made from days, the "all" view,
// and where a coin's history starts at the source.
func TestCandleWeeksMonths(t *testing.T) {
	day := func(y int, m time.Month, d int) int64 { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix() }
	wed := time.Date(2026, 12, 9, 15, 4, 5, 0, time.UTC).Unix()
	if periodStart("1w", wed) != day(2026, 12, 7) || periodStart("1w", day(2026, 12, 7)) != day(2026, 12, 7) ||
		periodStart("1w", day(2026, 12, 6)) != day(2026, 11, 30) || periodStart("1mo", wed) != day(2026, 12, 1) {
		t.Fatal("periodStart")
	}
	var days []candle
	for d := day(2026, 11, 28); d <= day(2026, 12, 9); d += 86400 {
		p := (d - day(2026, 11, 28)) / 86400 // 0..11
		days = append(days, candle{d, 100 + p, 110 + p, 90 + p, 101 + p, 5})
	}
	w := aggregate(days, "1w")
	if len(w) != 3 || w[0] != (candle{day(2026, 11, 23), 100, 111, 90, 102, 10}) ||
		w[1] != (candle{day(2026, 11, 30), 102, 118, 92, 109, 35}) || w[2] != (candle{day(2026, 12, 7), 109, 121, 99, 112, 15}) {
		t.Fatalf("weeks: %+v", w)
	}
	if m := aggregate(days, "1mo"); len(m) != 2 || m[0] != (candle{day(2026, 11, 1), 100, 112, 90, 103, 15}) || m[1].T != day(2026, 12, 1) || m[1].C != 112 {
		t.Fatalf("months: %+v", m)
	}

	x, err := NewExchange(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	x.chains["btc"] = &xChain{purse: &purse{id: "btc"}, xCoin: xCoin{price: dollars(65000), mode: "honest"}}
	for _, c := range []struct {
		n    int
		want string
	}{{150, "1d"}, {1000, "1w"}, {2000, "1mo"}} {
		var ds []candle
		for i := 0; i < c.n; i++ {
			ds = append(ds, candle{day(2020, 1, 1) + int64(i)*86400, 1, 1, 1, 1, 0})
		}
		x.candles = map[string]candleSet{"btc": {"1d": ds}}
		r, err := x.candlesView(CandlesReq{Chain: "btc", Interval: "all"})
		if err != nil || r.Interval != c.want || len(r.Candles) == 0 || len(r.Candles) > allMost || r.Candles[0].T != periodStart(c.want, day(2020, 1, 1)) {
			t.Fatalf("all of %d days: %s, %d candles, %v", c.n, r.Interval, len(r.Candles), err)
		}
	}
	if _, err := x.candlesView(CandlesReq{Chain: "btc", Interval: "2w"}); err == nil {
		t.Fatal("an unknown interval was answered")
	}

	// A coin listed 400 days ago: the history is filled from then, and the
	// start is remembered (and saved), so it isn't asked for again.
	oldPause := feedPause
	feedPause = 0
	defer func() { feedPause = oldPause }()
	now := time.Now()
	listed := now.Unix()/86400*86400 - 400*86400
	src := &listedSource{fakeSource: fakeSource{prices: map[string]int64{"BTC": dollars(47000)}}, listed: listed}
	x.candles = nil
	x.UsePriceSources(src)
	x.SetPrices(true)
	x.feedOnce(now)
	x.mu.Lock()
	ds, from := x.candles["btc"]["1d"], x.histFrom["btc"]
	x.mu.Unlock()
	if len(ds) != 401 || ds[0].T != listed || from != listed {
		t.Fatalf("%d days from %d, history from %d (listed %d)", len(ds), ds[0].T, from, listed)
	}
	// 5 requests each for minutes, quarters and hours; days: 300, then the
	// 100 since the listing, then one with nothing, which ends it (without
	// that, 19 for the days).
	if src.asked < 15 || src.asked > 19 {
		t.Fatalf("%d requests", src.asked)
	}
	x.mu.Lock()
	x.feed.filled["btc"] = false
	x.mu.Unlock()
	src.asked = 0
	x.feedOnce(now)
	if src.asked > 4 { // the current period of each interval, no more
		t.Fatalf("asked %d more times", src.asked)
	}
}

// TestHistoryResult: the trading result per coin, old trades kept as totals,
// and the value chart thinned.
func TestHistoryResult(t *testing.T) {
	k := dollars(1000)
	buy := func(sats, price int64) hEntry {
		return hEntry{Kind: "buy", Chain: "btc", Sats: sats, Price: price, Cents: orderCost(sats, price)}
	}
	sell := func(sats, price int64) hEntry {
		return hEntry{Kind: "sell", Chain: "btc", Sats: sats, Price: price, Cents: orderCost(sats, price)}
	}
	// Bought 1 at $40,000, sold half at $50,000, now $45,000: +$5,000 on the
	// half sold and +$2,500 on the half kept.
	es := []hEntry{buy(unit, 40*k), {Kind: "cash", Cents: 1_000_000}, sell(unit/2, 50*k)}
	cs, sum, _ := historyCoins(es, nil, map[string]int64{"btc": 45 * k})
	if len(cs) != 1 || cs[0].Result != 750_000 || sum != 750_000 || cs[0].AvgBuy != 40*k || cs[0].AvgSell != 50*k || cs[0].Trades != 2 {
		t.Fatalf("%+v %d", cs, sum)
	}
	// Selling coins that weren't bought here: compared with keeping them.
	cs, sum, _ = historyCoins([]hEntry{sell(unit, 50*k)}, nil, map[string]int64{"btc": 45 * k})
	if sum != 500_000 || cs[0].AvgBuy != 0 {
		t.Fatalf("%+v %d", cs, sum)
	}
	// No price now: no result for that coin.
	if cs, sum, _ = historyCoins(es, nil, map[string]int64{}); !cs[0].NoPrice || sum != 0 {
		t.Fatalf("%+v %d", cs, sum)
	}
	// Past histKeep the oldest entries go, and their trades stay in the result.
	w := &Wallet{mu: &sync.Mutex{}}
	w.addHist(buy(unit, 40*k))
	for i := 0; i < histKeep; i++ {
		w.addHist(hEntry{Kind: "cash", Cents: 1})
	}
	w.addHist(sell(unit/2, 50*k))
	h := w.History(AccountView{Holdings: []Holding{{Chain: "btc", Price: 45 * k}}})
	if len(h.Entries) != histKeep || h.Older != 1 || h.Result != 750_000 {
		t.Fatalf("%d entries, %d older, result %d", len(h.Entries), h.Older, h.Result)
	}
	// The value chart: every point of two days, then hours, then days.
	now := int64(100 * 86400)
	var vs []hValue
	for s := now - 90*86400; s <= now; s += 600 {
		vs = append(vs, hValue{s, s})
	}
	th := thinValues(vs, now)
	recent, hours := 0, map[int64]bool{}
	for i, v := range th {
		if i > 0 && v.T <= th[i-1].T {
			t.Fatal("out of order")
		}
		switch age := now - v.T; {
		case age <= 2*86400:
			recent++
		case age <= 60*86400:
			if hours[v.T/3600] {
				t.Fatal("two points in one hour")
			}
			hours[v.T/3600] = true
		}
	}
	if recent != 2*144+1 || len(hours) < 58*24-1 || len(th) > 2*144+1+58*24+31+2 || th[len(th)-1].T != now {
		t.Fatalf("%d points: %d recent, %d hours", len(th), recent, len(hours))
	}
}

// TestSourceAnswers reads the two price sources' answers as they really write
// them: Kraken's times are plain numbers inside its own envelope (read as
// floats they'd be 1.798e+09, and every candle was thrown away once).
func TestSourceAnswers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/0/public/OHLC":
			io.WriteString(w, `{"error":[],"result":{"XXBTZUSD":[[1798059180,"47002.1","47030.1","47002.0","47025.6","47015.0","10.93588887",189],[1798059240,"47024.9","47078.5","47013.9","47064.1","47041.0","10.36040454",184],[1798059300,"47064.2","47094.4","47057.5","47057.5","47071.5","0.72572746",77]],"last":1798102320}}`)
		case "/0/public/Ticker":
			io.WriteString(w, `{"error":[],"result":{"XXBTZUSD":{"a":["48002.40000","1","1.000"],"c":["48002.30000","0.00100000"]}}}`)
		case "/products/BTC-USD/candles":
			io.WriteString(w, `[[1798059240,47013.9,47078.5,47024.9,47064.1,10.36040454],[1798059180,47002,47030.1,47002.1,47025.6,10.9]]`)
		case "/products/BTC-USD/ticker":
			io.WriteString(w, `{"price":"48002.3","size":"0.001"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	want := candle{T: 1798059240, O: 47_024_900_000, H: 47_078_500_000, L: 47_013_900_000, C: 47_064_100_000}
	for _, s := range []priceSource{kraken{srv.URL}, coinbase{srv.URL}} {
		if p, err := s.price("BTC"); err != nil || p != 48_002_300_000 {
			t.Errorf("%s: price %d, %v", s.name(), p, err)
		}
		cs, err := s.candles("BTC", candleIvs[0], 1798059180, 1798059300)
		if err != nil || len(cs) != 2 {
			t.Errorf("%s: %d candles, %v; want 2", s.name(), len(cs), err)
			continue
		}
		found := false
		for _, c := range cs {
			found = found || c == want
		}
		if !found {
			t.Errorf("%s: got %+v, want %+v among them", s.name(), cs, want)
		}
	}
}
