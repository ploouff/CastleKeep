//go:build !js

package basics

import (
	"testing"
)

func TestPriceUnits(t *testing.T) {
	for p, want := range map[int64]string{
		Dollars(65000): "$65,000.00", 47_589_020_000: "$47,589.02", 60_910: "$0.06091", 35_109_000: "$35.109",
		1: "$0.000001", 0: "$0.00", Dollars(1_234_567): "$1,234,567.00", -1_500_000: "-$1.50",
	} {
		if got := FmtPrice(p); got != want {
			t.Errorf("fmtPrice(%d) = %s, want %s", p, got, want)
		}
	}
	for s, want := range map[string]int64{
		"47589.02": 47_589_020_000, "0.06091": 60_910, ".5": 500_000, "1.23456789": 1_234_567, "65000": Dollars(65000),
		"abc": 0, "-3": 0, "1e5": 0, "": 0,
	} {
		if got := ParsePrice(s); got != want {
			t.Errorf("parsePrice(%q) = %d, want %d", s, got, want)
		}
	}
	for p, want := range map[int64]int64{
		47_589_024_999: 47_589_020_000, 47_589_025_000: 47_589_030_000, // to the cent
		35_109_499: 35_109_000, 5_589_049: 5_589_000, 60_910: 60_910, 1: 1, // about five digits
	} {
		if got := RoundPrice(p); got != want {
			t.Errorf("roundPrice(%d) = %d, want %d", p, got, want)
		}
	}
	if c := OrderCost(Unit, Dollars(65000)); c != 6_500_000 {
		t.Errorf("a coin at $65,000 costs %d cents", c)
	}
	if c := OrderCost(10_000*Unit, Dollars(10_000_000)); c != 10_000*10_000_000*100 {
		t.Errorf("10,000 coins at $10,000,000 cost %d cents (overflow?)", c)
	}
	if c := OrderCost(-Unit, Dollars(2)); c != -200 {
		t.Errorf("minus a coin at $2 is %d cents", c)
	}
	if s := CoinsFor(6_500_000, Dollars(65000)); s != Unit {
		t.Errorf("$65,000 buys %d at $65,000", s)
	}
	for _, p := range []int64{60_910, 35_109_000, Dollars(65000), 3} {
		for _, cents := range []int64{1, 99, 100_000, 123_456_789} {
			if s := CoinsFor(cents, p); OrderCost(s, p) > cents {
				t.Errorf("coinsFor(%d, %d) = %d, which costs %d", cents, p, s, OrderCost(s, p))
			}
		}
	}
	if PriceOK(0) == nil || PriceOK(Dollars(10_000_000)+1) == nil || PriceOK(1) != nil || PriceOK(Dollars(10_000_000)) != nil {
		t.Error("priceOK's limits")
	}
}
