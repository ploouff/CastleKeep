//go:build !js

package main

// Dollars on Base: the tests for dollars on Ethereum, on Base instead.

import (
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/demo"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
)

func onBase(t *testing.T) { thirdIs(t, "base") }

func TestDollarVaultBase(t *testing.T)             { onBase(t); TestDollarVault(t) }
func TestDollarsLeaveAloneBase(t *testing.T)       { onBase(t); TestDollarsLeaveAlone(t) }
func TestDollarsSavedBase(t *testing.T)            { onBase(t); TestDollarsSaved(t) }
func TestDollarsInterruptedBase(t *testing.T)      { onBase(t); TestDollarsInterrupted(t) }
func TestDollarsTowerBase(t *testing.T)            { onBase(t); TestDollarsTower(t) }
func TestDollarsPublicBase(t *testing.T)           { onBase(t); TestDollarsPublic(t) }
func TestDollarsSharedBase(t *testing.T)           { onBase(t); TestDollarsShared(t) }
func TestDollarsOldCopyBase(t *testing.T)          { onBase(t); TestDollarsOldCopy(t) }
func TestDollarsReservesBase(t *testing.T)         { onBase(t); TestDollarsReserves(t) }
func TestDollarsTwoExchangesBase(t *testing.T)     { onBase(t); TestDollarsTwoExchanges(t) }
func TestDollarOrdersBase(t *testing.T)            { onBase(t); TestDollarOrders(t) }
func TestDollarOrdersInterruptedBase(t *testing.T) { onBase(t); TestDollarOrdersInterrupted(t) }
func TestAttackDollarFillBase(t *testing.T)        { onBase(t); TestAttackDollarFill(t) }
func TestSendDollarsBase(t *testing.T)             { onBase(t); TestSendDollars(t) }
func TestFeeDollarsBase(t *testing.T)              { onBase(t); TestFeeDollars(t) }
func TestFirstCoinsDollarsBase(t *testing.T)       { onBase(t); TestFirstCoinsDollars(t) }
func TestHuntBase(t *testing.T)                    { onBase(t); TestHunt(t) }

// TestDollarsTwoNetworks: one wallet with dollars on two networks. Each pays
// for its own orders and takes its own sales' money, also after a restart.
func TestDollarsTwoNetworks(t *testing.T) { dollarsTwoNetworks(t, "base") }

func dollarsTwoNetworks(t *testing.T, net string) {
	e := dollarEnv(t)
	two, price := nodes.USDOn(net), int64(0)
	ee := engine(t, net).(*demo.EthDemo).EthEngine
	e.ok(ee.FundAddress(e.x.AttachEVM(net, ee.Endpoint(), ee.Cfg.DefaultPrice), 10*basics.Unit))
	e.ok(ee.FundAddress(e.w.AttachEVM(net, ee.Endpoint()), 2*basics.Unit))
	e.more = append(e.more, ee)
	e.mineAll()
	makeDollars(t, two, e.w, e.x, e.mineAll)
	in := func(usd string, sats int64) {
		t.Helper()
		_, err := e.w.Buy(usd, sats, 0)
		e.ok(err)
		e.until(usd, 8)
	}
	in(basics.USDID, 1000*basics.Unit)
	in(two, 3000*basics.Unit)
	e.ready("btc")
	if a, b := e.agree(basics.USDID), e.agree(two); a != 1000*basics.Unit || b != 3000*basics.Unit {
		t.Fatalf("%d and %d", a, b)
	}
	e.setCash(0)
	price = e.price("btc")
	var b talk.BookResp
	held := func(usd string) int64 {
		e.w.Reads.Sent("")
		e.ok(e.w.Call("/v1/book", talk.BookReq{Chain: usd, Account: e.w.Account}, &b))
		return b.Hold.Sell
	}

	// Orders waiting at the same time, one paid from each, and one that only
	// the second network has enough for.
	const sats = 200_000
	low := basics.RoundPrice(price * 9 / 10)
	cost := basics.OrderCost(sats, low) * basics.USDCent
	_, err := e.w.Place("btc", wallet.OrderSpec{Side: "buy", Price: low, Sats: basics.CoinsFor(1500*100, low), With: basics.USDID})
	e.refused(err, "")
	var ids []int
	for _, usd := range []string{basics.USDID, two, basics.USDID} {
		id, err := e.w.Place("btc", wallet.OrderSpec{Side: "buy", Price: low, Sats: sats, With: usd})
		e.ok(err)
		if m := e.mine1("btc", id); m.With != usd {
			t.Fatalf("%+v, want %s", m, usd)
		}
		ids = append(ids, id)
	}
	if a, b := held(basics.USDID), held(two); a != 2*cost || b != cost {
		t.Fatalf("set aside: %d and %d, want %d and %d", a, b, 2*cost, cost)
	}
	e.restart("both")
	coin := e.agree("btc")
	e.house("btc", "sell", low, 3*sats)
	e.w.Tick()
	e.w.Tick()
	if a, b := e.agree(basics.USDID), e.agree(two); a != 1000*basics.Unit-2*cost || b != 3000*basics.Unit-cost || e.agree("btc") != coin+3*sats || e.x.Cash(e.w.Account) != 0 {
		t.Fatalf("paid %d and %d for %d, want %d and %d", 1000*basics.Unit-a, 3000*basics.Unit-b, e.agree("btc")-coin, 2*cost, cost)
	}
	for _, id := range ids {
		if m := e.mine1("btc", id); m.Status != "filled" {
			t.Fatalf("%+v", m)
		}
	}
	e.noHouse("btc")

	// Sales whose money goes to one and the other.
	one, other := e.agree(basics.USDID), e.agree(two)
	e.house("btc", "buy", price, 3*sats)
	for i, usd := range []string{two, basics.USDID, two} {
		if _, err := e.w.Place("btc", wallet.OrderSpec{Side: "sell", Price: price, Sats: sats, With: usd}); err != nil {
			t.Fatal(i, err)
		}
	}
	e.restart("wallet")
	for i := 0; i < 12 && len(e.w.IntoVault) != 0; i++ {
		e.w.IntoNext = time.Time{}
		e.mineAll()
	}
	e.until(basics.USDID, 8)
	e.until(two, 8)
	c := basics.OrderCost(sats, price) * basics.USDCent
	if a, b := e.agree(basics.USDID), e.agree(two); a != one+c || b != other+2*c || e.x.Cash(e.w.Account) != 0 {
		t.Fatalf("%d and %d more, want %d and %d; cash %d", a-one, b-other, c, 2*c, e.x.Cash(e.w.Account))
	}

	// A buy and a sale straight away with the second one's.
	other = e.agree(two)
	_, err = e.w.BuyWith(wallet.BuyReq{Chain: "btc", Sats: sats, With: two})
	e.ok(err)
	e.until("btc", 6)
	if got := e.agree(two); got != other-c {
		t.Fatalf("paid %d, want %d", other-got, c)
	}
	_, err = e.w.SellToDollars("btc", two, sats, 0)
	e.ok(err)
	if got := e.agree(two); got != other {
		t.Fatalf("%d instead of %d after buying and selling the same", got, other)
	}

	// From one network to the other, when the exchange's side there has room.
	one = e.agree(basics.USDID)
	e.ok(e.w.Swap(two, basics.USDID, 20*basics.Unit))
	if a, b := e.agree(basics.USDID), e.agree(two); a != one+20*basics.Unit || b != other-20*basics.Unit {
		t.Fatalf("moved %d out and %d in", other-b, a-one)
	}

	// Settling one leaves the other alone.
	id1, err := e.w.Place("btc", wallet.OrderSpec{Side: "buy", Price: low, Sats: sats, With: basics.USDID})
	e.ok(err)
	id2, err := e.w.Place("btc", wallet.OrderSpec{Side: "buy", Price: low, Sats: sats, With: two})
	e.ok(err)
	left := e.agree(two)
	e.ok(e.w.Settle(two))
	e.mineAll()
	if a, b := e.mine1("btc", id1), e.mine1("btc", id2); a.Status != "open" || b.Status != "cancelled" {
		t.Fatalf("after settling %s: %s and %s", two, a.Status, b.Status)
	}
	if got := e.w.EVM[two].C.Coins(e.w.EVM[two].Addr); got != left {
		t.Fatalf("the wallet has %d of %d", got, left)
	}
	e.agree(basics.USDID)
	e.agreeCash()
}
