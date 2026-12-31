//go:build !js

package rules

import (
	"math/big"
	"math/rand"
	"testing"

	"castlekeep-console/basics"
)

// TestFeeMaths: the sums both sides work out must never ask for more than
// there is, and never leave the exchange with less than the exact sum.
func TestFeeMaths(t *testing.T) {
	for _, c := range []struct{ cost, rate, fee int64 }{
		{10_000, 50, 50}, {10_000, 10, 10}, {1, 50, 1}, {199, 50, 1}, {200, 50, 1}, {201, 50, 2}, {999, 10, 1}, {1000, 10, 1}, {1001, 10, 2},
		{10_000, 0, 0}, {0, 50, 0}, {-500, 50, 0}, {1_000_000_000_000_000, 200, 20_000_000_000_000},
	} {
		if got := FeeOf(c.cost, c.rate); got != c.fee {
			t.Fatalf("the fee on %d at %d is %d, want %d", c.cost, c.rate, got, c.fee)
		}
	}
	if WithFee(true, 10_000, 50) != 10_050 || WithFee(false, 10_000, 50) != 9_950 {
		t.Fatal("withFee")
	}
	for r, want := range map[int64]string{50: "0.5%", 10: "0.1%", 0: "0%", 125: "1.25%", 200: "2%"} {
		if basics.FmtRate(r) != want {
			t.Fatalf("%d is %q", r, basics.FmtRate(r))
		}
	}
	rnd := rand.New(rand.NewSource(1))
	for i := 0; i < 200_000; i++ {
		rate, cents := rnd.Int63n(FeeMost+1), rnd.Int63n(1<<uint(rnd.Intn(40)))
		c := BeforeFee(cents, rate)
		if WithFee(true, c, rate) > cents || WithFee(true, c+1, rate) <= cents {
			t.Fatalf("%d cents at %d: %d isn't the most", cents, rate, c)
		}
		// A buyer pays at least the exact sum, a seller gets at most that.
		price, sats := 1+rnd.Int63n(100_000*basics.PerDollar), 1+rnd.Int63n(1000*basics.Unit)
		exact := new(big.Int).Mul(big.NewInt(sats), big.NewInt(price))
		whole := func(n int64) *big.Int { return new(big.Int).Mul(big.NewInt(n), big.NewInt(basics.CentParts)) }
		if b := basics.TradeCost(true, sats, price); whole(b).Cmp(exact) < 0 || whole(b-1).Cmp(exact) >= 0 {
			t.Fatalf("buying %d at %d costs %d", sats, price, b)
		}
		if s := basics.TradeCost(false, sats, price); whole(s).Cmp(exact) > 0 || whole(s+1).Cmp(exact) <= 0 {
			t.Fatalf("selling %d at %d brings %d", sats, price, s)
		}
		// A swap never needs more cash than it brings.
		p2 := 1 + rnd.Int63n(100_000*basics.PerDollar)
		brings, gets, takes, fee := SwapSums("btc", sats, 0, price, p2, rate)
		if takes > brings || brings+fee != basics.OrderCost(sats, price) || basics.TradeCost(true, gets, p2) != takes {
			t.Fatalf("swap %d at %d for %d (fee %d): %d %d %d %d", sats, price, p2, rate, brings, gets, takes, fee)
		}
		brings, gets, takes, fee = SwapSums(basics.USDID, cents*basics.USDCent, 0, basics.PerDollar, p2, rate)
		if brings != cents || takes > brings || basics.TradeCost(true, gets, p2)+fee != takes {
			t.Fatalf("%d cents for coins at %d (fee %d): %d %d %d %d", cents, p2, rate, brings, gets, takes, fee)
		}
		// Exactly that many coins, paid with dollars: the sale is what it takes.
		need := WithFee(true, basics.TradeCost(true, sats, price), rate)
		if brings, gets, takes, _ = SwapSums(basics.USDID, need*basics.USDCent, sats, basics.PerDollar, price, rate); brings != takes || gets != sats {
			t.Fatalf("%d for %d: %d %d %d", sats, need, brings, gets, takes)
		}
	}
}
