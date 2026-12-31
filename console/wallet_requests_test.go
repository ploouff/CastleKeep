//go:build !js

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestShortText(t *testing.T) {
	for in, want := range map[string]string{
		"Pizza": "Pizza", "  two\nlines\t": "two lines", "a\x00b\x1b[31mc": "ab[31mc", "\u202eevil\u2066": "evil",
		"zero\u200bwidth": "zerowidth", "": "", "\xff\xfeok": "ok", "ça fait 😀": "ça fait 😀",
		strings.Repeat("é", 200): strings.Repeat("é", payTextMost),
	} {
		if got := shortText(in, payTextMost); got != want {
			t.Errorf("%q became %q", in, got)
		}
	}
	for a, b := range map[string]bool{"K7QM-2XRD-9TFB": true, "k7qm2xrd9tfb": true, " K7QM 2XRD 9TFB ": true, "K7QM-2XRD-9TFC": false, "": false} {
		if sameCode(a, "K7QM-2XRD-9TFB") != b {
			t.Errorf("code %q", a)
		}
	}
}

// payer pays sam by username and says who it is, the way the page does.
func (e *friendEnv) pay(w *Wallet, chain string, sats int64, text string, tell bool) SendQuote {
	e.Helper()
	r := SendReq{Chain: chain, Address: "sam", Sats: sats, Text: text, Tell: tell}
	q, err := w.Send(r, false)
	if err != nil {
		e.Fatal(err)
	}
	r.Pays = q.Friend.Pays
	if q, err = w.Send(r, true); err != nil {
		e.Fatal(err)
	}
	return q
}

// gotten waits until a wallet has its nth payment from a friend.
func (e *friendEnv) gotten(w *Wallet, n int) hEntry {
	e.Helper()
	var last hEntry
	e.wait(fmt.Sprintf("payment %d didn't turn up", n), func() bool {
		w.Tick()
		time.Sleep(20 * time.Millisecond)
		w.mu.Lock()
		defer w.mu.Unlock()
		k := 0
		for _, h := range w.hist {
			if h.Kind == "got" {
				last, k = h, k+1
			}
		}
		return k >= n
	})
	return last
}

func (w *Wallet) notesWaiting() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.paid.wait)
}

func quickInbox(t *testing.T) {
	was := inboxEvery
	inboxEvery = 0
	t.Cleanup(func() { inboxEvery = was })
}

// TestWhoPaidBitcoin: a friend sees who paid them and what for, once the
// payment is in a block; nobody can claim somebody else's payment.
func TestWhoPaidBitcoin(t *testing.T) {
	quickInbox(t)
	cfg := btcConfig(goBin("btcd"))
	cfg.AddrIndex = true
	s := newSplitOn(t, startOwn(t, cfg), "btc", false)
	e := newFriendEnv(t)
	cfgs, rpc := map[string]UTXOConfig{"btc": s.eng.cfg}, map[string]string{"btc": s.eng.RPCAddr()}
	eyes, err := NewTower(cfgs, rpc)
	s.ok(err)
	e.tw.chains = eyes.chains
	other := func() *Wallet {
		w, err := NewWallet(s.w.base, cfgs, rpc)
		s.ok(err)
		return w
	}
	ann, sam, mal := s.w, other(), other()
	e.join(ann, "Ann")
	e.join(sam, "Sam")
	e.join(mal, "Mallory")
	s.ok(sam.PayByName(true))

	// A payment link's check code has to be sam's.
	r := SendReq{Chain: "btc", Address: "sam", Sats: unit / 10, Code: mustCode(mal)}
	e.refused(sendErr(ann.Send(r, false)), "made by another wallet")
	r.Code = strings.ToLower(strings.ReplaceAll(mustCode(sam), "-", ""))
	q, err := ann.Send(r, false)
	s.ok(err)
	if !q.Friend.Match {
		t.Fatalf("%+v", q.Friend)
	}

	q = e.pay(ann, "btc", unit/10, " Pizza \u202e", true)
	if q.Untold != "" {
		t.Fatal(q.Untold)
	}
	if h := ann.hist[len(ann.hist)-1]; h.Kind != "send" || h.Text != "Pizza" || h.Tx != q.Txid || h.Who != "Sam" {
		t.Fatalf("ann's history: %+v", h)
	}
	// It's on the network now: too late for anybody else, and only one counts.
	tell := func(w *Wallet, tx string) error {
		user, session, url, _, err := w.acctSession()
		s.ok(err)
		return backupCall(url, "/v1/account/paid", AcctPaidReq{User: user, Session: session, To: "sam", Note: PayNote{Chain: "btc", Tx: tx}}, nil)
	}
	e.refused(tell(mal, q.Txid), "on the network already")

	// Until it's in a block, sam only waits.
	e.wait("sam didn't collect the note", func() bool { sam.Tick(); time.Sleep(20 * time.Millisecond); return sam.notesWaiting() == 1 })
	if l := len(sam.hist); l != 0 {
		t.Fatalf("sam's history before the block: %+v", sam.hist)
	}
	s.mine(1)
	h := e.gotten(sam, 1)
	if h.Who != "Ann" || h.Sats != unit/10 || h.Text != "Pizza" || h.Tx != q.Txid || h.Chain != "btc" {
		t.Fatalf("sam's history: %+v", h)
	}
	n := sam.Notices(0)
	if len(n.Notices) == 0 || n.Notices[len(n.Notices)-1].Text != "Ann sent you 0.1 BTC: Pizza" {
		t.Fatalf("sam's messages: %+v", n)
	}

	// Not told: the coins arrive, without a name.
	quiet := e.pay(ann, "btc", unit/20, "secret", false)
	// Lies: a payment that never comes, one that paid somebody else, and one
	// of sam's own. They're never shown.
	s.ok(tell(mal, strings.Repeat("ab", 32)))
	e.refused(tell(mal, strings.Repeat("ab", 40)), "")
	e.refused(tell(mal, "no\nid"), "isn't a payment")
	s.mine(1)
	e.wait("sam's coins didn't turn up", func() bool {
		sam.Tick()
		time.Sleep(20 * time.Millisecond)
		return sam.Balance("btc") == unit/10+unit/20
	})
	e.wait("the lie wasn't collected", func() bool { sam.Tick(); time.Sleep(20 * time.Millisecond); return sam.notesWaiting() == 1 })
	if len(sam.hist) != 1 {
		t.Fatalf("sam's history: %+v", sam.hist)
	}
	if sats, over := sam.arrived("btc", quiet.Txid); sats != unit/20 || over {
		t.Fatalf("%d %v", sats, over)
	}
	if sats, over := mal.arrived("btc", quiet.Txid); sats != 0 || !over {
		t.Fatalf("mallory was paid %d %v", sats, over)
	}

	// The notes' place survives a restart, and nothing is shown twice.
	again := other()
	if had, err := again.Load(sam.file); err != nil || !had {
		t.Fatal(had, err)
	}
	if again.paid.got != sam.paid.got || len(again.paid.wait) != 1 {
		t.Fatalf("saved: %d %+v", again.paid.got, again.paid.wait)
	}
	again.takeNotes([]PayNote{{ID: 99, From: "Mallory", Chain: "btc", Tx: strings.ToUpper(q.Txid)}})
	if again.notesWaiting() != 1 {
		t.Fatal("a second note about a payment that's in the history was taken")
	}

	// Turned off, nobody is told and what's waiting is gone.
	s.ok(tell(mal, strings.Repeat("cd", 32)))
	s.ok(sam.PayByName(false))
	e.refused(tell(mal, strings.Repeat("ef", 32)), "doesn't take payments by username")
	if l := e.tw.accounts["sam"].Notes; len(l) != 0 {
		t.Fatalf("left at the watchtower: %+v", l)
	}
}

func mustCode(w *Wallet) string { return w.Friends().Code }

// TestWhoPaidLimits: an account's notes don't pile up, and one payer's don't
// keep out another's.
func TestWhoPaidLimits(t *testing.T) {
	quickInbox(t)
	e := newFriendEnv(t)
	e.tw.evm["eth"] = &towerEVM{id: "eth", c: &EthEngine{}}
	one := func(name string) *Wallet {
		w, err := NewWallet("http://127.0.0.1:1", map[string]UTXOConfig{}, map[string]string{})
		if err != nil {
			t.Fatal(err)
		}
		e.join(w, name)
		return w
	}
	names := []string{"ann1", "ann2", "ann3", "ann4", "ann5", "ann6"}
	sam, from := one("sam"), []*Wallet{}
	for _, n := range names {
		from = append(from, one(n))
	}
	k := 0
	tell := func(w *Wallet) error {
		k++
		user, session, _, _, _ := w.acctSession()
		_, err := e.tw.acctPaid(AcctPaidReq{User: user, Session: session, To: "sam", Note: PayNote{From: "Somebody", Chain: "eth", Tx: fmt.Sprintf("0x%064x", k)}})
		return err
	}
	e.refused(tell(from[0]), "doesn't take payments by username")
	e.tw.accounts["sam"].Card = &PayCard{User: "sam"}
	for i := 0; i < notesFrom; i++ {
		if err := tell(from[0]); err != nil {
			t.Fatal(err)
		}
	}
	e.refused(tell(from[0]), "hasn't collected")
	for _, w := range from[1:5] {
		for i := 0; i < notesFrom; i++ {
			if err := tell(w); err != nil {
				t.Fatal(err)
			}
		}
	}
	e.refused(tell(from[5]), "hasn't collected")
	_, err := e.tw.acctPaid(AcctPaidReq{User: "ann1", Session: "wrong", To: "sam", Note: PayNote{Chain: "eth", Tx: "0x1"}})
	e.refused(err, "isn't signed in")

	user, session, _, _, _ := sam.acctSession()
	r, err := e.tw.acctInbox(AcctInboxReq{User: user, Session: session})
	if err != nil || len(r.Notes) != notesMost || r.Notes[0].From != "ann1" {
		t.Fatalf("%v, %d notes", err, len(r.Notes))
	}
	_, err = e.tw.acctInbox(AcctInboxReq{User: "sam", Session: "wrong"})
	e.refused(err, "isn't signed in")
	r, err = e.tw.acctInbox(AcctInboxReq{User: user, Session: session, Got: 40})
	if err != nil || len(r.Notes) != 10 || len(e.tw.accounts["sam"].Notes) != 10 {
		t.Fatalf("%v, %d notes left", err, len(r.Notes))
	}

	// In the wallet: the newest of each payer, and room for the others.
	var many []PayNote
	for i := 1; i <= 300; i++ {
		many = append(many, PayNote{ID: int64(i), From: "mallory", Chain: "eth", Tx: fmt.Sprintf("0xb%063x", i)})
	}
	for i := 301; i <= 420; i++ {
		many = append(many, PayNote{ID: int64(i), From: fmt.Sprintf("other%d", i%30), Chain: "eth", Tx: fmt.Sprintf("0xb%063x", i)})
	}
	sam.takeNotes(many[:301])
	if n := sam.notesWaiting(); n != notesFrom+1 || sam.paid.wait[0].ID != 291 {
		t.Fatalf("%d waiting, from %d", n, sam.paid.wait[0].ID)
	}
	sam.takeNotes(many)
	if n := sam.notesWaiting(); n != noteWaitMost || sam.paid.wait[n-1].ID != 420 || sam.paid.got != 420 {
		t.Fatalf("%d waiting, %d the last", n, sam.paid.got)
	}
	// Those that don't come are looked for less and less, and then forgotten.
	sam.lookAtNotes()
	later := 0
	for _, n := range sam.paid.wait {
		if !n.next.IsZero() {
			later++
		}
	}
	if later != noteLooks {
		t.Fatalf("looked at %d", later)
	}
}

// TestWhoPaidEVM: the same with ETH.
func TestWhoPaidEthereum(t *testing.T) { whoPaid(t, "eth") }
func TestWhoPaidSolana(t *testing.T)   { whoPaid(t, solID) }

func whoPaid(t *testing.T, chain string) {
	quickInbox(t)
	s := newSplitEth(t, chain)
	e := newFriendEnv(t)
	ep := s.ee.Endpoint()
	e.tw.AttachEVM(chain, ep)
	e.tw.evm[chain].public = true // (so it asks whether a payment is known already)
	sam, err := NewWallet(s.w.base, map[string]UTXOConfig{}, map[string]string{})
	s.ok(err)
	sam.AttachEVM(chain, ep)
	e.join(s.w, "ann")
	e.join(sam, "sam")
	s.ok(sam.PayByName(true))
	q := e.pay(s.w, chain, unit/4, "Rent 😀", true)
	if (chain == solID || s.w.evm[chain].c.signLocal) != (q.Untold == "") {
		t.Fatalf("told: %q", q.Untold)
	}
	if q.Untold != "" { // the test node signs, so the id is known too late
		e.tw.evm[chain].public = false
		s.mine(1)
		q = e.pay(s.w, chain, unit/4, "Rent 😀", true)
	}
	s.mine(1)
	h := e.gotten(sam, 1)
	if h.Who != "ann" || h.Sats != unit/4 || h.Text != "Rent 😀" || !strings.EqualFold(h.Tx, q.Txid) || h.Chain != chain {
		t.Fatalf("sam's history: %+v", h)
	}
	if sats, over := s.w.arrived(chain, q.Txid); sats != 0 || !over {
		t.Fatalf("ann was paid %d %v", sats, over)
	}
	nowhere := "0x" + strings.Repeat("ab", 32)
	if chain == solID {
		nowhere = strings.Repeat("3", 88)
	}
	if sats, over := s.w.arrived(chain, nowhere); sats != 0 || over {
		t.Fatalf("a payment that isn't there: %d %v", sats, over)
	}
}

// TestPayLinkRead runs what reads a payment link, on the page and in the
// extension's small window, in Node: both take the same links.
func TestPayLinkRead(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node isn't installed")
	}
	cut := func(file, from, to string) string {
		page, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		_, code, ok := strings.Cut(string(page), from)
		code, _, ok2 := strings.Cut(code, to)
		if !ok || !ok2 {
			t.Fatalf("%s reads no payment links", file)
		}
		return code
	}
	cmd := exec.Command(node, "-e", "const a = t => {"+cut("web/index.html", "window.ckPayLink = t => {", "\n};")+"\n}, b = t => {"+cut("web/extension-small.js", "function payLink(t) {", "\n  }")+`
};
const long = "x".repeat(300), asks = [
  ["#/pay?to=plouf&coin=eth&amount=0.01&for=Pizza+%26+drinks&code=K7QM-2XRD-9TFB", {to: "plouf", coin: "eth", amount: "0.01", text: "Pizza & drinks", code: "K7QM-2XRD-9TFB"}],
  ["Look: https://castlekeep.duckdns.org/#/pay?to=0x12&coin=usdbase ok?", {to: "0x12", coin: "usdbase", amount: "", text: "", code: ""}],
  ["#/pay?to=a&coin=btc&amount=-1", {to: "a", coin: "btc", amount: "", text: "", code: ""}],
  ["#/pay?to=a&coin=btc&amount=1e9", {to: "a", coin: "btc", amount: "", text: "", code: ""}],
  ["#/pay?to=a&coin=btc&amount=0.000", {to: "a", coin: "btc", amount: "", text: "", code: ""}],
  ["#/pay?to=" + long + "&coin=btc&for=" + long, {to: long.slice(0, 100), coin: "btc", amount: "", text: long.slice(0, 80), code: ""}],
  ["#/pay?coin=btc&amount=1", null], ["#/pay?to=a&amount=1", null], ["#/pay?to=a&coin=%3Cb%3E", null], ["#/pay", null], ["#/wallet", null], ["", null], ["plouf", null],
];
for (const [text, want] of asks) for (const f of [a, b]) if (JSON.stringify(f(text)) !== JSON.stringify(want)) { console.log(text.slice(0, 80), JSON.stringify(f(text))); process.exitCode = 1; }`)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
