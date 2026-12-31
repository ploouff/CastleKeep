package exchange

// Health and stats for the exchange's admin page (separate programs):
// disk space and memory on the computer it runs on, how long it has been
// running and which version, each chain's newest block, the daily copies and
// real-world prices, with a warning line for anything that looks wrong; and
// how many trades there were each day, how much was traded and how many
// wallets used the exchange.

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	"castlekeep-console/health"
	http "castlekeep-console/nethttp"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"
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
	d.Cents[chain] += basics.OrderCost(sats, price)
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
	x.Mu.Lock()
	defer x.Mu.Unlock()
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
			sort.Slice(day.Coins, func(a, b int) bool {
				return nodes.ChainOrder(day.Coins[a].Chain) < nodes.ChainOrder(day.Coins[b].Chain)
			})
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
	for a := range x.CashOf {
		accts[a] = true
	}
	x.eachVault(func(v anyVault) {
		accts[v.base().Account] = true
		if v.open() {
			out.OpenVaults++
		}
	})
	out.Accounts = len(accts)
	for _, b := range x.Books {
		for _, o := range b.Orders {
			if !o.House && o.Live() {
				out.OpenOrders++
			}
		}
		for _, l := range b.Legs {
			if !l.Done {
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
	Chains    []health.XChainHealth
	Daily     int64 `json:",omitempty"` // when the newest daily copy was made (Unix seconds)
	Warnings  []string
	Stats     XStatsView
	Checked   int64           // when this was put together
	Shared    bool            // the admin page has a secret link, which can be replaced (door/odd.go)
	Refused   []door.OddView  // what was refused lately
	Tell      health.TellView // messages to the operator (health/tell.go)

	warns []basics.Warn // Warnings, with their keys
}

// health keeps what the last look found, so the page's polling doesn't ask
// the nodes (some of them public) every few seconds.
type healthState struct {
	Mu      sync.Mutex
	At      time.Time
	last    XHealth
	heights health.HeightBook
	looking bool
}

const healthEvery = 15 * time.Second

func (x *Exchange) healthView(talk.Empty) (XHealth, error) {
	h := &x.Health
	h.Mu.Lock()
	if time.Since(h.At) < healthEvery || h.looking {
		out := h.last
		h.Mu.Unlock()
		if out.Checked != 0 {
			out.Tell, out.Refused = x.Tell.View(), x.Odd.View(door.OddShown) // (a click on the page shows at once)
			return out, nil
		}
		return x.healthNow(), nil // a first look already under way: answer without the nodes' heights
	}
	h.looking = true
	h.Mu.Unlock()
	out := x.healthNow()
	out.Chains = x.chainHeights()
	out.warns = append(health.ChainWarnings(out.Chains, time.Now()), out.warns...)
	out.Warnings = basics.WarnTexts(out.warns)
	h.Mu.Lock()
	h.last, h.At, h.looking = out, time.Now(), false
	h.Mu.Unlock()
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
	out.Tell, out.Refused = x.Tell.View(), x.Odd.View(door.OddShown)
	x.Mu.Lock()
	file, saveErr, daily, dailyErr := x.File, x.SaveErr, x.Daily.Made, x.Daily.Err
	out.Stats, out.Shared = x.statsView(now), x.IsShared
	if !daily.IsZero() {
		out.Daily = daily.Unix()
	}
	var stale []string
	for _, id := range x.MakerChains() {
		if x.FeedLive(id) && x.FeedStale(id, now) {
			stale = append(stale, nodes.ChainName(id))
		}
	}
	x.Mu.Unlock()
	out.Folder = health.FolderOf(file)
	out.DiskFree, out.DiskTotal, _ = health.DiskSpace(out.Folder)
	out.MemFree, out.MemTotal, _ = health.SysMemory()
	out.warns = health.ComputerWarnings("exchange", out.Folder, daily, dailyErr, saveErr, now) // health/tell.go
	if len(stale) > 0 {
		out.warns = append(out.warns, basics.Warn{Key: "prices", Text: fmt.Sprintf("No real-world price for %s for over %s: the exchange's own quotes are off until one comes.", strings.Join(stale, ", "), basics.Ago(FeedStale))})
	}
	out.warns = append(out.warns, x.Odd.Warnings(now)...) // door/odd.go
	out.Warnings = basics.WarnTexts(out.warns)
	return out
}

func (x *Exchange) chainHeights() []health.XChainHealth {
	var asks []nodes.HeightAsk
	x.Mu.Lock()
	for id, xc := range x.Chains {
		if xc.C != nil && xc.C.RPC != nil {
			asks = append(asks, xc.C.HeightAsk(id, xc.Cfg))
		}
	}
	for id, xe := range x.EVM {
		if xe.C != nil && !basics.IsUSD(id) { // (dollars are on Ethereum's network)
			asks = append(asks, xe.C.HeightAsk(id))
		}
	}
	x.Mu.Unlock()
	return x.Health.heights.Ask(asks)
}
