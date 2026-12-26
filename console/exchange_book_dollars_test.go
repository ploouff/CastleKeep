//go:build !js

package main

import (
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"
)

// house puts one of the exchange's own quotes in the book, and matches it.
func (e *finishEnv) house(chain, side string, price, sats int64) {
	e.x.mu.Lock()
	defer e.x.mu.Unlock()
	b := e.x.bookFor(chain)
	b.seq++
	o := &bookOrder{house: true, chain: chain, side: side, price: price, sats: sats, left: sats, seq: b.seq, status: "open"}
	b.orders = append(b.orders, o)
	e.x.match(b, o)
}

func (e *finishEnv) noHouse(chain string) {
	e.x.mu.Lock()
	defer e.x.mu.Unlock()
	for _, o := range e.x.bookFor(chain).orders {
		if o.house {
			o.status = "cancelled"
		}
	}
}

func (e *finishEnv) setCash(c int64) {
	e.x.mu.Lock()
	e.x.cash[e.w.Account] = c
	e.x.mu.Unlock()
	e.w.reads.sent("")
}

func (e *finishEnv) mine1(chain string, id int) BookOrderView {
	e.t.Helper()
	b, err := e.w.Book(chain)
	e.ok(err)
	for _, m := range b.Mine {
		if m.ID == id {
			return m
		}
	}
	e.t.Fatalf("no order #%d", id)
	return BookOrderView{}
}

// TestDollarOrders: limit orders paid from the dollar vault, and sales whose
// money goes there, on both kinds of chain.
func TestDollarOrders(t *testing.T) {
	for _, chain := range []string{"btc", third} {
		t.Run(chain, func(t *testing.T) {
			e := dollarEnv(t)
			e.ready(chain)
			e.moveIn(5000 * unit)
			e.setCash(0)
			price := e.price(chain)
			sats := map[string]int64{"btc": 1_000_000, third: 20_000_000}[chain]
			cost := func(n int64) int64 { return orderCost(n, price) * usdCent }
			held := func() int64 {
				e.w.reads.sent("")
				var b BookResp
				e.ok(e.w.call("/v1/book", BookReq{usdThird, e.w.Account}, &b))
				return b.Hold.Sell
			}

			// One that matches straight away.
			e.house(chain, "sell", price, sats)
			usd, coin, trades := e.agree(usdThird), e.agree(chain), len(e.w.hist)
			_, err := e.w.Place(chain, OrderSpec{Side: "buy", Price: price, Sats: sats})
			e.refused(err, "of cash free")
			id, err := e.w.Place(chain, OrderSpec{Side: "buy", Price: price, Sats: sats, With: usdThird})
			e.ok(err)
			if u, c := e.agree(usdThird), e.agree(chain); u != usd-cost(sats) || c != coin+sats || e.x.Cash(e.w.Account) != 0 || held() != 0 {
				t.Fatalf("paid %d of %d, got %d, cash %d, held %d", usd-u, cost(sats), c-coin, e.x.Cash(e.w.Account), held())
			}
			if h := e.w.hist; len(h) != trades+1 || h[trades].Kind != "buy" || h[trades].Chain != chain || h[trades].Note != fmt.Sprintf("order #%d", id) || h[trades].Cents != orderCost(sats, price) {
				t.Fatalf("history: %+v", h[trades:])
			}

			// One that waits: its dollars are set aside, and it survives a restart.
			usd, coin = e.agree(usdThird), e.agree(chain)
			low := roundPrice(price * 9 / 10)
			id, err = e.w.Place(chain, OrderSpec{Side: "buy", Price: low, Sats: sats, With: usdThird})
			e.ok(err)
			if m := e.mine1(chain, id); m.Status != "open" || m.With != usdThird {
				t.Fatalf("%+v", m)
			}
			if n, want := held(), orderCost(sats, low)*usdCent; n != want {
				t.Fatalf("%d set aside, want %d", n, want)
			}
			e.refused(e.w.EthOrder(usdThird, "sell", usd), "set")
			if q, err := e.w.BuyQuote(BuyReq{Chain: chain, Sats: coinsFor(usd/usdCent, price), With: usdThird}); err == nil || !q.NeedCash {
				t.Fatalf("a buy with dollars that are set aside: %+v, %v", q, err)
			}
			_, err = e.w.Place(chain, OrderSpec{Side: "buy", Price: low, Sats: coinsFor((usd-held())/usdCent+100, low), With: usdThird})
			e.refused(err, "")
			_, err = e.w.Place(chain, OrderSpec{Side: "buy", Price: low, Sats: 1000, Link: id})
			e.refused(err, "")
			nid, _, err := e.w.Replace(chain, id, low, sats/2, 0)
			e.ok(err)
			if m := e.mine1(chain, nid); m.With != usdThird || e.x.Cash(e.w.Account) != 0 {
				t.Fatalf("a changed order pays another way: %+v", m)
			}
			e.restart("both")
			e.house(chain, "sell", low, sats)
			e.w.Tick()
			if u, c := e.agree(usdThird), e.agree(chain); u != usd-orderCost(sats/2, low)*usdCent || c != coin+sats/2 || held() != 0 {
				t.Fatalf("paid %d, got %d, held %d", usd-u, c-coin, held())
			}
			e.noHouse(chain)

			// A sale whose money goes into the vault.
			usd, coin = e.agree(usdThird), e.agree(chain)
			e.w.notices = nil
			e.house(chain, "buy", price, sats)
			id, err = e.w.Place(chain, OrderSpec{Side: "sell", Price: price, Sats: sats, With: usdThird})
			e.ok(err)
			if b := e.w.bookSnapshot(chain); b.Mine[len(b.Mine)-1].ID != id || b.Mine[len(b.Mine)-1].With != usdThird {
				t.Fatalf("the page isn't told where the money goes: %+v", b.Mine)
			}
			e.restart("wallet")
			for i := 0; i < 8 && (len(e.w.intoVault) != 0 || e.buyNow(usdThird) != nil && e.buyNow(usdThird).End == ""); i++ {
				e.w.intoNext = time.Time{}
				e.mineAll()
			}
			if u, c := e.agree(usdThird), e.agree(chain); u != usd+cost(sats) || c != coin-sats || e.x.Cash(e.w.Account) != 0 {
				t.Fatalf("%d more dollars, want %d; %d coins sold; cash %d; %+v", u-usd, cost(sats), coin-c, e.x.Cash(e.w.Account), e.w.notices)
			}
			if e.said("into your vault") == 0 {
				t.Fatalf("not told: %+v", e.w.notices)
			}

			// Settling the dollar vault ends the orders it was going to pay for.
			id, err = e.w.Place(chain, OrderSpec{Side: "buy", Price: low, Sats: sats, With: usdThird})
			e.ok(err)
			e.ok(e.w.EthSettle(usdThird))
			if m := e.mine1(chain, id); m.Status != "cancelled" {
				t.Fatalf("%+v", m)
			}
			e.mineAll()
			_, err = e.w.Place(chain, OrderSpec{Side: "buy", Price: low, Sats: sats, With: usdThird})
			e.refused(err, "no dollars in a vault")
			e.ok(e.trade(chain, "sell", sats/10))
		})
	}
}

// TestDollarOrdersInterrupted: every step of such a fill loses its request or
// its answer, and either program starts again.
func TestDollarOrdersInterrupted(t *testing.T) {
	e := dollarEnv(t)
	e.ready("btc", third)
	e.moveIn(9000 * unit)
	turn := 0
	for _, chain := range []string{"btc", third} {
		price := e.price(chain)
		sats := map[string]int64{"btc": 100_000, third: 1_000_000}[chain]
		paths := []string{"/v1/fills/next", "/v1/eth/commit"}
		if chain == "btc" {
			paths = append(paths, "/v1/swap/buy", "/v1/order/commit")
		}
		for _, path := range paths {
			for _, request := range []bool{true, false} {
				who := restarts[turn%len(restarts)]
				turn++
				what := chain + ": " + path + map[bool]string{true: " request", false: " answer"}[request] + " lost, restarted: " + who
				e.setCash(0)
				usd, coin, trades := e.agree(usdThird), e.agree(chain), len(e.w.hist)
				e.house(chain, "sell", price, sats)
				lost := e.line.lost
				e.line.lose(path, map[string]int{"/v1/fills/next": 1, "/v1/swap/buy": 1}[path]+map[string]int{"/v1/eth/commit": 2, "/v1/order/commit": 2}[path], request)
				id, err := e.w.Place(chain, OrderSpec{Side: "buy", Price: price, Sats: sats, With: usdThird})
				if err == nil || id == 0 || e.line.lost == lost {
					t.Fatalf("%s: %d, %v, %d lost", what, id, err, e.line.lost-lost)
				}
				if c := e.x.Cash(e.w.Account); c != 0 && c != orderCost(sats, price) {
					t.Fatalf("%s: cash %d", what, c)
				}
				e.line.lose("", 0, false)
				e.restart(who)
				e.w.Tick()
				e.w.Tick()
				cost := orderCost(sats, price) * usdCent
				if u, c := e.agree(usdThird), e.agree(chain); u != usd-cost || c != coin+sats || e.x.Cash(e.w.Account) != 0 {
					t.Fatalf("%s: paid %d of %d, got %d of %d, cash %d", what, usd-u, cost, c-coin, sats, e.x.Cash(e.w.Account))
				}
				if o := e.w.orders[id]; o.Left != 0 || len(e.w.hist) != trades+1 || e.w.swap != nil {
					t.Fatalf("%s: %+v, %d trades, swap left: %v", what, o, len(e.w.hist)-trades, e.w.swap != nil)
				}
			}
		}
	}
}

// TestAttackDollarFill: a wallet can't have the coins of such a fill without
// signing the dollars over, nor use the dollars twice.
func TestAttackDollarFill(t *testing.T) {
	e := dollarEnv(t)
	e.ready("btc", third)
	e.moveIn(1000 * unit)
	e.setCash(0)
	w := e.w
	price := e.price(third)
	const sats = 10_000_000
	id, err := w.Place(third, OrderSpec{Side: "buy", Price: price, Sats: sats, With: usdThird})
	e.ok(err)
	e.house(third, "sell", price, sats)
	var f FillOffer
	e.refused(w.call("/v1/fills/next", FillReq{Account: w.Account, Chain: third, Proto: safeProto}, &f), "older than the exchange")
	e.ok(w.call("/v1/fills/next", FillReq{Account: w.Account, Chain: third, Proto: centProto}, &f))
	if f.OrderID != id || f.Pay == nil {
		t.Fatalf("%+v", f)
	}
	we := w.evm[third]
	sig, err := w.ethSign(we, we.vault, "castlekeep-state", f.Leg.Eth.Nonce, f.Leg.Eth.UserSats)
	e.ok(err)
	e.refused(w.call("/v1/eth/commit", EthCommitReq{we.vault.key(), f.Leg.Eth.Nonce, sig, third}, nil), "selling side comes first")
	// The dollars are spoken for, also while the fill waits.
	uv := w.evm[usdThird].vault
	var off EthStateOffer
	e.refused(w.call("/v1/eth/order", EthOrderReq{VaultID: uv.key(), Side: "sell", Sats: uv.latest().UserSats, Chain: usdThird}, &off), "set")
	// Somebody else's dollar vault can't pay.
	req := PlaceReq{Account: w.Account, Chain: third, VaultID: we.vault.key(), Side: "buy", Price: price, Sats: 1000, PriceUnit: perDollar, Proto: centProto, Pay: "999"}
	e.refused(w.call("/v1/book/place", req, nil), "")
	// Only dollars pay, not another coin's vault, ...
	req.Pay = third + ":" + we.vault.key()
	e.refused(w.call("/v1/book/place", req, nil), "")
	// ... and the same dollars aren't free again for a vault named another way.
	req.Pay, req.Price = usdThird+":"+uv.key(), roundPrice(price*9/10)
	free := uv.latest().UserSats/usdCent - orderCost(sats, price)
	if req.Sats = coinsFor(free+100, req.Price); req.Sats >= e.x.evm[third].vaults[we.vault.key()].latest().ExchSats {
		t.Fatal("the vault is too small for this test")
	}
	e.refused(w.call("/v1/book/place", req, nil), "your dollar vault has")
	w.mu.Lock()
	w.dropNow(third)
	w.dropNow(usdThird)
	w.mu.Unlock()
	w.Tick()
	if c := e.x.Cash(w.Account); c != 0 || w.orders[id].Left != 0 {
		t.Fatalf("the wallet couldn't finish it after all: cash %d, %+v", c, w.orders[id])
	}
	e.agree(third)
	e.agree(usdThird)
}

// TestSendDollars: dollars go from the wallet to another address.
func TestSendDollars(t *testing.T) {
	e := dollarEnv(t)
	w := e.w
	we := w.evm[usdThird]
	to, own, old := "0x2222222222222222222222222222222222222222", tokenOf(we.c.contract), w.evm[third].q.contract
	if third == solID {
		p, err := we.c.solProgram()
		e.ok(err)
		_, a := solKey()
		to, own, old = a.String(), p.dollar().String(), p.purse(a).String()
	}
	ask := func(sats int64, all bool) (SendQuote, error) {
		return w.Send(SendReq{Chain: usdThird, Address: to, Sats: sats, All: all}, false)
	}
	e.refused(sendErr(ask(5*unit, false)), "no dollars to send")
	e.moveIn(100 * unit)
	e.refused(sendErr(ask(5*unit, false)), "settle it first")
	e.ok(w.EthSettle(usdThird))
	e.mineAll()
	e.mineAll()
	if e.usd() != 100*unit {
		t.Fatalf("%d in the wallet", e.usd())
	}
	for _, bad := range []string{we.c.contract, own, w.evm[third].c.contract, old} {
		why := map[bool]string{true: "program", false: "contract"}[third == solID]
		e.refused(sendErr(w.Send(SendReq{Chain: usdThird, Address: bad, Sats: unit, All: false}, false)), why)
		e.refused(sendErr(w.Send(SendReq{Chain: third, Address: bad, Sats: unit / 100, All: false}, false)), why)
	}
	e.refused(sendErr(w.Send(SendReq{Chain: usdThird, Address: w.evm[third].addr, Sats: unit, All: false}, false)), "your own")
	e.refused(sendErr(ask(unit/1000, false)), "whole cents")
	e.refused(sendErr(ask(0, false)), "how much")
	e.refused(sendErr(ask(101*unit, false)), "at most $100.00")

	eth := w.evm[third].c.balance(we.addr)
	q, err := w.Send(SendReq{Chain: usdThird, Address: to, Sats: 30*unit + 50*usdCent, All: false}, true)
	e.ok(err)
	if q.Total != q.Sats || q.FeeIn != evmTicker(third) || q.Fee <= 0 || q.Left != 100*unit-q.Sats || q.Most != 100*unit {
		t.Fatalf("%+v", q)
	}
	// The rest can go before the first is in a block, but not the same dollars again.
	e.refused(sendErr(ask(80*unit, false)), "waiting for a block")
	e.restart("wallet")
	w = e.w
	e.refused(sendErr(ask(80*unit, false)), "waiting for a block")
	q2, err := w.Send(SendReq{Chain: usdThird, Address: to, Sats: 0, All: true}, true)
	e.ok(err)
	if q.Sats+q2.Sats != 100*unit {
		t.Fatalf("%d and %d", q.Sats, q2.Sats)
	}
	e.refused(sendErr(ask(usdCent, false)), "waiting for a block")
	e.mineAll()
	if got := we.c.coins(to); got != 100*unit || e.usd() != 0 {
		t.Fatalf("%d arrived, %d left", got, e.usd())
	}
	if h := w.hist[len(w.hist)-1]; h.Kind != "send" || h.Chain != usdThird || h.Sats != q2.Sats {
		t.Fatalf("history: %+v", h)
	}
	// What whoever gets it finds out about it (wallet_requests.go).
	now := w.evm[usdThird]
	me := now.addr
	now.addr = to
	sats, over := w.arrived(usdThird, q.Txid)
	now.addr = me
	if sats != q.Sats || over {
		t.Fatalf("arrived: %d %v", sats, over)
	}
	if sats, over := w.arrived(usdThird, q.Txid); sats != 0 || !over {
		t.Fatalf("arrived for the sender: %d %v", sats, over)
	}
	if sats, _ := w.arrived(third, q.Txid); sats != 0 {
		t.Fatalf("dollars arrived as %d coins", sats)
	}
	paid := new(big.Int).Sub(eth, w.evm[third].c.balance(we.addr))
	if most := toWei(q.Fee + q2.Fee); paid.Sign() <= 0 || paid.Cmp(most) > 0 {
		t.Fatalf("fees took %s wei, said at most %s", paid, most)
	}

	// With only a dollar vault open, the gas for leaving it stays when ETH is sent.
	e.moveIn(100 * unit)
	all, err := w.Send(SendReq{Chain: third, Address: to, Sats: 0, All: true}, false)
	e.ok(err)
	if !strings.Contains(all.Warn, "vault is open") {
		t.Fatalf("%+v", all)
	}
}
