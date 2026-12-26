//go:build !js

package main

// The programs' rounds with a node that stops answering, and with many
// vaults (app_look_ahead.go). Test networks only.

import (
	"fmt"
	"net"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/btcsuite/btcd/chaincfg/chainhash"
)

// nodeLine passes connections on to a node until it's cut.
type nodeLine struct {
	addr, to string
	mu       sync.Mutex
	l        net.Listener
	open     map[net.Conn]bool
}

func newNodeLine(t *testing.T, to string) *nodeLine {
	n := &nodeLine{to: to, open: map[net.Conn]bool{}}
	n.join(t)
	t.Cleanup(n.cut)
	return n
}

func (n *nodeLine) join(t *testing.T) {
	t.Helper()
	at := n.addr
	if at == "" {
		at = "127.0.0.1:0"
	}
	l, err := net.Listen("tcp", at)
	if err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	n.l, n.addr = l, l.Addr().String()
	n.mu.Unlock()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go n.pass(l, c)
		}
	}()
}

func (n *nodeLine) pass(l net.Listener, c net.Conn) {
	defer c.Close()
	d, err := net.Dial("tcp", n.to)
	if err != nil {
		return
	}
	defer d.Close()
	n.mu.Lock()
	if n.l != l {
		n.mu.Unlock()
		return
	}
	n.open[c], n.open[d] = true, true
	n.mu.Unlock()
	done := make(chan bool, 2)
	pipe := func(to, from net.Conn) {
		buf := make([]byte, 32<<10)
		for {
			k, err := from.Read(buf)
			if k > 0 {
				if _, err := to.Write(buf[:k]); err != nil {
					break
				}
			}
			if err != nil {
				break
			}
		}
		done <- true
	}
	go pipe(d, c)
	go pipe(c, d)
	<-done
	n.mu.Lock()
	delete(n.open, c)
	delete(n.open, d)
	n.mu.Unlock()
}

func (n *nodeLine) cut() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.l == nil {
		return
	}
	n.l.Close()
	n.l = nil
	for c := range n.open {
		c.Close()
	}
	n.open = map[net.Conn]bool{}
}

// TestNodeDown: while the Bitcoin node doesn't answer the exchange, trades on
// Ethereum go on as usual, one on Bitcoin gets a clear answer at once, and
// afterwards everything carries on, including an exit it missed.
func TestNodeDown(t *testing.T) {
	be, ee := engine(t, "btc").(*UTXOEngine), engine(t, "eth").(*EthEngine)
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	line := newNodeLine(t, be.RPCAddr())
	cfgs := map[string]UTXOConfig{"btc": be.cfg}
	x, err := NewExchange(cfgs, map[string]string{"btc": line.addr})
	ok(err)
	xa := x.AttachEVM("eth", ee.Endpoint(), ee.cfg.DefaultPrice)
	xs := httptest.NewServer(x.Handler())
	defer xs.Close()
	w, err := NewWallet(xs.URL, cfgs, map[string]string{"btc": be.RPCAddr()})
	ok(err)
	ok(ee.FundAddress(w.AttachEVM("eth", ee.Endpoint()), 5*unit))
	ok(ee.FundAddress(xa, 10*unit))
	op, err := be.Faucet(w.WalletScript("btc"), unit)
	ok(err)
	w.AddCoins("btc", op, unit)
	round := func() {
		t.Helper()
		ok(be.Mine(1))
		ok(ee.MineEth(1, 0))
		x.Tick()
		w.Tick()
	}
	round()
	ok(w.Open("btc", unit/2))
	ok(w.EthOpen("eth", 2*unit, false))
	round()
	round()
	ok(w.Order("btc", "sell", unit/10))
	ok(w.EthOrder("eth", "sell", unit/10))

	line.cut()
	stop, stopped := make(chan bool), make(chan bool)
	go func() { // its rounds go on, as in the real program
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			case <-time.After(200 * time.Millisecond):
				x.Tick()
			}
		}
	}()
	isDown := func() bool {
		x.mu.Lock()
		defer x.mu.Unlock()
		return x.chains["btc"].down
	}
	for i := 0; !isDown(); i++ {
		if i > 300 {
			t.Fatal("the exchange never noticed that the node doesn't answer")
		}
		time.Sleep(100 * time.Millisecond)
	}
	for i := 0; i < 4; i++ {
		at := time.Now()
		ok(w.EthOrder("eth", []string{"sell", "buy"}[i%2], unit/100))
		if d := time.Since(at); d > 5*time.Second {
			t.Errorf("a trade on Ethereum took %s while the Bitcoin node was silent", d)
		}
	}
	at := time.Now()
	err = w.Order("btc", "sell", unit/100)
	if d := time.Since(at); err == nil || d > 8*time.Second {
		t.Errorf("a trade on Bitcoin without its node: %v, after %s", err, d)
	} else {
		t.Log("on Bitcoin: ", err)
		if !strings.Contains(err.Error(), "node") {
			t.Errorf("that doesn't say why: %v", err)
		}
	}
	ok(w.Exit("btc")) // (the wallet's own node still answers)
	ok(be.Mine(1))

	line.join(t)
	for i := 0; isDown(); i++ {
		if i > 600 {
			t.Fatal("the exchange never noticed that the node answers again")
		}
		time.Sleep(100 * time.Millisecond)
	}
	x.Tick()
	x.mu.Lock()
	for _, v := range x.vaults {
		if !v.exiting && v.closed == "" {
			t.Error("the exchange missed the exit")
		}
	}
	x.mu.Unlock()
	close(stop)
	<-stopped
	ok(w.EthOrder("eth", "sell", unit/100))
}

// TestTurns: every vault gets its turn, soon enough.
func TestTurns(t *testing.T) {
	names := func(n int) (out []string) {
		for i := 0; i < n; i++ {
			out = append(out, fmt.Sprintf("v%d", i))
		}
		return
	}
	now := time.Unix(1_800_000_000, 0)
	for _, n := range []int{0, 1, 7, 8, 9, 50, 301} {
		for _, window := range []int64{60, 600, 3600, 86400} {
			var r turns
			last := map[string]time.Time{}
			start, most, longest := now, publicTurn(n, window), time.Duration(0)
			for ; now.Sub(start) < time.Duration(window)*time.Second*2; now = now.Add(time.Second) {
				got := r.next(names(n), most, 4*time.Second, now)
				if len(got) > max(most, 0) {
					t.Fatalf("%d vaults: %d at a time, more than %d", n, len(got), most)
				}
				for _, name := range got {
					from, seen := last[name]
					if !seen {
						from = start
					}
					longest = max(longest, now.Sub(from))
					last[name] = now
				}
			}
			if len(last) != n {
				t.Errorf("%d vaults, window %d s: only %d got a turn", n, window, len(last))
			}
			if longest > time.Duration(window)*time.Second*2/5 {
				t.Errorf("%d vaults, window %d s: one waited %s", n, window, longest)
			}
		}
	}
	// some go and others come: the turns carry on
	var r turns
	all, seen := names(100), map[string]bool{}
	for i := 0; i < 30; i++ {
		for _, n := range r.next(append([]string(nil), all[i:]...), 5, 0, now) {
			seen[n] = true
		}
	}
	for _, n := range all[30:] {
		if !seen[n] {
			t.Errorf("%s never got a turn", n)
		}
	}
}

// TestTowerAsks: the watchtower looks for the exit requests, not for every
// old state, unless the wallet is an old one that didn't say which is which.
func TestTowerAsks(t *testing.T) {
	id := func(b byte) string { return chainhash.Hash{b}.String() }
	v := &TowerUTXOVault{Gens: []*TowerGen{{ExitTxid: id(1)}, {ExitTxid: id(2)}, {ExitTxid: "nonsense"}}}
	for i := byte(0); i < 40; i++ {
		v.Breaches = append(v.Breaches, &TowerBreach{StateTxid: id(100 + i), Exit: id(1 + i%3)})
	}
	if got := v.asks(); len(got) != 3 { // (the third exit request is in no Gens)
		t.Errorf("it looks for %d transactions, not 3", len(got))
	}
	v.Breaches = append(v.Breaches, &TowerBreach{StateTxid: id(200)}, &TowerBreach{StateTxid: id(201), Sent: "x"})
	got := v.asks()
	if len(got) != 4 || got[3] != (chainhash.Hash{200}) {
		t.Errorf("with one from an old wallet it looks for %v", got)
	}
}
