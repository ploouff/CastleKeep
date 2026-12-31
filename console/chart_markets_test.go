//go:build !js

package main

import (
	"testing"
	"time"
)

// TestMarkets checks the last day read from the candles: the price 24 hours
// ago, high, low, volume and the hourly line.
func TestMarkets(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 7, 0, 0, time.UTC)
	from := now.Unix() - 86400
	s := candleSet{}
	// 15-minute candles for the last 30 hours: price 1000 + i, volume 1 each.
	start := (now.Unix() - 30*3600) / 900 * 900
	for i, ts := int64(0), start; ts <= now.Unix(); i, ts = i+1, ts+900 {
		s["15m"] = append(s["15m"], candle{ts, 1000 + i, 1000 + i + 5, 1000 + i - 5, 1000 + i, 1})
	}
	for ts := (now.Unix() - 30*3600) / 3600 * 3600; ts <= now.Unix(); ts += 3600 {
		s["1h"] = append(s["1h"], candle{ts, 1, 1, 1, ts, 0})
	}
	open, high, low, vol, spark := dayOf(s, 2000, now)
	// The candle going on 24 hours ago started at from/900*900.
	at := (from/900*900 - start) / 900
	if open != 1000+at {
		t.Fatalf("open %d, want %d", open, 1000+at)
	}
	if high != 2000 || low != 1000+at-5 {
		t.Fatalf("high %d low %d", high, low)
	}
	newer := int64(0)
	for _, c := range s["15m"] {
		if c.T >= from {
			newer++
		}
	}
	if vol != newer {
		t.Fatalf("volume %d, want %d", vol, newer)
	}
	// One point per hour that ended in the last day, then the price now.
	if len(spark) != 25 || spark[len(spark)-1] != 2000 || spark[0] != (from/3600+1)*3600-3600 {
		t.Fatalf("spark %d points: first %d, last %d", len(spark), spark[0], spark[len(spark)-1])
	}

	// Nothing from a day ago: no change shown. A gap (the exchange wasn't
	// running): the last price before it, which counts for the high and low too.
	if open, _, _, _, _ := dayOf(candleSet{"15m": {{now.Unix() - 3600, 5, 5, 5, 5, 0}}}, 7, now); open != 0 {
		t.Fatalf("no history, yet open %d", open)
	}
	if open, high, low, _, spark := dayOf(candleSet{"15m": {{from - 7200, 4, 9, 3, 6, 0}}}, 7, now); open != 6 || high != 7 || low != 6 || spark != nil {
		t.Fatalf("after a gap: open %d high %d low %d spark %v", open, high, low, spark)
	}

	// Through the exchange: every coin it trades, in the page's order.
	x, err := NewExchange(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	x.chains["btc"] = &xChain{purse: &purse{id: "btc"}, xCoin: xCoin{price: dollars(65000), mode: "honest"}}
	x.candlesFor("btc")["15m"] = []candle{{from - 100, dollars(60000), dollars(60000), dollars(60000), dollars(60000), 0}}
	m := x.marketsAt(now)
	if len(m.Coins) != 1 || m.Coins[0].Chain != "btc" || m.Coins[0].Open24 != dollars(60000) || m.Coins[0].Price != dollars(65000) {
		t.Fatalf("markets: %+v", m)
	}
}
