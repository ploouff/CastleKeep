package exchange

import (
	"sort"
	"time"

	"castlekeep-console/nodes"
	"castlekeep-console/talk"
)

func (x *Exchange) markets(talk.Empty) (talk.MarketsResp, error) { return x.marketsAt(time.Now()), nil }

func (x *Exchange) marketsAt(now time.Time) talk.MarketsResp {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	ids := x.MakerChains()
	nodes.SortChains(ids)
	out := talk.MarketsResp{Coins: []talk.MarketCoin{}}
	for _, id := range ids {
		price, _, err := x.PriceOf(id)
		if err != nil {
			continue
		}
		m := talk.MarketCoin{Chain: id, Price: price, Live: x.FeedLive(id)}
		m.Open24, m.High24, m.Low24, m.Vol24, m.Spark = dayOf(x.Candles[id], price, now)
		out.Coins = append(out.Coins, m)
	}
	return out
}

// dayOf reads a coin's last 24 hours from its candles.
func dayOf(s CandleSet, price int64, now time.Time) (open, high, low, vol int64, spark []int64) {
	from := now.Unix() - 86400
	q := s["15m"]
	// The price then: from the candle that was going on then, or, if
	// there's none (the exchange wasn't running), the last one before.
	if i := sort.Search(len(q), func(i int) bool { return q[i].T > from }) - 1; i >= 0 {
		if c := q[i]; c.T+900 > from {
			open = c.O
		} else {
			open = c.C
		}
	}
	high, low = price, price
	for _, c := range q {
		if c.T+900 <= from {
			continue
		}
		if c.T >= from {
			vol += c.V // the candle going on 24 hours ago is mostly older
		}
		high, low = max(high, c.H), min(low, c.L)
	}
	if open > 0 { // the price at the start counts too (a close before a gap isn't in the loop)
		high, low = max(high, open), min(low, open)
	}
	if price <= 0 {
		high, low = 0, 0
	}
	for _, c := range s["1h"] {
		if c.T+3600 > from && c.T+3600 <= now.Unix() {
			spark = append(spark, c.C)
		}
	}
	if price > 0 {
		spark = append(spark, price)
	}
	if len(spark) < 2 {
		spark = nil
	}
	return
}
