//go:build !js

package exchange

import (
	"testing"

	"castlekeep-console/basics"
)

func TestMakerPrices(t *testing.T) {
	for _, c := range []struct {
		price, level int64
		side         string
		want         int64
	}{
		{basics.Dollars(65000), 50, "sell", basics.Dollars(65325)}, {basics.Dollars(65000), 50, "buy", basics.Dollars(64675)},
		{basics.Dollars(65000), 200, "sell", basics.Dollars(66300)}, {basics.Dollars(65000), 200, "buy", basics.Dollars(63700)},
		{basics.Dollars(100), 50, "sell", 100_500_000}, {basics.Dollars(100), 50, "buy", 99_500_000},
		{60_910, 50, "sell", 61_215}, {60_910, 50, "buy", 60_605}, // $0.06091: rounded away from the price
		{65_000_005_000, 50, "sell", 65_325_010_000}, {65_000_005_000, 50, "buy", 64_675_000_000}, // to the cent
		{100, 50, "sell", 101}, {100, 50, "buy", 99}, // $0.0001: at least one tick away
		{30, 50, "sell", 31}, {30, 50, "buy", 29}, // 3.3%: within the level + 5%
		{1, 50, "sell", 0}, {1, 50, "buy", 0}, // two millionths or none is too far from one
	} {
		if got := QuotePrice(c.price, c.level, c.side); got != c.want {
			t.Errorf("quotePrice(%d, %d, %s) = %d, want %d", c.price, c.level, c.side, got, c.want)
		}
	}
	for _, c := range []struct {
		price, step int64
		u           float64
		want        int64
	}{
		{basics.Dollars(65000), 20, 0.5, basics.Dollars(65130)}, {basics.Dollars(65000), -20, 0.5, basics.Dollars(64870)}, {basics.Dollars(65000), 0, 0.5, basics.Dollars(65000)},
		{60_910, 20, 0.5, 61_032}, {60_910, 20, 0.9, 61_031}, // 61,031.82: up one tick four times in five
		{100, 20, 0.1, 101}, {100, 20, 0.5, 100}, // 100.2: up a tick one time in five
		{1, 20, 0, 1}, {1, -20, 0.99, 1}, // a coin at one millionth doesn't move: a tick is 100%
	} {
		if got := walkPrice(c.price, c.step, c.u); got != c.want {
			t.Errorf("walkPrice(%d, %d, %v) = %d, want %d", c.price, c.step, c.u, got, c.want)
		}
	}
	if basics.FmtPercent(50) != "0.5%" || basics.FmtPercent(200) != "2%" || basics.FmtPercent(125) != "1.25%" {
		t.Errorf("fmtPercent: %s %s %s", basics.FmtPercent(50), basics.FmtPercent(200), basics.FmtPercent(125))
	}
	x := &Exchange{Chains: map[string]*XChain{}, EVM: map[string]*XEth{}}
	for _, r := range []MakerSetReq{
		{On: true, USD: 1000},
		{On: true, Levels: []int64{0}, USD: 1000},
		{On: true, Levels: []int64{50, 100, 200, 300, 400, 500}, USD: 1000},
		{On: true, Levels: []int64{50}, USD: 0},
		{On: true, Levels: []int64{50}, USD: 1000, Step: 501},
	} {
		if x.SetMaker(r) == nil {
			t.Errorf("SetMaker(%+v) wasn't refused", r)
		}
	}
}
