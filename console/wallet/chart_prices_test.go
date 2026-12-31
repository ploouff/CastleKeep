//go:build !js

package wallet

import (
	"sync"
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/talk"
)

// TestHistoryResult: the trading result per coin, old trades kept as totals,
// and the value chart thinned.
func TestHistoryResult(t *testing.T) {
	k := basics.Dollars(1000)
	buy := func(sats, price int64) HEntry {
		return HEntry{Kind: "buy", Chain: "btc", Sats: sats, Price: price, Cents: basics.OrderCost(sats, price)}
	}
	sell := func(sats, price int64) HEntry {
		return HEntry{Kind: "sell", Chain: "btc", Sats: sats, Price: price, Cents: basics.OrderCost(sats, price)}
	}
	// Bought 1 at $40,000, sold half at $50,000, now $45,000: +$5,000 on the
	// half sold and +$2,500 on the half kept.
	es := []HEntry{buy(basics.Unit, 40*k), {Kind: "cash", Cents: 1_000_000}, sell(basics.Unit/2, 50*k)}
	cs, sum, _ := historyCoins(es, nil, map[string]int64{"btc": 45 * k})
	if len(cs) != 1 || cs[0].Result != 750_000 || sum != 750_000 || cs[0].AvgBuy != 40*k || cs[0].AvgSell != 50*k || cs[0].Trades != 2 {
		t.Fatalf("%+v %d", cs, sum)
	}
	// Selling coins that weren't bought here: compared with keeping them.
	cs, sum, _ = historyCoins([]HEntry{sell(basics.Unit, 50*k)}, nil, map[string]int64{"btc": 45 * k})
	if sum != 500_000 || cs[0].AvgBuy != 0 {
		t.Fatalf("%+v %d", cs, sum)
	}
	// No price now: no result for that coin.
	if cs, sum, _ = historyCoins(es, nil, map[string]int64{}); !cs[0].NoPrice || sum != 0 {
		t.Fatalf("%+v %d", cs, sum)
	}
	// Past HistKeep the oldest entries go, and their trades stay in the result.
	w := &Wallet{Mu: &sync.Mutex{}}
	w.addHist(buy(basics.Unit, 40*k))
	for i := 0; i < HistKeep; i++ {
		w.addHist(HEntry{Kind: "cash", Cents: 1})
	}
	w.addHist(sell(basics.Unit/2, 50*k))
	h := w.History(talk.AccountView{Holdings: []talk.Holding{{Chain: "btc", Price: 45 * k}}})
	if len(h.Entries) != HistKeep || h.Older != 1 || h.Result != 750_000 {
		t.Fatalf("%d entries, %d older, result %d", len(h.Entries), h.Older, h.Result)
	}
	// The value chart: every point of two days, then hours, then days.
	now := int64(100 * 86400)
	var vs []hValue
	for s := now - 90*86400; s <= now; s += 600 {
		vs = append(vs, hValue{s, s})
	}
	th := thinValues(vs, now)
	recent, hours := 0, map[int64]bool{}
	for i, v := range th {
		if i > 0 && v.T <= th[i-1].T {
			t.Fatal("out of order")
		}
		switch age := now - v.T; {
		case age <= 2*86400:
			recent++
		case age <= 60*86400:
			if hours[v.T/3600] {
				t.Fatal("two points in one hour")
			}
			hours[v.T/3600] = true
		}
	}
	if recent != 2*144+1 || len(hours) < 58*24-1 || len(th) > 2*144+1+58*24+31+2 || th[len(th)-1].T != now {
		t.Fatalf("%d points: %d recent, %d hours", len(th), recent, len(hours))
	}
}
