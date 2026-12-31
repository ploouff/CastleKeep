//go:build !js

package main

// One wallet at two exchanges, North and South, on the same test chains.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/demo"
	"castlekeep-console/door"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
	"castlekeep-console/watchtower"
)

type twoEnv struct {
	*splitAll
	south *exchange.Exchange
	line  *badLine
	srv   *httptest.Server // South's
	dir   string
	gone  bool // South's program has stopped
	list  []talk.ExchangeEntry
	stuck atomic.Pointer[chan struct{}] // while set, South takes requests and doesn't answer
}

func (e *twoEnv) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if c := e.stuck.Load(); c != nil {
		<-*c
	}
	e.line.ServeHTTP(w, r)
}

func newTwo(t *testing.T) *twoEnv {
	s := newSplitAll(t)
	e := &twoEnv{splitAll: s, dir: t.TempDir()}
	cfgs, rpc := e.conns()
	x, err := exchange.NewExchange(cfgs, rpc)
	s.ok(err)
	x.SetName("South")
	addr := x.AttachEVM(third, s.ee.Endpoint(), s.ee.Cfg.DefaultPrice)
	for id, eng := range map[string]*demo.UTXOEngine{"btc": s.btc, "ltc": s.ltc} {
		op, err := eng.Faucet(x.WalletScript(id), 10*basics.Unit)
		s.ok(err)
		x.AddCoins(id, op, 10*basics.Unit)
	}
	s.ok(s.ee.FundAddress(addr, 10*basics.Unit))
	e.south, e.line = x, &badLine{h: x.Handler()}
	e.srv = httptest.NewServer(e)
	t.Cleanup(e.srv.Close)
	north := s.x.About()
	e.list = []talk.ExchangeEntry{{ID: north.ID, Name: north.Name, URL: s.w.Base, Path: exchange.FirstPath}, {ID: x.About().ID, Name: "South", URL: e.srv.URL, Path: "/x/south"}}
	was := wallet.KnockEvery
	wallet.KnockEvery = 0
	t.Cleanup(func() { wallet.KnockEvery = was })
	s.w.List.Ask = func() ([]talk.ExchangeEntry, error) { return e.list, nil }
	s.w.SaveTo(filepath.Join(e.dir, "wallet.json"))
	s.ok(s.w.FindExchanges())
	e.mineAll()
	return e
}

func (e *twoEnv) conns() (map[string]nodes.UTXOConfig, map[string]string) {
	return map[string]nodes.UTXOConfig{"btc": e.btc.Cfg, "ltc": e.ltc.Cfg}, map[string]string{"btc": e.btc.RPCAddr(), "ltc": e.ltc.RPCAddr()}
}

func (e *twoEnv) at(name string) *wallet.Wallet {
	e.t.Helper()
	for _, w := range e.w.Everywhere() {
		if w.About().Name == name {
			return w
		}
	}
	e.t.Fatalf("the wallet doesn't use %s", name)
	return nil
}

func (e *twoEnv) mineAll() {
	e.t.Helper()
	e.splitAll.mineAll()
	if !e.gone {
		e.south.Tick()
	}
	e.w.Tick()
}

func (e *twoEnv) sharesOf(w *wallet.Wallet, chain string) int64 {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	return w.InVaults()[chain]
}

func (e *twoEnv) restartWallet() {
	e.t.Helper()
	cfgs, rpc := e.conns()
	w, err := wallet.NewWallet(e.w.Base, cfgs, rpc)
	e.ok(err)
	w.AttachEVM(third, e.ee.Endpoint())
	ask := e.w.List.Ask
	e.w.Save()
	loaded, err := w.Load(filepath.Join(e.dir, "wallet.json"))
	e.ok(err)
	if !loaded {
		e.t.Fatal("the wallet's file wasn't there")
	}
	e.w.Mu.Lock()
	before := e.w.Record()
	e.w.Mu.Unlock()
	sameRecord(e.t, "wallet", before, w.Record())
	w.List.Ask = ask
	w.SaveTo(filepath.Join(e.dir, "wallet.json"))
	e.w = w
}

func (e *twoEnv) page() http.Handler {
	cfgs, _ := e.conns()
	ep := e.ee.Endpoint()
	engines := wallet.WalletEngines(e.w, cfgs, map[string]*nodes.EthEndpoint{third: &ep}, "http://127.0.0.1:1", true, func(string) {})
	return &exchangePages{w: e.w, engines: engines, pages: map[string]http.Handler{}}
}

func ask(t *testing.T, h http.Handler, method, url string, body, out any) {
	t.Helper()
	b, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, url, bytes.NewReader(b)))
	if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
		t.Fatalf("%s: %v: %s", url, err, rec.Body)
	}
}

func TestTwoExchanges(t *testing.T) {
	e := newTwo(t)
	north, south := e.at("North"), e.at("South")
	if north != e.w || south.Key != "x1" || len(e.w.Everywhere()) != 2 {
		t.Fatalf("%d exchanges, South is %q", len(e.w.Everywhere()), south.Key)
	}
	e.ok(e.w.FindExchanges()) // the same list again changes nothing
	if len(e.w.Everywhere()) != 2 {
		t.Fatal("an exchange was taken in twice")
	}
	if south.Account == north.Account || bytes.Equal(basics.Xonly(south.AcctKey), basics.Xonly(north.AcctKey)) {
		t.Fatal("both exchanges see the same account or key")
	}

	// The wallet has one coin of 2 BTC: the deposit at South is made from the
	// change of the one at North, all in one block.
	e.ok(north.Open("btc", basics.Unit/2))
	e.ok(south.Open("btc", basics.Unit/4))
	if len(e.w.Chains["btc"].Coins) != len(south.Chains["btc"].Coins) {
		t.Fatal("two purses")
	}
	e.ok(north.EthOpen("eth", basics.Unit/2, false)) // both in one block, and both guess the same number
	e.ok(south.EthOpen("eth", basics.Unit/4, false))
	if a, b := north.EVM["eth"].Vault.ID, south.EVM["eth"].Vault.ID; a.Cmp(b) != 0 {
		t.Logf("(guessed different numbers: %s and %s)", a, b)
	}
	if south.Exit("eth") == nil {
		t.Fatal("an exit before the vault's number was certain")
	}
	e.mineAll()
	e.mineAll()
	if a, b := north.EVM["eth"].Vault, south.EVM["eth"].Vault; a.ID.Cmp(b.ID) == 0 || len(a.States) != 1 || len(b.States) != 1 ||
		a.Latest().UserSats != basics.Unit/2 || b.Latest().UserSats != basics.Unit/4 {
		t.Fatalf("Ethereum vaults: %s with %d states, %s with %d", a.ID, len(a.States), b.ID, len(b.States))
	}

	// Trades and cash at each are apart.
	e.ok(north.Order("btc", "sell", basics.Unit/10))
	e.ok(south.Order("eth", "sell", basics.Unit/20))
	e.ok(south.Order("btc", "sell", basics.Unit/100))
	pb, pe := e.btc.Cfg.DefaultPrice, e.ee.Cfg.DefaultPrice
	nc, _, _ := north.SeeCash()
	sc, _, _ := south.SeeCash()
	if nc != basics.OrderCost(basics.Unit/10, pb) || sc != basics.OrderCost(basics.Unit/20, pe)+basics.OrderCost(basics.Unit/100, pb) {
		t.Fatalf("cash %d at North and %d at South", nc, sc)
	}
	if e.x.CashOf[south.Account] != 0 || e.south.CashOf[north.Account] != 0 {
		t.Fatal("cash at the wrong exchange")
	}

	// The page: the same total whichever exchange it shows.
	page := e.page()
	var a, b talk.AccountView
	ask(t, page, "GET", "/api/account", nil, &a)
	ask(t, page, "GET", "/api/account?ex=x1", nil, &b)
	if a.CashCents != nc || b.CashCents != sc || a.TotalCents != b.TotalCents || len(a.Elsewhere) != 1 || a.Elsewhere[0].Name != "South" || b.Elsewhere[0].Name != "North" {
		t.Fatalf("accounts differ:\n%+v\n%+v", a, b)
	}
	want := nc + sc
	for _, id := range []string{"btc", "ltc", "eth"} {
		bal, p := e.w.Balance, map[string]int64{"btc": pb, "ltc": e.ltc.Cfg.DefaultPrice, "eth": pe}[id]
		if id == "eth" {
			bal = e.w.EthBalance
		}
		want += basics.OrderCost(bal(id)+e.sharesOf(north, id)+e.sharesOf(south, id), p)
	}
	if a.TotalCents != want {
		t.Fatalf("the account's total is %d, want %d", a.TotalCents, want)
	}
	var hist wallet.HistoryView
	ask(t, page, "GET", "/api/history?ex=x1", nil, &hist)
	at := map[string]int{}
	for _, h := range hist.Entries {
		at[hist.Names[h.At]]++
	}
	if at["North"] != 1 || at["South"] != 2 {
		t.Fatalf("history by exchange: %v", at)
	}
	var bad struct{ Error string }
	if ask(t, page, "GET", "/api/account?ex=x9", nil, &bad); bad.Error == "" {
		t.Fatal("an unknown exchange got an answer")
	}

	// Orders: both exchanges number theirs from 1.
	n1, err := north.PlaceOrder("btc", "sell", 2*pb, basics.Unit/100)
	e.ok(err)
	s1, err := south.PlaceOrder("btc", "sell", 2*pb, basics.Unit/50)
	e.ok(err)
	all := e.w.MyOrders().Orders
	if n1 != s1 || len(all) != 2 || all[0].ExName != "North" || all[1].ExName != "South" || all[1].Left != basics.Unit/50 {
		t.Fatalf("orders #%d and #%d: %+v", n1, s1, all)
	}
	e.ok(south.CancelOrder(s1))
	if all = e.w.MyOrders().Orders; len(all) != 1 || all[0].ExName != "North" {
		t.Fatalf("after cancelling South's: %+v", all)
	}

	// Everything is there again after a restart, and it carries on.
	e.restartWallet()
	north, south = e.at("North"), e.at("South")
	if north.Chains["btc"].Purse != south.Chains["btc"].Purse {
		t.Fatal("two purses after loading")
	}
	e.ok(south.Order("btc", "buy", basics.Unit/100))
	e.ok(north.Order("btc", "buy", basics.Unit/100))

	// Settle at one, exit alone at the other.
	e.ok(north.Settle("btc"))
	e.ok(south.Exit("eth"))
	e.mineAll()
	e.ok(e.ee.MineEth(0, 86400))
	e.mineAll()
	e.ok(south.Claim("eth"))
	e.mineAll()
	if north.Chains["btc"].Vault.Closed == "" || south.Chains["btc"].Vault.Closed != "" || south.EVM["eth"].Vault.Closed == "" || north.EVM["eth"].Vault.Closed != "" {
		t.Fatal("the wrong vault closed")
	}
	e.ok(north.Order("eth", "sell", basics.Unit/100))
}

func TestTwoExchangesPrices(t *testing.T) {
	e := newTwo(t)
	north, south := e.at("North"), e.at("South")
	e.ok(north.Admin("btc", "", basics.Dollars(60_000)))
	e.ok(south.Admin("btc", "", basics.Dollars(60_600)))
	for _, w := range []*wallet.Wallet{north, south} {
		_, err := w.AddCash()
		e.ok(err)
	}
	// Buying: North is cheaper. Selling: only where there's a vault.
	o := e.w.Offers("btc", "buy", basics.Unit/10, "")
	if len(o) != 2 || !o[0].Best || o[1].Best || !o[0].Can || !o[1].Can || o[1].Worse <= 0 || o[0].Vault != "" || *o[0].Cash != talk.TestCashCents {
		t.Fatalf("buying: %+v", o)
	}
	if want := basics.OrderCost(basics.Unit/10, basics.Dollars(60_000)) + basics.OrderCost(o[0].Fee, basics.Dollars(60_000)); o[0].Total != want || o[0].Fee == 0 {
		t.Fatalf("buying costs %d at North, want %d", o[0].Total, want)
	}
	e.ok(north.Open("btc", basics.Unit/2))
	e.mineAll()
	o = e.w.Offers("btc", "sell", basics.Unit/10, "")
	if !o[0].Best || !o[0].Can || o[1].Can || o[1].Best || o[1].Worse >= 0 || !strings.Contains(o[1].Why, "no vault") {
		t.Fatalf("selling with a vault at North only: %+v", o)
	}
	e.ok(south.Open("btc", basics.Unit/2))
	e.mineAll()
	if o = e.w.Offers("btc", "sell", basics.Unit/10, ""); o[0].Best || !o[1].Best || o[0].Worse != 6_000 {
		t.Fatalf("selling with a vault at both: %+v", o)
	}
	if o = e.w.Offers("btc", "sell", basics.Unit, ""); o[0].Can || o[1].Can || !o[1].Best {
		t.Fatalf("selling more than either vault holds: %+v", o)
	}

	// The page remembers which one it shows, and to pick the best.
	page := e.page()
	var v wallet.ExchangesView
	ask(t, page, "POST", "/api/exchanges", wallet.ExchangesReq{Op: "pick", Key: "x1"}, &v)
	ask(t, page, "POST", "/api/exchanges?chain=btc&side=sell&sats=10000000", wallet.ExchangesReq{Op: "auto", On: true}, &v)
	if v.Picked != "x1" || !v.Auto || len(v.List) != 2 || !v.List[1].Best || v.Error != "" {
		t.Fatalf("%+v", v)
	}
	ask(t, page, "POST", "/api/exchanges", wallet.ExchangesReq{Op: "pick", Key: "x7"}, &v)
	if v.Error == "" || v.Picked != "x1" {
		t.Fatalf("picked an exchange that isn't there: %+v", v)
	}
	e.restartWallet()
	if e.w.Picked != "x1" || !e.w.AutoBest {
		t.Fatal("the choice wasn't saved")
	}
}

func TestTwoExchangesOneDown(t *testing.T) {
	e := newTwo(t)
	north, south := e.at("North"), e.at("South")
	e.ok(north.Open("btc", basics.Unit/2))
	e.mineAll()
	e.ok(south.Open("btc", basics.Unit/2))
	e.mineAll()
	e.ok(south.Order("btc", "sell", basics.Unit/10))
	south.SeeCash()

	// South takes requests and never answers. The first one waits; after
	// that the wallet leaves it alone, and North isn't held up.
	was, about := wallet.ManyClient.Timeout, wallet.AboutClient.Timeout
	wallet.ManyClient.Timeout, wallet.AboutClient.Timeout = 300*time.Millisecond, 300*time.Millisecond
	stuck := make(chan struct{})
	e.stuck.Store(&stuck)
	defer func() {
		wallet.ManyClient.Timeout, wallet.AboutClient.Timeout = was, about
		if e.stuck.Swap(nil) != nil {
			close(stuck)
		}
	}()
	e.refused(south.Order("btc", "sell", basics.Unit/10), "Couldn't reach")
	if south.Quiet.Load() == nil || north.Quiet.Load() != nil {
		t.Fatal("the wrong exchange is quiet")
	}
	begin := time.Now()
	for i := 0; i < 5; i++ {
		e.w.Tick()
		e.refused(south.Order("btc", "sell", basics.Unit/10), "isn't answering")
		e.ok(north.Order("btc", "sell", basics.Unit/100))
	}
	if took := time.Since(begin); took > 5*time.Second {
		t.Fatalf("five rounds at North took %s while South hangs", took)
	}
	o := e.w.Offers("btc", "sell", basics.Unit/100, "")
	if o[1].Down == "" || o[1].Can || !o[0].Best || o[1].Cash == nil {
		t.Fatalf("with South down: %+v", o)
	}
	var a talk.AccountView
	ask(t, e.page(), "GET", "/api/account", nil, &a)
	if a.Old || !a.Elsewhere[0].Down || a.Elsewhere[0].CashCents != basics.OrderCost(basics.Unit/10, e.btc.Cfg.DefaultPrice) {
		t.Fatalf("South's cash as last seen: %+v", a.Elsewhere)
	}

	// It answers again: the wallet notices by itself.
	e.stuck.Store(nil)
	close(stuck)
	wallet.ManyClient.Timeout = was
	wallet.AboutClient.Timeout = about
	for i := 0; south.Quiet.Load() != nil; i++ {
		if i > 100 {
			t.Fatal("the wallet didn't notice South is back")
		}
		south.Knock(true)
		time.Sleep(20 * time.Millisecond)
	}
	e.ok(south.Order("btc", "sell", basics.Unit/10))

	// South is gone for good: North goes on, and the vault at South pays out
	// after an exit without it.
	share := south.Chains["btc"].Vault.Latest().UserSats
	e.srv.Close()
	e.gone = true
	e.ok(south.Exit("btc"))
	e.mineAll()
	e.ok(north.Order("btc", "sell", basics.Unit/100))
	before := e.w.Balance("btc")
	for i := int64(0); i <= south.Chains["btc"].Cfg.ExitDelay; i++ {
		e.ok(e.btc.Mine(1))
	}
	e.w.Tick()
	e.ok(south.Claim("btc"))
	e.mineAll()
	if got := e.w.Balance("btc") - before; south.Chains["btc"].Vault.Closed == "" || got < share-5000 {
		t.Fatalf("the exit from South paid %d of %d", got, share)
	}
	if north.Chains["btc"].Vault.Closed != "" {
		t.Fatal("North's vault closed too")
	}
}

// Files of wallets with one exchange load as before, and one with two can be
// read by nobody but its owner's keys: the request a wallet signs for one
// exchange is no use at the other.
func TestTwoExchangesKeys(t *testing.T) {
	e := newTwo(t)
	north, south := e.at("North"), e.at("South")
	e.x.Shared()
	e.south.Shared()
	_, err := south.AddCash()
	e.ok(err)
	body, _ := json.Marshal(talk.CashReq{Account: south.Account})
	h := door.SignedHeaders(south.Account, north.AcctKey)("/v1/cash", body) // North can only ever see north's key sign
	if code, out := rawPost(t, e.srv.URL+"/v1/cash", body, h); code == http.StatusOK || !strings.Contains(out, "another wallet") {
		t.Fatalf("South took a request signed with North's key: %d %s", code, out)
	}
	rec := e.w.Record()
	if len(rec.Exchanges) != 1 || rec.Exchanges[0].Wallet.AcctKey == "" {
		t.Fatalf("%+v", rec.Exchanges)
	}
	for _, c := range rec.Exchanges[0].Wallet.Chains {
		if c.Key != "" || c.Seed != nil || c.Coins != nil {
			t.Fatal("the coins are saved twice")
		}
	}
}

// The watchtower knows the wallet at each exchange as a wallet of its own.
func TestTwoExchangesTower(t *testing.T) {
	e := newTwo(t)
	north, south := e.at("North"), e.at("South")
	cfgs, rpc := e.conns()
	tw, err := watchtower.NewTower(cfgs, rpc)
	e.ok(err)
	tw.AttachEVM("eth", e.ee.Endpoint())
	srv := httptest.NewServer(tw.Handler())
	t.Cleanup(srv.Close)
	e.ok(north.Open("btc", basics.Unit/2))
	e.mineAll()
	e.ok(south.Open("btc", basics.Unit/2))
	e.w.UseTower(srv.URL)
	e.mineAll()
	e.ok(north.Order("btc", "sell", basics.Unit/10))
	e.ok(south.Order("btc", "sell", basics.Unit/5))
	e.mineAll()
	if len(tw.Wallets) != 2 {
		t.Fatalf("the watchtower has %d wallets, want 2", len(tw.Wallets))
	}
	for _, w := range []*wallet.Wallet{north, south} {
		if w.TowerURL() == "" || w.TowerErr != "" {
			t.Fatalf("%s: watchtower %q, error %q", w.About().Name, w.TowerURL(), w.TowerErr)
		}
	}
	e.ok(e.w.StopTower())
	if len(tw.Wallets) != 0 || south.TowerURL() != "" {
		t.Fatal("the watchtower still has a wallet")
	}
}

// TestExchangePass: the browser wallet's site passes /x/<name>/... on to that
// exchange, as the chains program lists it, and to nothing else. Also how many
// exchanges go run . start runs.
func TestExchangePass(t *testing.T) {
	south := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "south got ", r.URL.Path)
	}))
	defer south.Close()
	list := []talk.ExchangeEntry{{ID: "id1", Name: "North", URL: "http://127.0.0.1:1", Path: exchange.FirstPath}, {ID: "id2", Name: "South", URL: south.URL, Path: "/x/south"}}
	chains := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { door.WriteJSON(w, list) }))
	defer chains.Close()
	h := exchangePass(chains.URL)
	for path, want := range map[string]string{
		"/x/south/v1/about": "south got /v1/about",
		"/x/southern/v1":    "isn't running",
		"/x/east/v1/about":  "isn't running",
		"/x/":               "isn't running",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("POST", path, nil))
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("%s: %s", path, rec.Body)
		}
	}

	dir := t.TempDir()
	if n := exchangesToRun(dir, true); n != 2 {
		t.Fatalf("%d on private chains", n)
	}
	if n := exchangesToRun(dir, false); n != 1 {
		t.Fatalf("%d on public networks", n)
	}
	os.MkdirAll(filepath.Join(dir, publicFolder), 0o700)
	os.WriteFile(filepath.Join(dir, publicFolder, exchange.ExchangeFile("South")), nil, 0o600)
	if n := exchangesToRun(dir, false); n != 2 {
		t.Fatalf("%d with South's file there", n)
	}
}
