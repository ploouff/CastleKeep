//go:build !js

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
)

// TestFriendCard: what counts as a username, and that a card says who it's
// for and can't be changed.
func TestFriendCard(t *testing.T) {
	for text, want := range map[string]string{
		"plouf": "plouf", " @Plouf ": "Plouf", "@0xabc": "0xabc", "@bc1me": "bc1me", "a_b-9": "a_b-9", "@no such": "no such",
		"0xabc": "", "tb1qshort": "", "bcrt1xyz": "", "RLTC1ABC": "", "ab": "", "": "", "has space": "",
		"0x1111111111111111111111111111111111111111":  "",
		"4uQeVj5tqViQh7yWWGStvkEG1Zmhx6uasJtWCJziofM": "",
		"mipcBbFg9gMiCh81Kj8tqqdgoZub1ZJRfn":          "",
		"tb1qar0srrr7xfkvy5l643lydnw9re59gtzzwf5mdq":  "",
		"plouf.": "",
	} {
		if got, is := friendName(text); got != want || is != (want != "") {
			t.Errorf("%q read as %q, %v", text, got, is)
		}
	}
	k, _ := btcec.NewPrivateKey()
	card := func() *PayCard {
		c := &PayCard{User: "Plouf", Addrs: map[string]string{"btc": "tb1qabc", "eth": "0x12"}, At: 5}
		if err := signCard(c, k); err != nil {
			t.Fatal(err)
		}
		return c
	}
	if err := checkCard(card(), "ploUF"); err != nil {
		t.Fatal(err)
	}
	for what, change := range map[string]func(c *PayCard){
		"another name":        func(c *PayCard) { c.User = "mallory" },
		"another address":     func(c *PayCard) { c.Addrs["btc"] = "tb1qevil" },
		"an address more":     func(c *PayCard) { c.Addrs["ltc"] = "tltc1" },
		"an address less":     func(c *PayCard) { delete(c.Addrs, "eth") },
		"another time":        func(c *PayCard) { c.At++ },
		"no signature":        func(c *PayCard) { c.Sig = "" },
		"no addresses":        func(c *PayCard) { c.Addrs = nil; signCard(c, k) },
		"a line in a line":    func(c *PayCard) { c.Addrs["btc"] = "a\neth=b"; signCard(c, k) },
		"a line in a coin":    func(c *PayCard) { c.Addrs["btc=a\neth"] = "b"; signCard(c, k) },
		"too long":            func(c *PayCard) { c.Addrs["btc"] = strings.Repeat("a", 101); signCard(c, k) },
		"the key in capitals": func(c *PayCard) { signCard(c, k); c.Key = strings.ToUpper(c.Key) },
		"another key": func(c *PayCard) {
			k2, _ := btcec.NewPrivateKey()
			o := *c
			signCard(&o, k2)
			c.Key = o.Key
		},
	} {
		c := card()
		change(c)
		if checkCard(c, "plouf") == nil {
			t.Errorf("a card with %s was taken", what)
		}
	}
	if checkCard(card(), "mallory") == nil {
		t.Error("a card for somebody else was taken")
	}
	a, b := checkCode(card().Key), checkCode(strings.Repeat("0", 64))
	if len(a) != 14 || a == b || a != checkCode(card().Key) {
		t.Fatalf("check codes %s, %s", a, b)
	}
}

// friendEnv is a watchtower with accounts whose answers can be bent.
type friendEnv struct {
	*testing.T
	tw   *Tower
	url  string
	bend func(*PayCard) *PayCard // what the server makes of a card it's asked for
}

func newFriendEnv(t *testing.T) *friendEnv {
	tw, err := NewTower(map[string]UTXOConfig{}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	e := &friendEnv{T: t, tw: tw}
	h := tw.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/account/find" || e.bend == nil {
			h.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		var a AcctFindResp
		if rec.Code == 200 && json.Unmarshal(rec.Body.Bytes(), &a) == nil && a.Card != nil {
			a.Card = e.bend(a.Card)
			json.NewEncoder(w).Encode(a)
			return
		}
		w.WriteHeader(rec.Code)
		w.Write(rec.Body.Bytes())
	}))
	t.Cleanup(srv.Close)
	e.url = srv.URL
	return e
}

func (e *friendEnv) join(w *Wallet, user string) {
	e.Helper()
	w.SaveTo(filepath.Join(e.TempDir(), user+".json"))
	if _, err := w.AccountSignUp(e.url, user, testBackupPass, "Test"); err != nil {
		e.Fatal(err)
	}
}

func (e *friendEnv) refused(err error, want string) {
	e.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		e.Fatalf("wanted a refusal with %q, got %v", want, err)
	}
}

func (e *friendEnv) wait(what string, ok func() bool) {
	e.Helper()
	for i := 0; i < 250 && !ok(); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if !ok() {
		e.Fatal(what)
	}
}

// TestPayFriendBitcoin pays a friend by username on a local chain: on and
// off, the address moving on, a server that lies, and a friend with a new
// wallet.
func TestPayFriendBitcoin(t *testing.T) {
	cfg := btcConfig(goBin("btcd"))
	cfg.AddrIndex = true
	s := newSplitOn(t, startOwn(t, cfg), "btc", false)
	e := newFriendEnv(t)
	cfgs, rpc := map[string]UTXOConfig{"btc": s.eng.cfg}, map[string]string{"btc": s.eng.RPCAddr()}
	other := func() *Wallet {
		w, err := NewWallet(s.w.base, cfgs, rpc)
		s.ok(err)
		return w
	}
	ann, sam, mal := s.w, other(), other()
	pay := func(to string, sats int64) SendReq { return SendReq{Chain: "btc", Address: to, Sats: sats} }

	e.refused(sendErr(ann.Send(pay("@sam", unit/10), false)), "needs an account")
	e.refused(sendErr(ann.Send(pay("sam", unit/10), false)), "address") // (then it's a mistyped address)
	e.join(ann, "Ann")
	e.refused(sendErr(ann.Send(pay("sam", unit/10), false)), "Nobody on this server is called sam")
	e.refused(sendErr(ann.Send(pay("@no such", unit/10), false)), "A username has")
	e.refused(sendErr(ann.Send(pay("ann", unit/10), false)), "Ann is you")
	e.join(sam, "Sam")
	e.join(mal, "Mallory")
	e.refused(sendErr(ann.Send(pay("sam", unit/10), false)), "Sam hasn't turned on")
	s.ok(sam.PayByName(true))
	s.ok(mal.PayByName(true))

	// The quote says who and where; without one nothing is sent.
	e.refused(sendErr(ann.Send(pay("sam", unit/10), true)), "looked up again")
	first := sam.Address("btc")
	q, err := ann.Send(pay(" @SAM", unit/10), false)
	s.ok(err)
	if f := q.Friend; q.Who != "Sam" || q.Address != first || f == nil || f.Addr != first || !f.New || f.Changed || f.Code != sam.Friends().Code {
		t.Fatalf("quote: %+v %+v, sam's address %s, code %s", q, q.Friend, first, sam.Friends().Code)
	}
	r := pay("sam", unit/10)
	for _, no := range []string{mal.Address("btc") + " " + q.Friend.Code, first, first + " " + mal.Friends().Code} {
		r.Pays = no
		e.refused(sendErr(ann.Send(r, true)), "looked up again")
	}
	r.Pays = q.Friend.Pays
	q, err = ann.Send(r, true)
	s.ok(err)
	if h := ann.hist[len(ann.hist)-1]; h.Kind != "send" || h.Who != "Sam" || h.Note != first {
		t.Fatalf("history: %+v", h)
	}
	if l := ann.Friends().List; len(l) != 1 || l[0].User != "Sam" || l[0].Paid != 1 || l[0].Code != sam.Friends().Code {
		t.Fatalf("ann's friends: %+v", l)
	}

	// It arrives, and sam's card gets the next address by itself.
	s.mine(1)
	e.wait("sam's coins didn't turn up", func() bool { sam.Tick(); time.Sleep(50 * time.Millisecond); return sam.Balance("btc") == unit/10 })
	if sam.Address("btc") == first {
		t.Fatal("the used address is still shown")
	}
	e.wait("sam's card still has the used address", func() bool {
		sam.Tick()
		q, err = ann.Send(pay("sam", unit/10), false)
		return err == nil && q.Address == sam.Address("btc")
	})
	if q.Friend.New || q.Friend.Last == 0 {
		t.Fatalf("the second time: %+v", q.Friend)
	}

	// A server that lies: its own address on sam's card, somebody else's
	// card, a card it signed itself.
	e.bend = func(c *PayCard) *PayCard { c.Addrs["btc"] = mal.Address("btc"); return c }
	e.refused(sendErr(ann.Send(pay("sam", unit/10), false)), "isn't signed")
	e.bend = func(*PayCard) *PayCard { return e.tw.accounts["mallory"].Card }
	e.refused(sendErr(ann.Send(pay("sam", unit/10), false)), "isn't signed")
	own := func(c *PayCard) *PayCard {
		o := &PayCard{User: "Sam", Addrs: map[string]string{"btc": mal.Address("btc")}, At: c.At}
		signCard(o, mal.cardKey())
		return o
	}
	e.bend = own
	q, err = ann.Send(pay("sam", unit/10), false)
	s.ok(err)
	if !q.Friend.Changed || q.Friend.New || q.Friend.Code == sam.Friends().Code {
		t.Fatalf("another key wasn't noticed: %+v", q.Friend)
	}
	r = pay("sam", unit/10)
	r.Pays = q.Friend.Pays
	e.refused(sendErr(ann.Send(r, true)), "another wallet than when you last paid them")
	if l := ann.Friends().List; l[0].Code != sam.Friends().Code || l[0].Paid != 1 {
		t.Fatalf("a refused payment changed ann's friends: %+v", l)
	}
	e.bend = nil

	// The friend really has a new wallet: ann says so.
	s.ok(sam.AccountDelete(testBackupPass, ""))
	if sam.Friends().On || sam.paid.on {
		t.Fatal("without an account it's still on")
	}
	e.refused(sendErr(ann.Send(pay("sam", unit/10), false)), "Nobody on this server")
	sam2 := other()
	e.join(sam2, "sam")
	s.ok(sam2.PayByName(true))
	q, err = ann.Send(pay("sam", unit/10), false)
	s.ok(err)
	r = pay("sam", 0)
	r.All, r.Pays, r.Trust = true, q.Friend.Pays, true
	q, err = ann.Send(r, true)
	s.ok(err)
	if l := ann.Friends().List; len(l) != 1 || l[0].Code != sam2.Friends().Code || l[0].Paid != 1 {
		t.Fatalf("after paying the new wallet: %+v", l)
	}
	s.mine(1)
	e.wait("the new wallet's coins didn't turn up", func() bool { sam2.Tick(); time.Sleep(50 * time.Millisecond); return sam2.Balance("btc") == q.Sats })

	// Off again; and what's saved.
	s.ok(sam2.PayByName(false))
	e.refused(sendErr(ann.Send(pay("sam", unit/10), false)), "hasn't turned on")
	sam2.Tick()
	time.Sleep(100 * time.Millisecond)
	if e.tw.accounts["sam"].Card != nil {
		t.Fatal("the card came back after it was turned off")
	}
	again := other()
	_, err = again.Load(ann.file)
	s.ok(err)
	if l := again.Friends().List; len(l) != 1 || l[0].User != "sam" {
		t.Fatalf("saved friends: %+v", l)
	}
}

// TestPayFriendEthereum: the same on an EVM chain, with dollars' network too,
// and a friend signed in somewhere else.
func TestPayFriendEthereum(t *testing.T) {
	s := newSplitEth(t, "eth")
	e := newFriendEnv(t)
	sam, err := NewWallet(s.w.base, map[string]UTXOConfig{}, map[string]string{})
	s.ok(err)
	to := sam.AttachEVM("eth", s.ee.Endpoint())
	e.join(s.w, "ann")
	e.join(sam, "sam")
	s.ok(sam.PayByName(true))
	q, err := s.w.Send(SendReq{Chain: "eth", Address: "sam", Sats: unit / 4}, false)
	s.ok(err)
	if !strings.EqualFold(q.Address, to) || q.Who != "sam" || q.Friend.Code != sam.Friends().Code {
		t.Fatalf("quote %+v %+v", q, q.Friend)
	}
	q, err = s.w.Send(SendReq{Chain: "eth", Address: "sam", Sats: unit / 4, Pays: q.Friend.Pays}, true)
	s.ok(err)
	if q.Txid == "" || sendText(q, "ETH", "") == "" || !strings.Contains(sendText(q, "ETH", ""), " to sam (") {
		t.Fatalf("sent %+v: %s", q, sendText(q, "ETH", ""))
	}
	s.mine(1)
	if got := s.ee.balance(to); got.Cmp(toWei(unit/4)) != 0 {
		t.Fatalf("sam got %s wei", got)
	}
	// A coin sam's wallet doesn't have.
	e.bend = func(c *PayCard) *PayCard {
		o := &PayCard{User: c.User, Addrs: map[string]string{"btc": "bcrt1q"}, At: c.At}
		signCard(o, sam.cardKey())
		return o
	}
	e.refused(sendErr(s.w.Send(SendReq{Chain: "eth", Address: "sam", Sats: unit / 4}, false)), "no address for this coin")
	e.bend = nil

	// Signed in somewhere else, nobody is looked up and no card is changed.
	if _, err := AccountSignIn(e.url, "ann", testBackupPass, "Phone"); err != nil {
		t.Fatal(err)
	}
	e.refused(sendErr(s.w.Send(SendReq{Chain: "eth", Address: "sam", Sats: unit / 4}, false)), "another device")
	e.refused(s.w.PayByName(true), "another device")

	// The page's side.
	ask := func(body string) FriendsView {
		rec := httptest.NewRecorder()
		friendsAPI(sam)(rec, httptest.NewRequest("POST", "/api/friends", strings.NewReader(body)))
		var v FriendsView
		s.ok(json.Unmarshal(rec.Body.Bytes(), &v))
		return v
	}
	if v := ask(`{"Op":"off"}`); v.On || v.Error != "" || v.User != "sam" || v.Code == "" {
		t.Fatalf("%+v", v)
	}
	if v := ask(`{"Op":"on"}`); !v.On || v.Error != "" {
		t.Fatalf("%+v", v)
	}
	if v := ask(`{"Op":"what"}`); v.Error == "" {
		t.Fatalf("%+v", v)
	}
}

// TestFriendsLimit: on a shared server an account can't look up name after name.
func TestFriendsLimit(t *testing.T) {
	e := newFriendEnv(t)
	e.tw.shared = true
	l := DefaultLimits()
	e.tw.SetLimits(l)
	w, err := NewWallet("http://127.0.0.1:1", map[string]UTXOConfig{}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	e.join(w, "ann")
	for i := 0; i < 30; i++ {
		_, err := w.find("nobody")
		e.refused(err, "Nobody on this server")
	}
	_, err = w.find("nobody")
	e.refused(err, "Too many usernames")
}
