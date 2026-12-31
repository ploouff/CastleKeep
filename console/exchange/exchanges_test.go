//go:build !js

package exchange

import (
	"path/filepath"
	"testing"

	"castlekeep-console/talk"
)

// The list in the chains program, and the names of files and paths.
func TestExchangeList(t *testing.T) {
	var l ExchangeListing
	good := talk.ExchangeEntry{ID: "id1", Name: "North", URL: "http://127.0.0.1:9200", Path: "/exchange"}
	if _, err := l.Add(good); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Add(talk.ExchangeEntry{ID: "id2", Name: "South", URL: "http://127.0.0.1:9201", Path: "/x/south"}); err != nil {
		t.Fatal(err)
	}
	good.URL = "http://127.0.0.1:9300"
	l.Add(good) // moved
	for _, bad := range []talk.ExchangeEntry{
		{ID: "id3", Name: "East", URL: "https://example.com", Path: "/x/east"}, {ID: "id3", Name: "East", URL: "http://10.0.0.1:9200", Path: "/x/east"},
		{ID: "id3", Name: "East", URL: "http://127.0.0.1:9203", Path: "/x/../admin"}, {ID: "id3", Name: "", URL: "http://127.0.0.1:9203", Path: "/x/east"},
		{ID: "id3", Name: "a b", URL: "http://127.0.0.1:9203", Path: "/x/east"}, {ID: "", Name: "East", URL: "http://127.0.0.1:9203", Path: "/x/east"},
		{ID: "id3", Name: "East", URL: "://", Path: "/x/east"},
	} {
		if _, err := l.Add(bad); err == nil {
			t.Fatalf("the list took %+v", bad)
		}
	}
	all := l.All(false)
	if len(all) != 2 || all[0].URL != good.URL || l.All(true)[0].URL != "" || l.All(false)[0].URL == "" {
		t.Fatalf("%+v", all)
	}
	for _, c := range [][4]string{
		{"", "exchange.json", "/exchange", "candles.json"},
		{"north", "exchange.json", "/exchange", "candles.json"},
		{"South", "exchange-south.json", "/x/south", "candles-south.json"},
	} {
		f := ExchangeFile(c[0])
		if f != c[1] || ExchangePath(c[0]) != c[2] || filepath.Base(candlesFor(filepath.Join("a", f))) != c[3] || !goodPath(c[2]) {
			t.Fatalf("%q: %s %s %s", c[0], f, ExchangePath(c[0]), candlesFor(f))
		}
	}
}
