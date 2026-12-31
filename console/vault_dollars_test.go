//go:build !js

package main

// Dollars in a vault: the contract (contract/CastleVaultUSD.sol), then moving
// money in and out, buying and selling with it, leaving alone, the
// watchtower, saved files, lost answers and a public network. Test networks
// only.

import (
	"math/big"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/btcsuite/btcd/btcec/v2"
)

func TestUSDContract(t *testing.T) {
	ee := engine(t, third).(*EthEngine)
	if ee.usdContract == "" {
		t.Fatal("the test node has no CastleVaultUSD")
	}
	c := usdLight(ee, ee.usdContract)
	uKey, _ := btcec.NewPrivateKey()
	xKey, _ := btcec.NewPrivateKey()
	ua, xa := ethAddress(uKey), ethAddress(xKey)
	for _, a := range []string{ua, xa} {
		if err := ee.FundAddress(a, 5*unit); err != nil {
			t.Fatal(err)
		}
	}
	token := tokenOf(c.contract)
	if b, err := c.ethCall(calldata("token()")); err != nil || !strings.EqualFold(token, "0x"+hexStr(b[12:32])) {
		t.Fatalf("the token is at %x (%v), not %s", b, err, token)
	}
	sendTo := func(what, from, to, data string) string {
		t.Helper()
		hash, err := c.sendRaw(map[string]string{"from": from, "to": to, "data": data}, &TxInfo{Label: what}, "sent", "refused")
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if err := ee.MineEth(1, 0); err != nil {
			t.Fatal(err)
		}
		t.Logf("%-46s %7d gas", what, gasUsed(t, c, hash))
		return hash
	}
	send := func(what, from, data string) string { t.Helper(); return sendTo(what, from, c.contract, data) }
	refused := func(what, from, data, want string) {
		t.Helper()
		_, err := c.send(from, nil, data, &TxInfo{Label: what}, "sent", "refused")
		if err == nil || !strings.Contains(strings.ToLower(revertReason(err)), strings.ToLower(want)) {
			t.Fatalf("%s: got %v, want a refusal with %q", what, err, want)
		}
	}
	has := func(addr string, want int64) {
		t.Helper()
		if got := c.coins(addr); got != want {
			t.Fatalf("%s has %s, want %s", addr, fmtCoin(got, "USD"), fmtCoin(want, "USD"))
		}
	}
	sendTo("mint", ua, token, calldata("mint(address,uint256)", wordAddr(ua), wordInt(toWei(500*unit))))
	sendTo("mint", xa, token, calldata("mint(address,uint256)", wordAddr(xa), wordInt(toWei(1000*unit))))
	has(ua, 500*unit)

	// Opening with a permit: one transaction, and it can't be used for more.
	data, err := c.openUSD(uKey, xa, 60, 300*unit)
	if err != nil {
		t.Fatal(err)
	}
	refused("somebody else sends the permit", xa, data, "")
	id := c.openedID(send("open with 300 (permit)", ua, data), nil)
	if id == nil {
		t.Fatal("no Opened event")
	}
	has(ua, 200*unit)
	has(c.contract, 300*unit)
	refused("the same permit again", ua, data, "")

	// The exchange adds: only after letting the contract take its dollars.
	fund := calldata("fund(uint256,uint256)", wordInt(id), wordInt(toWei(200*unit)))
	refused("fund without approval", xa, fund, "")
	sendTo("approve", xa, token, calldata("approve(address,uint256)", wordAddr(c.contract), wordInt(maxWord)))
	send("fund (exchange adds 200)", xa, fund)
	cv, err := c.readVaultID(id)
	if err != nil || cv.amount != 500*unit || cv.userDep != 300*unit {
		t.Fatalf("the vault: %+v, %v", cv, err)
	}

	// A state needs both signatures and an exit; settling needs its own.
	sig := func(d []byte) (u, x []byte) { return signDigest(uKey, d), signDigest(xKey, d) }
	us1, xs1 := sig(c.stateDigest(id, 1, 450*unit))
	us2, xs2 := sig(c.stateDigest(id, 2, 420*unit))
	refused("settle with state signatures", ua, c.settleCall(id, 1, 450*unit, us1, xs1), "")
	refused("submit with no exit", ua, c.submitCall(id, 1, 450*unit, us1, xs1), "no exit")
	send("requestExit", ua, calldata("requestExit(uint256)", wordInt(id)))
	refused("fund during an exit", xa, fund, "")
	refused("signatures swapped", ua, c.submitCall(id, 1, 450*unit, xs1, us1), "")
	refused("another split", ua, c.submitCall(id, 1, 451*unit, us1, xs1), "")
	send("submitState #1", ua, c.submitCall(id, 1, 450*unit, us1, xs1))
	send("submitState #2 beats it", xa, c.submitCall(id, 2, 420*unit, us2, xs2))
	refused("the older one again", ua, c.submitCall(id, 1, 450*unit, us1, xs1), "newer state")
	refused("finalize too early", ua, calldata("finalize(uint256)", wordInt(id)), "")
	if err := ee.MineEth(0, 61); err != nil {
		t.Fatal(err)
	}
	send("finalize", xa, calldata("finalize(uint256)", wordInt(id)))
	has(ua, 620*unit)
	has(xa, 880*unit)
	has(c.contract, 0)
	refused("finalize twice", xa, calldata("finalize(uint256)", wordInt(id)), "")

	// An empty vault, filled by the exchange, settled together.
	if data, err = c.openUSD(uKey, xa, 60, 0); err != nil {
		t.Fatal(err)
	}
	id = c.openedID(send("open empty", ua, data), nil)
	send("fund (exchange adds 50)", xa, calldata("fund(uint256,uint256)", wordInt(id), wordInt(toWei(50*unit))))
	us, xs := sig(c.settleDigest(id, 1, 50*unit))
	send("settle", ua, c.settleCall(id, 1, 50*unit, us, xs))
	has(ua, 670*unit)
	has(xa, 830*unit)

	// Left with no state at all: both get their deposits back.
	if data, err = c.openUSD(uKey, xa, 60, 70*unit); err != nil {
		t.Fatal(err)
	}
	id = c.openedID(send("open with 70", ua, data), nil)
	send("fund (exchange adds 30)", xa, calldata("fund(uint256,uint256)", wordInt(id), wordInt(toWei(30*unit))))
	send("requestExit", ua, calldata("requestExit(uint256)", wordInt(id)))
	if err := ee.MineEth(0, 61); err != nil {
		t.Fatal(err)
	}
	send("finalize with no state", ua, calldata("finalize(uint256)", wordInt(id)))
	has(ua, 670*unit)
	has(xa, 830*unit)
}

func hexStr(b []byte) string { return new(big.Int).SetBytes(append([]byte{1}, b...)).Text(16)[1:] }

// dollarEnv is the three-chain test with dollars: enough coins and cash, and
// an exchange that has its test dollars ready.
func dollarEnv(t *testing.T) *finishEnv {
	buyAtOnce(t)
	was := setupEvery
	setupEvery = 0
	t.Cleanup(func() { setupEvery = was })
	e := newFinish(t)
	for i := 0; i < 5; i++ {
		e.cash()
	}
	makeDollars(t, usdThird, e.w, e.x, e.mineAll)
	return e
}

// makeDollars: on Solana the token isn't there before a wallet asks for
// dollars and the exchange makes it.
func makeDollars(t *testing.T, usd string, w *Wallet, x *Exchange, mine func()) {
	t.Helper()
	if !isSol(usd) {
		return
	}
	c := w.evm[usd].c
	p, err := c.solProgram()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.BuyQuote(BuyReq{Chain: usd, Sats: unit}); err != nil {
		t.Fatal(err)
	}
	if token, _, err := c.sol.node.data(solToken, p.dollar()); err != nil {
		t.Fatal(err)
	} else if token == nil {
		if _, err := w.Buy(usd, unit, 0); err == nil || !strings.Contains(err.Error(), "still making") {
			t.Fatalf("moving in without a token: %v", err)
		}
	}
	x.Tick()
	mine()
}

// until mines blocks until the coin's one-step buy ends, and wants it done.
func (e *finishEnv) until(chain string, most int) {
	e.t.Helper()
	for n := 0; e.buyNow(chain) != nil && e.buyNow(chain).End == ""; n++ {
		if n == most {
			e.t.Fatalf("%s: not done after %d blocks: %+v (%s)", chain, most, e.buyNow(chain), e.note(chain))
		}
		e.mineAll()
	}
	if b := e.buyNow(chain); b != nil && !b.OK {
		e.t.Fatalf("%s: %+v", chain, b)
	}
	e.w.reads.sent("")
}

func (e *finishEnv) moveIn(sats int64) {
	e.t.Helper()
	_, err := e.w.Buy(usdThird, sats, 0)
	e.ok(err)
	e.until(usdThird, 8)
}

func (e *finishEnv) usd() int64 { return e.w.evm[usdThird].c.coins(e.w.evm[usdThird].addr) }

func TestDollarVault(t *testing.T) {
	e := dollarEnv(t)
	page := map[string]*walletEthEngine{}
	page[third] = &walletEthEngine{w: e.w, id: third, info: evmConfig(evmChains[0], "", "", "").Info}
	page[usdThird] = &walletEthEngine{w: e.w, id: usdThird, info: usdInfo(page[third].info)}

	// Nothing yet: what moving in takes.
	cash := e.x.Cash(e.w.Account)
	q, err := e.w.BuyQuote(BuyReq{Chain: usdThird, Sats: 1500*unit + 25*usdCent})
	e.ok(err)
	if q.Cost != 150025 || q.CostMost != 150025 || q.Fee != 0 || q.Lock != 0 || !q.New || q.Can != min(cash*usdCent, 100_000*unit) {
		t.Fatalf("the quote: %+v", q)
	}
	_, err = e.w.Buy(usdThird, 1500*unit+7, 0)
	e.refused(err, "whole cents")
	_, err = e.w.Buy(usdThird, (cash+1)*usdCent, 0)
	e.refused(err, "")
	if s := page[usdThird].Snapshot(); !s.Ready || !s.CanBuy || !s.CanSend || s.Starter != nil || s.Book != nil || s.Price != perDollar || s.Vault != nil {
		t.Fatalf("the page: %+v", s)
	}

	// Money in: a new vault that starts empty.
	e.ok(page[usdThird].Do(ActionReq{Action: "buy", Sats: 1500*unit + 25*usdCent}))
	if b := page[usdThird].Snapshot().Buy; b == nil || len(b.Steps) != 3 || b.Steps[0].Text != "Open a vault" || b.Steps[1].Text != "The exchange puts $1,500.25 in" {
		t.Fatalf("under way: %+v", b)
	}
	e.until(usdThird, 8)
	if got := e.agree(usdThird); got != 1500*unit+25*usdCent || e.x.Cash(e.w.Account) != cash-150025 {
		t.Fatalf("in the vault: %s, cash %s", fmtCoin(got, "USD"), fmtCash(e.x.Cash(e.w.Account)))
	}
	if e.said("Moved $1,500.25 into your vault.") != 1 {
		t.Fatalf("notices: %+v", e.w.notices)
	}
	e.agreeCash()

	// Some of it out again, at once.
	e.ok(page[usdThird].Do(ActionReq{Action: "order", Side: "sell", Sats: 500 * unit}))
	if got := e.agree(usdThird); got != 1000*unit+25*usdCent || e.x.Cash(e.w.Account) != cash-100025 {
		t.Fatalf("after moving out: %s, cash %s", fmtCoin(got, "USD"), fmtCash(e.x.Cash(e.w.Account)))
	}
	e.refused(e.w.EthOrder(usdThird, "sell", 5), "whole cents")
	e.refused(e.w.EthOrder(usdThird, "sell", 1001*unit), "")
	// And back in: the exchange's side has it, so that's at once too.
	e.w.reads.sent("")
	say, err := e.w.Buy(usdThird, 500*unit, 0)
	e.ok(err)
	if say != "Moved $500 into your vault" && say != "Moved $500.00 into your vault" {
		t.Fatalf("said %q", say)
	}

	// Buy Bitcoin with the dollars: a new vault there, paid from here.
	e.w.reads.sent("")
	cash = e.x.Cash(e.w.Account)
	const sats = 1_000_000 // 0.01
	bq, err := e.w.BuyQuote(BuyReq{Chain: "btc", Sats: sats, With: usdThird})
	e.ok(err)
	if bq.Lock == 0 || bq.Add != sats || bq.Can <= 0 || orderCost(bq.Can, bq.Most) > 150025 {
		t.Fatalf("the quote with dollars: %+v", bq)
	}
	_, err = e.w.BuyWith(BuyReq{Chain: "btc", Sats: bq.Can + 100_000, With: usdThird})
	e.refused(err, "your vault has $1,500.25 of dollars")
	_, err = e.w.BuyWith(BuyReq{Chain: "btc", Sats: sats, With: usdThird})
	e.ok(err)
	e.until("btc", 6)
	if got, want := e.agree("btc"), bq.Lock-bq.Fee+sats; got != want {
		t.Fatalf("Bitcoin share %d, want %d", got, want)
	}
	if got, want := e.agree(usdThird), 1500*unit+25*usdCent-bq.Cost*usdCent; got != want || e.x.Cash(e.w.Account) != cash {
		t.Fatalf("dollars %s, want %s; cash moved %d", fmtCoin(got, "USD"), fmtCoin(want, "USD"), e.x.Cash(e.w.Account)-cash)
	}
	if n, s := e.histOf("buy"); n != 1 || s != sats {
		t.Fatalf("history: %d buys of %d", n, s)
	}

	// Sell half of it into the dollar vault: one swap, at once.
	left := e.agree(usdThird)
	say, err = e.w.SellToDollars("btc", usdThird, sats/2, 0)
	e.ok(err)
	if got, want := e.agree(usdThird), left+orderCost(sats/2, e.price("btc"))*usdCent; got != want || !strings.Contains(say, "in your vault") || e.x.Cash(e.w.Account) != cash {
		t.Fatalf("dollars %s, want %s; said %q", fmtCoin(got, "USD"), fmtCoin(want, "USD"), say)
	}
	if n, s := e.histOf("sell"); n != 1 || s != sats/2 {
		t.Fatalf("history: %d sales of %d", n, s)
	}
	if n, s := e.histOf("movein"); n != 2 || s != 2000*unit+25*usdCent {
		t.Fatalf("history: %d moves in, of %s", n, fmtCoin(s, "USD"))
	}

	// Settle: the dollars are in the wallet, at its own address.
	left = e.agree(usdThird)
	e.ok(e.w.EthSettle(usdThird))
	e.mineAll()
	if _, _, _, closed := e.w.EthVault(usdThird); closed != "settled" || e.usd() != left {
		t.Fatalf("settled %q, the wallet has %s, want %s", closed, fmtCoin(e.usd(), "USD"), fmtCoin(left, "USD"))
	}
	if s := page[usdThird].Snapshot(); s.WalletSats != left {
		t.Fatalf("the page says %s", fmtCoin(s.WalletSats, "USD"))
	}
	// Selling into a vault that isn't open: sold for cash, which then moves in
	// by itself, with the dollars the wallet had.
	e.w.reads.sent("")
	say, err = e.w.SellToDollars("btc", usdThird, sats/4, 0)
	e.ok(err)
	if !strings.Contains(say, "moving into your vault") {
		t.Fatalf("said %q", say)
	}
	e.until(usdThird, 8)
	if got, want := e.agree(usdThird), left+orderCost(sats/4, e.price("btc"))*usdCent; got != want || e.usd() != 0 || e.x.Cash(e.w.Account) != cash {
		t.Fatalf("dollars %s, want %s; the wallet still has %s; cash moved %d", fmtCoin(got, "USD"), fmtCoin(want, "USD"), fmtCoin(e.usd(), "USD"), e.x.Cash(e.w.Account)-cash)
	}
	e.agreeCash()

	// What dollars don't do.
	_, err = e.w.PlaceOrder(usdThird, "buy", 100*unit, dollars(1))
	e.refused(err, "")
	_, err = e.w.Send(SendReq{Chain: usdThird, Address: e.x.evm[third].addr, Sats: unit}, true)
	e.refused(err, "settle it first")
	_, err = e.x.admin(AdminReq{Chain: usdThird, Price: dollars(2)})
	if err == nil {
		t.Fatal("the price of a dollar was changed")
	}
	for _, id := range e.x.makerChains() {
		if id == usdThird {
			t.Fatal("dollars have an order book")
		}
	}
}

// agreeCash: what the wallet's page says about cash is what the exchange has.
func (e *finishEnv) agreeCash() {
	e.t.Helper()
	e.w.reads.sent("")
	if got, _, _ := e.w.seeCash(); got != e.x.Cash(e.w.Account) {
		e.t.Fatalf("the wallet sees %d cents, the exchange has %d", got, e.x.Cash(e.w.Account))
	}
}

// TestDollarsLeaveAlone: with the exchange gone, or cheating, the dollars
// still come out: the newest split counts.
func TestDollarsLeaveAlone(t *testing.T) {
	e := dollarEnv(t)
	e.moveIn(2000 * unit)
	e.ok(e.w.EthOrder(usdThird, "sell", 1500*unit))
	e.w.reads.sent("")
	_, err := e.w.Buy(usdThird, 1200*unit, 0)
	e.ok(err)
	share := e.agree(usdThird)
	if share != 1700*unit {
		t.Fatalf("share %s", fmtCoin(share, "USD"))
	}
	e.ok(e.w.Admin(usdThird, "malicious", 0))
	e.refused(e.w.EthSettle(usdThird), "won't co-sign")
	e.ok(e.w.EthExit(usdThird))
	for i := 0; i < 3; i++ { // the exit; the exchange submits an old split; the wallet the newest
		e.mineAll()
	}
	e.refused(e.w.EthClaim(usdThird), "still running")
	e.ok(e.ee.MineEth(0, 86400))
	e.x.Tick()
	e.w.Tick()
	e.ok(e.w.EthClaim(usdThird))
	e.mineAll()
	if _, _, _, closed := e.w.EthVault(usdThird); closed != "finalized" || e.usd() != share {
		t.Fatalf("%q with %s, want %s", closed, fmtCoin(e.usd(), "USD"), fmtCoin(share, "USD"))
	}
}

// TestDollarsSaved: both programs come back from their files, in the middle
// of anything.
func TestDollarsSaved(t *testing.T) {
	e := dollarEnv(t)
	e.moveIn(800 * unit)
	e.ok(e.w.EthOpen(third, oneCoin/10, false)) // Ethereum's own vault beside it
	e.mineAll()
	for i := 0; i < 3; i++ {
		who := []string{"wallet", "exchange", "both"}[i]
		e.restart(who)
		if xe, eth := e.x.evm[usdThird], e.x.evm[third]; xe.addr != eth.addr || xe.price != dollars(1) {
			t.Fatalf("%s: the exchange's dollars are at %s, its Ethereum at %s", who, xe.addr, eth.addr)
		}
		if we, eth := e.w.evm[usdThird], e.w.evm[third]; we.addr != eth.addr || we.vault == nil || eth.vault == nil {
			t.Fatalf("%s: the wallet's dollars are at %s, its Ethereum at %s", who, we.addr, eth.addr)
		}
		if got := e.agree(usdThird); got != (800-100*int64(i))*unit {
			t.Fatalf("%s: %s", who, fmtCoin(got, "USD"))
		}
		e.ok(e.w.EthOrder(usdThird, "sell", 100*unit))
		e.ok(e.w.EthOrder(third, "sell", 1_000_000))
	}
	sameRecord(t, "exchange", e.x.record(), func() xSave { e.restart("exchange"); return e.x.record() }())
	sameRecord(t, "wallet", e.w.record(), func() wSave { e.restart("wallet"); return e.w.record() }())
}

// TestDollarsInterrupted: every request or answer lost once, with either
// program starting again.
func TestDollarsInterrupted(t *testing.T) {
	e := dollarEnv(t)
	turn := 0
	for _, path := range []string{"/v1/eth/open", "/v1/eth/capacity", "/v1/eth/capacity/offer", "/v1/eth/order", "/v1/eth/commit"} {
		for _, request := range []bool{true, false} {
			who := restarts[turn%len(restarts)]
			turn++
			what := path + map[bool]string{true: " request", false: " answer"}[request] + " lost, restarted: " + who
			e.w.reads.sent("")
			cash, had := e.x.Cash(e.w.Account), e.usd()
			_, err := e.w.Buy(usdThird, 300*unit, 0)
			e.ok(err)
			lost := e.line.lost
			e.line.lose(path, 2, request)
			for n := 0; e.buyNow(usdThird).End == ""; n++ {
				if n == 14 {
					t.Fatalf("%s: not finished: %+v (%s)", what, e.buyNow(usdThird), e.note(usdThird))
				}
				e.mineAll()
				if e.line.lost > lost {
					e.restart(who)
					who = "" // once
				}
			}
			if b := e.buyNow(usdThird); !b.OK || e.line.lost == lost {
				t.Fatalf("%s: %+v, %d lost", what, b, e.line.lost-lost)
			}
			e.line.lose("", 0, false)
			if got := e.agree(usdThird); got != had+300*unit || e.x.Cash(e.w.Account) != cash-30_000 {
				t.Fatalf("%s: %s in the vault, cash %d less", what, fmtCoin(got, "USD"), cash-e.x.Cash(e.w.Account))
			}
			e.ok(e.w.EthSettle(usdThird))
			e.mineAll()
			e.mineAll()
		}
	}
	// A buy paid from the vault: the swap's steps lost.
	e.w.reads.sent("")
	e.moveIn(1000 * unit)
	e.w.reads.sent("")
	_, err := e.w.Buy("btc", 200_000, 0)
	e.ok(err)
	e.until("btc", 6)
	for i, path := range []string{"/v1/swap", "/v1/order/commit", "/v1/eth/commit", "/v1/swap", "/v1/order/commit", "/v1/eth/commit", "/v1/swap/buy"} {
		if i == 3 { // without cash on the exchange the dollars go first
			e.setCash(0)
		}
		for _, request := range []bool{true, false} {
			who := restarts[turn%len(restarts)]
			turn++
			what := path + map[bool]string{true: " request", false: " answer"}[request] + " lost, restarted: " + who
			e.w.reads.sent("")
			cash, usd, btc := e.x.Cash(e.w.Account), e.agree(usdThird), e.agree("btc")
			lost := e.line.lost
			q, err := e.w.BuyQuote(BuyReq{Chain: "btc", Sats: 300_000, With: usdThird})
			e.ok(err)
			_, err = e.w.BuyWith(BuyReq{Chain: "btc", Sats: 300_000, With: usdThird})
			e.ok(err)
			e.line.lose(path, 2, request)
			for n := 0; e.buyNow("btc").End == ""; n++ {
				if n == 14 {
					t.Fatalf("%s: not finished: %+v (%s)", what, e.buyNow("btc"), e.note("btc"))
				}
				e.mineAll()
				if e.line.lost > lost {
					e.restart(who)
					who = "" // once
				}
			}
			e.line.lose("", 0, false)
			e.mineAll() // (the paying side finishes on the next look)
			if b := e.buyNow("btc"); !b.OK || e.line.lost == lost {
				t.Fatalf("%s: %+v, %d lost", what, b, e.line.lost-lost)
			}
			if u, b := e.agree(usdThird), e.agree("btc"); u != usd-q.Cost*usdCent || b != btc+300_000-q.Fee || e.x.Cash(e.w.Account) != cash {
				t.Fatalf("%s: paid %s of %s, got %d, cash moved %d", what, fmtCoin(usd-u, "USD"), fmtCash(q.Cost), b-btc, e.x.Cash(e.w.Account)-cash)
			}
		}
	}
}

// TestDollarsTower: the wallet is closed when the exchange submits an old
// split of the dollar vault. The watchtower answers.
func TestDollarsTower(t *testing.T) {
	e := dollarEnv(t)
	tw, err := NewTower(nil, nil)
	e.ok(err)
	e.ok(e.ee.FundAddress(tw.AttachEVM(third, e.ee.Endpoint()), unit))
	srv := httptest.NewServer(tw.Handler())
	t.Cleanup(srv.Close)
	e.w.UseTower(srv.URL)
	e.moveIn(900 * unit)
	e.ok(e.w.EthOrder(usdThird, "sell", 400*unit))
	e.w.reads.sent("")
	_, err = e.w.Buy(usdThird, 300*unit, 0)
	e.ok(err)
	share := e.agree(usdThird)
	e.ok(e.w.Admin(usdThird, "malicious", 0))
	e.ok(e.w.EthExit(usdThird))
	for i := 0; i < 3; i++ { // the wallet is closed
		e.ok(e.ee.MineEth(1, 0))
		e.x.Tick()
		tw.Tick()
	}
	if !towerSaid(tw, e.w.Account, "submitted your newest state") {
		t.Fatalf("the watchtower didn't submit: %v", tw.wallets[e.w.Account].Events)
	}
	e.ok(e.ee.MineEth(0, 86400))
	e.w.Tick()
	e.ok(e.w.EthClaim(usdThird))
	e.mineAll()
	if e.usd() != share {
		t.Fatalf("the wallet has %s, want %s", fmtCoin(e.usd(), "USD"), fmtCoin(share, "USD"))
	}
	// Its file: the vault and nothing of Ethereum's twice.
	f := filepath.Join(t.TempDir(), "watchtower.json")
	tw.SaveTo(f)
	tw.save()
	t2, err := NewTower(nil, nil)
	e.ok(err)
	t2.AttachEVM(third, e.ee.Endpoint())
	_, err = t2.Load(f)
	e.ok(err)
	if te := t2.evm[usdThird]; te.c.sender != te.addr(t2) || te.c.sender != tw.evm[usdThird].c.sender || t2.addr != tw.addr {
		t.Fatal("the watchtower's dollars have another key after loading")
	}
}

// TestDollarsPublic: on a public network the exchange puts the contract there,
// makes its test dollars, and every transaction is signed by the programs.
func TestDollarsPublic(t *testing.T) {
	buyAtOnce(t)
	s := newPublicEnv(t, 3600)
	xu, wu := s.x.evm[usdThird], s.w.evm[usdThird]
	if xu == nil || wu == nil {
		t.Fatal("no dollars on a public network")
	}
	_, err := s.w.BuyQuote(BuyReq{Chain: usdThird, Sats: unit})
	s.refused(err, "")
	s.faucet(s.xe.addr, oneCoin)
	s.faucet(s.we.addr, oneCoin)
	for i := 0; !wu.checked || !xu.stocked; i++ {
		if i > 20 {
			t.Fatalf("not ready: exchange %q, dollars %q, wallet %q", s.xe.setupNote, xu.setupNote, wu.setupNote)
		}
		s.tick()
	}
	if st := s.p.status(); st.Eth.USDContract != xu.c.contract || !strings.EqualFold(wu.c.contract, xu.c.contract) || keptUSDContract(s.p.file) != xu.c.contract {
		t.Fatalf("contract: chains %s, exchange %s, wallet %s", st.Eth.USDContract, xu.c.contract, wu.c.contract)
	}
	if _, err := s.w.AddCash(); err != nil {
		t.Fatal(err)
	}
	s.w.reads.sent("")
	_, err = s.w.Buy(usdThird, 250*unit, 0)
	s.ok(err)
	for i := 0; s.buyNow(usdThird).End == ""; i++ {
		if i > 10 {
			t.Fatalf("not done: %+v", s.buyNow(usdThird))
		}
		s.tick()
	}
	if !s.buyNow(usdThird).OK {
		t.Fatalf("%+v", s.buyNow(usdThird))
	}
	s.ok(s.w.EthSettle(usdThird))
	s.tick()
	if got := wu.c.coins(wu.addr); got != 250*unit {
		t.Fatalf("the wallet has %s", fmtCoin(got, "USD"))
	}
	// The next vault takes them along (the permit), and an exit brings them back.
	s.w.reads.sent("")
	_, err = s.w.Buy(usdThird, 50*unit, 0)
	s.ok(err)
	for i := 0; s.buyNow(usdThird).End == ""; i++ {
		if i > 10 {
			t.Fatalf("not done: %+v", s.buyNow(usdThird))
		}
		s.tick()
	}
	if u, _, _, _ := s.w.EthVault(usdThird); u != 300*unit || wu.c.coins(wu.addr) != 0 {
		t.Fatalf("%s in the vault, %s beside it", fmtCoin(u, "USD"), fmtCoin(wu.c.coins(wu.addr), "USD"))
	}
	s.ok(s.w.Admin(usdThird, "offline", 0))
	s.ok(s.w.EthExit(usdThird))
	s.tick()
	s.tick()
	nodeCall(t, s.url, "evm_increaseTime", 3601)
	nodeCall(t, s.url, "evm_mine")
	s.w.Tick()
	s.ok(s.w.EthClaim(usdThird))
	s.tick()
	if got := wu.c.coins(wu.addr); got != 300*unit {
		t.Fatalf("after the exit the wallet has %s", fmtCoin(got, "USD"))
	}
}

// TestDollarsShared: on a shared server every request is signed, a dollar
// vault belongs to the wallet whose Ethereum key opened it, and nobody else
// can move or register it.
func TestDollarsShared(t *testing.T) {
	e := dollarEnv(t)
	e.x.Shared()
	mallory, err := NewWallet(e.w.base, nil, nil)
	e.ok(err)
	mallory.SetName("mallory")
	mallory.AttachEVM(third, e.ee.Endpoint())

	// The vault is on the chain, but the wallet hasn't registered it yet.
	_, err = e.w.Buy(usdThird, 500*unit, 0)
	e.ok(err)
	e.ok(e.ee.MineEth(1, 0))
	mine, mc := e.w.evm[usdThird], mallory.evm[usdThird]
	n := mine.c.openedID(mine.vault.openTx, mine.vault.id) // (on Solana the number isn't known before)
	id := ethVaultKey(false, n)
	claim := mc.c.signClaim(mc.key, n, mallory.Account)
	expectRefused(t, mallory.call("/v1/eth/open", EthOpenReq{mallory.Account, id, usdThird, claim}, &EthStateOffer{}), "isn't yours")
	e.until(usdThird, 8)
	if got := e.agree(usdThird); got != 500*unit {
		t.Fatalf("moved in %s", fmtCoin(got, "USD"))
	}

	expectRefused(t, mallory.call("/v1/eth/order", EthOrderReq{VaultID: id, Side: "sell", Sats: 100 * unit, Chain: usdThird}, &EthStateOffer{}), "isn't yours")
	expectRefused(t, mallory.call("/v1/eth/settle", EthSettleReq{VaultID: id, Chain: usdThird}, &EthSettleResp{}), "isn't yours")

	// The owner's vault works as anywhere: buy with it, sell into it, settle.
	_, err = e.w.BuyWith(BuyReq{Chain: "btc", Sats: 500_000, With: usdThird})
	e.ok(err)
	e.until("btc", 6)
	_, err = e.w.SellToDollars("btc", usdThird, 200_000, 0)
	e.ok(err)
	share := e.agree(usdThird)
	e.ok(e.w.EthSettle(usdThird))
	e.mineAll()
	if e.usd() != share {
		t.Fatalf("the wallet has %s, want %s", fmtCoin(e.usd(), "USD"), fmtCoin(share, "USD"))
	}
}

// TestDollarsOldCopy: a wallet put back from an older copy of its file (a
// backup, another device) finds its dollar vault as it is now.
func TestDollarsOldCopy(t *testing.T) {
	askAtOnce(t)
	e := dollarEnv(t)
	file := filepath.Join(e.dir, "wallet.json")
	read := func() []byte {
		t.Helper()
		b, err := os.ReadFile(file)
		e.ok(err)
		return b
	}
	empty := read()
	e.moveIn(1000 * unit)
	early := read()
	e.ok(e.w.EthOrder(usdThird, "sell", 100*unit))
	e.w.reads.sent("")
	_, err := e.w.BuyWith(BuyReq{Chain: "btc", Sats: 400_000, With: usdThird})
	e.ok(err)
	e.until("btc", 6)
	want := e.agree(usdThird)
	for what, data := range map[string][]byte{"early": early, "no vault": empty} {
		e.ok(os.WriteFile(file, data, 0o600))
		e.restartWallet()
		e.w.Tick()
		e.w.Tick()
		if got := e.agree(usdThird); got != want {
			t.Fatalf("%s: %s in the vault, want %s", what, fmtCoin(got, "USD"), fmtCoin(want, "USD"))
		}
		e.ok(e.w.EthOrder(usdThird, "sell", 10*unit)) // and it goes on
		want -= 10 * unit
		e.agree(usdThird)
	}
	e.ok(e.w.EthSettle(usdThird))
	e.mineAll()
	if e.usd() != want {
		t.Fatalf("the wallet has %s, want %s", fmtCoin(e.usd(), "USD"), fmtCoin(want, "USD"))
	}
}

// TestDollarsReserves: the proof of reserves counts the dollars in vaults, and
// a wallet notices when they're left out.
func TestDollarsReserves(t *testing.T) {
	e := dollarEnv(t)
	e.moveIn(700 * unit)
	e.ok(e.w.EthOrder(usdThird, "sell", 200*unit))
	on, rec := true, map[bool]string{true: "", false: third}[third == solID] // (Solana can't have the record)
	_, err := e.x.reservesSet(ReservesSetReq{On: &on, Chain: &rec})
	e.ok(err)
	check := func() map[string]ReserveItem {
		t.Helper()
		_, err := e.x.reservesSet(ReservesSetReq{Now: true})
		e.ok(err)
		e.mineAll()
		e.x.Tick()
		e.w.CheckReserves()
		c := e.w.Reserves().Check
		if c == nil {
			t.Fatalf("no check: %+v", e.w.Reserves())
		}
		out := map[string]ReserveItem{}
		for _, it := range c.Items {
			out[it.What] = it
		}
		return out
	}
	got, name := check(), evmName(usdThird)
	for what, note := range map[string]string{name + " vault": "$500.00", name + " vault's coins": "$700.00"} {
		if it := got[what]; it.Result != "ok" || !strings.Contains(it.Note, note) {
			t.Fatalf("%s: %+v (all: %+v)", what, it, got)
		}
	}
	for what, it := range got {
		if it.Result == "bad" {
			t.Fatalf("%s: %+v", what, it)
		}
	}
	e.x.reserves.cheat = func(ls map[string]*ReserveLeaf, _ *[]ReserveAsset) {
		for _, l := range ls {
			var keep []ReserveVault
			for _, v := range l.Vaults {
				if v.Chain != usdThird {
					keep = append(keep, v)
				}
			}
			l.Vaults = keep
		}
	}
	if it := check()[name+" vault"]; it.Result != "bad" {
		t.Fatalf("a vault left out: %+v", it)
	}
}

// TestDollarsTwoExchanges: a dollar vault at each of two exchanges, both in
// the one contract; dollars from one go into the other through the wallet.
func TestDollarsTwoExchanges(t *testing.T) {
	buyAtOnce(t)
	was := setupEvery
	setupEvery = 0
	t.Cleanup(func() { setupEvery = was })
	e := newTwo(t)
	south := e.at("South")
	move := func(w *Wallet, sats int64) {
		t.Helper()
		for i := 0; i < 3; i++ {
			_, err := w.AddCash()
			e.ok(err)
		}
		w.reads.sent("")
		makeDollars(t, usdThird, w, map[bool]*Exchange{true: e.x, false: e.south}[w == e.w], e.mineAll)
		_, err := w.Buy(usdThird, sats, 0)
		e.ok(err)
		now := func() wBuy {
			w.mu.Lock()
			defer w.mu.Unlock()
			if b := w.buys[usdThird]; b != nil {
				return *b
			}
			return wBuy{End: "done at once", OK: true}
		}
		for n := 0; n < 8 && now().End == ""; n++ {
			e.mineAll()
		}
		if b := now(); !b.OK {
			t.Fatalf("not moved: %+v", b)
		}
	}
	move(e.w, 400*unit)
	move(south, 300*unit)
	if a, b := e.sharesOf(e.w, usdThird), e.sharesOf(south, usdThird); a != 400*unit || b != 300*unit {
		t.Fatalf("shares %s and %s", fmtCoin(a, "USD"), fmtCoin(b, "USD"))
	}
	if a, b := e.w.evm[usdThird], south.evm[usdThird]; a.c.contract != b.c.contract || a.vault.id.Cmp(b.vault.id) == 0 {
		t.Fatalf("contracts %s, %s; vaults %s, %s", a.c.contract, b.c.contract, a.vault.id, b.vault.id)
	}
	// Settled at one, then moved into the other: the wallet's own dollars go along.
	e.ok(e.w.EthSettle(usdThird))
	e.mineAll()
	if got := e.w.evm[usdThird].c.coins(e.w.evm[usdThird].addr); got != 400*unit {
		t.Fatalf("in the wallet: %s", fmtCoin(got, "USD"))
	}
	e.ok(south.EthSettle(usdThird))
	e.mineAll()
	move(south, 100*unit)
	if got := e.sharesOf(south, usdThird); got != 800*unit {
		t.Fatalf("at South: %s, want $800", fmtCoin(got, "USD"))
	}
}
