package main

// The exchange's own quotes on the order book (a "market maker"), and prices
// that move by themselves. Separate programs only.
//
// With the market maker on, every coin's book always has the exchange's own
// buy and sell orders a little below and above the coin's price (Levels:
// 0.5%, 1% and 2% by default, each worth about USD dollars). A friend's limit
// order that reaches one of them fills against the exchange. That is one
// state change in the friend's own vault, the same as "Trade now", so the
// exchange needs no wallet or coins of its own for it: buying is still
// limited by the exchange's side of the friend's vault. At the same price a
// friend's order fills before the exchange's.
//
// Once a minute each price moves by a random step of at most Step (in
// hundredths of a percent; 0 = prices only move by hand and by trades between
// friends), and the quotes are made again around it. A new quote that reaches
// an order waiting in the book fills that order at the order's own price.
// Fills against the exchange don't set the price; a trade between two friends
// does, as before.
//
// Quotes and steps are rounded to the price's tick (priceTick: about five
// significant digits), so a quote is at least one tick from the price, and a
// quote or a step that rounding would put more than makerFar from the price
// is left out (only for coins priced at a few millionths of a dollar).
//
// With real-world prices on (chart_prices.go) a coin's price follows the
// feed instead of the random step, and the quotes move with it.
//
// Test networks only. Not audited.

import (
	"math/rand"
	"sort"
	"strconv"
	"strings"
	"time"
)

type makerCfg struct {
	On     bool
	Levels []int64         // how far each quote is from the price, in hundredths of a percent (50 = 0.5%)
	USD    int64           // about how many dollars each quote is worth
	Step   int64           // the most a price moves in a minute, in hundredths of a percent
	Off    map[string]bool // coins the market maker leaves alone
	set    bool            // set by the operator or loaded from the file (else the exchange program starts it with defaultMaker)
	last   time.Time       // the last move and requote
	rnd    *rand.Rand
}

const (
	makerEvery = time.Minute
	makerFar   = 500 // 5%: the furthest a quote or a minute's step may land from the price after rounding to the price's tick (priceTick)
)

// defaultMaker is what the exchange program starts with when the operator
// hasn't set anything (NewExchange alone, as in the tests, leaves it off).
func defaultMaker() makerCfg {
	return makerCfg{On: true, Levels: []int64{50, 100, 200}, USD: 1000, Step: 20}
}

// MakerSetReq is the admin page's setting (the whole of it each time).
type MakerSetReq struct {
	On     bool
	Levels []int64
	USD    int64
	Step   int64
	Off    map[string]bool
}

// XMakerView is the setting for the admin page.
type XMakerView struct {
	On     bool
	Levels []int64
	USD    int64
	Step   int64
	Off    map[string]bool
	Next   string // when prices next move
}

type makerRec struct {
	On     bool
	Levels []int64
	USD    int64
	Step   int64
	Off    map[string]bool `json:",omitempty"`
}

// SetMaker sets the market maker and makes its quotes at once.
func (x *Exchange) SetMaker(r MakerSetReq) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.setMaker(r)
}

// DefaultMaker turns the market maker on with defaultMaker, unless the
// operator set it before (the setting is saved).
func (x *Exchange) DefaultMaker() {
	x.mu.Lock()
	defer x.mu.Unlock()
	if !x.maker.set {
		d := defaultMaker()
		x.setMaker(MakerSetReq{d.On, d.Levels, d.USD, d.Step, nil})
	}
}

func (x *Exchange) setMaker(r MakerSetReq) error {
	if len(r.Levels) == 0 || len(r.Levels) > 5 {
		return userErr("Give between 1 and 5 quote levels.")
	}
	levels := append([]int64(nil), r.Levels...)
	sort.Slice(levels, func(i, j int) bool { return levels[i] < levels[j] })
	for _, l := range levels {
		if l < 1 || l > 2000 {
			return userErr("Each quote level must be between 0.01%% and 20%% from the price.")
		}
	}
	if r.USD < 1 || r.USD > 1_000_000 {
		return userErr("Each quote's size must be between $1 and $1,000,000.")
	}
	if r.Step < 0 || r.Step > 500 {
		return userErr("A minute's price step must be between 0 (off) and 5%%.")
	}
	off := map[string]bool{}
	for id, o := range r.Off {
		if o && x.knownChain(id) && id != usdID {
			off[id] = true
		}
	}
	x.maker = makerCfg{On: r.On, Levels: levels, USD: r.USD, Step: r.Step, Off: off, set: true, last: x.maker.last, rnd: x.maker.rnd}
	x.requoteAll()
	return nil
}

func (x *Exchange) makerSet(r MakerSetReq) (empty, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	return empty{}, x.setMaker(r)
}

func (x *Exchange) knownChain(id string) bool {
	_, ok := x.chains[id]
	return ok || x.evm[id] != nil
}

// makerChains lists every coin the exchange trades, in a fixed order (not
// dollars: they're what the others are traded for).
func (x *Exchange) makerChains() []string {
	var ids []string
	for id := range x.chains {
		ids = append(ids, id)
	}
	for id := range x.evm {
		if id != usdID {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// makerTick moves prices and makes the quotes again once a minute (x.mu held;
// from Tick).
func (x *Exchange) makerTick(now time.Time) {
	m := &x.maker
	if (!m.On && m.Step == 0) || now.Sub(m.last) < makerEvery {
		return
	}
	m.last = now
	if m.Step > 0 {
		if m.rnd == nil {
			m.rnd = rand.New(rand.NewSource(now.UnixNano()))
		}
		for _, id := range x.makerChains() {
			if x.modeOf(id) == "offline" || x.feedLive(id) {
				continue // (a price that follows the real market doesn't take test steps)
			}
			price, _, err := x.priceOf(id)
			if err != nil {
				continue
			}
			x.setPrice(id, walkPrice(price, m.rnd.Int63n(2*m.Step+1)-m.Step, m.rnd.Float64()))
		}
	}
	x.requoteAll()
}

// walkPrice moves price by step hundredths of a percent, rounded to the
// price's tick at random in proportion (u in [0,1)), so a coin with a coarse
// tick moves on average as much as any other. A move that rounding would
// make bigger than makerFar doesn't happen.
func walkPrice(price, step int64, u float64) int64 {
	t := priceTick(price)
	num, den := price*(10000+step), 10000*t
	p := num / den
	if u < float64(num%den)/float64(den) {
		p++
	}
	p *= t
	if p < 1 || abs64(p-price)*10000 > makerFar*price {
		return price
	}
	return p
}

func abs64(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}

// quotePrice is where the exchange quotes one level on one side: rounded to
// the price's tick away from the price, at least one tick from it, and 0
// (none) if that puts it further than makerFar beyond the level or at 0.
func quotePrice(price, level int64, side string) int64 {
	t := priceTick(price)
	var p int64
	if side == "sell" {
		p = (price*(10000+level) + 10000*t - 1) / (10000 * t) * t // rounded up
		if p <= price {
			p = (price/t + 1) * t
		}
	} else {
		p = price * (10000 - level) / (10000 * t) * t // rounded down
		if p >= price {
			p = (price - 1) / t * t
		}
	}
	if p < 1 || abs64(p-price)*10000 > (level+makerFar)*price {
		return 0
	}
	return p
}

// requoteAll makes the exchange's quotes again on every book (x.mu held).
func (x *Exchange) requoteAll() {
	for _, id := range x.makerChains() {
		x.requote(id)
	}
}

// requote replaces the exchange's quotes on one coin's book, then starts any
// stop order whose trigger the price has reached (exchange_book.go). Everything
// that changes a price other than a trade calls it, so stop orders meet the
// new quotes, not the old ones.
func (x *Exchange) requote(chain string) {
	if chain == usdID {
		return
	}
	x.quote(chain)
	x.fireTriggers(chain)
}

// quote makes the exchange's quotes on one coin's book again, then lets each
// new quote fill orders waiting in the book that it reaches.
func (x *Exchange) quote(chain string) {
	b := x.bookFor(chain)
	keep := b.orders[:0]
	for _, o := range b.orders {
		if !o.house {
			keep = append(keep, o)
		}
	}
	for i := len(keep); i < len(b.orders); i++ {
		b.orders[i] = nil
	}
	b.orders = keep
	m := x.maker
	if !m.On || m.Off[chain] || x.modeOf(chain) == "offline" || x.feedStale(chain, time.Now()) {
		return
	}
	price, _, err := x.priceOf(chain)
	if err != nil || price < 1 {
		return
	}
	var quotes []*bookOrder
	for _, side := range []string{"sell", "buy"} {
		seen := map[int64]bool{}
		for _, l := range m.Levels {
			p := quotePrice(price, l, side)
			if p == 0 || seen[p] {
				continue
			}
			seen[p] = true
			sats := coinsFor(m.USD*100, p)
			if sats < 1 {
				continue
			}
			b.seq++
			o := &bookOrder{house: true, chain: chain, side: side, price: p, sats: sats, left: sats, seq: b.seq, status: "open"}
			b.orders = append(b.orders, o)
			quotes = append(quotes, o)
		}
	}
	for _, o := range quotes {
		x.match(b, o)
	}
}

func (x *Exchange) makerRecord() *makerRec {
	m := x.maker
	if !m.set {
		return nil
	}
	return &makerRec{On: m.On, Levels: m.Levels, USD: m.USD, Step: m.Step, Off: m.Off}
}

func (x *Exchange) makerLoad(r *makerRec) {
	if r == nil {
		return
	}
	x.setMaker(MakerSetReq{r.On, r.Levels, r.USD, r.Step, r.Off})
}

func (x *Exchange) makerView() *XMakerView {
	m := x.maker
	if !m.set {
		return nil
	}
	v := &XMakerView{On: m.On, Levels: m.Levels, USD: m.USD, Step: m.Step, Off: m.Off}
	if m.Step > 0 && !m.last.IsZero() {
		v.Next = m.last.Add(makerEvery).Format("15:04:05")
	}
	if v.Off == nil {
		v.Off = map[string]bool{}
	}
	return v
}

// makerNote describes the exchange's quotes for a wallet's page ("" when it
// has none on that coin). (x.mu held.)
func (x *Exchange) makerNote(chain string) string {
	m := x.maker
	if !m.On || m.Off[chain] || x.modeOf(chain) == "offline" {
		return ""
	}
	var s []string
	for _, l := range m.Levels {
		s = append(s, fmtPercent(l))
	}
	if x.feedStale(chain, time.Now()) {
		return "The exchange has taken its own orders out of this book until its price source answers again."
	}
	note := "The exchange keeps its own orders in this book, about " + strings.Join(s, ", ") + " either side of the price, each worth about " + fmtUSD(m.USD*100) + "."
	switch {
	case x.feedLive(chain):
		note += " The price follows the real market, and the exchange's orders move with it."
	case m.Step > 0:
		note += " The price moves a little by itself every minute, and the exchange's orders move with it."
	}
	return note
}

// fmtPercent writes hundredths of a percent as a percentage ("0.5%").
func fmtPercent(bp int64) string {
	return strconv.FormatFloat(float64(bp)/100, 'f', -1, 64) + "%"
}
