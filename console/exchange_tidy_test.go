//go:build !js

package main

// Finished orders and fills are cleared out in the end (tidyBooks and
// tidyOrders), without losing anything still going on. Test networks only.

import (
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/demo"
	"castlekeep-console/exchange"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
)

func init() { exchange.TidyEvery = 0 } // on every round, in every test

func TestTidyBooks(t *testing.T) {
	most, keep := exchange.OrdersMost, exchange.OrdersKeep
	defer func() { exchange.OrdersMost, exchange.OrdersKeep = most, keep }()
	ee := engine(t, "eth").(*demo.EthDemo).EthEngine
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	start := func(file string) (*exchange.Exchange, string) {
		x, err := exchange.NewExchange(nil, nil)
		ok(err)
		return x, x.AttachEVM("eth", ee.Endpoint(), ee.Cfg.DefaultPrice)
	}
	file := filepath.Join(t.TempDir(), "exchange.json")
	x, xa := start(file)
	x.SaveTo(file)
	srv := httptest.NewServer(x.Handler())
	defer srv.Close()
	ok(ee.FundAddress(xa, 50*basics.Unit))
	var ws []*wallet.Wallet
	for i := 0; i < 2; i++ {
		w, err := wallet.NewWallet(srv.URL, nil, nil)
		ok(err)
		ok(ee.FundAddress(w.AttachEVM("eth", ee.Endpoint()), 5*basics.Unit))
		ws = append(ws, w)
	}
	ok(ee.MineEth(1, 0))
	for _, w := range ws {
		for i := 0; i < 3; i++ {
			_, err := w.AddCash()
			ok(err)
		}
		ok(w.EthOpen("eth", 2*basics.Unit, false))
	}
	for i := 0; i < 2; i++ {
		ok(ee.MineEth(1, 0))
		x.Tick()
		ws[0].Tick()
		ws[1].Tick()
	}
	a, b := ws[0], ws[1]
	ok(b.Order("eth", "sell", basics.Unit)) // so it can buy
	p := x.EVM["eth"].Price
	place := func(w *wallet.Wallet, side string, price int64) int {
		t.Helper()
		id, err := w.PlaceOrder("eth", side, price, basics.Unit/100)
		ok(err)
		return id
	}
	mine := func(w *wallet.Wallet) map[int]string {
		t.Helper()
		r, err := x.BookView(talk.BookReq{Chain: "eth", Account: w.Account})
		ok(err)
		out := map[int]string{}
		for _, m := range r.Mine {
			out[m.ID] = m.Status
		}
		return out
	}

	stays := place(a, "sell", p*2)
	var gone []int
	for i := 0; i < 6; i++ {
		id := place(a, "sell", p*2)
		ok(a.CancelOrder(id))
		gone = append(gone, id)
	}
	// A match that b hasn't signed for yet, however old its order is.
	exchange.OrdersMost, exchange.OrdersKeep = 0, 0
	sold := place(a, "sell", p)
	bought := place(b, "buy", p)
	x.Mu.Lock()
	x.TidyBooks(time.Now().Add(time.Hour))
	x.Tidied = time.Time{}
	unsigned := 0
	for _, l := range x.Books["eth"].Legs {
		if !l.Done {
			unsigned++
		}
	}
	x.Mu.Unlock()
	m := mine(a)
	for _, id := range gone {
		if m[id] != "" {
			t.Errorf("cancelled order #%d is still there", id)
		}
	}
	if m[stays] != "open" {
		t.Errorf("order #%d is %q, not open", stays, m[stays])
	}
	if unsigned > 0 && m[sold] == "" && mine(b)[bought] == "" {
		t.Error("an order with an unsigned fill was forgotten")
	}
	for i := 0; i < 4; i++ {
		a.Tick()
		b.Tick()
	}
	x.Tick()
	x.Mu.Lock()
	n := len(x.Books["eth"].Legs)
	x.Mu.Unlock()
	if n != 0 {
		t.Errorf("%d fills are still in the list after both wallets signed", n)
	}
	if h := a.Placed[sold]; h == nil || h.Left != 0 {
		t.Errorf("the seller's order #%d: %+v", sold, h)
	}

	// Newest first, up to the most that is kept; and it's the same after a restart.
	exchange.OrdersMost, exchange.OrdersKeep = 3, time.Hour
	gone = nil
	for i := 0; i < 5; i++ {
		id := place(a, "sell", p*2)
		ok(a.CancelOrder(id))
		gone = append(gone, id)
	}
	x.Tick()
	check := func(when string) {
		t.Helper()
		m := mine(a)
		for i, id := range gone {
			if want := i >= 2; (m[id] == "cancelled") != want {
				t.Errorf("%s: order #%d (number %d of 5) is %q", when, id, i+1, m[id])
			}
		}
		if m[stays] != "open" {
			t.Errorf("%s: order #%d is %q, not open", when, stays, m[stays])
		}
	}
	check("before a restart")
	x.SaveAndStop()
	x, _ = start(file)
	loaded, err := x.Load(file)
	ok(err)
	if !loaded {
		t.Fatal("nothing was loaded")
	}
	check("after a restart")

	// The wallet's own list.
	w := &wallet.Wallet{}
	for i := 1; i <= wallet.WOrdersMost+50; i++ {
		w.AddOrder(i, "eth", wallet.OrderSpec{Side: "sell", Price: p, Sats: basics.Unit}, "open")
		if i > 10 {
			w.Placed[i].Left = 0
		}
	}
	if len(w.Placed) > wallet.WOrdersMost {
		t.Errorf("the wallet keeps %d orders", len(w.Placed))
	}
	for i := 1; i <= 10; i++ {
		if w.Placed[i] == nil {
			t.Errorf("the wallet forgot its open order #%d", i)
		}
	}
	if w.Placed[wallet.WOrdersMost+50] == nil {
		t.Error("the wallet forgot its newest order")
	}
}
