//go:build !js

package main

// Attacker probes added during the 2027-01-01 hunt: raw negative / zero / huge
// amounts sent straight over HTTP (past any check the wallet program would do),
// and the money math under extreme values. The input boundaries must refuse
// them, and no coin or cent may move.

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
)

// A wallet that crafts its own requests can put any number in them. The
// exchange, not the wallet program, has to refuse bad amounts, and nothing
// may move when it does.
func TestAttackBadAmounts(t *testing.T) {
	s := newSplit(t, "btc")
	s.x.Shared()
	s.open()
	v := s.vault()
	sign := door.SignedHeaders(s.w.Account, s.w.AcctKey)
	cashBefore := s.x.Cash(s.w.Account)

	// refuse posts a crafted body to a signed endpoint and insists it is turned
	// down; want, when set, must appear in the reason, so a future change that
	// drops the amount check can't pass by being refused for some other reason.
	refuse := func(why, path string, body []byte, want string) {
		t.Helper()
		code, out := rawPost(t, s.w.Base+path, body, sign(path, body))
		if code == http.StatusOK {
			t.Errorf("%s was accepted: %d %s", why, code, out)
			return
		}
		if want != "" && !strings.Contains(out, want) {
			t.Errorf("%s refused for the wrong reason (want %q): %s", why, want, out)
		}
	}

	// "Trade now" (/v1/order): the amount must be above zero.
	for _, sats := range []int64{0, -1, -1000, math.MinInt64} {
		_, uh := rules.NewSecret()
		body, _ := json.Marshal(talk.OrderReq{VaultID: v.ID, Side: "sell", Sats: sats, UHash: uh, Fee: 0})
		refuse(fmt.Sprintf("a sell of %d sats", sats), "/v1/order", body, "above zero")
	}

	// Limit orders (/v1/book/place): below the minimum, and bad prices.
	type bad struct {
		why         string
		sats, price int64
		want        string
	}
	for _, c := range []bad{
		{"a zero-sats order", 0, basics.Dollars(1), "at least"},
		{"a negative-sats order", -1, basics.Dollars(1), "at least"},
		{"an order below the minimum", 500, basics.Dollars(1), "at least"},
		{"an order at zero price", 5000, 0, ""},
		{"an order at a negative price", 5000, -1, ""},
		{"an order priced over the ceiling", 5000, basics.Dollars(10_000_001), ""},
		{"a sell of the largest int64", math.MaxInt64, basics.Dollars(1), ""},
	} {
		body, _ := json.Marshal(talk.PlaceReq{Account: s.w.Account, Chain: "btc", VaultID: v.ID, Side: "sell",
			Price: c.price, Sats: c.sats, PriceUnit: basics.PerDollar, Proto: talk.CentProto})
		refuse(c.why, "/v1/book/place", body, c.want)
	}

	if after := s.x.Cash(s.w.Account); after != cashBefore {
		t.Fatalf("cash moved during bad-amount attempts: %d -> %d", cashBefore, after)
	}
	if v2 := s.vault(); v2.States[len(v2.States)-1].Index != v.States[len(v.States)-1].Index {
		t.Fatalf("the vault advanced a state during bad-amount attempts")
	}
}

// The money math never overflows or panics, however big the numbers, and
// rounds the safe way (down for what you get, never below zero).
func TestAttackMoneyMathClamps(t *testing.T) {
	big := int64(math.MaxInt64)
	cases := []struct {
		name string
		got  int64
	}{
		{"OrderCost huge*huge", basics.OrderCost(big, big)},
		{"OrderCost negative sats", basics.OrderCost(-big, basics.Dollars(50000))},
		{"CoinsFor huge cents", basics.CoinsFor(big, 1)},
		{"CoinsFor zero price", basics.CoinsFor(big, 0)},
		{"CoinsFor negative price", basics.CoinsFor(big, -1)},
		{"TradeCost buy huge", basics.TradeCost(true, big, big)},
		{"MulDiv64 overflow", basics.MulDiv64(big, big, 1)},
	}
	for _, c := range cases {
		if c.got > big || c.got < -big {
			t.Errorf("%s = %d is out of range", c.name, c.got)
		}
	}
	if basics.CoinsFor(big, 0) != 0 || basics.CoinsFor(big, -1) != 0 {
		t.Error("CoinsFor with a non-positive price must be 0")
	}
	if basics.MulDiv64(big, big, 1) != big {
		t.Error("MulDiv64 must clamp to MaxInt64")
	}
	// Parsing a price can't overflow into a tiny positive number.
	for _, s := range []string{"99999999999999999999", "-5", "1e400", "0x10", "   ", "1" + string(make([]byte, 0))} {
		if p := basics.ParsePrice(s); p != 0 && basics.PriceOK(p) != nil {
			t.Errorf("ParsePrice(%q) = %d passed as a price but PriceOK refuses it", s, p)
		}
	}
	if basics.ParsePrice("99999999999999999999") != 0 {
		t.Error("an over-large price must parse to 0, not wrap around")
	}
}
