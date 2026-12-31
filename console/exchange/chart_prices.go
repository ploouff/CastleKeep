package exchange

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
// can't be reached the price stays where it was; after FeedStale the exchange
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

	"castlekeep-console/basics"
	http "castlekeep-console/nethttp"
	"castlekeep-console/nodes"
	"castlekeep-console/store"
	"castlekeep-console/talk"
)

var (
	feedEvery       = 10 * time.Second // how often the exchange asks the source
	FeedStale       = 5 * time.Minute  // no answer for this long: no quotes on that coin
	FeedPause       = 250 * time.Millisecond
	candleSaveEvery = 5 * time.Minute
)

const (
	feedCancel = 500 // 5%: friends' orders further than this from the first real price are cancelled

	candlesFile = "candles.json"
	candleMax   = 1500 // most candles in one answer

	feedSourceUA = "castlekeep-exchange (test networks only)"
)

// MarketSymbol is each chain's coin at a price source. Base's coin is ETH.
var MarketSymbol = map[string]string{"btc": "BTC", "ltc": "LTC", "eth": "ETH", "base": "ETH", "pol": "POL", "bnb": "BNB", "avax": "AVAX", "sol": "SOL"}

// ------------------------------------------------------------------ candles

type CandleIv struct {
	Name string
	Secs int64
	Keep int
}

// CandleIvs are the intervals kept. Days go back as far as the source has
// them (Coinbase's bitcoin from 2015), for the week, month and "all" views.
var CandleIvs = []CandleIv{{"1m", 60, 1440}, {"15m", 900, 1344}, {"1h", 3600, 1440}, {"1d", 86400, 5500}}

// AllMost is the most candles the "all" view shows: days, else weeks, else
// months, whichever is finest with no more than this many.
const AllMost = 200

// PeriodStart is when the UTC week (from Monday) or month that t is in starts.
func PeriodStart(name string, t int64) int64 {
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

// Aggregate joins days (oldest first) into weeks ("1w") or months ("1mo").
func Aggregate(days []talk.Candle, name string) []talk.Candle {
	var out []talk.Candle
	for _, c := range days {
		t := PeriodStart(name, c.T)
		if n := len(out); n > 0 && out[n-1].T == t {
			o := &out[n-1]
			o.H, o.L, o.C, o.V = max(o.H, c.H), min(o.L, c.L), c.C, o.V+c.V
			continue
		}
		out = append(out, talk.Candle{T: t, O: c.O, H: c.H, L: c.L, C: c.C, V: c.V})
	}
	return out
}

func ivByName(name string) (CandleIv, bool) {
	for _, iv := range CandleIvs {
		if iv.Name == name {
			return iv, true
		}
	}
	return CandleIv{}, false
}

// CandleSet is one coin's candles, by interval name, oldest first.
type CandleSet map[string][]talk.Candle

// sample puts price into the candles that cover now.
func (s CandleSet) sample(price int64, now time.Time) {
	if price <= 0 {
		return
	}
	for _, iv := range CandleIvs {
		t := now.Unix() / iv.Secs * iv.Secs
		cs := s[iv.Name]
		n := len(cs)
		switch {
		case n > 0 && cs[n-1].T == t:
			c := &cs[n-1]
			c.H, c.L, c.C = max(c.H, price), min(c.L, price), price
		case n == 0 || cs[n-1].T < t:
			s[iv.Name] = keepLast(append(cs, talk.Candle{T: t, O: price, H: price, L: price, C: price, V: 0}), iv.Keep)
		}
	}
}

// traded adds sats to the volume of the candles that cover now.
func (s CandleSet) traded(price, sats int64, now time.Time) {
	s.sample(price, now)
	for _, iv := range CandleIvs {
		if cs := s[iv.Name]; len(cs) > 0 && cs[len(cs)-1].T == now.Unix()/iv.Secs*iv.Secs {
			cs[len(cs)-1].V += sats
		}
	}
}

// fill adds a price source's candles (any order) to iv's: where there's none
// at that time it's added; where there's one (made from this exchange's own
// samples, which may have started part way through) the two are combined.
// The volume stays this exchange's. It returns how many were added.
func (s CandleSet) fill(iv CandleIv, src []talk.Candle) (added int) {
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
func keepLast(cs []talk.Candle, n int) []talk.Candle {
	if len(cs) <= n {
		return cs
	}
	if cap(cs) > 2*n {
		return append([]talk.Candle(nil), cs[len(cs)-n:]...)
	}
	return cs[len(cs)-n:]
}

// missing is where iv's candles of the last Keep periods, and none before
// from (Unix seconds), are missing, as [from, to) ranges of Unix seconds at
// most most periods long, newest first.
func (s CandleSet) missing(iv CandleIv, now time.Time, most int, from int64) [][2]int64 {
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

func (x *Exchange) candlesFor(chain string) CandleSet {
	if x.Candles == nil {
		x.Candles = map[string]CandleSet{}
	}
	s := x.Candles[chain]
	if s == nil {
		s = CandleSet{}
		x.Candles[chain] = s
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
	if x.CountHook != nil {
		x.CountHook()
	}
	if basics.IsUSD(chain) {
		return // moving money isn't trading
	}
	if sats < 0 {
		sats = -sats
	}
	if price, _, err := x.PriceOf(chain); err == nil && sats > 0 {
		x.candlesFor(chain).traded(price, sats, time.Now())
		x.statTrade(chain, sats, price) // the admin page's stats (exchange/health.go)
	}
}

type candlesSave struct {
	Version   int
	PriceUnit int64
	Coins     map[string]CandleSet
	From      map[string]int64 `json:",omitempty"` // per coin: the source has no history before this
	Live      []string         `json:",omitempty"` // version 2: the coins whose prices followed the real market then
}

// SaveCandles writes candles.json beside the exchange's file, at most every
// candleSaveEvery unless now (x.mu held).
func (x *Exchange) SaveCandles(at time.Time, now bool) {
	if x.File == "" || len(x.Candles) == 0 || (!now && at.Sub(x.Feed.saved) < candleSaveEvery) {
		return
	}
	x.Feed.saved = at
	var live []string
	for c, on := range x.Feed.Live {
		if on {
			live = append(live, c)
		}
	}
	sort.Strings(live)
	data, err := json.Marshal(candlesSave{2, basics.PerDollar, x.Candles, x.HistFrom, live})
	if err == nil {
		err = store.WriteFile(candlesFor(x.File), data)
	}
	if err != nil {
		fmt.Println("Couldn't save the price history:", err)
	}
}

// LoadCandles reads candles.json beside path, if there is one (x.mu held).
func (x *Exchange) LoadCandles(path string) {
	data, err := store.ReadStored(candlesFor(path))
	if err != nil {
		return
	}
	var s candlesSave
	if json.Unmarshal(data, &s) != nil || s.PriceUnit != basics.PerDollar {
		fmt.Println("The price history in", filepath.Base(candlesFor(path)), "couldn't be read; it starts again.")
		return
	}
	x.Candles, x.HistFrom = s.Coins, s.From
	// A coin that follows the real market now but didn't when this was saved
	// (the program stopped after switching, before the next save): its
	// candles are test prices, which the switch drops (feedSwitched).
	if s.Version >= 2 {
		was := map[string]bool{}
		for _, c := range s.Live {
			was[c] = true
		}
		for c := range x.Feed.Live {
			if x.Feed.Live[c] && !was[c] {
				delete(x.Candles, c)
			}
		}
	}
}

func (x *Exchange) CandlesView(r talk.CandlesReq) (talk.CandlesResp, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	if !x.knownChain(r.Chain) {
		return talk.CandlesResp{}, basics.UserErr("Unknown chain.")
	}
	name, days := r.Interval, x.Candles[r.Chain]["1d"]
	var cs []talk.Candle
	switch name {
	case "1w", "1mo":
		cs = Aggregate(days, name)
	case "all":
		name, cs = "1d", days
		for _, n := range []string{"1w", "1mo"} {
			if len(cs) <= AllMost {
				break
			}
			name, cs = n, Aggregate(days, n)
		}
	default:
		iv, ok := ivByName(name)
		if !ok {
			return talk.CandlesResp{}, basics.UserErr("Unknown interval.")
		}
		cs = x.Candles[r.Chain][iv.Name]
	}
	price, _, _ := x.PriceOf(r.Chain)
	i := sort.Search(len(cs), func(i int) bool { return cs[i].T >= r.Since })
	cs = cs[i:]
	if len(cs) > candleMax {
		cs = cs[len(cs)-candleMax:]
	}
	out := talk.CandlesResp{Chain: r.Chain, Interval: name, Candles: append([]talk.Candle{}, cs...), Price: price, Note: x.priceNote(r.Chain, time.Now())}
	if x.Feed.Live[r.Chain] {
		out.Live = true
		if c := x.Feed.Coins[r.Chain]; c != nil {
			out.Source = c.Source
		}
	}
	return out, nil
}

// ------------------------------------------------------------------ price sources

// priceSource is somewhere public to ask a coin's price in US dollars.
type priceSource interface {
	Name() string
	Price(sym string) (int64, error)
	// candles of iv starting in [from, to) (Unix seconds), any order; may
	// give fewer, and at most most() at a time.
	Candles(sym string, iv CandleIv, from, to int64) ([]talk.Candle, error)
	Most() int
	// depth is how many periods back the source keeps (0 = all of them).
	Depth() int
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
	p := basics.ParsePrice(s)
	if p <= 0 {
		return 0, fmt.Errorf("a price of %q", s)
	}
	return basics.RoundPrice(p), nil
}

func numInt(v any) (int64, error) {
	return strconv.ParseInt(strings.TrimSpace(fmt.Sprint(v)), 10, 64)
}

// coinbase is Coinbase's public market data (no account or key).
type coinbase struct{ base string }

func (coinbase) Name() string { return "Coinbase" }
func (coinbase) Most() int    { return 300 }
func (coinbase) Depth() int   { return 0 }

func (s coinbase) Price(sym string) (int64, error) {
	var r struct {
		Price json.Number `json:"price"`
	}
	if err := getJSON(s.base+"/products/"+sym+"-USD/ticker", &r); err != nil {
		return 0, err
	}
	return numPrice(r.Price)
}

func (s coinbase) Candles(sym string, iv CandleIv, from, to int64) ([]talk.Candle, error) {
	var rows [][]any // [time, low, high, open, close, volume]
	url := fmt.Sprintf("%s/products/%s-USD/candles?granularity=%d&start=%s&end=%s", s.base, sym, iv.Secs,
		time.Unix(from, 0).UTC().Format(time.RFC3339), time.Unix(to-1, 0).UTC().Format(time.RFC3339))
	if err := getJSON(url, &rows); err != nil {
		return nil, err
	}
	var out []talk.Candle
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
			out = append(out, talk.Candle{T: t, O: p[2], H: p[1], L: p[0], C: p[3]})
		}
	}
	return out, nil
}

// kraken is Kraken's public market data (no account or key).
type kraken struct{ base string }

func (kraken) Name() string { return "Kraken" }
func (kraken) Most() int    { return 720 }
func (kraken) Depth() int   { return 720 } // its OHLC answers only the newest 720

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

func (s kraken) Price(sym string) (int64, error) {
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

func (s kraken) Candles(sym string, iv CandleIv, from, to int64) ([]talk.Candle, error) {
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
	var out []talk.Candle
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
			out = append(out, talk.Candle{T: t, O: p[0], H: p[1], L: p[2], C: p[3]})
		}
	}
	return out, nil
}

// RealSources is where the exchange program gets real-world prices: the first
// one, or the other if it doesn't answer. With kraken set that one comes first,
// so a second exchange's prices aren't the same.
func RealSources(krakenFirst bool) []priceSource {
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
	Live   map[string]bool      // coins whose price follows the source now (saved)
	Coins  map[string]*FeedCoin // what the source last said, per coin
	Filled map[string]bool      // coins whose history was filled in since the exchange started
	srcs   []priceSource
	Kick   chan struct{} // wakes the feed loop after a switch
	saved  time.Time     // candles.json written
}

type FeedCoin struct {
	price  int64
	At     time.Time // the source's last answer
	Source string
	err    string // the last failure, until an answer
}

type FeedRec struct {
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

// FeedLive says whether chain's price follows the source now (x.mu held).
func (x *Exchange) FeedLive(chain string) bool { return x.Feed.On && x.Feed.Live[chain] }

// FeedStale: the price follows the source, which hasn't answered for
// FeedStale (or not yet since the exchange started). The exchange has no quotes
// then and trades nothing itself (priceFresh) (x.mu held).
func (x *Exchange) FeedStale(chain string, now time.Time) bool {
	if !x.FeedLive(chain) {
		return false
	}
	c := x.Feed.Coins[chain]
	return c == nil || now.Sub(c.At) > FeedStale
}

// priceFresh refuses a trade with the exchange itself while its price is an old
// one: whoever knows the real one could pick the better of the two. (Friends'
// limit orders go on, at their own prices.) (x.mu held.)
func (x *Exchange) priceFresh(chain, ticker string) error {
	if !x.FeedStale(chain, time.Now()) {
		return nil
	}
	return basics.UserErr("The real-world price of %s hasn't come in for a while, so the exchange isn't trading it. That starts again by itself once the price is back.", ticker)
}

// DefaultPrices turns real-world prices on unless the operator chose before.
func (x *Exchange) DefaultPrices() {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	if !x.Feed.set {
		x.setFeed(true)
	}
}

// StartPrices runs the feed: the exchange program passes RealSources().
// History is filled in by a second goroutine (one at a time), so prices keep
// coming every feedEvery while it downloads. (Tests call feedOnce themselves.)
func (x *Exchange) StartPrices(srcs ...priceSource) {
	x.Mu.Lock()
	x.Feed.srcs = srcs
	x.Feed.Kick = make(chan struct{}, 1)
	kick := x.Feed.Kick
	x.Mu.Unlock()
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
	x.Mu.Lock()
	defer x.Mu.Unlock()
	x.Feed.srcs = srcs
}

// SetPrices switches between real-world prices (on) and test prices.
func (x *Exchange) SetPrices(on bool) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	x.setFeed(on)
}

func (x *Exchange) pricesSet(r PricesSetReq) (talk.Empty, error) {
	x.SetPrices(r.On)
	return talk.Empty{}, nil
}

func (x *Exchange) setFeed(on bool) {
	f := &x.Feed
	f.set = true
	if on == f.On {
		return
	}
	f.On, f.Live, f.Coins, f.Filled = on, map[string]bool{}, map[string]*FeedCoin{}, map[string]bool{}
	if !on {
		x.requoteAll() // quotes stay around each coin's last price, which now moves by test steps
	}
	select {
	case f.Kick <- struct{}{}:
	default:
	}
}

func (x *Exchange) feedRecord() *FeedRec {
	f := x.Feed
	if !f.set {
		return nil
	}
	r := &FeedRec{On: f.On}
	for id, l := range f.Live {
		if l {
			r.Live = append(r.Live, id)
		}
	}
	sort.Strings(r.Live)
	return r
}

func (x *Exchange) FeedLoad(r *FeedRec) {
	if r == nil {
		return
	}
	x.Feed.set, x.Feed.On = true, r.On
	x.Feed.Live, x.Feed.Coins, x.Feed.Filled = map[string]bool{}, map[string]*FeedCoin{}, map[string]bool{}
	if r.On {
		for _, id := range r.Live {
			x.Feed.Live[id] = true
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
	skipped := func(s priceSource) bool { return now.Before(feedSkip.until[s.Name()]) }
	sort.SliceStable(order, func(i, j int) bool { return !skipped(order[i]) && skipped(order[j]) })
	feedSkip.Unlock()
	var errs []string
	for _, s := range order {
		p, err := s.Price(sym)
		if err == nil {
			return p, s.Name(), nil
		}
		errs = append(errs, s.Name()+": "+err.Error())
		feedSkip.Lock()
		feedSkip.until[s.Name()] = now.Add(2 * time.Minute)
		feedSkip.Unlock()
	}
	return 0, "", errors.New(strings.Join(errs, "; "))
}

// FeedOnce asks the source for every coin's price and applies the answers,
// then fills in history the coins that follow it don't have yet (tests; the
// feed loop does the second part in the background).
func (x *Exchange) FeedOnce(now time.Time) { x.fillHistory(x.feedPrices(now), now) }

// feedPrices asks the source for every coin's price and applies the answers.
// It returns the coins that follow the source but whose history isn't filled
// in yet. It never holds x.mu while asking.
func (x *Exchange) feedPrices(now time.Time) []string {
	x.Mu.Lock()
	if !x.Feed.On || len(x.Feed.srcs) == 0 {
		x.Mu.Unlock()
		return nil
	}
	srcs := x.Feed.srcs
	bySym := map[string][]string{}
	for _, id := range x.MakerChains() {
		if sym := MarketSymbol[id]; sym != "" {
			bySym[sym] = append(bySym[sym], id)
		}
	}
	x.Mu.Unlock()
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
	x.Mu.Lock()
	if !x.Feed.On {
		x.Mu.Unlock()
		return nil
	}
	var fill []string
	for _, sym := range syms {
		a := got[sym]
		for _, id := range bySym[sym] {
			x.feedSet(id, a.price, a.source, a.err, now)
			if x.FeedLive(id) && !x.Feed.Filled[id] {
				fill = append(fill, id)
			}
		}
	}
	x.Mu.Unlock()
	return fill
}

// fillHistory fills in the history of chains (see backfill).
func (x *Exchange) fillHistory(chains []string, now time.Time) {
	x.Mu.Lock()
	srcs := x.Feed.srcs
	x.Mu.Unlock()
	for _, id := range chains {
		x.backfill(srcs, id, now)
	}
}

// feedSet applies one coin's answer (x.mu held).
func (x *Exchange) feedSet(chain string, price int64, source string, err error, now time.Time) {
	c := x.Feed.Coins[chain]
	if c == nil {
		c = &FeedCoin{}
		x.Feed.Coins[chain] = c
	}
	wasStale := x.FeedStale(chain, now)
	if err != nil {
		c.err = err.Error()
		if x.FeedStale(chain, now) {
			x.requote(chain) // drops the exchange's quotes
		}
		return
	}
	c.price, c.At, c.Source, c.err = price, now, source, ""
	if !x.Feed.Live[chain] {
		x.Feed.Live[chain] = true
		x.feedSwitched(chain, price, now)
		return
	}
	if old, _, _ := x.PriceOf(chain); old != price || wasStale {
		x.SetPrice(chain, price)
		x.requote(chain)
	}
}

// feedSwitched: chain's first real price after test prices (x.mu held). The
// test-price history goes (the source's fills it in), and friends' orders far
// from the new price are cancelled.
func (x *Exchange) feedSwitched(chain string, price int64, now time.Time) {
	if x.Candles != nil {
		delete(x.Candles, chain)
	}
	x.Feed.Filled[chain] = false
	x.SetPrice(chain, price)
	for _, o := range x.BookFor(chain).Orders {
		if !o.House && o.Status == "waiting" && o.reached(price) {
			// It would start at once, because of the jump from test prices.
			o.Status = "cancelled"
			o.Note = fmt.Sprintf("Cancelled when the exchange switched to real-world prices: the new price of %s had already passed its trigger of %s.",
				basics.FmtPrice(price), basics.FmtPrice(o.Trigger))
			continue
		}
		if o.House || o.Status != "open" || basics.Abs64(o.Price-price)*10000 <= feedCancel*price {
			continue
		}
		o.Status = "cancelled"
		o.Note = fmt.Sprintf("Cancelled when the exchange switched to real-world prices: %s was more than %s from the new price of %s.",
			basics.FmtPrice(o.Price), basics.FmtPercent(feedCancel), basics.FmtPrice(price))
	}
	x.requote(chain)
}

// backfill fills in chain's missing candles from the sources (never with
// x.mu held while asking).
func (x *Exchange) backfill(srcs []priceSource, chain string, now time.Time) {
	sym := MarketSymbol[chain]
	ok := true
	for _, iv := range CandleIvs {
		for _, s := range srcs {
			x.Mu.Lock()
			if !x.FeedLive(chain) {
				x.Mu.Unlock()
				return
			}
			from := x.HistFrom[chain]
			if d := s.Depth(); d > 0 {
				from = max(from, now.Unix()-int64(d)*iv.Secs)
			}
			gaps := x.candlesFor(chain).missing(iv, now, s.Most(), from)
			x.Mu.Unlock()
			failed := false
			for _, g := range gaps {
				cs, err := s.Candles(sym, iv, g[0], g[1])
				if err != nil {
					failed = true
					break
				}
				x.Mu.Lock()
				start := false
				if x.FeedLive(chain) {
					set := x.candlesFor(chain)
					set.fill(iv, cs)
					// Nothing at all in a range older than every day we have:
					// the coin's history at this source starts there.
					if days := set["1d"]; iv.Name == "1d" && len(cs) == 0 && s.Depth() == 0 && len(days) > 0 && g[1] <= days[0].T {
						if x.HistFrom == nil {
							x.HistFrom = map[string]int64{}
						}
						x.HistFrom[chain] = days[0].T
						start = true
					}
				}
				x.Mu.Unlock()
				if start {
					break
				}
				time.Sleep(FeedPause)
			}
			if !failed {
				break
			}
			if s == srcs[len(srcs)-1] {
				ok = false
			}
		}
	}
	x.Mu.Lock()
	if ok && x.FeedLive(chain) {
		x.Feed.Filled[chain] = true
	}
	x.Mu.Unlock()
}

// pricesTick (from Tick, x.mu held): a sample of every price so each period
// has a candle, quotes dropped on coins whose source went quiet, and the
// history saved now and then.
func (x *Exchange) pricesTick(now time.Time) {
	for _, id := range x.MakerChains() {
		if p, _, err := x.PriceOf(id); err == nil {
			x.candlesFor(id).sample(p, now)
		}
		if x.FeedStale(id, now) && x.HasHouseQuotes(id) {
			x.requote(id)
		}
	}
	x.SaveCandles(now, false)
}

func (x *Exchange) HasHouseQuotes(chain string) bool {
	for _, o := range x.BookFor(chain).Orders {
		if o.House {
			return true
		}
	}
	return false
}

// priceNote says what a coin's price is, for the pages (x.mu held).
func (x *Exchange) priceNote(chain string, now time.Time) string {
	if basics.IsUSD(chain) {
		return "" // always a dollar
	}
	if !x.Feed.On {
		if x.Maker.Step > 0 && !x.Maker.Off[chain] {
			return "Test prices: made up, and moving a little at random every minute. The coins and cash here are test-only and worth nothing."
		}
		return "Test prices, set by the exchange. The coins and cash here are test-only and worth nothing."
	}
	c := x.Feed.Coins[chain]
	if !x.Feed.Live[chain] {
		if c != nil && c.err != "" {
			return "Switching to real-world prices, but the price sources haven't answered yet. Until then this is the test price."
		}
		return "Switching to real-world prices: this is still the test price."
	}
	if c == nil || c.At.IsZero() {
		return "Real-world price as the exchange last saw it; it's asking the price source again before it trades."
	}
	if x.FeedStale(chain, now) {
		return fmt.Sprintf("Real-world price from %s %s ago: the price sources haven't answered since, so the exchange isn't trading this coin until they do. The coins and cash here are test-only and worth nothing.", c.Source, basics.Ago(now.Sub(c.At)))
	}
	return fmt.Sprintf("Real-world price from %s, as a reference. The coins and cash here are test-only and worth nothing.", c.Source)
}

// pricesView is the feed for the admin page (x.mu held).
func (x *Exchange) pricesView(now time.Time) *XPricesView {
	v := &XPricesView{On: x.Feed.On}
	var names []string
	for _, s := range x.Feed.srcs {
		names = append(names, s.Name())
	}
	v.Sources = strings.Join(names, ", then ")
	for _, id := range x.MakerChains() {
		price, ticker, _ := x.PriceOf(id)
		pc := XPriceCoin{Chain: id, Ticker: ticker, Price: price, Live: x.FeedLive(id), Note: x.priceNote(id, now)}
		if c := x.Feed.Coins[id]; c != nil {
			pc.Source, pc.Err = c.Source, c.err
			if !c.At.IsZero() {
				pc.Age = basics.Ago(now.Sub(c.At)) + " ago"
			}
		}
		v.Coins = append(v.Coins, pc)
	}
	sort.SliceStable(v.Coins, func(i, j int) bool { return nodes.ChainOrder(v.Coins[i].Chain) < nodes.ChainOrder(v.Coins[j].Chain) })
	return v
}

// priceSettable says whether the operator may set chain's price to price by
// hand (x.mu held).
func (x *Exchange) priceSettable(chain string, price int64) error {
	if !x.knownChain(chain) {
		return basics.UserErr("Unknown chain.")
	}
	if basics.IsUSD(chain) {
		return basics.UserErr("A dollar is always worth a dollar.")
	}
	if x.FeedLive(chain) {
		return basics.UserErr("This coin's price follows the real market. To set prices by hand, switch the exchange to test prices on its admin page.")
	}
	return basics.PriceOK(price)
}
