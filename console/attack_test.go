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
	mallory, err := NewWallet(s.w.base, nil, nil)
	s.ok(err)
	mallory.SetName("mallory")
	s.ok(mallory.call("/v1/cashbalance", CashReq{mallory.Account}, &CashResp{}))

	good := `{"Account":"` + s.w.Account + `"}`
	for _, end := range []string{" x", "{}", "]", "\x00", " " + good, ","} {
		for _, path := range []string{"/v1/cashbalance", "/v1/cash", "/v1/starter"} {
			body := []byte(good + end)
			code, out := rawPost(t, s.w.base+path, body, signedHeaders(mallory.Account, mallory.acctKey)(path, body))
			if code == http.StatusOK || strings.Contains(out, "CashCents") {
				t.Errorf("%s with %q after the victim's request: %d %s", path, end, code, out)
			}
		}
	}
	// Spaces and a new line at the end are fine, as any program may send them.
	body := []byte(`{"Account":"` + mallory.Account + `"}` + " \r\n")
	if code, out := rawPost(t, s.w.base+"/v1/cashbalance", body, signedHeaders(mallory.Account, mallory.acctKey)("/v1/cashbalance", body)); code != http.StatusOK {
		t.Errorf("a good request: %d %s", code, out)
	}
}

// The exchange must see the deposit itself: it used to check only that the
// transaction a wallet named was in a block, not that it pays the vault, or
// how much. So 0.01 locked (or any transaction at all) could be sold as 50.
func TestAttackFakeDeposit(t *testing.T) {
	s := newSplit(t, "btc")
	xc, wc := s.x.chains["btc"], s.w.chains["btc"]
	// sellAs opens a vault the way a wallet does, says it locked amt, and
	// sells half of that.
	sellAs := func(amt int64, deposit func(def *vaultDef) wire.OutPoint) error {
		k, _ := btcec.NewPrivateKey()
		pay := s.w.WalletScript("btc")
		var keys OpenKeysResp
		s.ok(s.w.call("/v1/open/keys", OpenKeysReq{Account: s.w.Account, Chain: "btc", UserPub: xonly(k), UserPay: pay, NoDust: true}, &keys))
		def, err := newVaultDef(xonly(k), keys.ExchPub, pay, keys.ExchPay, keys.Delay, keys.D2)
		s.ok(err)
		def.anchors, def.noDust = keys.Anchors, keys.NoDust
		s.ok(def.setMuSig2(keys.MuSig2))
		out := deposit(def)
		u, uh := newSecret()
		var st OpenStartResp
		if err := s.w.call("/v1/open/start", OpenStartReq{keys.VaultID, amt, out, uh}, &st); err != nil {
			return err
		}
		g := def.buildGen(0, out, amt, amt, 0)
		s0, err := def.buildState(g, 0, 0, "Opening balance", amt, 0, st.RHash, uh)
		s.ok(err)
		s.ok(s.w.call("/v1/open/finish", OpenFinishReq{keys.VaultID, def.vaultPath(g).sign(g.exitTx, k), def.refundPath(g).sign(g.refundTx, k), def.statePath(g).sign(s0.etx, k)}, nil))
		s.mine(1)
		_, uh2 := newSecret()
		var off StateOffer
		if err := s.w.call("/v1/order", OrderReq{keys.VaultID, "sell", amt / 2, uh2, 0}, &off); err != nil {
			return err
		}
		n, err := def.buildState(g, 1, 0, off.Label, off.UserSats, off.ExchSats, off.RHash, uh2)
		s.ok(err)
		return s.w.call("/v1/order/commit", CommitReq{keys.VaultID, 1, def.statePath(g).sign(n.etx, k), u}, &CommitResp{})
	}
	pay := func(script []byte, sats int64) wire.OutPoint {
		tx, err := wc.buildDeposit(script, sats)
		s.ok(err)
		s.ok(xc.c.send(tx))
		wc.learn(tx)
		return wire.OutPoint{Hash: tx.TxHash(), Index: 0}
	}
	for _, c := range []struct {
		what    string
		amt     int64
		deposit func(d *vaultDef) wire.OutPoint
	}{
		{"0.01 locked, said to be 50", 50 * unit, func(d *vaultDef) wire.OutPoint { return pay(d.vaultScript(0), unit/100) }},
		{"a payment to someone else", unit / 10, func(d *vaultDef) wire.OutPoint { return pay(xc.pay, unit/10) }},
		{"an output that isn't there", unit / 10, func(d *vaultDef) wire.OutPoint {
			op := pay(d.vaultScript(0), unit/10)
			op.Index = 7
			return op
		}},
	} {
		before := s.x.Cash(s.w.Account)
		if err := sellAs(c.amt, c.deposit); err == nil {
			t.Errorf("%s: sold for %s", c.what, fmtUSD(s.x.Cash(s.w.Account)-before))
		} else {
			expectRefused(t, err, "deposit")
		}
	}
	// The same steps with an honest deposit do work.
	before := s.x.Cash(s.w.Account)
	s.ok(sellAs(unit/10, func(d *vaultDef) wire.OutPoint { return pay(d.vaultScript(0), unit/10) }))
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
		ownPages(inner).ServeHTTP(rec, r)
		if (asked == 1) != x.ok || !x.ok && rec.Code != http.StatusForbidden {
			t.Errorf("%s: let through %v (%d), want %v", x.what, asked == 1, rec.Code, x.ok)
		}
	}
	// Every program that listens goes through it.
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	serves := regexp.MustCompile(`http\.Serve\(|serveHTTP\(ln|http\.Server\{`)
	n := 0
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".go") || strings.HasSuffix(f.Name(), "_test.go") {
			continue
		}
		b, err := os.ReadFile(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if !serves.MatchString(line) || strings.HasPrefix(line, "func serveHTTP") || strings.Contains(line, "Handler: h, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: time.Minute,") && f.Name() == "app_limits.go" {
				continue
			}
			n++
			if !strings.Contains(line, "ownPages") {
				t.Errorf("%s:%d answers other websites too: %s", f.Name(), i+1, strings.TrimSpace(line))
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
		servePage(rec, httptest.NewRequest("GET", "/", nil), page)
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
		servePage(over, r, page)
		if s := over.Header().Get("Strict-Transport-Security"); !strings.HasPrefix(s, "max-age=") || strings.Contains(s, "includeSubDomains") {
			t.Errorf("%s over HTTPS: %q", name, s)
		}
		with := pagePolicy(withVersion(page, "x", "\n<script src=\"boot.js\"></script>"))
		if !strings.Contains(with, "'wasm-unsafe-eval'") {
			t.Errorf("%s with the wallet in it: %s", name, with)
		}
		if pagePolicy(strings.ReplaceAll(strings.ReplaceAll(page, "\r\n", "\n"), "\n", "\r\n")) != p {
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
			s.ok(s.w.EthOrder(chain, "sell", 60_000_000))
			// The exchange says no, and keeps what it got.
			var got []EthSettleReq
			s.w.base = keepsRequests(t, s.w.base, "/v1/eth/settle", func(body []byte) {
				var r EthSettleReq
				json.Unmarshal(body, &r)
				got = append(got, r)
			}, true)
			if err := s.w.EthSettle(chain); err == nil {
				t.Fatal("settled without the exchange")
			}
			if len(got) != 1 || len(got[0].UserSig) != 0 {
				t.Fatalf("the exchange got our settle signature before giving its own: %+v", got)
			}
			s.ok(s.w.EthOrder(chain, "buy", 10_000_000)) // nothing was signed, so trading goes on
		})
	}
	t.Run("eth, not in a block", func(t *testing.T) {
		s := newSplitEth(t, "eth")
		s.open()
		s.ok(s.w.EthOrder("eth", "sell", 60_000_000))
		s.ok(s.w.EthSettle("eth"))
		v := s.w.evm["eth"].vault
		v.closeTx, v.closed = "", "" // as if the node had said it failed
		for id := range s.x.evm["eth"].vaults {
			s.x.evm["eth"].vaults[id].settling = false // and this exchange doesn't mind
		}
		s.refused(s.w.EthOrder("eth", "buy", 10_000_000), "started settling")
		s.refused(s.w.EthCapacity("eth", 10_000_000), "started settling")
		if !settlingKept.Match(s.copyFile()) {
			t.Error("not kept in the wallet's file")
		}
	})
	t.Run("btc, not in a block", func(t *testing.T) {
		s := newSplit(t, "btc")
		s.open()
		s.ok(s.w.Order("btc", "sell", 60_000_000))
		s.ok(s.w.Settle("btc"))
		s.vault().reopen()
		for _, v := range s.x.vaults {
			v.settling = false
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
				writeErr(w, http.StatusBadRequest, "Not today.")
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
			var tw *Tower
			if how.tower {
				var err error
				tw, err = NewTower(nil, nil)
				s.ok(err)
				s.ok(s.ee.FundAddress(tw.AttachEVM(how.chain, s.ee.Endpoint()), unit))
				srv := httptest.NewServer(tw.Handler())
				t.Cleanup(srv.Close)
				s.w.UseTower(srv.URL)
			}
			s.open()
			s.ok(s.w.EthOrder(how.chain, "sell", 80_000_000)) // #1: the user has 0.2 of the 1 locked
			s.ok(s.w.EthOrder(how.chain, "buy", 70_000_000))  // #2: and 0.9
			s.ok(s.w.Admin(how.chain, "offline", 0))          // "gone"
			s.ok(s.w.EthExit(how.chain))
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
			xe := s.x.evm[how.chain]
			var v *xEthVault
			for _, v = range xe.vaults {
			}
			c := xe.cv(v)
			c.send(xe.addr, nil, c.submitFor(v.pq != nil, v.id, v.states[1]), &TxInfo{Label: "old state"}, "submitted", "refused")
			s.ok(s.ee.MineEth(1, 0))
			if cv, err := c.readVaultID(v.id); err != nil || !cv.hasBest || cv.bestNonce != 2 {
				t.Fatalf("the contract holds state #%d, want #2 (%v)", cv.bestNonce, err)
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
		if err := s.w.call("/v1/eth/pq/book", EthBookReq{s.w.Account, "eth"}, &EthBookResp{}); err != nil {
			s.refused(err, "Too many new quantum-resistant vaults")
			break
		}
	}
	if n != 10 {
		t.Fatalf("%d books made", n)
	}
	s.ok(s.w.call("/v1/cashbalance", CashReq{s.w.Account}, &CashResp{})) // the rest still works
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
	s.ok(s.w.EthOrder("eth", "sell", 80_000_000)) // #1: 0.2
	s.ok(s.w.EthOrder("eth", "buy", 70_000_000))  // #2: 0.9
	var xv *xEthVault
	for _, xv = range s.x.evm["eth"].vaults {
	}
	real := xv.states[1].UserSats
	xv.states[1].UserSats = 95_000_000 // the lie
	s.from2(early, func(w *Wallet) { w.AttachEVM("eth", s.ee.Endpoint()) })
	s.mine(1)
	xv.states[1].UserSats = real
	v := s.w.evm["eth"].vault
	if len(v.states) != 3 || v.states[1].UserSats != 95_000_000 {
		t.Fatalf("the lie didn't arrive: %d states", len(v.states))
	}
	s.from2(s.copyFile(), func(w *Wallet) { w.AttachEVM("eth", s.ee.Endpoint()) }) // (still so after a restart)
	s.ok(s.w.Admin("eth", "offline", 0))
	s.ok(s.w.EthExit("eth"))
	s.mine(2)
	v = s.w.evm["eth"].vault
	if cv, err := s.w.evm["eth"].cv(v).readVaultID(v.id); err != nil || !cv.hasBest || cv.bestNonce != 2 {
		t.Fatalf("the contract holds state #%d, want #2 (%v)", cv.bestNonce, err)
	}
}

// A wallet could be altered to sign only the half of a swap it likes: the
// coins it gets, and not the ones that pay for them.
func TestAttackHalfSwap(t *testing.T) {
	e := newFinish(t)
	e.ready("btc", third)
	x, w := e.x, e.w
	cash := func(c int64) {
		x.mu.Lock()
		x.cash[w.Account] = c
		x.mu.Unlock()
	}
	leg := func(chain string) SwapLeg {
		l := SwapLeg{Chain: chain}
		if isEVM(chain) {
			l.VaultID = w.evm[chain].vault.key()
			return l
		}
		v := w.chains[chain].vault
		w.mu.Lock()
		h, err := w.nextHash(chain, v)
		w.mu.Unlock()
		e.ok(err)
		l.VaultID, l.UHash = v.id, h
		return l
	}
	for _, dir := range [][2]string{{"btc", third}, {third, "btc"}} {
		from, to := dir[0], dir[1]
		sats := map[string]int64{"btc": 100_000, third: 1_000_000}[from]
		req := SwapReq{Account: w.Account, From: leg(from), To: leg(to), Sats: sats, Proto: centProto, PriceFrom: e.price(from), PriceTo: e.price(to)}

		// Without the cash for it: the coins only come after the sale.
		cash(0)
		var r SwapResp
		old := req
		old.Proto = safeProto
		e.refused(w.call("/v1/swap", old, &r), "older than the exchange")
		e.ok(w.call("/v1/swap", req, &r))
		if !r.SellFirst {
			t.Fatalf("%s to %s: the exchange lets a wallet without cash buy first", from, to)
		}
		if isEVM(to) {
			we := w.evm[to]
			sig, err := w.ethSign(we, we.vault, "castlekeep-state", r.Buy.Eth.Nonce, r.Buy.Eth.UserSats)
			e.ok(err)
			e.refused(w.call("/v1/eth/commit", EthCommitReq{we.vault.key(), r.Buy.Eth.Nonce, sig, to}, nil), "selling side comes first")
		} else {
			v := w.chains[to].vault
			if len(r.Buy.UTXO.ExchSigU) != 0 {
				t.Fatal("the exchange signed the coins over before the sale")
			}
			e.refused(w.call("/v1/swap/buy", SwapBuyReq{w.Account, to, v.id, r.Buy.UTXO.Index}, nil), "selling side comes first")
			g := v.gen()
			st, err := v.def.buildState(g, r.Buy.UTXO.Index, len(v.gens)-1, "", r.Buy.UTXO.UserSats, r.Buy.UTXO.ExchSats, r.Buy.UTXO.RHash, hash32(v.next))
			e.ok(err)
			e.refused(w.call("/v1/order/commit", CommitReq{v.id, st.Index, v.def.statePath(g).sign(st.etx, v.key), v.latest().uSecret}, nil), "selling side comes first")
		}
		w.mu.Lock()
		w.dropNow(from)
		w.dropNow(to)
		w.mu.Unlock()

		// With it: buying is all it can do, and the cash for it is gone.
		cost := tradeCost(true, coinsFor(orderCost(sats, e.price(from)), e.price(to)), e.price(to))
		cash(cost)
		req.From, req.To = leg(from), leg(to)
		r = SwapResp{}
		e.ok(w.call("/v1/swap", req, &r))
		if r.SellFirst {
			t.Fatalf("%s to %s: the sale goes first although there's cash", from, to)
		}
		free := func() int64 {
			x.mu.Lock()
			defer x.mu.Unlock()
			return x.cash[w.Account] - x.cashHeld(w.Account, "", true)
		}
		if n := free(); n != 0 {
			t.Fatalf("%s still free while the swap waits", fmtUSD(n))
		}
		w.mu.Lock()
		var v0 int64
		if isEVM(to) {
			v0 = w.evm[to].vault.latest().UserSats
		} else {
			v0 = w.chains[to].vault.latest().UserSats
		}
		err := w.swapAgree(to, r.Buy, v0+r.Got, tradeNote{Kind: "swap-buy", Side: "buy", Price: r.PriceTo, Sats: r.Got})
		w.dropNow(from)
		w.mu.Unlock()
		e.ok(err)
		if c := x.Cash(w.Account); c != 0 || e.agree(to) != v0+r.Got {
			t.Fatalf("%s to %s: cash %s after half a swap", from, to, fmtUSD(c))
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
	leg := func(chain string) SwapLeg {
		w.mu.Lock()
		defer w.mu.Unlock()
		if isEVM(chain) {
			return SwapLeg{Chain: chain, VaultID: w.evm[chain].vault.key()}
		}
		v := w.chains[chain].vault
		h, err := w.nextHash(chain, v)
		e.ok(err)
		return SwapLeg{Chain: chain, VaultID: v.id, UHash: h}
	}
	share := func(chain string) int64 {
		if isEVM(chain) {
			return w.evm[chain].vault.latest().UserSats
		}
		return w.chains[chain].vault.latest().UserSats
	}
	for _, c := range [][3]string{{third, "btc", "ltc"}, {"btc", third, "ltc"}} {
		from, big, small := c[0], c[1], c[2]
		x.mu.Lock()
		x.cash[w.Account] = 0
		x.mu.Unlock()
		many := coinsFor(3_000, e.price(from)) // $30
		ask := func(to SwapLeg, sats int64) (r SwapResp) {
			t.Helper()
			e.ok(w.call("/v1/swap", SwapReq{Account: w.Account, From: leg(from), To: to, Sats: sats, Proto: centProto, PriceFrom: e.price(from), PriceTo: e.price(to.Chain)}, &r))
			if !r.SellFirst {
				t.Fatal("the exchange lets a wallet without cash buy first")
			}
			return r
		}
		before := share(from)
		first := ask(leg(big), many)
		w.mu.Lock()
		w.dropNow(from) // (on an EVM chain asking again is enough)
		w.mu.Unlock()
		second := ask(leg(small), many/50)
		w.mu.Lock()
		e.ok(w.swapAgree(from, second.Sell, before-many/50, tradeNote{Kind: "swap-sell", Side: "sell", Price: second.PriceFrom, Sats: many / 50}))
		var err error
		if isEVM(big) {
			we := w.evm[big]
			sig, serr := w.ethSign(we, we.vault, "castlekeep-state", first.Buy.Eth.Nonce, first.Buy.Eth.UserSats)
			e.ok(serr)
			err = w.call("/v1/eth/commit", EthCommitReq{we.vault.key(), first.Buy.Eth.Nonce, sig, big}, nil)
		} else {
			err = w.call("/v1/swap/buy", SwapBuyReq{w.Account, big, w.chains[big].vault.id, first.Buy.UTXO.Index}, nil)
		}
		w.mu.Unlock()
		if err == nil {
			t.Errorf("%s to %s: coins for %s after a sale of %s (cash now %s)", from, big, fmtUSD(3_000), fmtUSD(3_000/50), fmtUSD(x.Cash(w.Account)))
		}
		w.mu.Lock()
		w.dropNow(big)
		w.dropNow(small)
		w.mu.Unlock()
		if err == nil {
			return
		}
		// The rest still works.
		e.ok(w.Swap(from, small, many))
		e.ok(w.Swap(from, big, many))
		if c := x.Cash(w.Account); c < 0 || c > 300 {
			t.Fatalf("cash %s after two swaps", fmtUSD(c))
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
	e.x.mu.Lock()
	e.x.shared = false
	e.x.mu.Unlock()
	// What the wallet has gained, in parts of a cent.
	worth := func() (n int64) {
		n = e.x.Cash(e.w.Account) * centParts
		return n + e.agree("btc")*e.price("btc") + e.agree(third)*e.price(third)
	}
	under := func(chain string) int64 {
		cents := orderCost(1000, e.price(chain)) + 2 // (the least that can be traded is 0.00001)
		return coinsFor(cents, e.price(chain)) - 1
	}
	for _, rate := range []int64{0, 50} {
		e.fees(rate, rate)
		was, taken := worth(), e.feesTaken()
		never := func(what string, trades int64) {
			t.Helper()
			gain, fees := worth()-was, e.feesTaken()-taken
			if gain > 0 || rate > 0 && (fees < trades || gain > -trades*centParts) {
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
				c := tradeCost(side == "buy", 4*n, price)
				want := c - feeOf(c, rate)
				if side == "buy" {
					want = -c - feeOf(c, rate)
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
		e.x.mu.Lock()
		defer e.x.mu.Unlock()
		for _, l := range e.x.books[third].legs {
			if !l.done && !l.order.house {
				l.costs += by
			}
		}
	}
	id, err := e.w.PlaceOrder(third, "buy", price, 40*part)
	e.ok(err)
	cash := e.x.Cash(e.w.Account)
	e.house(third, "sell", price, part)
	skim(2)
	e.w.Tick()
	if e.mine1(third, id).Left != 39*part || e.x.Cash(e.w.Account) != cash || e.agree(third) == 0 || e.w.orders[id].Left != 40*part {
		t.Fatalf("the wallet signed a fill for two cents too many: %+v", e.w.orders[id])
	}
	skim(-2)
	e.w.Tick()
	if e.w.orders[id].Left != 39*part {
		t.Fatalf("the right sum isn't signed: %+v", e.w.orders[id])
	}
	signed := 0
	for ; signed < 38; signed++ {
		left := e.w.orders[id].Left
		e.house(third, "sell", price, part)
		skim(1)
		e.w.Tick()
		if e.w.orders[id].Left == left {
			break
		}
	}
	exact := tradeCost(true, int64(signed+1)*part, price)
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
	lim := DefaultLimits()
	lim.Vaults, lim.Adds = 1, 2
	x.SetLimits(lim)
	shared := func(on bool) { // (only for what's asked here: this wallet doesn't sign its requests)
		x.mu.Lock()
		x.shared = on
		x.mu.Unlock()
	}
	shared(true)
	_, err := x.ethOpen(EthOpenReq{Chain: third, Account: w.Account, VaultID: "12345"})
	e.refused(err, "at most 1")
	_, err = x.ethOpen(EthOpenReq{Chain: third, Account: "someone-else", VaultID: "12345"})
	e.refused(err, "on the chain yet")
	id := w.evm[third].vault.key()
	add := func(chain string) error {
		shared(true)
		defer shared(false)
		if chain == third {
			_, err := x.ethCapacity(EthCapacityReq{VaultID: id, Sats: buyAddLeast, Chain: third})
			if err == nil {
				v := w.evm[third].vault
				v.capPending, v.capSats, v.capFor = true, buyAddLeast, len(v.states)
			}
			return err
		}
		return x.addRoom(w.Account, chain)
	}
	for i := 0; i < 2; i++ {
		e.ok(add(third))
		e.ok(add("btc"))
		for j := 0; j < 5 && x.evm[third].vaults[id].fundTx != ""; j++ {
			e.mineAll()
			w.Tick()
			x.Tick()
		}
	}
	e.refused(add(third), "2 times today")
	e.refused(add("btc"), "2 times today")
	e.ok(x.addRoom(w.Account, "btc")) // (not a shared one: no limit)

	for _, r := range []PlaceReq{
		{Account: w.Account, Chain: third, VaultID: id, Side: "sell", Price: e.price(third), Sats: 100_000, PriceUnit: perDollar},
		{Account: w.Account, Chain: third, VaultID: id, Side: "buy", Price: e.price(third), Sats: 100_000, PriceUnit: perDollar, Proto: swapProto},
	} {
		_, err := x.place(r)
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
	price := roundPrice(e.price(third) * 9 / 10)
	const sats = 7_654_321
	floor := func(n int64) (int64, int64) { c := orderCost(n, price); return c, mulDiv64(c, 10, 10_000) }
	c, f := floor(sats)
	if c == tradeCost(true, sats, price) || f == feeOf(c, 10) {
		t.Fatal("these sums come out even: nothing is tested")
	}
	e.setCash(1_000_000)
	for _, side := range []string{"buy", "sell"} {
		id, err := e.w.PlaceOrder(third, side, price, sats)
		if side == "sell" { // (above the price, so it waits)
			price = roundPrice(e.price(third) * 11 / 10)
			c, f = floor(sats)
			id, _, err = e.w.Replace(third, id, price, sats, 0)
		}
		e.ok(err)
		// Saved as an older version did.
		e.x.mu.Lock()
		err = e.x.saveNow()
		e.x.fold(time.Now().Add(foldEvery))
		e.x.mu.Unlock()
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
		e.x.mu.Lock()
		for _, o := range e.x.books[third].orders {
			if o.id == id {
				if n := o.needs(); side == "buy" && n != c+f {
					t.Fatalf("%d set aside, want %d", n, c+f)
				}
			}
		}
		e.x.mu.Unlock()
		for _, n := range []int64{1_234_567, 2_000_001, sats - 3_234_568} {
			e.house(third, map[string]string{"buy": "sell", "sell": "buy"}[side], price, n)
			e.w.Tick()
		}
		if got := e.x.Cash(e.w.Account) - cash; got != want || e.w.orders[id].Left != 0 {
			t.Fatalf("an old %s moved %d cents, want %d: %+v", side, got, want, e.w.orders[id])
		}
	}
}
