//go:build !js

package exchange

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/talk"
)

func TestOldPricesConverted(t *testing.T) {
	s := XSave{
		Chains: map[string]xChainRec{"btc": {Price: 65000}},
		EVM:    map[string]*xEthRec{"eth": {Price: 3000}},
		Books: map[string]bookRec{"btc": {Orders: []OrderRec{{ID: 1, Price: 64000}}, Legs: []legRec{{Order: 1, Price: 64000}},
			Trades: []talk.BookTrade{{Price: 64500}}}},
	}
	s.oldPrices()
	b := s.Books["btc"]
	if s.Chains["btc"].Price != basics.Dollars(65000) || s.EVM["eth"].Price != basics.Dollars(3000) || b.Orders[0].Price != basics.Dollars(64000) ||
		b.Legs[0].Price != basics.Dollars(64000) || b.Trades[0].Price != basics.Dollars(64500) || s.PriceUnit != basics.PerDollar {
		t.Fatalf("converted: %+v", s)
	}
}

func TestCandles(t *testing.T) {
	t0 := time.Date(2026, 12, 8, 12, 0, 30, 0, time.UTC)
	s := CandleSet{}
	s.sample(100, t0)
	s.sample(120, t0.Add(20*time.Second))
	s.sample(90, t0.Add(40*time.Second)) // 12:01:10
	m := s["1m"]
	if len(m) != 2 || m[0] != (talk.Candle{T: t0.Unix() - 30, O: 100, H: 120, L: 100, C: 120, V: 0}) || m[1] != (talk.Candle{T: t0.Unix() + 30, O: 90, H: 90, L: 90, C: 90, V: 0}) {
		t.Fatalf("1m candles: %+v", m)
	}
	if h := s["1h"]; len(h) != 1 || h[0].O != 100 || h[0].H != 120 || h[0].L != 90 || h[0].C != 90 {
		t.Fatalf("1h candles: %+v", h)
	}
	s.traded(95, 5000, t0.Add(41*time.Second))
	if s["1m"][1].V != 5000 || s["1d"][0].V != 5000 || s["1m"][1].C != 95 {
		t.Fatalf("after a trade: %+v %+v", s["1m"], s["1d"])
	}
	// A source fills in the two minutes before and combines with the one
	// made from samples part way through 12:00.
	iv, _ := ivByName("1m")
	t12 := t0.Unix() - 30
	added := s.fill(iv, []talk.Candle{{T: t12, O: 98, H: 130, L: 80, C: 99, V: 7}, {T: t12 - 60, O: 97, H: 99, L: 96, C: 98, V: 7}, {T: t12 - 120, O: 96, H: 98, L: 95, C: 97, V: 7}, {T: t12 + 15, O: 1, H: 1, L: 1, C: 1, V: 0}})
	m = s["1m"]
	if added != 2 || len(m) != 4 || m[0].T != t12-120 || m[0].V != 0 || m[2] != (talk.Candle{T: t12, O: 98, H: 130, L: 80, C: 120, V: 0}) {
		t.Fatalf("filled (%d): %+v", added, m)
	}
	data, err := json.Marshal(m[2])
	if err != nil || string(data) != fmt.Sprintf("[%d,98,130,80,120,0]", t12) {
		t.Fatalf("JSON: %s %v", data, err)
	}
	var back talk.Candle
	if json.Unmarshal(data, &back) != nil || back != m[2] {
		t.Fatalf("back from JSON: %+v", back)
	}
	// What's missing: the rest of the last 1,440 minutes, newest first.
	gaps := s.missing(iv, t0.Add(41*time.Second), 300, 0)
	if len(gaps) != 5 || gaps[0][1] != t12+120 || gaps[4][0] != t12+120-1440*60 {
		t.Fatalf("gaps: %v", gaps)
	}
	all := CandleSet{}
	for tt := t12 + 120 - 1440*60; tt < t12+120; tt += 60 {
		all.fill(iv, []talk.Candle{{T: tt, O: 1, H: 1, L: 1, C: 1, V: 0}})
	}
	if g := all.missing(iv, t0.Add(41*time.Second), 300, 0); len(g) != 0 || len(all["1m"]) != 1440 {
		t.Fatalf("still missing %v (%d)", g, len(all["1m"]))
	}
	all.sample(2, t0.Add(24*time.Hour)) // a new day: the oldest minute goes
	if len(all["1m"]) != 1440 {
		t.Fatalf("kept %d minutes", len(all["1m"]))
	}
}

// TestSourceAnswers reads the two price sources' answers as they really write
// them: Kraken's times are plain numbers inside its own envelope (read as
// floats they'd be 1.798e+09, and every candle was thrown away once).
func TestSourceAnswers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/0/public/OHLC":
			io.WriteString(w, `{"error":[],"result":{"XXBTZUSD":[[1798059180,"47002.1","47030.1","47002.0","47025.6","47015.0","10.93588887",189],[1798059240,"47024.9","47078.5","47013.9","47064.1","47041.0","10.36040454",184],[1798059300,"47064.2","47094.4","47057.5","47057.5","47071.5","0.72572746",77]],"last":1798102320}}`)
		case "/0/public/Ticker":
			io.WriteString(w, `{"error":[],"result":{"XXBTZUSD":{"a":["48002.40000","1","1.000"],"c":["48002.30000","0.00100000"]}}}`)
		case "/products/BTC-USD/candles":
			io.WriteString(w, `[[1798059240,47013.9,47078.5,47024.9,47064.1,10.36040454],[1798059180,47002,47030.1,47002.1,47025.6,10.9]]`)
		case "/products/BTC-USD/ticker":
			io.WriteString(w, `{"price":"48002.3","size":"0.001"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	want := talk.Candle{T: 1798059240, O: 47_024_900_000, H: 47_078_500_000, L: 47_013_900_000, C: 47_064_100_000}
	for _, s := range []priceSource{kraken{srv.URL}, coinbase{srv.URL}} {
		if p, err := s.Price("BTC"); err != nil || p != 48_002_300_000 {
			t.Errorf("%s: price %d, %v", s.Name(), p, err)
		}
		cs, err := s.Candles("BTC", CandleIvs[0], 1798059180, 1798059300)
		if err != nil || len(cs) != 2 {
			t.Errorf("%s: %d candles, %v; want 2", s.Name(), len(cs), err)
			continue
		}
		found := false
		for _, c := range cs {
			found = found || c == want
		}
		if !found {
			t.Errorf("%s: got %+v, want %+v among them", s.Name(), cs, want)
		}
	}
}
