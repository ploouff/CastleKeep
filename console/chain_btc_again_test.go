//go:build !js

package main

// A home test chain forgets every waiting transaction when it stops (it keeps
// only its blocks), and public nodes drop some. What a program sent must
// still get into a block.

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/demo"
	"castlekeep-console/nodes"
	"castlekeep-console/wallet"
)

// keptEnv is an exchange and a wallet on a chain that can be stopped and
// started again.
func keptEnv(t *testing.T, chain string) (s *splitEnv, restart func()) {
	cfg := nodes.BTCConfig(goBin("btcd"))
	if chain == "ltc" {
		cfg = nodes.LtcConfig(goBin("ltcd"))
	}
	keepChain(&cfg, filepath.Join(t.TempDir(), chain), basics.FreePort())
	start := func() *demo.UTXOEngine {
		e := demo.NewUTXOEngine(cfg)
		if !e.Available {
			t.Skip(chain + "'s node isn't installed")
		}
		e.Start()
		for i := 0; !e.Snapshot().Ready; i++ {
			if n := e.Snapshot(); n.InitErr != "" || i > 600 {
				t.Fatalf("the chain didn't start: %s", n.InitErr)
			}
			time.Sleep(200 * time.Millisecond)
		}
		return e
	}
	e := start()
	t.Cleanup(func() { s.eng.Stop() })
	s = newSplitOn(t, e, chain, false)
	return s, func() {
		s.eng.Stop()
		s.eng = start()
	}
}

func TestSentAgainAfterRestart(t *testing.T) {
	old := nodes.SendAgainEvery
	nodes.SendAgainEvery = 0 // (30 s)
	defer func() { nodes.SendAgainEvery = old }()
	s, restart := keptEnv(t, "btc")
	s.ok(s.w.Open("btc", basics.Unit))
	s.mine(1)
	s.ok(s.w.Order("btc", "sell", basics.Unit/2))
	s.ok(s.w.Settle("btc"))
	wf := filepath.Join(t.TempDir(), "wallet.json")
	s.w.SaveTo(wf)

	// The computer goes off before the settlement is in a block. The wallet
	// starts again from its file; the exchange kept running.
	restart()
	w2, err := wallet.NewWallet(s.w.Base, map[string]nodes.UTXOConfig{"btc": s.eng.Cfg}, map[string]string{"btc": s.eng.RPCAddr()})
	s.ok(err)
	if _, err := w2.Load(wf); err != nil {
		t.Fatal(err)
	}
	sameRecord(t, "wallet", s.w.Record(), w2.Record())
	s.w = w2
	s.w.Tick()
	s.mine(1)
	page := wallet.NewWalletEngine(s.w, "btc", s.eng.Cfg.Info, "")
	if v := page.Snapshot().Vault; v.Status != "closed" {
		t.Fatalf("the settlement was lost with the node's memory: the vault is %q", v.Status)
	}
	s.balance("settled across a restart", -basics.Unit/2, 5000)

	// Coins sent out of the wallet, then an exit request, the same way.
	to := s.x.WalletScript("btc")
	before := s.w.Balance("btc")
	if _, err := s.w.Send(wallet.SendReq{Chain: "btc", Address: nodes.Address(to, &s.eng.Cfg.Params), Sats: basics.Unit / 10}, true); err != nil {
		t.Fatal(err)
	}
	restart()
	s.w.Tick()
	s.mine(1)
	if got := before - s.w.Balance("btc"); got < basics.Unit/10 || got > basics.Unit/10+5000 {
		t.Fatalf("sending across a restart took %d from the wallet", got)
	}
	s.ok(s.w.Open("btc", basics.Unit/4))
	s.mine(1)
	s.ok(s.w.Admin("btc", "offline", 0)) // (it would publish the newest state straight away)
	s.ok(s.w.Exit("btc"))
	restart()
	s.w.Tick()
	s.mine(1)
	if v := page.Snapshot().Vault; v.Status != "exit_window" {
		t.Fatalf("the exit request was lost with the node's memory: the vault is %q", v.Status)
	}
	if n := len(s.w.Chains["btc"].C.Sent); n != 0 {
		t.Fatalf("%d transactions in blocks are still being sent again", n)
	}
	if _, err := os.Stat(wf); err != nil {
		t.Fatal(err)
	}
}

// TestNodeSilentIsNotSpent: a node that doesn't answer for a moment must not
// be taken for "somebody took your coins". (The wallet used to write that
// down for good and never collected its share.)
func TestNodeSilentIsNotSpent(t *testing.T) {
	s := newSplit(t, "btc")
	s.ok(s.w.Open("btc", basics.Unit))
	s.mine(1)
	_, err := s.w.AddCash()
	s.ok(err)
	s.ok(s.w.Capacity("btc", basics.Unit))
	s.mine(1)
	s.ok(s.w.Order("btc", "buy", basics.Unit/10))
	s.ok(s.w.Admin("btc", "offline", 0))
	s.ok(s.w.Exit("btc"))
	s.mine(1) // the wallet's watchtower publishes its newest state
	s.mine(1)
	wc := s.w.Chains["btc"]
	v := wc.Vault
	if v.Published == nil || v.PublishedBy != "user" {
		t.Fatalf("no state was published: %q", v.Closed)
	}
	// The node answers everything but "is this coin still there?".
	real := wc.C.RPC
	wc.C.RPC = withoutTxOut(t, s.eng.RPCAddr())
	s.w.Tick()
	wc.C.RPC = real
	if v.SweepKind != "" {
		t.Fatalf("one question without an answer, and the wallet wrote down %q", v.SweepKind)
	}
	s.mine(int(v.Def.D2))
	if v.SweepKind != "user" {
		t.Fatalf("the wallet's share wasn't collected: %q", v.SweepKind)
	}
	// Collected, but the program stopped before it could write that down.
	v.SweepKind = ""
	s.w.Tick()
	if v.SweepKind != "user" {
		t.Fatalf("the wallet's own collection was taken for %q", v.SweepKind)
	}
}

// withoutTxOut is a connection to the node at addr that refuses gettxout, as
// a busy server's gateway can.
func withoutTxOut(t *testing.T, addr string) *nodes.BTCRPC {
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if bytes.Contains(b, []byte(`"gettxout"`)) {
			rw.WriteHeader(http.StatusTooManyRequests)
			return
		}
		req, _ := http.NewRequest("POST", "http://"+addr, bytes.NewReader(b))
		req.Header = r.Header.Clone()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			rw.WriteHeader(http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		rw.WriteHeader(resp.StatusCode)
		io.Copy(rw, resp.Body)
	}))
	t.Cleanup(srv.Close)
	c, err := nodes.DialChain(strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	return c.RPC
}
