//go:build !js

package main

// Attacks tried on purpose while reading the code the way a thief would
// (2026-12-25). Each test does what the attacker would do and checks it
// doesn't work.

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/store"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
	"castlekeep-console/watchtower"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/wire"
)

// A signed request may only touch the signer's own account. The exchange used
// to skip that check when the request couldn't be read as a whole, and then
// answer it anyway if only its end was bad: "{...the victim's...} x".
func TestAttackBadRequestEnding(t *testing.T) {
	s := newSplit(t, "btc")
	s.x.Shared()
	s.open()
	_, err0 := s.w.AddCash()
	s.ok(err0)
	mallory, err := wallet.NewWallet(s.w.Base, nil, nil)
	s.ok(err)
	mallory.SetName("mallory")
	s.ok(mallory.Call("/v1/cashbalance", talk.CashReq{Account: mallory.Account}, &talk.CashResp{}))

	good := `{"Account":"` + s.w.Account + `"}`
	for _, end := range []string{" x", "{}", "]", "\x00", " " + good, ","} {
		for _, path := range []string{"/v1/cashbalance", "/v1/cash", "/v1/starter"} {
			body := []byte(good + end)
			code, out := rawPost(t, s.w.Base+path, body, door.SignedHeaders(mallory.Account, mallory.AcctKey)(path, body))
			if code == http.StatusOK || strings.Contains(out, "CashCents") {
				t.Errorf("%s with %q after the victim's request: %d %s", path, end, code, out)
			}
		}
	}
	// Spaces and a new line at the end are fine, as any program may send them.
	body := []byte(`{"Account":"` + mallory.Account + `"}` + " \r\n")
	if code, out := rawPost(t, s.w.Base+"/v1/cashbalance", body, door.SignedHeaders(mallory.Account, mallory.AcctKey)("/v1/cashbalance", body)); code != http.StatusOK {
		t.Errorf("a good request: %d %s", code, out)
	}
}

// The exchange must see the deposit itself: it used to check only that the
// transaction a wallet named was in a block, not that it pays the vault, or
// how much. So 0.01 locked (or any transaction at all) could be sold as 50.
func TestAttackFakeDeposit(t *testing.T) {
	s := newSplit(t, "btc")
	xc, wc := s.x.Chains["btc"], s.w.Chains["btc"]
	// sellAs opens a vault the way a wallet does, says it locked amt, and
	// sells half of that.
	sellAs := func(amt int64, deposit func(def *rules.VaultDef) wire.OutPoint) error {
		k, _ := btcec.NewPrivateKey()
		pay := s.w.WalletScript("btc")
		var keys talk.OpenKeysResp
		s.ok(s.w.Call("/v1/open/keys", talk.OpenKeysReq{Account: s.w.Account, Chain: "btc", UserPub: basics.Xonly(k), UserPay: pay, NoDust: true}, &keys))
		def, err := rules.NewVaultDef(basics.Xonly(k), keys.ExchPub, pay, keys.ExchPay, keys.Delay, keys.D2)
		s.ok(err)
		def.Anchors, def.NoDust = keys.Anchors, keys.NoDust
		s.ok(def.SetMuSig2(keys.MuSig2))
		out := deposit(def)
		u, uh := rules.NewSecret()
		var st talk.OpenStartResp
		if err := s.w.Call("/v1/open/start", talk.OpenStartReq{VaultID: keys.VaultID, Amt: amt, FundOut: out, UHash: uh}, &st); err != nil {
			return err
		}
		g := def.BuildGen(0, out, amt, amt, 0)
		s0, err := def.BuildState(g, 0, 0, "Opening balance", amt, 0, st.RHash, uh)
		s.ok(err)
		s.ok(s.w.Call("/v1/open/finish", talk.OpenFinishReq{VaultID: keys.VaultID, ExitSig: def.VaultPath(g).Sign(g.ExitTx, k), RefundSig: def.RefundPath(g).Sign(g.RefundTx, k), UserSigE: def.StatePath(g).Sign(s0.Etx, k)}, nil))
		s.mine(1)
		_, uh2 := rules.NewSecret()
		var off talk.StateOffer
		if err := s.w.Call("/v1/order", talk.OrderReq{VaultID: keys.VaultID, Side: "sell", Sats: amt / 2, UHash: uh2, Fee: 0}, &off); err != nil {
			return err
		}
		n, err := def.BuildState(g, 1, 0, off.Label, off.UserSats, off.ExchSats, off.RHash, uh2)
		s.ok(err)
		return s.w.Call("/v1/order/commit", talk.CommitReq{VaultID: keys.VaultID, Index: 1, UserSigE: def.StatePath(g).Sign(n.Etx, k), USecretPrev: u}, &talk.CommitResp{})
	}
	pay := func(script []byte, sats int64) wire.OutPoint {
		tx, err := wc.BuildDeposit(script, sats)
		s.ok(err)
		s.ok(xc.C.Send(tx))
		wc.Learn(tx)
		return wire.OutPoint{Hash: tx.TxHash(), Index: 0}
	}
	for _, c := range []struct {
		what    string
		amt     int64
		deposit func(d *rules.VaultDef) wire.OutPoint
	}{
		{"0.01 locked, said to be 50", 50 * basics.Unit, func(d *rules.VaultDef) wire.OutPoint { return pay(d.VaultScript(0), basics.Unit/100) }},
		{"a payment to someone else", basics.Unit / 10, func(d *rules.VaultDef) wire.OutPoint { return pay(xc.Pay, basics.Unit/10) }},
		{"an output that isn't there", basics.Unit / 10, func(d *rules.VaultDef) wire.OutPoint {
			op := pay(d.VaultScript(0), basics.Unit/10)
			op.Index = 7
			return op
		}},
	} {
		before := s.x.Cash(s.w.Account)
		if err := sellAs(c.amt, c.deposit); err == nil {
			t.Errorf("%s: sold for %s", c.what, basics.FmtUSD(s.x.Cash(s.w.Account)-before))
		} else {
			expectRefused(t, err, "deposit")
		}
	}
	// The same steps with an honest deposit do work.
	before := s.x.Cash(s.w.Account)
	s.ok(sellAs(basics.Unit/10, func(d *rules.VaultDef) wire.OutPoint { return pay(d.VaultScript(0), basics.Unit/10) }))
	if s.x.Cash(s.w.Account) == before {
		t.Fatal("an honest sale brought nothing")
	}
}

// Any website open in the same browser can send requests to a program on this
// computer. The wallet did what they said: "send my coins to this address".
func TestAttackOtherWebsite(t *testing.T) {
	asked := 0
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { asked++ })
	for _, x := range []struct {
		what, method, host string
		head               map[string]string
		ok                 bool
	}{
		{"the wallet's own page", "POST", "127.0.0.1:9300", map[string]string{"Origin": "http://127.0.0.1:9300", "Sec-Fetch-Site": "same-origin", "Sec-Fetch-Mode": "cors"}, true},
		{"the same, opened as localhost", "POST", "localhost:9300", map[string]string{"Origin": "http://localhost:9300"}, true},
		{"reading its own page", "GET", "127.0.0.1:9300", map[string]string{"Sec-Fetch-Site": "same-origin", "Sec-Fetch-Mode": "cors"}, true},
		{"the address bar", "GET", "127.0.0.1:9300", map[string]string{"Sec-Fetch-Site": "none", "Sec-Fetch-Mode": "navigate"}, true},
		{"a link on another page", "GET", "127.0.0.1:9300", map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate"}, true},
		{"another program", "POST", "127.0.0.1:9200", nil, true},
		{"IPv6", "POST", "[::1]:9200", nil, true},
		{"another website", "POST", "127.0.0.1:9300", map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Site": "cross-site", "Content-Type": "text/plain"}, false},
		{"another website, an old browser", "POST", "127.0.0.1:9300", map[string]string{"Origin": "https://evil.example"}, false},
		{"another program's page on this computer", "POST", "127.0.0.1:9300", map[string]string{"Origin": "http://127.0.0.1:3000", "Sec-Fetch-Site": "same-site"}, false},
		{"a page that hides who it is", "POST", "127.0.0.1:9300", map[string]string{"Origin": "null"}, false},
		{"a browser extension", "POST", "127.0.0.1:9300", map[string]string{"Origin": "chrome-extension://abcdefgh"}, false},
		{"a form on another page", "POST", "127.0.0.1:9300", map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate"}, false},
		{"reading from another page", "GET", "127.0.0.1:9300", map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "no-cors"}, false},
		{"a website that points its name here", "GET", "evil.example:9300", map[string]string{"Sec-Fetch-Site": "same-origin"}, false},
		{"the same, sending", "POST", "evil.example:9300", map[string]string{"Origin": "http://evil.example:9300", "Sec-Fetch-Site": "same-origin"}, false},
		{"a name that only starts like this computer's", "POST", "127.0.0.1.evil.example", nil, false},
		{"a name that only ends like it", "POST", "evillocalhost", nil, false},
	} {
		r := httptest.NewRequest(x.method, "/api/action", strings.NewReader(`{"action":"send"}`))
		r.Host = x.host
		for k, v := range x.head {
			r.Header.Set(k, v)
		}
		asked = 0
		rec := httptest.NewRecorder()
		door.OwnPages(inner).ServeHTTP(rec, r)
		if (asked == 1) != x.ok || !x.ok && rec.Code != http.StatusForbidden {
			t.Errorf("%s: let through %v (%d), want %v", x.what, asked == 1, rec.Code, x.ok)
		}
	}
	// Every program that listens goes through it.
	serves := regexp.MustCompile(`http\.Serve\(|\bServeHTTP\(ln|http\.Server\{`)
	n := 0
	for _, file := range sourceFiles(t) {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if !serves.MatchString(line) || strings.HasPrefix(line, "func ServeHTTP(") || strings.Contains(line, "Handler: h, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: time.Minute,") && file == "door/limits.go" {
				continue
			}
			n++
			if !strings.Contains(line, "OwnPages") && !strings.Contains(line, "ownPagesOrExtension") {
				t.Errorf("%s:%d answers other websites too: %s", file, i+1, strings.TrimSpace(line))
			}
		}
	}
	if n < 6 {
		t.Errorf("only %d places found where a program listens", n)
	}
}

// Text that finds its way into a page can't run there: only our own scripts do.
func TestPagePolicy(t *testing.T) {
	for _, name := range []string{"web/index.html", "web/exchange.html", "web/tower.html", "web/reserves.html"} {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		page := string(b)
		rec := httptest.NewRecorder()
		door.ServePage(rec, httptest.NewRequest("GET", "/", nil), page)
		p := rec.Header().Get("Content-Security-Policy")
		if n := strings.Count(page, "<script"); n == 0 || strings.Count(p, "'sha256-") != n {
			t.Errorf("%s: %d scripts, but the policy names %d", name, n, strings.Count(p, "'sha256-"))
		}
		scripts, _, _ := strings.Cut(p[strings.Index(p, "script-src"):], ";")
		if strings.Contains(scripts, "unsafe-inline") || strings.Contains(scripts, "'unsafe-eval'") || strings.Contains(scripts, "https:") || strings.Contains(scripts, "wasm") {
			t.Errorf("%s: %s", name, scripts)
		}
		if m := regexp.MustCompile(`(?i)<[a-z][^>]*\son[a-z]+\s*=`).FindString(page); m != "" {
			t.Errorf("%s has a script in an attribute, which the policy stops: %s", name, m)
		}
		if rec.Header().Get("X-Frame-Options") != "DENY" || rec.Header().Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s: headers %v", name, rec.Header())
		}
		if rec.Header().Get("Cross-Origin-Opener-Policy") != "same-origin" || !strings.Contains(rec.Header().Get("Permissions-Policy"), "camera=()") {
			t.Errorf("%s: headers %v", name, rec.Header())
		}
		// Only a page that came over HTTPS says to come back that way: on one's own computer there's none.
		if s := rec.Header().Get("Strict-Transport-Security"); s != "" {
			t.Errorf("%s asks for HTTPS on this computer: %s", name, s)
		}
		over, r := httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil)
		r.Header.Set("X-Forwarded-Proto", "https")
		door.ServePage(over, r, page)
		if s := over.Header().Get("Strict-Transport-Security"); !strings.HasPrefix(s, "max-age=") || strings.Contains(s, "includeSubDomains") {
			t.Errorf("%s over HTTPS: %q", name, s)
		}
		with := door.PagePolicy(withVersion(page, "x", "\n<script src=\"boot.js\"></script>"))
		if !strings.Contains(with, "'wasm-unsafe-eval'") {
			t.Errorf("%s with the wallet in it: %s", name, with)
		}
		if door.PagePolicy(strings.ReplaceAll(strings.ReplaceAll(page, "\r\n", "\n"), "\n", "\r\n")) != p {
			t.Errorf("%s: another policy with Windows line ends", name)
		}
	}
}

// Settling pays the split of that moment. The wallet used to send its
// signature on it with the request: an exchange could refuse, keep it, let the
// user buy more, and then close the vault with the old split. It mustn't leave
// the wallet first, and once both signatures exist nothing newer may be signed.
func TestAttackKeptSettleSignature(t *testing.T) {
	for _, chain := range []string{"eth", "sol"} {
		t.Run(chain, func(t *testing.T) {
			s := newSplitEth(t, chain)
			s.open()
			s.ok(s.w.Order(chain, "sell", 60_000_000))
			// The exchange says no, and keeps what it got.
			var got []talk.EthSettleReq
			s.w.Base = keepsRequests(t, s.w.Base, "/v1/eth/settle", func(body []byte) {
				var r talk.EthSettleReq
				json.Unmarshal(body, &r)
				got = append(got, r)
			}, true)
			if err := s.w.Settle(chain); err == nil {
				t.Fatal("settled without the exchange")
			}
			if len(got) != 1 || len(got[0].UserSig) != 0 {
				t.Fatalf("the exchange got our settle signature before giving its own: %+v", got)
			}
			s.ok(s.w.Order(chain, "buy", 10_000_000)) // nothing was signed, so trading goes on
		})
	}
	t.Run("eth, not in a block", func(t *testing.T) {
		s := newSplitEth(t, "eth")
		s.open()
		s.ok(s.w.Order("eth", "sell", 60_000_000))
		s.ok(s.w.Settle("eth"))
		v := s.w.EVM["eth"].Vault
		v.CloseTx, v.Closed = "", "" // as if the node had said it failed
		for id := range s.x.EVM["eth"].Vaults {
			s.x.EVM["eth"].Vaults[id].Settling = false // and this exchange doesn't mind
		}
		s.refused(s.w.Order("eth", "buy", 10_000_000), "started settling")
		s.refused(s.w.Capacity("eth", 10_000_000), "started settling")
		if !settlingKept.Match(s.copyFile()) {
			t.Error("not kept in the wallet's file")
		}
	})
	t.Run("btc, not in a block", func(t *testing.T) {
		s := newSplit(t, "btc")
		s.open()
		s.ok(s.w.Order("btc", "sell", 60_000_000))
		s.ok(s.w.Settle("btc"))
		s.vault().Reopen()
		for _, v := range s.x.Vaults {
			v.Settling = false
		}
		s.refused(s.w.Order("btc", "buy", 10_000_000), "started settling")
		s.refused(s.w.Capacity("btc", 10_000_000), "started settling")
		if !settlingKept.Match(s.copyFile()) {
			t.Error("not kept in the wallet's file")
		}
	})
}

var settlingKept = regexp.MustCompile(`"Settling": ?true`)

// keepsRequests passes requests on to base, and shows those for path to see.
// With no set it answers them with a no itself.
func keepsRequests(t *testing.T, base, path string, see func([]byte), no bool) string {
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	on := httputil.NewSingleHostReverseProxy(u)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == path {
			b, _ := io.ReadAll(r.Body)
			see(b)
			if no {
				door.WriteErr(w, http.StatusBadRequest, "Not today.")
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(b))
		}
		on.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// An exit's window ends with nobody having sent in a state: the contract then
// pays the deposits back. If the newest state pays the user less than that,
// their watchtower used to leave it. But a dishonest exchange can wait for the
// last moment and send in an older state that pays the user even less, when
// it's too late to answer. So the newest state goes in at once if there's any
// older one like that.
func TestAttackLastMoment(t *testing.T) {
	for _, how := range []struct {
		chain     string
		pq, tower bool
	}{{"eth", false, false}, {"eth", false, true}, {"eth", true, false}, {"sol", false, false}, {"sol", false, true}} {
		name := how.chain
		if how.pq {
			name += ", quantum"
		}
		if how.tower {
			name += ", watchtower"
		}
		t.Run(name, func(t *testing.T) {
			s := newSplitEth(t, how.chain)
			s.pq = how.pq
			var tw *watchtower.Tower
			if how.tower {
				var err error
				tw, err = watchtower.NewTower(nil, nil)
				s.ok(err)
				s.ok(s.ee.FundAddress(tw.AttachEVM(how.chain, s.ee.Endpoint()), basics.Unit))
				srv := httptest.NewServer(tw.Handler())
				t.Cleanup(srv.Close)
				s.w.UseTower(srv.URL)
			}
			s.open()
			s.ok(s.w.Order(how.chain, "sell", 80_000_000)) // #1: the user has 0.2 of the 1 locked
			s.ok(s.w.Order(how.chain, "buy", 70_000_000))  // #2: and 0.9
			s.ok(s.w.Admin(how.chain, "offline", 0))       // "gone"
			s.ok(s.w.Exit(how.chain))
			for i := 0; i < 3; i++ {
				s.ok(s.ee.MineEth(1, 0))
				if tw != nil {
					tw.Tick() // the wallet is closed
				} else {
					s.w.Tick()
				}
			}
			// Just before the window ends, the exchange sends in state #1.
			s.ok(s.ee.MineEth(1, 86400-60))
			xe := s.x.EVM[how.chain]
			var v *exchange.XEthVault
			for _, v = range xe.Vaults {
			}
			c := xe.Cv(v)
			c.Send(xe.Addr, nil, v.States[1].SubmitCall(c, v.ID, v.PQ != nil), &talk.TxInfo{Label: "old state"}, "submitted", "refused")
			s.ok(s.ee.MineEth(1, 0))
			if cv, err := c.ReadVaultID(v.ID); err != nil || !cv.HasBest || cv.BestNonce != 2 {
				t.Fatalf("the contract holds state #%d, want #2 (%v)", cv.BestNonce, err)
			}
			s.finish()
			s.within("the newest split", -10_000_000)
		})
	}
}

// Each book of one-time keys takes the server a million hashes, so an account
// can't ask for them without end.
func TestAttackManyBooks(t *testing.T) {
	s := newSplitEth(t, "eth")
	s.x.Shared()
	n := 0
	for ; n < 30; n++ {
		if err := s.w.Call("/v1/eth/pq/book", talk.EthBookReq{Account: s.w.Account, Chain: "eth"}, &talk.EthBookResp{}); err != nil {
			s.refused(err, "Too many new quantum-resistant vaults")
			break
		}
	}
	if n != 10 {
		t.Fatalf("%d books made", n)
	}
	s.ok(s.w.Call("/v1/cashbalance", talk.CashReq{Account: s.w.Account}, &talk.CashResp{})) // the rest still works
}

// A wallet opened from an old copy hears from the exchange which trades it
// missed. Only the newest one's signatures are checked, so the exchange could
// say an old split paid the user more than it did, and send in the real one at
// the last moment. The wallet doesn't go by what it was told there.
func TestAttackOldCopyLastMoment(t *testing.T) {
	askAtOnce(t)
	s := newSplitEth(t, "eth")
	s.open()
	early := s.copyFile()
	s.ok(s.w.Order("eth", "sell", 80_000_000)) // #1: 0.2
	s.ok(s.w.Order("eth", "buy", 70_000_000))  // #2: 0.9
	var xv *exchange.XEthVault
	for _, xv = range s.x.EVM["eth"].Vaults {
	}
	real := xv.States[1].UserSats
	xv.States[1].UserSats = 95_000_000 // the lie
	s.from2(early, func(w *wallet.Wallet) { w.AttachEVM("eth", s.ee.Endpoint()) })
	s.mine(1)
	xv.States[1].UserSats = real
	v := s.w.EVM["eth"].Vault
	if len(v.States) != 3 || v.States[1].UserSats != 95_000_000 {
		t.Fatalf("the lie didn't arrive: %d states", len(v.States))
	}
	s.from2(s.copyFile(), func(w *wallet.Wallet) { w.AttachEVM("eth", s.ee.Endpoint()) }) // (still so after a restart)
	s.ok(s.w.Admin("eth", "offline", 0))
	s.ok(s.w.Exit("eth"))
	s.mine(2)
	v = s.w.EVM["eth"].Vault
	if cv, err := s.w.EVM["eth"].Cv(v).ReadVaultID(v.ID); err != nil || !cv.HasBest || cv.BestNonce != 2 {
		t.Fatalf("the contract holds state #%d, want #2 (%v)", cv.BestNonce, err)
	}
}

// A wallet could be altered to sign only the half of a swap it likes: the
// coins it gets, and not the ones that pay for them.
func TestAttackHalfSwap(t *testing.T) {
	e := newFinish(t)
	e.ready("btc", third)
	x, w := e.x, e.w
	cash := func(c int64) {
		x.Mu.Lock()
		x.CashOf[w.Account] = c
		x.Mu.Unlock()
	}
	leg := func(chain string) talk.SwapLeg {
		l := talk.SwapLeg{Chain: chain}
		if nodes.IsEVM(chain) {
			l.VaultID = w.EVM[chain].Vault.Key()
			return l
		}
		v := w.Chains[chain].Vault
		w.Mu.Lock()
		h, err := wallet.BTCHeld{W: w, Wc: w.Chains[chain], WVault: v}.NextHash()
		w.Mu.Unlock()
		e.ok(err)
		l.VaultID, l.UHash = v.ID, h
		return l
	}
	for _, dir := range [][2]string{{"btc", third}, {third, "btc"}} {
		from, to := dir[0], dir[1]
		sats := map[string]int64{"btc": 100_000, third: 1_000_000}[from]
		req := talk.SwapReq{Account: w.Account, From: leg(from), To: leg(to), Sats: sats, Proto: talk.CentProto, PriceFrom: e.price(from), PriceTo: e.price(to)}

		// Without the cash for it: the coins only come after the sale.
		cash(0)
		var r talk.SwapResp
		old := req
		old.Proto = talk.SafeProto
		e.refused(w.Call("/v1/swap", old, &r), "older than the exchange")
		e.ok(w.Call("/v1/swap", req, &r))
		if !r.SellFirst {
			t.Fatalf("%s to %s: the exchange lets a wallet without cash buy first", from, to)
		}
		if nodes.IsEVM(to) {
			we := w.EVM[to]
			sig, err := w.EthSign(we, we.Vault, nodes.ForState, rules.EthOffered(r.Buy.Eth))
			e.ok(err)
			e.refused(w.Call("/v1/eth/commit", talk.EthCommitReq{VaultID: we.Vault.Key(), Nonce: r.Buy.Eth.Nonce, UserSig: sig, Chain: to}, nil), "selling side comes first")
		} else {
			v := w.Chains[to].Vault
			if len(r.Buy.UTXO.ExchSigU) != 0 {
				t.Fatal("the exchange signed the coins over before the sale")
			}
			e.refused(w.Call("/v1/swap/buy", talk.SwapBuyReq{Account: w.Account, Chain: to, VaultID: v.ID, Index: r.Buy.UTXO.Index}, nil), "selling side comes first")
			g := v.Gen()
			st, err := v.Def.BuildState(g, r.Buy.UTXO.Index, len(v.Gens)-1, "", r.Buy.UTXO.UserSats, r.Buy.UTXO.ExchSats, r.Buy.UTXO.RHash, basics.Hash32(v.Next))
			e.ok(err)
			e.refused(w.Call("/v1/order/commit", talk.CommitReq{VaultID: v.ID, Index: st.Index, UserSigE: v.Def.StatePath(g).Sign(st.Etx, v.Key), USecretPrev: v.Latest().USecret}, nil), "selling side comes first")
		}
		w.Mu.Lock()
		w.DropNow(from)
		w.DropNow(to)
		w.Mu.Unlock()

		// With it: buying is all it can do, and the cash for it is gone.
		cost := basics.TradeCost(true, basics.CoinsFor(basics.OrderCost(sats, e.price(from)), e.price(to)), e.price(to))
		cash(cost)
		req.From, req.To = leg(from), leg(to)
		r = talk.SwapResp{}
		e.ok(w.Call("/v1/swap", req, &r))
		if r.SellFirst {
			t.Fatalf("%s to %s: the sale goes first although there's cash", from, to)
		}
		free := func() int64 {
			x.Mu.Lock()
			defer x.Mu.Unlock()
			return x.CashOf[w.Account] - x.CashHeld(w.Account, "", true)
		}
		if n := free(); n != 0 {
			t.Fatalf("%s still free while the swap waits", basics.FmtUSD(n))
		}
		w.Mu.Lock()
		var v0 int64
		if nodes.IsEVM(to) {
			v0 = w.EVM[to].Vault.Latest().UserSats
		} else {
			v0 = w.Chains[to].Vault.Latest().UserSats
		}
		err := w.AgreeTo(to, r.Buy, v0+r.Got, wallet.TradeNote{Kind: "swap-buy", Side: "buy", Price: r.PriceTo, Sats: r.Got})
		w.DropNow(from)
		w.Mu.Unlock()
		e.ok(err)
		if c := x.Cash(w.Account); c != 0 || e.agree(to) != v0+r.Got {
			t.Fatalf("%s to %s: cash %s after half a swap", from, to, basics.FmtUSD(c))
		}
	}
}

// Without the cash for a swap, the sale comes first. A crooked wallet asks for a
// swap whose sale brings in a lot, and then puts a much smaller sale in its
// place: that one mustn't count as the first one's.
func TestAttackSmallerSale(t *testing.T) {
	e := newFinish(t)
	e.ready("btc", "ltc", third)
	x, w := e.x, e.w
	leg := func(chain string) talk.SwapLeg {
		w.Mu.Lock()
		defer w.Mu.Unlock()
		if nodes.IsEVM(chain) {
			return talk.SwapLeg{Chain: chain, VaultID: w.EVM[chain].Vault.Key()}
		}
		v := w.Chains[chain].Vault
		h, err := wallet.BTCHeld{W: w, Wc: w.Chains[chain], WVault: v}.NextHash()
		e.ok(err)
		return talk.SwapLeg{Chain: chain, VaultID: v.ID, UHash: h}
	}
	share := func(chain string) int64 {
		if nodes.IsEVM(chain) {
			return w.EVM[chain].Vault.Latest().UserSats
		}
		return w.Chains[chain].Vault.Latest().UserSats
	}
	for _, c := range [][3]string{{third, "btc", "ltc"}, {"btc", third, "ltc"}} {
		from, big, small := c[0], c[1], c[2]
		x.Mu.Lock()
		x.CashOf[w.Account] = 0
		x.Mu.Unlock()
		many := basics.CoinsFor(3_000, e.price(from)) // $30
		ask := func(to talk.SwapLeg, sats int64) (r talk.SwapResp) {
			t.Helper()
			e.ok(w.Call("/v1/swap", talk.SwapReq{Account: w.Account, From: leg(from), To: to, Sats: sats, Proto: talk.CentProto, PriceFrom: e.price(from), PriceTo: e.price(to.Chain)}, &r))
			if !r.SellFirst {
				t.Fatal("the exchange lets a wallet without cash buy first")
			}
			return r
		}
		before := share(from)
		first := ask(leg(big), many)
		w.Mu.Lock()
		w.DropNow(from) // (on an EVM chain asking again is enough)
		w.Mu.Unlock()
		second := ask(leg(small), many/50)
		w.Mu.Lock()
		e.ok(w.AgreeTo(from, second.Sell, before-many/50, wallet.TradeNote{Kind: "swap-sell", Side: "sell", Price: second.PriceFrom, Sats: many / 50}))
		var err error
		if nodes.IsEVM(big) {
			we := w.EVM[big]
			sig, serr := w.EthSign(we, we.Vault, nodes.ForState, rules.EthOffered(first.Buy.Eth))
			e.ok(serr)
			err = w.Call("/v1/eth/commit", talk.EthCommitReq{VaultID: we.Vault.Key(), Nonce: first.Buy.Eth.Nonce, UserSig: sig, Chain: big}, nil)
		} else {
			err = w.Call("/v1/swap/buy", talk.SwapBuyReq{Account: w.Account, Chain: big, VaultID: w.Chains[big].Vault.ID, Index: first.Buy.UTXO.Index}, nil)
		}
		w.Mu.Unlock()
		if err == nil {
			t.Errorf("%s to %s: coins for %s after a sale of %s (cash now %s)", from, big, basics.FmtUSD(3_000), basics.FmtUSD(3_000/50), basics.FmtUSD(x.Cash(w.Account)))
		}
		w.Mu.Lock()
		w.DropNow(big)
		w.DropNow(small)
		w.Mu.Unlock()
		if err == nil {
			return
		}
		// The rest still works.
		e.ok(w.Swap(from, small, many))
		e.ok(w.Swap(from, big, many))
		if c := x.Cash(w.Account); c < 0 || c > 300 {
			t.Fatalf("cash %s after two swaps", basics.FmtUSD(c))
		}
	}
}

// TestAttackTinyTrades: a robot makes lots of trades worth less than a cent or
// two. Whatever it does, it never gets coins or cash for nothing, and splitting
// up a trade doesn't get it out of the fee.
func TestAttackTinyTrades(t *testing.T) {
	askAtOnce(t)
	e := newFinish(t)
	e.ready("btc", third)
	e.setCash(10_000)
	e.x.Mu.Lock()
	e.x.IsShared = false
	e.x.Mu.Unlock()
	// What the wallet has gained, in parts of a cent.
	worth := func() (n int64) {
		n = e.x.Cash(e.w.Account) * basics.CentParts
		return n + e.agree("btc")*e.price("btc") + e.agree(third)*e.price(third)
	}
	under := func(chain string) int64 {
		cents := basics.OrderCost(1000, e.price(chain)) + 2 // (the least that can be traded is 0.00001)
		return basics.CoinsFor(cents, e.price(chain)) - 1
	}
	for _, rate := range []int64{0, 50} {
		e.fees(rate, rate)
		was, taken := worth(), e.feesTaken()
		never := func(what string, trades int64) {
			t.Helper()
			gain, fees := worth()-was, e.feesTaken()-taken
			if gain > 0 || rate > 0 && (fees < trades || gain > -trades*basics.CentParts) {
				t.Fatalf("%s at a fee of %d: %d parts of a cent gained in %d trades, %d cents of fees", what, rate, gain, trades, fees)
			}
			was, taken = worth(), e.feesTaken()
		}
		for _, chain := range []string{"btc", third} {
			// As many coins as cost just under a whole number of cents: rounded
			// down, up to a cent of them would be free each time.
			n := under(chain)
			for i := 0; i < 4; i++ {
				e.ok(e.trade(chain, "buy", n))
			}
			never(chain+" buys", 4)
			e.ok(e.trade(chain, "sell", 4*n))
			never(chain+" sales", 1)

			// Orders of the same size, and one that fills in such parts.
			price := e.price(chain)
			for _, side := range []string{"buy", "sell"} {
				house := map[string]string{"buy": "sell", "sell": "buy"}[side]
				cash := e.x.Cash(e.w.Account)
				_, err := e.w.PlaceOrder(chain, side, price, 4*n)
				e.ok(err)
				for i := 0; i < 4; i++ {
					e.house(chain, house, price, n)
					e.w.Tick()
				}
				c := basics.TradeCost(side == "buy", 4*n, price)
				want := c - rules.FeeOf(c, rate)
				if side == "buy" {
					want = -c - rules.FeeOf(c, rate)
				}
				if got := e.x.Cash(e.w.Account) - cash; got != want {
					t.Fatalf("%s: a %s of %d in 4 parts moved %d cents, want %d", chain, side, 4*n, got, want)
				}
				never(chain+" order", 1)
			}
		}
		for _, c := range [][2]string{{"btc", third}, {third, "btc"}} {
			n := under(c[0])
			for i := 0; i < 3; i++ {
				e.ok(e.w.Swap(c[0], c[1], n))
			}
			never("swaps from "+c[0], 3)
		}
	}
}

// TestAttackSkim: an exchange that takes a cent too many for each part of an
// order. The wallet signs a few (their cents can come out of order), and then
// no more; a sum that's plainly wrong, never.
func TestAttackSkim(t *testing.T) {
	askAtOnce(t)
	e := newFinish(t)
	e.ready("btc", third)
	e.fees(0, 0)
	price := e.price(third)
	const part = 1_000_000
	skim := func(by int64) { // the exchange changes its mind after the match
		e.x.Mu.Lock()
		defer e.x.Mu.Unlock()
		for _, l := range e.x.Books[third].Legs {
			if !l.Done && !l.Order.House {
				l.Costs += by
			}
		}
	}
	id, err := e.w.PlaceOrder(third, "buy", price, 40*part)
	e.ok(err)
	cash := e.x.Cash(e.w.Account)
	e.house(third, "sell", price, part)
	skim(2)
	e.w.Tick()
	if e.mine1(third, id).Left != 39*part || e.x.Cash(e.w.Account) != cash || e.agree(third) == 0 || e.w.Placed[id].Left != 40*part {
		t.Fatalf("the wallet signed a fill for two cents too many: %+v", e.w.Placed[id])
	}
	skim(-2)
	e.w.Tick()
	if e.w.Placed[id].Left != 39*part {
		t.Fatalf("the right sum isn't signed: %+v", e.w.Placed[id])
	}
	signed := 0
	for ; signed < 38; signed++ {
		left := e.w.Placed[id].Left
		e.house(third, "sell", price, part)
		skim(1)
		e.w.Tick()
		if e.w.Placed[id].Left == left {
			break
		}
	}
	exact := basics.TradeCost(true, int64(signed+1)*part, price)
	if took := cash - e.x.Cash(e.w.Account) - exact; signed == 38 || took > 11 {
		t.Fatalf("the exchange took %d cents too many over %d parts", took, signed)
	}
}

// TestAttackExchangeGas: on a shared server one account can't have the exchange
// watch, or pay the network for, as many vaults and deposits as it likes. And
// wallets that work out cents another way are asked to update.
func TestAttackExchangeGas(t *testing.T) {
	askAtOnce(t)
	e := newFinish(t)
	e.ready("btc", third)
	x, w := e.x, e.w
	lim := door.DefaultLimits()
	lim.Vaults, lim.Adds = 1, 2
	x.SetLimits(lim)
	shared := func(on bool) { // (only for what's asked here: this wallet doesn't sign its requests)
		x.Mu.Lock()
		x.IsShared = on
		x.Mu.Unlock()
	}
	shared(true)
	_, err := x.EthOpen(talk.EthOpenReq{Chain: third, Account: w.Account, VaultID: "12345"})
	e.refused(err, "at most 1")
	_, err = x.EthOpen(talk.EthOpenReq{Chain: third, Account: "someone-else", VaultID: "12345"})
	e.refused(err, "on the chain yet")
	id := w.EVM[third].Vault.Key()
	add := func(chain string) error {
		shared(true)
		defer shared(false)
		if chain == third {
			_, err := x.EthCapacity(talk.EthCapacityReq{VaultID: id, Sats: rules.BuyAddLeast, Chain: third})
			if err == nil {
				v := w.EVM[third].Vault
				v.CapPending, v.CapSats, v.CapFor = true, rules.BuyAddLeast, len(v.States)
			}
			return err
		}
		return x.AddRoom(w.Account, chain)
	}
	for i := 0; i < 2; i++ {
		e.ok(add(third))
		e.ok(add("btc"))
		for j := 0; j < 5 && x.EVM[third].Vaults[id].FundTx != ""; j++ {
			e.mineAll()
			w.Tick()
			x.Tick()
		}
	}
	e.refused(add(third), "2 times today")
	e.refused(add("btc"), "2 times today")
	e.ok(x.AddRoom(w.Account, "btc")) // (not a shared one: no limit)

	for _, r := range []talk.PlaceReq{
		{Account: w.Account, Chain: third, VaultID: id, Side: "sell", Price: e.price(third), Sats: 100_000, PriceUnit: basics.PerDollar},
		{Account: w.Account, Chain: third, VaultID: id, Side: "buy", Price: e.price(third), Sats: 100_000, PriceUnit: basics.PerDollar, Proto: talk.SwapProto},
	} {
		_, err := x.Place(r)
		e.refused(err, "older than the exchange")
	}
}

// TestOldOrdersCents: an order from before the exchange kept count of parts of a
// cent costs what was set aside for it then, to the last cent.
func TestOldOrdersCents(t *testing.T) {
	askAtOnce(t)
	e := newFinish(t)
	e.ready(third)
	e.fees(50, 10)
	price := basics.RoundPrice(e.price(third) * 9 / 10)
	const sats = 7_654_321
	floor := func(n int64) (int64, int64) {
		c := basics.OrderCost(n, price)
		return c, basics.MulDiv64(c, 10, 10_000)
	}
	c, f := floor(sats)
	if c == basics.TradeCost(true, sats, price) || f == rules.FeeOf(c, 10) {
		t.Fatal("these sums come out even: nothing is tested")
	}
	e.setCash(1_000_000)
	for _, side := range []string{"buy", "sell"} {
		id, err := e.w.PlaceOrder(third, side, price, sats)
		if side == "sell" { // (above the price, so it waits)
			price = basics.RoundPrice(e.price(third) * 11 / 10)
			c, f = floor(sats)
			id, _, err = e.w.Replace(third, id, price, sats, 0)
		}
		e.ok(err)
		// Saved as an older version did.
		e.x.Mu.Lock()
		err = e.x.SaveNow()
		e.x.Fold(time.Now().Add(store.FoldEvery))
		e.x.Mu.Unlock()
		e.ok(err)
		file := filepath.Join(e.dir, "exchange.json")
		b, err := os.ReadFile(file)
		e.ok(err)
		was := strings.ReplaceAll(string(b), `,"Cents":true`, "")
		if was == string(b) {
			t.Fatalf("the file doesn't say it: %s", b)
		}
		e.ok(os.WriteFile(file, []byte(was), 0o600))
		e.restartExchange()
		want, cash := c-f, e.x.Cash(e.w.Account)
		if side == "buy" {
			want = -c - f
		}
		e.x.Mu.Lock()
		for _, o := range e.x.Books[third].Orders {
			if o.ID == id {
				if n := o.Needs(); side == "buy" && n != c+f {
					t.Fatalf("%d set aside, want %d", n, c+f)
				}
			}
		}
		e.x.Mu.Unlock()
		for _, n := range []int64{1_234_567, 2_000_001, sats - 3_234_568} {
			e.house(third, map[string]string{"buy": "sell", "sell": "buy"}[side], price, n)
			e.w.Tick()
		}
		if got := e.x.Cash(e.w.Account) - cash; got != want || e.w.Placed[id].Left != 0 {
			t.Fatalf("an old %s moved %d cents, want %d: %+v", side, got, want, e.w.Placed[id])
		}
	}
}
