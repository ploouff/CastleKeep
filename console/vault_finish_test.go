//go:build !js

package main

// Trades that happen completely or not at all (vault_finish.go): the wallet
// talks to the exchange over a line that loses requests or answers, and
// either program stops in the middle and starts again from its file. Test
// networks only.

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// badLine is a connection to a program that can lose a request on its way
// there, or the answer on its way back.
type badLine struct {
	mu      sync.Mutex
	h       http.Handler
	path    string
	times   int
	skip    int // lets this many through first
	request bool
	lost    int // how many it lost
}

func (l *badLine) lose(path string, times int, request bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.path, l.times, l.request = path, times, request
}

func (l *badLine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	hit, request, h := l.times > 0 && slices.Contains(strings.Fields(l.path), r.URL.Path), l.request, l.h
	if hit && l.skip > 0 {
		l.skip--
		hit = false
	}
	if hit {
		l.times--
		l.lost++
	}
	l.mu.Unlock()
	if hit {
		if !request {
			h.ServeHTTP(httptest.NewRecorder(), r)
		}
		panic(http.ErrAbortHandler) // hangs up
	}
	h.ServeHTTP(w, r)
}

// finishEnv is the three-chain test (vault_swap_test.go) with a bad line, and
// both programs' files.
type finishEnv struct {
	*splitAll
	line   *badLine
	dir    string
	btcRPC string // the Bitcoin node's address for the wallet, if not the usual one
}

func newFinish(t *testing.T) *finishEnv {
	e := &finishEnv{splitAll: newSplitAll(t), dir: t.TempDir()}
	was := askAgain
	askAgain = 10 * time.Millisecond
	t.Cleanup(func() { askAgain = was })
	e.line = &badLine{h: e.x.Handler()}
	srv := httptest.NewServer(e.line)
	t.Cleanup(srv.Close)
	e.w.base = srv.URL
	e.x.SaveTo(filepath.Join(e.dir, "exchange.json"))
	e.w.SaveTo(filepath.Join(e.dir, "wallet.json"))
	return e
}

func (e *finishEnv) conns() (map[string]UTXOConfig, map[string]string) {
	return map[string]UTXOConfig{"btc": e.btc.cfg, "ltc": e.ltc.cfg}, map[string]string{"btc": e.btc.RPCAddr(), "ltc": e.ltc.RPCAddr()}
}

// restartExchange starts it again from its file as it is: what's left after
// it stopped at any moment.
func (e *finishEnv) restartExchange() {
	e.t.Helper()
	x, err := NewExchange(e.conns())
	e.ok(err)
	x.AttachEVM(third, e.ee.Endpoint(), e.ee.cfg.DefaultPrice)
	for _, ee := range e.more {
		x.AttachEVM(ee.Info().ID, ee.Endpoint(), ee.cfg.DefaultPrice)
	}
	loaded, err := x.Load(filepath.Join(e.dir, "exchange.json"))
	e.ok(err)
	if !loaded {
		e.t.Fatal("the exchange's file wasn't there")
	}
	x.SaveTo(filepath.Join(e.dir, "exchange.json"))
	e.x = x
	e.line.mu.Lock()
	e.line.h = x.Handler()
	e.line.mu.Unlock()
}

func (e *finishEnv) restartWallet() {
	e.t.Helper()
	cfgs, rpc := e.conns()
	if e.btcRPC != "" {
		rpc["btc"] = e.btcRPC
	}
	w, err := NewWallet(e.w.base, cfgs, rpc)
	e.ok(err)
	w.AttachEVM(third, e.ee.Endpoint())
	for _, ee := range e.more {
		w.AttachEVM(ee.Info().ID, ee.Endpoint())
	}
	loaded, err := w.Load(filepath.Join(e.dir, "wallet.json"))
	e.ok(err)
	if !loaded {
		e.t.Fatal("the wallet's file wasn't there")
	}
	w.SaveTo(filepath.Join(e.dir, "wallet.json"))
	w.tower, w.towerToken = e.w.tower, e.w.towerToken
	e.w = w
}

// restart starts "wallet", "exchange" or "both" again ("" for neither).
func (e *finishEnv) restart(who string) {
	e.t.Helper()
	if who == "exchange" || who == "both" {
		e.restartExchange()
	}
	if who == "wallet" || who == "both" {
		e.restartWallet()
	}
}

var restarts = []string{"", "wallet", "exchange", "both"}

func (e *finishEnv) trade(chain, side string, sats int64) error {
	if isEVM(chain) {
		return e.w.EthOrder(chain, side, sats)
	}
	return e.w.Order(chain, side, sats)
}

func (e *finishEnv) price(chain string) int64 {
	p, _, err := e.x.priceOf(chain)
	e.ok(err)
	return p
}

func (e *finishEnv) unfinished(err error) {
	e.t.Helper()
	if !isUnfinished(err) {
		e.t.Fatalf("expected an unfinished step, got %v", err)
	}
}

func (e *finishEnv) note(chain string) string {
	e.w.mu.Lock()
	defer e.w.mu.Unlock()
	return e.w.unfinishedNote(chain)
}

func (e *finishEnv) said(text string) int {
	n := 0
	for _, m := range e.w.notices {
		if strings.Contains(m.Text, text) {
			n++
		}
	}
	return n
}

// agree checks that wallet and exchange hold the same newest state of a
// chain's vault with nothing left over, and returns the user's share.
func (e *finishEnv) agree(chain string) int64 {
	e.t.Helper()
	var wu, xu int64
	var wn, xn int
	if isEVM(chain) {
		v := e.w.evm[chain].vault
		xv := e.x.evm[chain].vaults[v.key()]
		wu, wn, xu, xn = v.latest().UserSats, len(v.states), xv.latest().UserSats, len(xv.states)
		if v.wait != nil || xv.pend != nil || v.exchFault != "" || v.capPending {
			e.t.Fatalf("%s: something is left over (wallet wait %v, exchange offer %v, fault %q, capacity %v)", chain, v.wait != nil, xv.pend != nil, v.exchFault, v.capPending)
		}
	} else {
		v := e.w.chains[chain].vault
		xv := e.x.vaults[v.id]
		wu, wn, xu, xn = v.latest().UserSats, len(v.states), xv.latest().UserSats, len(xv.states)
		if v.wait != nil || xv.pend != nil || v.exchFault != "" || len(v.splices) > 0 {
			e.t.Fatalf("%s: something is left over (wallet wait %v, exchange offer %v, fault %q, %d splices)", chain, v.wait != nil, xv.pend != nil, v.exchFault, len(v.splices))
		}
		for i := 0; i < wn-1; i++ {
			if a, b := v.states[i], xv.states[i]; !a.revoked || a.rSecret == nil || !b.revoked || b.uSecret == nil {
				e.t.Fatalf("%s: state #%d isn't revoked on both sides", chain, i)
			}
		}
	}
	if wu != xu || wn != xn {
		e.t.Fatalf("%s: the wallet is at state #%d with %s, the exchange at #%d with %s", chain, wn-1, fmtCoin(wu, ""), xn-1, fmtCoin(xu, ""))
	}
	if n := e.note(chain); n != "" {
		e.t.Fatalf("%s: still says %q", chain, n)
	}
	return wu
}

func commitPath(chain string) string {
	if isEVM(chain) {
		return "/v1/eth/commit"
	}
	return "/v1/order/commit"
}

func offerPath(chain string) string {
	if isEVM(chain) {
		return "/v1/eth/order"
	}
	return "/v1/order"
}

// ready opens vaults on the chains, with buying capacity and test cash.
func (e *finishEnv) ready(chains ...string) {
	e.t.Helper()
	for _, c := range chains {
		if isEVM(c) {
			e.ok(e.w.EthOpen(c, oneCoin, false))
		} else {
			e.ok(e.w.Open(c, oneCoin))
		}
	}
	e.mineAll()
	for _, c := range chains {
		if isEVM(c) {
			e.ok(e.w.EthCapacity(c, oneCoin))
		} else {
			e.ok(e.w.Capacity(c, oneCoin))
		}
	}
	e.mineAll()
	for e.x.Cash(e.w.Account) < 5_000_000 {
		_, err := e.w.AddCash()
		e.ok(err)
	}
	for _, c := range chains {
		e.agree(c)
	}
}

func TestFinishTrades(t *testing.T) {
	askAtOnce(t)
	e := newFinish(t)
	e.ready("btc", third)
	const sats = 1_000_000
	for _, chain := range []string{"btc", third} {
		// One lost answer goes unnoticed: the wallet asks again straight away.
		e.w.notices = nil
		share, cash, trades := e.agree(chain), e.x.Cash(e.w.Account), len(e.w.hist)
		e.line.lose(commitPath(chain), 1, false)
		e.ok(e.trade(chain, "sell", sats))
		check := func(what string, sold int64, late int) {
			t.Helper()
			if got := e.agree(chain); got != share-sold {
				t.Fatalf("%s %s: share %s, want %s", chain, what, fmtCoin(got, ""), fmtCoin(share-sold, ""))
			}
			if got, want := e.x.Cash(e.w.Account), cash+orderCost(abs64(sold), e.price(chain))*sign(sold); got != want {
				t.Fatalf("%s %s: cash %s, want %s", chain, what, fmtUSD(got), fmtUSD(want))
			}
			if len(e.w.hist) != trades+1 {
				t.Fatalf("%s %s: %d trades in the history, want %d", chain, what, len(e.w.hist), trades+1)
			}
			if n := e.said("Your trade is finished"); n != late {
				t.Fatalf("%s %s: %d messages that it finished, want %d", chain, what, n, late)
			}
		}
		check("one lost answer", sats, 0)
		// A lost offer is dropped, and its trade never happened.
		for _, request := range []bool{true, false} {
			e.line.lose(offerPath(chain), 1, request)
			if err := e.trade(chain, "sell", sats); err == nil || isUnfinished(err) {
				t.Fatalf("a lost offer: %v", err)
			}
			e.w.Tick() // drops it
			check("lost offer", sats, 0)
		}

		side := "buy"
		for _, request := range []bool{true, false} {
			for _, who := range restarts {
				what := side + ", " + map[bool]string{true: "request", false: "answer"}[request] + " lost, restarted: " + who
				share, cash, trades = e.agree(chain), e.x.Cash(e.w.Account), len(e.w.hist)
				e.w.notices = nil
				e.line.lose(commitPath(chain), 2, request)
				e.unfinished(e.trade(chain, side, sats))
				if !strings.Contains(e.note(chain), "isn't finished") {
					t.Fatalf("%s: the page isn't told: %q", what, e.note(chain))
				}
				e.restart(who)
				if e.note(chain) == "" {
					t.Fatalf("%s: forgotten after the restart", what)
				}
				// Nothing new starts while it can't be finished.
				// (A wallet that was restarted looks first: wallet_catchup.go.)
				e.line.lose(commitPath(chain)+" /v1/vault/look", 1, true)
				if err := e.trade(chain, "sell", sats); !isUnfinished(err) {
					t.Fatalf("%s: another trade while one is unfinished: %v", what, err)
				}
				e.w.Tick()
				check(what, map[string]int64{"buy": -sats, "sell": sats}[side], 1)
				side = map[string]string{"buy": "sell", "sell": "buy"}[side]
			}
		}
	}

	// The exchange stops half way through counting a trade: the trade, its
	// cash and its answer don't depend on that.
	for _, chain := range []string{"btc", third} {
		e.x.countHook = func() { panic("a test problem while counting") }
		share, cash := e.agree(chain), e.x.Cash(e.w.Account)
		e.ok(e.trade(chain, "sell", sats))
		if e.agree(chain) != share-sats || e.x.Cash(e.w.Account) != cash+orderCost(sats, e.price(chain)) {
			t.Fatalf("%s: a problem while counting changed the trade", chain)
		}
		e.x.countHook = nil
	}

	// Cash for a trade that isn't finished is set aside, also after a restart.
	v := e.w.evm[third].vault
	var off EthStateOffer
	e.ok(call(e.w.base, "/v1/eth/order", EthOrderReq{v.key(), "buy", oneCoin / 2, third, 0}, &off))
	cost := orderCost(oneCoin/2, e.price(third))
	most := coinsFor(e.x.Cash(e.w.Account)-cost/2, e.price("btc")) // all the cash but half of what's set aside
	e.refused(e.w.Order("btc", "buy", most), "set aside")
	e.restartExchange()
	e.refused(e.w.Order("btc", "buy", most), "set aside")
	e.ok(call(e.w.base, "/v1/order/drop", DropReq{third, v.key(), nil}, nil))
	e.ok(e.w.Order("btc", "buy", most))
	e.agree("btc")
	e.agree(third)
}

func sign(n int64) int64 {
	if n < 0 {
		return -1
	}
	return 1
}

// TestFinishSwaps loses requests and answers at each step of a swap.
func TestFinishSwaps(t *testing.T) {
	e := newFinish(t)
	e.ready("btc", "ltc", third)
	turn := 0
	for i, dir := range [][2]string{{"btc", third}, {third, "btc"}, {"ltc", "btc"}, {"btc", third}, {third, "btc"}, {"ltc", "btc"}} {
		from, to := dir[0], dir[1]
		poor := i >= 3 // without the cash to buy first, the sale goes first
		if poor {
			e.x.mu.Lock()
			e.x.cash[e.w.Account] = 0
			e.x.save()
			e.x.mu.Unlock()
		}
		sats := int64(1_000_000)
		if from == "btc" { // (worth far more than the others, and the vaults hold as many coins)
			sats = 100_000
		}
		steps := []string{"offer", "buy", "sell"}
		if poor && !isEVM(to) {
			steps = append(steps, "signature") // the exchange's, once the sale is signed
		}
		for _, step := range steps {
			for _, request := range []bool{true, false} {
				who := restarts[turn%len(restarts)]
				turn++
				what := from + " to " + to + ", " + step + map[bool]string{true: " request", false: " answer"}[request] + " lost, restarted: " + who + map[bool]string{true: ", no cash"}[poor]
				f0, t0, cash, trades := e.agree(from), e.agree(to), e.x.Cash(e.w.Account), len(e.w.hist)
				got := coinsFor(orderCost(sats, e.price(from)), e.price(to))
				switch step {
				case "offer":
					e.line.lose("/v1/swap", 1, request)
					if err := e.w.Swap(from, to, sats); err == nil || isUnfinished(err) {
						t.Fatalf("%s: %v", what, err)
					}
					e.restart(who)
					e.w.Tick()
					if e.agree(from) != f0 || e.agree(to) != t0 || e.x.Cash(e.w.Account) != cash {
						t.Fatalf("%s: something moved", what)
					}
					e.ok(e.w.Swap(from, to, sats))
				case "buy", "sell", "signature":
					path, times := commitPath(to), 2
					if step == "signature" {
						path, times = "/v1/swap/buy", 1
					}
					if step == "sell" {
						if path = commitPath(from); path == commitPath(to) {
							continue // (both Bitcoin and Litecoin: the "buy" case has the same path)
						}
					}
					e.line.lose(path, times, request)
					e.unfinished(e.w.Swap(from, to, sats))
					e.restart(who)
					if e.note(from) == "" || e.note(to) == "" {
						t.Fatalf("%s: the page isn't told", what)
					}
					e.w.Tick()
				}
				if a, b := e.agree(from), e.agree(to); a != f0-sats || b < t0+got-1 || b > t0+got+1 {
					t.Fatalf("%s: shares %s and %s, want %s and %s", what, fmtCoin(a, ""), fmtCoin(b, ""), fmtCoin(f0-sats, ""), fmtCoin(t0+got, ""))
				}
				if d := e.x.Cash(e.w.Account) - cash; d < 0 || d > 2 || poor != (cash < 100) {
					t.Fatalf("%s: cash changed by %s", what, fmtUSD(d))
				}
				if len(e.w.hist) != trades+2 || e.w.swap != nil {
					t.Fatalf("%s: %d trades in the history, want %d (swap left: %v)", what, len(e.w.hist), trades+2, e.w.swap != nil)
				}
			}
		}
	}

	// The buying side's vault closes after the sale: then it was only a sale,
	// and the money is there.
	e.w.notices = nil
	c0, b0 := e.x.Cash(e.w.Account), e.agree("btc")
	e.line.lose(commitPath("btc"), 2, false)
	e.unfinished(e.w.Swap("btc", "ltc", 100_000))
	e.ok(e.w.Exit("ltc"))
	e.mineAll()
	e.w.Tick()
	if e.w.swap != nil || e.said("Only half of the swap") != 1 || e.agree("btc") != b0-100_000 {
		t.Fatalf("a swap whose vault closed after the sale: %+v, notices %+v", e.w.swap, e.w.notices)
	}
	if c := e.x.Cash(e.w.Account); c != c0+orderCost(100_000, e.price("btc")) {
		t.Fatalf("cash %s after %s", fmtUSD(c), fmtUSD(c0))
	}

	// The selling side's vault closes in the middle: then the swap was a
	// purchase with cash, and the wallet says so.
	e.w.notices = nil
	for e.x.Cash(e.w.Account) < 5_000_000 {
		_, err := e.w.AddCash()
		e.ok(err)
	}
	cash, t0 := e.x.Cash(e.w.Account), e.agree(third)
	e.line.lose(commitPath(third), 2, false)
	e.unfinished(e.w.Swap("btc", third, 100_000))
	e.ok(e.w.Exit("btc"))
	e.mineAll()
	e.w.Tick()
	if e.w.swap != nil || e.said("Only half of the swap") != 1 {
		t.Fatalf("a swap whose coin left: %+v, notices %+v", e.w.swap, e.w.notices)
	}
	if e.agree(third) <= t0 || e.x.Cash(e.w.Account) >= cash {
		t.Fatal("the buying side should have counted as a purchase")
	}
}

// TestFinishFills loses the answers around order book fills.
func TestFinishFills(t *testing.T) {
	for _, chain := range []string{"btc", third} {
		t.Run(chain, func(t *testing.T) {
			e := newBookEnv(t, chain)
			askAgain = 10 * time.Millisecond
			line := &badLine{h: e.x.Handler()}
			srv := httptest.NewServer(line)
			t.Cleanup(srv.Close)
			e.bob.base = srv.URL
			e.open(e.alice)
			e.open(e.bob)
			e.mine()
			e.capacity(e.bob)
			e.mine()
			e.cash(e.bob, 5_000_000)
			const sats = 1_000_000
			for i, path := range []string{"/v1/fills/next", commitPath(chain), "/v1/book/place"} {
				for _, request := range []bool{true, false} {
					share, trades := e.share(e.bob), len(e.bob.hist)
					cash := e.x.Cash(e.bob.Account)
					_, err := e.alice.PlaceOrder(chain, "sell", e.price, sats)
					e.ok(err)
					line.lose(path, 2, request)
					id, err := e.bob.PlaceOrder(chain, "buy", e.price, sats)
					if path == "/v1/book/place" {
						if !isUnfinished(err) || id != 0 {
							t.Fatalf("placing with no answer: %d, %v", id, err)
						}
						if request { // it never arrived: said so after a while, and placed again
							e.bob.checkAsked(time.Now())
							if len(e.bob.asked) != 1 {
								t.Fatal("the wallet stopped looking for the order")
							}
							e.bob.checkAsked(time.Now().Add(2 * askedFor * time.Second))
							if len(e.bob.asked) != 0 || !strings.Contains(e.bob.notices[len(e.bob.notices)-1].Text, "wasn't placed") {
								t.Fatalf("a lost order: %+v", e.bob.notices)
							}
							_, err = e.bob.PlaceOrder(chain, "buy", e.price, sats)
							e.ok(err)
						}
					} else if err == nil {
						t.Fatalf("%s lost: no error", path)
					}
					line.lose("", 0, false)
					e.bob.Tick()
					e.bob.Tick()
					e.alice.Tick()
					e.expectShare("bob", e.bob, share+sats)
					if got := e.x.Cash(e.bob.Account); got != cash-orderCost(sats, e.price) {
						t.Fatalf("%s lost: cash %s, want %s", path, fmtUSD(got), fmtUSD(cash-orderCost(sats, e.price)))
					}
					if len(e.bob.hist) != trades+1 || len(e.bob.asked) != 0 {
						t.Fatalf("%s lost: %d trades in the history, want %d", path, len(e.bob.hist), trades+1)
					}
					for _, o := range e.bob.orders {
						if o.Left != 0 {
							t.Fatalf("%s lost: order #%d has %d left", path, o.ID, o.Left)
						}
					}
					var b BookResp
					e.ok(e.bob.call("/v1/book", BookReq{chain, e.bob.Account}, &b))
					if n := len(b.Mine); n > 2*i+3 {
						t.Fatalf("%d orders at the exchange: one was placed twice", n)
					}
				}
			}
		})
	}
}

// TestFinishCapacity loses requests and answers while a vault is opened and
// the exchange adds buying capacity.
// TestCapacityAskedAgain: the exchange forgets a request for buying capacity
// (it was restarted) and gets the same one again.
func TestCapacityAskedAgain(t *testing.T) {
	e := newFinish(t)
	_, err := e.w.AddCash()
	e.ok(err)
	e.ok(e.w.Open("btc", oneCoin))
	e.mineAll()
	e.w.Tick()
	const add = 1_000_000
	e.line.lose("/v1/capacity/commit", 2, true)
	e.unfinished(e.w.Capacity("btc", add))
	first := e.w.chains["btc"].vault.splices[0].tx.TxHash()
	old, err := os.ReadFile(filepath.Join(e.dir, "wallet.json"))
	e.ok(err)
	e.restart("exchange")
	e.w.Tick()

	// The very same transaction again, with another state: not signed.
	number := spliceNumber
	defer func() { spliceNumber = number }()
	same := e.w.chains["btc"].vault.splices[0].tx.LockTime
	spliceNumber = func() uint32 { return same }
	e.refused(e.w.Capacity("btc", add), "the same transaction")
	if n := len(e.w.chains["btc"].vault.splices); n != 1 {
		t.Fatalf("%d splices are signed", n)
	}
	spliceNumber = number

	// Another transaction is fine, also if the answer to it is lost.
	e.line.lose("/v1/capacity/commit", 1, false)
	e.line.skip = 1 // the wallet asks about the first request once more
	e.ok(e.w.Capacity("btc", add))
	if e.w.chains["btc"].vault.spliceTx.TxHash() == first {
		t.Fatal("the same transaction was sent")
	}
	e.mineAll()
	e.w.Tick()
	if share := e.agree("btc"); share != oneCoin-capacityFee(add) {
		t.Fatalf("share %s", fmtCoin(share, ""))
	}
	e.ok(e.w.Order("btc", "buy", 10_000))
	e.agree("btc")

	// A copy of the wallet from between the two requests only knows the first.
	e.ok(os.WriteFile(filepath.Join(e.dir, "wallet.json"), old, 0o600))
	e.restartWallet()
	e.w.Tick()
	e.ok(e.w.Order("btc", "sell", 10_000))
	e.agree("btc")
	e.ok(e.w.Settle("btc"))
}

func TestFinishCapacity(t *testing.T) {
	e := newFinish(t)
	turn := 0
	next := func() string { turn++; return restarts[turn%len(restarts)] }
	// Opening: on Bitcoin nothing is sent without the exchange's answers; on
	// Ethereum the deposit goes to the contract first, so it carries on.
	for _, path := range []string{"/v1/open/keys", "/v1/open/start", "/v1/open/finish"} {
		e.line.lose(path, 1, false)
		if e.w.Open("btc", oneCoin) == nil || e.w.chains["btc"].vault != nil {
			t.Fatalf("%s lost: the vault opened anyway", path)
		}
	}
	e.ok(e.w.Open("btc", oneCoin))
	e.restartWallet()
	for i, path := range []string{"/v1/eth/open", "/v1/eth/commit"} {
		if i == 0 {
			e.ok(e.w.EthOpen(third, oneCoin, false))
		}
		e.line.lose(path, 2, i == 1)
		e.mineAll()
		e.restart([]string{"exchange", "both"}[i])
	}
	e.w.Tick()
	e.agree("btc")
	e.agree(third)

	for _, request := range []bool{true, false} {
		for _, path := range []string{"/v1/capacity", "/v1/capacity/commit", "/v1/capacity/finish"} {
			for _, who := range []string{"", next()} {
				what := path + map[bool]string{true: " request", false: " answer"}[request] + " lost, restarted: " + who
				share, amt := e.agree("btc"), e.w.chains["btc"].vault.gen().vaultAmt
				add := int64(1_000_000)
				e.line.lose(path, map[bool]int{true: 2, false: 1}[path == "/v1/capacity/commit"], request)
				err := e.w.Capacity("btc", add)
				switch path {
				case "/v1/capacity":
					if err == nil || isUnfinished(err) {
						t.Fatalf("%s: %v", what, err)
					}
					e.restart(who)
					e.ok(e.w.Capacity("btc", add))
				case "/v1/capacity/commit":
					if request {
						e.unfinished(err)
					} else {
						e.ok(err) // the wallet sees the splice on the chain
					}
					e.restart(who)
					e.w.Tick()
					if request && (who == "exchange" || who == "both") {
						// The exchange forgot its half: nothing else is signed
						// until capacity is asked for again.
						e.refused(e.w.Order("btc", "sell", 100_000), "didn't go through")
						e.ok(e.w.Capacity("btc", add))
					}
				case "/v1/capacity/finish":
					e.ok(err)
				}
				e.mineAll()
				if path == "/v1/capacity/finish" {
					e.restart(who)
				}
				e.w.Tick()
				if got := e.agree("btc"); got != share-capacityFee(add) {
					t.Fatalf("%s: share %s, want %s", what, fmtCoin(got, ""), fmtCoin(share-capacityFee(add), ""))
				}
				if got := e.w.chains["btc"].vault.gen().vaultAmt; got != amt+add {
					t.Fatalf("%s: the vault holds %s, want %s", what, fmtCoin(got, ""), fmtCoin(amt+add, ""))
				}
				e.ok(e.w.Order("btc", "sell", 10_000))
			}
		}
	}

	for _, request := range []bool{true, false} {
		for _, path := range []string{"/v1/eth/capacity", "/v1/eth/capacity/offer", "/v1/eth/commit"} {
			who := next()
			what := path + map[bool]string{true: " request", false: " answer"}[request] + " lost, restarted: " + who
			share := e.agree(third)
			add := int64(1_000_000)
			e.w.notices = nil
			e.line.lose(path, map[bool]int{true: 2, false: 1}[path == "/v1/eth/commit"], request)
			err := e.w.EthCapacity(third, add)
			never := false
			if path == "/v1/eth/capacity" {
				e.unfinished(err)
				never = request
			} else {
				e.ok(err)
			}
			e.restart(who)
			e.mineAll()
			if who == "" {
				e.restart("wallet")
			}
			e.w.Tick()
			want := share - capacityFee(add)
			if never {
				want = share
				if e.said("isn't being added") != 1 {
					t.Fatalf("%s: the wallet didn't say so: %+v", what, e.w.notices)
				}
			} else if path == "/v1/eth/capacity" && e.said("after all") != 1 {
				t.Fatalf("%s: the wallet didn't say so: %+v", what, e.w.notices)
			}
			if got := e.agree(third); got != want {
				t.Fatalf("%s: share %s, want %s", what, fmtCoin(got, ""), fmtCoin(want, ""))
			}
			e.ok(e.w.EthOrder(third, "sell", 10_000))
		}
	}
}

// TestFinishQuantum: a one-time key signs a lost trade once, and the same
// signature is sent again.
func TestFinishQuantum(t *testing.T) {
	e := newFinish(t)
	e.ok(e.w.EthOpen(third, oneCoin, true))
	e.mineAll()
	e.agree(third)
	for i, request := range []bool{true, false} {
		for _, who := range restarts {
			share, next := e.agree(third), e.w.evm[third].vault.pq.book.next
			e.line.lose("/v1/eth/commit", 2, request)
			e.unfinished(e.w.EthOrder(third, "sell", 100_000))
			e.restart(who)
			e.w.Tick()
			if got := e.agree(third); got != share-100_000 {
				t.Fatalf("round %d, restarted %q: share %s", i, who, fmtCoin(got, ""))
			}
			if got := e.w.evm[third].vault.pq.book.next; got != next+1 {
				t.Fatalf("round %d, restarted %q: %d one-time keys used, want 1", i, who, got-next)
			}
		}
	}
}

// TestFinishExit: an exit with an unfinished trade costs nobody a penalty,
// and the trade counts only if its state is the one that was paid out. With
// the exchange online it publishes the newest state it knows of. Offline, the
// wallet publishes its own if that pays the user more than their deposit.
func TestFinishExit(t *testing.T) {
	const sats = 10_000_000
	for _, how := range []struct {
		name, side       string
		request, offline bool
		counts           bool
	}{
		{"BuyRequestLost", "buy", true, false, false},
		{"BuyAnswerLost", "buy", false, false, true},
		{"BuyRequestLostOffline", "buy", true, true, true},
		{"BuyAnswerLostOffline", "buy", false, true, true},
		{"SellRequestLost", "sell", true, false, false},
		{"SellAnswerLost", "sell", false, false, true},
		{"SellRequestLostOffline", "sell", true, true, false},
	} {
		{
			side, request, offline, counts := how.side, how.request, how.offline, how.counts
			t.Run(how.name, func(t *testing.T) {
				e := newFinish(t)
				e.ready("btc")
				cash, share, trades := e.x.Cash(e.w.Account), e.agree("btc"), len(e.w.hist)
				cost := orderCost(sats, e.price("btc"))
				e.line.lose("/v1/order/commit", 1000, request) // the line stays bad
				e.unfinished(e.w.Order("btc", side, sats))
				if offline {
					e.ok(e.w.Admin("btc", "offline", 0))
				}
				e.ok(e.w.Exit("btc"))
				for i := 0; i < 5; i++ {
					e.mineAll()
				}
				v := e.w.chains["btc"].vault
				xv := e.x.vaults[v.id]
				if side == "sell" && offline {
					// Nobody but the wallet knows of the sale, and it pays the
					// user less than the pay-back after the window would.
					if v.closed != "" || v.wait == nil {
						t.Fatalf("closed %q, waiting %v", v.closed, v.wait != nil)
					}
					e.ok(e.btc.Mine(int(e.btc.cfg.ExitDelay)))
					e.x.Tick()
					e.w.Tick()
					e.ok(e.w.Claim("btc"))
					e.mineAll()
				}
				if v.closed == "" || xv.closed == "" || v.wait != nil || xv.pend != nil {
					t.Fatalf("wallet: %q (waiting %v), exchange: %q (offer %v)", v.closed, v.wait != nil, xv.closed, xv.pend != nil)
				}
				if v.sweepKind != "" || xv.sweepKind != "" {
					t.Fatalf("a penalty: wallet %q, exchange %q", v.sweepKind, xv.sweepKind)
				}
				got, counted := e.x.Cash(e.w.Account)-cash, len(e.w.hist)-trades
				moved := int64(sats)
				if side == "sell" {
					moved, cost = -moved, -cost
				}
				if counts && (got != -cost || counted != 1 || v.latest().UserSats != share+moved) {
					t.Fatalf("it should count: cash %s, %d in the history, share %s, notices %+v", fmtUSD(got), counted, fmtCoin(v.latest().UserSats, ""), e.w.notices)
				}
				if !counts && (got != 0 || counted != 0 || v.latest().UserSats != share || e.said("didn't happen") != 1) {
					t.Fatalf("it shouldn't count: cash %s, %d in the history, share %s, notices %+v", fmtUSD(got), counted, fmtCoin(v.latest().UserSats, ""), e.w.notices)
				}
			})
		}
	}

	// On Ethereum the older state still counts until the exchange signs.
	t.Run("Ethereum", func(t *testing.T) {
		e := newFinish(t)
		e.ready(third)
		cash, trades := e.x.Cash(e.w.Account), len(e.w.hist)
		e.line.lose("/v1/eth/commit", 1000, true)
		e.unfinished(e.w.EthOrder(third, "sell", sats))
		e.ok(e.w.EthExit(third))
		e.mineAll()
		e.ok(e.ee.MineEth(0, 86400))
		e.x.Tick()
		e.w.Tick()
		e.ok(e.w.EthClaim(third))
		e.mineAll()
		if v := e.w.evm[third].vault; v.closed == "" || v.wait != nil {
			t.Fatalf("closed %q, waiting %v", v.closed, v.wait != nil)
		}
		if e.x.Cash(e.w.Account) != cash || len(e.w.hist) != trades || e.said("didn't happen") != 1 {
			t.Fatalf("a sale that never happened: cash %s, %d in the history", fmtUSD(e.x.Cash(e.w.Account)-cash), len(e.w.hist)-trades)
		}
	})
}

// TestFinishDropped: the exchange has already signed the user's copy of an
// offer. A wallet that drops the offer and publishes that copy all the same
// loses its share to the exchange's watchtower; one that publishes it without
// dropping it has made the trade, and pays for it.
func TestFinishDropped(t *testing.T) {
	for _, dropped := range []bool{true, false} {
		t.Run(map[bool]string{true: "Dropped", false: "Kept"}[dropped], func(t *testing.T) {
			e := newFinish(t)
			e.ready("btc")
			cash := e.x.Cash(e.w.Account)
			v := e.w.chains["btc"].vault
			us, uh := newSecret()
			var off StateOffer
			e.ok(call(e.w.base, "/v1/order", OrderReq{v.id, "buy", 10_000_000, uh, 0}, &off))
			st, err := v.def.buildState(v.gen(), off.Index, len(v.gens)-1, off.Label, off.UserSats, off.ExchSats, off.RHash, uh)
			e.ok(err)
			st.exchSigU, st.uSecret = off.ExchSigU, us
			if dropped {
				e.ok(call(e.w.base, "/v1/order/drop", DropReq{"btc", v.id, us}, nil))
			}
			e.restartExchange()
			e.ok(e.w.Exit("btc"))
			e.ok(e.btc.Mine(1))
			e.ok(e.w.chains["btc"].c.send(v.userCopy(v.gen(), st)))
			for i := 0; i < 3; i++ {
				e.ok(e.btc.Mine(1))
				e.x.Tick()
			}
			xv := e.x.vaults[v.id]
			got := cash - e.x.Cash(e.w.Account)
			if dropped && (xv.sweepKind == "" || got != 0) {
				t.Fatalf("a dropped offer was published: sweep %q, cash changed by %s", xv.sweepKind, fmtUSD(got))
			}
			if want := orderCost(10_000_000, e.price("btc")); !dropped && (xv.sweepKind != "" || got != want) {
				t.Fatalf("an unfinished offer was published: sweep %q, paid %s, want %s", xv.sweepKind, fmtUSD(got), fmtUSD(want))
			}
		})
	}
}

// TestFinishTower: a separate watchtower gets a trade's new state before the
// trade is finished. If the wallet then drops the offer, the watchtower mustn't
// be left holding it: publishing it would cost the user their share.
func TestFinishTower(t *testing.T) {
	e := newFinish(t)
	e.ready("btc")
	tw, err := NewTower(map[string]UTXOConfig{"btc": e.btc.cfg}, map[string]string{"btc": e.btc.RPCAddr()})
	e.ok(err)
	tl := &badLine{h: tw.Handler()}
	srv := httptest.NewServer(tl)
	t.Cleanup(srv.Close)
	e.w.UseTower(srv.URL)
	e.ok(e.w.Order("btc", "buy", 20_000_000)) // so the newest state pays more than the deposit
	share := e.agree("btc")
	// The watchtower takes the next state, but its answer is lost.
	tl.lose("/v1/tower/update", 1, false)
	e.refused(e.w.Order("btc", "buy", 10_000_000), "watchtower couldn't be reached")
	held := func() string {
		tw.mu.Lock()
		defer tw.mu.Unlock()
		for _, v := range tw.wallets[e.w.Account].UTXO {
			return v.Gens[len(v.Gens)-1].Latest
		}
		return ""
	}
	v := e.w.chains["btc"].vault
	if e.w.chains["btc"].vault.offered || held() != txHex(v.userCopy(v.gen(), v.latest())) {
		t.Fatal("the watchtower still holds the state of a dropped offer")
	}
	if e.agree("btc") != share {
		t.Fatal("a trade happened without the watchtower")
	}
	// It can't be told: then nothing is dropped, and nothing new is signed.
	tl.lose("/v1/tower/update", 2, false)
	e.refused(e.w.Order("btc", "buy", 10_000_000), "watchtower couldn't be reached")
	if !v.offered || len(e.x.vaults[v.id].dropped) != 1 {
		t.Fatalf("the offer was dropped before the watchtower knew (offered %v, dropped %d)", v.offered, len(e.x.vaults[v.id].dropped))
	}
	tl.lose("/v1/tower/update", 1, true)
	e.refused(e.w.Order("btc", "buy", 10_000_000), "can't be reached")
	e.restartWallet()
	e.ok(e.w.Order("btc", "buy", 10_000_000))
	if got := e.agree("btc"); got != share+10_000_000 {
		t.Fatalf("share %s", fmtCoin(got, ""))
	}
	// The wallet closes and the exchange is gone: the watchtower alone gets
	// the newest state out.
	v = e.w.chains["btc"].vault
	e.ok(e.w.Admin("btc", "offline", 0))
	e.ok(e.w.Exit("btc"))
	for i := 0; i < 3; i++ {
		e.ok(e.btc.Mine(1))
		e.x.Tick()
		tw.Tick()
	}
	if xv := e.x.vaults[v.id]; !e.w.chains["btc"].c.isSeen(v.latest().utx) || xv.sweepKind != "" {
		t.Fatalf("the watchtower didn't publish the newest state (sweep %q)", xv.sweepKind)
	}
}

// TestFinishDeposit: the wallet stops right before it sends a vault's
// deposit, or right after, before it has written that down.
func TestFinishDeposit(t *testing.T) {
	for _, sent := range []bool{false, true} {
		e := newFinish(t)
		had := e.w.Balance("btc")
		file := filepath.Join(e.dir, "wallet.json")
		// A relay in front of the Bitcoin node keeps the wallet's file as it
		// is when the deposit is sent.
		node := &url.URL{Scheme: "http", Host: e.btc.RPCAddr()}
		pass := httputil.NewSingleHostReverseProxy(node)
		var then []byte
		silent := !sent
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			if bytes.Contains(body, []byte("sendrawtransaction")) && (then == nil || silent) {
				if then == nil {
					then, _ = os.ReadFile(file)
				}
				if silent {
					http.Error(w, "stopped", http.StatusServiceUnavailable)
					return
				}
			}
			pass.ServeHTTP(w, r)
		}))
		t.Cleanup(srv.Close)
		e.btcRPC = strings.TrimPrefix(srv.URL, "http://")
		e.restartWallet()
		err := e.w.Open("btc", oneCoin)
		silent = false
		if (err == nil) != sent || isUnfinished(err) == sent || e.w.chains["btc"].vault == nil {
			t.Fatalf("sent %v: %v, vault %v", sent, err, e.w.chains["btc"].vault != nil)
		}
		e.ok(os.WriteFile(file, then, 0o600))
		e.restartWallet()
		if e.w.chains["btc"].vault == nil {
			t.Fatal("the vault wasn't in the file when its deposit was sent")
		}
		e.w.Tick()
		e.mineAll()
		if got := e.agree("btc"); got != oneCoin {
			t.Fatalf("share %s", fmtCoin(got, ""))
		}
		if got := e.w.Balance("btc"); got > had-oneCoin-txFee || got < had-oneCoin-20*txFee {
			t.Fatalf("sent %v: the wallet has %s left of %s", sent, fmtCoin(got, ""), fmtCoin(had, ""))
		}
		e.ok(e.w.Order("btc", "sell", 100_000))
		e.agree("btc")
	}
}
