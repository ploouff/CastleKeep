//go:build !js

package main

// What the exchange pays out of its own wallet (exchange_pay.go): it must
// never forget a payment, whenever it stops, and never make one twice.

import (
	"bytes"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/wire"
)

// unnoted is for a payment that nobody has to know about.
func unnoted(StarterResp) func() { return func() {} }

// atSend relays to a node and keeps the exchange's file as it is the moment
// the exchange sends a transaction: what's left if it stops right then. Unless
// it arrives, that transaction and every later one is lost.
func (e *finishEnv) atSend(node string, arrives bool, kept *[2][]byte) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if low := bytes.ToLower(b); bytes.Contains(low, []byte("sendrawtransaction")) || bytes.Contains(low, []byte("sendtransaction")) {
			if kept[0] == nil {
				file := filepath.Join(e.dir, "exchange.json")
				kept[0], _ = os.ReadFile(file)
				kept[1], _ = os.ReadFile(changesFile(file))
			}
			if !arrives {
				http.Error(w, "stopped", http.StatusBadGateway)
				return
			}
		}
		req, _ := http.NewRequest("POST", node, bytes.NewReader(b))
		req.Header = r.Header.Clone()
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	}))
	e.t.Cleanup(srv.Close)
	return srv.URL
}

// stopAtSend runs pay with the exchange's node behind atSend, and starts the
// exchange again from what its file was at that moment.
func (e *finishEnv) stopAtSend(chain string, arrives bool, pay func()) {
	e.t.Helper()
	var kept [2][]byte
	if xe := e.x.evm[chain]; xe != nil {
		xe.c.url = e.atSend(xe.c.url, arrives, &kept) // (Solana's node is asked through it too)
	} else {
		c := e.x.chains[chain].c
		lc, err := dialChain(e.atSend("http://"+map[string]*UTXOEngine{"btc": e.btc, "ltc": e.ltc}[chain].RPCAddr(), arrives, &kept))
		e.ok(err)
		c.rpc = lc.rpc
	}
	pay()
	if kept[0] == nil {
		e.t.Fatalf("%s: nothing was sent", chain)
	}
	file := filepath.Join(e.dir, "exchange.json")
	e.ok(os.WriteFile(file, kept[0], 0o600))
	if os.Remove(changesFile(file)); len(kept[1]) > 0 {
		e.ok(os.WriteFile(changesFile(file), kept[1], 0o600))
	}
	e.restart("exchange")
}

// ownCoins is what the exchange's own wallet holds, as far as it knows.
func (e *finishEnv) ownCoins(chain string) (n int64) {
	e.x.mu.Lock()
	defer e.x.mu.Unlock()
	if xe := e.x.evm[chain]; xe != nil {
		return xe.c.coins(xe.addr)
	}
	for _, u := range e.x.chains[chain].coins {
		if e.x.chains[chain].live(u) {
			n += u.amt
		}
	}
	return n
}

// TestPaymentsWrittenDown: the exchange stops the moment it sends first coins
// or starter coins, with the payment on its way or not. Back from its file it
// knows the payment: it's made once and paid for once, and asking again gets
// the same answer.
func TestPaymentsWrittenDown(t *testing.T) { paymentsWrittenDown(t, []string{"btc", "ltc", "eth"}) }
func TestPaymentsWrittenDownSolana(t *testing.T) {
	onSolana(t)
	paymentsWrittenDown(t, []string{solID})
}

func payTest(t *testing.T) *finishEnv {
	buyAtOnce(t)
	again, local := sendAgainEvery, starterLocal
	sendAgainEvery, starterLocal = 0, true
	t.Cleanup(func() { sendAgainEvery, starterLocal = again, local })
	return newFinish(t)
}

func paymentsWrittenDown(t *testing.T, chains []string) {
	e := payTest(t)
	const sats = 1_000_000
	for _, chain := range chains {
		for _, arrives := range []bool{true, false} {
			what := chain + map[bool]string{true: ", sent", false: ", not sent"}[arrives]
			e.newcomer(3)
			req := FirstReq{Account: e.w.Account, Chain: chain, Ref: newToken()[:24], Sats: sats, MaxCents: 1 << 40}
			gift := StarterReq{Account: e.w.Account, Chain: chain}
			if we := e.w.evm[chain]; we != nil {
				req.Addr, gift.Addr = we.addr, we.addr
			} else {
				req.Script = e.w.WalletScript(chain)
				gift.Script = req.Script
			}
			had := func() int64 {
				if we := e.w.evm[chain]; we != nil {
					return we.c.coins(we.addr)
				}
				var n int64
				for _, tx := range e.paidTo(chain, req.Script) {
					n += tx
				}
				return n
			}
			cash, held, firsts := e.x.Cash(e.w.Account), e.ownCoins(chain), len(e.x.firsts)
			var first FirstResp
			e.stopAtSend(chain, arrives, func() {
				var err error
				first, err = e.x.first(req)
				e.ok(err)
			})
			if len(e.x.firsts) != firsts+1 || e.x.Cash(e.w.Account) != cash-first.Cents {
				t.Fatalf("%s: back from its file the exchange has %d payments (%d before), and the wallet %d cents of %d, after paying %d",
					what, len(e.x.firsts), firsts, e.x.Cash(e.w.Account), cash, first.Cents)
			}
			e.x.Tick() // sends what wasn't
			e.mineAll()
			again, err := e.x.first(req)
			if e.ok(err); again != first {
				t.Fatalf("%s: asked again it answers %+v, not %+v", what, again, first)
			}
			e.mineAll()
			if got := had(); got != sats {
				t.Fatalf("%s: the wallet got %d, want %d", what, got, sats)
			}
			left := e.ownCoins(chain)
			if fee := held - left - sats; fee < 0 || fee > 100_000 {
				t.Fatalf("%s: the exchange had %d and counts %d after paying %d", what, held, left, sats)
			}
			e.agreeCash()

			// The same for starter coins: each wallet gets them once.
			on := int64(sats)
			_, err = e.x.starterSet(StarterSetReq{Chain: chain, Sats: &on})
			e.ok(err)
			e.stopAtSend(chain, arrives, func() {
				_, err := e.x.starterGive(gift, "")
				e.ok(err)
			})
			e.x.Tick()
			e.mineAll()
			_, err = e.x.starterGive(gift, "")
			e.refused(err, "already had its starter coins")
			if got := had(); got != 2*sats {
				t.Fatalf("%s: the wallet got %d with its starter coins, want %d", what, got, 2*sats)
			}
			if fee := left - e.ownCoins(chain) - sats; fee < 0 || fee > 100_000 {
				t.Fatalf("%s: the exchange had %d and counts %d after giving %d", what, left, e.ownCoins(chain), sats)
			}
		}
	}
}

// paidTo lists the unspent coins the exchange's transactions paid to script.
func (e *finishEnv) paidTo(chain string, script []byte) map[wire.OutPoint]int64 {
	out := map[wire.OutPoint]int64{}
	c := e.w.chains[chain].c
	for _, f := range e.x.firsts {
		out[f.Op] = 0
	}
	for _, g := range e.x.starter.given {
		if g.Chain == chain {
			h, err := chainhash.NewHashFromStr(g.Tx)
			e.ok(err)
			out[wire.OutPoint{Hash: *h}] = 0
		}
	}
	for op := range out {
		o, err := c.rpc.GetTxOut(&op.Hash, op.Index, true)
		if err != nil || o == nil || o.ScriptPubKey.Hex != hex.EncodeToString(script) {
			delete(out, op)
			continue
		}
		out[op] = int64(o.Value*1e8 + 0.5)
	}
	return out
}

// TestPaymentNeverMade: something else takes the coins (or the number, or the
// time) of a payment that was written down but not sent. The wallet gets its
// cash back, and asking again gets it the coins after all.
func TestPaymentNeverMade(t *testing.T) {
	e := payTest(t)
	const sats = 1_000_000
	for _, chain := range []string{"btc", "eth"} {
		e.newcomer(3)
		req := FirstReq{Account: e.w.Account, Chain: chain, Ref: newToken()[:24], Sats: sats, MaxCents: 1 << 40}
		if we := e.w.evm[chain]; we != nil {
			req.Addr = we.addr
		} else {
			req.Script = e.w.WalletScript(chain)
		}
		cash := e.x.Cash(e.w.Account)
		var first FirstResp
		e.stopAtSend(chain, false, func() {
			var err error
			first, err = e.x.first(req)
			e.ok(err)
		})
		e.x.mu.Lock()
		if xe := e.x.evm[chain]; xe != nil {
			it := xe.c.out.get(first.Tx)
			xe.c.out.drop(first.Tx)
			_, err := xe.c.sendRaw(map[string]string{"from": xe.addr, "to": e.w.evm[chain].c.contract, "value": "0x0"}, &TxInfo{}, "", "")
			if err != nil { // (the contract takes no plain payment: to itself then)
				_, err = xe.c.sendRaw(map[string]string{"from": xe.addr, "to": xe.addr, "value": "0x1"}, &TxInfo{}, "", "")
			}
			e.ok(err)
			xe.c.out.keep(it)
			xe.c.look(it.hash, time.Unix(1, 0))
		} else {
			xc := e.x.chains[chain]
			sent := xc.c.sent
			tx := sent[len(sent)-1]
			xc.unlearn(tx)
			xc.c.sent = sent[:len(sent)-1]
			// (it takes the oldest coins, so the same ones)
			_, err := e.x.payUTXO(xc, xc.pay, 2*sats, "a test", unnoted)
			e.ok(err)
			xc.c.keepSent(tx)
		}
		e.x.mu.Unlock()
		for i := 0; i < 8; i++ {
			e.mineAll()
			e.x.Tick()
		}
		if len(e.x.firsts) != 0 || e.x.Cash(e.w.Account) != cash {
			t.Fatalf("%s: %d payments, %d cents of %d", chain, len(e.x.firsts), e.x.Cash(e.w.Account), cash)
		}
		e.restart("exchange")
		again, err := e.x.first(req)
		if e.ok(err); again.Tx == first.Tx || e.x.Cash(e.w.Account) != cash-again.Cents {
			t.Fatalf("%s: asked again: %+v, %d cents of %d", chain, again, e.x.Cash(e.w.Account), cash)
		}
		e.x.mu.Lock()
		e.x.firsts = nil
		e.x.mu.Unlock()
		e.mineAll()
	}
}
