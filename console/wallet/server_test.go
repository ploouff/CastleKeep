//go:build !js

package wallet

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	"castlekeep-console/talk"
	"castlekeep-console/watchtower"
)

func TestServerAddress(t *testing.T) {
	for in, want := range map[string]string{
		"castlekeep.example.com":          "https://castlekeep.example.com",
		"https://castlekeep.example.com/": "https://castlekeep.example.com",
		" http://127.0.0.1:9950 ":         "http://127.0.0.1:9950",
		"":                                "",
	} {
		if got := CleanServer(in); got != want {
			t.Errorf("cleanServer(%q) = %q, want %q", in, got, want)
		}
	}
	c, e, tw := ServerURLs("https://s.example")
	if c != "https://s.example/chains" || e != "https://s.example/exchange" || tw != "https://s.example/tower" {
		t.Fatalf("server addresses: %s %s %s", c, e, tw)
	}
}

func TestTowerAnswers(t *testing.T) {
	tw, err := watchtower.NewTower(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// As on a server: the watchtower under /tower.
	m := http.NewServeMux()
	m.Handle("/tower/", http.StripPrefix("/tower", tw.Handler()))
	m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("Castlekeep test server: test networks only."))
	})
	srv := httptest.NewServer(m)
	defer srv.Close()
	if !TowerAnswers(srv.URL + "/tower") {
		t.Fatal("the watchtower wasn't found")
	}
	// A server without one: its catch-all page answers 200, which isn't a watchtower.
	if TowerAnswers(srv.URL + "/notower") {
		t.Fatal("a web server's catch-all page was taken for a watchtower")
	}
	if TowerAnswers("http://127.0.0.1:1") {
		t.Fatal("nothing listening was taken for a watchtower")
	}
}

// The page's banner when the exchange doesn't answer: where it was looked
// for, or the exchange's own refusal.
func TestExchangeDownMessage(t *testing.T) {
	if got := exchDown(basics.UserErr("Couldn't reach the exchange: dial tcp 127.0.0.1:9200: refused"), "http://127.0.0.1:9200"); got != "Can't reach the exchange at http://127.0.0.1:9200." {
		t.Fatalf("unreachable: %q", got)
	}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer front.Close()
	err := door.Call(front.URL, "/v1/info", talk.InfoReq{Chain: "btc"}, nil) // only the web server in front of it answers
	if got := exchDown(err, "https://there"); got != "Can't reach the exchange at https://there." || !basics.Lost(err) || basics.Refused(err) || !basics.Unreachable(err) {
		t.Fatalf("a web server's error page: %q (%v)", got, err)
	}
	if got := exchDown(basics.UserErr("The exchange said: Too many requests from your wallet."), "x"); got != "The exchange said: Too many requests from your wallet." {
		t.Fatalf("a refusal: %q", got)
	}
}
