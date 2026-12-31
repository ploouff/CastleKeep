//go:build !js

package wallet

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"castlekeep-console/door"
	"castlekeep-console/talk"
)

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
		if r.URL.Path != talk.PagePath {
			door.WriteJSON(w, talk.InfoResp{Price: price})
			return
		}
		if old {
			http.NotFound(w, r)
			return
		}
		var q talk.PageReq
		json.NewDecoder(r.Body).Decode(&q)
		out := talk.PageResp{Again: crowd}
		for _, a := range q.Reads {
			b, _ := json.Marshal(talk.InfoResp{Price: price})
			out.Answers = append(out.Answers, talk.PageAnswer{Body: b, No: strings.Contains(string(a.Body), "nosuch")})
		}
		door.WriteJSON(w, out)
	}))
	defer srv.Close()
	w, err := NewWallet(srv.URL, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	look := func(chain string) int64 {
		t.Helper()
		var r talk.InfoResp
		if err := w.Look("/v1/info", talk.InfoReq{Chain: chain}, &r); err != nil {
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
	w.Reads.forget()
	if look("ltc") != 200 || look("btc") != 200 || look("eth") != 200 {
		t.Fatal("an old price after forgetting")
	}
	if s := took(); s != talk.PagePath {
		t.Fatalf("three reads took: %s", s)
	}
	set(300)
	if look("btc") != 200 || took() != "" {
		t.Fatal("asked again at once")
	}
	w.Reads.Sent("/v1/order") // what the wallet does itself shows at once
	if look("btc") != 300 || took() != talk.PagePath {
		t.Fatal("the page didn't ask again after a trade")
	}
	// One that's refused among them is asked at its own address, which says why.
	look("nosuch")
	if s := took(); s != talk.PagePath+" /v1/info" {
		t.Fatalf("a refused read took: %s", s)
	}
	// Many wallets are open: the exchange says how long is long enough.
	defer func(d time.Duration) { talk.ReadCacheFor = d }(talk.ReadCacheFor)
	talk.ReadCacheFor = 10 * time.Millisecond
	if w.Reads.slow() != 0 {
		t.Fatal("slow without a crowd")
	}
	mu.Lock()
	crowd = 60_000
	mu.Unlock()
	time.Sleep(15 * time.Millisecond)
	look("btc")
	time.Sleep(15 * time.Millisecond)
	took()
	if look("btc"); took() != "" || w.Reads.slow() != talk.PageSlow {
		t.Fatalf("a crowd's answers are shown for %v, at most %v", w.Reads.slow(), talk.PageSlow)
	}
	mu.Lock()
	crowd, old = 0, true
	mu.Unlock()
	w.Reads.forget()
	look("btc")
	look("eth")
	if s := took(); s != talk.PagePath+" /v1/info /v1/info" {
		t.Fatalf("an older exchange: %s", s)
	}
}
