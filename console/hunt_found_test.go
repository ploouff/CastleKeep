//go:build !js

package main

// Bugs the robot (hunt_test.go) found, each with a test of its own: what a
// program that stops in the middle of sending something still knows, coins
// that are promised twice, orders of a vault that's gone, and coins the
// exchange forgot.

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/demo"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/store"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
	"castlekeep-console/watchtower"

	"github.com/btcsuite/btcd/btcec/v2"
)

// asSent runs f, which sends something, and returns the wallet's file as it
// was when that left: what's there if the program stops right then.
func (s *splitEnv) asSent(f func() error) []byte {
	s.t.Helper()
	file := filepath.Join(s.t.TempDir(), "wallet.json")
	s.w.SaveTo(file)
	var data []byte
	if s.eng != nil {
		pool := func() int { ids, _ := s.eng.RPC.GetRawMempool(); return len(ids) }
		n, was := pool(), store.WriteStored
		store.WriteStored = func(path string, b []byte) error {
			if path == file && pool() == n {
				data = append([]byte(nil), b...)
			}
			return was(path, b)
		}
		defer func() { store.WriteStored = was }()
	} else {
		nodes.RPCClient.Transport = onSend(func(r *http.Request) (*http.Response, error) {
			data, _ = os.ReadFile(file)
			return http.DefaultTransport.RoundTrip(r)
		})
		defer func() { nodes.RPCClient.Transport = nil }()
	}
	s.ok(f())
	if data == nil {
		s.t.Fatal("nothing was saved before it was sent")
	}
	return data
}

// onSend stands between a program and an EVM node, for signed transactions.
type onSend func(r *http.Request) (*http.Response, error)

func (f onSend) RoundTrip(r *http.Request) (*http.Response, error) {
	b, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(b))
	if bytes.Contains(b, []byte("eth_sendRawTransaction")) {
		return f(r)
	}
	return http.DefaultTransport.RoundTrip(r)
}

// onCall is the same for every call.
type onCall func(r *http.Request) (*http.Response, error)

func (f onCall) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// from starts the wallet again from data.
func (s *splitEnv) from2(data []byte, attach func(w *wallet.Wallet)) {
	s.t.Helper()
	file := filepath.Join(s.t.TempDir(), "wallet.json")
	s.ok(os.WriteFile(file, data, 0o600))
	cfgs, rpc := map[string]nodes.UTXOConfig{}, map[string]string{}
	if s.eng != nil {
		cfgs[s.chain], rpc[s.chain] = s.eng.Cfg, s.eng.RPCAddr()
	}
	w, err := wallet.NewWallet(s.w.Base, cfgs, rpc)
	s.ok(err)
	if attach != nil {
		attach(w)
	}
	_, err = w.Load(file)
	s.ok(err)
	s.w = w
}

// TestStoppedWhileSending: a wallet that stops right after sending something
// still knows about it.
func TestStoppedWhileSending(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		name := map[bool]string{false: "Bitcoin", true: "BitcoinHidden"}[hidden]
		t.Run(name, func(t *testing.T) {
			s := newSplitKind(t, "btc", hidden)
			to := nodes.Address(s.x.WalletScript("btc"), &s.eng.Cfg.Params)

			// A payment: the change is still there.
			s.from2(s.asSent(func() error {
				_, err := s.w.Send(wallet.SendReq{Chain: "btc", Address: to, Sats: basics.Unit / 10}, true)
				return err
			}), nil)
			s.mine(1)
			s.balance("after a payment", -basics.Unit/10, 5000)
			if h := s.w.Hist; len(h) != 1 || h[0].Kind != "send" {
				t.Fatalf("history: %+v", h)
			}

			// A deposit: its coins aren't used for anything else, also before the
			// wallet has looked at the chain.
			had := s.w.Balance("btc")
			s.from2(s.asSent(func() error { return s.lock(oneCoin) }), nil)
			if got := s.w.Balance("btc"); got > had-oneCoin {
				t.Fatalf("%d of %d are free with a deposit on its way", got, had)
			}
			s.mine(1)

			// A settlement: the vault is closed.
			s.from2(s.asSent(func() error { return s.w.Settle("btc") }), nil)
			s.mine(1)
			if closed := vaultClosed(s.w, "btc"); closed != "settled" {
				t.Fatalf("after settling, the vault is %q", closed)
			}
			s.balance("after settling", -basics.Unit/10, 10000)

			// Taking the deposit back after an exit.
			s.open()
			s.ok(setMode(s.x, "btc", "offline"))
			s.ok(s.w.Exit("btc"))
			s.ok(s.eng.Mine(1))
			s.ok(s.eng.Mine(int(s.eng.Cfg.ExitDelay)))
			s.from2(s.asSent(func() error { return s.w.Claim("btc") }), nil)
			s.mine(1)
			if closed := vaultClosed(s.w, "btc"); closed != "claimed" {
				t.Fatalf("after the claim, the vault is %q", closed)
			}
			s.balance("after the claim", -basics.Unit/10, 20000)
			s.ok(setMode(s.x, "btc", "honest"))
		})
	}
	for _, pq := range []bool{false, true} {
		name := map[bool]string{false: "Ethereum", true: "EthereumQuantum"}[pq]
		t.Run(name, func(t *testing.T) {
			s := newSplitEth(t, "eth")
			attach := func(w *wallet.Wallet) { w.AttachEVM("eth", s.ee.Endpoint()) }
			s.from2(s.asSent(func() error { return s.w.EthOpen("eth", oneCoin, pq) }), attach)
			s.mine(1)
			if _, _, n, closed := s.w.EthVault("eth"); n != 1 || closed != "" {
				t.Fatalf("the vault was forgotten: %d states, closed %q", n, closed)
			}
			s.from2(s.asSent(func() error { return s.w.Settle("eth") }), attach)
			s.mine(1)
			if _, _, _, closed := s.w.EthVault("eth"); closed != "settled" {
				t.Fatalf("after settling, the vault is %q", closed)
			}
			s.within("after settling", 0)
			s.from2(s.asSent(func() error {
				_, err := s.w.Send(wallet.SendReq{Chain: "eth", Address: "0x1111111111111111111111111111111111111111", Sats: basics.Unit / 10}, true)
				return err
			}), attach)
			if h := s.w.Hist; len(h) != 1 || h[0].Kind != "send" {
				t.Fatalf("history: %+v", h)
			}
		})
	}
}

func setMode(x *exchange.Exchange, chain, mode string) error {
	_, err := x.Admin(talk.AdminReq{Chain: chain, Mode: mode})
	return err
}

// TestEVMNotAnswered: the node doesn't answer (or the request never arrives)
// when a deposit is sent. The wallet keeps it and sends the same one again,
// before anything else can take its number.
func TestEVMNotAnswered(t *testing.T) {
	old := nodes.SendAgainEvery
	nodes.SendAgainEvery = 0
	defer func() { nodes.SendAgainEvery = old }()
	for _, arrives := range []bool{false, true} {
		t.Run(map[bool]string{false: "Request", true: "Answer"}[arrives], func(t *testing.T) {
			s := newSplitEth(t, "eth")
			nodes.RPCClient.Transport = onSend(func(r *http.Request) (*http.Response, error) {
				if arrives {
					if resp, err := http.DefaultTransport.RoundTrip(r); err == nil {
						resp.Body.Close()
					}
				}
				return nil, errors.New("the line went dead")
			})
			err := s.w.EthOpen("eth", oneCoin, false)
			nodes.RPCClient.Transport = nil
			s.ok(err)
			to := "0x2222222222222222222222222222222222222222"
			had := s.ee.Balance(to)
			_, err = s.w.Send(wallet.SendReq{Chain: "eth", Address: to, Sats: basics.Unit / 10}, true)
			s.ok(err)
			s.mine(1)
			if _, _, n, _ := s.w.EthVault("eth"); n != 1 {
				t.Fatalf("the deposit didn't happen: %d states (%s)", n, s.w.EVM["eth"].Vault.OpenWhy)
			}
			if got := s.ee.Balance(to); got.Cmp(had) <= 0 {
				t.Fatal("the payment didn't happen")
			}
			s.mine(1)
			if n := len(s.w.EVM["eth"].C.Out.From(0)); n != 0 {
				t.Fatalf("%d transactions in blocks are still in the outbox", n)
			}
		})
	}
}

// TestDepositNeverPaid: the wallet stopped before it sent a deposit, and now
// its address can't pay for it. It's given up instead of being waited for for
// ever, and it can't happen later, after the wallet said it didn't.
func TestDepositNeverPaid(t *testing.T) {
	old := nodes.SendAgainEvery
	nodes.SendAgainEvery = 0
	defer func() { nodes.SendAgainEvery = old }()
	s := newSplitEth(t, "eth")
	nodes.RPCClient.Transport = onSend(func(r *http.Request) (*http.Response, error) { return nil, errors.New("the line went dead") })
	err := s.w.EthOpen("eth", oneCoin, false)
	nodes.RPCClient.Transport = nil
	s.ok(err)
	we := s.w.EVM["eth"]
	had, first := we.C.Balance(we.Addr), we.Vault.OpenTx
	has := func(wei *big.Int) {
		t.Helper()
		if _, err := s.ee.Call("hardhat_setBalance", we.Addr, "0x"+wei.Text(16)); err != nil {
			if _, err = s.ee.Call("anvil_setBalance", we.Addr, "0x"+wei.Text(16)); err != nil {
				t.Fatal(err)
			}
		}
	}
	has(big.NewInt(1e15))
	for i := 0; i < 3; i++ {
		s.mine(1)
	}
	if we = s.w.EVM["eth"]; we.Vault != nil {
		t.Fatalf("still waiting for a deposit it can't pay: %+v", we.Vault)
	}
	if n := s.w.NoticeList[len(s.w.NoticeList)-1]; !strings.Contains(n.Text, "didn't go through") {
		t.Fatalf("it said %q", n.Text)
	}
	has(had)
	b, err := s.w.FileData()
	s.ok(err)
	s.from2(b, func(w *wallet.Wallet) { w.AttachEVM("eth", s.ee.Endpoint()) })
	we = s.w.EVM["eth"]
	for i := 0; i < 3; i++ {
		s.mine(1)
	}
	if we.Vault != nil || we.C.Balance(we.Addr).Cmp(had) != 0 {
		t.Fatal("the deposit happened after all")
	}
	s.ok(s.w.EthOpen("eth", oneCoin, false))
	s.mine(1)
	if _, _, n, _ := s.w.EthVault("eth"); n != 1 || we.Vault.OpenTx == first || we.C.Receipt(first) == 1 {
		t.Fatalf("%d states in the next one", n)
	}
}

// TestEVMPromisedCoins: coins a waiting transaction needs can't be sent
// again. (Hardhat takes both, and then never makes a block again.)
func TestEVMPromisedCoins(t *testing.T) {
	s := newSplitEth(t, "eth")
	to := "0x3333333333333333333333333333333333333333"
	s.ok(s.w.EthOpen("eth", oneCoin, false))
	q, err := s.w.Send(wallet.SendReq{Chain: "eth", Address: to, All: true}, true)
	s.ok(err)
	if q.Sats <= 0 || q.Sats >= basics.Unit {
		t.Fatalf("sent %s with %s in a waiting deposit", basics.FmtCoin(q.Sats, "ETH"), basics.FmtCoin(oneCoin, "ETH"))
	}
	_, err = s.w.Send(wallet.SendReq{Chain: "eth", Address: to, Sats: q.Sats / 2}, true)
	s.refused(err, "still waiting for a block")
	s.mine(1)
	if _, _, n, _ := s.w.EthVault("eth"); n != 1 {
		t.Fatalf("the vault has %d states", n)
	}
}

// TestReadSent: a signed transaction read back gives the same number and cost.
func TestReadSent(t *testing.T) {
	s := newSplitEth(t, "eth")
	s.ok(s.w.EthOpen("eth", oneCoin, false))
	out := s.w.EVM["eth"].C.Out.From(0)
	if len(out) != 1 || out[0].Hash != s.w.EVM["eth"].Vault.OpenTx || out[0].Cost.Cmp(nodes.ToWei(oneCoin)) <= 0 || out[0].Cost.Cmp(nodes.ToWei(oneCoin+basics.Unit/10)) > 0 {
		t.Fatalf("read back: %+v", out)
	}
	for _, bad := range []string{"", "0x", "0x02", "0x02c0", "0x02f8", "0x02ffffffffffffffffff", out[0].Raw[:60], "0x01" + out[0].Raw[4:]} {
		if nodes.ReadSent(bad) != nil {
			t.Fatalf("%q was read as a transaction", bad)
		}
	}
	s.mine(1)
}

// TestOrdersEndWithVault: an order can't outlive the vault it would trade
// from, and doesn't hold up the account's other orders.
func TestOrdersEndWithVault(t *testing.T) {
	for _, chain := range []string{"btc", "eth"} {
		for _, how := range []string{"settle", "exit"} {
			t.Run(chain+"/"+how, func(t *testing.T) {
				e := newBookEnv(t, chain)
				e.open(e.alice)
				e.open(e.bob)
				e.mine()
				e.capacity(e.bob)
				e.mine()
				e.mine()
				e.cash(e.bob, 10_000_00)
				open, err := e.alice.PlaceOrder(chain, "sell", e.price*2, 1_000_000)
				e.ok(err)
				stop, err := e.alice.PlaceStop(chain, "sell", e.price/2, 1_000_000, e.price/2, false)
				e.ok(err)
				e.ok(map[string]func(string) error{"settle": e.alice.Settle, "exit": e.alice.Exit}[how](chain))
				e.mine()
				e.mine()
				for _, id := range []int{open, stop} {
					var o *exchange.BookOrder
					for _, b := range e.x.Books[chain].Orders {
						if b.ID == id {
							o = b
						}
					}
					if o == nil || o.Status != "cancelled" || !strings.Contains(o.Note, "vault") {
						t.Fatalf("order #%d of the closed vault: %+v", id, o)
					}
				}
			})
		}
	}
}

// TestExchangeGetsCoinsBack: what a closed vault pays the exchange is among
// its coins again.
func TestExchangeGetsCoinsBack(t *testing.T) {
	for _, how := range []string{"settle", "exit"} {
		t.Run(how, func(t *testing.T) {
			s := newSplit(t, "btc")
			s.open()
			s.ok(s.w.Order("btc", "sell", oneCoin/2))
			xc := s.x.Chains["btc"]
			sum := func() (n int64) {
				for _, u := range xc.Coins {
					n += u.Amt
				}
				return
			}
			before := sum()
			if how == "settle" {
				s.ok(s.w.Settle("btc"))
				s.mine(1)
			} else {
				s.ok(s.w.Exit("btc"))
				s.mine(int(s.eng.Cfg.PenaltyDelay) + 5)
			}
			if got := sum() - before; got < oneCoin/2-5000 || got > oneCoin/2 {
				t.Fatalf("the exchange has %d more coins, want its half", got)
			}
		})
	}
}

// TestTinyShare: a state that leaves the exchange a few units can still be
// published (no node passes on an output that small).
func TestTinyShare(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		for _, sats := range []int64{1, 329, 546, 547} {
			s := newSplitKind(t, "btc", hidden)
			s.open()
			s.ok(s.w.Order("btc", "sell", sats))
			s.ok(setMode(s.x, "btc", "offline"))
			v := s.vault()
			s.ok(s.w.Exit("btc"))
			s.ok(s.eng.Mine(1))
			tx := v.UserCopy(v.Gen(), v.Latest())
			s.ok(s.w.Chains["btc"].C.Send(tx))
			s.ok(s.eng.Mine(1))
			if s.w.Chains["btc"].C.Confs(tx) < 1 {
				t.Fatalf("the state with %d for the exchange wasn't mined", sats)
			}
			s.ok(setMode(s.x, "btc", "honest"))
		}
	}
}

// TestOtherStateWon: each side thinks its own copy of a state closed the
// vault, but the other's got into a block first. Both notice.
func TestOtherStateWon(t *testing.T) {
	s := newSplit(t, "btc")
	s.open()
	s.ok(s.w.Order("btc", "sell", oneCoin/4))
	v, id := s.vault(), s.vault().ID
	s.ok(s.w.Exit("btc"))
	s.mine(1) // the exchange answers with its copy
	s.mine(1)
	xv := s.x.Vaults[id]
	if v.PublishedBy != "exchange" || xv.PublishedBy != "exchange" {
		t.Fatalf("published by %q, %q", v.PublishedBy, xv.PublishedBy)
	}
	utx := v.UserCopy(v.Gen(), v.Latest())
	v.Published, v.PublishedBy, v.Closed, v.CloseTx, v.CloseSure = v.Latest(), "user", "published", utx, false
	xv.PublishedBy, xv.CloseSure = "user", false
	s.mine(1)
	if v.PublishedBy != "exchange" || v.Closed != "published" || v.CloseTx.TxHash() != v.Latest().Etx.TxHash() {
		t.Fatalf("the wallet still thinks its own copy won: %q by %q", v.Closed, v.PublishedBy)
	}
	if xv.PublishedBy != "exchange" || xv.Closed != "published" {
		t.Fatalf("the exchange still thinks the user's copy won: %q by %q", xv.Closed, xv.PublishedBy)
	}
	s.balance("after the exit", -oneCoin/4, 10000)
}

// TestReservesNodeSilent: with a node that doesn't answer there's no
// snapshot, instead of one without that chain's vaults. And coins the
// exchange added after a snapshot aren't a mistake in it.
func TestReservesNodeSilent(t *testing.T) {
	for _, chain := range []string{"btc", "eth"} {
		t.Run(chain, func(t *testing.T) {
			e := newBookEnv(t, chain)
			e.open(e.alice)
			e.mine()
			e.ok(reservesOn(e.x))
			e.alice.CheckReserves()
			first, err := e.x.ReservesNow()
			e.ok(err)
			e.capacity(e.alice)
			e.mine()
			e.mine()
			e.alice.CheckReserves()
			c := e.alice.Res.Check
			if c == nil || c.N != first.N {
				t.Fatalf("no check of snapshot #%d: %+v", first.N, c)
			}
			for _, it := range c.Items {
				if it.Result == "bad" {
					t.Fatalf("%s: %s", it.What, it.Note)
				}
			}
			if chain == "eth" {
				url := e.x.EVM[chain].C.URL
				e.x.EVM[chain].C.URL = "http://127.0.0.1:1"
				_, err = e.x.ReservesNow()
				e.x.EVM[chain].C.URL = url
			} else {
				rpc := e.x.Chains[chain].C.RPC
				dead, derr := nodes.DialChain("http://127.0.0.1:1")
				e.ok(derr)
				e.x.Chains[chain].C.RPC = dead.RPC
				_, err = e.x.ReservesNow()
				e.x.Chains[chain].C.RPC = rpc
			}
			e.refused(err, "isn't answering")
			_, err = e.x.ReservesNow()
			e.ok(err)
		})
	}
}

func vaultClosed(w *wallet.Wallet, chain string) string {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	return w.Chains[chain].Vault.Closed
}

func reservesOn(x *exchange.Exchange) error {
	on, chain := true, ""
	_, err := x.ReservesSet(exchange.ReservesSetReq{On: &on, Chain: &chain})
	return err
}

// TestOrdersHoldCoins: coins and cash an order has set aside can't go into
// another trade, so its fill can always be signed.
func TestOrdersHoldCoins(t *testing.T) {
	for _, chain := range []string{"btc", "eth"} {
		t.Run(chain, func(t *testing.T) {
			e := newBookEnv(t, chain)
			e.open(e.alice)
			e.open(e.bob)
			e.mine()
			e.capacity(e.bob)
			e.mine()
			e.mine()
			evm := nodes.IsEVM(chain)
			trade := func(w *wallet.Wallet, side string, sats int64) error {
				if evm {
					return w.Order(chain, side, sats)
				}
				return w.Order(chain, side, sats)
			}
			hold := func(w *wallet.Wallet) talk.OrdersHold {
				var b talk.BookResp
				e.ok(w.Call("/v1/book", talk.BookReq{Chain: chain, Account: w.Account}, &b))
				if b.Hold == nil {
					return talk.OrdersHold{}
				}
				return *b.Hold
			}
			// Selling: three quarters are promised to an order.
			_, err := e.alice.PlaceOrder(chain, "sell", e.price, oneCoin*3/4)
			e.ok(err)
			if h := hold(e.alice); h.Sell != oneCoin*3/4 || h.Buy != 0 || h.Cash != 0 {
				t.Fatalf("set aside: %+v", h)
			}
			e.refused(trade(e.alice, "sell", oneCoin/4+1), "free to sell")
			e.ok(trade(e.alice, "sell", oneCoin/4))
			if evm {
				e.refused(e.alice.Capacity(chain, oneCoin), "Cancel an order first")
			} else {
				e.refused(e.alice.Capacity(chain, oneCoin), "Cancel an order first")
			}
			// Buying: cash and the exchange's side.
			e.cash(e.bob, 2*basics.TradeCost(true, oneCoin, e.price))
			cash := e.x.Cash(e.bob.Account)
			bid, err := e.bob.PlaceOrder(chain, "buy", e.price-e.price/100, oneCoin*3/4)
			e.ok(err)
			if h := hold(e.bob); h.Buy != oneCoin*3/4 || h.Cash != basics.TradeCost(true, oneCoin*3/4, e.price-e.price/100) {
				t.Fatalf("set aside: %+v", h)
			}
			e.refused(trade(e.bob, "buy", oneCoin/4+rules.CapacityFee(oneCoin)+1), "you can buy at most")
			q, err := e.bob.BuyQuote(wallet.BuyReq{Chain: chain, Sats: oneCoin / 2})
			e.ok(err)
			if q.Add != oneCoin/4-rules.CapacityFee(oneCoin) {
				t.Fatalf("a buy of half a coin asks the exchange for %d more", q.Add)
			}
			e.x.Mu.Lock()
			e.x.CashOf[e.bob.Account] = basics.TradeCost(true, oneCoin*3/4, e.price) + 100
			e.x.Mu.Unlock()
			e.refused(trade(e.bob, "buy", oneCoin/8), "set $")
			e.x.Mu.Lock()
			e.x.CashOf[e.bob.Account] = cash
			e.x.Mu.Unlock()
			e.ok(trade(e.bob, "buy", oneCoin/8))
			e.ok(e.bob.CancelOrder(bid))
			// Alice's order fills, and she can sign it.
			_, err = e.bob.PlaceOrder(chain, "buy", e.price, oneCoin*3/4)
			e.ok(err)
			e.mine()
			e.expectShare("Alice", e.alice, 0)
			// A fill from before this rule, that the vault can't honour: cancelled.
			b := e.x.Books[chain]
			e.x.Mu.Lock()
			o := &exchange.BookOrder{ID: e.x.NextOrderID(), Account: e.alice.Account, Chain: chain, Vault: b.Orders[0].Vault, Side: "sell", Price: e.price, Sats: 5000, Left: 0, Status: "filled"}
			b.Orders = append(b.Orders, o)
			b.Legs = append(b.Legs, &exchange.FillLeg{Order: o, Side: "sell", Price: e.price, Sats: 5000})
			e.x.Mu.Unlock()
			e.mine()
			if o.Status != "cancelled" || o.Left != 5000 || !strings.Contains(o.Note, "doesn't have the coins") {
				t.Fatalf("the fill nobody can sign: %+v", o)
			}
		})
	}
}

// lostLine is a line to the Bitcoin node that loses every call of a method,
// or (arrives) only the node's answer to it.
func lostLine(t *testing.T, e *demo.UTXOEngine, method string, arrives bool) string {
	return lostCalls(t, e, func(m string) bool { return m == method }, arrives)
}

// lostCalls is lostLine for the calls that lost picks.
func lostCalls(t *testing.T, e *demo.UTXOEngine, lost func(method string) bool, arrives bool) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var call struct{ Method string }
		json.Unmarshal(b, &call)
		lose := lost(call.Method)
		if lose && !arrives {
			http.Error(w, "lost", http.StatusBadGateway)
			return
		}
		req, _ := http.NewRequest("POST", "http://"+e.RPCAddr(), bytes.NewReader(b))
		req.SetBasicAuth("castlekeep", "castlekeep")
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil || lose {
			http.Error(w, "lost", http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestNodeNotAnswered: the Bitcoin node doesn't answer when something is
// sent. Nothing is taken back that may have happened, and it goes through in
// the end; a coin doesn't seem gone because of it.
func TestNodeNotAnswered(t *testing.T) {
	old := nodes.SendAgainEvery
	nodes.SendAgainEvery = 0
	defer func() { nodes.SendAgainEvery = old }()
	for _, arrives := range []bool{false, true} {
		t.Run(map[bool]string{false: "Request", true: "Answer"}[arrives], func(t *testing.T) {
			s := newSplit(t, "btc")
			wc, xc := s.w.Chains["btc"], s.x.Chains["btc"]
			// lose loses every sendrawtransaction of one side while f runs.
			lose := func(c *nodes.ChainConn, f func()) {
				lc, err := nodes.DialChain(lostLine(t, s.eng, "sendrawtransaction", arrives))
				s.ok(err)
				rpc := c.RPC
				c.RPC = lc.RPC
				f()
				c.RPC = rpc
			}
			s.open()
			lose(xc.C, func() { s.ok(s.w.Capacity("btc", oneCoin)) })
			s.mine(1)
			s.mine(1)
			s.ok(s.w.Order("btc", "sell", oneCoin/4))
			if v := s.vault(); len(v.Gens) != 2 || v.Gen().VaultAmt < 2*oneCoin-10000 {
				t.Fatalf("the capacity didn't come: %d", v.Gen().VaultAmt)
			}
			lose(wc.C, func() { s.ok(s.w.Settle("btc")) })
			s.mine(1)
			s.mine(1)
			if closed := vaultClosed(s.w, "btc"); closed != "settled" || !s.vault().CloseSure {
				t.Fatalf("after settling: %q", closed)
			}
			// Exit, with the request lost.
			s.open()
			lose(wc.C, func() { s.ok(s.w.Exit("btc")) })
			s.mine(1)
			s.mine(1)
			if wc.C.Confs(s.vault().Gen().ExitTx) < 1 {
				t.Fatal("the exit request didn't get into a block")
			}
		})
	}
	t.Run("Coins", func(t *testing.T) {
		s := newSplit(t, "btc")
		wc := s.w.Chains["btc"]
		had := s.w.Balance("btc")
		lc, err := nodes.DialChain(lostLine(t, s.eng, "gettxout", true))
		s.ok(err)
		rpc := wc.C.RPC
		wc.C.RPC = lc.RPC
		got := s.w.Balance("btc")
		q, err := s.w.Send(wallet.SendReq{Chain: "btc", Address: nodes.Address(s.x.WalletScript("btc"), &s.eng.Cfg.Params), All: true}, false)
		wc.C.RPC = rpc
		s.ok(err)
		if got != had || q.Total != had {
			t.Fatalf("holds %d, but %d while the node is silent, and sends %d", had, got, q.Total)
		}
		// The other way round: a coin that's gone doesn't come back.
		_, err = s.w.Send(wallet.SendReq{Chain: "btc", Address: nodes.Address(s.x.WalletScript("btc"), &s.eng.Cfg.Params), All: true}, true)
		s.ok(err)
		s.mine(1)
		wc.C.RPC = lc.RPC
		got = s.w.Balance("btc")
		wc.C.RPC = rpc
		if got != 0 {
			t.Fatalf("everything was sent, but %d is there while the node is silent", got)
		}
	})
	// The node misses one question about a payment that's already in a block:
	// it isn't given up, and its coins stay in the wallet.
	for miss := 1; miss <= 3; miss++ {
		t.Run("Confirmed"+strconv.Itoa(miss), func(t *testing.T) {
			s := newSplit(t, "btc")
			wc := s.w.Chains["btc"]
			asked := 0
			lc, err := nodes.DialChain(lostCalls(t, s.eng, func(m string) bool {
				if m == "getrawtransaction" {
					asked++
				}
				return m == "getrawtransaction" && asked == miss
			}, true))
			s.ok(err)
			tick := func() {
				rpc := wc.C.RPC
				wc.C.RPC, asked = lc.RPC, 0
				s.w.Tick()
				wc.C.RPC = rpc
				s.w.Tick()
			}
			s.ok(s.w.Open("btc", oneCoin))
			s.eng.Mine(1)
			tick() // the deposit
			if user, _, _, closed, _ := s.w.Vault("btc"); user != oneCoin || closed != "" {
				t.Fatalf("the vault with the deposit: %d, %q", user, closed)
			}
			s.x.Tick()
			s.ok(s.w.Settle("btc"))
			had := s.w.Balance("btc")
			s.eng.Mine(1)
			tick()
			if _, _, _, closed, _ := s.w.Vault("btc"); closed != "settled" || s.w.Balance("btc") != had {
				t.Fatalf("the vault is %q and the wallet holds %d of %d", closed, s.w.Balance("btc"), had)
			}
		})
	}
	// The answer to a splice's last step gets lost: the next one waits until
	// the wallet has the exchange's secret for the old state.
	t.Run("SpliceFinish", func(t *testing.T) {
		s := newSplit(t, "btc")
		s.open()
		s.ok(s.w.Capacity("btc", oneCoin/4))
		l := &badLine{h: s.x.Handler()}
		srv := httptest.NewServer(l)
		defer srv.Close()
		s.w.Base = srv.URL
		l.lose("/v1/capacity/finish", 1000, false)
		s.mine(1)
		if err := s.w.Capacity("btc", oneCoin/4); err == nil || !strings.Contains(err.Error(), "still finishing") {
			t.Fatalf("more capacity while the last isn't finished: %v", err)
		}
		l.lose("", 0, false)
		s.ok(s.w.Capacity("btc", oneCoin/4))
		s.mine(1)
		v := s.w.Chains["btc"].Vault
		for _, st := range v.States[:len(v.States)-1] {
			if !st.Revoked || st.RSecret == nil {
				t.Fatalf("state #%d isn't given up", st.Index)
			}
		}
	})
	// The watchtower looks once a block; if the node missed a question, again
	// without waiting for the next one.
	t.Run("Tower", func(t *testing.T) {
		s := newSplit(t, "btc")
		tw, _ := s.withTower()
		s.open()
		s.ok(s.w.Order("btc", "sell", oneCoin/2))
		s.ok(s.w.Order("btc", "buy", oneCoin/2))
		s.ok(s.w.Admin("btc", "malicious", 0))
		s.ok(s.w.Exit("btc"))
		s.mineAway(tw, 1) // the exchange publishes old state #1
		s.eng.Mine(1)
		tc := tw.Chains["btc"]
		lc, err := nodes.DialChain(lostLine(t, s.eng, "getrawtransaction", true))
		s.ok(err)
		rpc := tc.C.RPC
		tc.C.RPC = lc.RPC
		tw.Tick()
		tc.C.RPC = rpc
		if towerSaid(tw, s.w.Account, "penalty sweep") {
			t.Fatal("the watchtower swept without an answer from the node")
		}
		tw.Tick()
		if !towerSaid(tw, s.w.Account, "penalty sweep") {
			t.Fatal("the watchtower waits for another block")
		}
	})
	t.Run("DepositOvertaken", func(t *testing.T) {
		s := newSplit(t, "btc")
		file := filepath.Join(t.TempDir(), "wallet.json")
		s.w.SaveTo(file)
		s.w.Save()
		copied, err := os.ReadFile(file)
		s.ok(err)
		lc, err := nodes.DialChain(lostLine(t, s.eng, "sendrawtransaction", false))
		s.ok(err)
		wc := s.w.Chains["btc"]
		rpc := wc.C.RPC
		wc.C.RPC = lc.RPC
		if err := s.w.Open("btc", oneCoin); !wallet.IsUnfinished(err) {
			t.Fatalf("the deposit wasn't sent, and the wallet says %v", err)
		}
		first := s.w
		s.from2(copied, nil) // an older copy of the wallet spends the same coins
		_, err = s.w.Send(wallet.SendReq{Chain: "btc", Address: nodes.Address(s.x.WalletScript("btc"), &s.eng.Cfg.Params), All: true}, true)
		s.ok(err)
		s.mine(1)
		wc.C.RPC = rpc
		s.w = first
		s.mine(1)
		if wc.Vault != nil || len(first.NoticeList) != 1 || !strings.Contains(first.NoticeList[0].Text, "didn't go through") {
			t.Fatalf("a deposit that can't happen: vault %v, notices %+v", wc.Vault != nil, first.NoticeList)
		}
	})
	t.Run("OldStateNeedsExit", func(t *testing.T) {
		s := newSplit(t, "btc")
		s.open()
		s.ok(s.w.Order("btc", "sell", oneCoin/4))
		s.refused(s.w.Cheat("btc"), "Request an exit first")
	})
}

// TestBigWalletBackup: a wallet that has done a lot still fits in a backup,
// and copies from before they were compressed can still be read.
func TestBigWalletBackup(t *testing.T) {
	s := newSplitEth(t, "eth")
	s.pq = true
	s.open()
	v := s.w.EVM["eth"].Vault
	sig := func() []byte { b := make([]byte, rules.PQSigLen); rand.Read(b); return b }
	for i := 1; i < 1000; i++ {
		v.States = append(v.States, &rules.EthState{Index: i, Label: "Sold 0.00100000 ETH at $3,000.00", UserSats: oneCoin - int64(i), ExchSats: int64(i), UserSig: sig(), ExchSig: sig()})
	}
	for i := 0; i < wallet.HistKeep; i++ {
		s.w.Hist = append(s.w.Hist, wallet.HEntry{T: int64(1_790_000_000 + i*600), Kind: "sell", Chain: "eth", Sats: 100_000 + int64(i), Price: 3_000_000_000 + int64(i)*1000, Cents: 300, Note: "Trade now"})
	}
	file := filepath.Join(t.TempDir(), "wallet.json")
	s.w.SaveTo(file)
	s.w.Save()
	data, err := os.ReadFile(file)
	s.ok(err)
	var tight bytes.Buffer
	s.ok(json.Compact(&tight, data)) // as it is inside a backup
	data = tight.Bytes()
	k, err := wallet.NewBackupKey("alice", testBackupPass)
	s.ok(err)
	p := wallet.BackupPayload{Castlekeep: "wallet-backup", Name: "alice", Saved: "2026-12-24T10:00:00Z", Wallet: json.RawMessage(data)}
	nonce, locked, err := k.Lock(p)
	s.ok(err)
	t.Logf("the file is %s, its backup %s", basics.SizeText(len(data)), basics.SizeText(len(locked)))
	if len(locked) > watchtower.BackupMax/4 {
		t.Fatalf("the backup is %s", basics.SizeText(len(locked)))
	}
	back, err := k.Unlock(nonce, locked)
	s.ok(err)
	if !bytes.Equal(back.Wallet, data) {
		t.Fatal("the copy isn't the same")
	}
	// The newest states keep their signatures.
	var w wallet.WSave
	s.ok(json.Unmarshal(data, &w))
	st := w.EVM["eth"].Vault.States
	if len(st) != 1000 || len(st[999].UserSig) != rules.PQSigLen || len(st[996].ExchSig) != rules.PQSigLen || len(st[995].UserSig) != 0 {
		t.Fatalf("%d states, signatures of %d, %d, %d bytes", len(st), len(st[999].UserSig), len(st[996].ExchSig), len(st[995].UserSig))
	}
	// A copy that isn't compressed.
	raw, err := json.Marshal(p)
	s.ok(err)
	plain, err := basics.Lock(k.Enc, raw, "castlekeep-backup:"+k.ID)
	s.ok(err)
	if back, err = k.Unlock(plain[:basics.LockStart], plain[basics.LockStart:]); err != nil || !bytes.Equal(back.Wallet, data) {
		t.Fatalf("an older copy: %v", err)
	}
}

// TestConsoleNewVaultSoon: in the all-in-one console, a new vault opened before
// the exchange's delayed share of the last one was due made it forget that share.
func TestConsoleNewVaultSoon(t *testing.T) {
	h := newHarness(t, "btc")
	h.do(talk.ActionReq{Action: "lock", Sats: basics.Unit / 2})
	h.mine(1)
	h.order("sell", basics.Unit/10)
	was := h.snap().ExchSats
	h.do(talk.ActionReq{Action: "exit", By: "user"})
	h.mine(1) // the exchange publishes the newest state
	h.mine(1)
	h.do(talk.ActionReq{Action: "lock", Sats: basics.Unit / 4})
	h.mine(1)
	h.expectStatus("open")
	h.mine(int(nodes.BTCConfig("").PenaltyDelay))
	h.mine(1)
	h.expectEvent("share of state #1 after 6 blocks")
	h.approx("the exchange", h.snap().ExchSats-was, basics.Unit/10, 3*nodes.TxFee)
	h.do(talk.ActionReq{Action: "settle"})
	h.mine(1)
}

// TestTowerLongNumber: anyone could give the watchtower a vault with a number
// too long for the contract. It was kept, and stopped the program at its next
// look, also after every restart, so nobody's vault was watched any more.
func TestTowerLongNumber(t *testing.T) {
	s := newSplitEth(t, "eth")
	tw, err := watchtower.NewTower(nil, nil)
	s.ok(err)
	tw.AttachEVM("eth", s.ee.Endpoint())
	long := "1" + strings.Repeat("0", 100)
	v := &talk.TowerEVMVault{Chain: "eth", VaultID: long, UserSig: make([]byte, 65), ExchSig: make([]byte, 65)}
	for _, id := range []string{long, "-1", "0x5", "007", ""} {
		v.VaultID = id
		if _, err := tw.Update(talk.TowerUpdate{Wallet: "a stranger", Token: strings.Repeat("a", 64), EVM: []*talk.TowerEVMVault{v}}); err == nil {
			t.Errorf("a vault with the number %q was taken", id)
		}
	}
	// One that's in the file already stops nothing.
	v.VaultID = long
	tw.Wallets["a stranger"] = &watchtower.TowerWallet{UTXO: map[string]*talk.TowerUTXOVault{}, EVM: map[string]*talk.TowerEVMVault{"eth/" + long: v}}
	tw.Tick()
	if tw.LastCheck.IsZero() {
		t.Error("the watchtower didn't finish its look at the chains")
	}
}

// TestTowerOtherContract: a wallet names the contract its vault is on. The
// watchtower only believes the vault contracts themselves, and one wallet's
// contract isn't used for another's vault.
func TestTowerOtherContract(t *testing.T) {
	s := newSplitEth(t, "eth")
	tw, err := watchtower.NewTower(nil, nil)
	s.ok(err)
	ep := s.ee.Endpoint()
	tw.AttachEVM("eth", ep)
	te := tw.EVM["eth"]
	other := "0x00000000000000000000000000000000000000aa"
	for _, c := range []struct {
		addr string
		pq   bool
		want bool
	}{{ep.Contract, false, true}, {ep.PQContract, true, true}, {ep.PQContract, false, false}, {ep.Contract, true, false}, {other, false, false}, {s.w.EthAddress("eth"), false, false}} {
		if te.IsVaults(c.addr, c.pq) != c.want {
			t.Errorf("%s (quantum %v): want %v", c.addr, c.pq, c.want)
		}
	}
	_, err = tw.Update(talk.TowerUpdate{Wallet: "a stranger", Token: strings.Repeat("a", 64),
		EVM: []*talk.TowerEVMVault{{Chain: "eth", VaultID: "0", Contract: other, UserSig: make([]byte, 65), ExchSig: make([]byte, 65)}}})
	s.ok(err)
	tw.Tick()
	if te.C.Contract != ep.Contract {
		t.Errorf("the watchtower now reads %s", te.C.Contract)
	}
}

// TestBookNoGiveaway: someone with two accounts sells to themselves far from
// the coin's price, and only signs the side that gains by it. The side that
// would cost the exchange something waits until the other one is signed.
func TestBookNoGiveaway(t *testing.T) {
	for _, chain := range []string{"btc", "eth"} {
		t.Run(chain, func(t *testing.T) {
			e := newBookEnv(t, chain)
			e.open(e.alice)
			e.open(e.bob)
			e.mine()
			e.capacity(e.bob)
			e.mine()
			e.mine()
			const sats = 10_000_000
			place := func(w *wallet.Wallet, side string, price int64) { // an altered wallet: it places the order and never signs
				t.Helper()
				id, err := w.VaultID(chain)
				e.ok(err)
				_, err = e.x.Place(talk.PlaceReq{Account: w.Account, Chain: chain, VaultID: id, Side: side, Price: price, Sats: sats, PriceUnit: basics.PerDollar, Proto: talk.CentProto})
				e.ok(err)
			}
			unsigned := func() (n int) {
				for _, l := range e.x.Books[chain].Legs {
					if !l.Done {
						n++
					}
				}
				return
			}

			// Cheap coins: Alice "sells" at a tenth of the price.
			low := e.price / 10
			e.cash(e.bob, basics.TradeCost(true, sats, e.price*2))
			share, cash := e.share(e.bob), e.x.Cash(e.bob.Account)
			place(e.alice, "sell", low)
			_, err := e.bob.PlaceOrder(chain, "buy", low, sats)
			e.ok(err)
			e.bob.Tick()
			if got := e.share(e.bob); got != share {
				t.Fatalf("Bob got %d for %s, and Alice hasn't signed her side", got-share, basics.FmtUSD(cash-e.x.Cash(e.bob.Account)))
			}
			if n := unsigned(); n != 2 {
				t.Fatalf("%d fills wait to be signed, want 2", n)
			}
			mine := func(w *wallet.Wallet) talk.BookOrderView {
				t.Helper()
				b, err := e.x.BookView(talk.BookReq{Chain: chain, Account: w.Account})
				e.ok(err)
				return b.Mine[len(b.Mine)-1]
			}
			if m := mine(e.bob); m.Status != "filled" || !strings.Contains(m.Note, "signs first") {
				t.Fatalf("Bob's order: %+v", m)
			}

			// It still waits after a restart.
			file := t.TempDir() + "/exchange.json"
			e.x.Mu.Lock()
			e.x.File = file
			e.ok(e.x.SaveNow())
			e.x.File = ""
			b, err := os.ReadFile(file)
			e.x.Mu.Unlock()
			e.ok(err)
			var saved exchange.XSave
			e.ok(json.Unmarshal(b, &saved))
			if l := saved.Books[chain].Legs; len(l) != 2 || l[0].Order != 2 || l[0].First != 2 || l[1].First != 0 {
				t.Fatalf("saved fills: %+v", l)
			}

			// Alice never signs: after a while the match is undone.
			later := func() {
				e.x.Mu.Lock()
				e.x.UndoWaiting(chain, e.x.Books[chain], time.Now().Add(exchange.FillWaitMost+time.Second))
				e.x.Mu.Unlock()
			}
			later()
			if a, b := mine(e.alice), mine(e.bob); a.Status != "cancelled" || a.Left != sats || b.Status != "open" || b.Left != sats || !strings.Contains(b.Note, "back in the book") || unsigned() != 0 {
				t.Fatalf("after the wait:\n%+v\n%+v", a, b)
			}
			if e.share(e.bob) != share || e.x.Cash(e.bob.Account) != cash {
				t.Fatal("Bob's side changed")
			}

			// The other way round: Alice bids ten times the price for Bob's
			// coins, and he can't have her cash before she signs.
			e.ok(e.bob.CancelOrder(mine(e.bob).ID))
			e.capacity(e.alice)
			e.mine()
			e.mine()
			high := e.price * 2
			e.cash(e.alice, basics.TradeCost(true, sats, high)*2)
			place(e.alice, "buy", high)
			now, err := e.bob.Place(chain, wallet.OrderSpec{Side: "sell", Price: high, Sats: sats, FillNow: true})
			e.ok(err)
			if e.x.Cash(e.bob.Account) != cash {
				t.Fatal("Bob was paid before Alice signed")
			}
			later()
			if a, b := mine(e.alice), mine(e.bob); a.Status != "cancelled" || b.ID != now || b.Status != "cancelled" || b.Left != sats || unsigned() != 0 {
				t.Fatalf("a fill-now order after the wait:\n%+v\n%+v", a, b) // it never waits in the book
			}

			// Both sign: both trades happen, whoever looks first.
			aShare := e.share(e.alice)
			_, err = e.alice.PlaceOrder(chain, "sell", low, sats)
			e.ok(err)
			_, err = e.bob.PlaceOrder(chain, "buy", low, sats)
			e.ok(err)
			e.bob.Tick()
			e.expectShare("Bob", e.bob, share)
			e.alice.Tick()
			e.expectShare("Alice", e.alice, aShare-sats)
			e.bob.Tick()
			e.expectShare("Bob", e.bob, share+sats)
			if got := cash - e.x.Cash(e.bob.Account); got != basics.TradeCost(true, sats, low) || unsigned() != 0 {
				t.Fatalf("Bob paid %s, and %d fills are left", basics.FmtUSD(got), unsigned())
			}

			// A vault that's settled with a match waiting for it. (Their trades
			// have set the price here, so it's put back first.)
			_, err = e.x.Admin(talk.AdminReq{Chain: chain, Price: e.price})
			e.ok(err)
			place(e.alice, "sell", low)
			_, err = e.bob.PlaceOrder(chain, "buy", low, sats)
			e.ok(err)
			if nodes.IsEVM(chain) {
				e.ok(e.alice.Settle(chain))
			} else {
				e.ok(e.alice.Settle(chain))
			}
			e.x.Tick()
			if a, b := mine(e.alice), mine(e.bob); a.Status != "cancelled" || b.Status != "open" || b.Left != sats || unsigned() != 0 {
				t.Fatalf("after Alice settled:\n%+v\n%+v", a, b)
			}
			e.expectShare("Bob", e.bob, share+sats)
		})
	}
}

// TestBadExchangeAddress: an exchange that answers with an address of the
// wrong length crashed the wallet when a quantum-resistant vault was opened.
func TestBadExchangeAddress(t *testing.T) {
	s := newSplitEth(t, "eth")
	real, answer := s.x.Handler(), ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/eth/info" {
			real.ServeHTTP(w, r)
			return
		}
		info, err := s.x.EthInfo(talk.EthChainReq{Chain: "eth"})
		if err != nil {
			t.Error(err)
		}
		info.ExchAddr = answer
		json.NewEncoder(w).Encode(info)
	}))
	t.Cleanup(srv.Close)
	w, err := wallet.NewWallet(srv.URL, map[string]nodes.UTXOConfig{}, map[string]string{})
	s.ok(err)
	s.ok(s.ee.FundAddress(w.AttachEVM("eth", s.ee.Endpoint()), 2*basics.Unit))
	for _, answer = range []string{"", "0x", "0x12", "0x" + strings.Repeat("ab", 4000), strings.Repeat("ab", 20), "0x" + strings.Repeat("zz", 20)} {
		for _, pq := range []bool{false, true} {
			s.refused(w.EthOpen("eth", oneCoin, pq), "doesn't look right")
		}
	}
}

// TestCopyRefused: the server's copy of the wallet can't be brought up to date
// in the middle of a trade, so nothing is signed; and the wallet stops right
// after. (Found by the robots: the wallet's file still said the trade was
// signed, and an Ethereum vault waited for its answer for good.)
func TestCopyRefused(t *testing.T) {
	askAtOnce(t)
	e := newFinish(t)
	e.ready("btc", "eth")
	tw, err := watchtower.NewTower(map[string]nodes.UTXOConfig{}, map[string]string{})
	e.ok(err)
	line := &badLine{h: tw.Handler()}
	srv := httptest.NewServer(line)
	defer srv.Close()
	e.w.Name, e.w.Tower = "alice", srv.URL
	e.ok(e.w.BackupOn(testBackupPass))
	e.w.Tower = ""
	const put = "/v1/backup/put"

	for _, chain := range []string{"btc", "eth"} {
		for _, reached := range []bool{false, true} {
			before, sats := e.agree(chain), map[string]int64{"btc": 100_000, "eth": 1_000_000}[chain]
			line.lose(put, 2, !reached)
			e.refused(e.trade(chain, "sell", sats), "couldn't be brought up to date")
			line.lose("", 0, false)
			e.restartWallet()
			for i := 0; i < 2; i++ {
				e.w.Tick()
			}
			if got := e.agree(chain); got != before {
				t.Fatalf("%s: the wallet's share went from %d to %d", chain, before, got)
			}
			e.ok(e.trade(chain, "sell", sats))
			if got := e.agree(chain); got != before-sats {
				t.Fatalf("%s: a share of %d, want %d", chain, got, before-sats)
			}
		}
	}

	// In the middle of a swap: the second half follows once the server answers.
	for _, dir := range [][2]string{{"btc", "eth"}, {"eth", "btc"}} {
		from, to := dir[0], dir[1]
		sats := map[string]int64{"btc": 100_000, "eth": 1_000_000}[from]
		f0, t0 := e.agree(from), e.agree(to)
		line.skip = 1 // (the buying side)
		line.lose(put, 2, true)
		e.unfinished(e.w.Swap(from, to, sats))
		if line.skip != 0 || line.times != 0 || e.w.SwapOpen == nil {
			t.Fatalf("%s to %s: the swap stopped somewhere else: %+v", from, to, e.w.SwapOpen)
		}
		e.w.Tick()
		if a, b := e.agree(from), e.agree(to); a != f0-sats || b <= t0 || e.w.SwapOpen != nil {
			t.Fatalf("%s to %s: shares %d and %d after %d and %d", from, to, a, b, f0, t0)
		}
	}
}

// TestTowerTalk: a watchtower speaks of a newer state that never was. The
// wallet publishes its own newest state all the same. (Found with an exchange
// and a watchtower that lie: only the deposit came back.)
func TestTowerTalk(t *testing.T) {
	askAtOnce(t)
	const half = int64(oneCoin / 2)
	for _, chat := range []string{"made up", "without marks", "another vault's marks", "true"} {
		t.Run(chat, func(t *testing.T) {
			s := newSplitKind(t, "btc", chat == "made up")
			s.open()
			s.cashFor(oneCoin)
			s.ok(s.w.Capacity("btc", oneCoin))
			s.mine(1)
			s.ok(s.w.Order("btc", "buy", half/5))
			tw, _ := s.withTower()
			h := tw.Handler()
			srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, r)
				var st talk.TowerStatus
				if chat == "true" || json.Unmarshal(rec.Body.Bytes(), &st) != nil {
					rw.WriteHeader(rec.Code)
					rw.Write(rec.Body.Bytes())
					return
				}
				for i := range st.Newest {
					n := &st.Newest[i]
					switch n.Index, n.State, n.Agreed = n.Index+4, strings.Repeat("ab", 32), n.Agreed+4; chat {
					case "without marks":
						n.Marks = [2][]byte{}
					case "another vault's marks":
						k, _ := btcec.NewPrivateKey()
						n.Marks = rules.TowerMarks(k, n.Exit, n.Index, n.State, n.Agreed)
					}
				}
				json.NewEncoder(rw).Encode(st)
			}))
			defer srv.Close()
			s.w.UseTower(srv.URL)
			s.w.Tick()
			s.x.Chains["btc"].Mode = "offline" // from here on the exchange doesn't help
			s.from2(s.copyFile(), nil)
			s.w.Tick()
			if knew := len(s.w.TowerKnew); (knew > 0) != (chat == "true") {
				t.Fatalf("the wallet believes %+v", s.w.TowerKnew)
			}
			srv.Close() // nor does the watchtower
			s.ok(s.w.Exit("btc"))
			v, wait := s.vault(), 1
			if chat != "true" {
				wait = int(v.Def.Delay) / 2
			}
			s.mine(wait)
			if v.Closed != "published" || v.PublishedBy != "user" {
				t.Fatalf("closed %q by %q: %s", v.Closed, v.PublishedBy, strings.Join(v.Events, "\n"))
			}
			s.mine(int(v.Def.D2) + 1)
			s.balance("the newest split", half/5-rules.CapacityFee(oneCoin), 12_000)
		})
	}
}

// TestCapacityNeverSent: the exchange says that it's adding buying capacity,
// but never sends that transaction. The wallet doesn't trade in a vault that
// isn't there, and leaves from the one that is. (Found with an exchange that
// lies: the exit was from an output that never was, and got nowhere.)
func TestCapacityNeverSent(t *testing.T) {
	askAtOnce(t)
	half := int64(oneCoin / 2)
	for _, how := range []string{"at once", "hidden keys", "after a restart", "the node didn't answer"} {
		t.Run(how, func(t *testing.T) {
			s := newSplitKind(t, "btc", how == "hidden keys")
			s.open()
			s.cashFor(oneCoin)
			s.ok(s.w.Capacity("btc", oneCoin))
			s.mine(1)
			s.ok(s.w.Order("btc", "buy", half/5))
			h := s.x.Handler()
			srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/capacity/commit" {
					rw.Write([]byte("{}"))
					return
				}
				h.ServeHTTP(rw, r)
			}))
			defer srv.Close()
			s.w.Base = srv.URL
			s.ok(s.w.Capacity("btc", half))
			v := s.vault()
			if len(v.Gens) != 3 {
				t.Fatalf("%d vault outputs", len(v.Gens))
			}
			s.refused(s.w.Order("btc", "buy", half/5), "needs a block first")
			s.mine(2)
			s.refused(s.w.Order("btc", "buy", half/5), "needs a block first")
			switch how {
			case "after a restart":
				s.from2(s.copyFile(), nil)
			case "the node didn't answer":
				v.ExitSent = true
				s.w.Tick() // it finds out by itself
			}
			if v = s.vault(); !v.Leaving(s.w.Chains["btc"].C) {
				s.ok(s.w.Exit("btc"))
			}
			s.eng.Mine(1)
			if vv := (&wallet.BTCPage{}).VaultView(s.w.Chains["btc"], v, 0); vv.Status != "exit_window" || vv.Locked != v.Gens[1].VaultAmt {
				t.Fatalf("the page says %q, %d locked", vv.Status, vv.Locked)
			}
			by := "exchange"
			if how != "after a restart" { // (then the wallet would wait for the exchange first)
				by, s.x.Chains["btc"].Mode = "user", "offline"
			}
			s.mine(2)
			if v.Closed != "published" || v.PublishedBy != by || v.Published.Gen != 1 {
				t.Fatalf("closed %q by %q: %s", v.Closed, v.PublishedBy, strings.Join(v.Events, "\n"))
			}
			s.mine(int(v.Def.D2) + 1)
			s.balance("the split from before", half/5-rules.CapacityFee(oneCoin), 12_000)
		})
	}
}

// TestCapacityCoins: the exchange's coins for buying capacity are of a kind
// that lets it change the transaction after the wallet has signed it, or
// aren't what it says, or aren't there. The wallet looks for itself, and signs
// nothing. (Found by reading: the vault would have moved to an output that no
// signed exit request is for.)
func TestCapacityCoins(t *testing.T) {
	for _, chain := range []string{"btc", "ltc"} {
		t.Run(chain, func(t *testing.T) {
			s := newSplitKind(t, chain, true)
			s.open()
			s.cashFor(oneCoin)
			var change func(*talk.CapacityOffer)
			asked := 0
			h := s.x.Handler()
			srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/capacity/commit":
					asked++
				case "/v1/capacity":
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, r)
					var off talk.CapacityOffer
					if change != nil && json.Unmarshal(rec.Body.Bytes(), &off) == nil {
						change(&off)
						json.NewEncoder(rw).Encode(off)
						return
					}
					rw.WriteHeader(rec.Code)
					rw.Write(rec.Body.Bytes())
					return
				}
				h.ServeHTTP(rw, r)
			}))
			defer srv.Close()
			s.w.Base = srv.URL
			xc := s.x.Chains[chain]
			real := xc.Coins
			older := append(append([]byte{0x76, 0xa9, 20}, make([]byte, 20)...), 0x88, 0xac) // pays to the hash of a key
			op, err := s.eng.Faucet(older, 2*oneCoin)
			s.ok(err)
			s.ok(s.eng.Mine(1))

			xc.Coins = []nodes.UTXO{{Op: op, Amt: 2 * oneCoin}}
			s.refused(s.w.Capacity(chain, oneCoin), "aren't what it said")
			change = func(o *talk.CapacityOffer) { o.Prevouts[1].Script = older }
			s.refused(s.w.Capacity(chain, oneCoin), "could still be changed")
			xc.Coins = real
			change = func(o *talk.CapacityOffer) { // a coin that isn't there
				tx, _ := nodes.ParseTxHex(o.SpliceTx)
				tx.TxIn[1].PreviousOutPoint.Index += 7
				o.Prevouts[1].Op.Index += 7
				o.SpliceTx = nodes.TxHex(tx)
			}
			s.refused(s.w.Capacity(chain, oneCoin), "can't find the coins")
			change = func(o *talk.CapacityOffer) { o.Prevouts[1].Amt++ }
			s.refused(s.w.Capacity(chain, oneCoin), "aren't what it said")
			change = func(o *talk.CapacityOffer) {
				tx, _ := nodes.ParseTxHex(o.SpliceTx)
				tx.TxIn[1].SignatureScript = []byte{0x51}
				o.SpliceTx = nodes.TxHex(tx)
			}
			s.refused(s.w.Capacity(chain, oneCoin), "could still be changed")
			if asked != 0 || len(s.vault().Splices) != 0 {
				t.Fatalf("the wallet signed something: asked %d times", asked)
			}
			change = nil
			s.ok(s.w.Capacity(chain, oneCoin))
			s.mine(1)
			s.ok(s.w.Order(chain, "buy", oneCoin/2))
		})
	}
}

// TestCapacityFailedUnheard: the exchange's buying capacity is refused on the
// chain, because an exit was in a block first, and its node's first answer
// about that gets lost. (Found by the robots: the exchange offered a split
// for coins that were never added, for good.)
func TestCapacityFailedUnheard(t *testing.T) {
	askAtOnce(t)
	s := newSplitEth(t, "eth")
	s.ok(s.w.EthOpen("eth", basics.Unit, false))
	s.mine(1)
	s.ok(s.w.Exit("eth"))
	s.ok(s.w.Capacity("eth", basics.Unit/10))
	s.ok(s.ee.MineEth(1, 0))
	v, xv := s.w.EVM["eth"].Vault, s.x.EVM["eth"].Vaults[s.w.EVM["eth"].Vault.Key()]
	fund, lost := xv.FundTx, 0
	nodes.RPCClient.Transport = onCall(func(r *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(b))
		if lost == 0 && bytes.Contains(b, []byte("eth_getTransactionReceipt")) && bytes.Contains(b, []byte(fund)) {
			lost++
			return nil, errors.New("lost")
		}
		return http.DefaultTransport.RoundTrip(r)
	})
	defer func() { nodes.RPCClient.Transport = nil }()
	for i := 0; i < 3; i++ {
		s.w.Tick()
		s.x.Tick()
	}
	if lost != 1 || s.x.EVM["eth"].C.Receipt(fund) != -1 {
		t.Fatalf("this didn't test it: lost %d answers, the deposit is at %d", lost, s.x.EVM["eth"].C.Receipt(fund))
	}
	if v.CapPending || xv.Pend != nil {
		t.Fatalf("still unfinished: the wallet waits %v, the exchange's offer %+v", v.CapPending, xv.Pend)
	}
	s.toldOf("buying capacity failed")
}

// TestDiskFullOnce: the wallet's disk is full for one save, in the middle of a
// trade. The trade is called off, and once there's room again the wallet gives
// the exchange's offer back by itself.
func TestDiskFullOnce(t *testing.T) {
	askAtOnce(t)
	run := func(s *splitEnv, order func() error, out func() bool) {
		s.t.Helper()
		s.w.SaveTo(filepath.Join(t.TempDir(), "wallet.json"))
		was, full := store.WriteStored, false
		store.WriteStored = func(path string, b []byte) error {
			if full {
				full = false
				return errors.New("there is not enough space on the disk")
			}
			return was(path, b)
		}
		defer func() { store.WriteStored = was }()
		s.w.Tick() // (the secret for the next state is in the file already)
		full = true
		s.refused(order(), "Couldn't save your wallet file")
		if out() {
			t.Fatal("the offer is still out")
		}
		s.w.Tick()
		if s.w.SaveErr != "" {
			t.Fatalf("the error is still there: %s", s.w.SaveErr)
		}
		s.ok(order())
	}
	t.Run("Bitcoin", func(t *testing.T) {
		s := newSplit(t, "btc")
		s.open()
		run(s, func() error { return s.w.Order("btc", "sell", oneCoin/10) },
			func() bool { return s.x.Vaults[s.vault().ID].Pend != nil })
	})
	t.Run("Ethereum", func(t *testing.T) {
		s := newSplitEth(t, "eth")
		s.ok(s.w.EthOpen("eth", basics.Unit, false))
		s.mine(1)
		run(s.splitEnv, func() error { return s.w.Order("eth", "sell", basics.Unit/10) },
			func() bool { return s.x.EVM["eth"].Vaults[s.w.EVM["eth"].Vault.Key()].Pend != nil })
	})
}
