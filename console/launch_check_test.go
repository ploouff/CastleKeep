//go:build !js

package main

// The tricks people try on any new site (../TESTING.md, BX), each against the
// programs as a server runs them: the admin page by its address, somebody
// else's id, prices and amounts of one's own, the same request a hundred times,
// guessed codes, scripts in names, files that shouldn't be there. What a
// crooked exchange or wallet can try with signatures is in attack_test.go,
// attack_review_test.go and app_rob.go. Test networks only.

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
	"castlekeep-console/watchtower"
)

// routesIn are the paths a program answers, as its source names them.
func routesIn(t *testing.T, file, from string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	named := map[string]string{"pagePath": talk.PagePath, "candlesPath": talk.CandlesPath, "marketsPath": talk.MarketsPath, "announcePath": talk.AnnouncePath,
		"aboutPath": talk.AboutPath, "reservesPath": talk.ReservesPath, "reservesProof": talk.ReservesProof}
	out := map[string]string{}
	_, rest, _ := strings.Cut(string(raw), from)
	for _, m := range regexp.MustCompile(`m\.Handle(?:Func)?\(("[^"]+"|\w+), (.*)`).FindAllStringSubmatch(rest, -1) {
		path := strings.Trim(m[1], `"`)
		if p, ok := named[path]; ok {
			path = p
		}
		if !strings.HasPrefix(path, "/") {
			t.Fatalf("%s: what path is %s?", file, m[1])
		}
		out[path] = m[2]
	}
	return out
}

func postTo(t *testing.T, url string, req any, hdr map[string]string) (int, string) {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	return rawPost(t, url, body, hdr)
}

func TestLaunchExchange(t *testing.T) {
	s := newSplit(t, "btc")
	tok := s.x.Shared()
	s.open()
	s.ok(s.w.Order("btc", "sell", 10_000_000))
	vault := s.vault().ID
	mallory, err := wallet.NewWallet(s.w.Base, nil, nil)
	s.ok(err)
	mallory.SetName("mallory")
	s.ok(mallory.Call("/v1/cashbalance", talk.CashReq{Account: mallory.Account}, &talk.CashResp{}))
	site := httptest.NewServer(exchangeSite(s.x))
	defer site.Close()
	signed := func(w *wallet.Wallet, path string, body []byte) map[string]string {
		return door.SignedHeaders(w.Account, w.AcctKey)(path, body)
	}
	routes := routesIn(t, "exchange/exchange.go", "func (x *Exchange) Handler()")
	if len(routes) < 45 {
		t.Fatalf("found only %d paths", len(routes))
	}
	orders := func() int { s.x.Mu.Lock(); defer s.x.Mu.Unlock(); return s.x.OrderSeq }
	open := map[string]bool{talk.AboutPath: true, talk.CandlesPath: true, talk.MarketsPath: true, talk.AnnouncePath: true, talk.ReservesPath: true}

	// 1. The admin page by its address, and every path without its key.
	t.Run("AdminByAddress", func(t *testing.T) {
		admins := 0
		for path, how := range routes {
			code, out := postTo(t, site.URL+path, talk.Empty{}, nil)
			if open[path] {
				if code != http.StatusOK && !strings.Contains(out, "nknown") {
					t.Errorf("%s is for everyone, but: %d %s", path, code, out)
				}
				continue
			}
			if code == http.StatusOK {
				t.Errorf("%s answers anyone: %s", path, out)
			}
			if !strings.Contains(how, "adminOnly") && !strings.Contains(path, "admin") {
				continue
			}
			admins++
			for who, hdr := range map[string]map[string]string{"nobody": nil, "a guess": {door.HdrAdmin: "admin"}, "an empty key": {door.HdrAdmin: ""},
				"a wallet": signed(mallory, path, []byte("{}"))} {
				if code, out := postTo(t, site.URL+path, talk.Empty{}, hdr); code != http.StatusForbidden || !strings.Contains(out, "Only the operator") {
					t.Errorf("%s for %s: %d %s", path, who, code, out)
				}
			}
			if code, _ := rawPost(t, site.URL+path+"?token="+tok, []byte("{}"), nil); code == http.StatusOK {
				t.Errorf("%s takes the key from the address, where logs keep it", path)
			}
		}
		if admins < 9 {
			t.Errorf("only %d paths for the operator", admins)
		}
		// The page itself is only the empty form: it holds nothing.
		for _, path := range []string{"/", "/admin", "/dashboard", "/admin/login"} {
			b := getPage(t, site.URL+path, 200)
			if strings.Contains(b, tok) || strings.Contains(b, s.w.Account) || strings.Contains(b, vault) {
				t.Errorf("%s shows something", path)
			}
		}
	})

	// 2, 4, 5. Somebody else's ids, and amounts nobody can have, at every path:
	// nothing moves.
	t.Run("OthersAndOddAmounts", func(t *testing.T) {
		cash := func() string {
			s.x.Mu.Lock()
			defer s.x.Mu.Unlock()
			b, _ := json.Marshal(s.x.CashOf)
			return string(b)
		}
		states := func() string {
			s.x.Mu.Lock()
			defer s.x.Mu.Unlock()
			l := s.x.Vaults[vault].States[len(s.x.Vaults[vault].States)-1]
			return fmt.Sprint(len(s.x.Vaults[vault].States), l.UserSats, l.ExchSats)
		}
		was, wasStates := cash(), states()
		wasOrders := orders()
		for path := range routes {
			if open[path] || strings.Contains(path, "admin") || path == "/v1/cash" {
				continue
			}
			for _, w := range []*wallet.Wallet{mallory, s.w} {
				for _, n := range []int64{-1, 0, -100_000_000, math.MinInt64, math.MaxInt64} {
					id := vault
					if w != s.w {
						id = "vault-that-is-mine" // (somebody else's is below)
					}
					req := map[string]any{"Account": w.Account, "Chain": "btc", "VaultID": id, "Side": "sell", "Sats": n, "Price": n, "PriceUnit": basics.PerDollar,
						"Trigger": n, "Trail": n, "Until": n, "MaxCents": n, "PriceFrom": n, "PriceTo": n, "Got": n, "Ref": strings.Repeat("r", 20), "Proto": talk.CentProto,
						"From": talk.SwapLeg{Chain: "btc", VaultID: id}, "To": talk.SwapLeg{Chain: "btc", VaultID: id}, "ID": n, "Fee": n, "Index": n}
					body, _ := json.Marshal(req)
					if code, out := rawPost(t, site.URL+path, body, signed(w, path, body)); code >= 500 {
						t.Errorf("%s with %d: %d %s", path, n, code, out)
					}
				}
			}
			for _, side := range []string{"sell", "buy"} {
				req := map[string]any{"Account": mallory.Account, "Chain": "btc", "VaultID": vault, "Side": side, "Sats": 1_000_000, "Price": basics.Dollars(1), "PriceUnit": basics.PerDollar,
					"MaxCents": 1_000_000, "Ref": strings.Repeat("m", 20), "Proto": talk.CentProto, "From": talk.SwapLeg{Chain: "btc", VaultID: vault}, "To": talk.SwapLeg{Chain: "btc", VaultID: vault}, "ID": 1}
				body, _ := json.Marshal(req)
				code, out := rawPost(t, site.URL+path, body, signed(mallory, path, body))
				if strings.Contains(out, s.w.Account) {
					t.Errorf("%s tells mallory about the other wallet: %d %s", path, code, out)
				}
				// The same, saying it's the other one's account.
				req["Account"] = s.w.Account
				body, _ = json.Marshal(req)
				if code, out = rawPost(t, site.URL+path, body, signed(mallory, path, body)); code == http.StatusOK && path != "/v1/starter/info" && path != "/v1/first/info" && path != "/v1/info" && path != "/v1/eth/info" {
					t.Errorf("%s does it in the other wallet's name: %s", path, out)
				}
			}
		}
		if now := cash(); now != was {
			t.Errorf("cash moved: %s, now %s", was, now)
		}
		if now := states(); now != wasStates {
			t.Errorf("the vault moved: %s, now %s", wasStates, now)
		}
		if now := orders(); now != wasOrders {
			t.Errorf("%d orders were placed", now-wasOrders)
		}
	})

	// 4. A price of one's own: there's none to give. What a trade costs is what
	// the exchange works out, whatever else the request says.
	t.Run("OwnPrice", func(t *testing.T) {
		s.x.SetLimits(door.DefaultLimits()) // (it sent a lot just now)
		price, _, _ := s.x.PriceOf("btc")
		before := s.x.CashOf[s.w.Account]
		s.ok(s.w.Order("btc", "buy", 1_000_000))
		paid := before - s.x.CashOf[s.w.Account]
		if want := basics.TradeCost(true, 1_000_000, price); paid != want {
			t.Fatalf("paid %d cents, want %d", paid, want)
		}
		_, uh := rules.NewSecret()
		body, _ := json.Marshal(map[string]any{"VaultID": vault, "Side": "buy", "Sats": 1_000_000, "UHash": uh, "Price": 1, "Cents": 1, "Cost": 0, "Total": 1})
		code, out := rawPost(t, site.URL+"/v1/order", body, signed(s.w, "/v1/order", body))
		var o talk.StateOffer
		if code != http.StatusOK || json.Unmarshal([]byte(out), &o) != nil || o.Price != price {
			t.Fatalf("a price in the request: %d %s", code, out)
		}
		s.w.Tick() // (gives the offer up again)
		body, _ = json.Marshal(map[string]any{"Account": mallory.Account, "Added": 1 << 50, "CashCents": 1 << 50, "Cents": 1 << 50})
		var c talk.CashResp
		if code, out := rawPost(t, site.URL+"/v1/cash", body, signed(mallory, "/v1/cash", body)); code != http.StatusOK || json.Unmarshal([]byte(out), &c) != nil || c.Added != talk.TestCashCents {
			t.Fatalf("test cash of one's own choice: %d %s", code, out)
		}
	})

	// 7. The same thing a hundred times at once.
	t.Run("HundredTimes", func(t *testing.T) {
		all := func(send func(i int) (int, string)) (good int, said map[string]int) {
			var wg sync.WaitGroup
			var mu sync.Mutex
			said = map[string]int{}
			for i := 0; i < 100; i++ {
				i := i
				wg.Add(1)
				go func() {
					defer wg.Done()
					code, out := send(i)
					mu.Lock()
					defer mu.Unlock()
					if code == http.StatusOK {
						good++
					} else {
						said[out]++
					}
				}()
			}
			wg.Wait()
			return good, said
		}
		// One request, copied: it counts once.
		s.x.Mu.Lock()
		s.x.CashOf[mallory.Account] = 0
		s.x.Mu.Unlock()
		body, _ := json.Marshal(talk.CashReq{Account: mallory.Account})
		h := signed(mallory, "/v1/cash", body)
		if n, said := all(func(int) (int, string) { return rawPost(t, site.URL+"/v1/cash", body, h) }); n != 1 {
			t.Errorf("one request counted %d times (%v)", n, said)
		}
		// A hundred of one's own: up to the limit, not beyond.
		s.x.SetLimits(door.DefaultLimits())
		all(func(int) (int, string) {
			return rawPost(t, site.URL+"/v1/cash", body, signed(mallory, "/v1/cash", body))
		})
		s.x.Mu.Lock()
		got := s.x.CashOf[mallory.Account]
		s.x.Mu.Unlock()
		if got != door.DefaultLimits().CashCents {
			t.Errorf("a hundred times test cash made %d cents, the limit is %d", got, door.DefaultLimits().CashCents)
		}
		// One order, sent again and again because no answer came: one order.
		s.x.SetLimits(door.DefaultLimits())
		was := orders()
		price, _, _ := s.x.PriceOf("btc")
		place := talk.PlaceReq{Account: s.w.Account, Chain: "btc", VaultID: vault, Side: "sell", Price: 3 * price, Sats: 1_000_000, PriceUnit: basics.PerDollar, Proto: talk.CentProto, Ref: "the-same-order-again"}
		pb, _ := json.Marshal(place)
		all(func(int) (int, string) {
			return rawPost(t, site.URL+"/v1/book/place", pb, signed(s.w, "/v1/book/place", pb))
		})
		if n := orders() - was; n != 1 {
			t.Errorf("one order was placed %d times", n)
		}
		// A hundred different ones: no more coins promised than the vault holds.
		s.x.SetLimits(door.DefaultLimits())
		n, _ := all(func(i int) (int, string) {
			p := place
			p.Ref, p.Sats = fmt.Sprintf("another-order-%06d", i), 40_000_000
			b, _ := json.Marshal(p)
			return rawPost(t, site.URL+"/v1/book/place", b, signed(s.w, "/v1/book/place", b))
		})
		s.x.Mu.Lock()
		v := s.x.Vaults[vault]
		promised, holds := s.x.Books["btc"].Reserved(vault, "sell"), v.States[len(v.States)-1].UserSats
		s.x.Mu.Unlock()
		if n == 0 || promised > holds {
			t.Errorf("%d orders promise %d of the %d in the vault", n, promised, holds)
		}
	})
	s.x.SetLimits(door.DefaultLimits())
	s.x.Mu.Lock()
	for _, b := range s.x.Books {
		for _, o := range b.Orders {
			if o.Live() {
				o.Status = "cancelled"
			}
		}
	}
	s.x.Mu.Unlock()
	s.ok(s.w.Settle("btc")) // and the vault still works
}

func getPage(t *testing.T, url string, want int) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	if want != 0 && r.StatusCode != want {
		t.Errorf("%s: %d", url, r.StatusCode)
	}
	return string(b)
}

func TestLaunchAccounts(t *testing.T) {
	tw, _ := testTower(t)
	tok := tw.Shared()
	site := httptest.NewServer(towerSite(tw))
	defer site.Close()
	hex64 := func(b byte) string { return strings.Repeat(hex.EncodeToString([]byte{b}), 32) }
	up := func(user string, more map[string]any) (int, string) {
		m := map[string]any{"User": user, "Auth": hex64(1), "Rec": hex64(2), "WrapP": make([]byte, 60), "WrapR": make([]byte, 60), "Backup": basics.NewToken() + basics.NewToken(),
			"Seq": time.Now().UnixMilli(), "Nonce": make([]byte, 12), "Data": make([]byte, 200), "Device": "Desk"}
		m["Backup"] = m["Backup"].(string)[:64]
		for k, v := range more {
			m[k] = v
		}
		return postTo(t, site.URL+"/v1/account/new", m, nil)
	}
	in := func(user, auth string) (int, string) {
		return postTo(t, site.URL+"/v1/account/signin", talk.AcctSignInReq{User: user, Auth: auth, Device: "Elsewhere"}, nil)
	}

	// 8. Making oneself the operator at sign-up.
	code, out := up("eve", map[string]any{"Admin": true, "admin": true, "Role": "operator", "Fails": -1000, "Wait": -1, "TwoStep": "AAAA", "TwoStepLast": 1, "Session": hex64(9), "Token": tok[:8]})
	var r talk.AcctNewResp
	if code != http.StatusOK || json.Unmarshal([]byte(out), &r) != nil {
		t.Fatalf("signing up: %d %s", code, out)
	}
	tw.Mu.Lock()
	a := tw.Accounts["eve"]
	if a == nil || a.Fails != 0 || a.Wait != 0 || a.TwoStep != nil || a.Session == hex64(9) || a.Session == watchtower.TokenHash(hex64(9)) {
		t.Errorf("sign-up took more than it asks for: %+v", a)
	}
	tw.Mu.Unlock()
	for path, how := range routesIn(t, "watchtower/watchtower.go", "func (t *Tower) Handler()") {
		if !strings.Contains(how, "adminOnly") {
			continue
		}
		for who, key := range map[string]string{"nobody": "", "eve's session": r.Session, "a guess": "admin"} {
			if code, out := postTo(t, site.URL+path, watchtower.TowerAccountReq{User: "eve", Op: "delete"}, map[string]string{door.HdrAdmin: key}); code != http.StatusForbidden {
				t.Errorf("%s for %s: %d %s", path, who, code, out)
			}
		}
	}

	// 9. Guessing, many at once: only a few guesses are looked at.
	var wg sync.WaitGroup
	var mu sync.Mutex
	said := map[string]int{}
	for i := 0; i < 80; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, out := in("eve", hex64(byte(10+i)))
			mu.Lock()
			defer mu.Unlock()
			switch {
			case code == http.StatusOK:
				said["in"]++
			case strings.Contains(out, "Too many wrong tries"):
				said["waits"]++
			case strings.Contains(out, "Wrong password"):
				said["looked at"]++
			default:
				said[out]++
			}
		}()
	}
	wg.Wait()
	if said["in"] != 0 || said["looked at"] > watchtower.AcctFailsFree || said["looked at"]+said["waits"] != 80 {
		t.Errorf("80 guesses at once: %v", said)
	}
	if code, out := in("eve", hex64(1)); code == http.StatusOK {
		t.Errorf("the right one goes through while it waits, so a guess would too: %s", out)
	}

	// 11, 14. Scripts and questions to a database, as names.
	for _, bad := range []string{`<script>alert(1)</script>`, `"><img src=x onerror=alert(1)>`, `' OR 1=1 --`, `x'; DROP TABLE users; --`, `../../etc/passwd`, `{"$gt":""}`, "eve\x00", "éve", "${7*7}"} {
		if code, out := up(bad, nil); code == http.StatusOK {
			t.Errorf("%q can be a username: %s", bad, out)
		}
		if code, out := in(bad, hex64(1)); code == http.StatusOK || strings.Contains(out, "<") {
			t.Errorf("signing in as %q: %d %s", bad, code, out)
		}
	}
	// A wallet's name isn't checked, and the operator's page shows it: the
	// answer can't be read as a page, and the page writes it as text (esc).
	evil := `<img src=x onerror=alert(document.cookie)>`
	if _, err := tw.Update(talk.TowerUpdate{Wallet: evil, Token: basics.NewToken(), Name: evil}); err != nil && !strings.Contains(err.Error(), "name") {
		t.Fatal(err)
	}
	code, out = postTo(t, site.URL+"/v1/tower/view", talk.Empty{}, map[string]string{door.HdrAdmin: tok})
	if code != http.StatusOK || strings.Contains(out, "<img") {
		t.Errorf("the operator's view: %d %s", code, out)
	}

	// 12. Something else than a wallet's copy: it stays locked data, is never
	// a page, and can't be big.
	k, _ := wallet.NewBackupKey("photo", testBackupPass)
	put := talk.BackupPutReq{ID: k.ID, Token: k.Token, New: true, Seq: 1, Nonce: make([]byte, 12), Data: []byte("<!doctype html><script>alert(1)</script>")}
	if code, out := postTo(t, site.URL+"/v1/backup/put", put, nil); code != http.StatusOK {
		t.Fatalf("a copy: %d %s", code, out)
	}
	body, _ := json.Marshal(talk.BackupGetReq{ID: k.ID, Token: k.Token})
	resp, err := http.Post(site.URL+"/v1/backup/get", "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/json" || resp.Header.Get("X-Content-Type-Options") != "nosniff" || strings.Contains(string(b), "<script") {
		t.Errorf("a copy comes back as %v: %s", resp.Header, b)
	}
	put.New, put.Seq, put.Data = false, 2, make([]byte, watchtower.BackupMax+1)
	if code, _ := postTo(t, site.URL+"/v1/backup/put", put, nil); code == http.StatusOK {
		t.Error("a copy of any size is taken")
	}
}

// TestLaunchFiles (3, 13): files that must not be on a site aren't, wherever
// they lie next to the programs, and there are no keys in the pages.
func TestLaunchFiles(t *testing.T) {
	x, err := exchange.NewExchange(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tw, _ := testTower(t)
	xtok, ttok := x.Shared(), tw.Shared()
	dir := t.TempDir()
	x.SaveTo(filepath.Join(dir, "exchange.json"))
	tw.SaveTo(filepath.Join(dir, "watchtower.json"))
	copyNow(x, t)
	for _, f := range []string{".env", ".git/config", "backup.sql", "id_rsa"} {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o700)
		if err := os.WriteFile(filepath.Join(dir, f), []byte("SECRET=hunter2"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	web, err := (&webApp{dir: dir, built: true, stamp: "x"}).handler(nil)
	if err != nil {
		t.Fatal(err)
	}
	saved, _ := os.ReadFile(filepath.Join(dir, "exchange.json"))
	if len(saved) < 100 {
		t.Fatalf("no saved file: %s", saved)
	}
	secrets := []string{"hunter2", xtok, ttok, "module castlekeep-console", "BEGIN OPENSSH", "BEGIN EC", "BEGIN RSA", "goroutine "}
	for name, h := range map[string]http.Handler{"exchange": door.OwnPagesUnless(true, exchangeSite(x)), "watchtower": door.OwnPagesUnless(true, towerSite(tw)), "web": web} {
		srv := httptest.NewServer(h)
		defer srv.Close()
		for _, path := range []string{"/", "/.env", "/.git/config", "/.git/HEAD", "/exchange.json", "/watchtower.json", "/backups/", "/backups/exchange-2026-12-31.json", "/../exchange.json",
			"/%2e%2e/exchange.json", "/..%2f..%2fexchange.json", "/..%5cexchange.json", "/boot.js/../exchange.json", "/castlekeep.wasm/../.env", "/go.mod", "/exchange.go", "/id_rsa", "/backup.sql",
			"/debug/pprof/", "/debug/vars", "/metrics", "/server-status", "/phpinfo.php", "/wp-admin", "/web/", "/contract/", "/index.html", "/boot.js", "/rob", "/extension", "/reserves", "/version"} {
			b := getPage(t, srv.URL+path, 0)
			for _, s := range secrets {
				if strings.Contains(b, s) {
					t.Errorf("%s%s shows %q", name, path, s)
				}
			}
			if strings.Contains(b, `"Version"`) && strings.Contains(b, `"Chains"`) {
				t.Errorf("%s%s shows a saved file", name, path)
			}
		}
	}
	if info, err := os.Stat(filepath.Join(dir, "exchange.json")); err != nil || info.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Errorf("others on the server can read the saved file: %v, %v", info.Mode(), err)
	}
}

// copyNow makes a daily copy of the exchange's file.
func copyNow(x *exchange.Exchange, t *testing.T) {
	t.Helper()
	x.Mu.Lock()
	defer x.Mu.Unlock()
	x.Save()
	x.Daily.CopyDaily(x.File, time.Now(), nil, func(string) error { return nil })
}

// TestNodeAddressWithKey: a node provider's address has the key in it, and a
// shared server would tell it to everyone.
func TestNodeAddressWithKey(t *testing.T) {
	key := strings.Repeat("a1B2c3D4", 4)
	for _, a := range []string{
		"https://sepolia.infura.io/v3/" + key, "https://eth-sepolia.g.alchemy.com/v2/" + key[:20] + "_-" + key[:8],
		"https://some-name.quiknode.pro/" + strings.ToLower(key) + "/", "https://node.example/?api-key=" + key[:8] + "-" + key[:4] + "-" + key[:12],
		"https://" + strings.ToLower(key) + ".node.example/rpc", "https://me:word@node.example",
	} {
		if err := nodesToShare(true, map[string]string{"eth": a}); err == nil || strings.Contains(err.Error(), key[:8]) {
			t.Errorf("%s: %v", a, err)
		}
		if err := nodesToShare(false, map[string]string{"eth": a}); err != nil {
			t.Errorf("on one's own computer: %v", err)
		}
	}
	for _, c := range nodes.EVMAll() {
		if holdsKey(c.RPC) {
			t.Errorf("the usual address for %s: %s", c.ID, c.RPC)
		}
	}
}

// TestNoSecretsInSources: nothing that looks like a key somebody could use is
// in the files that go to GitHub.
func TestNoSecretsInSources(t *testing.T) {
	looks := map[string]*regexp.Regexp{
		"a private key":       regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----\s*\n[A-Za-z0-9+/]{40}`),
		"an AWS key":          regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
		"a GitHub token":      regexp.MustCompile(`\b(ghp|gho|ghs|github_pat)_[A-Za-z0-9_]{30,}\b`),
		"an API key":          regexp.MustCompile(`\bsk-[A-Za-z0-9-]{24,}\b`),
		"a Google key":        regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`),
		"a webhook":           regexp.MustCompile(`https://(discord\.com/api/webhooks/\d{17,}|hooks\.slack\.com/services/T[A-Z0-9]{8,}/B)`),
		"a DuckDNS token":     regexp.MustCompile(`(?i)duckdns[^\n]{0,60}token[^\n]{0,10}[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`),
		"an admin link":       regexp.MustCompile(`castlekeep\.duckdns\.org[^\s"]*[?&]token=[0-9a-f]{16,}`),
		"a node's key":        regexp.MustCompile(`(infura\.io/v3|alchemy\.com/v2|quiknode\.pro)/[A-Za-z0-9_-]{20,}`),
		"a database password": regexp.MustCompile(`\b(postgres|mysql|mongodb(\+srv)?)://[^\s:/"]+:[^\s@"]+@`),
	}
	files := 0
	err := filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); n == ".git" || n == ".claude" || n == "node_modules" || n == "target" || p == filepath.Join("..", "..") {
				return fs.SkipDir
			}
			return nil
		}
		if n := d.Name(); strings.HasPrefix(n, ".env") || strings.HasPrefix(n, "wallet-") && strings.HasSuffix(n, ".json") || n == "exchange.json" || n == "watchtower.json" || n == "miner.json" || strings.HasPrefix(n, "id_") {
			t.Errorf("%s doesn't belong in the sources", p)
		}
		info, err := d.Info()
		if err != nil || info.Size() > 4<<20 {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files++
		for what, re := range looks {
			if re.Match(b) {
				t.Errorf("%s: looks like %s", p, what)
			}
		}
		return nil
	})
	if err != nil || files < 100 {
		t.Fatalf("looked at %d files: %v", files, err)
	}
}
