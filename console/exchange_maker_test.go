//go:build !js

package main

// Market maker tests (exchange_maker.go): the exchange's own quotes on the order
// book, fills against them, friends first at the same price, waiting orders
// filled when the price moves, the off switches, saving, and prices that move
// by themselves.

import (
	"math/rand"
	"testing"
	"time"
)

func TestMakerPrices(t *testing.T) {
	for _, c := range []struct {
		price, level int64
		side         string
		want         int64
	}{
		{dollars(65000), 50, "sell", dollars(65325)}, {dollars(65000), 50, "buy", dollars(64675)},
		{dollars(65000), 200, "sell", dollars(66300)}, {dollars(65000), 200, "buy", dollars(63700)},
		{dollars(100), 50, "sell", 100_500_000}, {dollars(100), 50, "buy", 99_500_000},
		{60_910, 50, "sell", 61_215}, {60_910, 50, "buy", 60_605}, // $0.06091: rounded away from the price
		{65_000_005_000, 50, "sell", 65_325_010_000}, {65_000_005_000, 50, "buy", 64_675_000_000}, // to the cent
		{100, 50, "sell", 101}, {100, 50, "buy", 99}, // $0.0001: at least one tick away
		{30, 50, "sell", 31}, {30, 50, "buy", 29}, // 3.3%: within the level + 5%
		{1, 50, "sell", 0}, {1, 50, "buy", 0}, // two millionths or none is too far from one
	} {
		if got := quotePrice(c.price, c.level, c.side); got != c.want {
			t.Errorf("quotePrice(%d, %d, %s) = %d, want %d", c.price, c.level, c.side, got, c.want)
		}
	}
	for _, c := range []struct {
		price, step int64
		u           float64
		want        int64
	}{
		{dollars(65000), 20, 0.5, dollars(65130)}, {dollars(65000), -20, 0.5, dollars(64870)}, {dollars(65000), 0, 0.5, dollars(65000)},
		{60_910, 20, 0.5, 61_032}, {60_910, 20, 0.9, 61_031}, // 61,031.82: up one tick four times in five
		{100, 20, 0.1, 101}, {100, 20, 0.5, 100}, // 100.2: up a tick one time in five
		{1, 20, 0, 1}, {1, -20, 0.99, 1}, // a coin at one millionth doesn't move: a tick is 100%
	} {
		if got := walkPrice(c.price, c.step, c.u); got != c.want {
			t.Errorf("walkPrice(%d, %d, %v) = %d, want %d", c.price, c.step, c.u, got, c.want)
		}
	}
	if fmtPercent(50) != "0.5%" || fmtPercent(200) != "2%" || fmtPercent(125) != "1.25%" {
		t.Errorf("fmtPercent: %s %s %s", fmtPercent(50), fmtPercent(200), fmtPercent(125))
	}
	x := &Exchange{chains: map[string]*xChain{}, evm: map[string]*xEth{}}
	for _, r := range []MakerSetReq{
		{On: true, USD: 1000},
		{On: true, Levels: []int64{0}, USD: 1000},
		{On: true, Levels: []int64{50, 100, 200, 300, 400, 500}, USD: 1000},
		{On: true, Levels: []int64{50}, USD: 0},
		{On: true, Levels: []int64{50}, USD: 1000, Step: 501},
	} {
		if x.SetMaker(r) == nil {
			t.Errorf("SetMaker(%+v) wasn't refused", r)
		}
	}
}

func TestMakerBitcoin(t *testing.T)  { runMaker(t, "btc") }
func TestMakerLitecoin(t *testing.T) { runMaker(t, "ltc") }
func TestMakerEthereum(t *testing.T) { runMaker(t, "eth") }
func TestMakerBitcoinHidden(t *testing.T) {
	bookHidden = true
	defer func() { bookHidden = false }()
	runMaker(t, "btc")
}
func TestMakerEthereumQuantum(t *testing.T) {
	bookPQ = true
	defer func() { bookPQ = false }()
	runMaker(t, "eth")
}

func runMaker(t *testing.T, chain string) {
	e := newBookEnv(t, chain)
	e.open(e.alice)
	e.open(e.bob)
	e.mine()
	e.capacity(e.bob) // Bob needs the exchange's coins in his vault to buy
	e.mine()
	e.mine()
	e.ok(e.x.SetMaker(MakerSetReq{On: true, Levels: []int64{50, 100, 200}, USD: 1000}))
	price := e.price
	const lot = 1_000_000 // 0.01 of a coin

	levels := func(b BookResp) (asks, bids []BookLevel) {
		for _, l := range b.Asks {
			if l.House > 0 {
				asks = append(asks, l)
			}
		}
		for _, l := range b.Bids {
			if l.House > 0 {
				bids = append(bids, l)
			}
		}
		return
	}

	t.Run("QuotesInTheBook", func(t *testing.T) {
		e.t = t
		b, err := e.alice.Book(chain)
		e.ok(err)
		asks, bids := levels(b)
		want := map[string]map[int64]bool{"sell": {}, "buy": {}} // rounded to a tick: two levels can land on one price
		for _, s := range []string{"sell", "buy"} {
			for _, l := range []int64{50, 100, 200} {
				want[s][quotePrice(price, l, s)] = true
			}
		}
		if len(asks) != len(want["sell"]) || len(bids) != len(want["buy"]) || len(asks) == 0 || b.Maker == "" {
			t.Fatalf("book: asks %+v, bids %+v, note %q", b.Asks, b.Bids, b.Maker)
		}
		if asks[0].Price != quotePrice(price, 50, "sell") || bids[0].Price != quotePrice(price, 50, "buy") {
			t.Fatalf("best quotes %d / %d around %d", asks[0].Price, bids[0].Price, price)
		}
		if want := coinsFor(1000*100, asks[0].Price); asks[0].Sats != want || asks[0].House != want {
			t.Fatalf("quote size %d, want %d", asks[0].Sats, want)
		}
		if len(b.Mine) != 0 {
			t.Fatalf("the exchange's quotes show as Alice's own orders: %+v", b.Mine)
		}
		e.refused(e.alice.CancelOrder(0), "Unknown order")
	})

	t.Run("SellIntoTheExchangesBid", func(t *testing.T) {
		e.t = t
		bid := quotePrice(price, 50, "buy")
		cash, share := e.x.Cash(e.alice.Account), e.share(e.alice)
		// Alice asks a little less than the exchange's best bid: she gets its price.
		_, err := e.alice.PlaceOrder(chain, "sell", bid-1, lot)
		e.ok(err)
		e.expectShare("Alice", e.alice, share-lot)
		if got := e.x.Cash(e.alice.Account) - cash; got != orderCost(lot, bid) {
			t.Fatalf("Alice's cash went up by %s, want %s", fmtUSD(got), fmtUSD(orderCost(lot, bid)))
		}
		if p, _, _ := e.x.priceOf(chain); p != price {
			t.Fatalf("a fill against the exchange moved the price to %d", p)
		}
		for _, o := range e.alice.Orders() {
			if o.Left != 0 {
				t.Fatalf("Alice's order isn't filled: %+v", o)
			}
		}
	})

	t.Run("BuyFromTheExchangesAsk", func(t *testing.T) {
		e.t = t
		ask := quotePrice(price, 50, "sell")
		e.cash(e.bob, orderCost(10*lot, ask))
		cash, share := e.x.Cash(e.bob.Account), e.share(e.bob)
		_, err := e.bob.PlaceOrder(chain, "buy", ask, lot)
		e.ok(err)
		e.expectShare("Bob", e.bob, share+lot)
		if got := cash - e.x.Cash(e.bob.Account); got != tradeCost(true, lot, ask) {
			t.Fatalf("Bob's cash went down by %s, want %s", fmtUSD(got), fmtUSD(tradeCost(true, lot, ask)))
		}
	})

	t.Run("FriendsFirst", func(t *testing.T) {
		e.t = t
		ask := quotePrice(price, 50, "sell")
		aShare, bShare := e.share(e.alice), e.share(e.bob)
		before, _ := e.alice.Book(chain)
		house, _ := levels(before)
		_, err := e.alice.PlaceOrder(chain, "sell", ask, lot) // the same price as the exchange's quote, later
		e.ok(err)
		_, err = e.bob.PlaceOrder(chain, "buy", ask, lot)
		e.ok(err)
		e.alice.Tick()
		e.expectShare("Alice", e.alice, aShare-lot)
		e.expectShare("Bob", e.bob, bShare+lot)
		after, _ := e.alice.Book(chain)
		if h, _ := levels(after); h[0].House != house[0].House {
			t.Fatalf("the exchange's quote was used before Alice's order: %d left, was %d", h[0].House, house[0].House)
		}
		if after.Price != ask {
			t.Fatalf("a trade between friends didn't set the price: %d, want %d", after.Price, ask)
		}
		e.ok(func() error { _, err := e.x.admin(AdminReq{Chain: chain, Price: price}); return err }())
	})

	t.Run("WaitingOrderFillsWhenThePriceMoves", func(t *testing.T) {
		e.t = t
		high := price + price*3/100 // above every quote: it waits
		cash, share := e.x.Cash(e.alice.Account), e.share(e.alice)
		_, err := e.alice.PlaceOrder(chain, "sell", high, lot)
		e.ok(err)
		e.expectShare("Alice", e.alice, share)
		// The price goes up 6%: the exchange's new bids reach Alice's order,
		// which fills at her own price.
		_, err = e.x.admin(AdminReq{Chain: chain, Price: price + price*6/100})
		e.ok(err)
		e.alice.Tick()
		e.expectShare("Alice", e.alice, share-lot)
		if got := e.x.Cash(e.alice.Account) - cash; got != orderCost(lot, high) {
			t.Fatalf("Alice's cash went up by %s, want %s (her own price)", fmtUSD(got), fmtUSD(orderCost(lot, high)))
		}
		_, err = e.x.admin(AdminReq{Chain: chain, Price: price})
		e.ok(err)
	})

	t.Run("OffSwitches", func(t *testing.T) {
		e.t = t
		e.ok(e.x.SetMaker(MakerSetReq{On: true, Levels: []int64{50}, USD: 1000, Off: map[string]bool{chain: true}}))
		b, _ := e.alice.Book(chain)
		if a, bb := levels(b); len(a)+len(bb) != 0 || b.Maker != "" {
			t.Fatalf("quotes on a coin that's off: %+v %+v", a, bb)
		}
		e.ok(e.x.SetMaker(MakerSetReq{On: true, Levels: []int64{50}, USD: 1000}))
		b, _ = e.alice.Book(chain)
		if a, bb := levels(b); len(a) != 1 || len(bb) != 1 {
			t.Fatalf("one level each side: %+v %+v", a, bb)
		}
		_, err := e.x.admin(AdminReq{Chain: chain, Mode: "offline"})
		e.ok(err)
		e.x.mu.Lock()
		n := len(e.x.books[chain].orders)
		for _, o := range e.x.books[chain].orders {
			if o.house {
				t.Errorf("a quote while the exchange is offline: %+v", o)
			}
		}
		e.x.mu.Unlock()
		_, err = e.x.admin(AdminReq{Chain: chain, Mode: "honest"})
		e.ok(err)
		e.ok(e.x.SetMaker(MakerSetReq{On: false, Levels: []int64{50}, USD: 1000}))
		e.x.mu.Lock()
		if len(e.x.books[chain].orders) != n {
			t.Errorf("%d orders with the market maker off, want %d", len(e.x.books[chain].orders), n)
		}
		e.x.mu.Unlock()
	})

	t.Run("SavedWithoutItsQuotes", func(t *testing.T) {
		e.t = t
		e.ok(e.x.SetMaker(MakerSetReq{On: true, Levels: []int64{50, 100}, USD: 500, Step: 10, Off: map[string]bool{"ltc": true}}))
		e.x.mu.Lock()
		rec := e.x.record()
		e.x.mu.Unlock()
		if m := rec.Maker; m == nil || !m.On || len(m.Levels) != 2 || m.USD != 500 || m.Step != 10 {
			t.Fatalf("saved setting: %+v", rec.Maker)
		}
		for _, o := range rec.Books[chain].Orders {
			if o.Account == "" {
				t.Fatalf("a quote was saved: %+v", o)
			}
		}
		x2 := &Exchange{chains: e.x.chains, evm: e.x.evm}
		x2.makerLoad(rec.Maker)
		if v := x2.makerView(); v == nil || !v.On || v.USD != 500 || v.Step != 10 || len(v.Levels) != 2 {
			t.Fatalf("loaded setting: %+v", v)
		}
		x3 := &Exchange{chains: e.x.chains, evm: e.x.evm}
		x3.DefaultMaker()
		if v := x3.makerView(); v == nil || !v.On || v.Step != 20 || len(v.Levels) != 3 {
			t.Fatalf("default setting: %+v", v)
		}
		x2.DefaultMaker() // doesn't replace what the operator set
		if v := x2.makerView(); v.USD != 500 {
			t.Fatalf("DefaultMaker replaced a saved setting: %+v", v)
		}
	})

	t.Run("PricesMoveByThemselves", func(t *testing.T) {
		e.t = t
		e.ok(e.x.SetMaker(MakerSetReq{On: true, Levels: []int64{50}, USD: 1000, Step: 100}))
		e.x.mu.Lock()
		defer e.x.mu.Unlock()
		e.x.maker.rnd = rand.New(rand.NewSource(1))
		now := time.Now()
		e.x.maker.last = time.Time{}
		moved := 0
		for i := 0; i < 30; i++ {
			before, _, _ := e.x.priceOf(chain)
			e.x.makerTick(now)
			e.x.makerTick(now.Add(time.Second)) // not again within the minute
			after, _, _ := e.x.priceOf(chain)
			if d := abs64(after - before); d*10000 > 100*before+10000 {
				t.Fatalf("price moved from %d to %d in one minute", before, after)
			}
			if after != before {
				moved++
			}
			now = now.Add(time.Minute)
		}
		if moved < 5 {
			t.Fatalf("the price moved only %d times in 30 minutes", moved)
		}
		p, _, _ := e.x.priceOf(chain)
		var asks int
		for _, o := range e.x.books[chain].orders {
			if o.house && o.side == "sell" && o.status == "open" {
				asks++
				if o.price != quotePrice(p, 50, "sell") {
					t.Fatalf("quote %d doesn't follow the price %d", o.price, p)
				}
			}
		}
		if asks != 1 {
			t.Fatalf("%d asks from the exchange, want 1", asks)
		}
	})
}
