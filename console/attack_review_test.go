//go:build !js

package main

// What the attack review of 2026-12-29 found, one test each. Every test does
// what the attacker would do, and failed before the hole was closed.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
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
	s.w.Base = srv.URL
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
	we := s.w.EVM["eth"]
	s.ok(s.w.EthOpen("eth", basics.Unit/2, true))
	s.mine(1)
	s.ok(s.w.Order("eth", "sell", basics.Unit/10))
	first := we.Vault
	s.ok(s.w.Settle("eth"))
	s.mine(1)

	xe := s.x.EVM["eth"]
	again := xe.Vaults[first.Key()].PQ.Book
	lyingLine(t, s.splitEnv, map[string]func([]byte) any{"/v1/eth/pq/book": func([]byte) any {
		s.x.Mu.Lock()
		defer s.x.Mu.Unlock()
		if xe.PQPending == nil {
			xe.PQPending = map[string][]*rules.PQBook{}
		}
		xe.PQPending[s.w.Account] = []*rules.PQBook{again}
		return talk.EthBookResp{Key: again.Key(), Contract: xe.Q.Contract}
	}})
	s.ok(s.w.EthOpen("eth", basics.Unit/2, true))
	s.mine(1)
	second := we.Vault
	if second == first || len(second.States) == 0 || !bytes.Equal(second.PQ.TheirKey, first.PQ.TheirKey) {
		t.Fatalf("no second vault with the same key of the exchange's: %+v", second)
	}
	if bytes.Equal(second.PQ.Book.Key(), first.PQ.Book.Key()) {
		t.Fatal("both vaults have the same one-time keys of the user's")
	}
	// A wallet from before both still finds the open one's keys.
	s.from2(empty, func(w *wallet.Wallet) { w.AttachEVM("eth", s.ee.Endpoint()) })
	s.w.Tick()
	v := s.w.EVM["eth"].Vault
	if v == nil || v.ID.Cmp(second.ID) != 0 || !bytes.Equal(v.PQ.Book.Key(), second.PQ.Book.Key()) {
		t.Fatalf("not found again: %+v", v)
	}
	s.ok(s.w.Order("eth", "sell", basics.Unit/10))
}

// A vault opened before that was closed has its keys from the old recipe, and
// a wallet from an older copy has to find those as well.
func TestOldBookFoundAgain(t *testing.T) {
	askAtOnce(t)
	s := newSplitEth(t, "eth")
	we := s.w.EVM["eth"]
	var br talk.EthBookResp
	s.ok(s.w.Call("/v1/eth/pq/book", talk.EthBookReq{Account: s.w.Account, Chain: "eth"}, &br))
	var info talk.EthInfoResp
	s.ok(s.w.Call("/v1/eth/info", talk.EthChainReq{Chain: "eth"}, &info))
	mine := rules.PQBookFrom(wallet.OldBookSeed(we.Key, br.Key), 0).Key()
	_, err := we.Q.Send(we.Addr, nodes.ToWei(basics.Unit), nodes.PQOpenCall(info.ExchAddr, we.Delay, mine, br.Key), &talk.TxInfo{Label: "Lock"}, "sent", "refused")
	s.ok(err)
	s.mine(1)
	s.from2(s.copyFile(), func(w *wallet.Wallet) { w.AttachEVM("eth", s.ee.Endpoint()) })
	s.w.Tick()
	s.w.Tick()
	v := s.w.EVM["eth"].Vault
	if v == nil || v.PQ == nil || !bytes.Equal(v.PQ.Book.Key(), mine) {
		t.Fatalf("not found: %+v", v)
	}
	s.ok(s.w.Order("eth", "sell", basics.Unit/10))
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
			id := s.vault().ID
			xv := s.x.Vaults[id]
			signed := func(i int, op talk.GenRec) talk.GenRec {
				g := xv.Def.LoadGen(i, op)
				g.ExitSigX = xv.Def.VaultPath(g).Sign(g.ExitTx, xv.Key)
				g.RefundSigX = xv.Def.RefundPath(g).Sign(g.RefundTx, xv.Key)
				return rules.GenRecOf(g)
			}
			look := func(have, gens int) talk.LookResp {
				r, err := s.x.LookVault(talk.LookReq{Account: s.w.Account, Chain: "btc", VaultID: id, Have: have, Gens: gens})
				s.ok(err)
				return r
			}
			for name, lie := range map[string]func(r *talk.LookResp){
				"its own deposit": func(r *talk.LookResp) {
					g := r.Gens[len(r.Gens)-1]
					g.UserDep, g.ExchDep = 0, g.Amt
					r.Gens[len(r.Gens)-1] = signed(1, g)
				},
				"its own first deposit": func(r *talk.LookResp) {
					if len(r.Gens) == 1 { // (the older copy has that one)
						r.Gens[0].ExitSigX = nil
						return
					}
					g := r.Gens[0]
					g.UserDep, g.ExchDep = 0, g.Amt
					r.Gens[0] = signed(0, g)
				},
				"an output without a balance": func(r *talk.LookResp) {
					op, err := s.eng.Faucet(xv.Def.VaultScript(2), 3*oneCoin)
					s.ok(err)
					r.Gens = append(r.Gens, signed(2, talk.GenRec{Out: op, Amt: 3 * oneCoin, UserDep: oneCoin, ExchDep: 2 * oneCoin}))
				},
				"nothing": func(r *talk.LookResp) {},
			} {
				s.from2(old, nil)
				r := look(0, 1)
				lie(&r)
				err := s.w.TakeOver(s.w.Chains["btc"], s.vault(), r)
				if name == "nothing" {
					s.ok(err)
				} else if v := s.vault(); err == nil || len(v.Gens) != 1 || len(v.States) != 1 {
					t.Errorf("%s, older copy: %v, %d vault outputs", name, err, len(v.Gens))
				}
				s.from2(empty, nil)
				r = look(-1, 0)
				lie(&r)
				if v, err := s.w.VaultFrom(s.w.Chains["btc"], id, r); (err == nil) != (name == "nothing") {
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
				var r talk.OpenKeysReq
				json.Unmarshal(body, &r)
				r.NoDust = false
				k, err := s.x.OpenKeys(r)
				s.ok(err)
				return k
			}})
			s.open()
			s.cashFor(2 * oneCoin)
			s.ok(s.w.Capacity("btc", oneCoin))
			s.mine(1)
			all := s.vault().Latest().ExchSats
			// The exit's and the payout's fees come out of the shares, so what
			// arrives is less than what's left: look at the payment itself.
			for _, left := range []int64{300, 546, 1500, 3000, 0} {
				n := len(s.vault().States)
				err := s.w.Order("btc", "buy", all-left)
				v := s.vault()
				for _, o := range v.Latest().Utx.TxOut {
					if o.Value <= rules.SendDust {
						t.Errorf("%d left: the newest balance can't be published, one of its outputs is %d", left, o.Value)
					}
				}
				if err != nil {
					s.refused(err, "too little for the network to pass on")
					if len(v.States) != n {
						t.Errorf("%d left: refused, and %d states instead of %d", left, len(v.States), n)
					}
					continue
				}
				s.ok(s.w.Order("btc", "sell", all-left))
			}
			if v := s.vault(); len(v.States) < 4 {
				t.Fatalf("nothing could be bought: %d states", len(v.States))
			}
		})
	}
}

// Without the small outputs that speed it up, an exit request could wait for
// days when fees go up, and the exchange can leave them out.
func TestAttackNoAnchors(t *testing.T) {
	s := newSplit(t, "btc")
	lyingLine(t, s, map[string]func([]byte) any{"/v1/open/keys": func(body []byte) any {
		var r talk.OpenKeysReq
		json.Unmarshal(body, &r)
		k, err := s.x.OpenKeys(r)
		s.ok(err)
		k.Anchors = false
		s.x.Vaults[k.VaultID].Def.Anchors = false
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
				e.x.Mu.Lock()
				defer e.x.Mu.Unlock()
				b := e.x.Books[chain]
				for _, o := range b.Orders {
					if o.ID == id {
						b.Legs = append(b.Legs, &exchange.FillLeg{Order: o, Side: o.Side, Price: o.Price, Sats: sats})
					}
				}
			}
			place := func(s wallet.OrderSpec) int {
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
			id := place(wallet.OrderSpec{Price: e.price})
			e.cash(e.bob, basics.OrderCost(lot, e.price)*2)
			_, err := e.bob.PlaceOrder(chain, "buy", e.price, lot/2)
			e.ok(err)
			e.ok(e.alice.CancelOrder(id))
			share -= lot / 2
			same("cancelled after half of it had matched")
			fill(id, lot/2)
			same("the other half, cancelled")

			// Nothing had matched.
			id = place(wallet.OrderSpec{})
			e.ok(e.alice.CancelOrder(id))
			fill(id, lot)
			same("cancelled")

			// The exchange says that all of it had, but only much later.
			id = place(wallet.OrderSpec{})
			e.x.Mu.Lock()
			for _, o := range e.x.Books[chain].Orders {
				if o.ID == id {
					o.Left = 0
				}
			}
			e.x.Mu.Unlock()
			e.ok(e.alice.CancelOrder(id))
			e.alice.Mu.Lock()
			e.alice.Placed[id].Ended -= 2 * 3600
			e.alice.Mu.Unlock()
			fill(id, lot)
			same("cancelled two hours ago")

			// Its time is up, and the exchange doesn't say so.
			id = place(wallet.OrderSpec{Until: time.Now().Unix() + 3600})
			e.alice.Mu.Lock()
			e.alice.Placed[id].Until = time.Now().Unix() - 3
			e.alice.Mu.Unlock()
			e.alice.Tick()
			e.alice.Mu.Lock()
			e.alice.Placed[id].Ended -= 2 * 3600
			e.alice.Mu.Unlock()
			fill(id, lot)
			same("expired two hours ago")

			// Two linked orders: only one of them can ever fill.
			id = place(wallet.OrderSpec{})
			linked := place(wallet.OrderSpec{Link: id})
			fill(id, lot)
			share -= lot
			same("the first of two linked ones")
			fill(linked, lot)
			same("the second of two linked ones")

			// The wallet goes on trading as usual afterwards.
			id = place(wallet.OrderSpec{Price: e.price})
			_, err = e.bob.PlaceOrder(chain, "buy", e.price, lot)
			e.ok(err)
			share -= lot
			same("a new order")
			if o := e.alice.Placed[id]; o.Left != 0 || o.Ended != 0 {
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
	e.ok(e.w.Capacity(third, oneCoin))
	e.ok(e.w.Capacity("btc", oneCoin))
	e.mineAll()
	e.mineAll()
	try := func() map[string]error {
		out := map[string]error{
			"btc sale": e.w.Order("btc", "sell", oneCoin/100),
			"eth sale": e.w.Order(third, "sell", oneCoin/100),
		}
		out["swap"] = e.w.Swap("btc", third, oneCoin/1000)
		out["swap back"] = e.w.Swap(third, "btc", oneCoin/100)
		_, out["first coins"] = e.x.First(talk.FirstReq{Account: "someone", Chain: "ltc", Ref: basics.NewToken()[:24], Sats: 100_000, MaxCents: 1 << 40, Script: e.w.WalletScript("ltc")})
		return out
	}
	at := time.Now()
	set := func() {
		e.x.Mu.Lock()
		defer e.x.Mu.Unlock()
		e.x.Feed.On, e.x.Feed.Live, e.x.Feed.Coins = true, map[string]bool{}, map[string]*exchange.FeedCoin{}
		e.x.CashOf["someone"] = 1_000_000
		for _, id := range []string{"btc", "ltc", third} {
			e.x.Feed.Live[id] = true
			if !at.IsZero() {
				e.x.Feed.Coins[id] = &exchange.FeedCoin{At: at, Source: "Test source"}
			}
		}
	}
	set()
	for what, err := range try() {
		if err != nil {
			t.Errorf("%s with a fresh price: %v", what, err)
		}
	}
	for _, at = range []time.Time{time.Now().Add(-exchange.FeedStale - time.Minute), {}} { // too old; just started
		set()
		cash, btc := e.x.Cash(e.w.Account), e.w.Chains["btc"].Vault.Latest().UserSats
		for what, err := range try() {
			if err == nil {
				t.Errorf("%s with a price from %v", what, at)
			} else {
				e.refused(err, "real-world price")
			}
		}
		if e.x.Cash(e.w.Account) != cash || e.w.Chains["btc"].Vault.Latest().UserSats != btc {
			t.Error("something was traded")
		}
		if i, _ := e.x.FirstInfo(talk.FirstInfoReq{Chain: "ltc"}); i.On {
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
			g.x.Mu.Lock()
			xc := g.x.Chains["btc"]
			_, err := g.x.PayUTXO(xc, nodes.P2wpkh(xc.Key.PubKey().SerializeCompressed()), 100_000, "a test", unnoted)
			last := xc.Coins[len(xc.Coins)-1]
			xc.Coins = []nodes.UTXO{last}
			g.x.Mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			parent := xc.C.Sent[len(xc.C.Sent)-1]
			if last.Op.Hash != parent.TxHash() {
				t.Fatal("that isn't the coin it was to use")
			}
			if comes == "spent elsewhere" {
				g.net.Mine(1)
			}
			g.line.mute = "/v1/capacity/commit"
			if err := g.w.Capacity("btc", 700_000); !wallet.IsUnfinished(err) {
				t.Fatalf("it was to stay unfinished: %v", err)
			}
			v, x := g.mine(), g.theirs()
			c, offer := v.Splices[0], x.Pend
			if comes == "spent elsewhere" { // the coins were in a block, and now something else has spent them
				x.Pend, xc.C.Sent = nil, nil
				g.x.Mu.Lock()
				_, err := g.x.PayUTXO(xc, xc.Pay, 100_000, "a test", unnoted)
				g.x.Mu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
				g.net.Mine(1)
				g.look()
				if len(v.Splices) != 0 {
					t.Error("the wallet still waits for coins that a block has elsewhere")
				}
				if err := g.w.Order("btc", "sell", 1000); err != nil {
					t.Error(err)
				}
				continue
			}
			throwOut(g.net, parent.TxHash())
			g.look()
			if len(v.Splices) != 1 {
				t.Error("the wallet forgot what it had signed")
			}
			if err := g.w.Order("btc", "sell", 1000); !wallet.IsUnfinished(err) {
				t.Errorf("a trade while the exchange can still use the older signatures: %v", err)
			}
			if !pushIn(g.net, parent) {
				t.Fatal("the payment behind it wasn't taken again")
			}
			g.net.Mine(1)
			x.Pend = offer // (whatever the wallet asked it to drop)
			if _, err := g.x.CapacityCommit(talk.CapacityCommitReq{VaultID: v.ID, SpliceSig: c.Sig, ExitSig: c.Gen.ExitSigU, RefundSig: c.Gen.RefundSigU, UserSigE: c.St.UserSigE, SplicePartial: c.Partial}); err != nil {
				t.Fatal(err)
			}
			g.look()
			if v.SpliceTx == nil || v.SpliceTx.TxHash() != c.Tx.TxHash() || len(v.Gens) != 2 {
				t.Error("the wallet didn't notice the coins that came after all")
			}
		}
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
