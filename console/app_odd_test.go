//go:build !js

package main

// Refused lately, and a new admin link (app_odd.go). Test networks only.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// refusedOf is the list's line of one kind from one address.
func refusedOf(list []OddView, kind, from string) OddView {
	for _, o := range list {
		if o.What == kind && o.From == from {
			return o
		}
	}
	return OddView{}
}

func TestOddLog(t *testing.T) {
	var l oddLog
	now := time.Now()
	for i := 0; i < 1000; i++ {
		l.note(oddPassword, fmt.Sprintf("user%d", i%7), "1.2.3.4", now.Add(time.Duration(i)*time.Second/10))
	}
	l.note(oddTwice, "", "", now)
	v := l.view(oddShown)
	if len(v) != 2 {
		t.Fatalf("%d lines, not one for each address: %+v", len(v), v)
	}
	if p := refusedOf(v, oddPassword, "1.2.3.4"); p.Times != 1000 || len(p.Who) != oddNames || p.More != 7-oddNames {
		t.Fatalf("the row of wrong passwords: %+v", p)
	}
	if s := refusedOf(v, oddPassword, "1.2.3.4").text(); s != "Wrong password (user0, user1, user2, user3 and 3 more), 1000 times, from 1.2.3.4" {
		t.Fatalf("in words: %s", s)
	}
	// A quiet time starts a new line.
	l.note(oddTwice, "", "", now.Add(oddGap+time.Minute))
	if n := len(l.view(oddShown)); n != 3 {
		t.Fatalf("%d lines after a quiet time", n)
	}
	// Many addresses can't grow it without end, and the busy line stays.
	for i := 0; i < 5*oddKeep; i++ {
		l.note(oddMany, "", fmt.Sprint("10.0.0.", i), now.Add(2*oddGap))
		l.note(oddCode, "", "5.6.7.8", now.Add(2*oddGap+time.Duration(i)*time.Millisecond))
	}
	if n := len(l.view(oddKeep * 2)); n != oddKeep {
		t.Fatalf("%d lines kept", n)
	}
	if n := refusedOf(l.view(oddKeep), oddCode, "5.6.7.8").Times; n < 5*oddKeep-1 {
		t.Fatalf("the busy line was pushed off: %d", n)
	}
	if ws := l.warnings(now.Add(2 * oddGap)); len(ws) != 1 || ws[0].Key != "wrong password" {
		t.Fatalf("warnings: %+v", ws)
	}
	if ws := l.warnings(now.Add(3 * time.Hour)); len(ws) != 0 {
		t.Fatalf("still warns hours later: %+v", ws)
	}
	var none *oddLog
	none.note(oddTwice, "", "", now)
	if none.view(5) != nil || odd(oddTwice, "", nil) != nil {
		t.Fatal("nothing should be nothing")
	}
}

// TestRefusedExchange: what someone would try at a shared exchange is refused
// and shows on the operator's page, under the address it came from.
func TestRefusedExchange(t *testing.T) {
	s := newSplit(t, "btc")
	tok := s.x.Shared()
	s.open()
	mallory, err := NewWallet(s.w.base, nil, nil)
	s.ok(err)
	mallory.SetName("mallory")
	const from = "203.0.113.9" // (what the web server in front says)
	send := func(path string, req any, hdr map[string]string) string {
		t.Helper()
		body, _ := json.Marshal(req)
		if hdr == nil {
			hdr = signedHeaders(mallory.Account, mallory.acctKey)(path, body)
		}
		hdr["X-Forwarded-For"] = "1.1.1.1, " + from // (the first part is the sender's own claim)
		code, out := rawPost(t, s.w.base+path, body, hdr)
		if code == http.StatusOK {
			t.Fatalf("%s wasn't refused: %s", path, out)
		}
		return out
	}
	for i := 0; i < 3; i++ {
		send("/v1/settle", SettleReq{VaultID: s.vault().id}, nil)
	}
	send("/v1/state", empty{}, map[string]string{})
	send("/v1/state", empty{}, map[string]string{hdrAdmin: "guess"})
	send("/v1/admin/health", empty{}, map[string]string{hdrAdmin: "guess again"})
	req := CashReq{mallory.Account}
	body, _ := json.Marshal(req)
	h := signedHeaders(mallory.Account, mallory.acctKey)("/v1/cashbalance", body)
	if code, out := rawPost(t, s.w.base+"/v1/cashbalance", body, h); code != http.StatusOK {
		t.Fatalf("a good one: %d %s", code, out)
	}
	send("/v1/cashbalance", req, h)
	h = signedHeaders(mallory.Account, mallory.acctKey)("/v1/cashbalance", body)
	h[hdrSig] = strings.Repeat("ab", 64)
	send("/v1/cashbalance", req, h)

	var hv XHealth
	admin := func(string, []byte) map[string]string { return map[string]string{hdrAdmin: tok} }
	s.ok(callHeaders("the exchange", httpClient, s.w.base, "/v1/admin/health", empty{}, &hv, admin))
	for kind, times := range map[string]int{oddOther: 3, oddNoLink: 1, oddWrongLink: 2, oddTwice: 1, oddSignature: 1} {
		if o := refusedOf(hv.Refused, kind, from); o.Times != times {
			t.Fatalf("%q: %d times on the page, want %d (%+v)", kind, o.Times, times, hv.Refused)
		}
	}
	if o := refusedOf(hv.Refused, oddOther, from); len(o.Who) != 1 || o.Who[0] != mallory.Account {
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
		return callAs("the watchtower", towerClient, url, "/v1/account/signin", AcctSignInReq{User: user, Auth: strings.Repeat("ab", 32)}, nil)
	}
	for i := 0; i < 3; i++ {
		if sign("nobody") == nil {
			t.Fatal("signed in without an account")
		}
	}
	var v TowerView
	admin := func(string, []byte) map[string]string { return map[string]string{hdrAdmin: tok} }
	if err := callHeaders("the watchtower", towerClient, url, "/v1/tower/view", empty{}, &v, admin); err != nil {
		t.Fatal(err)
	}
	if o := refusedOf(v.Refused, oddNoUser, ""); o.Times != 3 || len(o.Who) != 0 || !v.Shared {
		t.Fatalf("on the watchtower's page: %+v", v.Refused)
	}
	if callAs("the watchtower", towerClient, url, "/v1/tower/view", empty{}, &v) == nil {
		t.Fatal("the page opened without its link")
	}
}

// TestNewLink: a leaked admin link can be replaced.
func TestNewLink(t *testing.T) {
	x, err := NewExchange(nil, nil)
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
			x2, _ := NewExchange(nil, nil)
			if _, err := x2.Load(xfile); err != nil {
				t.Fatal(err)
			}
			return x2.adminToken
		}},
		{"watchtower", turl, "/v1/tower/newlink", "/v1/tower/view", tw.Shared, tw.SaveTo, func() string {
			t2, _ := NewTower(nil, nil)
			if _, err := t2.Load(tfile); err != nil {
				t.Fatal(err)
			}
			return t2.adminToken
		}},
	} {
		ask := func(path, token string, resp any) error {
			return callHeaders("it", httpClient, p.url, path, empty{}, resp, func(string, []byte) map[string]string { return map[string]string{hdrAdmin: token} })
		}
		expectRefused(t, ask(p.path, "", nil), "no secret link") // on one's own computer
		old := p.shared()
		file := map[string]string{"exchange": xfile, "watchtower": tfile}[p.name]
		p.save(file)
		expectRefused(t, ask(p.path, "", nil), "Only the operator")
		expectRefused(t, ask(p.path, old+"x", nil), "Only the operator")
		var r NewLinkResp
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
		writeStoredWas, addWas := writeStored, addStored
		no := func(string, []byte) error { return fmt.Errorf("the disk is full") }
		writeStored, addStored = no, no
		var r2 NewLinkResp
		err := ask(p.path, r.Token, &r2)
		writeStored, addStored = writeStoredWas, addWas
		expectRefused(t, err, "the old one still works")
		if err := ask(p.page, r.Token, nil); err != nil {
			t.Fatalf("%s: locked out: %v", p.name, err)
		}
	}
}
