//go:build !js

package main

// The bot against a make-believe wallet program. (TestBotExample, one folder
// up, runs it against a real one.)

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDecide(t *testing.T) {
	o := Options{Share: 50, Band: 2}
	for _, c := range []struct {
		price, coins, cash float64
		side               string
		dollars            float64
	}{
		{100, 0, 0, "", 0},
		{100, 0, 1000, "buy", 500},
		{100, 10, 0, "sell", 500},
		{100, 5, 500, "", 0},
		{103, 5, 500, "", 0}, // 1.5 dollars off in 1,015: close enough
		{120, 5, 500, "sell", 50},
		{80, 5, 500, "buy", 50},
	} {
		if got := decide(Seen{c.price, c.coins, c.cash}, o); got.Side != c.side || math.Abs(got.Dollars-c.dollars) > 1e-6 {
			t.Errorf("at $%v with %v coins and $%v: %+v, want %s %v", c.price, c.coins, c.cash, got, c.side, c.dollars)
		}
	}
}

func TestLimits(t *testing.T) {
	state := `{"ready":true,"price":100000000,"fee":50,"cashCents":100000,"vault":{"status":"open","userSats":0}}`
	var acts []map[string]any
	refuse := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/state" && r.URL.Query().Get("chain") == "btc" {
			w.Write([]byte(state))
			return
		}
		var a map[string]any
		json.NewDecoder(r.Body).Decode(&a)
		acts = append(acts, a)
		json.NewEncoder(w).Encode(map[string]any{"error": refuse, "state": map[string]any{}})
	}))
	defer srv.Close()
	b := &Bot{o: Options{Wallet: srv.URL, Coin: "btc", Share: 50, Band: 2, Most: 200, Day: 500, Slip: 1, Jump: 10}}
	now := time.Now()
	round := func(want int) {
		t.Helper()
		if err := b.round(now); err != nil {
			t.Fatal(err)
		}
		if len(acts) != want {
			t.Fatalf("%d trades, want %d: %v", len(acts), want, acts)
		}
	}
	round(0) // (without -trade it only talks)
	b.o.Trade = true
	for i := 1; i <= 3; i++ {
		round(i)
	}
	round(3) // 200 + 200 + 100: that's today's
	if a := acts[0]; a["action"] != "buy" || a["sats"] != 2e8 || a["price"] != 101e6 || a["fee"] != 50.0 {
		t.Fatalf("it asked for %v", a)
	}
	if a := acts[2]; a["sats"] != 1e8 {
		t.Fatalf("the third was %v, and only $100 was left for the day", a)
	}
	now = now.Add(25 * time.Hour)
	state = strings.Replace(state, `"userSats":0`, `"userSats":3000000000`, 1) // now it's $3,000 in coins and $1,000 in cash
	round(4)
	if a := acts[3]; a["action"] != "order" || a["side"] != "sell" || a["sats"] != 2e8 || a["price"] != 99e6 {
		t.Fatalf("it asked for %v", a)
	}
	state = strings.Replace(state, `"status":"open"`, `"status":"exit_window"`, 1)
	round(4)
	state = strings.Replace(state, `"status":"exit_window"`, `"status":"open"`, 1)

	refuse, now = "No.", now.Add(25*time.Hour)
	var stop errStop
	for i := 1; i <= 5; i++ {
		if err := b.round(now); err == nil || errors.As(err, &stop) != (i == 5) {
			t.Fatalf("refused %d times: %v", i, err)
		}
	}
	refuse, state = "", strings.Replace(state, `"price":100000000`, `"price":120000000`, 1)
	if n, err := len(acts), b.round(now); !errors.As(err, &stop) || len(acts) != n {
		t.Fatalf("the price jumped by 20%%: %v", err)
	}
}

func TestOwnComputer(t *testing.T) {
	for at, want := range map[string]bool{"http://127.0.0.1:9300": true, "http://localhost:9300": true, "http://[::1]:9300": true,
		"https://example.com": false, "http://192.168.1.4:9300": false, "http://127.0.0.1.example.com": false, "": false} {
		if ownComputer(at) != want {
			t.Errorf("%q: %v", at, !want)
		}
	}
}
