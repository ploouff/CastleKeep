//go:build !js

package main

// Trades that happen completely or not at all (wallet/finish.go): the wallet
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

	"castlekeep-console/basics"
	"castlekeep-console/door"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
	"castlekeep-console/watchtower"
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
	was := wallet.AskAgain
	wallet.AskAgain = 10 * time.Millisecond
	t.Cleanup(func() { wallet.AskAgain = was })
	e.line = &badLine{h: e.x.Handler()}
	srv := httptest.NewServer(e.line)
	t.Cleanup(srv.Close)
	e.w.Base = srv.URL
	e.x.SaveTo(filepath.Join(e.dir, "exchange.json"))
	e.w.SaveTo(filepath.Join(e.dir, "wallet.json"))
	return e
}

func (e *finishEnv) conns() (map[string]nodes.UTXOConfig, map[string]string) {
	return map[string]nodes.UTXOConfig{"btc": e.btc.Cfg, "ltc": e.ltc.Cfg}, map[string]string{"btc": e.btc.RPCAddr(), "ltc": e.ltc.RPCAddr()}
}

// restartExchange starts it again from its file as it is: what's left after
// it stopped at any moment.
func (e *finishEnv) restartExchange() {
	e.t.Helper()
	x, err := exchange.NewExchange(e.conns())
	e.ok(err)
	x.AttachEVM(third, e.ee.Endpoint(), e.ee.Cfg.DefaultPrice)
	for _, ee := range e.more {
		x.AttachEVM(ee.Info().ID, ee.Endpoint(), ee.Cfg.DefaultPrice)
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
	w, err := wallet.NewWallet(e.w.Base, cfgs, rpc)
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
	w.Tower, w.TowerToken = e.w.Tower, e.w.TowerToken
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
	if nodes.IsEVM(chain) {
		return e.w.Order(chain, side, sats)
	}
	return e.w.Order(chain, side, sats)
}

func (e *finishEnv) price(chain string) int64 {
	p, _, err := e.x.PriceOf(chain)
	e.ok(err)
	return p
}

func (e *finishEnv) unfinished(err error) {
	e.t.Helper()
	if !wallet.IsUnfinished(err) {
		e.t.Fatalf("expected an unfinished step, got %v", err)
	}
}

func (e *finishEnv) note(chain string) string {
	e.w.Mu.Lock()
	defer e.w.Mu.Unlock()
	return e.w.UnfinishedNote(chain)
}

func (e *finishEnv) said(text string) int {
	n := 0
	for _, m := range e.w.NoticeList {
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
	if nodes.IsEVM(chain) {
		v := e.w.EVM[chain].Vault
		xv := e.x.EVM[chain].Vaults[v.Key()]
		wu, wn, xu, xn = v.Latest().UserSats, len(v.States), xv.Latest().UserSats, len(xv.States)
		if v.Wait != nil || xv.Pend != nil || v.ExchFault != "" || v.CapPending {
			e.t.Fatalf("%s: something is left over (wallet wait %v, exchange offer %v, fault %q, capacity %v)", chain, v.Wait != nil, xv.Pend != nil, v.ExchFault, v.CapPending)
		}
	} else {
		v := e.w.Chains[chain].Vault
		xv := e.x.Vaults[v.ID]
		wu, wn, xu, xn = v.Latest().UserSats, len(v.States), xv.Latest().UserSats, len(xv.States)
		if v.Wait != nil || xv.Pend != nil || v.ExchFault != "" || len(v.Splices) > 0 {
			e.t.Fatalf("%s: something is left over (wallet wait %v, exchange offer %v, fault %q, %d splices)", chain, v.Wait != nil, xv.Pend != nil, v.ExchFault, len(v.Splices))
		}
		for i := 0; i < wn-1; i++ {
			if a, b := v.States[i], xv.States[i]; !a.Revoked || a.RSecret == nil || !b.Revoked || b.USecret == nil {
				e.t.Fatalf("%s: state #%d isn't revoked on both sides", chain, i)
			}
		}
	}
	if wu != xu || wn != xn {
		e.t.Fatalf("%s: the wallet is at state #%d with %s, the exchange at #%d with %s", chain, wn-1, basics.FmtCoin(wu, ""), xn-1, basics.FmtCoin(xu, ""))
	}
	if n := e.note(chain); n != "" {
		e.t.Fatalf("%s: still says %q", chain, n)
	}
	return wu
}

func commitPath(chain string) string {
	if nodes.IsEVM(chain) {
		return "/v1/eth/commit"
	}
	return "/v1/order/commit"
}

func offerPath(chain string) string {
	if nodes.IsEVM(chain) {
		return "/v1/eth/order"
	}
	return "/v1/order"
}

// ready opens vaults on the chains, with buying capacity and test cash.
func (e *finishEnv) ready(chains ...string) {
	e.t.Helper()
	for _, c := range chains {
		if nodes.IsEVM(c) {
			e.ok(e.w.EthOpen(c, oneCoin, false))
		} else {
			e.ok(e.w.Open(c, oneCoin))
		}
	}
	e.mineAll()
	for _, c := range chains {
		if nodes.IsEVM(c) {
			e.ok(e.w.Capacity(c, oneCoin))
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
		e.w.NoticeList = nil
		share, cash, trades := e.agree(chain), e.x.Cash(e.w.Account), len(e.w.Hist)
		e.line.lose(commitPath(chain), 1, false)
		e.ok(e.trade(chain, "sell", sats))
		check := func(what string, sold int64, late int) {
			t.Helper()
			if got := e.agree(chain); got != share-sold {
				t.Fatalf("%s %s: share %s, want %s", chain, what, basics.FmtCoin(got, ""), basics.FmtCoin(share-sold, ""))
			}
			if got, want := e.x.Cash(e.w.Account), cash+basics.OrderCost(basics.Abs64(sold), e.price(chain))*sign(sold); got != want {
				t.Fatalf("%s %s: cash %s, want %s", chain, what, basics.FmtUSD(got), basics.FmtUSD(want))
			}
			if len(e.w.Hist) != trades+1 {
				t.Fatalf("%s %s: %d trades in the history, want %d", chain, what, len(e.w.Hist), trades+1)
			}
			if n := e.said("Your trade is finished"); n != late {
				t.Fatalf("%s %s: %d messages that it finished, want %d", chain, what, n, late)
			}
		}
		check("one lost answer", sats, 0)
		// A lost offer is dropped, and its trade never happened.
		for _, request := range []bool{true, false} {
			e.line.lose(offerPath(chain), 1, request)
			if err := e.trade(chain, "sell", sats); err == nil || wallet.IsUnfinished(err) {
				t.Fatalf("a lost offer: %v", err)
			}
			e.w.Tick() // drops it
			check("lost offer", sats, 0)
		}

		side := "buy"
		for _, request := range []bool{true, false} {
			for _, who := range restarts {
				what := side + ", " + map[bool]string{true: "request", false: "answer"}[request] + " lost, restarted: " + who
				share, cash, trades = e.agree(chain), e.x.Cash(e.w.Account), len(e.w.Hist)
				e.w.NoticeList = nil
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
				// (A wallet that was restarted looks first: wallet/catchup.go.)
				e.line.lose(commitPath(chain)+" /v1/vault/look", 1, true)
				if err := e.trade(chain, "sell", sats); !wallet.IsUnfinished(err) {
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
		e.x.CountHook = func() { panic("a test problem while counting") }
		share, cash := e.agree(chain), e.x.Cash(e.w.Account)
		e.ok(e.trade(chain, "sell", sats))
		if e.agree(chain) != share-sats || e.x.Cash(e.w.Account) != cash+basics.OrderCost(sats, e.price(chain)) {
			t.Fatalf("%s: a problem while counting changed the trade", chain)
		}
		e.x.CountHook = nil
	}

	// Cash for a trade that isn't finished is set aside, also after a restart.
	v := e.w.EVM[third].Vault
	var off talk.EthStateOffer
	e.ok(door.Call(e.w.Base, "/v1/eth/order", talk.EthOrderReq{VaultID: v.Key(), Side: "buy", Sats: oneCoin / 2, Chain: third, Fee: 0}, &off))
	cost := basics.OrderCost(oneCoin/2, e.price(third))
	most := basics.CoinsFor(e.x.Cash(e.w.Account)-cost/2, e.price("btc")) // all the cash but half of what's set aside
	e.refused(e.w.Order("btc", "buy", most), "set aside")
	e.restartExchange()
	e.refused(e.w.Order("btc", "buy", most), "set aside")
	e.ok(door.Call(e.w.Base, "/v1/order/drop", talk.DropReq{Chain: third, VaultID: v.Key(), USecret: nil}, nil))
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
			e.x.Mu.Lock()
			e.x.CashOf[e.w.Account] = 0
			e.x.Save()
			e.x.Mu.Unlock()
		}
		sats := int64(1_000_000)
		if from == "btc" { // (worth far more than the others, and the vaults hold as many coins)
			sats = 100_000
		}
		steps := []string{"offer", "buy", "sell"}
		if poor && !nodes.IsEVM(to) {
			steps = append(steps, "signature") // the exchange's, once the sale is signed
		}
		for _, step := range steps {
			for _, request := range []bool{true, false} {
				who := restarts[turn%len(restarts)]
				turn++
				what := from + " to " + to + ", " + step + map[bool]string{true: " request", false: " answer"}[request] + " lost, restarted: " + who + map[bool]string{true: ", no cash"}[poor]
				f0, t0, cash, trades := e.agree(from), e.agree(to), e.x.Cash(e.w.Account), len(e.w.Hist)
				got := basics.CoinsFor(basics.OrderCost(sats, e.price(from)), e.price(to))
				switch step {
				case "offer":
					e.line.lose("/v1/swap", 1, request)
					if err := e.w.Swap(from, to, sats); err == nil || wallet.IsUnfinished(err) {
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
					t.Fatalf("%s: shares %s and %s, want %s and %s", what, basics.FmtCoin(a, ""), basics.FmtCoin(b, ""), basics.FmtCoin(f0-sats, ""), basics.FmtCoin(t0+got, ""))
				}
				if d := e.x.Cash(e.w.Account) - cash; d < 0 || d > 2 || poor != (cash < 100) {
					t.Fatalf("%s: cash changed by %s", what, basics.FmtUSD(d))
				}
				if len(e.w.Hist) != trades+2 || e.w.SwapOpen != nil {
					t.Fatalf("%s: %d trades in the history, want %d (swap left: %v)", what, len(e.w.Hist), trades+2, e.w.SwapOpen != nil)
				}
			}
		}
	}

	// The buying side's vault closes after the sale: then it was only a sale,
	// and the money is there.
	e.w.NoticeList = nil
	c0, b0 := e.x.Cash(e.w.Account), e.agree("btc")
	e.line.lose(commitPath("btc"), 2, false)
	e.unfinished(e.w.Swap("btc", "ltc", 100_000))
	e.ok(e.w.Exit("ltc"))
	e.mineAll()
	e.w.Tick()
	if e.w.SwapOpen != nil || e.said("Only half of the swap") != 1 || e.agree("btc") != b0-100_000 {
		t.Fatalf("a swap whose vault closed after the sale: %+v, notices %+v", e.w.SwapOpen, e.w.NoticeList)
	}
	if c := e.x.Cash(e.w.Account); c != c0+basics.OrderCost(100_000, e.price("btc")) {
		t.Fatalf("cash %s after %s", basics.FmtUSD(c), basics.FmtUSD(c0))
	}

	// The selling side's vault closes in the middle: then the swap was a
	// purchase with cash, and the wallet says so.
	e.w.NoticeList = nil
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
	if e.w.SwapOpen != nil || e.said("Only half of the swap") != 1 {
		t.Fatalf("a swap whose coin left: %+v, notices %+v", e.w.SwapOpen, e.w.NoticeList)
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
			wallet.AskAgain = 10 * time.Millisecond
			line := &badLine{h: e.x.Handler()}
			srv := httptest.NewServer(line)
			t.Cleanup(srv.Close)
			e.bob.Base = srv.URL
			e.open(e.alice)
			e.open(e.bob)
			e.mine()
			e.capacity(e.bob)
			e.mine()
			e.cash(e.bob, 5_000_000)
			const sats = 1_000_000
			for i, path := range []string{"/v1/fills/next", commitPath(chain), "/v1/book/place"} {
				for _, request := range []bool{true, false} {
					share, trades := e.share(e.bob), len(e.bob.Hist)
					cash := e.x.Cash(e.bob.Account)
					_, err := e.alice.PlaceOrder(chain, "sell", e.price, sats)
					e.ok(err)
					line.lose(path, 2, request)
					id, err := e.bob.PlaceOrder(chain, "buy", e.price, sats)
					if path == "/v1/book/place" {
						if !wallet.IsUnfinished(err) || id != 0 {
							t.Fatalf("placing with no answer: %d, %v", id, err)
						}
						if request { // it never arrived: said so after a while, and placed again
							e.bob.CheckAsked(time.Now())
							if len(e.bob.Asked) != 1 {
								t.Fatal("the wallet stopped looking for the order")
							}
							e.bob.CheckAsked(time.Now().Add(2 * wallet.AskedFor * time.Second))
							if len(e.bob.Asked) != 0 || !strings.Contains(e.bob.NoticeList[len(e.bob.NoticeList)-1].Text, "wasn't placed") {
								t.Fatalf("a lost order: %+v", e.bob.NoticeList)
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
					if got := e.x.Cash(e.bob.Account); got != cash-basics.OrderCost(sats, e.price) {
						t.Fatalf("%s lost: cash %s, want %s", path, basics.FmtUSD(got), basics.FmtUSD(cash-basics.OrderCost(sats, e.price)))
					}
					if len(e.bob.Hist) != trades+1 || len(e.bob.Asked) != 0 {
						t.Fatalf("%s lost: %d trades in the history, want %d", path, len(e.bob.Hist), trades+1)
					}
					for _, o := range e.bob.Placed {
						if o.Left != 0 {
							t.Fatalf("%s lost: order #%d has %d left", path, o.ID, o.Left)
						}
					}
					var b talk.BookResp
					e.ok(e.bob.Call("/v1/book", talk.BookReq{Chain: chain, Account: e.bob.Account}, &b))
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
	first := e.w.Chains["btc"].Vault.Splices[0].Tx.TxHash()
	old, err := os.ReadFile(filepath.Join(e.dir, "wallet.json"))
	e.ok(err)
	e.restart("exchange")
	e.w.Tick()

	// The very same transaction again, with another state: not signed.
	number := rules.SpliceNumber
	defer func() { rules.SpliceNumber = number }()
	same := e.w.Chains["btc"].Vault.Splices[0].Tx.LockTime
	rules.SpliceNumber = func() uint32 { return same }
	e.refused(e.w.Capacity("btc", add), "the same transaction")
	if n := len(e.w.Chains["btc"].Vault.Splices); n != 1 {
		t.Fatalf("%d splices are signed", n)
	}
	rules.SpliceNumber = number

	// Another transaction is fine, also if the answer to it is lost.
	e.line.lose("/v1/capacity/commit", 1, false)
	e.line.skip = 1 // the wallet asks about the first request once more
	e.ok(e.w.Capacity("btc", add))
	if e.w.Chains["btc"].Vault.SpliceTx.TxHash() == first {
		t.Fatal("the same transaction was sent")
	}
	e.mineAll()
	e.w.Tick()
	if share := e.agree("btc"); share != oneCoin-rules.CapacityFee(add) {
		t.Fatalf("share %s", basics.FmtCoin(share, ""))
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
		if e.w.Open("btc", oneCoin) == nil || e.w.Chains["btc"].Vault != nil {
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
				share, amt := e.agree("btc"), e.w.Chains["btc"].Vault.Gen().VaultAmt
				add := int64(1_000_000)
				e.line.lose(path, map[bool]int{true: 2, false: 1}[path == "/v1/capacity/commit"], request)
				err := e.w.Capacity("btc", add)
				switch path {
				case "/v1/capacity":
					if err == nil || wallet.IsUnfinished(err) {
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
				if got := e.agree("btc"); got != share-rules.CapacityFee(add) {
					t.Fatalf("%s: share %s, want %s", what, basics.FmtCoin(got, ""), basics.FmtCoin(share-rules.CapacityFee(add), ""))
				}
				if got := e.w.Chains["btc"].Vault.Gen().VaultAmt; got != amt+add {
					t.Fatalf("%s: the vault holds %s, want %s", what, basics.FmtCoin(got, ""), basics.FmtCoin(amt+add, ""))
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
			e.w.NoticeList = nil
			e.line.lose(path, map[bool]int{true: 2, false: 1}[path == "/v1/eth/commit"], request)
			err := e.w.Capacity(third, add)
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
			want := share - rules.CapacityFee(add)
			if never {
				want = share
				if e.said("isn't being added") != 1 {
					t.Fatalf("%s: the wallet didn't say so: %+v", what, e.w.NoticeList)
				}
			} else if path == "/v1/eth/capacity" && e.said("after all") != 1 {
				t.Fatalf("%s: the wallet didn't say so: %+v", what, e.w.NoticeList)
			}
			if got := e.agree(third); got != want {
				t.Fatalf("%s: share %s, want %s", what, basics.FmtCoin(got, ""), basics.FmtCoin(want, ""))
			}
			e.ok(e.w.Order(third, "sell", 10_000))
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
			share, next := e.agree(third), e.w.EVM[third].Vault.PQ.Book.Next
			e.line.lose("/v1/eth/commit", 2, request)
			e.unfinished(e.w.Order(third, "sell", 100_000))
			e.restart(who)
			e.w.Tick()
			if got := e.agree(third); got != share-100_000 {
				t.Fatalf("round %d, restarted %q: share %s", i, who, basics.FmtCoin(got, ""))
			}
			if got := e.w.EVM[third].Vault.PQ.Book.Next; got != next+1 {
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
				cash, share, trades := e.x.Cash(e.w.Account), e.agree("btc"), len(e.w.Hist)
				cost := basics.OrderCost(sats, e.price("btc"))
				e.line.lose("/v1/order/commit", 1000, request) // the line stays bad
				e.unfinished(e.w.Order("btc", side, sats))
				if offline {
					e.ok(e.w.Admin("btc", "offline", 0))
				}
				e.ok(e.w.Exit("btc"))
				for i := 0; i < 5; i++ {
					e.mineAll()
				}
				v := e.w.Chains["btc"].Vault
				xv := e.x.Vaults[v.ID]
				if side == "sell" && offline {
					// Nobody but the wallet knows of the sale, and it pays the
					// user less than the pay-back after the window would.
					if v.Closed != "" || v.Wait == nil {
						t.Fatalf("closed %q, waiting %v", v.Closed, v.Wait != nil)
					}
					e.ok(e.btc.Mine(int(e.btc.Cfg.ExitDelay)))
					e.x.Tick()
					e.w.Tick()
					e.ok(e.w.Claim("btc"))
					e.mineAll()
				}
				if v.Closed == "" || xv.Closed == "" || v.Wait != nil || xv.Pend != nil {
					t.Fatalf("wallet: %q (waiting %v), exchange: %q (offer %v)", v.Closed, v.Wait != nil, xv.Closed, xv.Pend != nil)
				}
				if v.SweepKind != "" || xv.SweepKind != "" {
					t.Fatalf("a penalty: wallet %q, exchange %q", v.SweepKind, xv.SweepKind)
				}
				got, counted := e.x.Cash(e.w.Account)-cash, len(e.w.Hist)-trades
				moved := int64(sats)
				if side == "sell" {
					moved, cost = -moved, -cost
				}
				if counts && (got != -cost || counted != 1 || v.Latest().UserSats != share+moved) {
					t.Fatalf("it should count: cash %s, %d in the history, share %s, notices %+v", basics.FmtUSD(got), counted, basics.FmtCoin(v.Latest().UserSats, ""), e.w.NoticeList)
				}
				if !counts && (got != 0 || counted != 0 || v.Latest().UserSats != share || e.said("didn't happen") != 1) {
					t.Fatalf("it shouldn't count: cash %s, %d in the history, share %s, notices %+v", basics.FmtUSD(got), counted, basics.FmtCoin(v.Latest().UserSats, ""), e.w.NoticeList)
				}
			})
		}
	}

	// On Ethereum the older state still counts until the exchange signs.
	t.Run("Ethereum", func(t *testing.T) {
		e := newFinish(t)
		e.ready(third)
		cash, trades := e.x.Cash(e.w.Account), len(e.w.Hist)
		e.line.lose("/v1/eth/commit", 1000, true)
		e.unfinished(e.w.Order(third, "sell", sats))
		e.ok(e.w.Exit(third))
		e.mineAll()
		e.ok(e.ee.MineEth(0, 86400))
		e.x.Tick()
		e.w.Tick()
		e.ok(e.w.Claim(third))
		e.mineAll()
		if v := e.w.EVM[third].Vault; v.Closed == "" || v.Wait != nil {
			t.Fatalf("closed %q, waiting %v", v.Closed, v.Wait != nil)
		}
		if e.x.Cash(e.w.Account) != cash || len(e.w.Hist) != trades || e.said("didn't happen") != 1 {
			t.Fatalf("a sale that never happened: cash %s, %d in the history", basics.FmtUSD(e.x.Cash(e.w.Account)-cash), len(e.w.Hist)-trades)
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
			v := e.w.Chains["btc"].Vault
			us, uh := rules.NewSecret()
			var off talk.StateOffer
			e.ok(door.Call(e.w.Base, "/v1/order", talk.OrderReq{VaultID: v.ID, Side: "buy", Sats: 10_000_000, UHash: uh, Fee: 0}, &off))
			st, err := v.Def.BuildState(v.Gen(), off.Index, len(v.Gens)-1, off.Label, off.UserSats, off.ExchSats, off.RHash, uh)
			e.ok(err)
			st.ExchSigU, st.USecret = off.ExchSigU, us
			if dropped {
				e.ok(door.Call(e.w.Base, "/v1/order/drop", talk.DropReq{Chain: "btc", VaultID: v.ID, USecret: us}, nil))
			}
			e.restartExchange()
			e.ok(e.w.Exit("btc"))
			e.ok(e.btc.Mine(1))
			e.ok(e.w.Chains["btc"].C.Send(v.UserCopy(v.Gen(), st)))
			for i := 0; i < 3; i++ {
				e.ok(e.btc.Mine(1))
				e.x.Tick()
			}
			xv := e.x.Vaults[v.ID]
			got := cash - e.x.Cash(e.w.Account)
			if dropped && (xv.SweepKind == "" || got != 0) {
				t.Fatalf("a dropped offer was published: sweep %q, cash changed by %s", xv.SweepKind, basics.FmtUSD(got))
			}
			if want := basics.OrderCost(10_000_000, e.price("btc")); !dropped && (xv.SweepKind != "" || got != want) {
				t.Fatalf("an unfinished offer was published: sweep %q, paid %s, want %s", xv.SweepKind, basics.FmtUSD(got), basics.FmtUSD(want))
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
	tw, err := watchtower.NewTower(map[string]nodes.UTXOConfig{"btc": e.btc.Cfg}, map[string]string{"btc": e.btc.RPCAddr()})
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
		tw.Mu.Lock()
		defer tw.Mu.Unlock()
		for _, v := range tw.Wallets[e.w.Account].UTXO {
			return v.Gens[len(v.Gens)-1].Latest
		}
		return ""
	}
	v := e.w.Chains["btc"].Vault
	if e.w.Chains["btc"].Vault.Offered || held() != nodes.TxHex(v.UserCopy(v.Gen(), v.Latest())) {
		t.Fatal("the watchtower still holds the state of a dropped offer")
	}
	if e.agree("btc") != share {
		t.Fatal("a trade happened without the watchtower")
	}
	// It can't be told: then nothing is dropped, and nothing new is signed.
	tl.lose("/v1/tower/update", 2, false)
	e.refused(e.w.Order("btc", "buy", 10_000_000), "watchtower couldn't be reached")
	if !v.Offered || len(e.x.Vaults[v.ID].Dropped) != 1 {
		t.Fatalf("the offer was dropped before the watchtower knew (offered %v, dropped %d)", v.Offered, len(e.x.Vaults[v.ID].Dropped))
	}
	tl.lose("/v1/tower/update", 1, true)
	e.refused(e.w.Order("btc", "buy", 10_000_000), "can't be reached")
	e.restartWallet()
	e.ok(e.w.Order("btc", "buy", 10_000_000))
	if got := e.agree("btc"); got != share+10_000_000 {
		t.Fatalf("share %s", basics.FmtCoin(got, ""))
	}
	// The wallet closes and the exchange is gone: the watchtower alone gets
	// the newest state out.
	v = e.w.Chains["btc"].Vault
	e.ok(e.w.Admin("btc", "offline", 0))
	e.ok(e.w.Exit("btc"))
	for i := 0; i < 3; i++ {
		e.ok(e.btc.Mine(1))
		e.x.Tick()
		tw.Tick()
	}
	if xv := e.x.Vaults[v.ID]; !e.w.Chains["btc"].C.IsSeen(v.Latest().Utx) || xv.SweepKind != "" {
		t.Fatalf("the watchtower didn't publish the newest state (sweep %q)", xv.SweepKind)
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
		if (err == nil) != sent || wallet.IsUnfinished(err) == sent || e.w.Chains["btc"].Vault == nil {
			t.Fatalf("sent %v: %v, vault %v", sent, err, e.w.Chains["btc"].Vault != nil)
		}
		e.ok(os.WriteFile(file, then, 0o600))
		e.restartWallet()
		if e.w.Chains["btc"].Vault == nil {
			t.Fatal("the vault wasn't in the file when its deposit was sent")
		}
		e.w.Tick()
		e.mineAll()
		if got := e.agree("btc"); got != oneCoin {
			t.Fatalf("share %s", basics.FmtCoin(got, ""))
		}
		if got := e.w.Balance("btc"); got > had-oneCoin-nodes.TxFee || got < had-oneCoin-20*nodes.TxFee {
			t.Fatalf("sent %v: the wallet has %s left of %s", sent, basics.FmtCoin(got, ""), basics.FmtCoin(had, ""))
		}
		e.ok(e.w.Order("btc", "sell", 100_000))
		e.agree("btc")
	}
}
