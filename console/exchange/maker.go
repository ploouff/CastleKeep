package exchange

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
// Quotes and steps are rounded to the price's tick (PriceTick: about five
// significant digits), so a quote is at least one tick from the price, and a
// quote or a step that rounding would put more than makerFar from the price
// is left out (only for coins priced at a few millionths of a dollar).
//
// With real-world prices on (exchange/chart_prices.go) a coin's price follows the
// feed instead of the random step, and the quotes move with it.
//
// Test networks only. Not audited.

import (
	"math/rand"
	"sort"
	"strings"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/talk"
)

type makerCfg struct {
	On     bool
	Levels []int64         // how far each quote is from the price, in hundredths of a percent (50 = 0.5%)
	USD    int64           // about how many dollars each quote is worth
	Step   int64           // the most a price moves in a minute, in hundredths of a percent
	Off    map[string]bool // coins the market maker leaves alone
	set    bool            // set by the operator or loaded from the file (else the exchange program starts it with defaultMaker)
	Last   time.Time       // the last move and requote
	Rnd    *rand.Rand
}

const (
	makerEvery = time.Minute
	makerFar   = 500 // 5%: the furthest a quote or a minute's step may land from the price after rounding to the price's tick (PriceTick)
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
	x.Mu.Lock()
	defer x.Mu.Unlock()
	return x.setMaker(r)
}

// DefaultMaker turns the market maker on with defaultMaker, unless the
// operator set it before (the setting is saved).
func (x *Exchange) DefaultMaker() {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	if !x.Maker.set {
		d := defaultMaker()
		x.setMaker(MakerSetReq{d.On, d.Levels, d.USD, d.Step, nil})
	}
}

func (x *Exchange) setMaker(r MakerSetReq) error {
	if len(r.Levels) == 0 || len(r.Levels) > 5 {
		return basics.UserErr("Give between 1 and 5 quote levels.")
	}
	levels := append([]int64(nil), r.Levels...)
	sort.Slice(levels, func(i, j int) bool { return levels[i] < levels[j] })
	for _, l := range levels {
		if l < 1 || l > 2000 {
			return basics.UserErr("Each quote level must be between 0.01%% and 20%% from the price.")
		}
	}
	if r.USD < 1 || r.USD > 1_000_000 {
		return basics.UserErr("Each quote's size must be between $1 and $1,000,000.")
	}
	if r.Step < 0 || r.Step > 500 {
		return basics.UserErr("A minute's price step must be between 0 (off) and 5%%.")
	}
	off := map[string]bool{}
	for id, o := range r.Off {
		if o && x.knownChain(id) && !basics.IsUSD(id) {
			off[id] = true
		}
	}
	x.Maker = makerCfg{On: r.On, Levels: levels, USD: r.USD, Step: r.Step, Off: off, set: true, Last: x.Maker.Last, Rnd: x.Maker.Rnd}
	x.requoteAll()
	return nil
}

func (x *Exchange) makerSet(r MakerSetReq) (talk.Empty, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	return talk.Empty{}, x.setMaker(r)
}

// MakerChains lists every coin the exchange trades, in a fixed order (not
// dollars: they're what the others are traded for).
func (x *Exchange) MakerChains() []string {
	var ids []string
	for _, id := range x.coinIDs() {
		if !basics.IsUSD(id) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// MakerTick moves prices and makes the quotes again once a minute (x.mu held;
// from Tick).
func (x *Exchange) MakerTick(now time.Time) {
	m := &x.Maker
	if (!m.On && m.Step == 0) || now.Sub(m.Last) < makerEvery {
		return
	}
	m.Last = now
	if m.Step > 0 {
		if m.Rnd == nil {
			m.Rnd = rand.New(rand.NewSource(now.UnixNano()))
		}
		for _, id := range x.MakerChains() {
			if x.modeOf(id) == "offline" || x.FeedLive(id) {
				continue // (a price that follows the real market doesn't take test steps)
			}
			price, _, err := x.PriceOf(id)
			if err != nil {
				continue
			}
			x.SetPrice(id, walkPrice(price, m.Rnd.Int63n(2*m.Step+1)-m.Step, m.Rnd.Float64()))
		}
	}
	x.requoteAll()
}

// walkPrice moves price by step hundredths of a percent, rounded to the
// price's tick at random in proportion (u in [0,1)), so a coin with a coarse
// tick moves on average as much as any other. A move that rounding would
// make bigger than makerFar doesn't happen.
func walkPrice(price, step int64, u float64) int64 {
	t := basics.PriceTick(price)
	num, den := price*(10000+step), 10000*t
	p := num / den
	if u < float64(num%den)/float64(den) {
		p++
	}
	p *= t
	if p < 1 || basics.Abs64(p-price)*10000 > makerFar*price {
		return price
	}
	return p
}

// QuotePrice is where the exchange quotes one level on one side: rounded to
// the price's tick away from the price, at least one tick from it, and 0
// (none) if that puts it further than makerFar beyond the level or at 0.
func QuotePrice(price, level int64, side string) int64 {
	t := basics.PriceTick(price)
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
	if p < 1 || basics.Abs64(p-price)*10000 > (level+makerFar)*price {
		return 0
	}
	return p
}

// requoteAll makes the exchange's quotes again on every book (x.mu held).
func (x *Exchange) requoteAll() {
	for _, id := range x.MakerChains() {
		x.requote(id)
	}
}

// requote replaces the exchange's quotes on one coin's book, then starts any
// stop order whose trigger the price has reached (exchange/book.go). Everything
// that changes a price other than a trade calls it, so stop orders meet the
// new quotes, not the old ones.
func (x *Exchange) requote(chain string) {
	if basics.IsUSD(chain) {
		return
	}
	x.quote(chain)
	x.FireTriggers(chain)
}

// quote makes the exchange's quotes on one coin's book again, then lets each
// new quote fill orders waiting in the book that it reaches.
func (x *Exchange) quote(chain string) {
	b := x.BookFor(chain)
	keep := b.Orders[:0]
	for _, o := range b.Orders {
		if !o.House {
			keep = append(keep, o)
		}
	}
	for i := len(keep); i < len(b.Orders); i++ {
		b.Orders[i] = nil
	}
	b.Orders = keep
	m := x.Maker
	if !m.On || m.Off[chain] || x.modeOf(chain) == "offline" || x.FeedStale(chain, time.Now()) {
		return
	}
	price, _, err := x.PriceOf(chain)
	if err != nil || price < 1 {
		return
	}
	var quotes []*BookOrder
	for _, side := range []string{"sell", "buy"} {
		seen := map[int64]bool{}
		for _, l := range m.Levels {
			p := QuotePrice(price, l, side)
			if p == 0 || seen[p] {
				continue
			}
			seen[p] = true
			sats := basics.CoinsFor(m.USD*100, p)
			if sats < 1 {
				continue
			}
			b.Seq++
			o := &BookOrder{House: true, Chain: chain, Side: side, Price: p, Sats: sats, Left: sats, Seq: b.Seq, Status: "open"}
			b.Orders = append(b.Orders, o)
			quotes = append(quotes, o)
		}
	}
	for _, o := range quotes {
		x.Match(b, o)
	}
}

func (x *Exchange) makerRecord() *makerRec {
	m := x.Maker
	if !m.set {
		return nil
	}
	return &makerRec{On: m.On, Levels: m.Levels, USD: m.USD, Step: m.Step, Off: m.Off}
}

func (x *Exchange) MakerLoad(r *makerRec) {
	if r == nil {
		return
	}
	x.setMaker(MakerSetReq{r.On, r.Levels, r.USD, r.Step, r.Off})
}

func (x *Exchange) MakerView() *XMakerView {
	m := x.Maker
	if !m.set {
		return nil
	}
	v := &XMakerView{On: m.On, Levels: m.Levels, USD: m.USD, Step: m.Step, Off: m.Off}
	if m.Step > 0 && !m.Last.IsZero() {
		v.Next = m.Last.Add(makerEvery).Format("15:04:05")
	}
	if v.Off == nil {
		v.Off = map[string]bool{}
	}
	return v
}

// makerNote describes the exchange's quotes for a wallet's page ("" when it
// has none on that coin). (x.mu held.)
func (x *Exchange) makerNote(chain string) string {
	m := x.Maker
	if !m.On || m.Off[chain] || x.modeOf(chain) == "offline" {
		return ""
	}
	var s []string
	for _, l := range m.Levels {
		s = append(s, basics.FmtPercent(l))
	}
	if x.FeedStale(chain, time.Now()) {
		return "The exchange has taken its own orders out of this book until its price source answers again."
	}
	note := "The exchange keeps its own orders in this book, about " + strings.Join(s, ", ") + " either side of the price, each worth about " + basics.FmtUSD(m.USD*100) + "."
	switch {
	case x.FeedLive(chain):
		note += " The price follows the real market, and the exchange's orders move with it."
	case m.Step > 0:
		note += " The price moves a little by itself every minute, and the exchange's orders move with it."
	}
	return note
}
