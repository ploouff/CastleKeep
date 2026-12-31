//go:build !js

package main

// Bots (bot/, BOTS.md) use the wallet program's own address, like its page.

import (
	"math"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
)

// page is what the wallet program serves for this wallet.
func (e *finishEnv) page() http.Handler {
	cfgs, _ := e.conns()
	ep := e.ee.Endpoint()
	engines := wallet.WalletEngines(e.w, cfgs, map[string]*nodes.EthEndpoint{third: &ep}, "http://127.0.0.1:1", true, func(string) {})
	return &exchangePages{w: e.w, engines: engines, pages: map[string]http.Handler{}}
}

// TestBotExample runs the example bot against a real wallet and exchange: it
// has to get to the share it was asked for, within its limits.
func TestBotExample(t *testing.T) {
	bot := filepath.Join(t.TempDir(), "bot.exe")
	if out, err := exec.Command("go", "build", "-o", bot, "./bot").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	e := newFinish(t)
	e.fees(50, 10)
	e.ready("btc", third)
	for i := 0; i < 3; i++ {
		e.cash()
	}
	srv := httptest.NewServer(door.OwnPages(e.page()))
	t.Cleanup(srv.Close)
	run := func(want string, args ...string) string {
		t.Helper()
		b, err := exec.Command(bot, append([]string{"-wallet", srv.URL, "-every", "10ms", "-band", "0.5"}, args...)...).CombinedOutput()
		if out := string(b); err != nil || !strings.Contains(out, want) {
			t.Fatalf("%v: %q isn't in what the bot said:\n%s", err, want, out)
		}
		return string(b)
	}
	// dollars are the user's coins in this vault, in dollars, and the cash.
	dollars := func(chain string) (coins, cash float64) {
		return float64(e.agree(chain)) / 1e8 * float64(e.price(chain)) / 1e6, float64(e.x.Cash(e.w.Account)) / 100
	}
	for _, c := range [][2]string{{"btc", "50"}, {third, "2"}} { // (one has to buy, the other to sell)
		chain, share := c[0], c[1]
		coins, _ := dollars(chain)
		// Without -trade nothing happens.
		run("It would ", "-coin", chain, "-share", share, "-rounds", "2")
		if c, _ := dollars(chain); c != coins {
			t.Fatalf("%s: it traded without being told to", chain)
		}
		// One trade of at most $100.
		run("because", "-coin", chain, "-share", share, "-rounds", "1", "-trade", "-most", "100")
		if c, _ := dollars(chain); math.Abs(math.Abs(c-coins)-100) > 1 {
			t.Fatalf("%s: it traded $%.2f, not $100", chain, math.Abs(c-coins))
		}
		// The day's limit.
		run("for today", "-coin", chain, "-share", share, "-rounds", "8", "-trade", "-most", "100", "-day", "300")
		if c, _ := dollars(chain); math.Abs(math.Abs(c-coins)-400) > 2 {
			t.Fatalf("%s: it traded $%.2f, not $400", chain, math.Abs(c-coins))
		}
		// And all the way.
		run("Nothing to do", "-coin", chain, "-share", share, "-rounds", "3", "-trade", "-most", "1000000", "-day", "1000000")
		want, _ := strconv.ParseFloat(share, 64)
		if c, m := dollars(chain); math.Abs(100*c/(c+m)-want) > 0.6 {
			t.Fatalf("%s: $%.2f in coins and $%.2f in cash isn't %v%%", chain, c, m, want)
		}
	}
}

// TestWorstPrice: a trade carries the worst price to trade at, and a price that
// moved past it stops the trade, with nothing changed.
func TestWorstPrice(t *testing.T) {
	e := newFinish(t)
	e.ready("btc", third)
	e.cash()
	h := e.page()
	act := func(chain, side string, sats, price int64, to string) string {
		t.Helper()
		var out struct{ Error string }
		ask(t, h, "POST", "/api/action", talk.ActionReq{Chain: chain, Action: "order", Side: side, Sats: sats, Price: price, To: to}, &out)
		return out.Error
	}
	for _, chain := range []string{"btc", third} {
		p, was, cash := e.price(chain), e.agree(chain), e.x.Cash(e.w.Account)
		for _, c := range []struct {
			side  string
			price int64
			ok    bool
		}{{"sell", p + 1, false}, {"buy", p - 1, false}, {"sell", p, true}, {"buy", p, true}, {"sell", 0, true}} {
			said := act(chain, c.side, 1_000_000, c.price, "")
			if c.ok != (said == "") || !c.ok && !strings.Contains(said, "Nothing happened") {
				t.Fatalf("%s: %s at %s or better, with the price at %s: %q", chain, c.side, basics.FmtPrice(c.price), basics.FmtPrice(p), said)
			}
			if !c.ok && (e.agree(chain) != was || e.x.Cash(e.w.Account) != cash) {
				t.Fatalf("%s: a trade that was turned down changed something", chain)
			}
		}
		if got := e.agree(chain); got != was-1_000_000 {
			t.Fatalf("%s: %d, want %d", chain, got, was-1_000_000)
		}
	}
}
