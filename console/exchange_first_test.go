//go:build !js

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/btcsuite/btcd/wire"
)

// newcomer swaps the test's wallet for a new one that holds no coins.
func (e *finishEnv) newcomer(cash int) {
	e.t.Helper()
	cfgs, rpc := e.conns()
	w, err := NewWallet(e.w.base, cfgs, rpc)
	e.ok(err)
	w.AttachEVM(third, e.ee.Endpoint())
	path := filepath.Join(e.dir, "wallet.json")
	os.Remove(path)
	w.SaveTo(path)
	e.w = w
	for i := 0; i < cash; i++ {
		e.cash()
	}
}

// without is an exchange that doesn't know the paths starting with prefix.
func without(h http.Handler, prefix string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, prefix) {
			http.NotFound(w, r)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// inPurse is what the wallet holds outside its vault, in blocks or not.
func (e *finishEnv) inPurse(chain string) (n int64) {
	e.w.mu.Lock()
	defer e.w.mu.Unlock()
	if we := e.w.evm[chain]; we != nil {
		return we.c.coins(we.addr)
	}
	wc := e.w.chains[chain]
	for _, u := range wc.coins {
		if wc.live(u) {
			n += u.amt
		}
	}
	return
}

// paidFirst checks a finished buy's money: the coins cost what the quote said
// and the first coins no more than agreed, and the history has both.
func (e *finishEnv) paidFirst(what, chain string, q BuyQuote, cash int64) *wBuy {
	e.t.Helper()
	b := e.buyNow(chain)
	if b == nil || !b.OK || !b.FirstGot || b.FirstAsked || b.FirstCents <= 0 || b.FirstCents > b.FirstMost {
		e.t.Fatalf("%s: %+v", what, b)
	}
	if got := cash - e.x.Cash(e.w.Account); got != q.Cost+b.FirstCents {
		e.t.Fatalf("%s: paid %d cents, want %d and %d for the first coins", what, got, q.Cost, b.FirstCents)
	}
	return b
}

// TestFirstCoins: a wallet with cash and no coins at all buys in one step.
func TestFirstCoins(t *testing.T)       { firstCoins(t, []string{"btc", "ltc", "eth"}) }
func TestFirstCoinsSolana(t *testing.T) { onSolana(t); firstCoins(t, []string{solID}) }

func firstCoins(t *testing.T, chains []string) {
	buyAtOnce(t)
	e := newFinish(t)
	e.newcomer(8)
	for _, chain := range chains {
		if n := e.inPurse(chain); n != 0 {
			t.Fatalf("%s: the new wallet has %d", chain, n)
		}
		const sats = 10_000_000
		cash := e.x.Cash(e.w.Account)
		e.w.reads.sent("")
		q, err := e.w.BuyQuote(BuyReq{Chain: chain, Sats: sats})
		e.ok(err)
		// It's a fair price: the coins' worth and the network's fee, nothing on top.
		fee, err := e.x.firstFee(chain)
		e.ok(err)
		if q.First < q.Lock || q.FirstCents < orderCost(q.First, q.Price) || q.FirstCents > orderCost(q.First+fee, q.Price)+1 || q.Blocks != 3 || q.FirstTicker == "" {
			t.Fatalf("%s: %+v (fee %d)", chain, q, fee)
		}
		say, err := e.w.Buy(chain, sats, 0)
		e.ok(err)
		if !strings.Contains(say, "the exchange sent your first") {
			t.Fatalf("%s: said %q", chain, say)
		}
		e.w.mu.Lock()
		v := e.w.buyView(chain)
		e.w.mu.Unlock()
		if len(v.Steps) != 4 || !strings.HasPrefix(v.Steps[0].Text, "Get ") || v.Steps[0].State != "now" || !v.Block {
			t.Fatalf("%s: the page shows %+v", chain, v)
		}
		e.until(chain, 5)
		b := e.paidFirst(chain, chain, q, cash)
		if got, want := e.agree(chain), q.Lock-q.Fee+sats; got != want {
			t.Fatalf("%s: share %d, want %d", chain, got, want)
		}
		// The history counts them as bought, and what wasn't needed is the wallet's.
		n, bought := 0, int64(0)
		for _, h := range e.w.hist {
			if h.Chain == chain && h.Kind == "buy" {
				n, bought = n+1, bought+h.Sats
			}
		}
		if n != 2 || bought != sats+b.First {
			t.Fatalf("%s: %d buys of %d in the history", chain, n, bought)
		}
		if left := e.inPurse(chain); left < 0 || left > b.First-q.Lock {
			t.Fatalf("%s: %d left of %d after a deposit of %d", chain, left, b.First, q.Lock)
		}
		if !isEVM(chain) { // coins that were spent don't count as the wallet's
			e.w.mu.Lock()
			r, err := e.w.buyRoom(chain, 0)
			e.w.mu.Unlock()
			if e.ok(err); r.have+r.soon != e.inPurse(chain) {
				t.Fatalf("%s: counted %d and %d, the wallet has %d", chain, r.have, r.soon, e.inPurse(chain))
			}
		}
		// Now there's a vault, so there's nothing to send first.
		_, err = e.w.StopBuy(chain)
		e.ok(err)
		e.w.reads.sent("")
		if q, err := e.w.BuyQuote(BuyReq{Chain: chain, Sats: sats}); err != nil || q.First != 0 {
			t.Fatalf("%s: again: %+v, %v", chain, q, err)
		}
		_, err = e.x.first(FirstReq{Account: e.w.Account, Chain: chain, Ref: newToken()[:24], Sats: 100_000, MaxCents: 1 << 40})
		e.refused(err, "you have one")
		// And out: the coins come back to the wallet.
		if isEVM(chain) {
			e.ok(e.w.EthSettle(chain))
		} else {
			e.ok(e.w.Settle(chain))
		}
		e.mineAll()
		e.mineAll()
		if got := e.inPurse(chain); got < sats {
			t.Fatalf("%s: %d after settling", chain, got)
		}
	}
	e.agreeCash()
}

// TestFirstCoinsInterrupted: the request or the answer gets lost and programs
// start again. The coins are paid for once and sent once.
func TestFirstCoinsInterrupted(t *testing.T) {
	buyAtOnce(t)
	e := newFinish(t)
	const sats = 2_000_000
	for _, chain := range []string{"btc", "eth"} {
		for _, request := range []bool{true, false} {
			for _, who := range restarts {
				what := chain + map[bool]string{true: " request", false: " answer"}[request] + " lost, restarted: " + who
				e.newcomer(2)
				cash := e.x.Cash(e.w.Account)
				q, err := e.w.BuyQuote(BuyReq{Chain: chain, Sats: sats})
				e.ok(err)
				lost, gave := e.line.lost, len(e.x.firsts)
				e.line.lose("/v1/first", 2, request)
				_, err = e.w.Buy(chain, sats, q.Most)
				e.unfinished(err)
				if _, err := e.w.StopBuy(chain); err == nil {
					t.Fatalf("%s: stopped while it wasn't known whether they're paid for", what)
				}
				e.restart(who)
				e.until(chain, 12)
				if e.line.lost == lost || len(e.x.firsts) != gave+1 {
					t.Fatalf("%s: %d lost, %d payments", what, e.line.lost-lost, len(e.x.firsts)-gave)
				}
				e.line.lose("", 0, false)
				e.paidFirst(what, chain, q, cash)
				if got, want := e.agree(chain), q.Lock-q.Fee+sats; got != want {
					t.Fatalf("%s: share %d, want %d", what, got, want)
				}
			}
		}
	}
}

// TestFirstCoinsRefused: what the exchange says no to, and what the wallet
// says when it can't have them.
func TestFirstCoinsRefused(t *testing.T) {
	buyAtOnce(t)
	e := newFinish(t)
	const sats = 1_000_000
	give := []byte(nil)
	ask := func(chain string, n, most int64, ref string) error {
		to := ""
		if chain == "eth" {
			to = e.w.evm["eth"].addr
		} else if chain != "nope" {
			give = e.w.WalletScript(chain)
		}
		_, err := e.x.first(FirstReq{Account: e.w.Account, Chain: chain, Ref: ref, Sats: n, MaxCents: most, Script: give, Addr: to})
		return err
	}
	ref := func() string { return newToken()[:24] }

	// No cash: it says what it takes, and nothing moves.
	e.newcomer(0)
	q, err := e.w.BuyQuote(BuyReq{Chain: "eth", Sats: sats})
	e.refused(err, "")
	if !q.NeedCash {
		t.Fatalf("no cash: %+v, %v", q, err)
	}
	e.refused(ask("eth", 1_000_000, 1<<40, ref()), "of cash free")

	// Enough for the coins, not for the first ones as well.
	e.w.reads.sent("")
	e.setCash(orderCost(sats, e.price("eth")+e.price("eth")/100) + 10)
	q, err = e.w.BuyQuote(BuyReq{Chain: "eth", Sats: sats})
	e.refused(err, "for the first")
	if !q.NeedCash || q.Can >= sats {
		t.Fatalf("too little cash: %+v", q)
	}
	// "Max" leaves enough for them.
	e.setCash(10_000)
	e.w.reads.sent("")
	q, _ = e.w.BuyQuote(BuyReq{Chain: "eth", Sats: 1})
	e.w.reads.sent("")
	if q, err = e.w.BuyQuote(BuyReq{Chain: "eth", Sats: q.Can}); err != nil || q.First == 0 || q.CostMost+q.FirstCents > 10_000 || q.CostMost < 7_000 {
		t.Fatalf("the most for $100: %+v, %v", q, err)
	}

	// Orders set cash aside, and it isn't used for this.
	e.setCash(1 << 40)
	cash := e.x.Cash(e.w.Account)
	e.refused(ask("eth", firstMost+1, 1<<40, ref()), "between")
	for _, chain := range []string{"btc", "eth"} { // (no fee is taken for them, so only as many as a vault can need)
		top := firstTop(e.price(chain))
		if worth := orderCost(top, e.price(chain)); worth > firstWorth || top < 10*firstLeast || chain == "btc" && worth < firstWorth*9/10 {
			t.Fatalf("up to %s of first %s", fmtCash(worth), chain)
		}
		e.refused(ask(chain, top+1, 1<<40, ref()), "between")
	}
	e.refused(ask("btc", 0, 1<<40, ref()), "between")
	e.refused(ask("btc", -5, 1<<40, ref()), "between")
	e.refused(ask("nope", 100_000, 1<<40, ref()), "Unknown chain")
	e.refused(ask("btc", 100_000, 1<<40, "1"), "number of its own")
	e.refused(ask("btc", 100_000, 5, ref()), "more than the $0.05 it was")
	e.x.chains["btc"].mode = "offline"
	e.refused(ask("btc", 100_000, 1<<40, ref()), "offline")
	e.w.reads.sent("")
	e.x.chains["btc"].mode = "honest"
	if got := e.x.Cash(e.w.Account); got != cash || len(e.x.firsts) != 0 {
		t.Fatalf("refusals cost %d and left %d payments", cash-got, len(e.x.firsts))
	}

	// The same request twice is one payment; a few a day are the most.
	one := ref()
	e.ok(ask("btc", 100_000, 1<<40, one))
	e.ok(ask("btc", 100_000, 1<<40, one))
	if len(e.x.firsts) != 1 || cash-e.x.Cash(e.w.Account) != e.x.firsts[0].Cents {
		t.Fatalf("asked twice: %+v, paid %d", e.x.firsts, cash-e.x.Cash(e.w.Account))
	}
	for i := 1; i < firstPerDay; i++ {
		e.mineAll()
		e.ok(ask("btc", 100_000, 1<<40, ref()))
	}
	e.refused(ask("btc", 100_000, 1<<40, ref()), "times today")

	// The exchange's own wallet is empty: nothing is taken.
	e.newcomer(1)
	cash = e.x.Cash(e.w.Account)
	coins := e.x.chains["ltc"].coins
	e.x.chains["ltc"].coins = nil
	e.refused(ask("ltc", 100_000, 1<<40, ref()), "for first coins right now")
	e.x.chains["ltc"].coins = coins
	if got := e.x.Cash(e.w.Account); got != cash {
		t.Fatalf("an empty exchange took %d", cash-got)
	}
	e.agreeCash()

	// A request from somebody else's wallet, on a shared exchange.
	if err := e.x.authorize(e.w.Account, FirstReq{Account: "somebody"}); err == nil {
		t.Fatal("signed for another account's cash")
	}
	e.ok(e.x.authorize(e.w.Account, FirstReq{Account: e.w.Account}))
}

// TestFirstCoinsStops: stopped in the middle, the coins are the wallet's; and a
// swap pays for them from the cash.
func TestFirstCoinsStops(t *testing.T) {
	buyAtOnce(t)
	e := newFinish(t)
	e.newcomer(4)
	const sats = 1_000_000
	_, err := e.w.Buy("eth", sats, 0)
	e.ok(err)
	b := e.buyNow("eth")
	say, err := e.w.StopBuy("eth")
	e.ok(err)
	if !strings.Contains(say, "haven't reached your wallet yet") {
		t.Fatalf("stopped before a block: %q", say)
	}
	e.mineAll()
	if got := e.inPurse("eth"); got != b.First {
		t.Fatalf("the wallet has %d of %d", got, b.First)
	}
	// They're enough for the next try.
	e.w.reads.sent("")
	q, err := e.w.BuyQuote(BuyReq{Chain: "eth", Sats: sats})
	e.ok(err)
	if q.First != 0 || q.Lock == 0 {
		t.Fatalf("the second try: %+v", q)
	}

	// Too long: it ends, and says where they are.
	_, err = e.w.Buy("ltc", sats, 0)
	e.ok(err)
	e.w.mu.Lock()
	e.w.buys["ltc"].Until = time.Now().Unix() - 1
	e.w.mu.Unlock()
	e.w.Tick()
	if b := e.buyNow("ltc"); b.End == "" || b.OK || !strings.Contains(b.End, "you paid") {
		t.Fatalf("after a day: %+v", b)
	}
	_, err = e.w.StopBuy("ltc")
	e.ok(err)
	e.mineAll()

	// A swap into a coin the wallet has none of.
	_, err = e.w.Buy("eth", 5_000_000, 0)
	e.ok(err)
	e.until("eth", 6)
	_, err = e.w.StopBuy("eth")
	e.ok(err)
	e.w.reads.sent("")
	cash := e.x.Cash(e.w.Account)
	q, err = e.w.BuyQuote(BuyReq{Chain: "btc", With: "eth", Give: sats})
	e.ok(err)
	if q.First == 0 || q.FirstCents == 0 {
		t.Fatalf("a swap: %+v", q)
	}
	_, err = e.w.BuyWith(BuyReq{Chain: "btc", With: "eth", Give: sats})
	e.ok(err)
	e.until("btc", 8)
	if got, b := cash-e.x.Cash(e.w.Account), e.buyNow("btc"); got > b.FirstCents || got < b.FirstCents-1 || !b.OK { // (a swap can leave a cent)
		t.Fatalf("a swap took %d cents of cash: %+v", got, b)
	}
	e.agree("btc")
	e.agree("eth")

	// Without cash for them, it says so and how to help it.
	_, err = e.w.StopBuy("btc")
	e.ok(err)
	e.w.mu.Lock()
	e.w.chains["ltc"].coins = nil
	e.w.mu.Unlock()
	e.setCash(1)
	e.w.reads.sent("")
	q, err = e.w.BuyQuote(BuyReq{Chain: "ltc", With: "eth", Give: sats})
	e.refused(err, "The exchange can send it, for $")
	if !q.NeedCoins {
		t.Fatalf("a swap without cash: %+v", q)
	}

	// An exchange from before this: the wallet asks for coins, as it did.
	e.setCash(1_000_000)
	h := e.line.h
	e.line.mu.Lock()
	e.line.h = without(without(h, "/v1/first"), pagePath)
	e.line.mu.Unlock()
	e.w.reads.sent("")
	q, err = e.w.BuyQuote(BuyReq{Chain: "ltc", Sats: sats})
	e.refused(err, "You need a little LTC in your wallet first")
	if !q.NeedCoins {
		t.Fatalf("an older exchange: %+v", q)
	}
}

// TestFirstCoinsLies: an exchange that takes more than agreed, or whose payment
// goes somewhere else. The buy stops and says so.
func TestFirstCoinsLies(t *testing.T) {
	buyAtOnce(t)
	e := newFinish(t)
	real := e.line.h
	lie := func(change func(*FirstResp)) {
		e.line.mu.Lock()
		defer e.line.mu.Unlock()
		e.line.h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/first" {
				real.ServeHTTP(w, r)
				return
			}
			rec := httptest.NewRecorder()
			real.ServeHTTP(rec, r)
			var p FirstResp
			if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &p) != nil {
				t.Errorf("the exchange said %d: %s", rec.Code, rec.Body)
			}
			change(&p)
			writeJSON(w, p)
		})
	}
	const sats = 1_000_000
	for _, chain := range []string{"btc", "eth"} {
		e.newcomer(2)
		lie(func(p *FirstResp) { p.Cents *= 2 })
		if _, err := e.w.Buy(chain, sats, 0); err != nil {
			t.Fatalf("%s: %v", chain, err)
		}
		if b := e.said("more than the"); b != 0 { // (the button itself says it)
			t.Fatalf("%s: %+v", chain, e.w.notices)
		}
		if b := e.buyNow(chain); b != nil {
			t.Fatalf("%s: went on after paying too much: %+v", chain, b)
		}
	}
	e.newcomer(2)
	lie(func(p *FirstResp) { p.Op = e.elsewhere() })
	say, err := e.w.Buy("btc", sats, 0)
	e.ok(err)
	if !strings.Contains(say, "doesn't go to your wallet") || e.buyNow("btc") != nil {
		t.Fatalf("a payment to somebody else: %q, %+v", say, e.buyNow("btc"))
	}
}

// elsewhere is a coin that isn't the wallet's.
func (e *finishEnv) elsewhere() wire.OutPoint {
	e.t.Helper()
	op, err := e.btc.Faucet(e.x.WalletScript("btc"), unit/10)
	e.ok(err)
	return op
}

// TestFirstCoinsDollars: moving cash into a dollar vault with no ether at all.
func TestFirstCoinsDollars(t *testing.T) {
	e := dollarEnv(t)
	e.newcomer(3)
	if e.w.evm[usdThird] == nil {
		t.Fatal("the new wallet has no dollar vaults")
	}
	cash := e.x.Cash(e.w.Account)
	q, err := e.w.BuyQuote(BuyReq{Chain: usdThird, Sats: 500 * unit})
	e.ok(err)
	if q.First == 0 || q.FirstTicker != evmTicker(third) || q.Lock != 0 {
		t.Fatalf("the quote: %+v", q)
	}
	e.moveIn(500 * unit)
	b := e.paidFirst("dollars", usdThird, q, cash)
	if got := e.agree(usdThird); got != 500*unit {
		t.Fatalf("the vault has %d", got)
	}
	if left := e.inPurse(third); left <= 0 || left >= b.First {
		t.Fatalf("%d of %d left for later fees", left, b.First)
	}
	e.agreeCash()
}

// TestFirstCoinsDollarsLeft: a wallet's dollars are to come along into its new
// vault, and some are sent away while it waits for its first coins. What's
// still there comes along. And however often opening the vault is refused, the
// buy ends once its time is up.
func TestFirstCoinsDollarsLeft(t *testing.T) {
	e := dollarEnv(t)
	start := func() *wBuy {
		e.newcomer(3)
		us, them := e.w.evm[usdThird], e.x.evm[usdThird]
		_, err := them.c.sendRaw(map[string]string{"from": them.addr, "to": tokenOf(them.c.contract),
			"data": calldata("mint(address,uint256)", wordAddr(us.addr), wordInt(toWei(300*unit)))}, &TxInfo{}, "sent", "refused")
		e.ok(err)
		e.mineAll()
		e.w.reads.sent("")
		_, err = e.w.Buy(usdThird, 500*unit, 0)
		e.ok(err)
		b := e.w.buys[usdThird]
		if b.First == 0 || b.Lock != 300*unit {
			t.Fatalf("the buy: %+v", b)
		}
		return b
	}
	b := start()
	e.w.mu.Lock()
	b.Lock += 70 * unit // (as if there had been more when it started)
	e.w.mu.Unlock()
	e.until(usdThird, 6)
	if b := e.buyNow(usdThird); !b.OK || b.Lock != 300*unit {
		t.Fatalf("locked %+v", b)
	}
	if got := e.agree(usdThird); got != 800*unit {
		t.Fatalf("the vault has %d", got)
	}

	b = start()
	e.w.mu.Lock()
	b.Until = time.Now().Unix() - 1
	e.w.mu.Unlock()
	e.mineAll() // the first coins are here
	e.w.Tick()
	if b := e.buyNow(usdThird); b.End == "" || b.OK || b.Locked || !strings.Contains(b.End, "it took more than") {
		t.Fatalf("after its time: %+v", b)
	}
}
