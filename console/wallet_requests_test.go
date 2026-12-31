//go:build !js

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
	"castlekeep-console/watchtower"
)

// payer pays sam by username and says who it is, the way the page does.
func (e *friendEnv) pay(w *wallet.Wallet, chain string, sats int64, text string, tell bool) wallet.SendQuote {
	e.Helper()
	r := wallet.SendReq{Chain: chain, Address: "sam", Sats: sats, Text: text, Tell: tell}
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
func (e *friendEnv) gotten(w *wallet.Wallet, n int) wallet.HEntry {
	e.Helper()
	var last wallet.HEntry
	e.wait(fmt.Sprintf("payment %d didn't turn up", n), func() bool {
		w.Tick()
		time.Sleep(20 * time.Millisecond)
		w.Mu.Lock()
		defer w.Mu.Unlock()
		k := 0
		for _, h := range w.Hist {
			if h.Kind == "got" {
				last, k = h, k+1
			}
		}
		return k >= n
	})
	return last
}

func notesWaiting(w *wallet.Wallet) int {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	return len(w.Paid.Wait)
}

func quickInbox(t *testing.T) {
	was := wallet.InboxEvery
	wallet.InboxEvery = 0
	t.Cleanup(func() { wallet.InboxEvery = was })
}

// TestWhoPaidBitcoin: a friend sees who paid them and what for, once the
// payment is in a block; nobody can claim somebody else's payment.
func TestWhoPaidBitcoin(t *testing.T) {
	quickInbox(t)
	cfg := nodes.BTCConfig(goBin("btcd"))
	cfg.AddrIndex = true
	s := newSplitOn(t, startOwn(t, cfg), "btc", false)
	e := newFriendEnv(t)
	cfgs, rpc := map[string]nodes.UTXOConfig{"btc": s.eng.Cfg}, map[string]string{"btc": s.eng.RPCAddr()}
	eyes, err := watchtower.NewTower(cfgs, rpc)
	s.ok(err)
	e.tw.Chains = eyes.Chains
	other := func() *wallet.Wallet {
		w, err := wallet.NewWallet(s.w.Base, cfgs, rpc)
		s.ok(err)
		return w
	}
	ann, sam, mal := s.w, other(), other()
	e.join(ann, "Ann")
	e.join(sam, "Sam")
	e.join(mal, "Mallory")
	s.ok(sam.PayByName(true))

	// A payment link's check code has to be sam's.
	r := wallet.SendReq{Chain: "btc", Address: "sam", Sats: basics.Unit / 10, Code: mustCode(mal)}
	e.refused(sendErr(ann.Send(r, false)), "made by another wallet")
	r.Code = strings.ToLower(strings.ReplaceAll(mustCode(sam), "-", ""))
	q, err := ann.Send(r, false)
	s.ok(err)
	if !q.Friend.Match {
		t.Fatalf("%+v", q.Friend)
	}

	q = e.pay(ann, "btc", basics.Unit/10, " Pizza \u202e", true)
	if q.Untold != "" {
		t.Fatal(q.Untold)
	}
	if h := ann.Hist[len(ann.Hist)-1]; h.Kind != "send" || h.Text != "Pizza" || h.Tx != q.Txid || h.Who != "Sam" {
		t.Fatalf("ann's history: %+v", h)
	}
	// It's on the network now: too late for anybody else, and only one counts.
	tell := func(w *wallet.Wallet, tx string) error {
		user, session, url, _, err := w.AcctSession()
		s.ok(err)
		return wallet.BackupCall(url, "/v1/account/paid", talk.AcctPaidReq{User: user, Session: session, To: "sam", Note: talk.PayNote{Chain: "btc", Tx: tx}}, nil)
	}
	e.refused(tell(mal, q.Txid), "on the network already")

	// Until it's in a block, sam only waits.
	e.wait("sam didn't collect the note", func() bool { sam.Tick(); time.Sleep(20 * time.Millisecond); return notesWaiting(sam) == 1 })
	if l := len(sam.Hist); l != 0 {
		t.Fatalf("sam's history before the block: %+v", sam.Hist)
	}
	s.mine(1)
	h := e.gotten(sam, 1)
	if h.Who != "Ann" || h.Sats != basics.Unit/10 || h.Text != "Pizza" || h.Tx != q.Txid || h.Chain != "btc" {
		t.Fatalf("sam's history: %+v", h)
	}
	n := sam.Notices(0)
	if len(n.Notices) == 0 || n.Notices[len(n.Notices)-1].Text != "Ann sent you 0.1 BTC: Pizza" {
		t.Fatalf("sam's messages: %+v", n)
	}

	// Not told: the coins arrive, without a name.
	quiet := e.pay(ann, "btc", basics.Unit/20, "secret", false)
	// Lies: a payment that never comes, one that paid somebody else, and one
	// of sam's own. They're never shown.
	s.ok(tell(mal, strings.Repeat("ab", 32)))
	e.refused(tell(mal, strings.Repeat("ab", 40)), "")
	e.refused(tell(mal, "no\nid"), "isn't a payment")
	s.mine(1)
	e.wait("sam's coins didn't turn up", func() bool {
		sam.Tick()
		time.Sleep(20 * time.Millisecond)
		return sam.Balance("btc") == basics.Unit/10+basics.Unit/20
	})
	e.wait("the lie wasn't collected", func() bool { sam.Tick(); time.Sleep(20 * time.Millisecond); return notesWaiting(sam) == 1 })
	if len(sam.Hist) != 1 {
		t.Fatalf("sam's history: %+v", sam.Hist)
	}
	if sats, over := sam.Arrived("btc", quiet.Txid); sats != basics.Unit/20 || over {
		t.Fatalf("%d %v", sats, over)
	}
	if sats, over := mal.Arrived("btc", quiet.Txid); sats != 0 || !over {
		t.Fatalf("mallory was paid %d %v", sats, over)
	}

	// The notes' place survives a restart, and nothing is shown twice.
	again := other()
	if had, err := again.Load(sam.File); err != nil || !had {
		t.Fatal(had, err)
	}
	if again.Paid.Got != sam.Paid.Got || len(again.Paid.Wait) != 1 {
		t.Fatalf("saved: %d %+v", again.Paid.Got, again.Paid.Wait)
	}
	again.TakeNotes([]talk.PayNote{{ID: 99, From: "Mallory", Chain: "btc", Tx: strings.ToUpper(q.Txid)}})
	if notesWaiting(again) != 1 {
		t.Fatal("a second note about a payment that's in the history was taken")
	}

	// Turned off, nobody is told and what's waiting is gone.
	s.ok(tell(mal, strings.Repeat("cd", 32)))
	s.ok(sam.PayByName(false))
	e.refused(tell(mal, strings.Repeat("ef", 32)), "doesn't take payments by username")
	if l := e.tw.Accounts["sam"].Notes; len(l) != 0 {
		t.Fatalf("left at the watchtower: %+v", l)
	}
}

func mustCode(w *wallet.Wallet) string { return w.Friends().Code }

// TestWhoPaidLimits: an account's notes don't pile up, and one payer's don't
// keep out another's.
func TestWhoPaidLimits(t *testing.T) {
	quickInbox(t)
	e := newFriendEnv(t)
	e.tw.EVM["eth"] = &watchtower.TowerEVM{ID: "eth", C: &nodes.EthEngine{}}
	one := func(name string) *wallet.Wallet {
		w, err := wallet.NewWallet("http://127.0.0.1:1", map[string]nodes.UTXOConfig{}, map[string]string{})
		if err != nil {
			t.Fatal(err)
		}
		e.join(w, name)
		return w
	}
	names := []string{"ann1", "ann2", "ann3", "ann4", "ann5", "ann6"}
	sam, from := one("sam"), []*wallet.Wallet{}
	for _, n := range names {
		from = append(from, one(n))
	}
	k := 0
	tell := func(w *wallet.Wallet) error {
		k++
		user, session, _, _, _ := w.AcctSession()
		_, err := e.tw.AcctPaid(talk.AcctPaidReq{User: user, Session: session, To: "sam", Note: talk.PayNote{From: "Somebody", Chain: "eth", Tx: fmt.Sprintf("0x%064x", k)}})
		return err
	}
	e.refused(tell(from[0]), "doesn't take payments by username")
	e.tw.Accounts["sam"].Card = &talk.PayCard{User: "sam"}
	for i := 0; i < talk.NotesFrom; i++ {
		if err := tell(from[0]); err != nil {
			t.Fatal(err)
		}
	}
	e.refused(tell(from[0]), "hasn't collected")
	for _, w := range from[1:5] {
		for i := 0; i < talk.NotesFrom; i++ {
			if err := tell(w); err != nil {
				t.Fatal(err)
			}
		}
	}
	e.refused(tell(from[5]), "hasn't collected")
	_, err := e.tw.AcctPaid(talk.AcctPaidReq{User: "ann1", Session: "wrong", To: "sam", Note: talk.PayNote{Chain: "eth", Tx: "0x1"}})
	e.refused(err, "isn't signed in")

	user, session, _, _, _ := sam.AcctSession()
	r, err := e.tw.AcctInbox(talk.AcctInboxReq{User: user, Session: session})
	if err != nil || len(r.Notes) != talk.NotesMost || r.Notes[0].From != "ann1" {
		t.Fatalf("%v, %d notes", err, len(r.Notes))
	}
	_, err = e.tw.AcctInbox(talk.AcctInboxReq{User: "sam", Session: "wrong"})
	e.refused(err, "isn't signed in")
	r, err = e.tw.AcctInbox(talk.AcctInboxReq{User: user, Session: session, Got: 40})
	if err != nil || len(r.Notes) != 10 || len(e.tw.Accounts["sam"].Notes) != 10 {
		t.Fatalf("%v, %d notes left", err, len(r.Notes))
	}

	// In the wallet: the newest of each payer, and room for the others.
	var many []talk.PayNote
	for i := 1; i <= 300; i++ {
		many = append(many, talk.PayNote{ID: int64(i), From: "mallory", Chain: "eth", Tx: fmt.Sprintf("0xb%063x", i)})
	}
	for i := 301; i <= 420; i++ {
		many = append(many, talk.PayNote{ID: int64(i), From: fmt.Sprintf("other%d", i%30), Chain: "eth", Tx: fmt.Sprintf("0xb%063x", i)})
	}
	sam.TakeNotes(many[:301])
	if n := notesWaiting(sam); n != talk.NotesFrom+1 || sam.Paid.Wait[0].ID != 291 {
		t.Fatalf("%d waiting, from %d", n, sam.Paid.Wait[0].ID)
	}
	sam.TakeNotes(many)
	if n := notesWaiting(sam); n != wallet.NoteWaitMost || sam.Paid.Wait[n-1].ID != 420 || sam.Paid.Got != 420 {
		t.Fatalf("%d waiting, %d the last", n, sam.Paid.Got)
	}
	// Those that don't come are looked for less and less, and then forgotten.
	sam.LookAtNotes()
	later := 0
	for _, n := range sam.Paid.Wait {
		if !n.Next.IsZero() {
			later++
		}
	}
	if later != wallet.NoteLooks {
		t.Fatalf("looked at %d", later)
	}
}

// TestWhoPaidEVM: the same with ETH.
func TestWhoPaidEthereum(t *testing.T) { whoPaid(t, "eth") }
func TestWhoPaidSolana(t *testing.T)   { whoPaid(t, basics.SolID) }

func whoPaid(t *testing.T, chain string) {
	quickInbox(t)
	s := newSplitEth(t, chain)
	e := newFriendEnv(t)
	ep := s.ee.Endpoint()
	e.tw.AttachEVM(chain, ep)
	e.tw.EVM[chain].Public = true // (so it asks whether a payment is known already)
	sam, err := wallet.NewWallet(s.w.Base, map[string]nodes.UTXOConfig{}, map[string]string{})
	s.ok(err)
	sam.AttachEVM(chain, ep)
	e.join(s.w, "ann")
	e.join(sam, "sam")
	s.ok(sam.PayByName(true))
	q := e.pay(s.w, chain, basics.Unit/4, "Rent 😀", true)
	if (chain == basics.SolID || s.w.EVM[chain].C.SignLocal) != (q.Untold == "") {
		t.Fatalf("told: %q", q.Untold)
	}
	if q.Untold != "" { // the test node signs, so the id is known too late
		e.tw.EVM[chain].Public = false
		s.mine(1)
		q = e.pay(s.w, chain, basics.Unit/4, "Rent 😀", true)
	}
	s.mine(1)
	h := e.gotten(sam, 1)
	if h.Who != "ann" || h.Sats != basics.Unit/4 || h.Text != "Rent 😀" || !strings.EqualFold(h.Tx, q.Txid) || h.Chain != chain {
		t.Fatalf("sam's history: %+v", h)
	}
	if sats, over := s.w.Arrived(chain, q.Txid); sats != 0 || !over {
		t.Fatalf("ann was paid %d %v", sats, over)
	}
	nowhere := "0x" + strings.Repeat("ab", 32)
	if chain == basics.SolID {
		nowhere = strings.Repeat("3", 88)
	}
	if sats, over := s.w.Arrived(chain, nowhere); sats != 0 || over {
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
