//go:build !js

package main

// Order book tests: two users (Alice and Bob), each with their own wallet
// and vaults, trade with each other through one exchange server over HTTP.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/demo"
	"castlekeep-console/door"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
)

type bookEnv struct {
	t          *testing.T
	chain      string
	x          *exchange.Exchange
	alice, bob *wallet.Wallet
	mineFn     func()
	price      int64
	pq         bool // EVM: quantum-resistant vaults (wallet/eth_quantum.go)
}

func newBookEnv(t *testing.T, chain string) *bookEnv {
	e := &bookEnv{t: t, chain: chain, pq: bookPQ}
	cfgs, rpc := map[string]nodes.UTXOConfig{}, map[string]string{}
	var ue *demo.UTXOEngine
	var ee *nodes.EthEngine
	if nodes.IsEVM(chain) {
		ee = engine(t, e.chain).(*demo.EthDemo).EthEngine
	} else {
		ue = engine(t, chain).(*demo.UTXOEngine)
		cfgs[chain], rpc[chain] = ue.Cfg, ue.RPCAddr()
	}
	x, err := exchange.NewExchange(cfgs, rpc)
	if err != nil {
		t.Fatal(err)
	}
	var xa string
	if ee != nil {
		xa = x.AttachEVM(e.chain, ee.Endpoint(), ee.Cfg.DefaultPrice)
	}
	srv := httptest.NewServer(x.Handler())
	t.Cleanup(srv.Close)
	e.x = x
	for _, w := range []**wallet.Wallet{&e.alice, &e.bob} {
		nw, err := wallet.NewWallet(srv.URL, cfgs, rpc)
		if err != nil {
			t.Fatal(err)
		}
		*w = nw
	}
	if ee != nil {
		for _, a := range []string{xa, e.alice.AttachEVM(e.chain, ee.Endpoint()), e.bob.AttachEVM(e.chain, ee.Endpoint())} {
			if err := ee.FundAddress(a, 5*basics.Unit); err != nil {
				t.Fatal(err)
			}
		}
		e.mineFn = func() { ee.MineEth(1, 0) }
		e.price = ee.Cfg.DefaultPrice
	} else {
		op, err := ue.Faucet(x.WalletScript(chain), 10*basics.Unit)
		if err != nil {
			t.Fatal(err)
		}
		x.AddCoins(chain, op, 10*basics.Unit)
		for _, w := range []*wallet.Wallet{e.alice, e.bob} {
			op, err := ue.Faucet(w.WalletScript(chain), 2*basics.Unit)
			if err != nil {
				t.Fatal(err)
			}
			w.AddCoins(chain, op, 2*basics.Unit)
		}
		e.mineFn = func() { ue.Mine(1) }
		e.price = ue.Cfg.DefaultPrice
	}
	e.mine()
	return e
}

func (e *bookEnv) mine() {
	e.mineFn()
	e.x.Tick()
	e.alice.Tick()
	e.bob.Tick()
}

func (e *bookEnv) ok(err error) {
	e.t.Helper()
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *bookEnv) refused(err error, contains string) {
	e.t.Helper()
	(&splitEnv{t: e.t}).refused(err, contains)
}

func (e *bookEnv) open(w *wallet.Wallet) {
	e.t.Helper()
	if nodes.IsEVM(e.chain) {
		e.ok(w.EthOpen(e.chain, oneCoin, e.pq))
	} else if bookHidden {
		e.ok(w.OpenHidden(e.chain, oneCoin))
	} else {
		e.ok(w.Open(e.chain, oneCoin))
	}
}

func (e *bookEnv) capacity(w *wallet.Wallet) {
	e.t.Helper()
	if nodes.IsEVM(e.chain) {
		e.ok(w.Capacity(e.chain, oneCoin))
	} else {
		e.ok(w.Capacity(e.chain, oneCoin))
	}
}

func (e *bookEnv) share(w *wallet.Wallet) int64 {
	if nodes.IsEVM(e.chain) {
		u, _, _, _ := w.EthVault(e.chain)
		return u
	}
	u, _, _, _, _ := w.Vault(e.chain)
	return u
}

func (e *bookEnv) expectShare(who string, w *wallet.Wallet, want int64) {
	e.t.Helper()
	if got := e.share(w); got != want {
		e.t.Fatalf("%s's share %s, want %s", who, basics.FmtCoin(got, ""), basics.FmtCoin(want, ""))
	}
}

func (e *bookEnv) cash(w *wallet.Wallet, cents int64) {
	e.t.Helper()
	for e.x.Cash(w.Account) < cents {
		_, err := w.AddCash()
		e.ok(err)
	}
}

func TestBookBitcoin(t *testing.T)  { runBook(t, "btc") }
func TestBookLitecoin(t *testing.T) { runBook(t, "ltc") }
func TestBookEthereum(t *testing.T) { runBook(t, "eth") }
func TestBookEthereumQuantum(t *testing.T) {
	bookPQ = true
	defer func() { bookPQ = false }()
	runBook(t, "eth")
}

// bookPQ makes newBookEnv's EVM vaults quantum-resistant; bookHidden makes
// its Bitcoin/Litecoin vaults hidden-key vaults (rules/vault_btc_hidden.go).
var bookPQ, bookHidden bool

func TestBookPolygon(t *testing.T) { runBook(t, "pol") }
func TestBookSolana(t *testing.T)  { runBook(t, "sol") }

func runBook(t *testing.T, chain string) {
	e := newBookEnv(t, chain)
	e.open(e.alice)
	e.open(e.bob)
	e.mine()
	e.capacity(e.bob) // Bob needs the exchange's coins in his vault to buy
	e.mine()
	e.mine()
	bobShare := oneCoin - rules.CapacityFee(oneCoin)
	e.expectShare("Bob", e.bob, bobShare)
	p := e.price - e.price/20 // a little under the starting price

	t.Run("RefusedOrders", func(t *testing.T) {
		e.t = t
		e.refused(func() error { _, err := e.alice.PlaceOrder(chain, "sell", p, 2*oneCoin); return err }(), "free to sell")
		e.refused(func() error { _, err := e.alice.PlaceOrder(chain, "buy", p, 10_000_000); return err }(), "buying capacity")
		e.refused(func() error { _, err := e.bob.PlaceOrder(chain, "buy", p, 10_000_000); return err }(), "cash free")
	})

	t.Run("AliceSellsToBob", func(t *testing.T) {
		e.t = t
		aCash := e.x.Cash(e.alice.Account)
		e.cash(e.bob, basics.OrderCost(20_000_000, p+e.price/50))
		bCash := e.x.Cash(e.bob.Account)
		ask, err := e.alice.PlaceOrder(chain, "sell", p, 30_000_000)
		e.ok(err)
		book, err := e.bob.Book(chain)
		e.ok(err)
		if len(book.Asks) != 1 || book.Asks[0].Price != p || book.Asks[0].Sats != 30_000_000 {
			t.Fatalf("book after Alice's order: %+v", book.Asks)
		}
		// Bob bids above Alice's price: he gets her price (the resting order's).
		_, err = e.bob.PlaceOrder(chain, "buy", p+e.price/50, 20_000_000)
		e.ok(err)
		e.expectShare("Bob", e.bob, bobShare) // her price is under the coin's, so she signs first (exchange/book_pairs.go)
		e.alice.Tick()                        // Alice's wallet signs her side
		e.expectShare("Alice", e.alice, oneCoin-20_000_000)
		e.bob.Tick() // and Bob's his
		e.expectShare("Bob", e.bob, bobShare+20_000_000)
		cost := basics.OrderCost(20_000_000, p)
		if got := e.x.Cash(e.alice.Account) - aCash; got != cost {
			t.Fatalf("Alice's cash went up by %s, want %s", basics.FmtUSD(got), basics.FmtUSD(cost))
		}
		if got := bCash - e.x.Cash(e.bob.Account); got != cost {
			t.Fatalf("Bob's cash went down by %s, want %s", basics.FmtUSD(got), basics.FmtUSD(cost))
		}
		book, _ = e.alice.Book(chain)
		if book.Price != p || len(book.Asks) != 1 || book.Asks[0].Sats != 10_000_000 || len(book.Trades) != 1 {
			t.Fatalf("after the trade: price %d, asks %+v, trades %d", book.Price, book.Asks, len(book.Trades))
		}
		e.ok(e.alice.CancelOrder(ask))
		book, _ = e.alice.Book(chain)
		if len(book.Asks) != 0 {
			t.Fatal("Alice's cancelled order is still in the book")
		}
	})

	t.Run("WalletRefusesAFillWorseThanItsOrder", func(t *testing.T) {
		e.t = t
		_, err := e.alice.PlaceOrder(chain, "sell", p, 5_000_000)
		e.ok(err)
		before := e.share(e.alice)
		// Pretend Alice had asked for more: her wallet must not sign a fill below it.
		for _, o := range e.alice.Placed {
			if o.Left == 5_000_000 {
				o.Price = p + 1
			}
		}
		e.cash(e.bob, e.x.Cash(e.bob.Account)+basics.OrderCost(5_000_000, p))
		_, err = e.bob.PlaceOrder(chain, "buy", p, 5_000_000)
		e.ok(err)
		e.refused(func() error { e.alice.Mu.Lock(); defer e.alice.Mu.Unlock(); return e.alice.SignFills(chain) }(), "doesn't match any order")
		if e.share(e.alice) != before {
			t.Fatal("Alice's wallet signed a fill worse than her order")
		}
	})

	t.Run("PagePlaceAndCancel", func(t *testing.T) {
		e.t = t
		high := e.price * 10 // far above everything, so it rests in the book
		_, err, handled := e.bob.BookAction(chain, "X", talk.ActionReq{Action: "place", Side: "sell", Price: high, Sats: 1_000_000})
		if !handled {
			t.Fatal("place wasn't handled")
		}
		e.ok(err)
		b := e.bob.BookSnapshot(chain)
		var id int
		for _, o := range b.Mine {
			if o.Price == high && o.Status == "open" {
				id = o.ID
			}
		}
		if id == 0 || len(b.Asks) == 0 || b.Asks[len(b.Asks)-1].Price != high {
			t.Fatalf("Bob's order isn't in the book: %+v", b)
		}
		// All your orders (wallet/orders.go) lists it, with its coin.
		all := e.bob.MyOrders()
		listed := false
		for _, o := range all.Orders {
			if o.ID == id {
				listed = o.Chain == chain && o.Status == "open" && o.Price == high && o.Sats == 1_000_000
			}
		}
		if !listed || len(all.Unread) != 0 {
			t.Fatalf("All your orders doesn't list order #%d right: %+v", id, all)
		}
		_, err, _ = e.bob.BookAction(chain, "X", talk.ActionReq{Action: "cancel", ID: id})
		e.ok(err)
		for _, o := range e.bob.BookSnapshot(chain).Mine {
			if o.ID == id && o.Status != "cancelled" {
				t.Fatalf("order #%d is %s after cancel", id, o.Status)
			}
		}
		for _, o := range e.bob.MyOrders().Orders {
			if o.ID == id {
				t.Fatalf("All your orders still lists order #%d after cancel", id)
			}
		}
		if _, _, handled := e.bob.BookAction(chain, "X", talk.ActionReq{Action: "nope"}); handled {
			t.Fatal("an unknown action was handled")
		}
	})
}

// TestBookStopOrders: a stop-loss waits outside the book with its coins set
// aside, starts when the price falls to its trigger and fills like any order;
// a take-profit waits for a rise and can be cancelled; a trigger the price
// has already reached is refused; an older exchange is refused by the wallet.
func TestBookStopOrders(t *testing.T) {
	chain := "btc"
	e := newBookEnv(t, chain)
	e.open(e.alice)
	e.open(e.bob)
	e.mine()
	e.capacity(e.bob)
	e.mine()
	e.mine()
	bobShare := oneCoin - rules.CapacityFee(oneCoin)
	pct := func(n int64) int64 { return basics.RoundPrice(e.price * n / 100) }
	setPrice := func(p int64) {
		e.t.Helper()
		_, err := e.x.Admin(talk.AdminReq{Chain: chain, Price: p})
		e.ok(err)
	}
	mine := func(w *wallet.Wallet, id int) talk.BookOrderView {
		e.t.Helper()
		b, err := w.Book(chain)
		e.ok(err)
		for _, o := range b.Mine {
			if o.ID == id {
				return o
			}
		}
		e.t.Fatalf("order #%d isn't in the wallet's orders: %+v", id, b.Mine)
		return talk.BookOrderView{}
	}
	const lot = 30_000_000

	t.Run("RefusedTriggers", func(t *testing.T) {
		e.t = t
		e.refused(func() error { _, err := e.alice.PlaceStop(chain, "sell", pct(90), lot, pct(105), false); return err }(), "already")
		e.refused(func() error { _, err := e.alice.PlaceStop(chain, "sell", pct(110), lot, pct(95), true); return err }(), "already")
		e.refused(func() error { _, err := e.alice.PlaceStop(chain, "sell", pct(90), lot, -5, false); return err }(), "trigger")
	})

	var stop int
	t.Run("StopLossWaits", func(t *testing.T) {
		e.t = t
		var err error
		stop, err = e.alice.PlaceStop(chain, "sell", pct(90), lot, pct(95), false)
		e.ok(err)
		o := mine(e.alice, stop)
		if o.Status != "waiting" || o.Trigger != pct(95) || o.Above {
			t.Fatalf("the stop-loss: %+v", o)
		}
		b, _ := e.bob.Book(chain)
		if len(b.Asks) != 0 || !b.Triggers {
			t.Fatalf("a waiting order is in the book: %+v", b.Asks)
		}
		// Its coins are set aside.
		e.refused(func() error { _, err := e.alice.PlaceOrder(chain, "sell", e.price*10, oneCoin-lot+1); return err }(), "free to sell")
		// The exchange keeps it in its file.
		e.x.Mu.Lock()
		rec := e.x.Record()
		e.x.Mu.Unlock()
		var saved exchange.OrderRec
		for _, r := range rec.Books[chain].Orders {
			if r.ID == stop {
				saved = r
			}
		}
		if saved.Status != "waiting" || saved.Trigger != pct(95) {
			t.Fatalf("saved as %+v", saved)
		}
		// Bob bids under the price; the stop-loss doesn't meet it yet.
		e.cash(e.bob, basics.OrderCost(20_000_000, pct(92)))
		_, err = e.bob.PlaceOrder(chain, "buy", pct(92), 20_000_000)
		e.ok(err)
		setPrice(pct(96)) // not low enough
		if o := mine(e.alice, stop); o.Status != "waiting" {
			t.Fatalf("started too soon: %+v", o)
		}
	})

	t.Run("StopLossStarts", func(t *testing.T) {
		e.t = t
		aCash := e.x.Cash(e.alice.Account)
		setPrice(pct(94)) // below the trigger: it starts, meets Bob's bid at Bob's price
		o := mine(e.alice, stop)
		if o.Status != "open" || o.Left != lot-20_000_000 || !strings.Contains(o.Note, "fell to") {
			t.Fatalf("after the trigger: %+v", o)
		}
		e.alice.Tick()
		e.bob.Tick()
		e.expectShare("Alice", e.alice, oneCoin-20_000_000)
		e.expectShare("Bob", e.bob, bobShare+20_000_000)
		// Messages for the pages (wallet/notices.go).
		texts := func(w *wallet.Wallet) (out []string) {
			for _, n := range w.Notices(0).Notices {
				out = append(out, n.Text)
			}
			return
		}
		a, bt := strings.Join(texts(e.alice), " | "), strings.Join(texts(e.bob), " | ")
		if !strings.Contains(a, fmt.Sprintf("Stop-loss #%d: sold 0.2 BTC", stop)) || !strings.Contains(a, "still to go") ||
			!strings.Contains(a, fmt.Sprintf("Stop-loss #%d: Started at", stop)) {
			t.Fatalf("Alice's messages: %s", a)
		}
		if !strings.Contains(bt, "filled: bought 0.2 BTC at "+basics.FmtPrice(pct(92))) {
			t.Fatalf("Bob's messages: %s", bt)
		}
		if n := e.alice.Notices(len(texts(e.alice))); len(n.Notices) != 0 || n.Run == "" {
			t.Fatalf("messages after the last one: %+v", n)
		}
		if got, want := e.x.Cash(e.alice.Account)-aCash, basics.OrderCost(20_000_000, pct(92)); got != want {
			t.Fatalf("Alice's cash went up by %s, want %s", basics.FmtUSD(got), basics.FmtUSD(want))
		}
		b, _ := e.bob.Book(chain)
		if b.Price != pct(92) || len(b.Asks) != 1 || b.Asks[0].Price != pct(90) || b.Asks[0].Sats != lot-20_000_000 {
			t.Fatalf("after the fill: price %s, asks %+v", basics.FmtPrice(b.Price), b.Asks)
		}
		e.ok(e.alice.CancelOrder(stop))
	})

	t.Run("TakeProfitCancelled", func(t *testing.T) {
		e.t = t
		id, err := e.bob.PlaceStop(chain, "sell", pct(110), 10_000_000, pct(108), true)
		e.ok(err)
		if o := mine(e.bob, id); o.Status != "waiting" || !o.Above {
			t.Fatalf("the take-profit: %+v", o)
		}
		e.ok(e.bob.CancelOrder(id))
		if o := mine(e.bob, id); o.Status != "cancelled" {
			t.Fatalf("after cancel: %+v", o)
		}
		setPrice(pct(112)) // a cancelled order stays cancelled
		if o := mine(e.bob, id); o.Status != "cancelled" {
			t.Fatalf("a cancelled stop order started: %+v", o)
		}
	})

	t.Run("PageAction", func(t *testing.T) {
		e.t = t
		ok, err, _ := e.bob.BookAction(chain, "BTC", talk.ActionReq{Action: "place", Side: "sell", Price: pct(100), Sats: 1_000_000, Trigger: pct(120), Above: true})
		e.ok(err)
		if !strings.Contains(ok, "Stop order") || !strings.Contains(ok, "rises to") {
			t.Fatalf("page message %q", ok)
		}
	})

	t.Run("OlderExchangeRefused", func(t *testing.T) {
		e.t = t
		old := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/book" {
				door.WriteJSON(rw, talk.BookResp{}) // an exchange from before stop orders
				return
			}
			e.x.Handler().ServeHTTP(rw, r)
		}))
		defer old.Close()
		base := e.bob.Base
		e.bob.Base = old.URL
		defer func() { e.bob.Base = base }()
		e.refused(func() error {
			_, err := e.bob.PlaceStop(chain, "sell", pct(100), 1_000_000, pct(130), true)
			return err
		}(), "older")
	})
}

// TestBookTrailingLinked: a trailing stop follows the price up and never
// back, starts when the price falls its distance from the top, and fills at
// a limit that moved with it; linked orders set aside only the bigger of the
// two, and once one starts (or fills, or is cancelled) the other is cancelled.
func TestBookTrailingLinked(t *testing.T) {
	chain := "btc"
	e := newBookEnv(t, chain)
	e.open(e.alice)
	e.open(e.bob)
	e.mine()
	e.capacity(e.bob)
	e.mine()
	e.mine()
	pct := func(n int64) int64 { return basics.RoundPrice(e.price * n / 100) }
	setPrice := func(p int64) {
		e.t.Helper()
		_, err := e.x.Admin(talk.AdminReq{Chain: chain, Price: p})
		e.ok(err)
	}
	mine := func(w *wallet.Wallet, id int) talk.BookOrderView {
		e.t.Helper()
		b, err := w.Book(chain)
		e.ok(err)
		for _, o := range b.Mine {
			if o.ID == id {
				return o
			}
		}
		e.t.Fatalf("order #%d isn't in the wallet's orders: %+v", id, b.Mine)
		return talk.BookOrderView{}
	}
	const lot = 60_000_000

	t.Run("Refused", func(t *testing.T) {
		e.t = t
		place := func(s wallet.OrderSpec) error { _, err := e.alice.Place(chain, s); return err }
		e.refused(place(wallet.OrderSpec{Side: "sell", Price: pct(94), Sats: lot, Trigger: pct(95), Trail: 5}), "between 0.1%")
		e.refused(place(wallet.OrderSpec{Side: "sell", Price: pct(94), Sats: lot, Trigger: pct(95), Trail: 500, Above: true}), "sells when the price falls")
		e.refused(place(wallet.OrderSpec{Side: "sell", Price: pct(96), Sats: lot, Trigger: pct(95), Trail: 500}), "at or below it for a sell")
		e.refused(place(wallet.OrderSpec{Side: "sell", Price: pct(94), Sats: lot, Trigger: pct(95), Link: 999}), "no order #999")
	})

	var trail int
	t.Run("TrailingFollows", func(t *testing.T) {
		e.t = t
		var err error
		trail, err = e.alice.Place(chain, wallet.OrderSpec{Side: "sell", Price: pct(94), Sats: lot, Trigger: pct(95), Trail: 500})
		e.ok(err)
		if o := mine(e.alice, trail); o.Status != "waiting" || o.Trigger != pct(95) || o.Trail != 500 {
			t.Fatalf("the trailing stop: %+v", o)
		}
		setPrice(pct(110)) // up: the trigger follows
		want := exchange.TrailTrigger(pct(110), 500, false)
		o := mine(e.alice, trail)
		if o.Status != "waiting" || o.Trigger != want || o.Price <= pct(94) {
			t.Fatalf("after the price rose to %s: %+v (trigger should be %s)", basics.FmtPrice(pct(110)), o, basics.FmtPrice(want))
		}
		limit := o.Price
		setPrice(pct(106)) // down a little: the trigger stays
		if o := mine(e.alice, trail); o.Status != "waiting" || o.Trigger != want || o.Price != limit {
			t.Fatalf("the trigger moved back: %+v", o)
		}
		// Saved with where it started.
		e.x.Mu.Lock()
		rec := e.x.Record()
		e.x.Mu.Unlock()
		for _, r := range rec.Books[chain].Orders {
			if r.ID == trail && (r.Trail != 500 || r.T0 != pct(95) || r.P0 != pct(94) || r.Trigger != want) {
				t.Fatalf("saved as %+v", r)
			}
		}
		// Bob bids at the trigger; the price falls to it and the stop starts.
		e.cash(e.bob, basics.OrderCost(10_000_000, want))
		_, err = e.bob.PlaceOrder(chain, "buy", want, 10_000_000)
		e.ok(err)
		setPrice(want)
		o = mine(e.alice, trail)
		if o.Status != "open" || o.Left != lot-10_000_000 || !strings.Contains(o.Note, "trailing 5%") {
			t.Fatalf("after the price fell to the trigger: %+v", o)
		}
		e.alice.Tick()
		e.bob.Tick()
		e.expectShare("Alice", e.alice, oneCoin-10_000_000)
		e.ok(e.alice.CancelOrder(trail))
		if a := e.alice.Notices(0).Notices; len(a) == 0 || !strings.Contains(a[len(a)-1].Text, fmt.Sprintf("Trailing stop #%d", trail)) {
			t.Fatalf("Alice's messages: %+v", a)
		}
	})

	t.Run("LinkedStopAndTakeProfit", func(t *testing.T) {
		e.t = t
		setPrice(pct(100))
		tp, err := e.alice.PlaceStop(chain, "sell", pct(120), lot, pct(118), true)
		e.ok(err)
		// Two unlinked orders of 0.6 don't fit in 0.9; linked, only one counts.
		e.refused(func() error { _, err := e.alice.PlaceStop(chain, "sell", pct(90), lot, pct(95), false); return err }(), "free to sell")
		sl, err := e.alice.Place(chain, wallet.OrderSpec{Side: "sell", Price: pct(90), Sats: lot, Trigger: pct(95), Link: tp})
		e.ok(err)
		if a, b := mine(e.alice, tp), mine(e.alice, sl); a.Link != sl || b.Link != tp {
			t.Fatalf("not linked both ways: %+v %+v", a, b)
		}
		e.refused(func() error {
			_, err := e.alice.Place(chain, wallet.OrderSpec{Side: "sell", Price: pct(130), Sats: 1_000_000, Trigger: pct(125), Above: true, Link: tp})
			return err
		}(), "already linked")
		setPrice(pct(94)) // the stop-loss starts; the take-profit goes
		if o := mine(e.alice, sl); o.Status != "open" {
			t.Fatalf("the stop-loss: %+v", o)
		}
		o := mine(e.alice, tp)
		if o.Status != "cancelled" || !strings.Contains(o.Note, fmt.Sprintf("linked order #%d started", sl)) {
			t.Fatalf("the take-profit: %+v", o)
		}
		e.alice.Tick()
		var all []string
		for _, n := range e.alice.Notices(0).Notices {
			all = append(all, n.Text)
		}
		if a := strings.Join(all, " | "); !strings.Contains(a, fmt.Sprintf("Take-profit #%d: Cancelled because its linked order #%d started", tp, sl)) ||
			!strings.Contains(a, fmt.Sprintf("Stop-loss #%d: Started at", sl)) {
			t.Fatalf("Alice's messages: %s", a)
		}
		e.ok(e.alice.CancelOrder(sl))
	})

	t.Run("CancelOneCancelsBoth", func(t *testing.T) {
		e.t = t
		e.cash(e.bob, basics.OrderCost(10_000_000, pct(105)))
		low, err := e.bob.PlaceOrder(chain, "buy", pct(80), 10_000_000)
		e.ok(err)
		// The linked buy-stop needs no more cash than the bigger of the two.
		high, err := e.bob.Place(chain, wallet.OrderSpec{Side: "buy", Price: pct(105), Sats: 10_000_000, Trigger: pct(104), Above: true, Link: low})
		e.ok(err)
		ok, err, _ := e.bob.BookAction(chain, "BTC", talk.ActionReq{Action: "cancel", ID: high})
		e.ok(err)
		if !strings.Contains(ok, fmt.Sprintf("order #%d linked with it", low)) {
			t.Fatalf("page message %q", ok)
		}
		if o := mine(e.bob, low); o.Status != "cancelled" {
			t.Fatalf("the linked order: %+v", o)
		}
	})

	t.Run("PageAction", func(t *testing.T) {
		e.t = t
		ok, err, _ := e.alice.BookAction(chain, "BTC", talk.ActionReq{Action: "place", Side: "sell", Price: pct(89), Sats: 1_000_000, Trigger: pct(90), Trail: 1000})
		e.ok(err)
		if !strings.Contains(ok, "Trailing stop") || !strings.Contains(ok, "falls 10%") {
			t.Fatalf("page message %q", ok)
		}
	})

	t.Run("Expiring", func(t *testing.T) {
		e.t = t
		setPrice(pct(100))
		soon := time.Now().Unix() + 3600
		place := func(s wallet.OrderSpec) error { _, err := e.alice.Place(chain, s); return err }
		e.refused(place(wallet.OrderSpec{Side: "sell", Price: pct(150), Sats: 1_000_000, Until: time.Now().Unix() + 5}), "at least a minute")
		e.refused(place(wallet.OrderSpec{Side: "sell", Price: pct(150), Sats: 1_000_000, Until: time.Now().Unix() + 400*86400}), "at most a year")
		e.refused(place(wallet.OrderSpec{Side: "sell", Price: pct(150), Sats: 1_000_000, Trigger: pct(90), FillNow: true}), "never waits")

		// Good until a time: a limit order and a stop order linked with it.
		lim, err := e.alice.Place(chain, wallet.OrderSpec{Side: "sell", Price: pct(150), Sats: 1_000_000, Until: soon})
		e.ok(err)
		stop, err := e.alice.Place(chain, wallet.OrderSpec{Side: "sell", Price: pct(80), Sats: 1_000_000, Trigger: pct(85), Link: lim})
		e.ok(err)
		if o := mine(e.alice, lim); o.Status != "open" || o.Until != soon {
			t.Fatalf("the order good until a time: %+v", o)
		}
		e.x.Mu.Lock()
		if rec := e.x.Record(); len(rec.Books[chain].Orders) > 0 {
			for _, r := range rec.Books[chain].Orders {
				if r.ID == lim && r.Until != soon {
					t.Errorf("saved as %+v", r)
				}
			}
		}
		e.x.ExpireOrders(time.Unix(soon, 0)) // its time is up
		e.x.Mu.Unlock()
		o := mine(e.alice, lim)
		if o.Status != "cancelled" || !strings.Contains(o.Note, "Expired at") {
			t.Fatalf("after its time: %+v", o)
		}
		if o := mine(e.alice, stop); o.Status != "cancelled" || !strings.Contains(o.Note, fmt.Sprintf("linked order #%d expired", lim)) {
			t.Fatalf("the order linked with it: %+v", o)
		}
		e.alice.Tick()
		var all []string
		for _, n := range e.alice.Notices(0).Notices {
			all = append(all, n.Text)
		}
		if a := strings.Join(all, " | "); !strings.Contains(a, fmt.Sprintf("Order #%d: Expired at", lim)) {
			t.Fatalf("Alice's messages: %s", a)
		}

		// Fill now or cancel: Bob bids 0.05 at 101%; Alice sells 0.08 at 100%.
		e.cash(e.bob, basics.OrderCost(5_000_000, pct(101)))
		bid, err := e.bob.PlaceOrder(chain, "buy", pct(101), 5_000_000)
		e.ok(err)
		before := orderCount(e.alice)
		msg, err, _ := e.alice.BookAction(chain, "BTC", talk.ActionReq{Action: "place", Side: "sell", Price: pct(100), Sats: 8_000_000, FillNow: true})
		e.ok(err)
		if !strings.Contains(msg, "0.05 BTC matched") || !strings.Contains(msg, "0.03 BTC was cancelled") {
			t.Fatalf("page message %q", msg)
		}
		if orderCount(e.alice) != before+1 {
			t.Fatal("the order wasn't recorded")
		}
		ioc := e.alice.Orders()[len(e.alice.Orders())-1]
		if o := mine(e.alice, ioc.ID); o.Status != "cancelled" || o.Left != 3_000_000 || !strings.Contains(o.Note, "Fill now or cancel") {
			t.Fatalf("the fill-now order: %+v", o)
		}
		if o := mine(e.bob, bid); o.Status != "filled" {
			t.Fatalf("Bob's bid: %+v", o)
		}
		e.bob.Tick()
		// Nothing to match: cancelled at once, and never in the book.
		msg, err, _ = e.alice.BookAction(chain, "BTC", talk.ActionReq{Action: "place", Side: "sell", Price: pct(200), Sats: 1_000_000, FillNow: true})
		e.ok(err)
		if !strings.Contains(msg, "Nothing matched") {
			t.Fatalf("page message %q", msg)
		}
		b, err := e.alice.Book(chain)
		e.ok(err)
		for _, l := range b.Asks {
			if l.Price == pct(200) {
				t.Fatalf("a fill-now order waits in the book: %+v", b.Asks)
			}
		}
		e.alice.Tick()
		for _, n := range e.alice.Notices(0).Notices {
			if strings.Contains(n.Text, "Fill now") {
				t.Fatalf("a message about a fill-now order the page already reported: %q", n.Text)
			}
		}
	})

	t.Run("Edit", func(t *testing.T) {
		e.t = t
		setPrice(pct(100))
		until := time.Now().Unix() + 7200
		id, err := e.alice.Place(chain, wallet.OrderSpec{Side: "sell", Price: pct(150), Sats: 1_000_000, Until: until})
		e.ok(err)
		msg, err, _ := e.alice.BookAction(chain, "BTC", talk.ActionReq{Action: "edit", ID: id, Side: "sell", Price: pct(160), Sats: 2_000_000})
		e.ok(err)
		if !strings.Contains(msg, fmt.Sprintf("Order #%d changed: it's now order #%d", id, id+1)) {
			t.Fatalf("page message %q", msg)
		}
		if o := mine(e.alice, id); o.Status != "cancelled" {
			t.Fatalf("the old order: %+v", o)
		}
		if o := mine(e.alice, id+1); o.Status != "open" || o.Price != pct(160) || o.Sats != 2_000_000 || o.Until != until {
			t.Fatalf("the new order: %+v", o)
		}
		// A stop order keeps being one, with its new trigger.
		stop, err := e.alice.PlaceStop(chain, "sell", pct(80), 1_000_000, pct(85), false)
		e.ok(err)
		nid, back, err := e.alice.Replace(chain, stop, pct(75), 1_000_000, pct(78))
		e.ok(err)
		if o := mine(e.alice, nid); back != 0 || o.Status != "waiting" || o.Trigger != pct(78) || o.Price != pct(75) {
			t.Fatalf("the changed stop order: %+v", o)
		}
		// Refused by the exchange (more than the vault has): the old one is put back.
		nid2, back, err := e.alice.Replace(chain, nid, pct(75), 50*oneCoin, pct(78))
		e.refused(err, "free to sell")
		if o := mine(e.alice, back); nid2 != 0 || back == 0 || o.Status != "waiting" || o.Sats != 1_000_000 || o.Trigger != pct(78) {
			t.Fatalf("after a refused change: new %d, back %d %+v", nid2, back, o)
		}
		// Linked orders aren't changed this way.
		other, err := e.alice.Place(chain, wallet.OrderSpec{Side: "sell", Price: pct(170), Sats: 1_000_000, Trigger: pct(165), Above: true, Link: back})
		e.ok(err)
		_, _, err = e.alice.Replace(chain, other, pct(175), 1_000_000, pct(165))
		e.refused(err, "linked with order")
		_, _, err = e.alice.Replace(chain, id, pct(175), 1_000_000, 0)
		e.refused(err, "already cancelled")
		e.ok(e.alice.CancelOrder(other))
		e.ok(e.alice.CancelOrder(id + 1))
	})
}

// orderCount is how many orders the wallet knows (for tests).
func orderCount(w *wallet.Wallet) int {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	return len(w.Placed)
}
