package main

// Markets: every coin's last 24 hours at once, for the page's markets list
// and the 24-hour change in its account bar (separate programs and the
// browser wallet). Made from the price candles (chart_prices.go).

import (
	http "castlekeep-console/nethttp"
	"encoding/json"
	"slices"
	"sort"
	"time"
)

// marketsPath is public and unsigned, like the candles: it's the same for everyone.
const marketsPath = "/v1/markets"

// MarketCoin is one coin's last day.
type MarketCoin struct {
	Chain         string
	Price         int64 // now (millionths of a dollar)
	Open24        int64 `json:",omitempty"` // the price 24 hours ago; 0 = it had no price then
	High24, Low24 int64 `json:",omitempty"`
	Vol24         int64 // traded on this exchange in the last 24 hours, in 1e-8 coins
	// Spark: the price at the end of each hour of the last day, oldest first,
	// ending with Price (empty with fewer than two).
	Spark []int64 `json:",omitempty"`
	Live  bool    `json:",omitempty"` // the price follows the real market
}

type MarketsResp struct {
	Coins []MarketCoin
}

func (x *Exchange) markets(empty) (MarketsResp, error) { return x.marketsAt(time.Now()), nil }

func (x *Exchange) marketsAt(now time.Time) MarketsResp {
	x.mu.Lock()
	defer x.mu.Unlock()
	ids := x.makerChains()
	sort.Slice(ids, func(i, j int) bool { return chainOrder(ids[i]) < chainOrder(ids[j]) })
	out := MarketsResp{Coins: []MarketCoin{}}
	for _, id := range ids {
		price, _, err := x.priceOf(id)
		if err != nil {
			continue
		}
		m := MarketCoin{Chain: id, Price: price, Live: x.feedLive(id)}
		m.Open24, m.High24, m.Low24, m.Vol24, m.Spark = dayOf(x.candles[id], price, now)
		out.Coins = append(out.Coins, m)
	}
	return out
}

// dayOf reads a coin's last 24 hours from its candles.
func dayOf(s candleSet, price int64, now time.Time) (open, high, low, vol int64, spark []int64) {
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

// Markets asks the exchange for every coin's last day (a page read, app_limits.go).
func (w *Wallet) Markets() (MarketsResp, error) {
	var r MarketsResp
	err := w.look(marketsPath, empty{}, &r)
	return r, err
}

// marketsAPI is the page's /api/markets.
func marketsAPI(w *Wallet) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		m, err := w.Markets()
		if err != nil {
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(http.StatusBadGateway)
			json.NewEncoder(rw).Encode(map[string]string{"error": err.Error()})
			return
		}
		writeJSON(rw, m)
	}
}

// Favourite coins: kept in the wallet's file, so they come with an account to
// another device, and listed first in the markets list. /api/favourites: GET
// lists them, POST {Chain, On} adds or removes one.
type favouritesReq struct {
	Chain string
	On    bool
}

type FavouritesView struct {
	Favourites []string
	Error      string `json:",omitempty"`
}

func favouritesAPI(w *Wallet) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		defer w.mu.Unlock()
		var v FavouritesView
		if r.Method == http.MethodPost {
			var req favouritesReq
			if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 4<<10)).Decode(&req); err != nil {
				v.Error = "Bad request."
			} else if err := w.setFavourite(req.Chain, req.On); err != nil {
				v.Error = err.Error()
			}
		}
		v.Favourites = append([]string{}, w.favs...)
		writeJSON(rw, v)
	}
}

// setFavourite adds or removes a favourite coin (w.mu held).
func (w *Wallet) setFavourite(chain string, on bool) error {
	if chainOrder(chain) == 100 {
		return userErr("Unknown coin.")
	}
	i := slices.Index(w.favs, chain)
	switch {
	case on && i < 0:
		w.favs = append(w.favs, chain)
	case !on && i >= 0:
		w.favs = slices.Delete(w.favs, i, i+1)
	default:
		return nil
	}
	w.save()
	return nil
}
