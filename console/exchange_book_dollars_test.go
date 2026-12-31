//go:build !js

package main

import (
	"fmt"
	"math/big"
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

// house puts one of the exchange's own quotes in the book, and matches it.
func (e *finishEnv) house(chain, side string, price, sats int64) {
	e.x.Mu.Lock()
	defer e.x.Mu.Unlock()
	b := e.x.BookFor(chain)
	b.Seq++
	o := &exchange.BookOrder{House: true, Chain: chain, Side: side, Price: price, Sats: sats, Left: sats, Seq: b.Seq, Status: "open"}
	b.Orders = append(b.Orders, o)
	e.x.Match(b, o)
}

func (e *finishEnv) noHouse(chain string) {
	e.x.Mu.Lock()
	defer e.x.Mu.Unlock()
	for _, o := range e.x.BookFor(chain).Orders {
		if o.House {
			o.Status = "cancelled"
		}
	}
}

func (e *finishEnv) setCash(c int64) {
	e.x.Mu.Lock()
	e.x.CashOf[e.w.Account] = c
	e.x.Mu.Unlock()
	e.w.Reads.Sent("")
}

func (e *finishEnv) mine1(chain string, id int) talk.BookOrderView {
	e.t.Helper()
	b, err := e.w.Book(chain)
	e.ok(err)
	for _, m := range b.Mine {
		if m.ID == id {
			return m
		}
	}
	e.t.Fatalf("no order #%d", id)
	return talk.BookOrderView{}
}

// TestDollarOrders: limit orders paid from the dollar vault, and sales whose
// money goes there, on both kinds of chain.
func TestDollarOrders(t *testing.T) {
	for _, chain := range []string{"btc", third} {
		t.Run(chain, func(t *testing.T) {
			e := dollarEnv(t)
			e.ready(chain)
			e.moveIn(5000 * basics.Unit)
			e.setCash(0)
			price := e.price(chain)
			sats := map[string]int64{"btc": 1_000_000, third: 20_000_000}[chain]
			cost := func(n int64) int64 { return basics.OrderCost(n, price) * basics.USDCent }
			held := func() int64 {
				e.w.Reads.Sent("")
				var b talk.BookResp
				e.ok(e.w.Call("/v1/book", talk.BookReq{Chain: usdThird, Account: e.w.Account}, &b))
				return b.Hold.Sell
			}

			// One that matches straight away.
			e.house(chain, "sell", price, sats)
			usd, coin, trades := e.agree(usdThird), e.agree(chain), len(e.w.Hist)
			_, err := e.w.Place(chain, wallet.OrderSpec{Side: "buy", Price: price, Sats: sats})
			e.refused(err, "of cash free")
			id, err := e.w.Place(chain, wallet.OrderSpec{Side: "buy", Price: price, Sats: sats, With: usdThird})
			e.ok(err)
			if u, c := e.agree(usdThird), e.agree(chain); u != usd-cost(sats) || c != coin+sats || e.x.Cash(e.w.Account) != 0 || held() != 0 {
				t.Fatalf("paid %d of %d, got %d, cash %d, held %d", usd-u, cost(sats), c-coin, e.x.Cash(e.w.Account), held())
			}
			if h := e.w.Hist; len(h) != trades+1 || h[trades].Kind != "buy" || h[trades].Chain != chain || h[trades].Note != fmt.Sprintf("order #%d", id) || h[trades].Cents != basics.OrderCost(sats, price) {
				t.Fatalf("history: %+v", h[trades:])
			}

			// One that waits: its dollars are set aside, and it survives a restart.
			usd, coin = e.agree(usdThird), e.agree(chain)
			low := basics.RoundPrice(price * 9 / 10)
			id, err = e.w.Place(chain, wallet.OrderSpec{Side: "buy", Price: low, Sats: sats, With: usdThird})
			e.ok(err)
			if m := e.mine1(chain, id); m.Status != "open" || m.With != usdThird {
				t.Fatalf("%+v", m)
			}
			if n, want := held(), basics.OrderCost(sats, low)*basics.USDCent; n != want {
				t.Fatalf("%d set aside, want %d", n, want)
			}
			e.refused(e.w.Order(usdThird, "sell", usd), "set")
			if q, err := e.w.BuyQuote(wallet.BuyReq{Chain: chain, Sats: basics.CoinsFor(usd/basics.USDCent, price), With: usdThird}); err == nil || !q.NeedCash {
				t.Fatalf("a buy with dollars that are set aside: %+v, %v", q, err)
			}
			_, err = e.w.Place(chain, wallet.OrderSpec{Side: "buy", Price: low, Sats: basics.CoinsFor((usd-held())/basics.USDCent+100, low), With: usdThird})
			e.refused(err, "")
			_, err = e.w.Place(chain, wallet.OrderSpec{Side: "buy", Price: low, Sats: 1000, Link: id})
			e.refused(err, "")
			nid, _, err := e.w.Replace(chain, id, low, sats/2, 0)
			e.ok(err)
			if m := e.mine1(chain, nid); m.With != usdThird || e.x.Cash(e.w.Account) != 0 {
				t.Fatalf("a changed order pays another way: %+v", m)
			}
			e.restart("both")
			e.house(chain, "sell", low, sats)
			e.w.Tick()
			if u, c := e.agree(usdThird), e.agree(chain); u != usd-basics.OrderCost(sats/2, low)*basics.USDCent || c != coin+sats/2 || held() != 0 {
				t.Fatalf("paid %d, got %d, held %d", usd-u, c-coin, held())
			}
			e.noHouse(chain)

			// A sale whose money goes into the vault.
			usd, coin = e.agree(usdThird), e.agree(chain)
			e.w.NoticeList = nil
			e.house(chain, "buy", price, sats)
			id, err = e.w.Place(chain, wallet.OrderSpec{Side: "sell", Price: price, Sats: sats, With: usdThird})
			e.ok(err)
			if b := e.w.BookSnapshot(chain); b.Mine[len(b.Mine)-1].ID != id || b.Mine[len(b.Mine)-1].With != usdThird {
				t.Fatalf("the page isn't told where the money goes: %+v", b.Mine)
			}
			e.restart("wallet")
			for i := 0; i < 8 && (len(e.w.IntoVault) != 0 || e.buyNow(usdThird) != nil && e.buyNow(usdThird).End == ""); i++ {
				e.w.IntoNext = time.Time{}
				e.mineAll()
			}
			if u, c := e.agree(usdThird), e.agree(chain); u != usd+cost(sats) || c != coin-sats || e.x.Cash(e.w.Account) != 0 {
				t.Fatalf("%d more dollars, want %d; %d coins sold; cash %d; %+v", u-usd, cost(sats), coin-c, e.x.Cash(e.w.Account), e.w.NoticeList)
			}
			if e.said("into your vault") == 0 {
				t.Fatalf("not told: %+v", e.w.NoticeList)
			}

			// Settling the dollar vault ends the orders it was going to pay for.
			id, err = e.w.Place(chain, wallet.OrderSpec{Side: "buy", Price: low, Sats: sats, With: usdThird})
			e.ok(err)
			e.ok(e.w.Settle(usdThird))
			if m := e.mine1(chain, id); m.Status != "cancelled" {
				t.Fatalf("%+v", m)
			}
			e.mineAll()
			_, err = e.w.Place(chain, wallet.OrderSpec{Side: "buy", Price: low, Sats: sats, With: usdThird})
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
	e.moveIn(9000 * basics.Unit)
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
				usd, coin, trades := e.agree(usdThird), e.agree(chain), len(e.w.Hist)
				e.house(chain, "sell", price, sats)
				lost := e.line.lost
				e.line.lose(path, map[string]int{"/v1/fills/next": 1, "/v1/swap/buy": 1}[path]+map[string]int{"/v1/eth/commit": 2, "/v1/order/commit": 2}[path], request)
				id, err := e.w.Place(chain, wallet.OrderSpec{Side: "buy", Price: price, Sats: sats, With: usdThird})
				if err == nil || id == 0 || e.line.lost == lost {
					t.Fatalf("%s: %d, %v, %d lost", what, id, err, e.line.lost-lost)
				}
				if c := e.x.Cash(e.w.Account); c != 0 && c != basics.OrderCost(sats, price) {
					t.Fatalf("%s: cash %d", what, c)
				}
				e.line.lose("", 0, false)
				e.restart(who)
				e.w.Tick()
				e.w.Tick()
				cost := basics.OrderCost(sats, price) * basics.USDCent
				if u, c := e.agree(usdThird), e.agree(chain); u != usd-cost || c != coin+sats || e.x.Cash(e.w.Account) != 0 {
					t.Fatalf("%s: paid %d of %d, got %d of %d, cash %d", what, usd-u, cost, c-coin, sats, e.x.Cash(e.w.Account))
				}
				if o := e.w.Placed[id]; o.Left != 0 || len(e.w.Hist) != trades+1 || e.w.SwapOpen != nil {
					t.Fatalf("%s: %+v, %d trades, swap left: %v", what, o, len(e.w.Hist)-trades, e.w.SwapOpen != nil)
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
	e.moveIn(1000 * basics.Unit)
	e.setCash(0)
	w := e.w
	price := e.price(third)
	const sats = 10_000_000
	id, err := w.Place(third, wallet.OrderSpec{Side: "buy", Price: price, Sats: sats, With: usdThird})
	e.ok(err)
	e.house(third, "sell", price, sats)
	var f talk.FillOffer
	e.refused(w.Call("/v1/fills/next", talk.FillReq{Account: w.Account, Chain: third, Proto: talk.SafeProto}, &f), "older than the exchange")
	e.ok(w.Call("/v1/fills/next", talk.FillReq{Account: w.Account, Chain: third, Proto: talk.CentProto}, &f))
	if f.OrderID != id || f.Pay == nil {
		t.Fatalf("%+v", f)
	}
	we := w.EVM[third]
	sig, err := w.EthSign(we, we.Vault, nodes.ForState, rules.EthOffered(f.Leg.Eth))
	e.ok(err)
	e.refused(w.Call("/v1/eth/commit", talk.EthCommitReq{VaultID: we.Vault.Key(), Nonce: f.Leg.Eth.Nonce, UserSig: sig, Chain: third}, nil), "selling side comes first")
	// The dollars are spoken for, also while the fill waits.
	uv := w.EVM[usdThird].Vault
	var off talk.EthStateOffer
	e.refused(w.Call("/v1/eth/order", talk.EthOrderReq{VaultID: uv.Key(), Side: "sell", Sats: uv.Latest().UserSats, Chain: usdThird}, &off), "set")
	// Somebody else's dollar vault can't pay.
	req := talk.PlaceReq{Account: w.Account, Chain: third, VaultID: we.Vault.Key(), Side: "buy", Price: price, Sats: 1000, PriceUnit: basics.PerDollar, Proto: talk.CentProto, Pay: "999"}
	e.refused(w.Call("/v1/book/place", req, nil), "")
	// Only dollars pay, not another coin's vault, ...
	req.Pay = third + ":" + we.Vault.Key()
	e.refused(w.Call("/v1/book/place", req, nil), "")
	// ... and the same dollars aren't free again for a vault named another way.
	req.Pay, req.Price = usdThird+":"+uv.Key(), basics.RoundPrice(price*9/10)
	free := uv.Latest().UserSats/basics.USDCent - basics.OrderCost(sats, price)
	if req.Sats = basics.CoinsFor(free+100, req.Price); req.Sats >= e.x.EVM[third].Vaults[we.Vault.Key()].Latest().ExchSats {
		t.Fatal("the vault is too small for this test")
	}
	e.refused(w.Call("/v1/book/place", req, nil), "your dollar vault has")
	w.Mu.Lock()
	w.DropNow(third)
	w.DropNow(usdThird)
	w.Mu.Unlock()
	w.Tick()
	if c := e.x.Cash(w.Account); c != 0 || w.Placed[id].Left != 0 {
		t.Fatalf("the wallet couldn't finish it after all: cash %d, %+v", c, w.Placed[id])
	}
	e.agree(third)
	e.agree(usdThird)
}

// TestSendDollars: dollars go from the wallet to another address.
func TestSendDollars(t *testing.T) {
	e := dollarEnv(t)
	w := e.w
	we := w.EVM[usdThird]
	to, own, old := "0x2222222222222222222222222222222222222222", nodes.TokenOf(we.C.Contract), w.EVM[third].Q.Contract
	if third == basics.SolID {
		p, err := we.C.SolProgram()
		e.ok(err)
		_, a := solKey()
		to, own, old = a.String(), p.Dollar().String(), p.Purse(a).String()
	}
	ask := func(sats int64, all bool) (wallet.SendQuote, error) {
		return w.Send(wallet.SendReq{Chain: usdThird, Address: to, Sats: sats, All: all}, false)
	}
	e.refused(sendErr(ask(5*basics.Unit, false)), "no dollars to send")
	e.moveIn(100 * basics.Unit)
	e.refused(sendErr(ask(5*basics.Unit, false)), "settle it first")
	e.ok(w.Settle(usdThird))
	e.mineAll()
	e.mineAll()
	if e.usd() != 100*basics.Unit {
		t.Fatalf("%d in the wallet", e.usd())
	}
	for _, bad := range []string{we.C.Contract, own, w.EVM[third].C.Contract, old} {
		why := map[bool]string{true: "program", false: "contract"}[third == basics.SolID]
		e.refused(sendErr(w.Send(wallet.SendReq{Chain: usdThird, Address: bad, Sats: basics.Unit, All: false}, false)), why)
		e.refused(sendErr(w.Send(wallet.SendReq{Chain: third, Address: bad, Sats: basics.Unit / 100, All: false}, false)), why)
	}
	e.refused(sendErr(w.Send(wallet.SendReq{Chain: usdThird, Address: w.EVM[third].Addr, Sats: basics.Unit, All: false}, false)), "your own")
	e.refused(sendErr(ask(basics.Unit/1000, false)), "whole cents")
	e.refused(sendErr(ask(0, false)), "how much")
	e.refused(sendErr(ask(101*basics.Unit, false)), "at most $100.00")

	eth := w.EVM[third].C.Balance(we.Addr)
	q, err := w.Send(wallet.SendReq{Chain: usdThird, Address: to, Sats: 30*basics.Unit + 50*basics.USDCent, All: false}, true)
	e.ok(err)
	if q.Total != q.Sats || q.FeeIn != wallet.EVMTicker(third) || q.Fee <= 0 || q.Left != 100*basics.Unit-q.Sats || q.Most != 100*basics.Unit {
		t.Fatalf("%+v", q)
	}
	// The rest can go before the first is in a block, but not the same dollars again.
	e.refused(sendErr(ask(80*basics.Unit, false)), "waiting for a block")
	e.restart("wallet")
	w = e.w
	e.refused(sendErr(ask(80*basics.Unit, false)), "waiting for a block")
	q2, err := w.Send(wallet.SendReq{Chain: usdThird, Address: to, Sats: 0, All: true}, true)
	e.ok(err)
	if q.Sats+q2.Sats != 100*basics.Unit {
		t.Fatalf("%d and %d", q.Sats, q2.Sats)
	}
	e.refused(sendErr(ask(basics.USDCent, false)), "waiting for a block")
	e.mineAll()
	if got := we.C.Coins(to); got != 100*basics.Unit || e.usd() != 0 {
		t.Fatalf("%d arrived, %d left", got, e.usd())
	}
	if h := w.Hist[len(w.Hist)-1]; h.Kind != "send" || h.Chain != usdThird || h.Sats != q2.Sats {
		t.Fatalf("history: %+v", h)
	}
	// What whoever gets it finds out about it (wallet/requests.go).
	now := w.EVM[usdThird]
	me := now.Addr
	now.Addr = to
	sats, over := w.Arrived(usdThird, q.Txid)
	now.Addr = me
	if sats != q.Sats || over {
		t.Fatalf("arrived: %d %v", sats, over)
	}
	if sats, over := w.Arrived(usdThird, q.Txid); sats != 0 || !over {
		t.Fatalf("arrived for the sender: %d %v", sats, over)
	}
	if sats, _ := w.Arrived(third, q.Txid); sats != 0 {
		t.Fatalf("dollars arrived as %d coins", sats)
	}
	paid := new(big.Int).Sub(eth, w.EVM[third].C.Balance(we.Addr))
	if most := nodes.ToWei(q.Fee + q2.Fee); paid.Sign() <= 0 || paid.Cmp(most) > 0 {
		t.Fatalf("fees took %s wei, said at most %s", paid, most)
	}

	// With only a dollar vault open, the gas for leaving it stays when ETH is sent.
	e.moveIn(100 * basics.Unit)
	all, err := w.Send(wallet.SendReq{Chain: third, Address: to, Sats: 0, All: true}, false)
	e.ok(err)
	if !strings.Contains(all.Warn, "vault is open") {
		t.Fatalf("%+v", all)
	}
}
