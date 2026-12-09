package main

// Order book tests: two users (Alice and Bob), each with their own wallet
// and vaults, trade with each other through one exchange server over HTTP.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type bookEnv struct {
	t          *testing.T
	chain      string
	x          *Exchange
	alice, bob *Wallet
	mineFn     func()
	price      int64
	pq         bool // EVM: quantum-resistant vaults (split_pq.go)
}

func newBookEnv(t *testing.T, chain string) *bookEnv {
	e := &bookEnv{t: t, chain: chain, pq: bookPQ}
	cfgs, rpc := map[string]UTXOConfig{}, map[string]string{}
	var ue *UTXOEngine
	var ee *EthEngine
	if isEVM(chain) {
		ee = engine(t, e.chain).(*EthEngine)
	} else {
		ue = engine(t, chain).(*UTXOEngine)
		cfgs[chain], rpc[chain] = ue.cfg, ue.RPCAddr()
	}
	x, err := NewExchange(cfgs, rpc)
	if err != nil {
		t.Fatal(err)
	}
	var xa string
	if ee != nil {
		xa = x.AttachEVM(e.chain, ee.Endpoint(), ee.cfg.DefaultPrice)
	}
	srv := httptest.NewServer(x.Handler())
	t.Cleanup(srv.Close)
	e.x = x
	for _, w := range []**Wallet{&e.alice, &e.bob} {
		nw, err := NewWallet(srv.URL, cfgs, rpc)
		if err != nil {
			t.Fatal(err)
		}
		*w = nw
	}
	if ee != nil {
		for _, a := range []string{xa, e.alice.AttachEVM(e.chain, ee.Endpoint()), e.bob.AttachEVM(e.chain, ee.Endpoint())} {
			if err := ee.FundAddress(a, 5*unit); err != nil {
				t.Fatal(err)
			}
		}
		e.mineFn = func() { ee.MineEth(1, 0) }
		e.price = ee.cfg.DefaultPrice
	} else {
		op, err := ue.Faucet(x.WalletScript(chain), 10*unit)
		if err != nil {
			t.Fatal(err)
		}
		x.AddCoins(chain, op, 10*unit)
		for _, w := range []*Wallet{e.alice, e.bob} {
			op, err := ue.Faucet(w.WalletScript(chain), 2*unit)
			if err != nil {
				t.Fatal(err)
			}
			w.AddCoins(chain, op, 2*unit)
		}
		e.mineFn = func() { ue.Mine(1) }
		e.price = ue.cfg.DefaultPrice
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

func (e *bookEnv) open(w *Wallet) {
	e.t.Helper()
	if isEVM(e.chain) {
		e.ok(w.EthOpen(e.chain, oneCoin, e.pq))
	} else if bookHidden {
		e.ok(w.OpenHidden(e.chain, oneCoin))
	} else {
		e.ok(w.Open(e.chain, oneCoin))
	}
}

func (e *bookEnv) capacity(w *Wallet) {
	e.t.Helper()
	if isEVM(e.chain) {
		e.ok(w.EthCapacity(e.chain, oneCoin))
	} else {
		e.ok(w.Capacity(e.chain, oneCoin))
	}
}

func (e *bookEnv) share(w *Wallet) int64 {
	if isEVM(e.chain) {
		u, _, _, _ := w.EthVault(e.chain)
		return u
	}
	u, _, _, _, _ := w.Vault(e.chain)
	return u
}

func (e *bookEnv) expectShare(who string, w *Wallet, want int64) {
	e.t.Helper()
	if got := e.share(w); got != want {
		e.t.Fatalf("%s's share %s, want %s", who, fmtCoin(got, ""), fmtCoin(want, ""))
	}
}

func (e *bookEnv) cash(w *Wallet, cents int64) {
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
// its Bitcoin/Litecoin vaults hidden-key vaults (hidden.go).
var bookPQ, bookHidden bool

func TestBookPolygon(t *testing.T) { runBook(t, "pol") }

func runBook(t *testing.T, chain string) {
	e := newBookEnv(t, chain)
	e.open(e.alice)
	e.open(e.bob)
	e.mine()
	e.capacity(e.bob) // Bob needs the exchange's coins in his vault to buy
	e.mine()
	e.mine()
	bobShare := oneCoin - capacityFee(oneCoin)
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
		e.cash(e.bob, orderCost(20_000_000, p+e.price/50))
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
		e.expectShare("Bob", e.bob, bobShare+20_000_000) // Bob signed his side straight away
		e.alice.Tick()                                   // Alice's wallet signs her side
		e.expectShare("Alice", e.alice, oneCoin-20_000_000)
		cost := orderCost(20_000_000, p)
		if got := e.x.Cash(e.alice.Account) - aCash; got != cost {
			t.Fatalf("Alice's cash went up by %s, want %s", fmtUSD(got), fmtUSD(cost))
		}
		if got := bCash - e.x.Cash(e.bob.Account); got != cost {
			t.Fatalf("Bob's cash went down by %s, want %s", fmtUSD(got), fmtUSD(cost))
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
		for _, o := range e.alice.orders {
			if o.Left == 5_000_000 {
				o.Price = p + 1
			}
		}
		e.cash(e.bob, e.x.Cash(e.bob.Account)+orderCost(5_000_000, p))
		_, err = e.bob.PlaceOrder(chain, "buy", p, 5_000_000)
		e.ok(err)
		e.refused(func() error { e.alice.mu.Lock(); defer e.alice.mu.Unlock(); return e.alice.signFills(chain) }(), "doesn't match any order")
		if e.share(e.alice) != before {
			t.Fatal("Alice's wallet signed a fill worse than her order")
		}
	})

	t.Run("PagePlaceAndCancel", func(t *testing.T) {
		e.t = t
		high := e.price * 10 // far above everything, so it rests in the book
		_, err, handled := e.bob.bookAction(chain, "X", ActionReq{Action: "place", Side: "sell", Price: high, Sats: 1_000_000})
		if !handled {
			t.Fatal("place wasn't handled")
		}
		e.ok(err)
		b := e.bob.bookSnapshot(chain)
		var id int
		for _, o := range b.Mine {
			if o.Price == high && o.Status == "open" {
				id = o.ID
			}
		}
		if id == 0 || len(b.Asks) == 0 || b.Asks[len(b.Asks)-1].Price != high {
			t.Fatalf("Bob's order isn't in the book: %+v", b)
		}
		_, err, _ = e.bob.bookAction(chain, "X", ActionReq{Action: "cancel", ID: id})
		e.ok(err)
		for _, o := range e.bob.bookSnapshot(chain).Mine {
			if o.ID == id && o.Status != "cancelled" {
				t.Fatalf("order #%d is %s after cancel", id, o.Status)
			}
		}
		if _, _, handled := e.bob.bookAction(chain, "X", ActionReq{Action: "nope"}); handled {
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
	bobShare := oneCoin - capacityFee(oneCoin)
	pct := func(n int64) int64 { return roundPrice(e.price * n / 100) }
	setPrice := func(p int64) {
		e.t.Helper()
		_, err := e.x.admin(AdminReq{Chain: chain, Price: p})
		e.ok(err)
	}
	mine := func(w *Wallet, id int) BookOrderView {
		e.t.Helper()
		b, err := w.Book(chain)
		e.ok(err)
		for _, o := range b.Mine {
			if o.ID == id {
				return o
			}
		}
		e.t.Fatalf("order #%d isn't in the wallet's orders: %+v", id, b.Mine)
		return BookOrderView{}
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
		e.x.mu.Lock()
		rec := e.x.record()
		e.x.mu.Unlock()
		var saved orderRec
		for _, r := range rec.Books[chain].Orders {
			if r.ID == stop {
				saved = r
			}
		}
		if saved.Status != "waiting" || saved.Trigger != pct(95) {
			t.Fatalf("saved as %+v", saved)
		}
		// Bob bids under the price; the stop-loss doesn't meet it yet.
		e.cash(e.bob, orderCost(20_000_000, pct(92)))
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
		if got, want := e.x.Cash(e.alice.Account)-aCash, orderCost(20_000_000, pct(92)); got != want {
			t.Fatalf("Alice's cash went up by %s, want %s", fmtUSD(got), fmtUSD(want))
		}
		b, _ := e.bob.Book(chain)
		if b.Price != pct(92) || len(b.Asks) != 1 || b.Asks[0].Price != pct(90) || b.Asks[0].Sats != lot-20_000_000 {
			t.Fatalf("after the fill: price %s, asks %+v", fmtPrice(b.Price), b.Asks)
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
		ok, err, _ := e.bob.bookAction(chain, "BTC", ActionReq{Action: "place", Side: "sell", Price: pct(100), Sats: 1_000_000, Trigger: pct(120), Above: true})
		e.ok(err)
		if !strings.Contains(ok, "Stop order") || !strings.Contains(ok, "rises to") {
			t.Fatalf("page message %q", ok)
		}
	})

	t.Run("OlderExchangeRefused", func(t *testing.T) {
		e.t = t
		old := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/book" {
				writeJSON(rw, BookResp{}) // an exchange from before stop orders
				return
			}
			e.x.Handler().ServeHTTP(rw, r)
		}))
		defer old.Close()
		base := e.bob.base
		e.bob.base = old.URL
		defer func() { e.bob.base = base }()
		e.refused(func() error {
			_, err := e.bob.PlaceStop(chain, "sell", pct(100), 1_000_000, pct(130), true)
			return err
		}(), "older")
	})
}
