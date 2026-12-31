//go:build !js

package main

// Market maker tests (exchange/maker.go): the exchange's own quotes on the order
// book, fills against them, friends first at the same price, waiting orders
// filled when the price moves, the off switches, saving, and prices that move
// by themselves.

import (
	"math/rand"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/exchange"
	"castlekeep-console/talk"
)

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
	e.ok(e.x.SetMaker(exchange.MakerSetReq{On: true, Levels: []int64{50, 100, 200}, USD: 1000}))
	price := e.price
	const lot = 1_000_000 // 0.01 of a coin

	levels := func(b talk.BookResp) (asks, bids []talk.BookLevel) {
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
				want[s][exchange.QuotePrice(price, l, s)] = true
			}
		}
		if len(asks) != len(want["sell"]) || len(bids) != len(want["buy"]) || len(asks) == 0 || b.Maker == "" {
			t.Fatalf("book: asks %+v, bids %+v, note %q", b.Asks, b.Bids, b.Maker)
		}
		if asks[0].Price != exchange.QuotePrice(price, 50, "sell") || bids[0].Price != exchange.QuotePrice(price, 50, "buy") {
			t.Fatalf("best quotes %d / %d around %d", asks[0].Price, bids[0].Price, price)
		}
		if want := basics.CoinsFor(1000*100, asks[0].Price); asks[0].Sats != want || asks[0].House != want {
			t.Fatalf("quote size %d, want %d", asks[0].Sats, want)
		}
		if len(b.Mine) != 0 {
			t.Fatalf("the exchange's quotes show as Alice's own orders: %+v", b.Mine)
		}
		e.refused(e.alice.CancelOrder(0), "Unknown order")
	})

	t.Run("SellIntoTheExchangesBid", func(t *testing.T) {
		e.t = t
		bid := exchange.QuotePrice(price, 50, "buy")
		cash, share := e.x.Cash(e.alice.Account), e.share(e.alice)
		// Alice asks a little less than the exchange's best bid: she gets its price.
		_, err := e.alice.PlaceOrder(chain, "sell", bid-1, lot)
		e.ok(err)
		e.expectShare("Alice", e.alice, share-lot)
		if got := e.x.Cash(e.alice.Account) - cash; got != basics.OrderCost(lot, bid) {
			t.Fatalf("Alice's cash went up by %s, want %s", basics.FmtUSD(got), basics.FmtUSD(basics.OrderCost(lot, bid)))
		}
		if p, _, _ := e.x.PriceOf(chain); p != price {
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
		ask := exchange.QuotePrice(price, 50, "sell")
		e.cash(e.bob, basics.OrderCost(10*lot, ask))
		cash, share := e.x.Cash(e.bob.Account), e.share(e.bob)
		_, err := e.bob.PlaceOrder(chain, "buy", ask, lot)
		e.ok(err)
		e.expectShare("Bob", e.bob, share+lot)
		if got := cash - e.x.Cash(e.bob.Account); got != basics.TradeCost(true, lot, ask) {
			t.Fatalf("Bob's cash went down by %s, want %s", basics.FmtUSD(got), basics.FmtUSD(basics.TradeCost(true, lot, ask)))
		}
	})

	t.Run("FriendsFirst", func(t *testing.T) {
		e.t = t
		ask := exchange.QuotePrice(price, 50, "sell")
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
		e.ok(func() error { _, err := e.x.Admin(talk.AdminReq{Chain: chain, Price: price}); return err }())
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
		_, err = e.x.Admin(talk.AdminReq{Chain: chain, Price: price + price*6/100})
		e.ok(err)
		e.alice.Tick()
		e.expectShare("Alice", e.alice, share-lot)
		if got := e.x.Cash(e.alice.Account) - cash; got != basics.OrderCost(lot, high) {
			t.Fatalf("Alice's cash went up by %s, want %s (her own price)", basics.FmtUSD(got), basics.FmtUSD(basics.OrderCost(lot, high)))
		}
		_, err = e.x.Admin(talk.AdminReq{Chain: chain, Price: price})
		e.ok(err)
	})

	t.Run("OffSwitches", func(t *testing.T) {
		e.t = t
		e.ok(e.x.SetMaker(exchange.MakerSetReq{On: true, Levels: []int64{50}, USD: 1000, Off: map[string]bool{chain: true}}))
		b, _ := e.alice.Book(chain)
		if a, bb := levels(b); len(a)+len(bb) != 0 || b.Maker != "" {
			t.Fatalf("quotes on a coin that's off: %+v %+v", a, bb)
		}
		e.ok(e.x.SetMaker(exchange.MakerSetReq{On: true, Levels: []int64{50}, USD: 1000}))
		b, _ = e.alice.Book(chain)
		if a, bb := levels(b); len(a) != 1 || len(bb) != 1 {
			t.Fatalf("one level each side: %+v %+v", a, bb)
		}
		_, err := e.x.Admin(talk.AdminReq{Chain: chain, Mode: "offline"})
		e.ok(err)
		e.x.Mu.Lock()
		n := len(e.x.Books[chain].Orders)
		for _, o := range e.x.Books[chain].Orders {
			if o.House {
				t.Errorf("a quote while the exchange is offline: %+v", o)
			}
		}
		e.x.Mu.Unlock()
		_, err = e.x.Admin(talk.AdminReq{Chain: chain, Mode: "honest"})
		e.ok(err)
		e.ok(e.x.SetMaker(exchange.MakerSetReq{On: false, Levels: []int64{50}, USD: 1000}))
		e.x.Mu.Lock()
		if len(e.x.Books[chain].Orders) != n {
			t.Errorf("%d orders with the market maker off, want %d", len(e.x.Books[chain].Orders), n)
		}
		e.x.Mu.Unlock()
	})

	t.Run("SavedWithoutItsQuotes", func(t *testing.T) {
		e.t = t
		e.ok(e.x.SetMaker(exchange.MakerSetReq{On: true, Levels: []int64{50, 100}, USD: 500, Step: 10, Off: map[string]bool{"ltc": true}}))
		e.x.Mu.Lock()
		rec := e.x.Record()
		e.x.Mu.Unlock()
		if m := rec.Maker; m == nil || !m.On || len(m.Levels) != 2 || m.USD != 500 || m.Step != 10 {
			t.Fatalf("saved setting: %+v", rec.Maker)
		}
		for _, o := range rec.Books[chain].Orders {
			if o.Account == "" {
				t.Fatalf("a quote was saved: %+v", o)
			}
		}
		x2 := &exchange.Exchange{Chains: e.x.Chains, EVM: e.x.EVM}
		x2.MakerLoad(rec.Maker)
		if v := x2.MakerView(); v == nil || !v.On || v.USD != 500 || v.Step != 10 || len(v.Levels) != 2 {
			t.Fatalf("loaded setting: %+v", v)
		}
		x3 := &exchange.Exchange{Chains: e.x.Chains, EVM: e.x.EVM}
		x3.DefaultMaker()
		if v := x3.MakerView(); v == nil || !v.On || v.Step != 20 || len(v.Levels) != 3 {
			t.Fatalf("default setting: %+v", v)
		}
		x2.DefaultMaker() // doesn't replace what the operator set
		if v := x2.MakerView(); v.USD != 500 {
			t.Fatalf("DefaultMaker replaced a saved setting: %+v", v)
		}
	})

	t.Run("PricesMoveByThemselves", func(t *testing.T) {
		e.t = t
		e.ok(e.x.SetMaker(exchange.MakerSetReq{On: true, Levels: []int64{50}, USD: 1000, Step: 100}))
		e.x.Mu.Lock()
		defer e.x.Mu.Unlock()
		e.x.Maker.Rnd = rand.New(rand.NewSource(1))
		now := time.Now()
		e.x.Maker.Last = time.Time{}
		moved := 0
		for i := 0; i < 30; i++ {
			before, _, _ := e.x.PriceOf(chain)
			e.x.MakerTick(now)
			e.x.MakerTick(now.Add(time.Second)) // not again within the minute
			after, _, _ := e.x.PriceOf(chain)
			if d := basics.Abs64(after - before); d*10000 > 100*before+10000 {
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
		p, _, _ := e.x.PriceOf(chain)
		var asks int
		for _, o := range e.x.Books[chain].Orders {
			if o.House && o.Side == "sell" && o.Status == "open" {
				asks++
				if o.Price != exchange.QuotePrice(p, 50, "sell") {
					t.Fatalf("quote %d doesn't follow the price %d", o.Price, p)
				}
			}
		}
		if asks != 1 {
			t.Fatalf("%d asks from the exchange, want 1", asks)
		}
	})
}
