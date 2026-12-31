//go:build !js

package main

// Hostile requests: what the exchange and the watchtower do with requests that
// no wallet would send. Two wallets trade as usual while their requests are
// written down. Those are then sent again with fields changed at random
// (negative and huge amounts, missing parts, other vaults and accounts,
// broken signatures), signed by their own account or by a stranger. Whatever
// comes in:
//
//   - nothing crashes, and the programs go on answering
//   - prices stay put here, so the accounts together never get richer, and no
//     vault's split differs from the coins in it
//   - a stranger changes nothing of anybody else's, and isn't told about it
//   - only the wallet itself changes what the watchtower has for it
//
// A longer run: set CASTLEKEEP_HOSTILE=10m. Test networks only.

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/demo"
	"castlekeep-console/door"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
	"castlekeep-console/watchtower"

	"github.com/btcsuite/btcd/btcec/v2"
)

type hostile struct {
	t      *testing.T
	rnd    *rand.Rand
	x      *exchange.Exchange
	tw     *watchtower.Tower
	ws     []*wallet.Wallet
	savers []*wallet.Wallet  // two more, which only use the server's copies: an account and a backup
	key    *btcec.PrivateKey // the stranger's
	price  map[string]int64

	mu   sync.Mutex
	seen map[string][][]byte // the newest requests of each path
	pool map[string][]any    // values seen in each field
	keys map[string]bool     // the tokens, sessions and password keys the wallets used

	given       int64 // test cash the exchange handed out since the start, in cents
	start       int64
	states      int // when it started
	sent, taken int
	last        []string
}

// record passes requests on and writes them down.
func (h *hostile) record(prefix string, to http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		h.note(prefix+r.URL.Path, body)
		to.ServeHTTP(w, r)
	})
}

func (h *hostile) note(path string, body []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seen[path] = append(h.seen[path], body)
	if n := len(h.seen[path]); n > 25 {
		h.seen[path] = h.seen[path][n-25:]
	}
	h.learn(body)
}

// learn remembers the values in a request or an answer, to try them elsewhere.
func (h *hostile) learn(body []byte) {
	var walk func(name string, v any)
	walk = func(name string, v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, e := range v {
				walk(k, e)
			}
		case []any:
			for _, e := range v {
				walk(name, e)
			}
		case string, json.Number:
			if s, ok := v.(string); ok && len(s) >= 32 && hostileKeys[name] && h.keys != nil {
				h.keys[s] = true
			}
			p := append(h.pool[name], v)
			if len(p) > 40 {
				p = p[len(p)-40:]
			}
			h.pool[name] = p
		}
	}
	walk("", loadJSON(body))
}

// trippedOver: a program had to carry on after a mistake (CarryOn).
func trippedOver() string {
	basics.Tripped.Lock()
	defer basics.Tripped.Unlock()
	for what, s := range basics.Tripped.Last {
		return "a mistake in " + what + ": " + s
	}
	return ""
}

var hostileLong = "1" + strings.Repeat("0", 99) // digits, and too many of them

// hostileKeys are the fields that hold what a wallet proves itself with.
var hostileKeys = map[string]bool{"Token": true, "Auth": true, "Rec": true, "Session": true, "NewAuth": true, "NewRec": true}

func loadJSON(body []byte) any {
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil {
		return nil
	}
	return v
}

// change changes one thing somewhere in a request.
func (h *hostile) change(v any) any {
	type slot struct {
		name string
		old  any
		set  func(any)
		drop func()
	}
	root := v
	slots := []slot{}
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			keys := make([]string, 0, len(v))
			for k := range v {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				k := k
				slots = append(slots, slot{k, v[k], func(n any) { v[k] = n }, func() { delete(v, k) }})
				walk(v[k])
			}
		case []any:
			for i := range v {
				i := i
				slots = append(slots, slot{"", v[i], func(n any) { v[i] = n }, func() { v[i] = nil }})
				walk(v[i])
			}
		}
	}
	walk(root)
	if len(slots) == 0 {
		return root
	}
	s := slots[h.rnd.Intn(len(slots))]
	if h.rnd.Intn(12) == 0 {
		s.drop()
		return root
	}
	if p := h.pool[s.name]; len(p) > 0 && h.rnd.Intn(3) == 0 {
		s.set(p[h.rnd.Intn(len(p))])
		return root
	}
	switch old := s.old.(type) {
	case json.Number:
		n, _ := strconv.ParseInt(old.String(), 10, 64)
		to := []int64{-n, 0, 1, -1, n + 1, n - 1, 2 * n, n / 2, math.MaxInt64, math.MinInt64, math.MaxInt64 / 2, math.MaxInt64 - n, 1 << 32, 1e8, int64(h.rnd.Intn(1000))}
		s.set(json.Number(strconv.FormatInt(to[h.rnd.Intn(len(to))], 10)))
	case bool:
		s.set(!old)
	case string:
		switch k := h.rnd.Intn(7); {
		case k == 0:
			s.set("")
		case k == 1:
			s.set(strings.Repeat("A", 1+h.rnd.Intn(5000)))
		case k == 2 && len(old) > 1:
			s.set(old[:len(old)/2])
		case k == 3:
			s.set(old + old)
		case k == 4:
			s.set([]string{"btc", "ltc", "eth", "pol", "doge", "buy", "sell", "q0", "-1", "0", "<b>", "\x00", "../x", "AA==", hostileLong, "q" + hostileLong, "0x" + hostileLong, "0x0000000000000000000000000000000000000001"}[h.rnd.Intn(18)])
		default: // one bit, also inside base64
			b, err := base64.StdEncoding.DecodeString(old)
			if err == nil && len(b) > 0 {
				b[h.rnd.Intn(len(b))] ^= 1 << h.rnd.Intn(8)
				s.set(base64.StdEncoding.EncodeToString(b))
			} else if len(old) > 0 {
				c := []byte(old)
				c[h.rnd.Intn(len(c))] = "0123456789abcdefx-"[h.rnd.Intn(18)]
				s.set(string(c))
			}
		}
	case []any:
		switch {
		case len(old) == 0 || h.rnd.Intn(3) == 0:
			s.set([]any{})
		case h.rnd.Intn(2) == 0:
			s.set(append(append([]any{}, old...), old[h.rnd.Intn(len(old))]))
		default:
			s.set(old[:len(old)-1])
		}
	default:
		s.set(nil)
	}
	return root
}

// send sends one request and gives its status and answer. A crash fails the test.
func (h *hostile) send(to http.Handler, path string, body []byte, head map[string]string) (code int, answer []byte) {
	defer func() {
		if p := recover(); p != nil {
			h.t.Errorf("%s crashed: %v\nrequest: %.1500s\n%s", path, p, body, debug.Stack())
		}
	}()
	r := httptest.NewRequest("POST", path, bytes.NewReader(body))
	for k, v := range head {
		r.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	to.ServeHTTP(rec, r)
	return rec.Code, rec.Body.Bytes()
}

func (h *hostile) fixPrices() {
	h.x.Mu.Lock()
	defer h.x.Mu.Unlock()
	for id, p := range h.price {
		if xe := h.x.EVM[id]; xe != nil {
			xe.Price = p
		} else {
			h.x.Chains[id].Price = p
		}
	}
}

// worth is all accounts' cash, plus what trades moved to them in their vaults
// at the fixed prices, in cents; and how many states there are. (Deposits
// don't count: they come from the chain.)
func (h *hostile) worth() (sum int64, states int) {
	h.x.Mu.Lock()
	defer h.x.Mu.Unlock()
	for _, c := range h.x.CashOf {
		sum += c
	}
	got := map[string]int64{}
	for id, v := range h.x.Vaults {
		if len(v.States) == 0 {
			continue
		}
		l, g := v.Latest(), v.Gen()
		states += len(v.States)
		got[v.Chain] += l.UserSats - v.States[0].UserSats
		if l.UserSats < 0 || l.ExchSats < 0 || l.UserSats+l.ExchSats > g.VaultAmt || l.UserSats+l.ExchSats < g.VaultAmt-10*nodes.TxFee {
			h.t.Errorf("%s vault %s splits %d into %d and %d", v.Chain, id, g.VaultAmt, l.UserSats, l.ExchSats)
		}
	}
	for c, xe := range h.x.EVM {
		for id, v := range xe.Vaults {
			if len(v.States) == 0 {
				continue
			}
			l, f := v.Latest(), v.States[0]
			states += len(v.States)
			got[c] += l.UserSats - f.UserSats
			if l.UserSats < 0 || l.ExchSats < 0 {
				h.t.Errorf("%s vault %s is split %d and %d", c, id, l.UserSats, l.ExchSats)
			}
		}
	}
	for c, sats := range got {
		if sats < 0 {
			sum -= basics.OrderCost(-sats, h.price[c])
		} else {
			sum += basics.OrderCost(sats, h.price[c])
		}
	}
	return
}

func (h *hostile) cash() (sum int64) {
	h.x.Mu.Lock()
	defer h.x.Mu.Unlock()
	for _, c := range h.x.CashOf {
		sum += c
	}
	return
}

// others is everything the exchange has for the wallets, in short.
func (h *hostile) others() string {
	h.x.Mu.Lock()
	defer h.x.Mu.Unlock()
	var b strings.Builder
	for _, w := range h.ws {
		fmt.Fprintf(&b, "%s cash %d/%d\n", w.Account, h.x.CashOf[w.Account], h.x.CashSeq[w.Account])
	}
	for _, id := range basics.SortedKeys(h.x.Vaults) {
		v := h.x.Vaults[id]
		if v.Account == h.ws[0].Account || v.Account == h.ws[1].Account {
			fmt.Fprintf(&b, "%s %s %d %d pend %p settling %v opened %v dropped %d\n", id, v.Account, len(v.States), len(v.Gens), v.Pend, v.Settling, v.Opened, len(v.Dropped))
		}
	}
	for _, c := range basics.SortedKeys(h.x.EVM) {
		for _, id := range basics.SortedKeys(h.x.EVM[c].Vaults) {
			if v := h.x.EVM[c].Vaults[id]; v.Account == h.ws[0].Account || v.Account == h.ws[1].Account {
				fmt.Fprintf(&b, "%s %s %s %d pend %p settling %v\n", c, id, v.Account, len(v.States), v.Pend, v.Settling)
			}
		}
	}
	for _, c := range basics.SortedKeys(h.x.Books) {
		for _, o := range h.x.Books[c].Orders {
			fmt.Fprintf(&b, "%s order %d %s %s %d\n", c, o.ID, o.Account, o.Status, o.Left)
		}
	}
	return b.String()
}

// names: does a request or an answer have something of the wallets in it?
func (h *hostile) names(body []byte) string {
	h.x.Mu.Lock()
	defer h.x.Mu.Unlock()
	for _, w := range h.ws {
		if bytes.Contains(body, []byte(`"`+w.Account+`"`)) {
			return w.Account
		}
	}
	for id, v := range h.x.Vaults {
		if (v.Account == h.ws[0].Account || v.Account == h.ws[1].Account) && bytes.Contains(body, []byte(id)) {
			return id
		}
	}
	return ""
}

// public: the same for everyone, and unsigned.
var hostilePublic = map[string]bool{talk.AboutPath: true, talk.CandlesPath: true, talk.MarketsPath: true, talk.ReservesPath: true}

// attack sends the exchange one changed request.
func (h *hostile) attack(xh http.Handler) {
	h.mu.Lock()
	var paths []string
	for p := range h.seen {
		if strings.HasPrefix(p, "/v1/") {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	path := paths[h.rnd.Intn(len(paths))]
	if path == "/v1/cash" && h.rnd.Intn(10) > 0 {
		path = paths[h.rnd.Intn(len(paths))]
	}
	old := h.seen[path][h.rnd.Intn(len(h.seen[path]))]
	v := loadJSON(old)
	for n := h.rnd.Intn(4); n > 0; n-- {
		v = h.change(v)
	}
	h.mu.Unlock()
	body, err := json.Marshal(v)
	if err != nil {
		return
	}
	w := h.ws[h.rnd.Intn(len(h.ws))]
	if bytes.Contains(body, []byte(h.ws[0].Account)) && h.rnd.Intn(5) > 0 {
		w = h.ws[0]
	}
	who, sign, stranger := w.Account, door.SignedHeaders(w.Account, w.AcctKey), h.rnd.Intn(4) == 0
	was := ""
	if stranger {
		who = "mallory"
		sign, was = door.SignedHeaders(who, h.key), h.others()
	}
	before := h.cash()
	code, answer := h.send(xh, path, body, sign(path, body))
	h.fixPrices()
	h.sent++
	h.last = append(h.last, fmt.Sprintf("%s %s %.700s -> %d %.200s", who, path, body, code, answer))
	if len(h.last) > 40 {
		h.last = h.last[len(h.last)-40:]
	}
	if code == http.StatusOK && hostileAdmin(path) {
		h.t.Errorf("%s was taken without the operator's token: %.900s -> %.300s", path, body, answer)
	}
	if code == http.StatusOK {
		h.taken++
		if path == "/v1/cash" {
			h.given += h.cash() - before
		}
		h.mu.Lock()
		h.learn(answer)
		h.mu.Unlock()
	}
	if stranger && !hostilePublic[path] {
		if now := h.others(); now != was {
			h.t.Errorf("a stranger's %s changed something: %.900s -> %d %.300s\nbefore:\n%s\nnow:\n%s", path, body, code, answer, was, now)
		}
		if code == http.StatusOK {
			if n := h.names(answer); n != "" {
				h.t.Errorf("a stranger's %s was told about %s: %.900s -> %.500s", path, n, body, answer)
			}
		}
	}
}

// hostileAdmin: only the operator may ask this.
func hostileAdmin(path string) bool {
	return strings.HasPrefix(path, "/v1/admin") || path == "/v1/state" || path == "/v1/tick" ||
		path == "/v1/tower/view" || path == "/v1/tower/account"
}

// attackTower sends the watchtower one changed request.
func (h *hostile) attackTower(th http.Handler) {
	h.mu.Lock()
	var paths []string
	for p := range h.seen {
		if strings.HasPrefix(p, "tower/") {
			paths = append(paths, p)
		}
	}
	if len(paths) == 0 {
		h.mu.Unlock()
		return
	}
	sort.Strings(paths)
	path := paths[h.rnd.Intn(len(paths))]
	v := loadJSON(h.seen[path][h.rnd.Intn(len(h.seen[path]))])
	for n := 1 + h.rnd.Intn(4); n > 0; n-- {
		v = h.change(v)
	}
	h.mu.Unlock()
	body, err := json.Marshal(v)
	if err != nil {
		return
	}
	mine := false
	h.mu.Lock()
	for k := range h.keys {
		mine = mine || bytes.Contains(body, []byte(k))
	}
	h.mu.Unlock()
	has := func() (out []string) {
		h.tw.Mu.Lock()
		defer h.tw.Mu.Unlock()
		for _, w := range h.ws {
			j, _ := json.Marshal(h.tw.Wallets[w.Account])
			out = append(out, string(j))
		}
		if a := h.tw.Accounts["carol"]; a != nil {
			c := *a
			c.Fails, c.Wait, c.TwoStepLast = 0, 0, 0 // (a stranger's wrong tries do count)
			j, _ := json.Marshal(c)
			k, _ := json.Marshal(h.tw.Backups[a.Backup])
			out = append(out, string(j), string(k))
		} else {
			out = append(out, "null", "null")
		}
		for _, w := range h.savers {
			if b := w.KeptCopy; b != nil && b.Key != nil {
				j, _ := json.Marshal(h.tw.Backups[b.Key.ID])
				out = append(out, string(j))
			}
		}
		return out
	}
	was := has()
	code, answer := h.send(th, strings.TrimPrefix(path, "tower"), body, nil)
	h.sent++
	if code == http.StatusOK {
		h.taken++
		if hostileAdmin(strings.TrimPrefix(path, "tower")) {
			h.t.Errorf("%s was taken without the operator's token: %.900s -> %.300s", path, body, answer)
		}
	}
	for i, now := range has() {
		if !mine && was[i] != "null" && now != was[i] { // (what its owner deleted is free again)
			h.t.Errorf("%s without a wallet's token changed what the watchtower has for it: %.900s -> %d %.300s\nbefore: %.3000s\nnow: %.3000s", path, body, code, answer, was[i], now)
		}
	}
}

func TestHostile(t *testing.T) {
	long := 6 * time.Second
	if s := os.Getenv("CASTLEKEEP_HOSTILE"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil {
			t.Fatal(err)
		}
		long = d
	}
	seed := time.Now().UnixNano() % 1e9
	if s := os.Getenv("CASTLEKEEP_HOSTILE_SEED"); s != "" {
		seed, _ = strconv.ParseInt(s, 10, 64)
	}
	t.Logf("seed %d", seed)
	e := newFinish(t)
	h := &hostile{t: t, rnd: rand.New(rand.NewSource(seed)), x: e.x, seen: map[string][][]byte{}, pool: map[string][]any{}, keys: map[string]bool{}, price: map[string]int64{}}
	h.key, _ = btcec.NewPrivateKey()

	// Two wallets, a watchtower, and both programs in shared mode.
	cfgs, rpc := e.conns()
	tw, err := watchtower.NewTower(cfgs, rpc)
	e.ok(err)
	tw.AttachEVM("eth", e.ee.Endpoint())
	tw.SaveTo(filepath.Join(e.dir, "tower.json"))
	h.tw = tw
	l := door.DefaultLimits()
	l.PerAddress, l.PerAddressBurst, l.PerAccount, l.PerAccountBurst = 1e6, 1e6, 1e6, 1e6
	l.NewPerAddressPerDay, l.CashCents, l.Accounts = 1e6, 1e12, 1e6
	e.x.Shared()
	e.x.SetLimits(l)
	tw.Shared()
	tw.SetLimits(l)
	xh, th := e.x.Handler(), tw.Handler()
	e.line.h = h.record("", xh)
	srv := httptest.NewServer(h.record("tower", th))
	t.Cleanup(srv.Close)
	bob, err := wallet.NewWallet(e.w.Base, cfgs, rpc)
	e.ok(err)
	e.ok(e.ee.FundAddress(bob.AttachEth(e.ee.Endpoint()), 5*basics.Unit))
	for id, ue := range map[string]*demo.UTXOEngine{"btc": e.btc, "ltc": e.ltc} {
		op, err := ue.Faucet(bob.WalletScript(id), 3*basics.Unit)
		e.ok(err)
		bob.AddCoins(id, op, 3*basics.Unit)
	}
	h.ws = []*wallet.Wallet{e.w, bob}
	for id := range e.x.Chains {
		h.price[id] = e.price(id)
	}
	h.price["eth"] = e.price("eth")
	for _, w := range h.ws {
		w.UseTower(srv.URL)
		for _, id := range []string{"btc", "ltc"} {
			e.ok(w.Open(id, basics.Unit/2))
		}
		e.ok(w.EthOpen("eth", basics.Unit/2, w == bob))
		_, err := w.AddCash()
		e.ok(err)
	}
	const pass = "a password for a test"
	for _, name := range []string{"carol", "dave"} {
		w, err := wallet.NewWallet(e.w.Base, cfgs, rpc)
		e.ok(err)
		w.Name = name
		h.savers = append(h.savers, w)
	}
	carol, dave := h.savers[0], h.savers[1]
	_, err = carol.AccountSignUp(srv.URL, "carol", pass, "the test")
	e.ok(err)
	dave.UseTower(srv.URL)
	e.ok(dave.BackupOn(pass))
	saver := func() {
		switch h.rnd.Intn(5) {
		case 0:
			carol.AccountStillHere()
		case 1:
			carol.AccountChange(pass, pass) // the same again, so the next one works too
		case 2:
			wallet.AccountSignInCode(srv.URL, "carol", pass, "", "another test")
		case 3:
			dave.Mu.Lock()
			dave.Favs = append(dave.Favs, "btc")
			dave.Keep()
			dave.Mu.Unlock()
		default:
			wallet.FetchBackup(srv.URL, "dave", pass)
			wallet.AccountNameFree(srv.URL, "carol")
		}
	}
	for i := 0; i < 5; i++ {
		saver()
	}
	// What these wallets don't send by themselves here, and what only the
	// operator may.
	proof := func(w *wallet.Wallet) map[string]string {
		b := w.KeptCopy
		return map[string]string{"User": b.User, "ID": b.Key.ID, "Token": b.Key.Token, "Session": b.Key.Token, "Auth": "x", "Rec": "x"}
	}
	add := func(path string, reqs ...any) {
		for _, r := range reqs {
			b, err := json.Marshal(r)
			e.ok(err)
			h.note(path, b)
		}
	}
	for _, w := range h.ws {
		id, key := w.Chains["btc"].Vault.ID, w.EVM["eth"].Vault.Key()
		add("/v1/capacity/finish", talk.CapacityFinishReq{VaultID: id, USecretPrev: make([]byte, 32)})
		add("/v1/eth/pq/pages", talk.EthPagesReq{Account: w.Account, Chain: "eth", VaultID: key})
		add("/v1/order/drop", talk.DropReq{Chain: "btc", VaultID: id, USecret: make([]byte, 32)}, talk.DropReq{Chain: "eth", VaultID: key})
		add("/v1/starter", talk.StarterReq{Account: w.Account, Chain: "btc", Script: w.WalletScript("btc")}, talk.StarterReq{Account: w.Account, Chain: "eth", Addr: w.EthAddress("eth")})
		add("/v1/starter/info", talk.StarterInfoReq{Account: w.Account, Chain: "btc"})
		add("/v1/first/info", talk.FirstInfoReq{Chain: "btc"})
		add("/v1/first", talk.FirstReq{Account: w.Account, Chain: "btc", Ref: basics.NewToken()[:24], Sats: 100_000, MaxCents: 1 << 40, Script: w.WalletScript("btc")},
			talk.FirstReq{Account: w.Account, Chain: "eth", Ref: basics.NewToken()[:24], Sats: 100_000, MaxCents: 1 << 40, Addr: w.EthAddress("eth")})
		add("/v1/vault/look", talk.LookReq{Account: w.Account, Chain: "btc", VaultID: id})
		add(talk.ReservesProof, rules.ReservesProofReq{Account: w.Account, N: 0})
		add("tower/v1/tower/forget", talk.TowerAuth{Wallet: w.Account, Token: w.TowerToken})
	}
	add(talk.ReservesPath, struct{}{})
	add(talk.MarketsPath, struct{}{})
	add(talk.CandlesPath, talk.CandlesReq{Chain: "btc", Interval: "1m", Since: 0}, talk.CandlesReq{Chain: "eth", Interval: "all", Since: 1})
	add("/v1/state", struct{}{})
	add("/v1/tick", struct{}{})
	add("/v1/admin", talk.AdminReq{Chain: "btc", Mode: "offline"}, talk.AdminReq{Chain: "eth", Price: basics.Dollars(1)})
	add("/v1/admin/health", struct{}{})
	add("/v1/admin/fees", exchange.FeesReq{Now: 0, Book: 0})
	add("/v1/admin/maker", exchange.MakerSetReq{On: true, Levels: []int64{50}, USD: 1000})
	add("/v1/admin/prices", exchange.PricesSetReq{On: true})
	add("/v1/admin/reserves", exchange.ReservesSetReq{Now: true})
	add("/v1/admin/starter", exchange.StarterSetReq{Chain: "btc"})
	add("tower/v1/tower/view", struct{}{})
	add("tower/v1/tower/account", watchtower.TowerAccountReq{User: "carol", Op: "delete"})
	add("tower/v1/account/signout", proof(carol))
	add("tower/v1/account/twostep", proof(carol))
	add("tower/v1/backup/delete", proof(dave))
	e.mineAll()
	bob.Tick()
	h.fixPrices()
	h.start, h.states = h.worth()

	chains := []string{"btc", "ltc", "eth"}
	end := time.Now().Add(long)
	for round := 0; time.Now().Before(end) && !t.Failed(); round++ {
		// Something ordinary, so there are new requests to change.
		w, c := h.ws[h.rnd.Intn(2)], chains[h.rnd.Intn(3)]
		sats := 1000 + int64(h.rnd.Intn(basics.Unit/50))
		side := []string{"buy", "sell"}[h.rnd.Intn(2)]
		what := ""
		switch k := h.rnd.Intn(20); {
		case k < 5:
			what = "order"
			if nodes.IsEVM(c) {
				err = w.Order(c, side, sats)
			} else {
				err = w.Order(c, side, sats)
			}
		case k < 9:
			what = "place"
			_, err = w.Place(c, wallet.OrderSpec{Side: side, Price: h.price[c], Sats: sats})
		case k < 11:
			what = "swap"
			err = w.Swap(c, chains[h.rnd.Intn(3)], sats)
		case k < 13:
			what = "capacity"
			if nodes.IsEVM(c) {
				err = w.Capacity(c, basics.Unit/10)
			} else {
				err = w.Capacity(c, basics.Unit/10)
			}
		case k < 14:
			what = "settle"
			if nodes.IsEVM(c) {
				err = w.Settle(c)
			} else {
				err = w.Settle(c)
			}
		case k < 15:
			what = "lock"
			if nodes.IsEVM(c) {
				err = w.EthOpen(c, basics.Unit/10, h.rnd.Intn(2) == 0)
			} else {
				err = w.Open(c, basics.Unit/10)
			}
		case k < 17:
			what = "mine"
			e.mineAll()
			bob.Tick()
			e.x.Tick()
			tw.Tick()
		default:
			what = "look"
			w.Tick()
			w.MyOrders()
			_, err = w.Offers(c, side, sats, ""), nil
		}
		h.fixPrices()
		if h.rnd.Intn(15) == 0 {
			saver()
		}
		h.last = append(h.last, fmt.Sprintf("%s %s %s %d: %v", w.Account, what, c, sats, err))
		for n := 0; n < 40 && !t.Failed(); n++ {
			if h.rnd.Intn(5) == 0 {
				h.attackTower(th)
			} else {
				h.attack(xh)
			}
		}
		e.x.Tick()
		tw.Tick()
		if s := trippedOver(); s != "" {
			t.Error(s)
		}
		worth, states := h.worth()
		if gain := worth - h.start - h.given; gain > int64(states-h.states)+2 {
			t.Errorf("the accounts are %s richer than they can be (%d new states)", basics.FmtUSD(gain), states-h.states)
		}
	}
	if t.Failed() {
		t.Logf("the last requests:\n%s", strings.Join(h.last, "\n"))
		return
	}
	// Both still work, for the wallets and for a new one.
	e.x.Tick()
	tw.Tick()
	if code, a := h.send(xh, talk.AboutPath, []byte("{}"), nil); code != http.StatusOK {
		t.Fatalf("the exchange doesn't answer any more: %d %s", code, a)
	}
	t.Logf("%d hostile requests, %d of them taken, %d paths", h.sent, h.taken, len(h.seen))
}

var longText = regexp.MustCompile("A{20,}")

// liar passes requests on, and changes some of the answers.
type liar struct {
	h    *hostile
	name string
	to   func() http.Handler
	odds float64
	gone bool // doesn't answer at all
}

func (l *liar) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := l.h
	h.mu.Lock()
	gone := l.gone
	h.mu.Unlock()
	if gone {
		panic(http.ErrAbortHandler)
	}
	rec := httptest.NewRecorder()
	l.to().ServeHTTP(rec, r)
	code, body := rec.Code, rec.Body.Bytes()
	h.mu.Lock()
	h.learn(body)
	if h.rnd.Float64() < l.odds {
		v := loadJSON(body)
		for n := 1 + h.rnd.Intn(2); n > 0; n-- {
			v = h.change(v)
		}
		if h.rnd.Intn(15) == 0 {
			code = map[bool]int{true: http.StatusBadRequest, false: http.StatusOK}[code == http.StatusOK]
		}
		if b, err := json.Marshal(v); err == nil && !bytes.Equal(b, bytes.TrimSpace(body)) {
			h.sent++
			h.last = append(h.last, fmt.Sprintf("  a lie (%s%s): %d %.500s", l.name, r.URL.Path, code, longText.ReplaceAll(b, []byte("AAAA..."))))
			body = b
		}
	}
	h.mu.Unlock()
	w.WriteHeader(code)
	w.Write(body)
}

// TestLies: an exchange and a watchtower whose answers have fields changed at
// random. The wallet never crashes (nor when it's opened from its file again),
// never signs away more than its owner asked for, and always gets its share
// out alone, with the exchange gone.
func TestLies(t *testing.T) {
	long := 6 * time.Second
	if s := os.Getenv("CASTLEKEEP_HOSTILE"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil {
			t.Fatal(err)
		}
		long = d
	}
	seed := time.Now().UnixNano() % 1e9
	if s := os.Getenv("CASTLEKEEP_HOSTILE_SEED"); s != "" {
		seed, _ = strconv.ParseInt(s, 10, 64)
	}
	t.Logf("seed %d", seed)
	askAtOnce(t)
	e := newFinish(t)
	h := &hostile{t: t, rnd: rand.New(rand.NewSource(seed)), x: e.x, pool: map[string][]any{}, price: map[string]int64{}}
	odds := []float64{0.04, 0.08, 0.16, 0.3}[h.rnd.Intn(4)]
	xl := &liar{h: h, name: "exchange", to: func() http.Handler { return e.x.Handler() }, odds: odds}
	e.line.h = xl
	cfgs, rpc := e.conns()
	tw, err := watchtower.NewTower(cfgs, rpc)
	e.ok(err)
	tw.AttachEVM("eth", e.ee.Endpoint())
	tl := &liar{h: h, name: "watchtower", to: tw.Handler, odds: odds}
	srv := httptest.NewServer(tl)
	t.Cleanup(srv.Close)
	chains := []string{"btc", "ltc", "eth"}
	for id := range e.x.Chains {
		h.price[id] = e.price(id)
	}
	h.price["eth"] = e.price("eth")
	for id, ue := range map[string]*demo.UTXOEngine{"btc": e.btc, "ltc": e.ltc} {
		for i := 0; i < 4; i++ {
			op, err := ue.Faucet(e.w.WalletScript(id), 3*basics.Unit)
			e.ok(err)
			e.w.AddCoins(id, op, 3*basics.Unit)
		}
	}
	e.ok(e.ee.FundAddress(e.w.EthAddress("eth"), 20*basics.Unit))
	e.w.UseTower(srv.URL)
	say := func(f string, a ...any) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.last = append(h.last, fmt.Sprintf(f, a...)); len(h.last) > 60 {
			h.last = h.last[len(h.last)-60:]
		}
	}
	lie := func(on bool) {
		h.mu.Lock()
		defer h.mu.Unlock()
		xl.odds, tl.odds = map[bool]float64{true: odds}[on], map[bool]float64{true: odds}[on]
	}
	gone := func(on bool) {
		h.mu.Lock()
		defer h.mu.Unlock()
		xl.gone, tl.gone = on, on
	}
	// share is the user's part of the newest split the wallet has signed, the
	// least it can get if that one doesn't count, and whether a vault is open.
	share := func(c string) (key string, user, least int64) {
		if c == "eth" {
			v := e.w.EVM[c].Vault
			if v == nil || v.Closed != "" || len(v.States) == 0 {
				return "", 0, 0
			}
			user = v.Latest().UserSats
			least = user
			if v.Wait != nil {
				user = v.Wait.Off.UserSats
				least = min(least, user)
			}
			return v.Key(), user, least
		}
		v := e.w.Chains[c].Vault
		if v == nil || v.Closed != "" || len(v.States) == 0 {
			return "", 0, 0
		}
		user = v.Latest().UserSats
		least = user
		if n := len(v.States); n > 1 {
			least = min(least, v.States[n-2].UserSats)
		}
		return v.ID, user, least
	}
	mine := func() {
		e.ok(e.btc.Mine(1))
		e.ok(e.ltc.Mine(1))
		e.ok(e.ee.MineEth(1, 0))
		e.x.Tick()
		e.w.Tick()
	}
	// leave gets a coin's share out with nobody's help.
	leaves := 0
	leave := func(c string) {
		mine()
		key, _, least := share(c)
		if key == "" {
			return
		}
		gone(true)
		defer gone(false)
		leaves++
		say("leaving %s with at least %d", c, least)
		was, slack := int64(0), int64(60_000)
		if c == "eth" {
			was, slack = e.w.EthBalance(c), 3_000_000 // gas
			err := e.w.Exit(c)
			e.ok(e.ee.MineEth(1, 0))
			e.w.Tick()
			e.ok(e.ee.MineEth(1, 0))
			e.w.Tick()
			e.ok(e.ee.MineEth(1, e.ee.Cfg.ExitDelay+1))
			e.w.Tick()
			err2 := e.w.Claim(c)
			e.ok(e.ee.MineEth(1, 0))
			e.w.Tick()
			if v := e.w.EVM[c].Vault; v.Closed == "" {
				t.Errorf("the %s vault didn't close: %v; %v; %+v", c, err, err2, v.Looks)
			}
			if got := e.w.EthBalance(c) - was; got < least-slack {
				t.Errorf("leaving the %s vault gave %d, at least %d was the wallet's", c, got, least)
			}
			return
		}
		ue, v := map[string]*demo.UTXOEngine{"btc": e.btc, "ltc": e.ltc}[c], e.w.Chains[c].Vault
		was = e.w.Balance(c)
		err := e.w.Exit(c)
		for i := 0; i < 2; i++ {
			e.ok(ue.Mine(1))
			e.w.Tick()
		}
		e.ok(ue.Mine(int(v.Def.Delay)))
		e.w.Tick()
		err2 := error(nil)
		if v.Closed == "" {
			err2 = e.w.Claim(c)
		}
		e.ok(ue.Mine(1))
		e.w.Tick()
		e.ok(ue.Mine(int(v.Def.D2)))
		e.w.Tick()
		e.ok(ue.Mine(1))
		e.w.Tick()
		if got := e.w.Balance(c) - was; v.Closed == "" || got < least-slack {
			t.Errorf("leaving the %s vault gave %d, at least %d was the wallet's; closed %q; %v; %v\n%s", c, got, least, v.Closed, err, err2, strings.Join(v.Events, "\n"))
		}
	}

	end := time.Now().Add(long)
	done := map[string]int{}
	// What the wallet signed on Ethereum without getting a good signature back:
	// if the exchange has the state after all, the wallet takes it over later.
	late, fault := map[string]int64{}, func() string {
		if v := e.w.EVM["eth"].Vault; v != nil {
			return v.ExchFault
		}
		return ""
	}
	// The buying capacity the wallet asked for on Ethereum: the fee, by vault and
	// the state it was asked for with. (Not what the vault says is on its way:
	// that can be what the exchange claims.)
	type ask struct {
		vault string
		index int
	}
	asks := map[ask]int64{}
	for !t.Failed() && time.Now().Before(end) {
		was := fault()
		c, to := chains[h.rnd.Intn(3)], chains[h.rnd.Intn(3)]
		type part struct {
			key  string
			user int64
		}
		before, asked := map[string]part{}, map[string]int64{}
		for _, id := range chains {
			key, user, _ := share(id)
			before[id] = part{key, user}
		}
		for _, o := range e.w.Placed {
			if o.Side == "sell" {
				asked[o.Chain] += o.Left
			}
		}
		if s := e.w.SwapOpen; s != nil {
			asked[s.From] += s.Sats
		}
		asked["eth"] += late["eth"]
		if v := e.w.EVM["eth"].Vault; v != nil {
			for a, fee := range asks {
				if a.vault == v.Key() && a.index >= len(v.States) {
					asked["eth"] += fee // agreed once the coins have arrived, also if the exchange said no
				}
			}
		}
		for _, id := range []string{"btc", "ltc"} {
			if v := e.w.Chains[id].Vault; v != nil {
				for _, sp := range v.Splices {
					asked[id] += rules.CapacityFee(sp.Sats)
				}
			}
		}
		sats := 1000 + int64(h.rnd.Intn(basics.Unit/20))
		side := []string{"buy", "sell"}[h.rnd.Intn(2)]
		what, err := "", error(nil)
		pick := h.rnd.Intn(25)
		if before[c].key == "" && pick < 18 {
			pick = 18
		}
		switch evm := nodes.IsEVM(c); {
		case pick < 6:
			if what = "order " + side; side == "sell" {
				asked[c] += sats
			}
			if evm {
				err = e.w.Order(c, side, sats)
			} else {
				err = e.w.Order(c, side, sats)
			}
		case pick < 9:
			if what = "place " + side; side == "sell" {
				asked[c] += sats
			}
			_, err = e.w.Place(c, wallet.OrderSpec{Side: side, Price: h.price[c], Sats: sats})
		case pick < 12:
			what, asked[c] = "swap to "+to, asked[c]+sats
			err = e.w.Swap(c, to, sats)
		case pick < 15:
			what, asked[c] = "capacity", asked[c]+rules.CapacityFee(sats)
			if evm {
				err = e.w.Capacity(c, sats)
				if v := e.w.EVM[c].Vault; v != nil && v.CapFor >= 0 && v.CapSats == sats {
					a := ask{v.Key(), v.CapFor}
					asks[a] = max(asks[a], rules.CapacityFee(sats))
				}
			} else {
				err = e.w.Capacity(c, sats)
			}
		case pick < 16:
			what = "settle"
			if evm {
				err = e.w.Settle(c)
			} else {
				err = e.w.Settle(c)
			}
		case pick < 17:
			what = "leave"
			leave(c)
		case pick < 18:
			what = "start again"
			e.restartWallet()
			e.w.Tower = srv.URL
		case pick < 20:
			what = "lock"
			if evm {
				err = e.w.EthOpen(c, basics.Unit/2, h.rnd.Intn(3) == 0)
			} else if h.rnd.Intn(2) == 0 {
				err = e.w.Open(c, basics.Unit/2)
			} else {
				err = e.w.OpenHidden(c, basics.Unit/2)
			}
			mine()
		case pick == 24:
			what = "unasked" // the exchange adds coins of its own
			if v := e.w.EVM["eth"].Vault; v != nil {
				_, err = e.x.EthCapacity(talk.EthCapacityReq{VaultID: v.Key(), Sats: sats, Chain: "eth"})
			}
		case pick < 21:
			what = "look"
			e.w.MyOrders()
			e.w.Offers(c, side, sats, "")
			_, err = e.w.AddCash()
			e.w.CheckReserves()
		default:
			what = "mine"
			mine()
		}
		say("%s %s %d: %v", what, c, sats, err)
		if err == nil {
			done[strings.Fields(what)[0]]++
		}
		for _, id := range chains {
			key, user, _ := share(id)
			if b := before[id]; key != "" && key == b.key && user < b.user-asked[id] {
				t.Errorf("after %s %s the wallet signed %s from %d to %d, and only %d was asked for", what, c, id, b.user, user, asked[id])
			} else if key != b.key || user < b.user {
				late[id] = 0
			}
		}
		if now := fault(); now != "" && now != was {
			late["eth"] = asked["eth"]
		}
	}
	lie(false)
	for _, c := range chains {
		if !t.Failed() {
			leave(c)
		}
	}
	if t.Failed() {
		t.Logf("the last steps:\n%s", strings.Join(h.last, "\n"))
		return
	}
	t.Logf("%d lies, %d times out alone, done: %v", h.sent, leaves, done)
}
