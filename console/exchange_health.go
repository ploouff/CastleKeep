package main

// Health and stats for the exchange's admin page (separate programs):
// disk space and memory on the computer it runs on, how long it has been
// running and which version, each chain's newest block, the daily copies and
// real-world prices, with a warning line for anything that looks wrong; and
// how many trades there were each day, how much was traded and how many
// wallets used the exchange.

import (
	http "castlekeep-console/nethttp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// programStart is when this program started.
var programStart = time.Now()

// ------------------------------------------------------------------ stats

// dayStats is one UTC day on the exchange (saved in exchange.json).
type dayStats struct {
	Trades map[string]int   `json:",omitempty"` // per coin
	Sats   map[string]int64 `json:",omitempty"` // traded, 1e-8 coins
	Cents  map[string]int64 `json:",omitempty"` // traded, in cash
	Fees   map[string]int64 `json:",omitempty"` // what the trading fee brought in, in cash
	Active []string         `json:",omitempty"` // accounts that used the exchange; only for the last statsActiveDays
}

const (
	statsKeep       = 30 // days
	statsActiveDays = 8  // days that keep which accounts were active
)

func statsDay(t time.Time) string { return t.UTC().Format("2006-01-02") }

func (x *Exchange) statsFor(t time.Time) *dayStats {
	if x.stats == nil {
		x.stats = map[string]*dayStats{}
	}
	k := statsDay(t)
	d := x.stats[k]
	if d == nil {
		d = &dayStats{}
		x.stats[k] = d
		x.statsTrim(t)
	}
	// Also for a day loaded from the file, which leaves out counts while they
	// are empty (wallets seen, no trade yet).
	if d.Trades == nil {
		d.Trades = map[string]int{}
	}
	if d.Sats == nil {
		d.Sats = map[string]int64{}
	}
	if d.Cents == nil {
		d.Cents = map[string]int64{}
	}
	if d.Fees == nil {
		d.Fees = map[string]int64{}
	}
	return d
}

// statsRecord copies the days for the exchange's file (x.mu held).
func (x *Exchange) statsRecord() map[string]*dayStats {
	if x.stats == nil {
		return nil
	}
	out := make(map[string]*dayStats, len(x.stats))
	for k, d := range x.stats {
		out[k] = &dayStats{maps.Clone(d.Trades), maps.Clone(d.Sats), maps.Clone(d.Cents), maps.Clone(d.Fees), d.Active}
	}
	return out
}

// statsTrim drops days older than statsKeep, and the accounts of days older
// than statsActiveDays (x.mu held).
func (x *Exchange) statsTrim(now time.Time) {
	for k, d := range x.stats {
		t, err := time.Parse("2006-01-02", k)
		if err != nil || now.Sub(t) > statsKeep*24*time.Hour {
			delete(x.stats, k)
		} else if now.Sub(t) > statsActiveDays*24*time.Hour {
			d.Active = nil
		}
	}
}

// statTrade counts a trade (x.mu held; from candleTrade).
func (x *Exchange) statTrade(chain string, sats, price int64) {
	d := x.statsFor(time.Now())
	d.Trades[chain]++
	d.Sats[chain] += sats
	d.Cents[chain] += orderCost(sats, price)
}

// statFee counts a trade's fee once the trade is finished (x.mu held).
func (x *Exchange) statFee(chain string, cents int64) {
	if cents > 0 {
		x.statsFor(time.Now()).Fees[chain] += cents
	}
}

// noteActive marks an account as having used the exchange today.
func (x *Exchange) noteActive(acct string) {
	if acct == "" || len(acct) > 100 {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	d := x.statsFor(time.Now())
	for _, a := range d.Active {
		if a == acct {
			return
		}
	}
	d.Active = append(d.Active, acct)
}

// accountIn reads the Account of a request body, if it has one.
func accountIn(body []byte) string {
	var r struct{ Account string }
	if json.Unmarshal(body, &r) != nil {
		return ""
	}
	return r.Account
}

// peekAccount reads the account of an unsigned request (not shared mode) and
// puts the body back for the handler.
func peekAccount(r *http.Request) string {
	if r.Body == nil {
		return ""
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	r.Body = io.NopCloser(strings.NewReader(string(body)))
	if err != nil {
		return ""
	}
	return accountIn(body)
}

// XStatsDay is one day on the admin page.
type XStatsDay struct {
	Date   string // UTC
	Trades int
	Cents  int64
	Active int `json:",omitempty"` // wallets that used the exchange (only for recent days)
	Coins  []XStatsCoin
}
type XStatsCoin struct {
	Chain  string
	Trades int
	Sats   int64
	Cents  int64
}
type XStatsView struct {
	Days        []XStatsDay // newest first, the last 14 days, empty ones included
	ActiveWeek  int         // different wallets that used the exchange in the last 7 days
	TradesWeek  int
	CentsWeek   int64
	Accounts    int // accounts with cash or vaults on the exchange
	OpenVaults  int
	OpenOrders  int // friends' orders open or waiting
	UnsignedFil int // fills waiting for a wallet's signature
}

func (x *Exchange) statsView(now time.Time) XStatsView {
	var out XStatsView
	week := map[string]bool{}
	for i := 0; i < 14; i++ {
		t := now.Add(-time.Duration(i) * 24 * time.Hour)
		day := XStatsDay{Date: statsDay(t)}
		if d := x.stats[day.Date]; d != nil {
			for chain, n := range d.Trades {
				c := XStatsCoin{chain, n, d.Sats[chain], d.Cents[chain]}
				day.Trades += n
				day.Cents += c.Cents
				day.Coins = append(day.Coins, c)
			}
			sort.Slice(day.Coins, func(a, b int) bool { return chainOrder(day.Coins[a].Chain) < chainOrder(day.Coins[b].Chain) })
			day.Active = len(d.Active)
			if i < 7 {
				for _, a := range d.Active {
					week[a] = true
				}
				out.TradesWeek += day.Trades
				out.CentsWeek += day.Cents
			}
		}
		out.Days = append(out.Days, day)
	}
	out.ActiveWeek = len(week)
	accts := map[string]bool{}
	for a := range x.cash {
		accts[a] = true
	}
	for _, v := range x.vaults {
		accts[v.account] = true
		if len(v.states) > 0 && v.closed == "" {
			out.OpenVaults++
		}
	}
	for _, xe := range x.evm {
		for _, v := range xe.vaults {
			accts[v.account] = true
			if len(v.states) > 0 && !v.closed {
				out.OpenVaults++
			}
		}
	}
	out.Accounts = len(accts)
	for _, b := range x.books {
		for _, o := range b.orders {
			if !o.house && o.live() {
				out.OpenOrders++
			}
		}
		for _, l := range b.legs {
			if !l.done {
				out.UnsignedFil++
			}
		}
	}
	return out
}

// ------------------------------------------------------------------ health

// XHealth is the admin page's health panel.
type XHealth struct {
	Started   int64  // when the exchange program started (Unix seconds)
	Version   string `json:",omitempty"` // the commit it was built from, if it says
	Built     string `json:",omitempty"`
	Folder    string // where its files are
	DiskFree  uint64 `json:",omitempty"` // bytes, on that folder's disk; 0 = not known here
	DiskTotal uint64 `json:",omitempty"`
	MemFree   uint64 `json:",omitempty"` // bytes of memory available on the computer; 0 = not known here
	MemTotal  uint64 `json:",omitempty"`
	MemSelf   uint64 // bytes this program has from the system
	Chains    []XChainHealth
	Daily     int64 `json:",omitempty"` // when the newest daily copy was made (Unix seconds)
	Warnings  []string
	Stats     XStatsView
	Checked   int64     // when this was put together
	Shared    bool      // the admin page has a secret link, which can be replaced (app_odd.go)
	Refused   []OddView // what was refused lately
	Tell      TellView  // messages to the operator (app_tell.go)

	warns []warn // Warnings, with their keys
}

// XChainHealth is one chain's newest block, as far as the exchange can tell.
type XChainHealth struct {
	Chain  string
	Height int64  `json:",omitempty"`
	Since  int64  `json:",omitempty"` // when the exchange first saw that height (Unix seconds); 0 = before it looked
	Looked int64  `json:",omitempty"` // with no Since: when it first looked (the height hasn't changed after that)
	Err    string `json:",omitempty"`
	Public bool   `json:",omitempty"` // a public test network: new blocks come by themselves
}

// health keeps what the last look found, so the page's polling doesn't ask
// the nodes (some of them public) every few seconds.
type healthState struct {
	mu      sync.Mutex
	at      time.Time
	last    XHealth
	heights heightBook
	looking bool
}

// heightBook is when each chain's newest block was first seen.
type heightBook struct {
	mu   sync.Mutex
	seen map[string]seenHeight
}

// seenHeight is a chain's newest block as this program saw it last.
type seenHeight struct {
	n     int64
	at    int64 // when it was first seen
	first bool  // it was already there at the first look, so it's older than at
}

const healthEvery = 15 * time.Second

func (x *Exchange) healthView(empty) (XHealth, error) {
	h := &x.health
	h.mu.Lock()
	if time.Since(h.at) < healthEvery || h.looking {
		out := h.last
		h.mu.Unlock()
		if out.Checked != 0 {
			out.Tell, out.Refused = x.tell.view(), x.odd.view(oddShown) // (a click on the page shows at once)
			return out, nil
		}
		return x.healthNow(), nil // a first look already under way: answer without the nodes' heights
	}
	h.looking = true
	h.mu.Unlock()
	out := x.healthNow()
	out.Chains = x.chainHeights()
	out.warns = append(chainWarnings(out.Chains, time.Now()), out.warns...)
	out.Warnings = warnTexts(out.warns)
	h.mu.Lock()
	h.last, h.at, h.looking = out, time.Now(), false
	h.mu.Unlock()
	return out, nil
}

// healthNow is everything but the chains' heights.
func (x *Exchange) healthNow() XHealth {
	now := time.Now()
	out := XHealth{Started: programStart.Unix(), Checked: now.Unix()}
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				out.Version = s.Value[:min(7, len(s.Value))]
			case "vcs.time":
				out.Built = s.Value
			case "vcs.modified":
				if s.Value == "true" && out.Version != "" {
					out.Version += " (with changes)"
				}
			}
		}
	}
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	out.MemSelf = m.Sys
	out.Tell, out.Refused = x.tell.view(), x.odd.view(oddShown)
	x.mu.Lock()
	file, saveErr, daily, dailyErr := x.file, x.saveErr, x.daily.made, x.daily.err
	out.Stats, out.Shared = x.statsView(now), x.shared
	if !daily.IsZero() {
		out.Daily = daily.Unix()
	}
	var stale []string
	for _, id := range x.makerChains() {
		if x.feedLive(id) && x.feedStale(id, now) {
			stale = append(stale, chainName(id))
		}
	}
	x.mu.Unlock()
	out.Folder = folderOf(file)
	out.DiskFree, out.DiskTotal, _ = diskSpace(out.Folder)
	out.MemFree, out.MemTotal, _ = sysMemory()
	out.warns = computerWarnings("exchange", out.Folder, daily, dailyErr, saveErr, now) // app_tell.go
	if len(stale) > 0 {
		out.warns = append(out.warns, warn{"prices", fmt.Sprintf("No real-world price for %s for over %s: the exchange's own quotes are off until one comes.", strings.Join(stale, ", "), ago(feedStale))})
	}
	out.warns = append(out.warns, x.odd.warnings(now)...) // app_odd.go
	out.Warnings = warnTexts(out.warns)
	return out
}

// folderOf is the folder a program's file is in, written out.
func folderOf(file string) string {
	if file == "" {
		return "."
	}
	dir, _ := filepath.Abs(filepath.Dir(file))
	return dir
}

// heightAsk is one node to ask for its newest block.
type heightAsk struct {
	id     string
	public bool
	get    func() (int64, error)
}

func (c *chainConn) heightAsk(id string, cfg UTXOConfig) heightAsk {
	return heightAsk{id, cfg.Network == "signet", func() (int64, error) { return c.rpc.GetBlockCount() }}
}

func (e *EthEngine) heightAsk(id string) heightAsk {
	return heightAsk{id, e.public, func() (int64, error) {
		if e.sol != nil {
			raw, err := e.rpc("getSlot", []any{map[string]string{"commitment": e.sol.node.level()}})
			if err != nil {
				return 0, err
			}
			return strconv.ParseInt(string(raw), 10, 64)
		}
		raw, err := e.rpc("eth_blockNumber", []any{})
		if err != nil {
			return 0, err
		}
		var hexN string
		if err := json.Unmarshal(raw, &hexN); err != nil {
			return 0, err
		}
		return strconv.ParseInt(strings.TrimPrefix(hexN, "0x"), 16, 64)
	}}
}

func (x *Exchange) chainHeights() []XChainHealth {
	var asks []heightAsk
	x.mu.Lock()
	for id, xc := range x.chains {
		if xc.c != nil && xc.c.rpc != nil {
			asks = append(asks, xc.c.heightAsk(id, xc.cfg))
		}
	}
	for id, xe := range x.evm {
		if xe.c != nil && !isUSD(id) { // (dollars are on Ethereum's network)
			asks = append(asks, xe.c.heightAsk(id))
		}
	}
	x.mu.Unlock()
	return x.health.heights.ask(asks)
}

func (t *Tower) chainHeights() []XChainHealth {
	var asks []heightAsk
	t.mu.Lock()
	for id, tc := range t.chains {
		if tc.c != nil && tc.c.rpc != nil {
			asks = append(asks, tc.c.heightAsk(id, tc.cfg))
		}
	}
	for id, te := range t.evm {
		if te.c != nil && !isUSD(id) {
			asks = append(asks, te.c.heightAsk(id))
		}
	}
	t.mu.Unlock()
	return t.heights.ask(asks)
}

// ask asks each node for its newest block, all at once and at most 10 seconds
// each. No program's lock is held: a public node may be slow.
func (h *heightBook) ask(asks []heightAsk) []XChainHealth {
	out := make([]XChainHealth, len(asks))
	var wg sync.WaitGroup
	for i, a := range asks {
		wg.Add(1)
		go func(i int, a heightAsk) {
			defer wg.Done()
			got := make(chan XChainHealth, 1)
			go func() {
				n, err := a.get()
				r := XChainHealth{Chain: a.id, Height: n, Public: a.public}
				if err != nil {
					r.Err = err.Error()
				}
				got <- r
			}()
			select {
			case r := <-got:
				out[i] = r
			case <-time.After(10 * time.Second):
				out[i] = XChainHealth{Chain: a.id, Public: a.public, Err: "no answer in 10 seconds"}
			}
		}(i, a)
	}
	wg.Wait()
	sort.Slice(out, func(i, j int) bool { return chainOrder(out[i].Chain) < chainOrder(out[j].Chain) })
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.seen == nil {
		h.seen = map[string]seenHeight{}
	}
	now := time.Now().Unix()
	for i, c := range out {
		if c.Err != "" {
			continue
		}
		seen, ok := h.seen[c.Chain]
		if !ok || seen.n != c.Height {
			seen = seenHeight{c.Height, now, !ok}
			h.seen[c.Chain] = seen
		}
		if seen.first {
			out[i].Looked = seen.at
		} else {
			out[i].Since = seen.at
		}
	}
	return out
}

// chainWarnings: a node that doesn't answer, or a public network with no new
// block for a while (private test chains only get blocks when someone mines).
func chainWarnings(cs []XChainHealth, now time.Time) []warn {
	var out []warn
	for _, c := range cs {
		switch {
		case c.Err != "":
			out = append(out, warn{"node " + c.Chain, fmt.Sprintf("Can't reach the %s node: %s.", chainName(c.Chain), c.Err)})
		case c.Public && c.Since+c.Looked != 0: // only one of them is set
			quiet := now.Sub(time.Unix(c.Since+c.Looked, 0))
			if (c.Chain == "btc" && quiet > time.Hour) || (c.Chain != "btc" && quiet > 15*time.Minute) {
				out = append(out, warn{"blocks " + c.Chain, fmt.Sprintf("No new %s block for %s: is the node still in touch with the network?", chainName(c.Chain), ago(quiet))})
			}
		}
	}
	return out
}

// chainName is a chain's name for messages.
func chainName(id string) string {
	switch id {
	case "btc":
		return "Bitcoin"
	case "ltc":
		return "Litecoin"
	}
	if c, ok := evmByID(id); ok {
		return c.Name
	}
	return id
}
