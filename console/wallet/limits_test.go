//go:build !js

package wallet

import (
	"net/http"
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/talk"
)

// The page's reads reuse an answer for a moment; anything the wallet does
// itself (other than asking for fills) makes the next read ask again.
func TestWalletPageReads(t *testing.T) {
	var c readCache
	asked := 0
	price := int64(100)
	look := func(chain string) int64 {
		var r talk.InfoResp
		if err := c.look("/v1/info", talk.InfoReq{Chain: chain}, &r, func() error { asked++; r = talk.InfoResp{Price: price}; return nil }, nil); err != nil {
			t.Fatal(err)
		}
		return r.Price
	}
	if look("btc") != 100 || look("btc") != 100 || asked != 1 {
		t.Fatalf("a second read straight after the first asked again (%d asks)", asked)
	}
	look("ltc")
	if asked != 2 {
		t.Fatalf("another chain's read was answered from the first chain's (%d asks)", asked)
	}
	price = 200
	c.Sent(talk.FillsPath) // asking for fills changes nothing
	if look("btc") != 100 || asked != 2 {
		t.Fatalf("asking for fills made the page ask again (%d asks)", asked)
	}
	c.Sent("/v1/order") // the wallet traded: read again at once
	if look("btc") != 200 || asked != 3 {
		t.Fatalf("after a trade the page showed the old answer (%d asks)", asked)
	}
	// A trade while a read is on its way: that answer isn't kept.
	var r talk.InfoResp
	c.look("/v1/info", talk.InfoReq{Chain: "eth"}, &r, func() error { asked++; c.Sent("/v1/order"); return nil }, nil)
	if look("eth"); asked != 5 {
		t.Fatalf("an answer from before a trade was kept (%d asks)", asked)
	}
	// Nobody answers: the page doesn't ask again at once either. A refusal is
	// asked again.
	down := func(err error) (asks int) {
		c.Sent("/v1/order")
		for i := 0; i < 3; i++ {
			if got := c.look("/v1/info", talk.InfoReq{Chain: "btc"}, &r, func() error { asks++; return err }, nil); got == nil || got.Error() != err.Error() {
				t.Fatalf("it answers %v, not %v", got, err)
			}
		}
		return
	}
	if n := down(basics.Unanswered(basics.UserErr("Couldn't reach the exchange: refused"))); n != 1 {
		t.Fatalf("an exchange that isn't there was asked %d times", n)
	}
	if n := down(basics.Answered(http.StatusTooManyRequests, basics.UserErr("The exchange said: Too many requests."))); n != 3 {
		t.Fatalf("after a refusal it was asked %d times", n)
	}
	c.Sent("/v1/order")
	old := talk.ReadCacheFor
	talk.ReadCacheFor = 0
	defer func() { talk.ReadCacheFor = old }()
	look("btc")
	if asked != 6 {
		t.Fatal("with readCacheFor 0 the page's reads were still reused")
	}
}
