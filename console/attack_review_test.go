//go:build !js

package main

// What the attack review of 2026-12-29 found, one test each. Every test does
// what the attacker would do, and failed before the hole was closed.

import (
	"bytes"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// lyingLine is a connection to the exchange that answers some questions
// itself, as a crooked exchange could.
func lyingLine(t *testing.T, s *splitEnv, answers map[string]func(body []byte) any) {
	inner := s.x.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f := answers[r.URL.Path]; f != nil {
			if v := f(readBody(r)); v != nil {
				json.NewEncoder(w).Encode(v)
				return
			}
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	s.w.base = srv.URL
}

// readBody reads a request's body and puts it back.
func readBody(r *http.Request) []byte {
	var b bytes.Buffer
	b.ReadFrom(r.Body)
	r.Body = http.NoBody
	r.Body = nopCloser{bytes.NewReader(b.Bytes())}
	return b.Bytes()
}

type nopCloser struct{ *bytes.Reader }

func (nopCloser) Close() error { return nil }

// A one-time key that signs two different messages gives itself away. The
// wallet's keys for a vault followed from the exchange's key for it, so an
// exchange that used its own key twice got two vaults with the same keys of
// the user's.
func TestAttackSameBook(t *testing.T) {
	askAtOnce(t)
	s := newSplitEth(t, "eth")
	empty := s.copyFile()
	we := s.w.evm["eth"]
	s.ok(s.w.EthOpen("eth", unit/2, true))
	s.mine(1)
	s.ok(s.w.EthOrder("eth", "sell", unit/10))
	first := we.vault
	s.ok(s.w.EthSettle("eth"))
	s.mine(1)

	xe := s.x.evm["eth"]
	again := xe.vaults[first.key()].pq.book
	lyingLine(t, s.splitEnv, map[string]func([]byte) any{"/v1/eth/pq/book": func([]byte) any {
		s.x.mu.Lock()
		defer s.x.mu.Unlock()
		if xe.pqPending == nil {
			xe.pqPending = map[string][]*pqBook{}
		}
		xe.pqPending[s.w.Account] = []*pqBook{again}
		return EthBookResp{again.Key(), xe.q.contract}
	}})
	s.ok(s.w.EthOpen("eth", unit/2, true))
	s.mine(1)
	second := we.vault
	if second == first || len(second.states) == 0 || !bytes.Equal(second.pq.theirKey, first.pq.theirKey) {
		t.Fatalf("no second vault with the same key of the exchange's: %+v", second)
	}
	if bytes.Equal(second.pq.book.Key(), first.pq.book.Key()) {
		t.Fatal("both vaults have the same one-time keys of the user's")
	}
	// A wallet from before both still finds the open one's keys.
	s.from2(empty, func(w *Wallet) { w.AttachEVM("eth", s.ee.Endpoint()) })
	s.w.Tick()
	v := s.w.evm["eth"].vault
	if v == nil || v.id.Cmp(second.id) != 0 || !bytes.Equal(v.pq.book.Key(), second.pq.book.Key()) {
		t.Fatalf("not found again: %+v", v)
	}
	s.ok(s.w.EthOrder("eth", "sell", unit/10))
}

// A vault opened before that was closed has its keys from the old recipe, and
// a wallet from an older copy has to find those as well.
func TestOldBookFoundAgain(t *testing.T) {
	askAtOnce(t)
	s := newSplitEth(t, "eth")
	we := s.w.evm["eth"]
	var br EthBookResp
	s.ok(s.w.call("/v1/eth/pq/book", EthBookReq{s.w.Account, "eth"}, &br))
	var info EthInfoResp
	s.ok(s.w.call("/v1/eth/info", EthChainReq{"eth"}, &info))
	mine := pqBookFrom(oldBookSeed(we.key, br.Key), 0).Key()
	_, err := we.q.send(we.addr, toWei(unit), pqOpenCall(info.ExchAddr, we.delay, mine, br.Key), &TxInfo{Label: "Lock"}, "sent", "refused")
	s.ok(err)
	s.mine(1)
	s.from2(s.copyFile(), func(w *Wallet) { w.AttachEVM("eth", s.ee.Endpoint()) })
	s.w.Tick()
	s.w.Tick()
	v := s.w.evm["eth"].vault
	if v == nil || v.pq == nil || !bytes.Equal(v.pq.book.Key(), mine) {
		t.Fatalf("not found: %+v", v)
	}
	s.ok(s.w.EthOrder("eth", "sell", unit/10))
}

// The number in the recipe goes up with every vault, also when the node says
// it doesn't, or other people's deposits come in between.
func TestBookNumbers(t *testing.T) {
	we := &wEth{}
	last := int64(0)
	for _, next := range []int64{5, 5, 5, 3, 0, 9, 9, 4} {
		n, err := we.bookNumber(big.NewInt(next))
		if err != nil || n <= last || n < next {
			t.Fatalf("next vault %d: number %d after %d (%v)", next, n, last, err)
		}
		we.books, last = n, n
	}
	if _, err := we.bookNumber(new(big.Int).Lsh(big.NewInt(1), 200)); err == nil {
		t.Fatal("took a number that can't be")
	}
	for _, off := range []int64{0, -1, 3, -booksOff, booksOff} {
		found := false
		for _, n := range booksNear(big.NewInt(20)) {
			found = found || n == 20+off
		}
		if !found {
			t.Errorf("%d away isn't tried", off)
		}
	}
}

// A wallet opened from an older copy asks the exchange what it missed. The
// exchange could add a vault output that has no balance of the user's on it,
// or say that the deposit was its own: exit requests and new trades would then
// have been about that output, and the pay-back would have gone to it.
func TestAttackMadeUpDeposit(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		hidden := hidden
		t.Run(map[bool]string{false: "Taproot", true: "Hidden"}[hidden], func(t *testing.T) {
			askAtOnce(t)
			s := newSplitKind(t, "btc", hidden)
			empty := s.copyFile()
			s.open()
			old := s.copyFile()
			s.cashFor(2 * oneCoin)
			s.ok(s.w.Capacity("btc", oneCoin))
			s.mine(1)
			s.ok(s.w.Order("btc", "buy", oneCoin/2))
			id := s.vault().id
			xv := s.x.vaults[id]
			signed := func(i int, op genRec) genRec {
				g := xv.def.loadGen(i, op)
				g.exitSigX = xv.def.vaultPath(g).sign(g.exitTx, xv.key)
				g.refundSigX = xv.def.refundPath(g).sign(g.refundTx, xv.key)
				return genRecOf(g)
			}
			look := func(have, gens int) LookResp {
				r, err := s.x.lookVault(LookReq{Account: s.w.Account, Chain: "btc", VaultID: id, Have: have, Gens: gens})
				s.ok(err)
				return r
			}
			for name, lie := range map[string]func(r *LookResp){
				"its own deposit": func(r *LookResp) {
					g := r.Gens[len(r.Gens)-1]
					g.UserDep, g.ExchDep = 0, g.Amt
					r.Gens[len(r.Gens)-1] = signed(1, g)
				},
				"its own first deposit": func(r *LookResp) {
					if len(r.Gens) == 1 { // (the older copy has that one)
						r.Gens[0].ExitSigX = nil
						return
					}
					g := r.Gens[0]
					g.UserDep, g.ExchDep = 0, g.Amt
					r.Gens[0] = signed(0, g)
				},
				"an output without a balance": func(r *LookResp) {
					op, err := s.eng.Faucet(xv.def.vaultScript(2), 3*oneCoin)
					s.ok(err)
					r.Gens = append(r.Gens, signed(2, genRec{Out: op, Amt: 3 * oneCoin, UserDep: oneCoin, ExchDep: 2 * oneCoin}))
				},
				"nothing": func(r *LookResp) {},
			} {
				s.from2(old, nil)
				r := look(0, 1)
				lie(&r)
				err := s.w.takeOver(s.w.chains["btc"], s.vault(), r)
				if name == "nothing" {
					s.ok(err)
				} else if v := s.vault(); err == nil || len(v.gens) != 1 || len(v.states) != 1 {
					t.Errorf("%s, older copy: %v, %d vault outputs", name, err, len(v.gens))
				}
				s.from2(empty, nil)
				r = look(-1, 0)
				lie(&r)
				if v, err := s.w.vaultFrom(s.w.chains["btc"], id, r); (err == nil) != (name == "nothing") {
					t.Errorf("%s, copy without the vault: %+v, %v", name, v, err)
				} else {
					t.Logf("%s: %v", name, err)
				}
			}
		})
	}
}

// The network doesn't pass on a payment with a tiny output. An exchange that
// left itself a few hundred sats, by saying that it's too old to know better,
// made the user's copy of the newest balance worthless: the user could only
// have got the deposit back, without what they bought.
func TestAttackTinyShare(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		hidden := hidden
		t.Run(map[bool]string{false: "Taproot", true: "Hidden"}[hidden], func(t *testing.T) {
			s := newSplitKind(t, "btc", hidden)
			lyingLine(t, s, map[string]func([]byte) any{"/v1/open/keys": func(body []byte) any {
				var r OpenKeysReq
				json.Unmarshal(body, &r)
				r.NoDust = false
				k, err := s.x.openKeys(r)
				s.ok(err)
				return k
			}})
			s.open()
			s.cashFor(2 * oneCoin)
			s.ok(s.w.Capacity("btc", oneCoin))
			s.mine(1)
			all := s.vault().latest().ExchSats
			// The exit's and the payout's fees come out of the shares, so what
			// arrives is less than what's left: look at the payment itself.
			for _, left := range []int64{300, 546, 1500, 3000, 0} {
				n := len(s.vault().states)
				err := s.w.Order("btc", "buy", all-left)
				v := s.vault()
				for _, o := range v.latest().utx.TxOut {
					if o.Value <= sendDust {
						t.Errorf("%d left: the newest balance can't be published, one of its outputs is %d", left, o.Value)
					}
				}
				if err != nil {
					s.refused(err, "too little for the network to pass on")
					if len(v.states) != n {
						t.Errorf("%d left: refused, and %d states instead of %d", left, len(v.states), n)
					}
					continue
				}
				s.ok(s.w.Order("btc", "sell", all-left))
			}
			if v := s.vault(); len(v.states) < 4 {
				t.Fatalf("nothing could be bought: %d states", len(v.states))
			}
		})
	}
}

// Without the small outputs that speed it up, an exit request could wait for
// days when fees go up, and the exchange can leave them out.
func TestAttackNoAnchors(t *testing.T) {
	s := newSplit(t, "btc")
	lyingLine(t, s, map[string]func([]byte) any{"/v1/open/keys": func(body []byte) any {
		var r OpenKeysReq
		json.Unmarshal(body, &r)
		k, err := s.x.openKeys(r)
		s.ok(err)
		k.Anchors = false
		s.x.vaults[k.VaultID].def.anchors = false
		return k
	}})
	before := s.w.Balance("btc")
	s.refused(s.lock(oneCoin), "couldn't be sped up")
	if s.vault() != nil || s.w.Balance("btc") != before {
		t.Fatal("something was locked")
	}
}

// A wallet went on signing fills of a limit order after the user had cancelled
// it, because a fill can have matched just before. So the exchange could come
// back days later, when the price had gone well past the order's, and fill it.
func TestAttackCancelledOrder(t *testing.T) {
	for _, chain := range []string{"btc", "eth"} {
		chain := chain
		t.Run(chain, func(t *testing.T) {
			e := newBookEnv(t, chain)
			e.open(e.alice)
			e.open(e.bob)
			e.mine()
			e.capacity(e.bob)
			e.mine()
			e.mine()
			const lot = 10_000_000
			share := int64(oneCoin)
			above := e.price + e.price/10
			// fill is the exchange filling part of an order by itself.
			fill := func(id int, sats int64) {
				e.x.mu.Lock()
				defer e.x.mu.Unlock()
				b := e.x.books[chain]
				for _, o := range b.orders {
					if o.id == id {
						b.legs = append(b.legs, &fillLeg{order: o, side: o.side, price: o.price, sats: sats})
					}
				}
			}
			place := func(s OrderSpec) int {
				t.Helper()
				s.Side, s.Sats = "sell", lot
				if s.Price == 0 {
					s.Price = above
				}
				id, err := e.alice.Place(chain, s)
				e.ok(err)
				return id
			}
			same := func(what string) {
				t.Helper()
				e.alice.Tick()
				e.alice.Tick()
				if t.Failed() {
					return
				}
				e.expectShare("Alice, "+what, e.alice, share)
			}

			// What had matched when it was cancelled is still signed, and no more.
			id := place(OrderSpec{Price: e.price})
			e.cash(e.bob, orderCost(lot, e.price)*2)
			_, err := e.bob.PlaceOrder(chain, "buy", e.price, lot/2)
			e.ok(err)
			e.ok(e.alice.CancelOrder(id))
			share -= lot / 2
			same("cancelled after half of it had matched")
			fill(id, lot/2)
			same("the other half, cancelled")

			// Nothing had matched.
			id = place(OrderSpec{})
			e.ok(e.alice.CancelOrder(id))
			fill(id, lot)
			same("cancelled")

			// The exchange says that all of it had, but only much later.
			id = place(OrderSpec{})
			e.x.mu.Lock()
			for _, o := range e.x.books[chain].orders {
				if o.id == id {
					o.left = 0
				}
			}
			e.x.mu.Unlock()
			e.ok(e.alice.CancelOrder(id))
			e.alice.mu.Lock()
			e.alice.orders[id].Ended -= 2 * 3600
			e.alice.mu.Unlock()
			fill(id, lot)
			same("cancelled two hours ago")

			// Its time is up, and the exchange doesn't say so.
			id = place(OrderSpec{Until: time.Now().Unix() + 3600})
			e.alice.mu.Lock()
			e.alice.orders[id].Until = time.Now().Unix() - 3
			e.alice.mu.Unlock()
			e.alice.Tick()
			e.alice.mu.Lock()
			e.alice.orders[id].Ended -= 2 * 3600
			e.alice.mu.Unlock()
			fill(id, lot)
			same("expired two hours ago")

			// Two linked orders: only one of them can ever fill.
			id = place(OrderSpec{})
			linked := place(OrderSpec{Link: id})
			fill(id, lot)
			share -= lot
			same("the first of two linked ones")
			fill(linked, lot)
			same("the second of two linked ones")

			// The wallet goes on trading as usual afterwards.
			id = place(OrderSpec{Price: e.price})
			_, err = e.bob.PlaceOrder(chain, "buy", e.price, lot)
			e.ok(err)
			share -= lot
			same("a new order")
			if o := e.alice.orders[id]; o.Left != 0 || o.Ended != 0 {
				t.Fatalf("%+v", o)
			}
		})
	}
}

// When the price sources stop answering, or right after the exchange starts,
// its price is an old one. It took its own quotes down then, but "Trade now",
// swaps and first coins went on at that price, for anyone who knew the real one.
func TestAttackOldPrice(t *testing.T) {
	e := newSplitAll(t)
	e.ok(e.w.Open("btc", oneCoin))
	e.ok(e.w.EthOpen(third, oneCoin, false))
	e.mineAll()
	e.ok(e.w.EthCapacity(third, oneCoin))
	e.ok(e.w.Capacity("btc", oneCoin))
	e.mineAll()
	e.mineAll()
	try := func() map[string]error {
		out := map[string]error{
			"btc sale": e.w.Order("btc", "sell", oneCoin/100),
			"eth sale": e.w.EthOrder(third, "sell", oneCoin/100),
		}
		out["swap"] = e.w.Swap("btc", third, oneCoin/1000)
		out["swap back"] = e.w.Swap(third, "btc", oneCoin/100)
		_, out["first coins"] = e.x.first(FirstReq{Account: "someone", Chain: "ltc", Ref: newToken()[:24], Sats: 100_000, MaxCents: 1 << 40, Script: e.w.WalletScript("ltc")})
		return out
	}
	at := time.Now()
	set := func() {
		e.x.mu.Lock()
		defer e.x.mu.Unlock()
		e.x.feed.On, e.x.feed.live, e.x.feed.coins = true, map[string]bool{}, map[string]*feedCoin{}
		e.x.cash["someone"] = 1_000_000
		for _, id := range []string{"btc", "ltc", third} {
			e.x.feed.live[id] = true
			if !at.IsZero() {
				e.x.feed.coins[id] = &feedCoin{at: at, source: "Test source"}
			}
		}
	}
	set()
	for what, err := range try() {
		if err != nil {
			t.Errorf("%s with a fresh price: %v", what, err)
		}
	}
	for _, at = range []time.Time{time.Now().Add(-feedStale - time.Minute), {}} { // too old; just started
		set()
		cash, btc := e.x.Cash(e.w.Account), e.w.chains["btc"].vault.latest().UserSats
		for what, err := range try() {
			if err == nil {
				t.Errorf("%s with a price from %v", what, at)
			} else {
				e.refused(err, "real-world price")
			}
		}
		if e.x.Cash(e.w.Account) != cash || e.w.chains["btc"].vault.latest().UserSats != btc {
			t.Error("something was traded")
		}
		if i, _ := e.x.firstInfo(FirstInfoReq{"ltc"}); i.On {
			t.Error("first coins are still on offer")
		}
	}
	at = time.Now()
	set()
	for what, err := range try() {
		if err != nil {
			t.Errorf("%s once the price is back: %v", what, err)
		}
	}
}

// The exchange offers to add coins that aren't in a block yet, gets the
// wallet's signatures, and says nothing more. Then the payment behind those
// coins drops out of the node's list. The wallet took that for "these coins
// were spent elsewhere" and forgot what it had signed: it went on trading, and
// the exchange could still have both payments mined, with the balance of then.
func TestAttackForgottenSplice(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		for _, comes := range []string{"mined later", "spent elsewhere"} {
			g := quietGame(t, 'x', hidden)
			g.mustOrder(t, "sell", 600_000)
			g.x.mu.Lock()
			xc := g.x.chains["btc"]
			_, err := g.x.payUTXO(xc, p2wpkh(xc.key.PubKey().SerializeCompressed()), 100_000, "a test", unnoted)
			last := xc.coins[len(xc.coins)-1]
			xc.coins = []utxo{last}
			g.x.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			parent := xc.c.sent[len(xc.c.sent)-1]
			if last.op.Hash != parent.TxHash() {
				t.Fatal("that isn't the coin it was to use")
			}
			if comes == "spent elsewhere" {
				g.net.mine(1)
			}
			g.line.mute = "/v1/capacity/commit"
			if err := g.w.Capacity("btc", 700_000); !isUnfinished(err) {
				t.Fatalf("it was to stay unfinished: %v", err)
			}
			v, x := g.mine(), g.theirs()
			c, offer := v.splices[0], x.pend
			if comes == "spent elsewhere" { // the coins were in a block, and now something else has spent them
				x.pend, xc.c.sent = nil, nil
				g.x.mu.Lock()
				_, err := g.x.payUTXO(xc, xc.pay, 100_000, "a test", unnoted)
				g.x.mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
				g.net.mine(1)
				g.look()
				if len(v.splices) != 0 {
					t.Error("the wallet still waits for coins that a block has elsewhere")
				}
				if err := g.w.Order("btc", "sell", 1000); err != nil {
					t.Error(err)
				}
				continue
			}
			g.net.throwOut(parent.TxHash())
			g.look()
			if len(v.splices) != 1 {
				t.Error("the wallet forgot what it had signed")
			}
			if err := g.w.Order("btc", "sell", 1000); !isUnfinished(err) {
				t.Errorf("a trade while the exchange can still use the older signatures: %v", err)
			}
			if !g.net.pushIn(parent) {
				t.Fatal("the payment behind it wasn't taken again")
			}
			g.net.mine(1)
			x.pend = offer // (whatever the wallet asked it to drop)
			if _, err := g.x.capacityCommit(CapacityCommitReq{VaultID: v.id, SpliceSig: c.sig, ExitSig: c.gen.exitSigU, RefundSig: c.gen.refundSigU, UserSigE: c.st.userSigE, SplicePartial: c.partial}); err != nil {
				t.Fatal(err)
			}
			g.look()
			if v.spliceTx == nil || v.spliceTx.TxHash() != c.tx.TxHash() || len(v.gens) != 2 {
				t.Error("the wallet didn't notice the coins that came after all")
			}
		}
	}
}

// Anyone who knew a username could ask the watchtower which device it's signed
// in on, and since when: a made-up session was answered like the real one that
// had just been signed out.
func TestAttackWhereSignedIn(t *testing.T) {
	tw, err := NewTower(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := func(c string) string { return strings.Repeat(c, 64) }
	r := AcctNewReq{User: "Sam", Auth: h("a"), Rec: h("b"), WrapP: make([]byte, 60), WrapR: make([]byte, 60), Backup: h("c"), Data: []byte("x"), Nonce: make([]byte, 5000), Device: "Desk"}
	if _, err := tw.acctNew("", r); err == nil {
		t.Error("a nonce of 5,000 bytes was kept")
	}
	r.Nonce = r.Nonce[:12]
	first, err := tw.acctNew("", r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tw.backupPut("", BackupPutReq{ID: h("c"), Token: first.Session, Seq: 2, Nonce: make([]byte, 5000), Data: []byte("x")}); err == nil {
		t.Error("a nonce of 5,000 bytes was kept with a copy")
	}
	if _, err := tw.backupPut("", BackupPutReq{ID: h("c"), Token: first.Session, Seq: 2, Nonce: r.Nonce, Run: strings.Repeat("r", 5000), Data: []byte("x")}); err == nil {
		t.Error("a name of 5,000 bytes was kept with a copy")
	}
	second, err := tw.acctSignIn(AcctSignInReq{User: "sam", Auth: h("a"), Device: "Phone"})
	if err != nil {
		t.Fatal(err)
	}
	ask := func(session string) string {
		var out []string
		s, err := tw.acctSession(AcctSessionReq{"sam", session})
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, s.Elsewhere, s.Since)
		_, e1 := tw.acctChange(AcctChangeReq{User: "sam", Session: session})
		_, e2 := tw.acctDelete(AcctDeleteReq{User: "sam", Session: session})
		_, e3 := tw.acctTwoStep(AcctTwoStepReq{User: "sam", Session: session})
		_, e4 := tw.acctCard(AcctCardReq{User: "sam", Session: session})
		_, e5 := tw.acctFind(AcctFindReq{User: "sam", Session: session})
		_, e6 := tw.acctInbox(AcctInboxReq{User: "sam", Session: session})
		_, e7 := tw.backupGet(BackupGetReq{h("c"), session})
		for _, err := range []error{e1, e2, e3, e4, e5, e6, e7} {
			if err == nil {
				t.Fatal("it was let in")
			}
			out = append(out, err.Error())
		}
		return strings.Join(out, "|")
	}
	stranger := ask(h("d"))
	if strings.Contains(stranger, "Phone") || strings.Contains(stranger, "UTC") {
		t.Errorf("a stranger hears where Sam is signed in: %s", stranger)
	}
	if n := strings.Count(ask(first.Session), "Phone"); n != 8 {
		t.Errorf("Sam's first device hears it %d times of 8: %s", n, ask(first.Session))
	}
	// Signed out: a stranger can't tell that either.
	if _, err := tw.acctSignOut(AcctSignOutReq{"sam", second.Session}); err != nil {
		t.Fatal(err)
	}
	if now := ask(h("d")); now != stranger {
		t.Errorf("a stranger hears that Sam signed out: %s", now)
	}
	if s := ask(second.Session); !strings.Contains(s, "You signed out of Sam") {
		t.Errorf("the device that signed out hears: %s", s)
	}
	// Only the last few are remembered, and the watchtower's file keeps them.
	for i := 0; i < 20; i++ {
		if _, err := tw.acctSignIn(AcctSignInReq{User: "sam", Auth: h("a"), Device: "Tablet"}); err != nil {
			t.Fatal(err)
		}
	}
	if s := ask(first.Session); strings.Contains(s, "Tablet") {
		t.Errorf("still remembered after 20 more: %s", s)
	}
}

// A friend's note, or an exchange's name, that starts with = is a formula to
// the spreadsheet that opens the downloaded history.
func TestHistoryFile(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node isn't installed")
	}
	page, _ := webFS.ReadFile("web/index.html")
	_, code, ok := strings.Cut(string(page), "// csv:start")
	code, _, ok2 := strings.Cut(code, "// csv:end")
	if !ok || !ok2 {
		t.Fatal("the page has no function for a cell")
	}
	_, code, _ = strings.Cut(code, "\n")
	in := []any{`=HYPERLINK("http://x","y")`, "+1", "@SUM(1)", "-2+3", " =1", "\t=1", "-12.50", "0.00100000", -3, "for lunch, thanks", "a\r=1", "a\"b", ""}
	want := []string{`"'=HYPERLINK(""http://x"",""y"")"`, "'+1", "'@SUM(1)", "'-2+3", "' =1", "'\t=1", "-12.50", "0.00100000", "-3", `"for lunch, thanks"`, "\"a\r=1\"", `"a""b"`, ""}
	asked, _ := json.Marshal(in)
	out, err := exec.Command(node, "-e", code+"console.log(JSON.stringify("+string(asked)+".map(csvCell)))").CombinedOutput()
	var got []string
	if err != nil || json.Unmarshal(out, &got) != nil || len(got) != len(want) {
		t.Fatalf("%v: %s", err, out)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%q became %q, want %q", in[i], got[i], want[i])
		}
	}
}
