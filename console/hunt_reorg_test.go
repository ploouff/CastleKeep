//go:build !js

package main

// Blocks that are replaced: now and then a real network's newest block (or the
// last few) loses to another chain of blocks, and what was in it waits again.
// A robot trades with one wallet and one exchange on the local Bitcoin chain
// while that keeps happening, leaves its vault, and then the coins and cash
// must add up. For longer (up to 120 rounds, about 40 seconds):
//
//	set CASTLEKEEP_HUNT_REORG=1m
//	go test -run TestReorg -timeout 60m -v

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/demo"
	"castlekeep-console/rules"

	"github.com/btcsuite/btcd/blockchain"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
)

// reorg replaces the last n blocks with n+1 empty ones.
func reorg(t *testing.T, e *demo.UTXOEngine, n int) {
	t.Helper()
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	tip := e.Height()
	hash, err := e.RPC.GetBlockHash(tip - int64(n))
	ok(err)
	prev, err := e.RPC.GetBlockHeader(hash)
	ok(err)
	at := prev.Timestamp
	for i := 0; i <= n; i++ {
		h := tip - int64(n) + 1 + int64(i)
		sig, err := txscript.NewScriptBuilder().AddInt64(h).AddInt64(time.Now().UnixNano()).Script()
		ok(err)
		cb := wire.NewMsgTx(1)
		cb.AddTxIn(wire.NewTxIn(&wire.OutPoint{Index: wire.MaxPrevOutIndex}, sig, nil))
		cb.AddTxOut(wire.NewTxOut(0, []byte{txscript.OP_TRUE}))
		if at = at.Add(time.Second); at.Before(time.Now().Add(-time.Hour)) {
			at = time.Now().Add(-time.Hour).Truncate(time.Second)
		}
		b := wire.NewMsgBlock(&wire.BlockHeader{Version: 0x20000000, PrevBlock: *hash, MerkleRoot: cb.TxHash(), Timestamp: at, Bits: prev.Bits})
		ok(b.AddTransaction(cb))
		for target := blockchain.CompactToBig(b.Header.Bits); ; b.Header.Nonce++ {
			id := b.BlockHash()
			if blockchain.HashToBig(&id).Cmp(target) <= 0 {
				break
			}
		}
		var raw bytes.Buffer
		ok(b.Serialize(&raw))
		why, err := e.RPC.RawRequest("submitblock", []json.RawMessage{basics.JSONStr(hex.EncodeToString(raw.Bytes()))})
		if ok(err); string(why) != "null" {
			ok(errors.New(string(why)))
		}
		id := b.BlockHash()
		hash = &id
	}
	best, err := e.RPC.GetBestBlockHash()
	ok(err)
	if *best != (chainhash.Hash)(*hash) {
		t.Fatalf("the other chain didn't win: height %d", e.Height())
	}
}

func TestReorg(t *testing.T) {
	long := 8 * time.Second
	if s := os.Getenv("CASTLEKEEP_HUNT_REORG"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil {
			t.Fatal(err)
		}
		long = d
	}
	seed := time.Now().UnixNano() % 1e9
	if s := os.Getenv("CASTLEKEEP_HUNT_SEED"); s != "" {
		seed, _ = strconv.ParseInt(s, 10, 64)
	}
	t.Logf("seed %d", seed)
	askAtOnce(t)
	rnd := rand.New(rand.NewSource(seed))
	end := time.Now().Add(long)
	rounds, done := 0, map[string]int{}
	for ; !t.Failed() && rounds < 120 && (rounds == 0 || time.Now().Before(end)); rounds++ { // (the test chain's coins run out)
		s := newSplitKind(t, "btc", rnd.Intn(2) == 0)
		wc, xc := s.w.Chains["btc"], s.x.Chains["btc"]
		wc.C.SentLook, xc.C.SentLook = time.Time{}, time.Time{}
		price := xc.Price
		var steps []string
		say := func(f string, a ...any) {
			steps = append(steps, fmt.Sprintf("%d ", s.eng.Height())+fmt.Sprintf(f, a...))
		}
		tick := func() {
			s.x.Tick()
			s.w.Tick()
		}
		mine := func(n int) {
			for ; n > 0; n-- {
				s.ok(s.eng.Mine(1))
				tick()
			}
		}
		have := func() (sum int64) {
			for _, u := range xc.Coins {
				if xc.Live(u) {
					sum += u.Amt
				}
			}
			return
		}
		x0, cash0, added, trades, caps := have(), s.x.Cash(s.w.Account), int64(0), int64(0), int64(0)
		n := 15 + rnd.Intn(30)
		for i := 0; i < n; i++ {
			var err error
			what := ""
			sats := 1000 + int64(rnd.Intn(basics.Unit/5))
			switch k := rnd.Intn(20); {
			case k < 3:
				what, err = "lock", s.lock(100_000+int64(rnd.Intn(basics.Unit)))
			case k < 8:
				what = "order " + []string{"buy", "sell"}[rnd.Intn(2)]
				if err = s.w.Order("btc", what[6:], sats); err == nil {
					trades++
				}
			case k < 10:
				if what, err = "capacity", s.w.Capacity("btc", sats); err == nil {
					caps += rules.CapacityFee(sats)
				}
			case k < 11:
				what = "cash"
				before := s.x.Cash(s.w.Account)
				_, err = s.w.AddCash()
				added += s.x.Cash(s.w.Account) - before
			case k < 12 && rnd.Intn(2) == 0:
				what, err = "settle", s.w.Settle("btc")
			case k < 13 && rnd.Intn(3) == 0:
				what, err = "exit", s.w.Exit("btc")
			case k < 16:
				n := 1 + rnd.Intn(3)
				if s.eng.Height()-s.from >= int64(n) {
					what = fmt.Sprintf("reorg %d", n)
					reorg(t, s.eng, n)
					tick()
				}
			default:
				what = "mine"
				mine(1 + rnd.Intn(2))
			}
			if what == "" {
				continue
			}
			say("%s %d: %v", what, sats, err)
			if err == nil {
				done[strings.Fields(what)[0]]++
			}
		}
		mine(2)
		if v := wc.Vault; v != nil && v.Closed == "" {
			if rnd.Intn(2) == 0 {
				say("settle: %v", s.w.Settle("btc"))
			}
			mine(1)
			if v.Closed == "" {
				say("exit: %v", s.w.Exit("btc"))
				mine(2)
				if rnd.Intn(2) == 0 {
					reorg(t, s.eng, 1)
					tick()
					mine(1)
				}
				s.ok(s.eng.Mine(int(v.Def.Delay)))
				tick()
				if v.Closed == "" {
					say("claim: %v", s.w.Claim("btc"))
				}
				mine(2)
			}
		}
		s.ok(s.eng.Mine(30)) // what waits for its delay
		tick()
		mine(2)
		mineD, theirs := s.w.Balance("btc")-s.start, have()-x0
		if both := mineD + theirs; both > 0 || both < -60_000 {
			t.Errorf("you %+d, the exchange %+d: %+d together", mineD, theirs, both)
		}
		up := s.x.Cash(s.w.Account) - cash0 - added
		if mineD >= 0 {
			up += basics.OrderCost(mineD, price)
		} else {
			up -= basics.OrderCost(-mineD, price)
		}
		if fees := trades + 2 + basics.OrderCost(60_000+caps, price); up < -fees || up > 0 {
			t.Errorf("you gained %s with fees of at most %s", basics.FmtUSD(up), basics.FmtUSD(fees))
		}
		if v := wc.Vault; v != nil && v.Closed == "" {
			t.Errorf("the vault is still open")
		}
		if t.Failed() {
			t.Logf("round %d:\n%s", rounds, strings.Join(steps, "\n"))
			if v := wc.Vault; v != nil {
				t.Logf("the wallet's vault %s, closed %q:\n%s", v.ID, v.Closed, strings.Join(v.Events, "\n"))
				if xv := s.x.Vaults[v.ID]; xv != nil {
					t.Logf("the exchange's, closed %q:\n%s", xv.Closed, strings.Join(xv.Events, "\n"))
				}
			}
		}
	}
	t.Logf("%d rounds, done: %v", rounds, done)
}

// TestReorgEthereum: the block with the deposit is gone, and the exchange
// doesn't trade on a vault that isn't there. (The test node forgets what was
// in the block; on a real network it waits and gets into another one, here by
// sending it again.)
func TestReorgEthereum(t *testing.T) {
	s := newSplitEth(t, "eth")
	snap, err := s.ee.CallStr("evm_snapshot")
	s.ok(err)
	s.ok(s.w.EthOpen("eth", basics.Unit, false))
	s.mine(1)
	s.ok(s.w.Order("eth", "sell", basics.Unit/10))
	_, err = s.ee.Call("evm_revert", snap)
	s.ok(err)
	s.refused(s.w.Order("eth", "sell", basics.Unit/10), "was replaced by another")
	s.refused(s.w.Capacity("eth", basics.Unit/10), "was replaced by another")
	if _, exch, n, _ := s.w.EthVault("eth"); n != 2 || exch != basics.Unit/10 {
		t.Fatalf("%d states, the exchange's side %d", n, exch)
	}
}
