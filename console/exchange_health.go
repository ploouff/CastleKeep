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
	Checked   int64 // when this was put together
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
	heights map[string]seenHeight
	looking bool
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
			return out, nil
		}
		return x.healthNow(), nil // a first look already under way: answer without the nodes' heights
	}
	h.looking = true
	h.mu.Unlock()
	out := x.healthNow()
	out.Chains = x.chainHeights()
	out.Warnings = append(chainWarnings(out.Chains, time.Now()), out.Warnings...)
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
	x.mu.Lock()
	file := x.file
	out.Stats = x.statsView(now)
	if !x.daily.last.IsZero() {
		out.Daily = x.daily.last.Unix()
	}
	var stale []string
	for _, id := range x.makerChains() {
		if x.feedLive(id) && x.feedStale(id, now) {
			stale = append(stale, chainName(id))
		}
	}
	x.mu.Unlock()
	out.Folder = "."
	if file != "" {
		out.Folder, _ = filepath.Abs(filepath.Dir(file))
	}
	out.DiskFree, out.DiskTotal, _ = diskSpace(out.Folder)
	out.MemFree, out.MemTotal, _ = sysMemory()
	gb := func(b uint64) string { return strconv.FormatFloat(float64(b)/(1<<30), 'f', 1, 64) + " GB" }
	if out.DiskTotal > 0 && (out.DiskFree < 1<<30 || (out.DiskFree < out.DiskTotal/20 && out.DiskFree < 5<<30)) {
		out.Warnings = append(out.Warnings, fmt.Sprintf("The disk is nearly full: %s free of %s. The exchange can't save its file without room.", gb(out.DiskFree), gb(out.DiskTotal)))
	}
	if out.MemTotal > 0 && out.MemFree < out.MemTotal/10 {
		out.Warnings = append(out.Warnings, fmt.Sprintf("The computer is low on memory: %s free of %s.", gb(out.MemFree), gb(out.MemTotal)))
	}
	if file != "" && out.Daily != 0 && now.Sub(time.Unix(out.Daily, 0)) > 50*time.Hour {
		out.Warnings = append(out.Warnings, fmt.Sprintf("The newest daily copy of the exchange's file is %s old: copies may be failing (see the program's output).", ago(now.Sub(time.Unix(out.Daily, 0)))))
	}
	if len(stale) > 0 {
		out.Warnings = append(out.Warnings, fmt.Sprintf("No real-world price for %s for over %s: the exchange's own quotes are off until one comes.", strings.Join(stale, ", "), ago(feedStale)))
	}
	return out
}

// chainHeights asks each node for its newest block, without holding x.mu
// (a public node may be slow), at most 10 seconds each, all at once.
func (x *Exchange) chainHeights() []XChainHealth {
	type ask struct {
		id     string
		public bool
		get    func() (int64, error)
	}
	var asks []ask
	x.mu.Lock()
	for id, xc := range x.chains {
		c := xc.c
		if c == nil || c.rpc == nil {
			continue
		}
		asks = append(asks, ask{id, xc.cfg.Network == "signet", func() (int64, error) { return c.rpc.GetBlockCount() }})
	}
	for id, xe := range x.evm {
		e := xe.c
		if e == nil || isUSD(id) { // (dollars are on Ethereum's network)
			continue
		}
		asks = append(asks, ask{id, e.public, func() (int64, error) {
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
		}})
	}
	x.mu.Unlock()
	out := make([]XChainHealth, len(asks))
	var wg sync.WaitGroup
	for i, a := range asks {
		wg.Add(1)
		go func(i int, a ask) {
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
	h := &x.health
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.heights == nil {
		h.heights = map[string]seenHeight{}
	}
	now := time.Now().Unix()
	for i, c := range out {
		if c.Err != "" {
			continue
		}
		seen, ok := h.heights[c.Chain]
		if !ok || seen.n != c.Height {
			seen = seenHeight{c.Height, now, !ok}
			h.heights[c.Chain] = seen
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
func chainWarnings(cs []XChainHealth, now time.Time) []string {
	var out []string
	for _, c := range cs {
		switch {
		case c.Err != "":
			out = append(out, fmt.Sprintf("Can't reach the %s node: %s.", chainName(c.Chain), c.Err))
		case c.Public && c.Since+c.Looked != 0: // only one of them is set
			quiet := now.Sub(time.Unix(c.Since+c.Looked, 0))
			if (c.Chain == "btc" && quiet > time.Hour) || (c.Chain != "btc" && quiet > 15*time.Minute) {
				out = append(out, fmt.Sprintf("No new %s block for %s: is the node still in touch with the network?", chainName(c.Chain), ago(quiet)))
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
