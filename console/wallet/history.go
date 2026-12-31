package wallet

// The wallet's history (separate programs + browser wallet), for the page's
// History panel: every trade (with the cash it cost or brought in), test
// cash added, vaults locked, settled, exited and claimed, buying capacity and
// starter coins. It's kept in the wallet's own file, never at the exchange.
//
// From the trades it works out a trading result per coin: the cash the sales
// brought in, minus what the buys cost, plus what the coins bought (less the
// coins sold) are worth at today's price. That is what the trades made
// compared with keeping the coins the wallet had, in test dollars; coins that
// came from a faucet or as starter coins don't count as bought.
//
// The account's value (coins in the wallet and its side of open vaults, plus
// cash, at the prices then) is noted every valueEvery while a page of the
// wallet is open, and thinned as it gets older.
//
// Test networks only. Not audited.

import (
	"sort"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"
)

const (
	HistKeep   = 5000 // entries kept; older trades stay in the result as totals
	valuesKeep = 3000
	valueEvery = 5 * 60 // seconds between two points of the value chart
)

// HEntry is one line of the history.
type HEntry struct {
	T     int64  // Unix seconds
	Kind  string // buy, sell, cash, lock, settle, exit, claim, capacity, starter, send, got
	Chain string `json:",omitempty"`
	Sats  int64  `json:",omitempty"`
	Price int64  `json:",omitempty"` // trades
	Cents int64  `json:",omitempty"` // trades: what it cost or brought in, with the fee; cash: how much was added
	Fee   int64  `json:",omitempty"` // trades: the exchange's fee, in cents (exchange/fee.go)
	Note  string `json:",omitempty"` // trades: "Trade now", "order #3", "swap"
	With  string `json:",omitempty"` // swaps: the other coin's chain
	At    string `json:",omitempty"` // which exchange (wallet/exchanges.go); "" = the first
	Who   string `json:",omitempty"` // sent, got: the friend, when paid by username (wallet/friends.go)
	Text  string `json:",omitempty"` // sent, got: what it's for (wallet/requests.go)
	Tx    string `json:",omitempty"` // sent, got: the transaction
}

// hTotal is a coin's trades in short: how much was bought and sold, for how much.
type hTotal struct {
	Bought, BoughtCents, Sold, SoldCents int64
	Trades                               int
}

func (t *hTotal) add(e HEntry) {
	switch e.Kind {
	case "buy":
		t.Bought, t.BoughtCents = t.Bought+e.Sats, t.BoughtCents+e.Cents
	case "sell":
		t.Sold, t.SoldCents = t.Sold+e.Sats, t.SoldCents+e.Cents
	default:
		return
	}
	t.Trades++
}

// hValue is the account's value at one time.
type hValue struct{ T, Cents int64 }

// addHist adds an entry (w.mu held). Past HistKeep the oldest go, their
// trades kept as totals in w.histOld.
func (w *Wallet) addHist(e HEntry) {
	if e.T == 0 {
		e.T = time.Now().Unix()
	}
	if w.main != nil { // one history for all the exchanges
		e.At = w.Key
		w = w.main
	}
	w.Hist = append(w.Hist, e)
	if n := len(w.Hist) - HistKeep; n > 0 {
		if w.histOld == nil {
			w.histOld = map[string]hTotal{}
		}
		for _, o := range w.Hist[:n] {
			t := w.histOld[o.Chain]
			t.add(o)
			w.histOld[o.Chain] = t
		}
		w.Hist = append([]HEntry(nil), w.Hist[n:]...)
	}
}

// addHistUndo is addHist for something that's about to happen; the answer
// takes the entry out again if it didn't.
func (w *Wallet) addHistUndo(e HEntry) func() {
	f := w.First()
	hist, old := f.Hist, map[string]hTotal{}
	for c, t := range f.histOld {
		old[c] = t
	}
	w.addHist(e)
	return func() { f.Hist, f.histOld = hist, old }
}

// noteTrade remembers one of the wallet's trades (w.mu held): what it cost
// or brought in is what the exchange moves in cash, with its fee.
func (w *Wallet) noteTrade(chain string, n TradeNote, note string) {
	side, price, sats, fee, with := n.Side, n.Price, n.Sats, n.Fee, n.With
	if price <= 0 || sats <= 0 {
		return
	}
	if basics.IsUSD(chain) { // (in a swap the coin's own entry says it all)
		if with == "" {
			w.addHist(HEntry{Kind: map[string]string{"buy": "movein", "sell": "moveout"}[side], Chain: chain, Sats: sats, Cents: n.cents()})
		}
		return
	}
	cents := n.cents() - fee
	if side == "buy" {
		cents += 2 * fee
	}
	w.addHist(HEntry{Kind: side, Chain: chain, Sats: sats, Price: price, Cents: cents, Fee: fee, Note: note, With: with})
}

// NoteEvent remembers something other than a trade (the page's actions).
func (w *Wallet) NoteEvent(kind, chain string, sats, cents int64) {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	w.addHist(HEntry{Kind: kind, Chain: chain, Sats: sats, Cents: cents})
}

// myTrades are the wallet's last trades on chain at this exchange, for its
// chart (w.mu held).
func (w *Wallet) myTrades(chain string) []talk.WTrade {
	var out []talk.WTrade
	at, hist := "", w.First().Hist
	if w.main != nil {
		at = w.Key
	}
	for i := len(hist) - 1; i >= 0 && len(out) < wTradesKeep; i-- {
		if e := hist[i]; e.Chain == chain && e.At == at && (e.Kind == "buy" || e.Kind == "sell") {
			out = append(out, talk.WTrade{Chain: e.Chain, T: e.T, Side: e.Kind, Price: e.Price, Sats: e.Sats})
		}
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// NoteValue adds a point to the value chart if the last is valueEvery old;
// none while a coin the wallet holds has no price.
func (w *Wallet) NoteValue(v talk.AccountView) {
	if v.Old {
		return // a network's node isn't answering: that isn't what you own
	}
	for _, h := range v.Holdings {
		if h.Ready && h.Price <= 0 && h.WalletSats+h.VaultSats > 0 {
			return
		}
	}
	now := time.Now().Unix()
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if n := len(w.Values); n > 0 && now-w.Values[n-1].T < valueEvery {
		return
	}
	w.Values = thinValues(append(w.Values, hValue{now, v.TotalCents}), now)
}

// thinValues keeps every point of the last two days, then the last of each
// hour up to 60 days, then the last of each day, at most valuesKeep.
func thinValues(vs []hValue, now int64) []hValue {
	var out []hValue
	last := int64(-1)
	for _, v := range vs {
		var b int64 // which hour or day it falls in; -1 = keep it
		switch age := now - v.T; {
		case age <= 2*86400:
			b = -1
		case age <= 60*86400:
			b = v.T / 3600
		default:
			b = 1<<40 + v.T/86400
		}
		if b >= 0 && b == last {
			out[len(out)-1] = v
			continue
		}
		out, last = append(out, v), b
	}
	if len(out) > valuesKeep {
		out = out[len(out)-valuesKeep:]
	}
	return out
}

// HistoryCoin is one coin's trades and result.
type HistoryCoin struct {
	Chain               string
	Bought, BoughtCents int64
	Sold, SoldCents     int64
	AvgBuy, AvgSell     int64 // prices; 0 if none
	Trades              int
	Price               int64 // now
	Result              int64 // cents; see the top of this file
	NoPrice             bool  `json:",omitempty"` // no price now, so no result
}

// HistoryView is the page's /api/history.
type HistoryView struct {
	Entries []HEntry // oldest first
	Older   int      // trades kept only in the totals
	Coins   []HistoryCoin
	Result  int64 // cents, over the coins with a price
	Value   int64 // the account's value now, cents
	Values  []hValue
	Names   map[string]string `json:",omitempty"` // the exchanges' names by HEntry.At, if there are several
}

// historyCoins works out each coin's result from the trades at prices.
func historyCoins(entries []HEntry, old map[string]hTotal, prices map[string]int64) ([]HistoryCoin, int64, int) {
	tot := map[string]*hTotal{}
	older := 0
	for c, t := range old {
		t := t
		tot[c] = &t
		older += t.Trades
	}
	for _, e := range entries {
		if e.Kind != "buy" && e.Kind != "sell" {
			continue
		}
		t := tot[e.Chain]
		if t == nil {
			t = &hTotal{}
			tot[e.Chain] = t
		}
		t.add(e)
	}
	var out []HistoryCoin
	var sum int64
	for c, t := range tot {
		if t.Trades == 0 {
			continue
		}
		hc := HistoryCoin{Chain: c, Bought: t.Bought, BoughtCents: t.BoughtCents, Sold: t.Sold, SoldCents: t.SoldCents, Trades: t.Trades, Price: prices[c]}
		// The cash that moved per coin, which is in whole cents, so rounded like a price.
		if t.Bought > 0 {
			hc.AvgBuy = basics.RoundPrice(basics.MulDiv64(t.BoughtCents, basics.Unit*basics.PerDollar/100, t.Bought))
		}
		if t.Sold > 0 {
			hc.AvgSell = basics.RoundPrice(basics.MulDiv64(t.SoldCents, basics.Unit*basics.PerDollar/100, t.Sold))
		}
		if hc.Price > 0 {
			hc.Result = t.SoldCents - t.BoughtCents + basics.OrderCost(t.Bought-t.Sold, hc.Price)
			sum += hc.Result
		} else {
			hc.NoPrice = true
		}
		out = append(out, hc)
	}
	sort.Slice(out, func(i, j int) bool { return nodes.ChainOrder(out[i].Chain) < nodes.ChainOrder(out[j].Chain) })
	return out, sum, older
}

// History is the wallet's history with each coin's result at the account's prices.
func (w *Wallet) History(v talk.AccountView) HistoryView {
	prices := map[string]int64{}
	for _, h := range v.Holdings {
		prices[h.Chain] = h.Price
	}
	w.Mu.Lock()
	defer w.Mu.Unlock()
	out := HistoryView{Entries: append([]HEntry{}, w.Hist...), Value: v.TotalCents, Values: append([]hValue{}, w.Values...)}
	if len(w.others) > 0 {
		out.Names = map[string]string{"": w.About().Name}
		for _, o := range w.others {
			out.Names[o.Key] = o.About().Name
		}
	}
	out.Coins, out.Result, out.Older = historyCoins(w.Hist, w.histOld, prices)
	return out
}

// HistoryAPI is the page's /api/history.
func HistoryAPI(w *Wallet, account func() talk.AccountView) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		door.WriteJSON(rw, w.History(account()))
	}
}

// oldTrades turns the trades an older wallet file kept for its chart into history.
func oldTrades(ts []talk.WTrade) []HEntry {
	var out []HEntry
	for _, t := range ts {
		out = append(out, HEntry{T: t.T, Kind: t.Side, Chain: t.Chain, Sats: t.Sats, Price: t.Price, Cents: basics.OrderCost(t.Sats, t.Price)})
	}
	return out
}
