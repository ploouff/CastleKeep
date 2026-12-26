//go:build !js

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// Several reads in one request say what each says on its own, and nobody
// reads another wallet's that way.
func TestPageReads(t *testing.T) {
	s := newSplit(t, "btc")
	s.x.Shared()
	s.open()
	s.ok(s.w.Order("btc", "sell", 10_000_000))
	id, err := s.w.PlaceOrder("btc", "sell", dollars(9_000_000), 10_000)
	s.ok(err)
	read := func(path string, req any) PageRead {
		b, _ := json.Marshal(req)
		return PageRead{path, b}
	}
	r, err := s.w.askPage([]PageRead{read("/v1/info", InfoReq{"btc"}), read("/v1/cashbalance", CashReq{s.w.Account}),
		read("/v1/book", BookReq{"btc", s.w.Account}), read("/v1/info", InfoReq{"nosuch"}), read(marketsPath, empty{})})
	s.ok(err)
	if len(r.Answers) != 5 || r.Again != readCacheFor.Milliseconds() {
		t.Fatalf("%d answers, again in %d ms", len(r.Answers), r.Again)
	}
	var info, info2 InfoResp
	var cash, cash2 CashResp
	var book BookResp
	s.ok(json.Unmarshal(r.Answers[0].Body, &info))
	s.ok(json.Unmarshal(r.Answers[1].Body, &cash))
	s.ok(json.Unmarshal(r.Answers[2].Body, &book))
	s.ok(s.w.call("/v1/info", InfoReq{"btc"}, &info2))
	s.ok(s.w.call("/v1/cashbalance", CashReq{s.w.Account}, &cash2))
	if !reflect.DeepEqual(info, info2) || !reflect.DeepEqual(cash, cash2) || cash.CashCents == 0 || len(book.Mine) != 1 || book.Mine[0].ID != id {
		t.Fatalf("together: %+v %+v %+v\nalone: %+v %+v", info, cash, book.Mine, info2, cash2)
	}
	if !r.Answers[3].No || r.Answers[3].Body != nil || r.Answers[4].No {
		t.Fatalf("an unknown coin and the markets: %+v", r.Answers[3:])
	}

	mallory, err := NewWallet(s.w.base, nil, nil)
	s.ok(err)
	mallory.SetName("mallory")
	for _, a := range []PageRead{read("/v1/cashbalance", CashReq{s.w.Account}), read("/v1/book", BookReq{"btc", s.w.Account}),
		read("/v1/starter/info", StarterInfoReq{s.w.Account, "btc"})} {
		_, err := mallory.askPage([]PageRead{read("/v1/info", InfoReq{"btc"}), a})
		expectRefused(t, err, "isn't yours")
	}
	_, err = mallory.askPage([]PageRead{read("/v1/cash", CashReq{mallory.Account})})
	expectRefused(t, err, "isn't something a page reads")
	expectRefused(t, mallory.call(pagePath, PageReq{Account: s.w.Account}, &PageResp{}), "isn't yours")
	_, err = mallory.askPage(make([]PageRead, pageReadsN+1))
	expectRefused(t, err, "too much at once")

	// A request full of reads counts as several.
	lim := DefaultLimits()
	lim.PerAccount, lim.PerAccountBurst = 0.0001, 2+2
	s.x.SetLimits(lim)
	many := make([]PageRead, 8)
	for i := range many {
		many[i] = read("/v1/info", InfoReq{"btc"})
	}
	_, err = mallory.askPage(many)
	s.ok(err)
	_, err = mallory.askPage(many)
	expectRefused(t, err, "Too many requests from your wallet")
	s.x.SetLimits(DefaultLimits())
}

// What the page uses comes in one request; an older exchange is asked one by
// one, and with a crowd around the answers are shown for longer.
func TestPageCache(t *testing.T) {
	old, crowd := false, int64(0)
	var asked []string
	var mu sync.Mutex
	price := int64(100)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, r.URL.Path)
		if r.URL.Path != pagePath {
			writeJSON(w, InfoResp{Price: price})
			return
		}
		if old {
			http.NotFound(w, r)
			return
		}
		var q PageReq
		json.NewDecoder(r.Body).Decode(&q)
		out := PageResp{Again: crowd}
		for _, a := range q.Reads {
			b, _ := json.Marshal(InfoResp{Price: price})
			out.Answers = append(out.Answers, PageAnswer{Body: b, No: strings.Contains(string(a.Body), "nosuch")})
		}
		writeJSON(w, out)
	}))
	defer srv.Close()
	w, err := NewWallet(srv.URL, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	look := func(chain string) int64 {
		t.Helper()
		var r InfoResp
		if err := w.look("/v1/info", InfoReq{chain}, &r); err != nil {
			t.Fatal(err)
		}
		return r.Price
	}
	took := func() string { mu.Lock(); defer mu.Unlock(); s := strings.Join(asked, " "); asked = nil; return s }
	set := func(p int64) { mu.Lock(); defer mu.Unlock(); price = p }

	look("btc") // (brings the cash along, like every page's first one)
	look("eth")
	look("ltc")
	took()
	set(200)
	w.reads.forget()
	if look("ltc") != 200 || look("btc") != 200 || look("eth") != 200 {
		t.Fatal("an old price after forgetting")
	}
	if s := took(); s != pagePath {
		t.Fatalf("three reads took: %s", s)
	}
	set(300)
	if look("btc") != 200 || took() != "" {
		t.Fatal("asked again at once")
	}
	w.reads.sent("/v1/order") // what the wallet does itself shows at once
	if look("btc") != 300 || took() != pagePath {
		t.Fatal("the page didn't ask again after a trade")
	}
	// One that's refused among them is asked at its own address, which says why.
	look("nosuch")
	if s := took(); s != pagePath+" /v1/info" {
		t.Fatalf("a refused read took: %s", s)
	}
	// Many wallets are open: the exchange says how long is long enough.
	defer func(d time.Duration) { readCacheFor = d }(readCacheFor)
	readCacheFor = 10 * time.Millisecond
	if w.reads.slow() != 0 {
		t.Fatal("slow without a crowd")
	}
	mu.Lock()
	crowd = 60_000
	mu.Unlock()
	time.Sleep(15 * time.Millisecond)
	look("btc")
	time.Sleep(15 * time.Millisecond)
	took()
	if look("btc"); took() != "" || w.reads.slow() != pageSlow {
		t.Fatalf("a crowd's answers are shown for %v, at most %v", w.reads.slow(), pageSlow)
	}
	mu.Lock()
	crowd, old = 0, true
	mu.Unlock()
	w.reads.forget()
	look("btc")
	look("eth")
	if s := took(); s != pagePath+" /v1/info /v1/info" {
		t.Fatalf("an older exchange: %s", s)
	}
}

func TestPace(t *testing.T) {
	var p pace
	now := time.Now()
	for i := 0; i < 1000; i++ {
		p.again(strings.Repeat("x", i), now)
	}
	if d := p.again("", now); d != 10*time.Second {
		t.Fatalf("1,000 wallets ask again after %v", d)
	}
	for i := 0; i < 5000; i++ {
		p.again(strings.Repeat("y", i), now)
	}
	if d := p.again("", now); d != pageSlow {
		t.Fatalf("6,000 wallets ask again after %v", d)
	}
	if d := p.again("me", now.Add(time.Minute)); d != readCacheFor {
		t.Fatalf("once they're gone: %v", d)
	}
}

// Requests that end together share a save, and each one's change is in the
// file when it's answered.
func TestSaveSoon(t *testing.T) {
	x, err := NewExchange(map[string]UTXOConfig{}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "exchange.json")
	x.SaveTo(file)
	srv := httptest.NewServer(x.Handler())
	defer srv.Close()
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		who := strings.Repeat("a", i+1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := call(srv.URL, "/v1/cash", CashReq{who}, &CashResp{}); err != nil {
				t.Error(err)
			}
			var all string
			for _, f := range []string{file, changesFile(file)} {
				b, _ := os.ReadFile(f)
				all += string(b)
			}
			if !strings.Contains(all, `"`+who+`"`) {
				t.Errorf("answered before %d was in the file", len(who))
			}
		}()
	}
	wg.Wait()
	x2, _ := NewExchange(map[string]UTXOConfig{}, map[string]string{})
	if ok, err := x2.Load(file); err != nil || !ok || len(x2.cash) != 40 {
		t.Fatal(ok, err, len(x2.cash))
	}
}

// Everyone's data together has a ceiling; small ones still fit then.
func TestTowerNearlyFull(t *testing.T) {
	tw, err := NewTower(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tw.Shared()
	lim := DefaultLimits()
	lim.TowerAll, lim.BackupAll = 1<<20, 1<<20
	tw.SetLimits(lim)
	put := func(name string, n int) error {
		v := &TowerUTXOVault{Chain: "btc", VaultID: name, Breaches: []*TowerBreach{{Index: 1, StateTxid: strings.Repeat("0", 64), Sweep: strings.Repeat("0", n)}}}
		w := &towerWallet{UTXO: map[string]*TowerUTXOVault{name: v}}
		err := tw.towerRoom(nil, TowerUpdate{UTXO: []*TowerUTXOVault{v}})
		if err == nil {
			tw.wallets[name] = w
		}
		return err
	}
	if err := put("a", 900<<10); err != nil {
		t.Fatal(err)
	}
	expectRefused(t, put("b", 600<<10), "nearly full")
	if err := put("c", 200<<10); err != nil {
		t.Fatal(err)
	}
	tw.keptAt = time.Time{} // counted again
	expectRefused(t, put("b", 600<<10), "nearly full")
	back := func(name string, isNew bool, seq int64, n int) error {
		k, _ := newBackupKey(name, testBackupPass)
		_, err := tw.backupPut("", BackupPutReq{ID: k.ID, Token: k.Token, New: isNew, Seq: seq, Nonce: []byte("n"), Data: make([]byte, n)})
		return err
	}
	for i, n := range []int{400, 400} {
		if err := back("alice", i == 0, int64(i+1), n<<10); err != nil {
			t.Fatal(err)
		}
	}
	if err := back("alice", false, 3, 400<<10); err != nil { // the oldest goes, so it still fits
		t.Fatal(err)
	}
	expectRefused(t, back("bob", true, 1, 400<<10), "nearly full")
	if err := back("bob", true, 1, 50<<10); err != nil {
		t.Fatal(err)
	}
}

// The watchtower's quick look at whether an account or a backup changed
// misses no field.
func TestSameRecords(t *testing.T) {
	check := func(was, now any, same func() bool) {
		v := reflect.ValueOf(now).Elem()
		for i := 0; i < v.NumField(); i++ {
			f := v.Field(i)
			if !v.Type().Field(i).IsExported() {
				continue
			}
			switch f.Kind() {
			case reflect.String:
				f.SetString("x")
			case reflect.Int, reflect.Int64:
				f.SetInt(1)
			case reflect.Slice:
				f.Set(reflect.MakeSlice(f.Type(), 1, 1))
			case reflect.Pointer:
				f.Set(reflect.New(f.Type().Elem()))
			default:
				t.Fatalf("%s: a kind same doesn't know", v.Type().Field(i).Name)
			}
			if same() {
				t.Errorf("%T: a change of %s isn't seen", now, v.Type().Field(i).Name)
			}
			f.SetZero()
			if !same() {
				t.Fatalf("%T: not the same without a change (%s)", now, v.Type().Field(i).Name)
			}
		}
	}
	a, b := &accountRec{}, &accountRec{}
	check(a, b, func() bool { return a.same(b) })
	c, d := &backupRec{}, &backupRec{}
	check(c, d, func() bool { return c.same(d) })
}
