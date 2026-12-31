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

	"castlekeep-console/basics"
	"castlekeep-console/demo"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
	"castlekeep-console/watchtower"

	"github.com/btcsuite/btcd/btcec/v2"
)

func TestUSDContract(t *testing.T) {
	ee := engine(t, third).(*demo.EthDemo).EthEngine
	if ee.USDContract == "" {
		t.Fatal("the test node has no CastleVaultUSD")
	}
	c := nodes.USDLight(ee, ee.USDContract)
	uKey, _ := btcec.NewPrivateKey()
	xKey, _ := btcec.NewPrivateKey()
	ua, xa := nodes.EthAddress(uKey), nodes.EthAddress(xKey)
	for _, a := range []string{ua, xa} {
		if err := ee.FundAddress(a, 5*basics.Unit); err != nil {
			t.Fatal(err)
		}
	}
	token := nodes.TokenOf(c.Contract)
	if b, err := c.EthCall(nodes.Calldata("token()")); err != nil || !strings.EqualFold(token, "0x"+hexStr(b[12:32])) {
		t.Fatalf("the token is at %x (%v), not %s", b, err, token)
	}
	sendTo := func(what, from, to, data string) string {
		t.Helper()
		hash, err := c.SendRaw(map[string]string{"from": from, "to": to, "data": data}, &talk.TxInfo{Label: what}, "sent", "refused")
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if err := ee.MineEth(1, 0); err != nil {
			t.Fatal(err)
		}
		t.Logf("%-46s %7d gas", what, gasUsed(t, c, hash))
		return hash
	}
	send := func(what, from, data string) string { t.Helper(); return sendTo(what, from, c.Contract, data) }
	refused := func(what, from, data, want string) {
		t.Helper()
		_, err := c.Send(from, nil, data, &talk.TxInfo{Label: what}, "sent", "refused")
		if err == nil || !strings.Contains(strings.ToLower(nodes.RevertReason(err)), strings.ToLower(want)) {
			t.Fatalf("%s: got %v, want a refusal with %q", what, err, want)
		}
	}
	has := func(addr string, want int64) {
		t.Helper()
		if got := c.Coins(addr); got != want {
			t.Fatalf("%s has %s, want %s", addr, basics.FmtCoin(got, "USD"), basics.FmtCoin(want, "USD"))
		}
	}
	sendTo("mint", ua, token, nodes.Calldata("mint(address,uint256)", nodes.WordAddr(ua), nodes.WordInt(nodes.ToWei(500*basics.Unit))))
	sendTo("mint", xa, token, nodes.Calldata("mint(address,uint256)", nodes.WordAddr(xa), nodes.WordInt(nodes.ToWei(1000*basics.Unit))))
	has(ua, 500*basics.Unit)

	// Opening with a permit: one transaction, and it can't be used for more.
	data, err := c.OpenUSD(uKey, xa, 60, 300*basics.Unit)
	if err != nil {
		t.Fatal(err)
	}
	refused("somebody else sends the permit", xa, data, "")
	id := c.OpenedID(send("open with 300 (permit)", ua, data), nil)
	if id == nil {
		t.Fatal("no Opened event")
	}
	has(ua, 200*basics.Unit)
	has(c.Contract, 300*basics.Unit)
	refused("the same permit again", ua, data, "")

	// The exchange adds: only after letting the contract take its dollars.
	fund := nodes.Calldata("fund(uint256,uint256)", nodes.WordInt(id), nodes.WordInt(nodes.ToWei(200*basics.Unit)))
	refused("fund without approval", xa, fund, "")
	sendTo("approve", xa, token, nodes.Calldata("approve(address,uint256)", nodes.WordAddr(c.Contract), nodes.WordInt(nodes.MaxWord)))
	send("fund (exchange adds 200)", xa, fund)
	cv, err := c.ReadVaultID(id)
	if err != nil || cv.Amount != 500*basics.Unit || cv.UserDep != 300*basics.Unit {
		t.Fatalf("the vault: %+v, %v", cv, err)
	}

	// A state needs both signatures and an exit; settling needs its own.
	sig := func(d []byte) (u, x []byte) { return nodes.SignDigest(uKey, d), nodes.SignDigest(xKey, d) }
	us1, xs1 := sig(c.StateDigest(id, 1, 450*basics.Unit))
	us2, xs2 := sig(c.StateDigest(id, 2, 420*basics.Unit))
	refused("settle with state signatures", ua, c.SettleCall(id, 1, 450*basics.Unit, us1, xs1), "")
	refused("submit with no exit", ua, c.SubmitCall(id, 1, 450*basics.Unit, us1, xs1), "no exit")
	send("requestExit", ua, nodes.Calldata("requestExit(uint256)", nodes.WordInt(id)))
	refused("fund during an exit", xa, fund, "")
	refused("signatures swapped", ua, c.SubmitCall(id, 1, 450*basics.Unit, xs1, us1), "")
	refused("another split", ua, c.SubmitCall(id, 1, 451*basics.Unit, us1, xs1), "")
	send("submitState #1", ua, c.SubmitCall(id, 1, 450*basics.Unit, us1, xs1))
	send("submitState #2 beats it", xa, c.SubmitCall(id, 2, 420*basics.Unit, us2, xs2))
	refused("the older one again", ua, c.SubmitCall(id, 1, 450*basics.Unit, us1, xs1), "newer state")
	refused("finalize too early", ua, nodes.Calldata("finalize(uint256)", nodes.WordInt(id)), "")
	if err := ee.MineEth(0, 61); err != nil {
		t.Fatal(err)
	}
	send("finalize", xa, nodes.Calldata("finalize(uint256)", nodes.WordInt(id)))
	has(ua, 620*basics.Unit)
	has(xa, 880*basics.Unit)
	has(c.Contract, 0)
	refused("finalize twice", xa, nodes.Calldata("finalize(uint256)", nodes.WordInt(id)), "")

	// An empty vault, filled by the exchange, settled together.
	if data, err = c.OpenUSD(uKey, xa, 60, 0); err != nil {
		t.Fatal(err)
	}
	id = c.OpenedID(send("open empty", ua, data), nil)
	send("fund (exchange adds 50)", xa, nodes.Calldata("fund(uint256,uint256)", nodes.WordInt(id), nodes.WordInt(nodes.ToWei(50*basics.Unit))))
	us, xs := sig(c.SettleDigest(id, 1, 50*basics.Unit))
	send("settle", ua, c.SettleCall(id, 1, 50*basics.Unit, us, xs))
	has(ua, 670*basics.Unit)
	has(xa, 830*basics.Unit)

	// Left with no state at all: both get their deposits back.
	if data, err = c.OpenUSD(uKey, xa, 60, 70*basics.Unit); err != nil {
		t.Fatal(err)
	}
	id = c.OpenedID(send("open with 70", ua, data), nil)
	send("fund (exchange adds 30)", xa, nodes.Calldata("fund(uint256,uint256)", nodes.WordInt(id), nodes.WordInt(nodes.ToWei(30*basics.Unit))))
	send("requestExit", ua, nodes.Calldata("requestExit(uint256)", nodes.WordInt(id)))
	if err := ee.MineEth(0, 61); err != nil {
		t.Fatal(err)
	}
	send("finalize with no state", ua, nodes.Calldata("finalize(uint256)", nodes.WordInt(id)))
	has(ua, 670*basics.Unit)
	has(xa, 830*basics.Unit)
}

func hexStr(b []byte) string { return new(big.Int).SetBytes(append([]byte{1}, b...)).Text(16)[1:] }

// dollarEnv is the three-chain test with dollars: enough coins and cash, and
// an exchange that has its test dollars ready.
func dollarEnv(t *testing.T) *finishEnv {
	buyAtOnce(t)
	was := nodes.SetupEvery
	nodes.SetupEvery = 0
	t.Cleanup(func() { nodes.SetupEvery = was })
	e := newFinish(t)
	for i := 0; i < 5; i++ {
		e.cash()
	}
	makeDollars(t, usdThird, e.w, e.x, e.mineAll)
	return e
}

// makeDollars: on Solana the token isn't there before a wallet asks for
// dollars and the exchange makes it.
func makeDollars(t *testing.T, usd string, w *wallet.Wallet, x *exchange.Exchange, mine func()) {
	t.Helper()
	if !nodes.IsSol(usd) {
		return
	}
	c := w.EVM[usd].C
	p, err := c.SolProgram()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.BuyQuote(wallet.BuyReq{Chain: usd, Sats: basics.Unit}); err != nil {
		t.Fatal(err)
	}
	if token, _, err := c.Sol.Node.Data(nodes.SolToken, p.Dollar()); err != nil {
		t.Fatal(err)
	} else if token == nil {
		if _, err := w.Buy(usd, basics.Unit, 0); err == nil || !strings.Contains(err.Error(), "still making") {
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
	e.w.Reads.Sent("")
}

func (e *finishEnv) moveIn(sats int64) {
	e.t.Helper()
	_, err := e.w.Buy(usdThird, sats, 0)
	e.ok(err)
	e.until(usdThird, 8)
}

func (e *finishEnv) usd() int64 { return e.w.EVM[usdThird].C.Coins(e.w.EVM[usdThird].Addr) }

func TestDollarVault(t *testing.T) {
	e := dollarEnv(t)
	page := map[string]*wallet.WalletEngine{}
	page[third] = wallet.NewWalletEngine(e.w, third, nodes.EVMConfig(nodes.EVMChains[0], "", "", "").Info, "")
	page[usdThird] = wallet.NewWalletEngine(e.w, usdThird, wallet.USDInfo(page[third].Coin), "")

	// Nothing yet: what moving in takes.
	cash := e.x.Cash(e.w.Account)
	q, err := e.w.BuyQuote(wallet.BuyReq{Chain: usdThird, Sats: 1500*basics.Unit + 25*basics.USDCent})
	e.ok(err)
	if q.Cost != 150025 || q.CostMost != 150025 || q.Fee != 0 || q.Lock != 0 || !q.New || q.Can != min(cash*basics.USDCent, 100_000*basics.Unit) {
		t.Fatalf("the quote: %+v", q)
	}
	_, err = e.w.Buy(usdThird, 1500*basics.Unit+7, 0)
	e.refused(err, "whole cents")
	_, err = e.w.Buy(usdThird, (cash+1)*basics.USDCent, 0)
	e.refused(err, "")
	if s := page[usdThird].Snapshot(); !s.Ready || !s.CanBuy || !s.CanSend || s.Starter != nil || s.Book != nil || s.Price != basics.PerDollar || s.Vault != nil {
		t.Fatalf("the page: %+v", s)
	}

	// Money in: a new vault that starts empty.
	e.ok(page[usdThird].Do(talk.ActionReq{Action: "buy", Sats: 1500*basics.Unit + 25*basics.USDCent}))
	if b := page[usdThird].Snapshot().Buy; b == nil || len(b.Steps) != 3 || b.Steps[0].Text != "Open a vault" || b.Steps[1].Text != "The exchange puts $1,500.25 in" {
		t.Fatalf("under way: %+v", b)
	}
	e.until(usdThird, 8)
	if got := e.agree(usdThird); got != 1500*basics.Unit+25*basics.USDCent || e.x.Cash(e.w.Account) != cash-150025 {
		t.Fatalf("in the vault: %s, cash %s", basics.FmtCoin(got, "USD"), basics.FmtCash(e.x.Cash(e.w.Account)))
	}
	if e.said("Moved $1,500.25 into your vault.") != 1 {
		t.Fatalf("notices: %+v", e.w.NoticeList)
	}
	e.agreeCash()

	// Some of it out again, at once.
	e.ok(page[usdThird].Do(talk.ActionReq{Action: "order", Side: "sell", Sats: 500 * basics.Unit}))
	if got := e.agree(usdThird); got != 1000*basics.Unit+25*basics.USDCent || e.x.Cash(e.w.Account) != cash-100025 {
		t.Fatalf("after moving out: %s, cash %s", basics.FmtCoin(got, "USD"), basics.FmtCash(e.x.Cash(e.w.Account)))
	}
	e.refused(e.w.Order(usdThird, "sell", 5), "whole cents")
	e.refused(e.w.Order(usdThird, "sell", 1001*basics.Unit), "")
	// And back in: the exchange's side has it, so that's at once too.
	e.w.Reads.Sent("")
	say, err := e.w.Buy(usdThird, 500*basics.Unit, 0)
	e.ok(err)
	if say != "Moved $500 into your vault" && say != "Moved $500.00 into your vault" {
		t.Fatalf("said %q", say)
	}

	// Buy Bitcoin with the dollars: a new vault there, paid from here.
	e.w.Reads.Sent("")
	cash = e.x.Cash(e.w.Account)
	const sats = 1_000_000 // 0.01
	bq, err := e.w.BuyQuote(wallet.BuyReq{Chain: "btc", Sats: sats, With: usdThird})
	e.ok(err)
	if bq.Lock == 0 || bq.Add != sats || bq.Can <= 0 || basics.OrderCost(bq.Can, bq.Most) > 150025 {
		t.Fatalf("the quote with dollars: %+v", bq)
	}
	_, err = e.w.BuyWith(wallet.BuyReq{Chain: "btc", Sats: bq.Can + 100_000, With: usdThird})
	e.refused(err, "your vault has $1,500.25 of dollars")
	_, err = e.w.BuyWith(wallet.BuyReq{Chain: "btc", Sats: sats, With: usdThird})
	e.ok(err)
	e.until("btc", 6)
	if got, want := e.agree("btc"), bq.Lock-bq.Fee+sats; got != want {
		t.Fatalf("Bitcoin share %d, want %d", got, want)
	}
	if got, want := e.agree(usdThird), 1500*basics.Unit+25*basics.USDCent-bq.Cost*basics.USDCent; got != want || e.x.Cash(e.w.Account) != cash {
		t.Fatalf("dollars %s, want %s; cash moved %d", basics.FmtCoin(got, "USD"), basics.FmtCoin(want, "USD"), e.x.Cash(e.w.Account)-cash)
	}
	if n, s := e.histOf("buy"); n != 1 || s != sats {
		t.Fatalf("history: %d buys of %d", n, s)
	}

	// Sell half of it into the dollar vault: one swap, at once.
	left := e.agree(usdThird)
	say, err = e.w.SellToDollars("btc", usdThird, sats/2, 0)
	e.ok(err)
	if got, want := e.agree(usdThird), left+basics.OrderCost(sats/2, e.price("btc"))*basics.USDCent; got != want || !strings.Contains(say, "in your vault") || e.x.Cash(e.w.Account) != cash {
		t.Fatalf("dollars %s, want %s; said %q", basics.FmtCoin(got, "USD"), basics.FmtCoin(want, "USD"), say)
	}
	if n, s := e.histOf("sell"); n != 1 || s != sats/2 {
		t.Fatalf("history: %d sales of %d", n, s)
	}
	if n, s := e.histOf("movein"); n != 2 || s != 2000*basics.Unit+25*basics.USDCent {
		t.Fatalf("history: %d moves in, of %s", n, basics.FmtCoin(s, "USD"))
	}

	// Settle: the dollars are in the wallet, at its own address.
	left = e.agree(usdThird)
	e.ok(e.w.Settle(usdThird))
	e.mineAll()
	if _, _, _, closed := e.w.EthVault(usdThird); closed != "settled" || e.usd() != left {
		t.Fatalf("settled %q, the wallet has %s, want %s", closed, basics.FmtCoin(e.usd(), "USD"), basics.FmtCoin(left, "USD"))
	}
	if s := page[usdThird].Snapshot(); s.WalletSats != left {
		t.Fatalf("the page says %s", basics.FmtCoin(s.WalletSats, "USD"))
	}
	// Selling into a vault that isn't open: sold for cash, which then moves in
	// by itself, with the dollars the wallet had.
	e.w.Reads.Sent("")
	say, err = e.w.SellToDollars("btc", usdThird, sats/4, 0)
	e.ok(err)
	if !strings.Contains(say, "moving into your vault") {
		t.Fatalf("said %q", say)
	}
	e.until(usdThird, 8)
	if got, want := e.agree(usdThird), left+basics.OrderCost(sats/4, e.price("btc"))*basics.USDCent; got != want || e.usd() != 0 || e.x.Cash(e.w.Account) != cash {
		t.Fatalf("dollars %s, want %s; the wallet still has %s; cash moved %d", basics.FmtCoin(got, "USD"), basics.FmtCoin(want, "USD"), basics.FmtCoin(e.usd(), "USD"), e.x.Cash(e.w.Account)-cash)
	}
	e.agreeCash()

	// What dollars don't do.
	_, err = e.w.PlaceOrder(usdThird, "buy", 100*basics.Unit, basics.Dollars(1))
	e.refused(err, "")
	_, err = e.w.Send(wallet.SendReq{Chain: usdThird, Address: e.x.EVM[third].Addr, Sats: basics.Unit}, true)
	e.refused(err, "settle it first")
	_, err = e.x.Admin(talk.AdminReq{Chain: usdThird, Price: basics.Dollars(2)})
	if err == nil {
		t.Fatal("the price of a dollar was changed")
	}
	for _, id := range e.x.MakerChains() {
		if id == usdThird {
			t.Fatal("dollars have an order book")
		}
	}
}

// agreeCash: what the wallet's page says about cash is what the exchange has.
func (e *finishEnv) agreeCash() {
	e.t.Helper()
	e.w.Reads.Sent("")
	if got, _, _ := e.w.SeeCash(); got != e.x.Cash(e.w.Account) {
		e.t.Fatalf("the wallet sees %d cents, the exchange has %d", got, e.x.Cash(e.w.Account))
	}
}

// TestDollarsLeaveAlone: with the exchange gone, or cheating, the dollars
// still come out: the newest split counts.
func TestDollarsLeaveAlone(t *testing.T) {
	e := dollarEnv(t)
	e.moveIn(2000 * basics.Unit)
	e.ok(e.w.Order(usdThird, "sell", 1500*basics.Unit))
	e.w.Reads.Sent("")
	_, err := e.w.Buy(usdThird, 1200*basics.Unit, 0)
	e.ok(err)
	share := e.agree(usdThird)
	if share != 1700*basics.Unit {
		t.Fatalf("share %s", basics.FmtCoin(share, "USD"))
	}
	e.ok(e.w.Admin(usdThird, "malicious", 0))
	e.refused(e.w.Settle(usdThird), "won't co-sign")
	e.ok(e.w.Exit(usdThird))
	for i := 0; i < 3; i++ { // the exit; the exchange submits an old split; the wallet the newest
		e.mineAll()
	}
	e.refused(e.w.Claim(usdThird), "still running")
	e.ok(e.ee.MineEth(0, 86400))
	e.x.Tick()
	e.w.Tick()
	e.ok(e.w.Claim(usdThird))
	e.mineAll()
	if _, _, _, closed := e.w.EthVault(usdThird); closed != "finalized" || e.usd() != share {
		t.Fatalf("%q with %s, want %s", closed, basics.FmtCoin(e.usd(), "USD"), basics.FmtCoin(share, "USD"))
	}
}

// TestDollarsSaved: both programs come back from their files, in the middle
// of anything.
func TestDollarsSaved(t *testing.T) {
	e := dollarEnv(t)
	e.moveIn(800 * basics.Unit)
	e.ok(e.w.EthOpen(third, oneCoin/10, false)) // Ethereum's own vault beside it
	e.mineAll()
	for i := 0; i < 3; i++ {
		who := []string{"wallet", "exchange", "both"}[i]
		e.restart(who)
		if xe, eth := e.x.EVM[usdThird], e.x.EVM[third]; xe.Addr != eth.Addr || xe.Price != basics.Dollars(1) {
			t.Fatalf("%s: the exchange's dollars are at %s, its Ethereum at %s", who, xe.Addr, eth.Addr)
		}
		if we, eth := e.w.EVM[usdThird], e.w.EVM[third]; we.Addr != eth.Addr || we.Vault == nil || eth.Vault == nil {
			t.Fatalf("%s: the wallet's dollars are at %s, its Ethereum at %s", who, we.Addr, eth.Addr)
		}
		if got := e.agree(usdThird); got != (800-100*int64(i))*basics.Unit {
			t.Fatalf("%s: %s", who, basics.FmtCoin(got, "USD"))
		}
		e.ok(e.w.Order(usdThird, "sell", 100*basics.Unit))
		e.ok(e.w.Order(third, "sell", 1_000_000))
	}
	sameRecord(t, "exchange", e.x.Record(), func() exchange.XSave { e.restart("exchange"); return e.x.Record() }())
	sameRecord(t, "wallet", e.w.Record(), func() wallet.WSave { e.restart("wallet"); return e.w.Record() }())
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
			e.w.Reads.Sent("")
			cash, had := e.x.Cash(e.w.Account), e.usd()
			_, err := e.w.Buy(usdThird, 300*basics.Unit, 0)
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
			if got := e.agree(usdThird); got != had+300*basics.Unit || e.x.Cash(e.w.Account) != cash-30_000 {
				t.Fatalf("%s: %s in the vault, cash %d less", what, basics.FmtCoin(got, "USD"), cash-e.x.Cash(e.w.Account))
			}
			e.ok(e.w.Settle(usdThird))
			e.mineAll()
			e.mineAll()
		}
	}
	// A buy paid from the vault: the swap's steps lost.
	e.w.Reads.Sent("")
	e.moveIn(1000 * basics.Unit)
	e.w.Reads.Sent("")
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
			e.w.Reads.Sent("")
			cash, usd, btc := e.x.Cash(e.w.Account), e.agree(usdThird), e.agree("btc")
			lost := e.line.lost
			q, err := e.w.BuyQuote(wallet.BuyReq{Chain: "btc", Sats: 300_000, With: usdThird})
			e.ok(err)
			_, err = e.w.BuyWith(wallet.BuyReq{Chain: "btc", Sats: 300_000, With: usdThird})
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
			if u, b := e.agree(usdThird), e.agree("btc"); u != usd-q.Cost*basics.USDCent || b != btc+300_000-q.Fee || e.x.Cash(e.w.Account) != cash {
				t.Fatalf("%s: paid %s of %s, got %d, cash moved %d", what, basics.FmtCoin(usd-u, "USD"), basics.FmtCash(q.Cost), b-btc, e.x.Cash(e.w.Account)-cash)
			}
		}
	}
}

// TestDollarsTower: the wallet is closed when the exchange submits an old
// split of the dollar vault. The watchtower answers.
func TestDollarsTower(t *testing.T) {
	e := dollarEnv(t)
	tw, err := watchtower.NewTower(nil, nil)
	e.ok(err)
	e.ok(e.ee.FundAddress(tw.AttachEVM(third, e.ee.Endpoint()), basics.Unit))
	srv := httptest.NewServer(tw.Handler())
	t.Cleanup(srv.Close)
	e.w.UseTower(srv.URL)
	e.moveIn(900 * basics.Unit)
	e.ok(e.w.Order(usdThird, "sell", 400*basics.Unit))
	e.w.Reads.Sent("")
	_, err = e.w.Buy(usdThird, 300*basics.Unit, 0)
	e.ok(err)
	share := e.agree(usdThird)
	e.ok(e.w.Admin(usdThird, "malicious", 0))
	e.ok(e.w.Exit(usdThird))
	for i := 0; i < 3; i++ { // the wallet is closed
		e.ok(e.ee.MineEth(1, 0))
		e.x.Tick()
		tw.Tick()
	}
	if !towerSaid(tw, e.w.Account, "submitted your newest state") {
		t.Fatalf("the watchtower didn't submit: %v", tw.Wallets[e.w.Account].Events)
	}
	e.ok(e.ee.MineEth(0, 86400))
	e.w.Tick()
	e.ok(e.w.Claim(usdThird))
	e.mineAll()
	if e.usd() != share {
		t.Fatalf("the wallet has %s, want %s", basics.FmtCoin(e.usd(), "USD"), basics.FmtCoin(share, "USD"))
	}
	// Its file: the vault and nothing of Ethereum's twice.
	f := filepath.Join(t.TempDir(), "watchtower.json")
	tw.SaveTo(f)
	tw.Save()
	t2, err := watchtower.NewTower(nil, nil)
	e.ok(err)
	t2.AttachEVM(third, e.ee.Endpoint())
	_, err = t2.Load(f)
	e.ok(err)
	if te := t2.EVM[usdThird]; te.C.Sender != te.Addr(t2) || te.C.Sender != tw.EVM[usdThird].C.Sender || t2.Addr != tw.Addr {
		t.Fatal("the watchtower's dollars have another key after loading")
	}
}

// TestDollarsPublic: on a public network the exchange puts the contract there,
// makes its test dollars, and every transaction is signed by the programs.
func TestDollarsPublic(t *testing.T) {
	buyAtOnce(t)
	s := newPublicEnv(t, 3600)
	xu, wu := s.x.EVM[usdThird], s.w.EVM[usdThird]
	if xu == nil || wu == nil {
		t.Fatal("no dollars on a public network")
	}
	_, err := s.w.BuyQuote(wallet.BuyReq{Chain: usdThird, Sats: basics.Unit})
	s.refused(err, "")
	s.faucet(s.xe.Addr, oneCoin)
	s.faucet(s.we.Addr, oneCoin)
	for i := 0; !wu.Checked || !xu.Stocked; i++ {
		if i > 20 {
			t.Fatalf("not ready: exchange %q, dollars %q, wallet %q", s.xe.SetupNote, xu.SetupNote, wu.SetupNote)
		}
		s.tick()
	}
	if st := s.p.Status(); st.Eth.USDContract != xu.C.Contract || !strings.EqualFold(wu.C.Contract, xu.C.Contract) || nodes.KeptUSDContract(s.p.File) != xu.C.Contract {
		t.Fatalf("contract: chains %s, exchange %s, wallet %s", st.Eth.USDContract, xu.C.Contract, wu.C.Contract)
	}
	if _, err := s.w.AddCash(); err != nil {
		t.Fatal(err)
	}
	s.w.Reads.Sent("")
	_, err = s.w.Buy(usdThird, 250*basics.Unit, 0)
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
	s.ok(s.w.Settle(usdThird))
	s.tick()
	if got := wu.C.Coins(wu.Addr); got != 250*basics.Unit {
		t.Fatalf("the wallet has %s", basics.FmtCoin(got, "USD"))
	}
	// The next vault takes them along (the permit), and an exit brings them back.
	s.w.Reads.Sent("")
	_, err = s.w.Buy(usdThird, 50*basics.Unit, 0)
	s.ok(err)
	for i := 0; s.buyNow(usdThird).End == ""; i++ {
		if i > 10 {
			t.Fatalf("not done: %+v", s.buyNow(usdThird))
		}
		s.tick()
	}
	if u, _, _, _ := s.w.EthVault(usdThird); u != 300*basics.Unit || wu.C.Coins(wu.Addr) != 0 {
		t.Fatalf("%s in the vault, %s beside it", basics.FmtCoin(u, "USD"), basics.FmtCoin(wu.C.Coins(wu.Addr), "USD"))
	}
	s.ok(s.w.Admin(usdThird, "offline", 0))
	s.ok(s.w.Exit(usdThird))
	s.tick()
	s.tick()
	nodeCall(t, s.url, "evm_increaseTime", 3601)
	nodeCall(t, s.url, "evm_mine")
	s.w.Tick()
	s.ok(s.w.Claim(usdThird))
	s.tick()
	if got := wu.C.Coins(wu.Addr); got != 300*basics.Unit {
		t.Fatalf("after the exit the wallet has %s", basics.FmtCoin(got, "USD"))
	}
}

// TestDollarsShared: on a shared server every request is signed, a dollar
// vault belongs to the wallet whose Ethereum key opened it, and nobody else
// can move or register it.
func TestDollarsShared(t *testing.T) {
	e := dollarEnv(t)
	e.x.Shared()
	mallory, err := wallet.NewWallet(e.w.Base, nil, nil)
	e.ok(err)
	mallory.SetName("mallory")
	mallory.AttachEVM(third, e.ee.Endpoint())

	// The vault is on the chain, but the wallet hasn't registered it yet.
	_, err = e.w.Buy(usdThird, 500*basics.Unit, 0)
	e.ok(err)
	e.ok(e.ee.MineEth(1, 0))
	mine, mc := e.w.EVM[usdThird], mallory.EVM[usdThird]
	n := mine.C.OpenedID(mine.Vault.OpenTx, mine.Vault.ID) // (on Solana the number isn't known before)
	id := rules.EthVaultKey(false, n)
	claim := mc.C.SignClaim(mc.Key, n, mallory.Account)
	expectRefused(t, mallory.Call("/v1/eth/open", talk.EthOpenReq{Account: mallory.Account, VaultID: id, Chain: usdThird, Claim: claim}, &talk.EthStateOffer{}), "isn't yours")
	e.until(usdThird, 8)
	if got := e.agree(usdThird); got != 500*basics.Unit {
		t.Fatalf("moved in %s", basics.FmtCoin(got, "USD"))
	}

	expectRefused(t, mallory.Call("/v1/eth/order", talk.EthOrderReq{VaultID: id, Side: "sell", Sats: 100 * basics.Unit, Chain: usdThird}, &talk.EthStateOffer{}), "isn't yours")
	expectRefused(t, mallory.Call("/v1/eth/settle", talk.EthSettleReq{VaultID: id, Chain: usdThird}, &talk.EthSettleResp{}), "isn't yours")

	// The owner's vault works as anywhere: buy with it, sell into it, settle.
	_, err = e.w.BuyWith(wallet.BuyReq{Chain: "btc", Sats: 500_000, With: usdThird})
	e.ok(err)
	e.until("btc", 6)
	_, err = e.w.SellToDollars("btc", usdThird, 200_000, 0)
	e.ok(err)
	share := e.agree(usdThird)
	e.ok(e.w.Settle(usdThird))
	e.mineAll()
	if e.usd() != share {
		t.Fatalf("the wallet has %s, want %s", basics.FmtCoin(e.usd(), "USD"), basics.FmtCoin(share, "USD"))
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
	e.moveIn(1000 * basics.Unit)
	early := read()
	e.ok(e.w.Order(usdThird, "sell", 100*basics.Unit))
	e.w.Reads.Sent("")
	_, err := e.w.BuyWith(wallet.BuyReq{Chain: "btc", Sats: 400_000, With: usdThird})
	e.ok(err)
	e.until("btc", 6)
	want := e.agree(usdThird)
	for what, data := range map[string][]byte{"early": early, "no vault": empty} {
		e.ok(os.WriteFile(file, data, 0o600))
		e.restartWallet()
		e.w.Tick()
		e.w.Tick()
		if got := e.agree(usdThird); got != want {
			t.Fatalf("%s: %s in the vault, want %s", what, basics.FmtCoin(got, "USD"), basics.FmtCoin(want, "USD"))
		}
		e.ok(e.w.Order(usdThird, "sell", 10*basics.Unit)) // and it goes on
		want -= 10 * basics.Unit
		e.agree(usdThird)
	}
	e.ok(e.w.Settle(usdThird))
	e.mineAll()
	if e.usd() != want {
		t.Fatalf("the wallet has %s, want %s", basics.FmtCoin(e.usd(), "USD"), basics.FmtCoin(want, "USD"))
	}
}

// TestDollarsReserves: the proof of reserves counts the dollars in vaults, and
// a wallet notices when they're left out.
func TestDollarsReserves(t *testing.T) {
	e := dollarEnv(t)
	e.moveIn(700 * basics.Unit)
	e.ok(e.w.Order(usdThird, "sell", 200*basics.Unit))
	on, rec := true, map[bool]string{true: "", false: third}[third == basics.SolID] // (Solana can't have the record)
	_, err := e.x.ReservesSet(exchange.ReservesSetReq{On: &on, Chain: &rec})
	e.ok(err)
	check := func() map[string]wallet.ReserveItem {
		t.Helper()
		_, err := e.x.ReservesSet(exchange.ReservesSetReq{Now: true})
		e.ok(err)
		e.mineAll()
		e.x.Tick()
		e.w.CheckReserves()
		c := e.w.Reserves().Check
		if c == nil {
			t.Fatalf("no check: %+v", e.w.Reserves())
		}
		out := map[string]wallet.ReserveItem{}
		for _, it := range c.Items {
			out[it.What] = it
		}
		return out
	}
	got, name := check(), nodes.EVMName(usdThird)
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
	e.x.Snaps.Cheat = func(ls map[string]*rules.ReserveLeaf, _ *[]rules.ReserveAsset) {
		for _, l := range ls {
			var keep []rules.ReserveVault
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
	was := nodes.SetupEvery
	nodes.SetupEvery = 0
	t.Cleanup(func() { nodes.SetupEvery = was })
	e := newTwo(t)
	south := e.at("South")
	move := func(w *wallet.Wallet, sats int64) {
		t.Helper()
		for i := 0; i < 3; i++ {
			_, err := w.AddCash()
			e.ok(err)
		}
		w.Reads.Sent("")
		makeDollars(t, usdThird, w, map[bool]*exchange.Exchange{true: e.x, false: e.south}[w == e.w], e.mineAll)
		_, err := w.Buy(usdThird, sats, 0)
		e.ok(err)
		now := func() wallet.WBuy {
			w.Mu.Lock()
			defer w.Mu.Unlock()
			if b := w.Buys[usdThird]; b != nil {
				return *b
			}
			return wallet.WBuy{End: "done at once", OK: true}
		}
		for n := 0; n < 8 && now().End == ""; n++ {
			e.mineAll()
		}
		if b := now(); !b.OK {
			t.Fatalf("not moved: %+v", b)
		}
	}
	move(e.w, 400*basics.Unit)
	move(south, 300*basics.Unit)
	if a, b := e.sharesOf(e.w, usdThird), e.sharesOf(south, usdThird); a != 400*basics.Unit || b != 300*basics.Unit {
		t.Fatalf("shares %s and %s", basics.FmtCoin(a, "USD"), basics.FmtCoin(b, "USD"))
	}
	if a, b := e.w.EVM[usdThird], south.EVM[usdThird]; a.C.Contract != b.C.Contract || a.Vault.ID.Cmp(b.Vault.ID) == 0 {
		t.Fatalf("contracts %s, %s; vaults %s, %s", a.C.Contract, b.C.Contract, a.Vault.ID, b.Vault.ID)
	}
	// Settled at one, then moved into the other: the wallet's own dollars go along.
	e.ok(e.w.Settle(usdThird))
	e.mineAll()
	if got := e.w.EVM[usdThird].C.Coins(e.w.EVM[usdThird].Addr); got != 400*basics.Unit {
		t.Fatalf("in the wallet: %s", basics.FmtCoin(got, "USD"))
	}
	e.ok(south.Settle(usdThird))
	e.mineAll()
	move(south, 100*basics.Unit)
	if got := e.sharesOf(south, usdThird); got != 800*basics.Unit {
		t.Fatalf("at South: %s, want $800", basics.FmtCoin(got, "USD"))
	}
}
