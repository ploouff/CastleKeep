package main

// Real-world prices and price history (separate programs).
//
// With real-world prices on (what the exchange program starts with unless
// the operator chose otherwise; NewExchange alone, as in the tests, leaves
// them off), the exchange asks a public price source for each coin's price in
// US dollars every feedEvery: Coinbase, or Kraken when Coinbase doesn't
// answer. Only the exchange asks; wallets never talk to the source. A coin's
// price is then the source's (rounded to its tick), the market maker's quotes
// follow it, the maker's random step is off for that coin, and a trade
// between two friends no longer sets it. The coins and cash stay test-only
// and worth nothing: the price is a reference, and nothing is traded at the
// source.
//
// The first real price is a jump from the test price, so friends' open orders
// more than feedCancel from it are cancelled (each with a note its wallet
// shows), and the coin's history is replaced with the source's. If the source
// can't be reached the price stays where it was; after feedStale the exchange
// stops quoting that coin until prices come back, and refuses nothing else.
//
// History: candles (open, high, low, close, and how much was traded on this
// exchange) per coin at 1 minute, 15 minutes, 1 hour and 1 day, from every
// price change and from Tick, kept for each interval's Keep. With real-world
// prices on, missing candles (from before the switch, or while the exchange
// was stopped) are filled in from the source. They're saved in candles.json
// beside the exchange's file every candleSaveEvery, and /v1/candles hands
// them out (public, like a price).
//
// Test networks only. Not audited.

import (
	"bytes"
	http "castlekeep-console/nethttp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	feedEvery       = 10 * time.Second // how often the exchange asks the source
	feedStale       = 5 * time.Minute  // no answer for this long: no quotes on that coin
	feedPause       = 250 * time.Millisecond
	candleSaveEvery = 5 * time.Minute
)

const (
	feedCancel = 500 // 5%: friends' orders further than this from the first real price are cancelled

	candlesFile = "candles.json"
	candleMax   = 1500 // most candles in one answer

	feedSourceUA = "castlekeep-exchange (test networks only)"
)

const wTradesKeep = 200 // a wallet keeps its last trades for the chart

const candlesPath = "/v1/candles"

// marketSymbol is each chain's coin at a price source. Base's coin is ETH.
var marketSymbol = map[string]string{"btc": "BTC", "ltc": "LTC", "eth": "ETH", "base": "ETH", "pol": "POL", "bnb": "BNB", "avax": "AVAX", "sol": "SOL"}

// ------------------------------------------------------------------ candles

type candleIv struct {
	Name string
	Secs int64
	Keep int
}

// candleIvs are the intervals kept. Days go back as far as the source has
// them (Coinbase's bitcoin from 2015), for the week, month and "all" views.
var candleIvs = []candleIv{{"1m", 60, 1440}, {"15m", 900, 1344}, {"1h", 3600, 1440}, {"1d", 86400, 5500}}

// allMost is the most candles the "all" view shows: days, else weeks, else
// months, whichever is finest with no more than this many.
const allMost = 200

// periodStart is when the UTC week (from Monday) or month that t is in starts.
func periodStart(name string, t int64) int64 {
	switch name {
	case "1w":
		day := t / 86400
		return (day - (day+3)%7) * 86400 // 1 January 1970 was a Thursday
	case "1mo":
		d := time.Unix(t, 0).UTC()
		return time.Date(d.Year(), d.Month(), 1, 0, 0, 0, 0, time.UTC).Unix()
	}
	return t
}

// aggregate joins days (oldest first) into weeks ("1w") or months ("1mo").
func aggregate(days []candle, name string) []candle {
	var out []candle
	for _, c := range days {
		t := periodStart(name, c.T)
		if n := len(out); n > 0 && out[n-1].T == t {
			o := &out[n-1]
			o.H, o.L, o.C, o.V = max(o.H, c.H), min(o.L, c.L), c.C, o.V+c.V
			continue
		}
		out = append(out, candle{t, c.O, c.H, c.L, c.C, c.V})
	}
	return out
}

func ivByName(name string) (candleIv, bool) {
	for _, iv := range candleIvs {
		if iv.Name == name {
			return iv, true
		}
	}
	return candleIv{}, false
}

// candle is one period of a coin's price: when it starts (Unix seconds), its
// open, high, low and close (prices), and V, how much of the coin was traded
// on this exchange in it. In JSON: [T,O,H,L,C,V].
type candle struct{ T, O, H, L, C, V int64 }

func (c candle) MarshalJSON() ([]byte, error) {
	return json.Marshal([6]int64{c.T, c.O, c.H, c.L, c.C, c.V})
}

func (c *candle) UnmarshalJSON(b []byte) error {
	var a [6]int64
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	*c = candle{a[0], a[1], a[2], a[3], a[4], a[5]}
	return nil
}

// candleSet is one coin's candles, by interval name, oldest first.
type candleSet map[string][]candle

// sample puts price into the candles that cover now.
func (s candleSet) sample(price int64, now time.Time) {
	if price <= 0 {
		return
	}
	for _, iv := range candleIvs {
		t := now.Unix() / iv.Secs * iv.Secs
		cs := s[iv.Name]
		n := len(cs)
		switch {
		case n > 0 && cs[n-1].T == t:
			c := &cs[n-1]
			c.H, c.L, c.C = max(c.H, price), min(c.L, price), price
		case n == 0 || cs[n-1].T < t:
			s[iv.Name] = keepLast(append(cs, candle{t, price, price, price, price, 0}), iv.Keep)
		}
	}
}

// traded adds sats to the volume of the candles that cover now.
func (s candleSet) traded(price, sats int64, now time.Time) {
	s.sample(price, now)
	for _, iv := range candleIvs {
		if cs := s[iv.Name]; len(cs) > 0 && cs[len(cs)-1].T == now.Unix()/iv.Secs*iv.Secs {
			cs[len(cs)-1].V += sats
		}
	}
}

// fill adds a price source's candles (any order) to iv's: where there's none
// at that time it's added; where there's one (made from this exchange's own
// samples, which may have started part way through) the two are combined.
// The volume stays this exchange's. It returns how many were added.
func (s candleSet) fill(iv candleIv, src []candle) (added int) {
	at := map[int64]int{}
	cs := s[iv.Name]
	for i, c := range cs {
		at[c.T] = i
	}
	for _, c := range src {
		if c.T%iv.Secs != 0 || c.O <= 0 || c.H <= 0 || c.L <= 0 || c.C <= 0 {
			continue
		}
		if i, ok := at[c.T]; ok {
			o := &cs[i]
			o.O, o.H, o.L = c.O, max(o.H, c.H), min(o.L, c.L)
			continue
		}
		c.V = 0
		at[c.T] = len(cs)
		cs = append(cs, c)
		added++
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].T < cs[j].T })
	s[iv.Name] = keepLast(cs, iv.Keep)
	return
}

// keepLast keeps the newest n candles (copied when it drops many, so the old
// ones can go).
func keepLast(cs []candle, n int) []candle {
	if len(cs) <= n {
		return cs
	}
	if cap(cs) > 2*n {
		return append([]candle(nil), cs[len(cs)-n:]...)
	}
	return cs[len(cs)-n:]
}

// missing is where iv's candles of the last Keep periods, and none before
// from (Unix seconds), are missing, as [from, to) ranges of Unix seconds at
// most most periods long, newest first.
func (s candleSet) missing(iv candleIv, now time.Time, most int, from int64) [][2]int64 {
	have := map[int64]bool{}
	for _, c := range s[iv.Name] {
		have[c.T] = true
	}
	end := now.Unix()/iv.Secs*iv.Secs + iv.Secs // after the current period
	start := max(end-int64(iv.Keep)*iv.Secs, (from+iv.Secs-1)/iv.Secs*iv.Secs)
	var out [][2]int64
	for to := end; to > start; to -= int64(most) * iv.Secs {
		from := max(start, to-int64(most)*iv.Secs)
		for t := from; t < to; t += iv.Secs {
			if !have[t] {
				out = append(out, [2]int64{from, to})
				break
			}
		}
	}
	return out
}

func (x *Exchange) candlesFor(chain string) candleSet {
	if x.candles == nil {
		x.candles = map[string]candleSet{}
	}
	s := x.candles[chain]
	if s == nil {
		s = candleSet{}
		x.candles[chain] = s
	}
	return s
}

// candleTrade counts a trade of sats on chain in its candles (x.mu held).
//
// It only counts: whatever goes wrong here must not stop the trade it's for.
func (x *Exchange) candleTrade(chain string, sats int64) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Printf("Couldn't count a trade on %s for the chart and the admin page: %v\n", chain, r)
		}
	}()
	if x.countHook != nil {
		x.countHook()
	}
	if isUSD(chain) {
		return // moving money isn't trading
	}
	if sats < 0 {
		sats = -sats
	}
	if price, _, err := x.priceOf(chain); err == nil && sats > 0 {
		x.candlesFor(chain).traded(price, sats, time.Now())
		x.statTrade(chain, sats, price) // the admin page's stats (exchange_health.go)
	}
}

type candlesSave struct {
	Version   int
	PriceUnit int64
	Coins     map[string]candleSet
	From      map[string]int64 `json:",omitempty"` // per coin: the source has no history before this
	Live      []string         `json:",omitempty"` // version 2: the coins whose prices followed the real market then
}

// saveCandles writes candles.json beside the exchange's file, at most every
// candleSaveEvery unless now (x.mu held).
func (x *Exchange) saveCandles(at time.Time, now bool) {
	if x.file == "" || len(x.candles) == 0 || (!now && at.Sub(x.feed.saved) < candleSaveEvery) {
		return
	}
	x.feed.saved = at
	var live []string
	for c, on := range x.feed.live {
		if on {
			live = append(live, c)
		}
	}
	sort.Strings(live)
	data, err := json.Marshal(candlesSave{2, perDollar, x.candles, x.histFrom, live})
	if err == nil {
		err = writeFile(candlesFor(x.file), data)
	}
	if err != nil {
		fmt.Println("Couldn't save the price history:", err)
	}
}

// loadCandles reads candles.json beside path, if there is one (x.mu held).
func (x *Exchange) loadCandles(path string) {
	data, err := readStored(candlesFor(path))
	if err != nil {
		return
	}
	var s candlesSave
	if json.Unmarshal(data, &s) != nil || s.PriceUnit != perDollar {
		fmt.Println("The price history in", filepath.Base(candlesFor(path)), "couldn't be read; it starts again.")
		return
	}
	x.candles, x.histFrom = s.Coins, s.From
	// A coin that follows the real market now but didn't when this was saved
	// (the program stopped after switching, before the next save): its
	// candles are test prices, which the switch drops (feedSwitched).
	if s.Version >= 2 {
		was := map[string]bool{}
		for _, c := range s.Live {
			was[c] = true
		}
		for c := range x.feed.live {
			if x.feed.live[c] && !was[c] {
				delete(x.candles, c)
			}
		}
	}
}

// CandlesReq asks for a coin's candles at one interval, from Since (Unix
// seconds; 0 = the newest candleMax). The last one may still be changing, so
// a page asks again from the start of its newest candle. Besides the kept
// intervals there are "1w" and "1mo" (UTC weeks from Monday and months, made
// from the days) and "all": every day there is, as days, weeks or months,
// whichever is finest with at most allMost candles.
type CandlesReq struct {
	Chain, Interval string
	Since           int64
}
type CandlesResp struct {
	Chain    string
	Interval string // for "all": which one it is
	Candles  []candle
	Price    int64    // the coin's price now
	Live     bool     `json:",omitempty"` // the price follows the real market
	Source   string   `json:",omitempty"` // where the last real price came from
	Note     string   // what the price is, for the page
	Mine     []wTrade `json:",omitempty"` // the asking wallet's own trades on this coin (added by the wallet)
}

func (x *Exchange) candlesView(r CandlesReq) (CandlesResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if !x.knownChain(r.Chain) {
		return CandlesResp{}, userErr("Unknown chain.")
	}
	name, days := r.Interval, x.candles[r.Chain]["1d"]
	var cs []candle
	switch name {
	case "1w", "1mo":
		cs = aggregate(days, name)
	case "all":
		name, cs = "1d", days
		for _, n := range []string{"1w", "1mo"} {
			if len(cs) <= allMost {
				break
			}
			name, cs = n, aggregate(days, n)
		}
	default:
		iv, ok := ivByName(name)
		if !ok {
			return CandlesResp{}, userErr("Unknown interval.")
		}
		cs = x.candles[r.Chain][iv.Name]
	}
	price, _, _ := x.priceOf(r.Chain)
	i := sort.Search(len(cs), func(i int) bool { return cs[i].T >= r.Since })
	cs = cs[i:]
	if len(cs) > candleMax {
		cs = cs[len(cs)-candleMax:]
	}
	out := CandlesResp{Chain: r.Chain, Interval: name, Candles: append([]candle{}, cs...), Price: price, Note: x.priceNote(r.Chain, time.Now())}
	if x.feed.live[r.Chain] {
		out.Live = true
		if c := x.feed.coins[r.Chain]; c != nil {
			out.Source = c.source
		}
	}
	return out, nil
}

// ------------------------------------------------------------------ price sources

// priceSource is somewhere public to ask a coin's price in US dollars.
type priceSource interface {
	name() string
	price(sym string) (int64, error)
	// candles of iv starting in [from, to) (Unix seconds), any order; may
	// give fewer, and at most most() at a time.
	candles(sym string, iv candleIv, from, to int64) ([]candle, error)
	most() int
	// depth is how many periods back the source keeps (0 = all of them).
	depth() int
}

var feedHTTP = &http.Client{Timeout: 8 * time.Second}

// getJSON reads a source's JSON answer, numbers kept as written.
func getJSON(url string, out any) error {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", feedSourceUA)
	req.Header.Set("Accept", "application/json")
	resp, err := feedHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("answered %s", resp.Status)
	}
	dec := json.NewDecoder(io.LimitReader(resp.Body, 4<<20))
	dec.UseNumber()
	return dec.Decode(out)
}

// numPrice reads a price a source wrote ("47589.02", 0.06091 or 6.091e-2),
// rounded to its tick.
func numPrice(v any) (int64, error) {
	s := strings.TrimSpace(fmt.Sprint(v))
	if strings.ContainsAny(s, "eE") {
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0, err
		}
		s = strconv.FormatFloat(f, 'f', 6, 64)
	}
	p := parsePrice(s)
	if p <= 0 {
		return 0, fmt.Errorf("a price of %q", s)
	}
	return roundPrice(p), nil
}

func numInt(v any) (int64, error) {
	return strconv.ParseInt(strings.TrimSpace(fmt.Sprint(v)), 10, 64)
}

// coinbase is Coinbase's public market data (no account or key).
type coinbase struct{ base string }

func (coinbase) name() string { return "Coinbase" }
func (coinbase) most() int    { return 300 }
func (coinbase) depth() int   { return 0 }

func (s coinbase) price(sym string) (int64, error) {
	var r struct {
		Price json.Number `json:"price"`
	}
	if err := getJSON(s.base+"/products/"+sym+"-USD/ticker", &r); err != nil {
		return 0, err
	}
	return numPrice(r.Price)
}

func (s coinbase) candles(sym string, iv candleIv, from, to int64) ([]candle, error) {
	var rows [][]any // [time, low, high, open, close, volume]
	url := fmt.Sprintf("%s/products/%s-USD/candles?granularity=%d&start=%s&end=%s", s.base, sym, iv.Secs,
		time.Unix(from, 0).UTC().Format(time.RFC3339), time.Unix(to-1, 0).UTC().Format(time.RFC3339))
	if err := getJSON(url, &rows); err != nil {
		return nil, err
	}
	var out []candle
	for _, r := range rows {
		if len(r) < 5 {
			continue
		}
		t, err := numInt(r[0])
		if err != nil {
			continue
		}
		var p [4]int64
		ok := true
		for i := range p {
			if p[i], err = numPrice(r[i+1]); err != nil {
				ok = false
			}
		}
		if ok {
			out = append(out, candle{T: t, O: p[2], H: p[1], L: p[0], C: p[3]})
		}
	}
	return out, nil
}

// kraken is Kraken's public market data (no account or key).
type kraken struct{ base string }

func (kraken) name() string { return "Kraken" }
func (kraken) most() int    { return 720 }
func (kraken) depth() int   { return 720 } // its OHLC answers only the newest 720

func krakenPair(sym string) string {
	if sym == "BTC" {
		return "XBTUSD"
	}
	return sym + "USD"
}

// result is the one pair's entry of a Kraken answer.
func (s kraken) result(url string) (json.RawMessage, error) {
	var r struct {
		Error  []string
		Result map[string]json.RawMessage
	}
	if err := getJSON(url, &r); err != nil {
		return nil, err
	}
	if len(r.Error) > 0 {
		return nil, errors.New(strings.Join(r.Error, "; "))
	}
	for k, v := range r.Result {
		if k != "last" {
			return v, nil
		}
	}
	return nil, errors.New("no such pair")
}

func (s kraken) price(sym string) (int64, error) {
	raw, err := s.result(s.base + "/0/public/Ticker?pair=" + krakenPair(sym))
	if err != nil {
		return 0, err
	}
	var t struct {
		C []string `json:"c"` // last trade: price, volume
	}
	if err := json.Unmarshal(raw, &t); err != nil || len(t.C) == 0 {
		return 0, errors.New("no last price")
	}
	return numPrice(t.C[0])
}

func (s kraken) candles(sym string, iv candleIv, from, to int64) ([]candle, error) {
	raw, err := s.result(fmt.Sprintf("%s/0/public/OHLC?pair=%s&interval=%d&since=%d", s.base, krakenPair(sym), iv.Secs/60, from-iv.Secs))
	if err != nil {
		return nil, err
	}
	var rows [][]any // [time, open, high, low, close, vwap, volume, count]
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // the time as written: as a float it would read 1.798e+09
	if err := dec.Decode(&rows); err != nil {
		return nil, err
	}
	var out []candle
	for _, r := range rows {
		if len(r) < 5 {
			continue
		}
		t, err := numInt(r[0])
		if err != nil || t < from || t >= to {
			continue
		}
		var p [4]int64
		ok := true
		for i := range p {
			if p[i], err = numPrice(r[i+1]); err != nil {
				ok = false
			}
		}
		if ok {
			out = append(out, candle{T: t, O: p[0], H: p[1], L: p[2], C: p[3]})
		}
	}
	return out, nil
}

// realSources is where the exchange program gets real-world prices: the first
// one, or the other if it doesn't answer. With kraken set that one comes first,
// so a second exchange's prices aren't the same.
func realSources(krakenFirst bool) []priceSource {
	c, k := coinbase{"https://api.exchange.coinbase.com"}, kraken{"https://api.kraken.com"}
	if krakenFirst {
		return []priceSource{k, c}
	}
	return []priceSource{c, k}
}

// ------------------------------------------------------------------ the feed

type feedCfg struct {
	On     bool
	set    bool                 // chosen by the operator or loaded (else the exchange program turns it on)
	live   map[string]bool      // coins whose price follows the source now (saved)
	coins  map[string]*feedCoin // what the source last said, per coin
	filled map[string]bool      // coins whose history was filled in since the exchange started
	srcs   []priceSource
	kick   chan struct{} // wakes the feed loop after a switch
	saved  time.Time     // candles.json written
}

type feedCoin struct {
	price  int64
	at     time.Time // the source's last answer
	source string
	err    string // the last failure, until an answer
}

type feedRec struct {
	On   bool
	Live []string `json:",omitempty"`
}

// PricesSetReq is the admin page's switch.
type PricesSetReq struct{ On bool }

// XPricesView is the feed for the admin page.
type XPricesView struct {
	On      bool
	Sources string
	Coins   []XPriceCoin
}
type XPriceCoin struct {
	Chain, Ticker string
	Price         int64
	Live          bool
	Source, Age   string `json:",omitempty"`
	Err           string `json:",omitempty"`
	Note          string
}

// feedLive says whether chain's price follows the source now (x.mu held).
func (x *Exchange) feedLive(chain string) bool { return x.feed.On && x.feed.live[chain] }

// feedStale: the price follows the source, which hasn't answered for
// feedStale (or not yet since the exchange started). The exchange has no quotes
// then and trades nothing itself (priceFresh) (x.mu held).
func (x *Exchange) feedStale(chain string, now time.Time) bool {
	if !x.feedLive(chain) {
		return false
	}
	c := x.feed.coins[chain]
	return c == nil || now.Sub(c.at) > feedStale
}

// priceFresh refuses a trade with the exchange itself while its price is an old
// one: whoever knows the real one could pick the better of the two. (Friends'
// limit orders go on, at their own prices.) (x.mu held.)
func (x *Exchange) priceFresh(chain, ticker string) error {
	if !x.feedStale(chain, time.Now()) {
		return nil
	}
	return userErr("The real-world price of %s hasn't come in for a while, so the exchange isn't trading it. That starts again by itself once the price is back.", ticker)
}

// DefaultPrices turns real-world prices on unless the operator chose before.
func (x *Exchange) DefaultPrices() {
	x.mu.Lock()
	defer x.mu.Unlock()
	if !x.feed.set {
		x.setFeed(true)
	}
}

// StartPrices runs the feed: the exchange program passes realSources().
// History is filled in by a second goroutine (one at a time), so prices keep
// coming every feedEvery while it downloads. (Tests call feedOnce themselves.)
func (x *Exchange) StartPrices(srcs ...priceSource) {
	x.mu.Lock()
	x.feed.srcs = srcs
	x.feed.kick = make(chan struct{}, 1)
	kick := x.feed.kick
	x.mu.Unlock()
	var filling atomic.Bool
	go func() {
		for {
			now := time.Now()
			if fill := x.feedPrices(now); len(fill) > 0 && filling.CompareAndSwap(false, true) {
				go func() {
					defer filling.Store(false)
					x.fillHistory(fill, now)
				}()
			}
			select {
			case <-kick:
			case <-time.After(feedEvery):
			}
		}
	}()
}

// UsePriceSources sets where prices come from without starting the loop (tests).
func (x *Exchange) UsePriceSources(srcs ...priceSource) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.feed.srcs = srcs
}

// SetPrices switches between real-world prices (on) and test prices.
func (x *Exchange) SetPrices(on bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.setFeed(on)
}

func (x *Exchange) pricesSet(r PricesSetReq) (empty, error) {
	x.SetPrices(r.On)
	return empty{}, nil
}

func (x *Exchange) setFeed(on bool) {
	f := &x.feed
	f.set = true
	if on == f.On {
		return
	}
	f.On, f.live, f.coins, f.filled = on, map[string]bool{}, map[string]*feedCoin{}, map[string]bool{}
	if !on {
		x.requoteAll() // quotes stay around each coin's last price, which now moves by test steps
	}
	select {
	case f.kick <- struct{}{}:
	default:
	}
}

func (x *Exchange) feedRecord() *feedRec {
	f := x.feed
	if !f.set {
		return nil
	}
	r := &feedRec{On: f.On}
	for id, l := range f.live {
		if l {
			r.Live = append(r.Live, id)
		}
	}
	sort.Strings(r.Live)
	return r
}

func (x *Exchange) feedLoad(r *feedRec) {
	if r == nil {
		return
	}
	x.feed.set, x.feed.On = true, r.On
	x.feed.live, x.feed.coins, x.feed.filled = map[string]bool{}, map[string]*feedCoin{}, map[string]bool{}
	if r.On {
		for _, id := range r.Live {
			x.feed.live[id] = true
		}
	}
}

// feedSkip remembers sources that just failed, so the next one is asked
// first for a while (only the feed loop uses it).
var feedSkip = struct {
	sync.Mutex
	until map[string]time.Time
}{until: map[string]time.Time{}}

// askPrice asks each source in turn for sym's price.
func askPrice(srcs []priceSource, sym string, now time.Time) (int64, string, error) {
	order := append([]priceSource(nil), srcs...)
	feedSkip.Lock()
	skipped := func(s priceSource) bool { return now.Before(feedSkip.until[s.name()]) }
	sort.SliceStable(order, func(i, j int) bool { return !skipped(order[i]) && skipped(order[j]) })
	feedSkip.Unlock()
	var errs []string
	for _, s := range order {
		p, err := s.price(sym)
		if err == nil {
			return p, s.name(), nil
		}
		errs = append(errs, s.name()+": "+err.Error())
		feedSkip.Lock()
		feedSkip.until[s.name()] = now.Add(2 * time.Minute)
		feedSkip.Unlock()
	}
	return 0, "", errors.New(strings.Join(errs, "; "))
}

// feedOnce asks the source for every coin's price and applies the answers,
// then fills in history the coins that follow it don't have yet (tests; the
// feed loop does the second part in the background).
func (x *Exchange) feedOnce(now time.Time) { x.fillHistory(x.feedPrices(now), now) }

// feedPrices asks the source for every coin's price and applies the answers.
// It returns the coins that follow the source but whose history isn't filled
// in yet. It never holds x.mu while asking.
func (x *Exchange) feedPrices(now time.Time) []string {
	x.mu.Lock()
	if !x.feed.On || len(x.feed.srcs) == 0 {
		x.mu.Unlock()
		return nil
	}
	srcs := x.feed.srcs
	bySym := map[string][]string{}
	for _, id := range x.makerChains() {
		if sym := marketSymbol[id]; sym != "" {
			bySym[sym] = append(bySym[sym], id)
		}
	}
	x.mu.Unlock()
	syms := make([]string, 0, len(bySym))
	for s := range bySym {
		syms = append(syms, s)
	}
	sort.Strings(syms)
	type answer struct {
		price  int64
		source string
		err    error
	}
	got := map[string]answer{}
	for _, sym := range syms {
		p, src, err := askPrice(srcs, sym, now)
		got[sym] = answer{p, src, err}
	}
	x.mu.Lock()
	if !x.feed.On {
		x.mu.Unlock()
		return nil
	}
	var fill []string
	for _, sym := range syms {
		a := got[sym]
		for _, id := range bySym[sym] {
			x.feedSet(id, a.price, a.source, a.err, now)
			if x.feedLive(id) && !x.feed.filled[id] {
				fill = append(fill, id)
			}
		}
	}
	x.mu.Unlock()
	return fill
}

// fillHistory fills in the history of chains (see backfill).
func (x *Exchange) fillHistory(chains []string, now time.Time) {
	x.mu.Lock()
	srcs := x.feed.srcs
	x.mu.Unlock()
	for _, id := range chains {
		x.backfill(srcs, id, now)
	}
}

// feedSet applies one coin's answer (x.mu held).
func (x *Exchange) feedSet(chain string, price int64, source string, err error, now time.Time) {
	c := x.feed.coins[chain]
	if c == nil {
		c = &feedCoin{}
		x.feed.coins[chain] = c
	}
	wasStale := x.feedStale(chain, now)
	if err != nil {
		c.err = err.Error()
		if x.feedStale(chain, now) {
			x.requote(chain) // drops the exchange's quotes
		}
		return
	}
	c.price, c.at, c.source, c.err = price, now, source, ""
	if !x.feed.live[chain] {
		x.feed.live[chain] = true
		x.feedSwitched(chain, price, now)
		return
	}
	if old, _, _ := x.priceOf(chain); old != price || wasStale {
		x.setPrice(chain, price)
		x.requote(chain)
	}
}

// feedSwitched: chain's first real price after test prices (x.mu held). The
// test-price history goes (the source's fills it in), and friends' orders far
// from the new price are cancelled.
func (x *Exchange) feedSwitched(chain string, price int64, now time.Time) {
	if x.candles != nil {
		delete(x.candles, chain)
	}
	x.feed.filled[chain] = false
	x.setPrice(chain, price)
	for _, o := range x.bookFor(chain).orders {
		if !o.house && o.status == "waiting" && o.reached(price) {
			// It would start at once, because of the jump from test prices.
			o.status = "cancelled"
			o.note = fmt.Sprintf("Cancelled when the exchange switched to real-world prices: the new price of %s had already passed its trigger of %s.",
				fmtPrice(price), fmtPrice(o.trigger))
			continue
		}
		if o.house || o.status != "open" || abs64(o.price-price)*10000 <= feedCancel*price {
			continue
		}
		o.status = "cancelled"
		o.note = fmt.Sprintf("Cancelled when the exchange switched to real-world prices: %s was more than %s from the new price of %s.",
			fmtPrice(o.price), fmtPercent(feedCancel), fmtPrice(price))
	}
	x.requote(chain)
}

// backfill fills in chain's missing candles from the sources (never with
// x.mu held while asking).
func (x *Exchange) backfill(srcs []priceSource, chain string, now time.Time) {
	sym := marketSymbol[chain]
	ok := true
	for _, iv := range candleIvs {
		for _, s := range srcs {
			x.mu.Lock()
			if !x.feedLive(chain) {
				x.mu.Unlock()
				return
			}
			from := x.histFrom[chain]
			if d := s.depth(); d > 0 {
				from = max(from, now.Unix()-int64(d)*iv.Secs)
			}
			gaps := x.candlesFor(chain).missing(iv, now, s.most(), from)
			x.mu.Unlock()
			failed := false
			for _, g := range gaps {
				cs, err := s.candles(sym, iv, g[0], g[1])
				if err != nil {
					failed = true
					break
				}
				x.mu.Lock()
				start := false
				if x.feedLive(chain) {
					set := x.candlesFor(chain)
					set.fill(iv, cs)
					// Nothing at all in a range older than every day we have:
					// the coin's history at this source starts there.
					if days := set["1d"]; iv.Name == "1d" && len(cs) == 0 && s.depth() == 0 && len(days) > 0 && g[1] <= days[0].T {
						if x.histFrom == nil {
							x.histFrom = map[string]int64{}
						}
						x.histFrom[chain] = days[0].T
						start = true
					}
				}
				x.mu.Unlock()
				if start {
					break
				}
				time.Sleep(feedPause)
			}
			if !failed {
				break
			}
			if s == srcs[len(srcs)-1] {
				ok = false
			}
		}
	}
	x.mu.Lock()
	if ok && x.feedLive(chain) {
		x.feed.filled[chain] = true
	}
	x.mu.Unlock()
}

// pricesTick (from Tick, x.mu held): a sample of every price so each period
// has a candle, quotes dropped on coins whose source went quiet, and the
// history saved now and then.
func (x *Exchange) pricesTick(now time.Time) {
	for _, id := range x.makerChains() {
		if p, _, err := x.priceOf(id); err == nil {
			x.candlesFor(id).sample(p, now)
		}
		if x.feedStale(id, now) && x.hasHouseQuotes(id) {
			x.requote(id)
		}
	}
	x.saveCandles(now, false)
}

func (x *Exchange) hasHouseQuotes(chain string) bool {
	for _, o := range x.bookFor(chain).orders {
		if o.house {
			return true
		}
	}
	return false
}

// priceNote says what a coin's price is, for the pages (x.mu held).
func (x *Exchange) priceNote(chain string, now time.Time) string {
	if isUSD(chain) {
		return "" // always a dollar
	}
	if !x.feed.On {
		if x.maker.Step > 0 && !x.maker.Off[chain] {
			return "Test prices: made up, and moving a little at random every minute. The coins and cash here are test-only and worth nothing."
		}
		return "Test prices, set by the exchange. The coins and cash here are test-only and worth nothing."
	}
	c := x.feed.coins[chain]
	if !x.feed.live[chain] {
		if c != nil && c.err != "" {
			return "Switching to real-world prices, but the price sources haven't answered yet. Until then this is the test price."
		}
		return "Switching to real-world prices: this is still the test price."
	}
	if c == nil || c.at.IsZero() {
		return "Real-world price as the exchange last saw it; it's asking the price source again before it trades."
	}
	if x.feedStale(chain, now) {
		return fmt.Sprintf("Real-world price from %s %s ago: the price sources haven't answered since, so the exchange isn't trading this coin until they do. The coins and cash here are test-only and worth nothing.", c.source, ago(now.Sub(c.at)))
	}
	return fmt.Sprintf("Real-world price from %s, as a reference. The coins and cash here are test-only and worth nothing.", c.source)
}

// ago writes a short duration ("8 seconds", "6 minutes").
func ago(d time.Duration) string {
	switch {
	case d < 2*time.Second:
		return "a second"
	case d < 2*time.Minute:
		return fmt.Sprintf("%d seconds", int(d.Seconds()))
	case d < 2*time.Hour:
		return fmt.Sprintf("%d minutes", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d hours", int(d.Hours()))
	default:
		return fmt.Sprintf("%d days", int(d.Hours()/24))
	}
}

// pricesView is the feed for the admin page (x.mu held).
func (x *Exchange) pricesView(now time.Time) *XPricesView {
	v := &XPricesView{On: x.feed.On}
	var names []string
	for _, s := range x.feed.srcs {
		names = append(names, s.name())
	}
	v.Sources = strings.Join(names, ", then ")
	for _, id := range x.makerChains() {
		price, ticker, _ := x.priceOf(id)
		pc := XPriceCoin{Chain: id, Ticker: ticker, Price: price, Live: x.feedLive(id), Note: x.priceNote(id, now)}
		if c := x.feed.coins[id]; c != nil {
			pc.Source, pc.Err = c.source, c.err
			if !c.at.IsZero() {
				pc.Age = ago(now.Sub(c.at)) + " ago"
			}
		}
		v.Coins = append(v.Coins, pc)
	}
	sort.SliceStable(v.Coins, func(i, j int) bool { return chainOrder(v.Coins[i].Chain) < chainOrder(v.Coins[j].Chain) })
	return v
}

// priceSettable says whether the operator may set chain's price to price by
// hand (x.mu held).
func (x *Exchange) priceSettable(chain string, price int64) error {
	if !x.knownChain(chain) {
		return userErr("Unknown chain.")
	}
	if isUSD(chain) {
		return userErr("A dollar is always worth a dollar.")
	}
	if x.feedLive(chain) {
		return userErr("This coin's price follows the real market. To set prices by hand, switch the exchange to test prices on its admin page.")
	}
	return priceOK(price)
}

// ------------------------------------------------------------------ wallet side

// wTrade is one of the wallet's own trades, for its chart (saved).
type wTrade struct {
	Chain       string
	T           int64 // Unix seconds
	Side        string
	Price, Sats int64
}

// Candles asks the exchange for a coin's candles and adds this wallet's own
// trades on that coin.
func (w *Wallet) Candles(chain, interval string, since int64) (CandlesResp, error) {
	var r CandlesResp
	if err := w.look(candlesPath, CandlesReq{chain, interval, since}, &r); err != nil {
		return r, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	r.Mine = w.myTrades(chain) // wallet_history.go
	return r, nil
}

// candlesAPI is the page's /api/candles?chain=&interval=&since=.
func candlesAPI(w *Wallet) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		since, _ := strconv.ParseInt(q.Get("since"), 10, 64)
		c, err := w.Candles(q.Get("chain"), q.Get("interval"), since)
		if err != nil {
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(http.StatusBadGateway)
			json.NewEncoder(rw).Encode(map[string]string{"error": err.Error()})
			return
		}
		writeJSON(rw, c)
	}
}
