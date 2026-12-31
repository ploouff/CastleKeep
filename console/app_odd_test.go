//go:build !js

package main

// Refused lately, and a new admin link (door/odd.go). Test networks only.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"castlekeep-console/door"
	"castlekeep-console/exchange"
	"castlekeep-console/store"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
	"castlekeep-console/watchtower"
)

// refusedOf is the list's line of one kind from one address.
func refusedOf(list []door.OddView, kind, from string) door.OddView {
	for _, o := range list {
		if o.What == kind && o.From == from {
			return o
		}
	}
	return door.OddView{}
}

func TestOddLog(t *testing.T) {
	var l door.OddLog
	now := time.Now()
	for i := 0; i < 1000; i++ {
		l.Note(door.OddPassword, fmt.Sprintf("user%d", i%7), "1.2.3.4", now.Add(time.Duration(i)*time.Second/10))
	}
	l.Note(door.OddTwice, "", "", now)
	v := l.View(door.OddShown)
	if len(v) != 2 {
		t.Fatalf("%d lines, not one for each address: %+v", len(v), v)
	}
	if p := refusedOf(v, door.OddPassword, "1.2.3.4"); p.Times != 1000 || len(p.Who) != door.OddNames || p.More != 7-door.OddNames {
		t.Fatalf("the row of wrong passwords: %+v", p)
	}
	if s := refusedOf(v, door.OddPassword, "1.2.3.4").Text(); s != "Wrong password (user0, user1, user2, user3 and 3 more), 1000 times, from 1.2.3.4" {
		t.Fatalf("in words: %s", s)
	}
	// A quiet time starts a new line.
	l.Note(door.OddTwice, "", "", now.Add(door.OddGap+time.Minute))
	if n := len(l.View(door.OddShown)); n != 3 {
		t.Fatalf("%d lines after a quiet time", n)
	}
	// Many addresses can't grow it without end, and the busy line stays.
	for i := 0; i < 5*door.OddKeep; i++ {
		l.Note(door.OddMany, "", fmt.Sprint("10.0.0.", i), now.Add(2*door.OddGap))
		l.Note(door.OddCode, "", "5.6.7.8", now.Add(2*door.OddGap+time.Duration(i)*time.Millisecond))
	}
	if n := len(l.View(door.OddKeep * 2)); n != door.OddKeep {
		t.Fatalf("%d lines kept", n)
	}
	if n := refusedOf(l.View(door.OddKeep), door.OddCode, "5.6.7.8").Times; n < 5*door.OddKeep-1 {
		t.Fatalf("the busy line was pushed off: %d", n)
	}
	if ws := l.Warnings(now.Add(2 * door.OddGap)); len(ws) != 1 || ws[0].Key != "wrong password" {
		t.Fatalf("warnings: %+v", ws)
	}
	if ws := l.Warnings(now.Add(3 * time.Hour)); len(ws) != 0 {
		t.Fatalf("still warns hours later: %+v", ws)
	}
	var none *door.OddLog
	none.Note(door.OddTwice, "", "", now)
	if none.View(5) != nil || door.Odd(door.OddTwice, "", nil) != nil {
		t.Fatal("nothing should be nothing")
	}
}

// TestRefusedExchange: what someone would try at a shared exchange is refused
// and shows on the operator's page, under the address it came from.
func TestRefusedExchange(t *testing.T) {
	s := newSplit(t, "btc")
	tok := s.x.Shared()
	s.open()
	mallory, err := wallet.NewWallet(s.w.Base, nil, nil)
	s.ok(err)
	mallory.SetName("mallory")
	const from = "203.0.113.9" // (what the web server in front says)
	send := func(path string, req any, hdr map[string]string) string {
		t.Helper()
		body, _ := json.Marshal(req)
		if hdr == nil {
			hdr = door.SignedHeaders(mallory.Account, mallory.AcctKey)(path, body)
		}
		hdr["X-Forwarded-For"] = "1.1.1.1, " + from // (the first part is the sender's own claim)
		code, out := rawPost(t, s.w.Base+path, body, hdr)
		if code == http.StatusOK {
			t.Fatalf("%s wasn't refused: %s", path, out)
		}
		return out
	}
	for i := 0; i < 3; i++ {
		send("/v1/settle", talk.SettleReq{VaultID: s.vault().ID}, nil)
	}
	send("/v1/state", talk.Empty{}, map[string]string{})
	send("/v1/state", talk.Empty{}, map[string]string{door.HdrAdmin: "guess"})
	send("/v1/admin/health", talk.Empty{}, map[string]string{door.HdrAdmin: "guess again"})
	req := talk.CashReq{Account: mallory.Account}
	body, _ := json.Marshal(req)
	h := door.SignedHeaders(mallory.Account, mallory.AcctKey)("/v1/cashbalance", body)
	if code, out := rawPost(t, s.w.Base+"/v1/cashbalance", body, h); code != http.StatusOK {
		t.Fatalf("a good one: %d %s", code, out)
	}
	send("/v1/cashbalance", req, h)
	h = door.SignedHeaders(mallory.Account, mallory.AcctKey)("/v1/cashbalance", body)
	h[door.HdrSig] = strings.Repeat("ab", 64)
	send("/v1/cashbalance", req, h)

	var hv exchange.XHealth
	admin := func(string, []byte) map[string]string { return map[string]string{door.HdrAdmin: tok} }
	s.ok(door.CallHeaders("the exchange", door.HttpClient, s.w.Base, "/v1/admin/health", talk.Empty{}, &hv, admin))
	for kind, times := range map[string]int{door.OddOther: 3, door.OddNoLink: 1, door.OddWrongLink: 2, door.OddTwice: 1, door.OddSignature: 1} {
		if o := refusedOf(hv.Refused, kind, from); o.Times != times {
			t.Fatalf("%q: %d times on the page, want %d (%+v)", kind, o.Times, times, hv.Refused)
		}
	}
	if o := refusedOf(hv.Refused, door.OddOther, from); len(o.Who) != 1 || o.Who[0] != mallory.Account {
		t.Fatalf("who asked: %+v", o)
	}
	all, _ := json.Marshal(hv.Refused)
	if strings.Contains(string(all), "guess") || strings.Contains(string(all), tok) || strings.Contains(string(all), "1.1.1.1") {
		t.Fatalf("the list shows a link, or an address the sender made up: %s", all)
	}
	if !hv.Shared {
		t.Fatal("the page doesn't offer a new link")
	}
}

// TestRefusedTower: the same for guesses at accounts. (A name that isn't there
// stays off the list: people type their password there by mistake.)
func TestRefusedTower(t *testing.T) {
	tw, url := testTower(t)
	tok := tw.Shared()
	sign := func(user string) error {
		return door.CallAs("the watchtower", door.TowerClient, url, "/v1/account/signin", talk.AcctSignInReq{User: user, Auth: strings.Repeat("ab", 32)}, nil)
	}
	for i := 0; i < 3; i++ {
		if sign("nobody") == nil {
			t.Fatal("signed in without an account")
		}
	}
	var v watchtower.TowerView
	admin := func(string, []byte) map[string]string { return map[string]string{door.HdrAdmin: tok} }
	if err := door.CallHeaders("the watchtower", door.TowerClient, url, "/v1/tower/view", talk.Empty{}, &v, admin); err != nil {
		t.Fatal(err)
	}
	if o := refusedOf(v.Refused, door.OddNoUser, ""); o.Times != 3 || len(o.Who) != 0 || !v.Shared {
		t.Fatalf("on the watchtower's page: %+v", v.Refused)
	}
	if door.CallAs("the watchtower", door.TowerClient, url, "/v1/tower/view", talk.Empty{}, &v) == nil {
		t.Fatal("the page opened without its link")
	}
}

// TestNewLink: a leaked admin link can be replaced.
func TestNewLink(t *testing.T) {
	x, err := exchange.NewExchange(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tw, turl := testTower(t)
	srv := httptest.NewServer(x.Handler())
	defer srv.Close()
	xfile, tfile := filepath.Join(t.TempDir(), "exchange.json"), filepath.Join(t.TempDir(), "watchtower.json")
	for _, p := range []struct {
		name, url, path, page string
		shared                func() string
		save                  func(string)
		load                  func() string // the link's token after a restart
	}{
		{"exchange", srv.URL, "/v1/admin/newlink", "/v1/state", x.Shared, x.SaveTo, func() string {
			x2, _ := exchange.NewExchange(nil, nil)
			if _, err := x2.Load(xfile); err != nil {
				t.Fatal(err)
			}
			return x2.AdminToken
		}},
		{"watchtower", turl, "/v1/tower/newlink", "/v1/tower/view", tw.Shared, tw.SaveTo, func() string {
			t2, _ := watchtower.NewTower(nil, nil)
			if _, err := t2.Load(tfile); err != nil {
				t.Fatal(err)
			}
			return t2.AdminToken
		}},
	} {
		ask := func(path, token string, resp any) error {
			return door.CallHeaders("it", door.HttpClient, p.url, path, talk.Empty{}, resp, func(string, []byte) map[string]string { return map[string]string{door.HdrAdmin: token} })
		}
		expectRefused(t, ask(p.path, "", nil), "no secret link") // on one's own computer
		old := p.shared()
		file := map[string]string{"exchange": xfile, "watchtower": tfile}[p.name]
		p.save(file)
		expectRefused(t, ask(p.path, "", nil), "Only the operator")
		expectRefused(t, ask(p.path, old+"x", nil), "Only the operator")
		var r door.NewLinkResp
		if err := ask(p.path, old, &r); err != nil || len(r.Token) < 32 || r.Token == old {
			t.Fatalf("%s: %+v, %v", p.name, r, err)
		}
		expectRefused(t, ask(p.page, old, nil), "Only the operator")
		if err := ask(p.page, r.Token, nil); err != nil {
			t.Fatalf("%s: the new link doesn't work: %v", p.name, err)
		}
		if p.load() != r.Token {
			t.Fatalf("%s: the new link wasn't kept", p.name)
		}
		// If it can't be saved, the old one stays: otherwise the operator would
		// be locked out after a restart.
		writeStoredWas, addWas := store.WriteStored, store.AddStored
		no := func(string, []byte) error { return fmt.Errorf("the disk is full") }
		store.WriteStored, store.AddStored = no, no
		var r2 door.NewLinkResp
		err := ask(p.path, r.Token, &r2)
		store.WriteStored, store.AddStored = writeStoredWas, addWas
		expectRefused(t, err, "the old one still works")
		if err := ask(p.page, r.Token, nil); err != nil {
			t.Fatalf("%s: locked out: %v", p.name, err)
		}
	}
}
