//go:build !js

package wallet

import (
	"math/big"
	"math/rand"
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/exchange"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
)

// TestFeeParts: an order that fills in parts, some of which don't happen, costs
// what it does in one go: never more than was set aside, never less than the
// exact sum. The wallet agrees with each part, in whatever order it signs them,
// and not with one that takes a cent too many.
func TestFeeParts(t *testing.T) {
	rnd := rand.New(rand.NewSource(2))
	for i := 0; i < 20_000; i++ {
		limit, sats := 1+rnd.Int63n(1<<uint(1+rnd.Intn(36))), 1000+rnd.Int63n(1<<uint(1+rnd.Intn(36)))
		side := []string{"buy", "sell"}[rnd.Intn(2)]
		o := &exchange.BookOrder{Side: side, Price: limit, Left: sats, Fee: rnd.Int63n(rules.FeeMost + 1)}
		w := &wOrder{Side: side, Fee: o.Fee}
		var legs []*exchange.FillLeg
		var paid int64 // what the buyer paid, or the seller got, with every fill so far
		aside, exact := o.Needs(), new(big.Int)
		add := func(l *exchange.FillLeg, n int64) {
			paid += n * l.Cash()
			e := new(big.Int).Mul(big.NewInt(l.Sats), big.NewInt(l.Price))
			exact.Add(exact, e.Mul(e, big.NewInt(n)))
		}
		drops := 0
		for o.Left > 0 && len(legs) < 40 {
			n, price := 1+rnd.Int63n(o.Left), limit
			if side == "buy" {
				price -= rnd.Int63n(limit/50 + 1)
			} else {
				price += rnd.Int63n(limit/50 + 1)
			}
			o.Left -= n
			l := &exchange.FillLeg{Order: o, Side: side, Sats: n, Price: price, Priced: true}
			l.Costs, l.Fees = o.Take(n, price)
			if rnd.Intn(8) == 0 {
				o.Undo(l)
				drops++
				continue
			}
			add(l, 1)
			legs = append(legs, l)
			if side == "buy" && paid+o.Needs() > aside+2*int64(min(drops, 1)) { // (a fill that didn't happen can cost a part of a cent)
				t.Fatalf("a buy at %d (fee %d): %d paid and %d to go, set aside %d", limit, o.Fee, paid, o.Needs(), aside)
			}
		}
		// Against the exact sum of the coins, before the fee.
		var costs, fees int64
		for _, l := range legs {
			costs, fees = costs+l.Costs, fees+l.Fees
		}
		q, r := new(big.Int).QuoRem(exact, big.NewInt(basics.CentParts), new(big.Int))
		want := q.Int64()
		if side == "buy" && r.Sign() > 0 {
			want++
		}
		if off := costs - want; off < -int64(drops) || off > int64(drops) {
			t.Fatalf("a %s at %d in %d parts (%d dropped) came to %d, want %d", side, limit, len(legs), drops, costs, want)
		}
		if off := fees - rules.FeeOf(costs, o.Fee); off < -int64(drops) || off > int64(drops) {
			t.Fatalf("a %s at %d in %d parts (%d dropped): a fee of %d, want %d", side, limit, len(legs), drops, fees, rules.FeeOf(costs, o.Fee))
		}
		rnd.Shuffle(len(legs)/2, func(a, b int) { legs[2*a], legs[2*a+1] = legs[2*a+1], legs[2*a] })
		for _, l := range legs {
			c, f, over, ok := w.terms().Agrees(talk.FillOffer{Sats: l.Sats, Price: l.Price, Priced: true, Cost: l.Costs, Fee: l.Fees})
			if !ok || c != l.Costs || f != l.Fees {
				t.Fatalf("the wallet doesn't agree with %+v (%d over)", l, over)
			}
			w.Over = over
		}
	}

	// An exchange that takes a cent more each time doesn't get far.
	w, took := &wOrder{Side: "buy", Fee: 10}, 0
	for ; took < 100; took++ {
		cost, _ := basics.DivRest(100_001, 65_000*basics.PerDollar, basics.CentParts)
		_, _, over, ok := w.terms().Agrees(talk.FillOffer{Sats: 100_001, Price: 65_000 * basics.PerDollar, Priced: true, Cost: cost + 1, Fee: rules.FeeOf(cost+1, 10)})
		if !ok {
			break
		}
		w.Over = over
	}
	if took < 3 || took > 15 {
		t.Fatalf("the wallet let the exchange skim %d fills", took)
	}
	for _, f := range []talk.FillOffer{{Cost: 6502, Fee: 7}, {Cost: 6499, Fee: 7}, {Cost: 6500, Fee: 8}, {Cost: 6500, Fee: 5}} {
		if f.Sats, f.Price, f.Priced = 100_000, 65_000*basics.PerDollar, true; true {
			if _, _, _, ok := (rules.OrderTerms{Side: "buy", Fee: 10}).Agrees(f); ok {
				t.Fatalf("the wallet agrees with %+v", f)
			}
		}
	}
}
