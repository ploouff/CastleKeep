package door

// Limits on a shared server (-shared; see SERVER.md and exchange/shared.go).
//
// A shared server answers anyone who has its address, so one wallet (or a
// script) shouldn't be able to slow it down for everyone or fill its disk:
//
//   - requests a second from each address (all three programs), and from each
//     exchange account once its signature checks out;
//   - how many accounts the exchange and how many wallets the watchtower take,
//     in all and new ones from one address in a day;
//   - per exchange account: Bitcoin/Litecoin vaults that aren't closed, open
//     orders, and how much test cash "Add test cash" goes up to;
//   - per watchtower wallet: vaults and stored transactions;
//   - the Bitcoin gateway: calls in flight to the node at once;
//   - the size of a request, and how long a slow connection may take.
//
// Programs on the server itself that come straight to the port (not through
// the web server in front, which adds X-Forwarded-For) aren't counted against
// the per-address limits. Without -shared there are no limits.
// Test networks only. Not audited.

import (
	"fmt"
	"math"
	"net"
	"strings"
	"sync"
	"time"

	"castlekeep-console/basics"
	http "castlekeep-console/nethttp"
)

// Limits for a shared server. Zero turns a limit off.
type Limits struct {
	PerAddress, PerAddressBurst float64 // requests a second from one address, and how many it can save up
	PerAccount, PerAccountBurst float64 // the same for one exchange account
	Accounts                    int     // exchange accounts, or watchtower wallets, in all
	NewPerAddressPerDay         int     // new accounts (or watchtower wallets) from one address in a day
	Vaults                      int     // vaults per account that aren't closed: Bitcoin and Litecoin together, the others per kind
	Adds                        int     // times a day the exchange adds coins or dollars to an account's vaults on one chain (it pays the network fee)
	Orders                      int     // open orders per account
	CashCents                   int64   // "Add test cash" stops at this balance
	TowerVaults                 int     // vaults one watchtower wallet may have it watch
	TowerBytes                  int     // signed transactions it keeps for one wallet
	TowerAll, BackupAll         int     // memory for everyone's signed transactions, and for everyone's backups: beyond it only small ones still fit
	NodeCalls                   int     // gateway: calls to the node at once
	Body                        int64   // the largest request the exchange reads
}

// DefaultLimits suit a small server (one processor, 2 GB of memory). An open
// page sends the exchange, the watchtower and the Bitcoin node's gateway about
// one request a second in all (exchange/page.go, nodes/btc_keep.go), and less
// when many are open, so the rates leave room for a room full of people on one
// connection. TestCrowd tries it with 1,000 people at once.
func DefaultLimits() Limits {
	return Limits{
		PerAddress: 60, PerAddressBurst: 600,
		PerAccount: 30, PerAccountBurst: 300,
		Accounts: 1000, NewPerAddressPerDay: 10,
		Vaults: 10, Adds: 100, Orders: 50, CashCents: 10_000_000, // $100,000
		TowerVaults: 200, TowerBytes: 16 << 20, TowerAll: 200 << 20, BackupAll: 200 << 20,
		NodeCalls: 16, Body: 256 << 10,
	}
}

// Guard holds one program's limits and what it has counted so far.
type Guard struct {
	Limits
	Addr, Acct, fresh *limiter
	Books             *limiter      // books of one-time keys, per account (ethBook)
	AddsLately        *limiter      // the exchange's deposits, per account and chain
	Finds             *limiter      // friends looked up at the watchtower, per account (wallet/friends.go)
	slots             chan struct{} // gateway calls in flight
}

func NewGuard(l Limits) *Guard {
	g := &Guard{Limits: l,
		Addr:       newLimiter(l.PerAddress, l.PerAddressBurst),
		Acct:       newLimiter(l.PerAccount, l.PerAccountBurst),
		fresh:      newLimiter(float64(l.NewPerAddressPerDay)/86400, float64(l.NewPerAddressPerDay)),
		Books:      newLimiter(1.0/60, 10), // (each takes a fifth of a second of the server's time)
		AddsLately: newLimiter(float64(l.Adds)/86400, float64(l.Adds)),
		Finds:      newLimiter(0.1, 30),
	}
	if l.NodeCalls > 0 {
		g.slots = make(chan struct{}, l.NodeCalls)
	}
	return g
}

// PerAddress refuses an address's requests beyond its allowance. g gives the
// program's guard (nil: not shared, no limits).
func PerAddress(g func() *Guard, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gd := g(); gd != nil {
			if a := AddrOf(r); a != "" && !gd.Addr.Allow(a) {
				NoteOdd(w, Odd(OddMany, "", basics.LimitErr(basics.TooMany))) // door/odd.go
				WriteErr(w, http.StatusTooManyRequests, basics.TooMany)
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

// NewAddress counts a new account or watchtower wallet from a request's
// address against the day's allowance. have is how many there are already.
func (g *Guard) NewAddress(addr string, have int, what string) error {
	if g.Accounts > 0 && have >= g.Accounts {
		return basics.UserErr("This server already has the most %ss it takes (%d). Ask its operator.", what, g.Accounts)
	}
	if addr != "" && !g.fresh.Allow(addr) {
		return Odd(oddNew, "", basics.LimitErr(fmt.Sprintf("Too many new %ss from your address today (at most %d a day). Use one you already made, or try again tomorrow.", what, g.NewPerAddressPerDay)))
	}
	return nil
}

// NodeWait is how long a gateway call waits for the node to be free.
var NodeWait = 10 * time.Second

// EnterNode waits for a free slot to call the node (gateway). The returned
// func gives it back; ok is false if the node stayed busy.
func (g *Guard) EnterNode() (release func(), ok bool) {
	if g == nil || g.slots == nil {
		return func() {}, true
	}
	select {
	case g.slots <- struct{}{}:
		return func() { <-g.slots }, true
	case <-time.After(NodeWait):
		return nil, false
	}
}

// AddrOf is who sent a request, for the limits: the address the web server
// in front (Caddy) says the request came from, or the peer's own address.
// "" is a program on this computer that came straight here (not counted).
// An IPv6 address counts per /64, the block one connection usually has.
func AddrOf(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	if ip != nil && ip.IsLoopback() {
		fwd := r.Header.Values("X-Forwarded-For")
		if len(fwd) == 0 {
			return ""
		}
		// The last address is the one the web server in front added.
		parts := strings.Split(fwd[len(fwd)-1], ",")
		host = strings.TrimSpace(parts[len(parts)-1])
		if ip = net.ParseIP(host); ip == nil {
			return "unreadable"
		}
	}
	if ip == nil {
		return host
	}
	if v4 := ip.To4(); v4 != nil {
		return v4.String()
	}
	return ip.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

// limiter allows each key rate requests a second on average, and up to
// burst at once (a token bucket).
type limiter struct {
	mu          sync.Mutex
	rate, burst float64
	buckets     map[string]*bucket
}

type bucket struct {
	tokens float64
	at     time.Time
}

// maxTracked is how many keys a limiter remembers before it forgets those
// that are back to a full allowance (and, failing that, everyone).
const maxTracked = 50000

func newLimiter(rate, burst float64) *limiter {
	return &limiter{rate: rate, burst: math.Max(burst, 1), buckets: map[string]*bucket{}}
}

// Allow takes one request from key's allowance. A nil limiter or a zero rate
// allows everything.
func (l *limiter) Allow(key string) bool { return l.AllowN(key, 1) }

// AllowN is allow for a request that counts as n.
func (l *limiter) AllowN(key string, n float64) bool {
	if l == nil || l.rate <= 0 {
		return true
	}
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.buckets[key]
	if b == nil {
		if len(l.buckets) >= maxTracked {
			l.prune(now)
		}
		b = &bucket{tokens: l.burst, at: now}
		l.buckets[key] = b
	} else {
		b.tokens = math.Min(l.burst, b.tokens+now.Sub(b.at).Seconds()*l.rate)
		b.at = now
	}
	if b.tokens < n {
		return false
	}
	b.tokens -= n
	return true
}

func (l *limiter) prune(now time.Time) {
	for k, b := range l.buckets {
		if b.tokens+now.Sub(b.at).Seconds()*l.rate >= l.burst {
			delete(l.buckets, k)
		}
	}
	if len(l.buckets) >= maxTracked {
		l.buckets = map[string]*bucket{}
	}
}

// ServeHTTP serves a program's pages and API with time limits, so slow or
// stalled connections can't pile up.
func ServeHTTP(ln net.Listener, h http.Handler) error {
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: time.Minute,
		WriteTimeout: 2 * time.Minute, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10}
	return srv.Serve(ln)
}

// What still fits for one wallet when the watchtower is nearly full.
const TowerSmall, BackupSmall = 512 << 10, 64 << 10

// TowerEVMSize is roughly what one EVM vault's record takes.
const TowerEVMSize = 512
