//go:build !js

package main

import (
	"io"
	"math/big"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestFeeMaths: the sums both sides work out must never ask for more than
// there is, and never leave the exchange with less than the exact sum.
func TestFeeMaths(t *testing.T) {
	for _, c := range []struct{ cost, rate, fee int64 }{
		{10_000, 50, 50}, {10_000, 10, 10}, {1, 50, 1}, {199, 50, 1}, {200, 50, 1}, {201, 50, 2}, {999, 10, 1}, {1000, 10, 1}, {1001, 10, 2},
		{10_000, 0, 0}, {0, 50, 0}, {-500, 50, 0}, {1_000_000_000_000_000, 200, 20_000_000_000_000},
	} {
		if got := feeOf(c.cost, c.rate); got != c.fee {
			t.Fatalf("the fee on %d at %d is %d, want %d", c.cost, c.rate, got, c.fee)
		}
	}
	if withFee(true, 10_000, 50) != 10_050 || withFee(false, 10_000, 50) != 9_950 {
		t.Fatal("withFee")
	}
	for r, want := range map[int64]string{50: "0.5%", 10: "0.1%", 0: "0%", 125: "1.25%", 200: "2%"} {
		if fmtRate(r) != want {
			t.Fatalf("%d is %q", r, fmtRate(r))
		}
	}
	rnd := rand.New(rand.NewSource(1))
	for i := 0; i < 200_000; i++ {
		rate, cents := rnd.Int63n(feeMost+1), rnd.Int63n(1<<uint(rnd.Intn(40)))
		c := beforeFee(cents, rate)
		if withFee(true, c, rate) > cents || withFee(true, c+1, rate) <= cents {
			t.Fatalf("%d cents at %d: %d isn't the most", cents, rate, c)
		}
		// A buyer pays at least the exact sum, a seller gets at most that.
		price, sats := 1+rnd.Int63n(100_000*perDollar), 1+rnd.Int63n(1000*unit)
		exact := new(big.Int).Mul(big.NewInt(sats), big.NewInt(price))
		whole := func(n int64) *big.Int { return new(big.Int).Mul(big.NewInt(n), big.NewInt(centParts)) }
		if b := tradeCost(true, sats, price); whole(b).Cmp(exact) < 0 || whole(b-1).Cmp(exact) >= 0 {
			t.Fatalf("buying %d at %d costs %d", sats, price, b)
		}
		if s := tradeCost(false, sats, price); whole(s).Cmp(exact) > 0 || whole(s+1).Cmp(exact) <= 0 {
			t.Fatalf("selling %d at %d brings %d", sats, price, s)
		}
		// A swap never needs more cash than it brings.
		p2 := 1 + rnd.Int63n(100_000*perDollar)
		brings, gets, takes, fee := swapSums("btc", sats, 0, price, p2, rate)
		if takes > brings || brings+fee != orderCost(sats, price) || tradeCost(true, gets, p2) != takes {
			t.Fatalf("swap %d at %d for %d (fee %d): %d %d %d %d", sats, price, p2, rate, brings, gets, takes, fee)
		}
		brings, gets, takes, fee = swapSums(usdID, cents*usdCent, 0, perDollar, p2, rate)
		if brings != cents || takes > brings || tradeCost(true, gets, p2)+fee != takes {
			t.Fatalf("%d cents for coins at %d (fee %d): %d %d %d %d", cents, p2, rate, brings, gets, takes, fee)
		}
		// Exactly that many coins, paid with dollars: the sale is what it takes.
		need := withFee(true, tradeCost(true, sats, price), rate)
		if brings, gets, takes, _ = swapSums(usdID, need*usdCent, sats, perDollar, price, rate); brings != takes || gets != sats {
			t.Fatalf("%d for %d: %d %d %d", sats, need, brings, gets, takes)
		}
	}
}

// TestFeeParts: an order that fills in parts, some of which don't happen, costs
// what it does in one go: never more than was set aside, never less than the
// exact sum. The wallet agrees with each part, in whatever order it signs them,
// and not with one that takes a cent too many.
func TestFeeParts(t *testing.T) {
	rnd := rand.New(rand.NewSource(2))
	for i := 0; i < 20_000; i++ {
		limit, sats := 1+rnd.Int63n(1<<uint(1+rnd.Intn(36))), 1000+rnd.Int63n(1<<uint(1+rnd.Intn(36)))
		side := []string{"buy", "sell"}[rnd.Intn(2)]
		o := &bookOrder{side: side, price: limit, left: sats, fee: rnd.Int63n(feeMost + 1)}
		w := &wOrder{Side: side, Fee: o.fee}
		var legs []*fillLeg
		var paid int64 // what the buyer paid, or the seller got, with every fill so far
		aside, exact := o.needs(), new(big.Int)
		add := func(l *fillLeg, n int64) {
			paid += n * l.cash()
			e := new(big.Int).Mul(big.NewInt(l.sats), big.NewInt(l.price))
			exact.Add(exact, e.Mul(e, big.NewInt(n)))
		}
		drops := 0
		for o.left > 0 && len(legs) < 40 {
			n, price := 1+rnd.Int63n(o.left), limit
			if side == "buy" {
				price -= rnd.Int63n(limit/50 + 1)
			} else {
				price += rnd.Int63n(limit/50 + 1)
			}
			o.left -= n
			l := &fillLeg{order: o, side: side, sats: n, price: price, priced: true}
			l.costs, l.fees = o.take(n, price)
			if rnd.Intn(8) == 0 {
				o.undo(l)
				drops++
				continue
			}
			add(l, 1)
			legs = append(legs, l)
			if side == "buy" && paid+o.needs() > aside+2*int64(min(drops, 1)) { // (a fill that didn't happen can cost a part of a cent)
				t.Fatalf("a buy at %d (fee %d): %d paid and %d to go, set aside %d", limit, o.fee, paid, o.needs(), aside)
			}
		}
		// Against the exact sum of the coins, before the fee.
		var costs, fees int64
		for _, l := range legs {
			costs, fees = costs+l.costs, fees+l.fees
		}
		q, r := new(big.Int).QuoRem(exact, big.NewInt(centParts), new(big.Int))
		want := q.Int64()
		if side == "buy" && r.Sign() > 0 {
			want++
		}
		if off := costs - want; off < -int64(drops) || off > int64(drops) {
			t.Fatalf("a %s at %d in %d parts (%d dropped) came to %d, want %d", side, limit, len(legs), drops, costs, want)
		}
		if off := fees - feeOf(costs, o.fee); off < -int64(drops) || off > int64(drops) {
			t.Fatalf("a %s at %d in %d parts (%d dropped): a fee of %d, want %d", side, limit, len(legs), drops, fees, feeOf(costs, o.fee))
		}
		rnd.Shuffle(len(legs)/2, func(a, b int) { legs[2*a], legs[2*a+1] = legs[2*a+1], legs[2*a] })
		for _, l := range legs {
			c, f, over, ok := w.terms().agrees(FillOffer{Sats: l.sats, Price: l.price, Priced: true, Cost: l.costs, Fee: l.fees})
			if !ok || c != l.costs || f != l.fees {
				t.Fatalf("the wallet doesn't agree with %+v (%d over)", l, over)
			}
			w.Over = over
		}
	}

	// An exchange that takes a cent more each time doesn't get far.
	w, took := &wOrder{Side: "buy", Fee: 10}, 0
	for ; took < 100; took++ {
		cost, _ := divRest(100_001, 65_000*perDollar, centParts)
		_, _, over, ok := w.terms().agrees(FillOffer{Sats: 100_001, Price: 65_000 * perDollar, Priced: true, Cost: cost + 1, Fee: feeOf(cost+1, 10)})
		if !ok {
			break
		}
		w.Over = over
	}
	if took < 3 || took > 15 {
		t.Fatalf("the wallet let the exchange skim %d fills", took)
	}
	for _, f := range []FillOffer{{Cost: 6502, Fee: 7}, {Cost: 6499, Fee: 7}, {Cost: 6500, Fee: 8}, {Cost: 6500, Fee: 5}} {
		if f.Sats, f.Price, f.Priced = 100_000, 65_000*perDollar, true; true {
			if _, _, _, ok := (orderTerms{Side: "buy", Fee: 10}).agrees(f); ok {
				t.Fatalf("the wallet agrees with %+v", f)
			}
		}
	}
}

// fees sets the exchange's rates, and has the wallet forget what it read.
func (e *finishEnv) fees(now, book int64) {
	e.t.Helper()
	_, err := e.x.setFees(FeesReq{now, book})
	e.ok(err)
	e.w.reads.sent("")
}

// feesTaken is what the exchange counted.
func (e *finishEnv) feesTaken() int64 {
	e.x.mu.Lock()
	defer e.x.mu.Unlock()
	return e.x.feesView(time.Now()).Week
}

// paid runs f and checks the money: the cash changes by want, the fee is fee,
// and both the history and the exchange's own count say so too.
func (e *finishEnv) paid(what string, want, fee int64, f func()) {
	e.t.Helper()
	cash, taken, hist := e.x.Cash(e.w.Account), e.feesTaken(), len(e.w.hist)
	f()
	if got := e.x.Cash(e.w.Account) - cash; got != want {
		e.t.Fatalf("%s: the cash changed by %d, want %d", what, got, want)
	}
	if got := e.feesTaken() - taken; got != fee {
		e.t.Fatalf("%s: the exchange counted %d of fees, want %d", what, got, fee)
	}
	var said, cents int64
	for _, h := range e.w.hist[hist:] {
		said += h.Fee
		switch {
		case h.Kind == "buy" || h.Kind == "movein":
			cents -= h.Cents
		case h.Kind == "sell" || h.Kind == "moveout":
			cents += h.Cents
		}
		if h.With == usdThird { // a coin's own entry says the dollars moved too
			if h.Kind == "buy" {
				cents += h.Cents
			} else {
				cents -= h.Cents
			}
		}
	}
	if said != fee || cents != want {
		e.t.Fatalf("%s: the history says %d and a fee of %d, want %d and %d: %+v", what, cents, said, want, fee, e.w.hist[hist:])
	}
}

// TestFeeTrades: buying, selling and swapping at the exchange's price.
func TestFeeTrades(t *testing.T) {
	askAtOnce(t)
	e := newFinish(t)
	e.ready("btc", third)
	e.fees(feeNowDefault, feeBookDefault)
	const sats = 3_000_000
	for _, chain := range []string{"btc", third} {
		cost := orderCost(sats, e.price(chain))
		fee := feeOf(cost, 50)
		if fee < 10 {
			t.Fatalf("%s: a fee of %d cents tests nothing", chain, fee)
		}
		share := e.agree(chain)
		e.paid(chain+" buy", -cost-fee, fee, func() { e.ok(e.trade(chain, "buy", sats)) })
		e.paid(chain+" sell", cost-fee, fee, func() { e.ok(e.trade(chain, "sell", sats)) })
		if e.agree(chain) != share {
			t.Fatalf("%s: the fee touched the coins", chain)
		}
		// The answer gets lost, and either program stops: it's charged once.
		for _, who := range restarts {
			e.paid(chain+" lost answer, restart "+who, -cost-fee, fee, func() {
				e.line.lose(commitPath(chain), 2, false)
				e.unfinished(e.trade(chain, "buy", sats))
				e.restart(who)
				e.w.Tick()
				e.agree(chain)
			})
			e.paid(chain+" and back", cost-fee, fee, func() { e.ok(e.trade(chain, "sell", sats)) })
		}
		// With cash for the coins but not the fee, it's refused.
		had := e.x.Cash(e.w.Account)
		e.setCash(cost + fee - 1)
		e.refused(e.trade(chain, "buy", sats), "That costs")
		e.setCash(cost + fee)
		e.paid(chain+" with the last cent", -cost-fee, fee, func() { e.ok(e.trade(chain, "buy", sats)) })
		e.setCash(had)
	}

	// Swaps pay it once, out of the sale.
	for _, c := range [][2]string{{"btc", third}, {third, "btc"}} {
		sats := int64(sats)
		if c[0] == "btc" {
			sats /= 10 // (there's room for that much on the other side)
		}
		pf, pt := e.price(c[0]), e.price(c[1])
		brings, gets, takes, fee := swapSums(c[0], sats, 0, pf, pt, 50)
		if fee != feeOf(orderCost(sats, pf), 50) || fee == 0 {
			t.Fatalf("a fee of %d", fee)
		}
		a, b := e.agree(c[0]), e.agree(c[1])
		e.paid("swap "+c[0], brings-takes, fee, func() { e.ok(e.w.Swap(c[0], c[1], sats)) })
		if e.agree(c[0]) != a-sats || e.agree(c[1]) != b+gets {
			t.Fatalf("swap %s: %d and %d", c[0], e.agree(c[0])-a, e.agree(c[1])-b)
		}
		e.setCash(0) // the sale goes first, and pays for the rest
		e.paid("swap without cash "+c[0], brings-takes, fee, func() { e.ok(e.w.Swap(c[0], c[1], sats)) })
		e.setCash(5_000_000)
	}

	// What the exchanges are compared by has it in.
	for side, want := range map[string]int64{"buy": 1, "sell": -1} {
		cost := orderCost(sats, e.price("btc"))
		o := e.w.offer("btc", side, sats, "")
		if !o.Can || o.Rate != 50 || o.Charge != feeOf(cost, 50) || o.Total != cost+want*o.Charge {
			t.Fatalf("%s: %+v", side, o)
		}
	}
}

// TestFeeOrders: orders in the order book pay the lower rate, and keep the one
// they were placed with.
func TestFeeOrders(t *testing.T) {
	askAtOnce(t)
	e := newFinish(t)
	e.ready("btc", third)
	const sats = 9_000_000
	hold := func() int64 {
		var r CashResp
		e.ok(e.w.call("/v1/cashbalance", CashReq{e.w.Account}, &r))
		return r.Hold
	}
	for _, chain := range []string{"btc", third} {
		e.fees(50, 10)
		price := roundPrice(e.price(chain) * 9 / 10)
		cost := tradeCost(true, sats, price)
		fee := feeOf(cost, 10)

		// Set aside with its fee, and not placed without cash for that.
		e.setCash(cost + fee - 1)
		_, err := e.w.PlaceOrder(chain, "buy", price, sats)
		e.refused(err, "That order needs")
		e.setCash(cost + fee)
		id, err := e.w.PlaceOrder(chain, "buy", price, sats)
		e.ok(err)
		if h := hold(); h != cost+fee {
			t.Fatalf("%s: %d set aside, want %d", chain, h, cost+fee)
		}
		// The rates go up: this order keeps its own. It fills in three parts,
		// and the exchange starts again in between.
		e.fees(200, 200)
		left := int64(sats)
		for i, part := range []int64{1_234_567, 3_000_001, sats - 4_234_568} {
			var done int64 // what it came to before this part, and the fee: all parts together cost what one would
			if i > 0 {
				done = tradeCost(true, sats-left, price)
			}
			c := tradeCost(true, sats-left+part, price) - done
			f := feeOf(done+c, 10) - feeOf(done, 10)
			e.paid(chain+" part", -c-f, f, func() {
				e.house(chain, "sell", price, part)
				if i == 1 {
					e.x.mu.Lock()
					err := e.x.saveNow() // (house doesn't)
					e.x.mu.Unlock()
					e.ok(err)
					e.restart("both")
				}
				e.w.Tick()
				e.agree(chain)
			})
			left -= part
			if m := e.mine1(chain, id); m.Left != left {
				t.Fatalf("%s: %+v", chain, m)
			}
		}
		if cash := e.x.Cash(e.w.Account); cash != 0 || hold() != 0 {
			t.Fatalf("%s: %d cents left, %d set aside", chain, cash, hold())
		}
		// A sale, at the rate there is now.
		e.setCash(0)
		up := roundPrice(e.price(chain) * 11 / 10)
		c := orderCost(sats, up)
		_, err = e.w.PlaceOrder(chain, "sell", up, sats)
		e.ok(err)
		e.paid(chain+" sale", c-feeOf(c, 200), feeOf(c, 200), func() {
			e.house(chain, "buy", up, sats)
			e.w.Tick()
		})
		// An order from before there were fees has none.
		e.fees(0, 0)
		id, err = e.w.PlaceOrder(chain, "sell", up, sats)
		e.ok(err)
		e.fees(50, 10)
		e.paid(chain+" from before", c, 0, func() {
			e.house(chain, "buy", up, sats)
			e.w.Tick()
		})
		// Changing an order puts in a new one, at the rate now.
		e.fees(0, 0)
		id, err = e.w.PlaceOrder(chain, "sell", up, sats)
		e.ok(err)
		e.fees(50, 10)
		id, _, err = e.w.Replace(chain, id, up, sats, 0)
		e.ok(err)
		if e.w.orders[id].Fee != 10 {
			t.Fatalf("%s: %+v", chain, e.w.orders[id])
		}
		e.ok(e.w.CancelOrder(id))
	}

	// Two of a pair share what's set aside, fee and all.
	price := roundPrice(e.price("btc") * 9 / 10)
	cost := tradeCost(true, sats, price)
	e.setCash(cost + feeOf(cost, 10))
	first, err := e.w.PlaceOrder("btc", "buy", price, sats)
	e.ok(err)
	_, err = e.w.Place("btc", OrderSpec{Side: "buy", Price: price, Sats: sats, Link: first})
	e.ok(err)
	if h := hold(); h != cost+feeOf(cost, 10) {
		t.Fatalf("a pair sets %d aside", h)
	}
}

// TestFeeDollars: trades paid from the dollar vault, or whose money goes there.
func TestFeeDollars(t *testing.T) {
	askAtOnce(t)
	e := dollarEnv(t)
	e.ready("btc", third)
	e.fees(50, 10)
	// Moving dollars is free both ways.
	e.paid("moving in", -800_000, 0, func() { e.moveIn(8000 * unit) })
	e.paid("moving out", 1_000, 0, func() { e.ok(e.w.EthOrder(usdThird, "sell", 10*unit)) })
	e.setCash(0)
	const sats = 3_000_000
	for _, chain := range []string{"btc", third} {
		cost := orderCost(sats, e.price(chain))
		fee := feeOf(cost, 50)
		usd, share := e.agree(usdThird), e.agree(chain)
		e.paid(chain+" bought with dollars", 0, fee, func() {
			q, err := e.w.BuyQuote(BuyReq{Chain: chain, Sats: sats, With: usdThird})
			e.ok(err)
			if q.Cost != cost || q.TradeFee != fee || q.Rate != 50 {
				t.Fatalf("%s: %+v", chain, q)
			}
			_, err = e.w.BuyWith(BuyReq{Chain: chain, Sats: sats, With: usdThird})
			e.ok(err)
		})
		if got := usd - e.agree(usdThird); got != (cost+fee)*usdCent || e.agree(chain) != share+sats {
			t.Fatalf("%s: paid %s", chain, fmtCoin(got, "USD"))
		}
		usd = e.agree(usdThird)
		e.paid(chain+" sold for dollars", 0, fee, func() {
			_, err := e.w.SellToDollars(chain, usdThird, sats, 0)
			e.ok(err)
		})
		if got := e.agree(usdThird) - usd; got != (cost-fee)*usdCent {
			t.Fatalf("%s: got %s", chain, fmtCoin(got, "USD"))
		}

		// Orders: a buy the vault pays for, and a sale whose money goes in.
		price := roundPrice(e.price(chain) * 9 / 10)
		cost = orderCost(sats, price)
		fee = feeOf(cost, 10)
		usd = e.agree(usdThird)
		_, err := e.w.Place(chain, OrderSpec{Side: "buy", Price: price, Sats: sats, With: usdThird})
		e.ok(err)
		e.x.mu.Lock()
		held := e.x.dollarsHeld(payKey(usdThird, e.w.evm[usdThird].vault.key()))
		e.x.mu.Unlock()
		if held != cost+fee {
			t.Fatalf("%s: %d set aside in the vault, want %d", chain, held, cost+fee)
		}
		e.paid(chain+" order paid with dollars", 0, fee, func() {
			e.house(chain, "sell", price, sats)
			e.w.Tick()
		})
		if got := usd - e.agree(usdThird); got != (cost+fee)*usdCent {
			t.Fatalf("%s: the order took %s", chain, fmtCoin(got, "USD"))
		}
		usd = e.agree(usdThird)
		_, err = e.w.Place(chain, OrderSpec{Side: "sell", Price: price, Sats: sats, With: usdThird})
		e.ok(err)
		e.house(chain, "buy", price, sats)
		for i := 0; i < 8 && (len(e.w.intoVault) != 0 || e.agree(usdThird) == usd); i++ {
			e.w.intoNext = time.Time{}
			e.w.Tick()
		}
		if got := e.agree(usdThird) - usd; got != (cost-fee)*usdCent || e.x.Cash(e.w.Account) != 0 {
			t.Fatalf("%s: %s came in, %d cents stayed behind", chain, fmtCoin(got, "USD"), e.x.Cash(e.w.Account))
		}
	}
}

// TestFeeBuy: the one-step buy and swap say the fee first, and take just that.
func TestFeeBuy(t *testing.T) {
	buyAtOnce(t)
	e := newFinish(t)
	e.newcomer(6)
	e.fees(50, 10)
	const sats = 10_000_000
	q, err := e.w.BuyQuote(BuyReq{Chain: third, Sats: sats})
	e.ok(err)
	if q.Rate != 50 || q.TradeFee != feeOf(q.Cost, 50) || q.TradeFeeMost != feeOf(q.CostMost, 50) || q.First == 0 || q.TradeFee == 0 {
		t.Fatalf("%+v", q)
	}
	// Everything there is cash for: the fee and the first coins fit too.
	e.setCash(60_000)
	q, err = e.w.BuyQuote(BuyReq{Chain: third, Sats: 1000})
	e.ok(err)
	most := q.Can
	q, err = e.w.BuyQuote(BuyReq{Chain: third, Sats: most})
	e.ok(err)
	if left := 60_000 - q.CostMost - q.TradeFeeMost - q.FirstMost; left < 0 || left > 60 {
		t.Fatalf("Max leaves %d cents: %+v", left, q)
	}
	_, err = e.w.BuyQuote(BuyReq{Chain: third, Sats: most + most/100})
	e.refused(err, "That can cost up to")
	cash := e.x.Cash(e.w.Account)
	_, err = e.w.Buy(third, most, 0)
	e.ok(err)
	e.until(third, 5)
	b := e.buyNow(third)
	if got := cash - e.x.Cash(e.w.Account); got != q.Cost+q.TradeFee+b.FirstCents || e.feesTaken() != q.TradeFee {
		t.Fatalf("paid %d: %+v, first coins %d, %d of fees counted", got, q, b.FirstCents, e.feesTaken())
	}
	if !strings.Contains(b.End, "with the "+fmtCash(q.TradeFee)+" fee") || !strings.Contains(b.End, fmtCash(q.Cost+q.TradeFee)) {
		t.Fatalf("it says %q", b.End)
	}
	_, err = e.w.StopBuy(third)
	e.ok(err)

	// A swap in one step.
	e.setCash(1_000_000)
	give := most / 2
	q, err = e.w.BuyQuote(BuyReq{Chain: "btc", With: third, Give: give})
	e.ok(err)
	_, gets, _, fee := swapSums(third, give, 0, e.price(third), e.price("btc"), 50)
	if q.Sats != gets || q.TradeFee != fee || q.Rate != 50 || fee == 0 {
		t.Fatalf("the swap's quote: %+v, want %d and %d", q, gets, fee)
	}
	taken := e.feesTaken()
	_, err = e.w.BuyWith(BuyReq{Chain: "btc", With: third, Give: give})
	e.ok(err)
	e.until("btc", 6)
	if got := e.agree("btc"); got != q.Lock-q.Fee+gets || e.feesTaken()-taken != fee {
		t.Fatalf("the swap brought %d, want %d; fees %d", got, q.Lock-q.Fee+gets, e.feesTaken()-taken)
	}
	_, err = e.w.StopBuy("btc")
	e.ok(err)

	// The fee goes up while a buy waits for the exchange's coins: it stops, and
	// the money stays. When the fee goes down, the buy goes on and pays less.
	for _, now := range []int64{100, 20} {
		e.fees(50, 10)
		want := e.x.evm[third].vaults[e.w.evm[third].vault.key()].latest().ExchSats + sats
		_, err = e.w.Buy(third, want, 0)
		e.ok(err)
		cash, taken = e.x.Cash(e.w.Account), e.feesTaken()
		e.fees(now, 10)
		for i := 0; i < 5 && e.buyNow(third).End == ""; i++ {
			e.mineAll()
		}
		b, cost := e.buyNow(third), tradeCost(true, want, e.price(third))
		if now == 100 && (b.OK || !strings.Contains(b.End, "fee is 1% now, and it was 0.5%") || e.x.Cash(e.w.Account) != cash) {
			t.Fatalf("the fee went up: %+v, %d cents moved", b, cash-e.x.Cash(e.w.Account))
		}
		if now == 20 && (!b.OK || cash-e.x.Cash(e.w.Account) != cost+feeOf(cost, 20)) {
			t.Fatalf("the fee went down: %+v, %d cents moved", b, cash-e.x.Cash(e.w.Account))
		}
		_, err = e.w.StopBuy(third)
		e.ok(err)
	}
}

// TestFeeAgreed: nobody pays a fee they weren't shown.
func TestFeeAgreed(t *testing.T) {
	askAtOnce(t)
	e := newFinish(t)
	e.ready("btc", third)
	const sats = 1_000_000
	cash, a, b := e.x.Cash(e.w.Account), e.agree("btc"), e.agree(third)
	same := func(what string) {
		t.Helper()
		if e.x.Cash(e.w.Account) != cash || e.agree("btc") != a || e.agree(third) != b || e.feesTaken() != 0 || len(e.w.Orders()) != 0 {
			t.Fatalf("%s: something moved", what)
		}
	}
	// A wallet from before there were fees asks without one.
	e.fees(50, 10)
	uh := hash32([]byte("a secret"))
	var off StateOffer
	e.refused(e.w.call("/v1/order", OrderReq{VaultID: e.w.chains["btc"].vault.id, Side: "buy", Sats: sats, UHash: uh}, &off), "your wallet doesn't show it yet")
	var eo EthStateOffer
	e.refused(e.w.call("/v1/eth/order", EthOrderReq{VaultID: e.w.evm[third].vault.key(), Side: "sell", Sats: sats, Chain: third}, &eo), "takes a fee of 0.5%")
	e.refused(e.w.call("/v1/book/place", PlaceReq{Account: e.w.Account, Chain: third, VaultID: e.w.evm[third].vault.key(), Side: "sell", Price: e.price(third), Sats: sats, PriceUnit: perDollar, Proto: centProto}, &PlaceResp{}), "takes a fee of 0.1%")
	leg := func(c string) SwapLeg {
		if isEVM(c) {
			return SwapLeg{Chain: c, VaultID: e.w.evm[c].vault.key()}
		}
		return SwapLeg{Chain: c, VaultID: e.w.chains[c].vault.id, UHash: uh}
	}
	e.refused(e.w.call("/v1/swap", SwapReq{Account: e.w.Account, From: leg(third), To: leg("btc"), Sats: sats, Proto: centProto, PriceFrom: e.price(third), PriceTo: e.price("btc")}, &SwapResp{}), "takes a fee of 0.5%")
	same("an old wallet")

	// The fee changes just after the wallet looked.
	for _, r := range [][2]int64{{100, 30}, {20, 5}} {
		e.fees(50, 10)
		for _, c := range []string{"btc", third} {
			_, err := e.w.feeRate(c, false)
			e.ok(err)
		}
		e.x.setFees(FeesReq{r[0], r[1]})
		e.refused(e.trade("btc", "buy", sats), "fee is "+fmtRate(r[0])+" now, not 0.5%")
		for _, c := range []string{"btc", third} {
			e.fees(50, 10)
			_, err := e.w.feeRate(c, true)
			e.ok(err)
			e.x.setFees(FeesReq{r[0], r[1]})
			_, err = e.w.PlaceOrder(c, "sell", e.price(c), sats)
			e.refused(err, "fee is "+fmtRate(r[1])+" now, not 0.1%")
		}
		same("a changed fee")
	}

	// The page showed another one.
	e.fees(50, 10)
	page := &walletEngine{w: e.w, id: "btc", info: e.btc.cfg.Info}
	shown := func(f int64) *int64 { return &f }
	e.refused(page.Do(ActionReq{Action: "order", Side: "buy", Sats: sats, Fee: shown(10)}), "fee is 0.5% now, and it was 0.1% when you looked")
	e.refused(page.Do(ActionReq{Action: "buy", Sats: sats, Fee: shown(0)}), "it took none when you looked")
	e.refused(page.Do(ActionReq{Action: "place", Side: "sell", Price: e.price("btc"), Sats: sats, Fee: shown(9)}), "fee is 0.1% now")
	same("the page showed less")
	if s := page.Snapshot(); s.Fee != 50 || s.FeeBook != 10 {
		t.Fatalf("the page gets %d and %d", s.Fee, s.FeeBook)
	}

	// An exchange that wants more than a wallet ever pays, whatever it says.
	e.x.mu.Lock()
	e.x.fees = feeCfg{feeMost + 1, -1, true}
	e.x.mu.Unlock()
	e.w.reads.sent("")
	e.refused(e.trade(third, "sell", sats), "your wallet pays at most 2%")
	e.refused(e.w.Swap("btc", third, sats), "your wallet pays at most 2%")
	_, err := e.w.BuyQuote(BuyReq{Chain: third, Sats: sats})
	e.refused(err, "your wallet pays at most 2%")
	_, err = e.w.PlaceOrder(third, "sell", e.price(third), sats)
	e.refused(err, "Not trading")
	same("a fee over the limit")
	_, err = e.x.setFees(FeesReq{feeMost + 1, 0})
	e.refused(err, "between 0% and 2%")
	_, err = e.x.setFees(FeesReq{0, -1})
	e.refused(err, "between 0% and 2%")

	// An exchange that says 0.5% and keeps 1% of a swap: the split it offers
	// doesn't add up, so the wallet signs nothing.
	e.fees(100, 100)
	h := e.x.Handler()
	liar := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/info" {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			rw.Write([]byte(strings.ReplaceAll(rec.Body.String(), `"Fee":100`, `"Fee":50`)))
			return
		}
		if r.URL.Path == "/v1/swap" {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(strings.NewReader(strings.ReplaceAll(string(body), `"Fee":50`, `"Fee":100`)))
		}
		h.ServeHTTP(rw, r)
	}))
	defer liar.Close()
	base := e.w.base
	e.w.base = liar.URL
	e.w.reads.sent("")
	e.refused(e.w.Swap("btc", third, sats), "doesn't match its own prices")
	e.w.base = base
	e.w.Tick()
	e.fees(0, 0)
	e.ok(e.trade("btc", "sell", 1000)) // (whatever it left behind is dropped)
	e.ok(e.trade("btc", "buy", 1000))
	same("a swap with another fee")
}

// TestFeeSetting: on from the start in the real program, and kept.
func TestFeeSetting(t *testing.T) {
	e := newFinish(t)
	info := func() InfoResp {
		i, err := e.x.info(InfoReq{"btc"})
		e.ok(err)
		return i
	}
	if i := info(); i.Fee != 0 || i.FeeBook != 0 {
		t.Fatalf("%+v", i)
	}
	e.x.DefaultFees()
	if i := info(); i.Fee != 50 || i.FeeBook != 10 {
		t.Fatalf("%+v", i)
	}
	if i, err := e.x.info(InfoReq{usdThird}); err != nil || i.Fee != 0 || i.FeeBook != 0 {
		t.Fatalf("dollars: %+v, %v", i, err)
	}
	e.fees(0, 25)
	e.restartExchange()
	e.x.DefaultFees() // doesn't replace what was chosen
	if i := info(); i.Fee != 0 || i.FeeBook != 25 {
		t.Fatalf("after a restart: %+v", i)
	}
	st, err := e.x.state(empty{})
	e.ok(err)
	if f := st.Fees; f == nil || f.Now != 0 || f.Book != 25 || f.Most != feeMost {
		t.Fatalf("the admin page gets %+v", st.Fees)
	}
	// Only the operator can change it.
	e.x.shared = true
	r := httptest.NewRequest("POST", "/v1/admin/fees", strings.NewReader(`{"Now":200,"Book":200}`))
	rec := httptest.NewRecorder()
	e.x.Handler().ServeHTTP(rec, r)
	if rec.Code == 200 || info().FeeBook != 25 {
		t.Fatalf("a stranger changed the fee: %d %s", rec.Code, rec.Body)
	}
}
