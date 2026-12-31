//go:build !js

package main

// Prices with decimals, the price history, and real-world prices from a
// stand-in price source (the tests never ask the real ones).

import (
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
)

// fakeSource stands in for Coinbase and Kraken.
type fakeSource struct {
	mu     sync.Mutex
	prices map[string]int64
	fail   bool
	asked  int // candle requests
}

func (f *fakeSource) Name() string { return "Test source" }
func (f *fakeSource) Most() int    { return 300 }
func (f *fakeSource) Depth() int   { return 0 }

func (f *fakeSource) Price(sym string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail || f.prices[sym] == 0 {
		return 0, errors.New("no answer")
	}
	return f.prices[sym], nil
}

func (f *fakeSource) Candles(sym string, iv exchange.CandleIv, from, to int64) ([]talk.Candle, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked++
	if f.fail {
		return nil, errors.New("no answer")
	}
	p := f.prices[sym]
	var out []talk.Candle
	for t := from; t < to && len(out) < f.Most(); t += iv.Secs {
		out = append(out, talk.Candle{T: t, O: p, H: p + p/100, L: p - p/100, C: p})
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
	oldPause := exchange.FeedPause
	exchange.FeedPause = 0
	defer func() { exchange.FeedPause = oldPause }()
	e := newBookEnv(t, chain)
	e.open(e.alice)
	e.open(e.bob)
	e.mine()
	e.capacity(e.bob) // Bob needs the exchange's coins in his vault to buy
	e.mine()
	e.mine()
	e.ok(e.x.SetMaker(exchange.MakerSetReq{On: true, Levels: []int64{50, 100, 200}, USD: 1000, Step: 20}))
	sym := exchange.MarketSymbol[chain]
	real := e.price * 3 / 4 // the real market is 25% below the test price
	src := &fakeSource{prices: map[string]int64{sym: real}}
	e.x.UsePriceSources(src)
	const lot = 1_000_000
	price := func() int64 { p, _, _ := e.x.PriceOf(chain); return p }
	houseQuotes := func() bool { e.x.Mu.Lock(); defer e.x.Mu.Unlock(); return e.x.HasHouseQuotes(chain) }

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
			t.Fatalf("price %s before the switch", basics.FmtPrice(price()))
		}
		e.x.FeedOnce(time.Now()) // off: nothing asked
		if price() != e.price || src.asked != 0 {
			t.Fatal("the feed ran while off")
		}
		// Alice's sale waits far above where the real price will be, Bob's
		// purchase a little below it.
		var err error
		far, err = e.alice.PlaceOrder(chain, "sell", e.price, lot)
		e.ok(err)
		// A stop-loss whose trigger the real price is already under.
		stop, err = e.alice.PlaceStop(chain, "sell", basics.RoundPrice(e.price*85/100), lot, basics.RoundPrice(e.price*9/10), false)
		e.ok(err)
		e.cash(e.bob, basics.OrderCost(lot, real))
		near, err = e.bob.PlaceOrder(chain, "buy", bobAt, lot)
		e.ok(err)
	})

	t.Run("SwitchToRealPrices", func(t *testing.T) {
		e.t = t
		e.x.SetPrices(true)
		e.x.FeedOnce(time.Now())
		if price() != real {
			t.Fatalf("price %s, want %s", basics.FmtPrice(price()), basics.FmtPrice(real))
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
		if len(b.Asks) == 0 || b.Asks[0].Price != exchange.QuotePrice(real, 50, "sell") || !strings.Contains(b.Maker, "real market") {
			t.Fatalf("the exchange's quotes don't follow the real price: %+v %q", b.Asks, b.Maker)
		}
		// The history is the source's, filled in for every interval.
		e.x.Mu.Lock()
		s := e.x.Candles[chain]
		for _, iv := range exchange.CandleIvs {
			if len(s[iv.Name]) != iv.Keep {
				t.Errorf("%s: %d candles, want %d", iv.Name, len(s[iv.Name]), iv.Keep)
			}
			for _, c := range s[iv.Name] {
				if c.O != real || c.C != real {
					t.Fatalf("%s: a candle from before the switch: %+v", iv.Name, c)
				}
			}
		}
		filled := e.x.Feed.Filled[chain]
		e.x.Mu.Unlock()
		if !filled {
			t.Fatal("not marked filled")
		}
		asked := src.asked
		e.x.FeedOnce(time.Now())
		if src.asked != asked {
			t.Fatal("filled in again")
		}
	})

	t.Run("PriceFollowsTheSource", func(t *testing.T) {
		e.t = t
		up := basics.RoundPrice(real + real/100)
		src.set(sym, up)
		e.x.FeedOnce(time.Now())
		if price() != up {
			t.Fatalf("price %s, want %s", basics.FmtPrice(price()), basics.FmtPrice(up))
		}
		b, err := e.bob.Book(chain)
		e.ok(err)
		if b.Asks[0].Price != exchange.QuotePrice(up, 50, "sell") {
			t.Fatalf("best ask %s, want %s", basics.FmtPrice(b.Asks[0].Price), basics.FmtPrice(exchange.QuotePrice(up, 50, "sell")))
		}
		// The maker's random step leaves it alone.
		e.x.Mu.Lock()
		e.x.Maker.Last = time.Time{}
		e.x.MakerTick(time.Now())
		e.x.Mu.Unlock()
		if price() != up {
			t.Fatal("the random step moved a real price")
		}
		e.refused(func() error { _, err := e.x.Admin(talk.AdminReq{Chain: chain, Price: basics.Dollars(1)}); return err }(), "follows the real market")
		var info talk.InfoResp
		e.ok(e.alice.Call("/v1/info", talk.InfoReq{Chain: chain}, &info))
		if !info.Live || !strings.Contains(info.Note, "Test source") || !strings.Contains(info.Note, "worth nothing") {
			t.Fatalf("info: %+v", info)
		}
		real = up
	})

	t.Run("FriendsTradeDoesntSetThePrice", func(t *testing.T) {
		e.t = t
		e.ok(e.x.SetMaker(exchange.MakerSetReq{On: false, Levels: []int64{50}, USD: 1000}))
		at := bobAt
		_, err := e.alice.PlaceOrder(chain, "sell", at, lot) // meets Bob's order
		e.ok(err)
		e.mine()
		e.bob.Tick()
		e.expectShare("Bob", e.bob, oneCoin-rules.CapacityFee(oneCoin)+lot)
		if price() != real {
			t.Fatalf("a trade between friends moved the real price to %s", basics.FmtPrice(price()))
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
		e.ok(e.x.SetMaker(exchange.MakerSetReq{On: true, Levels: []int64{50, 100, 200}, USD: 1000, Step: 20}))
	})

	t.Run("TradeNowOnTheChart", func(t *testing.T) {
		e.t = t
		if nodes.IsEVM(chain) {
			e.ok(e.alice.Order(chain, "sell", lot))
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
		h := e.alice.History(talk.AccountView{Holdings: []talk.Holding{{Chain: chain, Price: real}}})
		var sells []wallet.HEntry
		for _, x := range h.Entries {
			if x.Kind == "sell" {
				sells = append(sells, x)
			}
		}
		if len(sells) != 2 || !strings.HasPrefix(sells[0].Note, "order #") || sells[1].Note != "Trade now" || sells[1].Cents != basics.OrderCost(lot, real) {
			t.Fatalf("Alice's history: %+v", h.Entries)
		}
		want := sells[0].Cents + sells[1].Cents - basics.OrderCost(2*lot, real)
		if len(h.Coins) != 1 || h.Coins[0].Result != want || h.Result != want || h.Coins[0].Sold != 2*lot {
			t.Fatalf("result %+v, want %d", h.Coins, want)
		}
		e.alice.Mu.Lock()
		rec := e.alice.Record()
		e.alice.Mu.Unlock()
		if len(rec.History) != len(h.Entries) || rec.Trades != nil {
			t.Fatalf("saved %d entries of %d", len(rec.History), len(h.Entries))
		}
	})

	t.Run("SourceQuiet", func(t *testing.T) {
		e.t = t
		src.mu.Lock()
		src.fail = true
		src.mu.Unlock()
		e.x.FeedOnce(time.Now())
		if !houseQuotes() {
			t.Fatal("quotes gone after one missed answer")
		}
		e.x.Mu.Lock()
		e.x.Feed.Coins[chain].At = time.Now().Add(-exchange.FeedStale - time.Minute)
		e.x.Mu.Unlock()
		e.x.FeedOnce(time.Now())
		if houseQuotes() {
			t.Fatal("still quoting with no price for over five minutes")
		}
		var info talk.InfoResp
		e.ok(e.alice.Call("/v1/info", talk.InfoReq{Chain: chain}, &info))
		if price() != real || !strings.Contains(info.Note, "haven't answered") {
			t.Fatalf("price %s, note %q", basics.FmtPrice(price()), info.Note)
		}
		src.mu.Lock()
		src.fail = false
		src.mu.Unlock()
		e.x.FeedOnce(time.Now())
		if !houseQuotes() {
			t.Fatal("no quotes once the source answers again")
		}
	})

	t.Run("SavedAndLoaded", func(t *testing.T) {
		e.t = t
		dir := t.TempDir()
		e.x.Mu.Lock()
		rec := e.x.Record()
		e.x.File = filepath.Join(dir, "exchange.json")
		e.x.SaveCandles(time.Now(), true)
		e.x.File = ""
		want := len(e.x.Candles[chain]["1m"])
		e.x.Mu.Unlock()
		if p := rec.Prices; p == nil || !p.On || len(p.Live) != 1 || p.Live[0] != chain || rec.PriceUnit != basics.PerDollar {
			t.Fatalf("saved: %+v %d", rec.Prices, rec.PriceUnit)
		}
		x2 := &exchange.Exchange{Chains: e.x.Chains, EVM: e.x.EVM}
		x2.FeedLoad(rec.Prices)
		x2.LoadCandles(filepath.Join(dir, "exchange.json"))
		if !x2.FeedLive(chain) || len(x2.Candles[chain]["1m"]) != want || !x2.FeedStale(chain, time.Now()) {
			t.Fatalf("loaded: live %v, %d candles", x2.FeedLive(chain), len(x2.Candles[chain]["1m"]))
		}
		x3 := &exchange.Exchange{Chains: e.x.Chains, EVM: e.x.EVM}
		x3.FeedLoad(&exchange.FeedRec{On: false})
		x3.DefaultPrices() // doesn't replace what the operator chose
		if x3.Feed.On {
			t.Fatal("DefaultPrices replaced the operator's choice")
		}
		// Saved while the coin had test prices (the program stopped after the
		// switch, before the next save) and loaded while it follows the real
		// market: those candles go, as at the switch.
		e.x.Mu.Lock()
		live := e.x.Feed.Live
		e.x.Feed.Live = map[string]bool{}
		e.x.File = filepath.Join(dir, "exchange.json")
		e.x.SaveCandles(time.Now(), true)
		e.x.File, e.x.Feed.Live = "", live
		e.x.Mu.Unlock()
		x4 := &exchange.Exchange{Chains: e.x.Chains, EVM: e.x.EVM}
		x4.FeedLoad(rec.Prices)
		x4.LoadCandles(filepath.Join(dir, "exchange.json"))
		if len(x4.Candles[chain]) != 0 {
			t.Fatal("test-price candles kept for a coin that now follows the real market")
		}
	})

	t.Run("BackToTestPrices", func(t *testing.T) {
		e.t = t
		e.x.SetPrices(false)
		if price() != real {
			t.Fatal("the price jumped when switching off")
		}
		e.ok(func() error { _, err := e.x.Admin(talk.AdminReq{Chain: chain, Price: real * 2}); return err }())
		if price() != real*2 {
			t.Fatal("the operator can't set the price by hand")
		}
		var info talk.InfoResp
		e.ok(e.alice.Call("/v1/info", talk.InfoReq{Chain: chain}, &info))
		if info.Live || !strings.Contains(info.Note, "Test prices") {
			t.Fatalf("info: %+v", info)
		}
		asked := src.asked
		e.x.FeedOnce(time.Now())
		if src.asked != asked || price() != real*2 {
			t.Fatal("the feed ran while off")
		}
	})

	t.Run("OldWalletRefused", func(t *testing.T) {
		e.t = t
		id, err := e.alice.VaultID(chain)
		e.ok(err)
		e.refused(e.alice.Call("/v1/book/place", talk.PlaceReq{Account: e.alice.Account, Chain: chain, VaultID: id, Side: "sell", Price: 65000, Sats: lot}, &talk.PlaceResp{}), "older than the exchange")
	})
}

// slowHistory answers prices at once but holds every candle request until
// released, like a slow first download of the history.
type slowHistory struct {
	fakeSource
	release chan struct{}
}

func (s *slowHistory) Candles(sym string, iv exchange.CandleIv, from, to int64) ([]talk.Candle, error) {
	<-s.release
	return s.fakeSource.Candles(sym, iv, from, to)
}

// TestPricesWhileFilling: the feed loop keeps the price up to date while the
// history is still downloading.
func TestPricesWhileFilling(t *testing.T) {
	x, err := exchange.NewExchange(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	x.Chains["btc"] = &exchange.XChain{Purse: &nodes.Purse{ID: "btc"}, XCoin: exchange.XCoin{Price: basics.Dollars(65000), Mode: "honest"}}
	src := &slowHistory{fakeSource: fakeSource{prices: map[string]int64{"BTC": basics.Dollars(47000)}}, release: make(chan struct{})}
	defer x.SetPrices(false) // the loop then does nothing
	defer close(src.release)
	x.SetPrices(true)
	x.StartPrices(src)
	price := func() int64 { x.Mu.Lock(); defer x.Mu.Unlock(); p, _, _ := x.PriceOf("btc"); return p }
	waitFor := func(want int64) {
		for end := time.Now().Add(5 * time.Second); price() != want; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("price %s, want %s", basics.FmtPrice(price()), basics.FmtPrice(want))
			}
		}
	}
	waitFor(basics.Dollars(47000)) // the first real price
	src.set("BTC", basics.Dollars(47100))
	x.Feed.Kick <- struct{}{}      // ask again now rather than in feedEvery
	waitFor(basics.Dollars(47100)) // while the history is still waiting
}

// listedSource has history only from listed on (a coin listed then).
type listedSource struct {
	fakeSource
	listed int64
}

func (s *listedSource) Candles(sym string, iv exchange.CandleIv, from, to int64) ([]talk.Candle, error) {
	if to <= s.listed {
		s.mu.Lock()
		s.asked++
		s.mu.Unlock()
		return nil, nil
	}
	return s.fakeSource.Candles(sym, iv, max(from, (s.listed+iv.Secs-1)/iv.Secs*iv.Secs), to)
}

// TestCandleWeeksMonths: weeks and months made from days, the "all" view,
// and where a coin's history starts at the source.
func TestCandleWeeksMonths(t *testing.T) {
	day := func(y int, m time.Month, d int) int64 { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix() }
	wed := time.Date(2026, 12, 9, 15, 4, 5, 0, time.UTC).Unix()
	if exchange.PeriodStart("1w", wed) != day(2026, 12, 7) || exchange.PeriodStart("1w", day(2026, 12, 7)) != day(2026, 12, 7) ||
		exchange.PeriodStart("1w", day(2026, 12, 6)) != day(2026, 11, 30) || exchange.PeriodStart("1mo", wed) != day(2026, 12, 1) {
		t.Fatal("periodStart")
	}
	var days []talk.Candle
	for d := day(2026, 11, 28); d <= day(2026, 12, 9); d += 86400 {
		p := (d - day(2026, 11, 28)) / 86400 // 0..11
		days = append(days, talk.Candle{T: d, O: 100 + p, H: 110 + p, L: 90 + p, C: 101 + p, V: 5})
	}
	w := exchange.Aggregate(days, "1w")
	if len(w) != 3 || w[0] != (talk.Candle{T: day(2026, 11, 23), O: 100, H: 111, L: 90, C: 102, V: 10}) ||
		w[1] != (talk.Candle{T: day(2026, 11, 30), O: 102, H: 118, L: 92, C: 109, V: 35}) || w[2] != (talk.Candle{T: day(2026, 12, 7), O: 109, H: 121, L: 99, C: 112, V: 15}) {
		t.Fatalf("weeks: %+v", w)
	}
	if m := exchange.Aggregate(days, "1mo"); len(m) != 2 || m[0] != (talk.Candle{T: day(2026, 11, 1), O: 100, H: 112, L: 90, C: 103, V: 15}) || m[1].T != day(2026, 12, 1) || m[1].C != 112 {
		t.Fatalf("months: %+v", m)
	}

	x, err := exchange.NewExchange(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	x.Chains["btc"] = &exchange.XChain{Purse: &nodes.Purse{ID: "btc"}, XCoin: exchange.XCoin{Price: basics.Dollars(65000), Mode: "honest"}}
	for _, c := range []struct {
		n    int
		want string
	}{{150, "1d"}, {1000, "1w"}, {2000, "1mo"}} {
		var ds []talk.Candle
		for i := 0; i < c.n; i++ {
			ds = append(ds, talk.Candle{T: day(2020, 1, 1) + int64(i)*86400, O: 1, H: 1, L: 1, C: 1, V: 0})
		}
		x.Candles = map[string]exchange.CandleSet{"btc": {"1d": ds}}
		r, err := x.CandlesView(talk.CandlesReq{Chain: "btc", Interval: "all"})
		if err != nil || r.Interval != c.want || len(r.Candles) == 0 || len(r.Candles) > exchange.AllMost || r.Candles[0].T != exchange.PeriodStart(c.want, day(2020, 1, 1)) {
			t.Fatalf("all of %d days: %s, %d candles, %v", c.n, r.Interval, len(r.Candles), err)
		}
	}
	if _, err := x.CandlesView(talk.CandlesReq{Chain: "btc", Interval: "2w"}); err == nil {
		t.Fatal("an unknown interval was answered")
	}

	// A coin listed 400 days ago: the history is filled from then, and the
	// start is remembered (and saved), so it isn't asked for again.
	oldPause := exchange.FeedPause
	exchange.FeedPause = 0
	defer func() { exchange.FeedPause = oldPause }()
	now := time.Now()
	listed := now.Unix()/86400*86400 - 400*86400
	src := &listedSource{fakeSource: fakeSource{prices: map[string]int64{"BTC": basics.Dollars(47000)}}, listed: listed}
	x.Candles = nil
	x.UsePriceSources(src)
	x.SetPrices(true)
	x.FeedOnce(now)
	x.Mu.Lock()
	ds, from := x.Candles["btc"]["1d"], x.HistFrom["btc"]
	x.Mu.Unlock()
	if len(ds) != 401 || ds[0].T != listed || from != listed {
		t.Fatalf("%d days from %d, history from %d (listed %d)", len(ds), ds[0].T, from, listed)
	}
	// 5 requests each for minutes, quarters and hours; days: 300, then the
	// 100 since the listing, then one with nothing, which ends it (without
	// that, 19 for the days).
	if src.asked < 15 || src.asked > 19 {
		t.Fatalf("%d requests", src.asked)
	}
	x.Mu.Lock()
	x.Feed.Filled["btc"] = false
	x.Mu.Unlock()
	src.asked = 0
	x.FeedOnce(now)
	if src.asked > 4 { // the current period of each interval, no more
		t.Fatalf("asked %d more times", src.asked)
	}
}
