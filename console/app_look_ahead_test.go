//go:build !js

package main

// The programs' rounds with a node that stops answering, and with many
// vaults (nodes/look_ahead.go). Test networks only.

import (
	"net"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/demo"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/wallet"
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
	be, ee := engine(t, "btc").(*demo.UTXOEngine), engine(t, "eth").(*demo.EthDemo).EthEngine
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	line := newNodeLine(t, be.RPCAddr())
	cfgs := map[string]nodes.UTXOConfig{"btc": be.Cfg}
	x, err := exchange.NewExchange(cfgs, map[string]string{"btc": line.addr})
	ok(err)
	xa := x.AttachEVM("eth", ee.Endpoint(), ee.Cfg.DefaultPrice)
	xs := httptest.NewServer(x.Handler())
	defer xs.Close()
	w, err := wallet.NewWallet(xs.URL, cfgs, map[string]string{"btc": be.RPCAddr()})
	ok(err)
	ok(ee.FundAddress(w.AttachEVM("eth", ee.Endpoint()), 5*basics.Unit))
	ok(ee.FundAddress(xa, 10*basics.Unit))
	op, err := be.Faucet(w.WalletScript("btc"), basics.Unit)
	ok(err)
	w.AddCoins("btc", op, basics.Unit)
	round := func() {
		t.Helper()
		ok(be.Mine(1))
		ok(ee.MineEth(1, 0))
		x.Tick()
		w.Tick()
	}
	round()
	ok(w.Open("btc", basics.Unit/2))
	ok(w.EthOpen("eth", 2*basics.Unit, false))
	round()
	round()
	ok(w.Order("btc", "sell", basics.Unit/10))
	ok(w.Order("eth", "sell", basics.Unit/10))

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
		x.Mu.Lock()
		defer x.Mu.Unlock()
		return x.Chains["btc"].Down
	}
	for i := 0; !isDown(); i++ {
		if i > 300 {
			t.Fatal("the exchange never noticed that the node doesn't answer")
		}
		time.Sleep(100 * time.Millisecond)
	}
	for i := 0; i < 4; i++ {
		at := time.Now()
		ok(w.Order("eth", []string{"sell", "buy"}[i%2], basics.Unit/100))
		if d := time.Since(at); d > 5*time.Second {
			t.Errorf("a trade on Ethereum took %s while the Bitcoin node was silent", d)
		}
	}
	at := time.Now()
	err = w.Order("btc", "sell", basics.Unit/100)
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
	x.Mu.Lock()
	for _, v := range x.Vaults {
		if !v.Exiting && v.Closed == "" {
			t.Error("the exchange missed the exit")
		}
	}
	x.Mu.Unlock()
	close(stop)
	<-stopped
	ok(w.Order("eth", "sell", basics.Unit/100))
}
