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
)

type twoEnv struct {
	*splitAll
	south *Exchange
	line  *badLine
	srv   *httptest.Server // South's
	dir   string
	gone  bool // South's program has stopped
	list  []ExchangeEntry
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
	x, err := NewExchange(cfgs, rpc)
	s.ok(err)
	x.SetName("South")
	addr := x.AttachEVM(third, s.ee.Endpoint(), s.ee.cfg.DefaultPrice)
	for id, eng := range map[string]*UTXOEngine{"btc": s.btc, "ltc": s.ltc} {
		op, err := eng.Faucet(x.WalletScript(id), 10*unit)
		s.ok(err)
		x.AddCoins(id, op, 10*unit)
	}
	s.ok(s.ee.FundAddress(addr, 10*unit))
	e.south, e.line = x, &badLine{h: x.Handler()}
	e.srv = httptest.NewServer(e)
	t.Cleanup(e.srv.Close)
	north := s.x.About()
	e.list = []ExchangeEntry{{north.ID, north.Name, s.w.base, firstPath}, {x.About().ID, "South", e.srv.URL, "/x/south"}}
	was := knockEvery
	knockEvery = 0
	t.Cleanup(func() { knockEvery = was })
	s.w.list.ask = func() ([]ExchangeEntry, error) { return e.list, nil }
	s.w.SaveTo(filepath.Join(e.dir, "wallet.json"))
	s.ok(s.w.FindExchanges())
	e.mineAll()
	return e
}

func (e *twoEnv) conns() (map[string]UTXOConfig, map[string]string) {
	return map[string]UTXOConfig{"btc": e.btc.cfg, "ltc": e.ltc.cfg}, map[string]string{"btc": e.btc.RPCAddr(), "ltc": e.ltc.RPCAddr()}
}

func (e *twoEnv) at(name string) *Wallet {
	e.t.Helper()
	for _, w := range e.w.everywhere() {
		if w.about().Name == name {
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

func (e *twoEnv) sharesOf(w *Wallet, chain string) int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.inVaults()[chain]
}

func (e *twoEnv) restartWallet() {
	e.t.Helper()
	cfgs, rpc := e.conns()
	w, err := NewWallet(e.w.base, cfgs, rpc)
	e.ok(err)
	w.AttachEVM(third, e.ee.Endpoint())
	ask := e.w.list.ask
	e.w.Save()
	loaded, err := w.Load(filepath.Join(e.dir, "wallet.json"))
	e.ok(err)
	if !loaded {
		e.t.Fatal("the wallet's file wasn't there")
	}
	e.w.mu.Lock()
	before := e.w.record()
	e.w.mu.Unlock()
	sameRecord(e.t, "wallet", before, w.record())
	w.list.ask = ask
	w.SaveTo(filepath.Join(e.dir, "wallet.json"))
	e.w = w
}

func (e *twoEnv) page() http.Handler {
	cfgs, _ := e.conns()
	ep := e.ee.Endpoint()
	engines := walletEngines(e.w, cfgs, map[string]*EthEndpoint{third: &ep}, "http://127.0.0.1:1", true, func(string) {})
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
	if north != e.w || south.key != "x1" || len(e.w.everywhere()) != 2 {
		t.Fatalf("%d exchanges, South is %q", len(e.w.everywhere()), south.key)
	}
	e.ok(e.w.FindExchanges()) // the same list again changes nothing
	if len(e.w.everywhere()) != 2 {
		t.Fatal("an exchange was taken in twice")
	}
	if south.Account == north.Account || bytes.Equal(xonly(south.acctKey), xonly(north.acctKey)) {
		t.Fatal("both exchanges see the same account or key")
	}

	// The wallet has one coin of 2 BTC: the deposit at South is made from the
	// change of the one at North, all in one block.
	e.ok(north.Open("btc", unit/2))
	e.ok(south.Open("btc", unit/4))
	if len(e.w.chains["btc"].coins) != len(south.chains["btc"].coins) {
		t.Fatal("two purses")
	}
	e.ok(north.EthOpen("eth", unit/2, false)) // both in one block, and both guess the same number
	e.ok(south.EthOpen("eth", unit/4, false))
	if a, b := north.evm["eth"].vault.id, south.evm["eth"].vault.id; a.Cmp(b) != 0 {
		t.Logf("(guessed different numbers: %s and %s)", a, b)
	}
	if south.EthExit("eth") == nil {
		t.Fatal("an exit before the vault's number was certain")
	}
	e.mineAll()
	e.mineAll()
	if a, b := north.evm["eth"].vault, south.evm["eth"].vault; a.id.Cmp(b.id) == 0 || len(a.states) != 1 || len(b.states) != 1 ||
		a.latest().UserSats != unit/2 || b.latest().UserSats != unit/4 {
		t.Fatalf("Ethereum vaults: %s with %d states, %s with %d", a.id, len(a.states), b.id, len(b.states))
	}

	// Trades and cash at each are apart.
	e.ok(north.Order("btc", "sell", unit/10))
	e.ok(south.EthOrder("eth", "sell", unit/20))
	e.ok(south.Order("btc", "sell", unit/100))
	pb, pe := e.btc.cfg.DefaultPrice, e.ee.cfg.DefaultPrice
	nc, _, _ := north.seeCash()
	sc, _, _ := south.seeCash()
	if nc != orderCost(unit/10, pb) || sc != orderCost(unit/20, pe)+orderCost(unit/100, pb) {
		t.Fatalf("cash %d at North and %d at South", nc, sc)
	}
	if e.x.cash[south.Account] != 0 || e.south.cash[north.Account] != 0 {
		t.Fatal("cash at the wrong exchange")
	}

	// The page: the same total whichever exchange it shows.
	page := e.page()
	var a, b AccountView
	ask(t, page, "GET", "/api/account", nil, &a)
	ask(t, page, "GET", "/api/account?ex=x1", nil, &b)
	if a.CashCents != nc || b.CashCents != sc || a.TotalCents != b.TotalCents || len(a.Elsewhere) != 1 || a.Elsewhere[0].Name != "South" || b.Elsewhere[0].Name != "North" {
		t.Fatalf("accounts differ:\n%+v\n%+v", a, b)
	}
	want := nc + sc
	for _, id := range []string{"btc", "ltc", "eth"} {
		bal, p := e.w.Balance, map[string]int64{"btc": pb, "ltc": e.ltc.cfg.DefaultPrice, "eth": pe}[id]
		if id == "eth" {
			bal = e.w.EthBalance
		}
		want += orderCost(bal(id)+e.sharesOf(north, id)+e.sharesOf(south, id), p)
	}
	if a.TotalCents != want {
		t.Fatalf("the account's total is %d, want %d", a.TotalCents, want)
	}
	var hist HistoryView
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
	n1, err := north.PlaceOrder("btc", "sell", 2*pb, unit/100)
	e.ok(err)
	s1, err := south.PlaceOrder("btc", "sell", 2*pb, unit/50)
	e.ok(err)
	all := e.w.MyOrders().Orders
	if n1 != s1 || len(all) != 2 || all[0].ExName != "North" || all[1].ExName != "South" || all[1].Left != unit/50 {
		t.Fatalf("orders #%d and #%d: %+v", n1, s1, all)
	}
	e.ok(south.CancelOrder(s1))
	if all = e.w.MyOrders().Orders; len(all) != 1 || all[0].ExName != "North" {
		t.Fatalf("after cancelling South's: %+v", all)
	}

	// Everything is there again after a restart, and it carries on.
	e.restartWallet()
	north, south = e.at("North"), e.at("South")
	if north.chains["btc"].purse != south.chains["btc"].purse {
		t.Fatal("two purses after loading")
	}
	e.ok(south.Order("btc", "buy", unit/100))
	e.ok(north.Order("btc", "buy", unit/100))

	// Settle at one, exit alone at the other.
	e.ok(north.Settle("btc"))
	e.ok(south.EthExit("eth"))
	e.mineAll()
	e.ok(e.ee.MineEth(0, 86400))
	e.mineAll()
	e.ok(south.EthClaim("eth"))
	e.mineAll()
	if north.chains["btc"].vault.closed == "" || south.chains["btc"].vault.closed != "" || south.evm["eth"].vault.closed == "" || north.evm["eth"].vault.closed != "" {
		t.Fatal("the wrong vault closed")
	}
	e.ok(north.EthOrder("eth", "sell", unit/100))
}

func TestTwoExchangesPrices(t *testing.T) {
	e := newTwo(t)
	north, south := e.at("North"), e.at("South")
	e.ok(north.Admin("btc", "", dollars(60_000)))
	e.ok(south.Admin("btc", "", dollars(60_600)))
	for _, w := range []*Wallet{north, south} {
		_, err := w.AddCash()
		e.ok(err)
	}
	// Buying: North is cheaper. Selling: only where there's a vault.
	o := e.w.Offers("btc", "buy", unit/10, "")
	if len(o) != 2 || !o[0].Best || o[1].Best || !o[0].Can || !o[1].Can || o[1].Worse <= 0 || o[0].Vault != "" || *o[0].Cash != testCashCents {
		t.Fatalf("buying: %+v", o)
	}
	if want := orderCost(unit/10, dollars(60_000)) + orderCost(o[0].Fee, dollars(60_000)); o[0].Total != want || o[0].Fee == 0 {
		t.Fatalf("buying costs %d at North, want %d", o[0].Total, want)
	}
	e.ok(north.Open("btc", unit/2))
	e.mineAll()
	o = e.w.Offers("btc", "sell", unit/10, "")
	if !o[0].Best || !o[0].Can || o[1].Can || o[1].Best || o[1].Worse >= 0 || !strings.Contains(o[1].Why, "no vault") {
		t.Fatalf("selling with a vault at North only: %+v", o)
	}
	e.ok(south.Open("btc", unit/2))
	e.mineAll()
	if o = e.w.Offers("btc", "sell", unit/10, ""); o[0].Best || !o[1].Best || o[0].Worse != 6_000 {
		t.Fatalf("selling with a vault at both: %+v", o)
	}
	if o = e.w.Offers("btc", "sell", unit, ""); o[0].Can || o[1].Can || !o[1].Best {
		t.Fatalf("selling more than either vault holds: %+v", o)
	}

	// The page remembers which one it shows, and to pick the best.
	page := e.page()
	var v ExchangesView
	ask(t, page, "POST", "/api/exchanges", exchangesReq{Op: "pick", Key: "x1"}, &v)
	ask(t, page, "POST", "/api/exchanges?chain=btc&side=sell&sats=10000000", exchangesReq{Op: "auto", On: true}, &v)
	if v.Picked != "x1" || !v.Auto || len(v.List) != 2 || !v.List[1].Best || v.Error != "" {
		t.Fatalf("%+v", v)
	}
	ask(t, page, "POST", "/api/exchanges", exchangesReq{Op: "pick", Key: "x7"}, &v)
	if v.Error == "" || v.Picked != "x1" {
		t.Fatalf("picked an exchange that isn't there: %+v", v)
	}
	e.restartWallet()
	if e.w.picked != "x1" || !e.w.autoBest {
		t.Fatal("the choice wasn't saved")
	}
}

func TestTwoExchangesOneDown(t *testing.T) {
	e := newTwo(t)
	north, south := e.at("North"), e.at("South")
	e.ok(north.Open("btc", unit/2))
	e.mineAll()
	e.ok(south.Open("btc", unit/2))
	e.mineAll()
	e.ok(south.Order("btc", "sell", unit/10))
	south.seeCash()

	// South takes requests and never answers. The first one waits; after
	// that the wallet leaves it alone, and North isn't held up.
	was, about := manyClient.Timeout, aboutClient.Timeout
	manyClient.Timeout, aboutClient.Timeout = 300*time.Millisecond, 300*time.Millisecond
	stuck := make(chan struct{})
	e.stuck.Store(&stuck)
	defer func() {
		manyClient.Timeout, aboutClient.Timeout = was, about
		if e.stuck.Swap(nil) != nil {
			close(stuck)
		}
	}()
	e.refused(south.Order("btc", "sell", unit/10), "Couldn't reach")
	if south.quiet.Load() == nil || north.quiet.Load() != nil {
		t.Fatal("the wrong exchange is quiet")
	}
	begin := time.Now()
	for i := 0; i < 5; i++ {
		e.w.Tick()
		e.refused(south.Order("btc", "sell", unit/10), "isn't answering")
		e.ok(north.Order("btc", "sell", unit/100))
	}
	if took := time.Since(begin); took > 5*time.Second {
		t.Fatalf("five rounds at North took %s while South hangs", took)
	}
	o := e.w.Offers("btc", "sell", unit/100, "")
	if o[1].Down == "" || o[1].Can || !o[0].Best || o[1].Cash == nil {
		t.Fatalf("with South down: %+v", o)
	}
	var a AccountView
	ask(t, e.page(), "GET", "/api/account", nil, &a)
	if a.old || !a.Elsewhere[0].Down || a.Elsewhere[0].CashCents != orderCost(unit/10, e.btc.cfg.DefaultPrice) {
		t.Fatalf("South's cash as last seen: %+v", a.Elsewhere)
	}

	// It answers again: the wallet notices by itself.
	e.stuck.Store(nil)
	close(stuck)
	manyClient.Timeout = was
	aboutClient.Timeout = about
	for i := 0; south.quiet.Load() != nil; i++ {
		if i > 100 {
			t.Fatal("the wallet didn't notice South is back")
		}
		south.knock(true)
		time.Sleep(20 * time.Millisecond)
	}
	e.ok(south.Order("btc", "sell", unit/10))

	// South is gone for good: North goes on, and the vault at South pays out
	// after an exit without it.
	share := south.chains["btc"].vault.latest().UserSats
	e.srv.Close()
	e.gone = true
	e.ok(south.Exit("btc"))
	e.mineAll()
	e.ok(north.Order("btc", "sell", unit/100))
	before := e.w.Balance("btc")
	for i := int64(0); i <= south.chains["btc"].cfg.ExitDelay; i++ {
		e.ok(e.btc.Mine(1))
	}
	e.w.Tick()
	e.ok(south.Claim("btc"))
	e.mineAll()
	if got := e.w.Balance("btc") - before; south.chains["btc"].vault.closed == "" || got < share-5000 {
		t.Fatalf("the exit from South paid %d of %d", got, share)
	}
	if north.chains["btc"].vault.closed != "" {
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
	body, _ := json.Marshal(CashReq{south.Account})
	h := signedHeaders(south.Account, north.acctKey)("/v1/cash", body) // North can only ever see north's key sign
	if code, out := rawPost(t, e.srv.URL+"/v1/cash", body, h); code == http.StatusOK || !strings.Contains(out, "another wallet") {
		t.Fatalf("South took a request signed with North's key: %d %s", code, out)
	}
	rec := e.w.record()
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
	tw, err := NewTower(cfgs, rpc)
	e.ok(err)
	tw.AttachEVM("eth", e.ee.Endpoint())
	srv := httptest.NewServer(tw.Handler())
	t.Cleanup(srv.Close)
	e.ok(north.Open("btc", unit/2))
	e.mineAll()
	e.ok(south.Open("btc", unit/2))
	e.w.UseTower(srv.URL)
	e.mineAll()
	e.ok(north.Order("btc", "sell", unit/10))
	e.ok(south.Order("btc", "sell", unit/5))
	e.mineAll()
	if len(tw.wallets) != 2 {
		t.Fatalf("the watchtower has %d wallets, want 2", len(tw.wallets))
	}
	for _, w := range []*Wallet{north, south} {
		if w.TowerURL() == "" || w.towerErr != "" {
			t.Fatalf("%s: watchtower %q, error %q", w.about().Name, w.TowerURL(), w.towerErr)
		}
	}
	e.ok(e.w.StopTower())
	if len(tw.wallets) != 0 || south.TowerURL() != "" {
		t.Fatal("the watchtower still has a wallet")
	}
}

// The list in the chains program, and the names of files and paths.
func TestExchangeList(t *testing.T) {
	var l exchangeListing
	good := ExchangeEntry{"id1", "North", "http://127.0.0.1:9200", "/exchange"}
	if _, err := l.add(good); err != nil {
		t.Fatal(err)
	}
	if _, err := l.add(ExchangeEntry{"id2", "South", "http://127.0.0.1:9201", "/x/south"}); err != nil {
		t.Fatal(err)
	}
	good.URL = "http://127.0.0.1:9300"
	l.add(good) // moved
	for _, bad := range []ExchangeEntry{
		{"id3", "East", "https://example.com", "/x/east"}, {"id3", "East", "http://10.0.0.1:9200", "/x/east"},
		{"id3", "East", "http://127.0.0.1:9203", "/x/../admin"}, {"id3", "", "http://127.0.0.1:9203", "/x/east"},
		{"id3", "a b", "http://127.0.0.1:9203", "/x/east"}, {"", "East", "http://127.0.0.1:9203", "/x/east"},
		{"id3", "East", "://", "/x/east"},
	} {
		if _, err := l.add(bad); err == nil {
			t.Fatalf("the list took %+v", bad)
		}
	}
	all := l.all(false)
	if len(all) != 2 || all[0].URL != good.URL || l.all(true)[0].URL != "" || l.all(false)[0].URL == "" {
		t.Fatalf("%+v", all)
	}
	for _, c := range [][4]string{
		{"", "exchange.json", "/exchange", "candles.json"},
		{"north", "exchange.json", "/exchange", "candles.json"},
		{"South", "exchange-south.json", "/x/south", "candles-south.json"},
	} {
		f := exchangeFile(c[0])
		if f != c[1] || exchangePath(c[0]) != c[2] || filepath.Base(candlesFor(filepath.Join("a", f))) != c[3] || !goodPath(c[2]) {
			t.Fatalf("%q: %s %s %s", c[0], f, exchangePath(c[0]), candlesFor(f))
		}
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
	list := []ExchangeEntry{{"id1", "North", "http://127.0.0.1:1", firstPath}, {"id2", "South", south.URL, "/x/south"}}
	chains := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { writeJSON(w, list) }))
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
	os.WriteFile(filepath.Join(dir, publicFolder, exchangeFile("South")), nil, 0o600)
	if n := exchangesToRun(dir, false); n != 2 {
		t.Fatalf("%d with South's file there", n)
	}
}
