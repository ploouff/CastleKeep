//go:build !js

package main

// Saving and restarting: the exchange and two wallets save to files, stop in
// the middle of trading (with an order resting in the book), start again from
// the files, and carry on: the resting order fills, and the exchange's
// watchtower still catches an old state using a secret it had saved.

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/demo"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/wallet"
)

func TestSaveBitcoin(t *testing.T)  { runSave(t, "btc") }
func TestSaveLitecoin(t *testing.T) { runSave(t, "ltc") }
func TestSaveEthereum(t *testing.T) { runSave(t, "eth") }
func TestSaveBase(t *testing.T)     { runSave(t, "base") }
func TestSaveSolana(t *testing.T)   { runSave(t, "sol") }
func TestSaveEthereumQuantum(t *testing.T) {
	bookPQ = true
	defer func() { bookPQ = false }()
	runSave(t, "eth")
}

// restart builds a new exchange and new wallets from the saved files, the way
// the programs do when they start again, and points the test at them.
func (e *bookEnv) restart(dir string, owner *testing.T) {
	t := e.t
	t.Helper()
	cfgs, rpc := map[string]nodes.UTXOConfig{}, map[string]string{}
	var ee *nodes.EthEngine
	if nodes.IsEVM(e.chain) {
		ee = engine(t, e.chain).(*demo.EthDemo).EthEngine
	} else {
		ue := engine(t, e.chain).(*demo.UTXOEngine)
		cfgs[e.chain], rpc[e.chain] = ue.Cfg, ue.RPCAddr()
	}
	x, err := exchange.NewExchange(cfgs, rpc)
	e.ok(err)
	if ee != nil {
		x.AttachEVM(e.chain, ee.Endpoint(), ee.Cfg.DefaultPrice)
	}
	loaded, err := x.Load(filepath.Join(dir, "exchange.json"))
	e.ok(err)
	if !loaded {
		t.Fatal("the exchange's file wasn't there")
	}
	sameRecord(t, "exchange", e.x.Record(), x.Record())
	srv := httptest.NewServer(x.Handler())
	owner.Cleanup(srv.Close) // lives as long as the whole test, not just a sub-test
	for _, p := range []struct {
		name string
		w    **wallet.Wallet
	}{{"alice", &e.alice}, {"bob", &e.bob}} {
		nw, err := wallet.NewWallet(srv.URL, cfgs, rpc)
		e.ok(err)
		if ee != nil {
			nw.AttachEVM(e.chain, ee.Endpoint())
		}
		loaded, err := nw.Load(filepath.Join(dir, p.name+".json"))
		e.ok(err)
		if !loaded {
			t.Fatalf("%s's file wasn't there", p.name)
		}
		sameRecord(t, p.name, (*p.w).Record(), nw.Record())
		nw.SaveTo(filepath.Join(dir, p.name+".json"))
		*p.w = nw
	}
	x.SaveTo(filepath.Join(dir, "exchange.json"))
	e.x = x
}

// keptWhileAway starts the exchange and each wallet once with none of the
// chains running (as with "chains -coins eth" after using signet), lets them
// save, then loads that file with the chain running again: the keys, coins and
// vaults must all still be there, exactly as before.
func (e *bookEnv) keptWhileAway(dir string) {
	t := e.t
	t.Helper()
	cfgs, rpc := map[string]nodes.UTXOConfig{}, map[string]string{}
	var ee *nodes.EthEngine
	if nodes.IsEVM(e.chain) {
		ee = engine(t, e.chain).(*demo.EthDemo).EthEngine
	} else {
		ue := engine(t, e.chain).(*demo.UTXOEngine)
		cfgs[e.chain], rpc[e.chain] = ue.Cfg, ue.RPCAddr()
	}
	away := t.TempDir()
	load := func(x *exchange.Exchange, path string) *exchange.Exchange {
		loaded, err := x.Load(path)
		e.ok(err)
		if !loaded {
			t.Fatalf("%s wasn't there", path)
		}
		return x
	}
	full := func() *exchange.Exchange {
		x, err := exchange.NewExchange(cfgs, rpc)
		e.ok(err)
		if ee != nil {
			x.AttachEVM(e.chain, ee.Endpoint(), ee.Cfg.DefaultPrice)
		}
		return x
	}
	bare, err := exchange.NewExchange(nil, nil)
	e.ok(err)
	load(bare, filepath.Join(dir, "exchange.json")).SaveTo(filepath.Join(away, "exchange.json"))
	sameRecord(t, "exchange", load(full(), filepath.Join(dir, "exchange.json")).Record(),
		load(full(), filepath.Join(away, "exchange.json")).Record())

	for _, name := range []string{"alice", "bob"} {
		loadW := func(w *wallet.Wallet, path string) *wallet.Wallet {
			loaded, err := w.Load(path)
			e.ok(err)
			if !loaded {
				t.Fatalf("%s wasn't there", path)
			}
			return w
		}
		fullW := func() *wallet.Wallet {
			w, err := wallet.NewWallet("http://127.0.0.1:1", cfgs, rpc)
			e.ok(err)
			if ee != nil {
				w.AttachEVM(e.chain, ee.Endpoint())
			}
			return w
		}
		bareW, err := wallet.NewWallet("http://127.0.0.1:1", nil, nil)
		e.ok(err)
		loadW(bareW, filepath.Join(dir, name+".json")).SaveTo(filepath.Join(away, name+".json"))
		sameRecord(t, name, loadW(fullW(), filepath.Join(dir, name+".json")).Record(),
			loadW(fullW(), filepath.Join(away, name+".json")).Record())
	}
}

// sameRecord checks that what was loaded saves exactly as before.
func sameRecord(t *testing.T, who string, before, after any) {
	t.Helper()
	a, _ := json.Marshal(before)
	b, _ := json.Marshal(after)
	if string(a) != string(b) {
		t.Fatalf("%s after a restart differs from before:\nbefore %s\nafter  %s", who, a, b)
	}
}

func runSave(t *testing.T, chain string) {
	root := t
	e := newBookEnv(t, chain)
	dir := t.TempDir()
	e.x.SaveTo(filepath.Join(dir, "exchange.json"))
	e.alice.SaveTo(filepath.Join(dir, "alice.json"))
	e.bob.SaveTo(filepath.Join(dir, "bob.json"))
	e.open(e.alice)
	e.open(e.bob)
	e.mine()
	e.capacity(e.bob)
	e.mine()
	e.mine()
	p := e.price - e.price/20

	// Before the restart: Alice sells some straight to the exchange, then
	// puts a sell order in the book that nobody has matched yet.
	if nodes.IsEVM(chain) {
		e.ok(e.alice.Order(e.chain, "sell", 10_000_000))
	} else {
		e.ok(e.alice.Order(chain, "sell", 10_000_000))
	}
	_, err := e.alice.PlaceOrder(chain, "sell", p, 30_000_000)
	e.ok(err)
	e.cash(e.bob, basics.OrderCost(20_000_000, p))
	e.mine()
	aliceShare := e.share(e.alice)

	e.restart(dir, t)

	t.Run("BookCarriesOn", func(t *testing.T) {
		e.t = t
		book, err := e.bob.Book(chain)
		e.ok(err)
		if len(book.Asks) != 1 || book.Asks[0].Sats != 30_000_000 {
			t.Fatalf("Alice's order didn't survive the restart: %+v", book.Asks)
		}
		before := e.share(e.bob)
		_, err = e.bob.PlaceOrder(chain, "buy", p, 20_000_000)
		e.ok(err)
		e.expectShare("Bob", e.bob, before) // her price is under the coin's, so she signs first (exchange/book_pairs.go)
		e.restart(dir, root)
		e.bob.Tick() // his side still waits
		e.expectShare("Bob", e.bob, before)
		e.alice.Tick() // Alice's restarted wallet signs her side against her saved order
		e.expectShare("Alice", e.alice, aliceShare-20_000_000)
		e.bob.Tick()
		e.expectShare("Bob", e.bob, before+20_000_000)
	})

	t.Run("RestartAgainMidway", func(t *testing.T) {
		e.t = t
		e.mine()
		e.restart(dir, root) // a second restart, after the fill, must load cleanly too
	})

	t.Run("KeptWhileNotRunning", func(t *testing.T) {
		e.t = t
		e.keptWhileAway(dir)
	})

	if nodes.IsEVM(chain) {
		t.Run("SettleAfterRestart", func(t *testing.T) {
			e.t = t
			e.ok(e.alice.Settle(e.chain))
			e.mine()
			if _, _, _, closed := e.alice.EthVault(e.chain); closed != "settled" {
				t.Fatalf("Alice's vault: %q", closed)
			}
		})
		return
	}

	t.Run("WatchtowerUsesSavedSecrets", func(t *testing.T) {
		e.t = t
		// Alice publishes an old state. The exchange revoked it before the
		// restarts, so it only has her secret from its saved file.
		e.ok(e.alice.Exit(chain))
		e.ok(e.alice.Cheat(chain))
		e.mine()
		e.mine()
		var kind string
		for _, v := range e.x.Vaults {
			if v.Account == e.alice.Account {
				kind = v.SweepKind
			}
		}
		if kind != "exchange-penalty" {
			t.Fatalf("the restarted exchange's sweep: %q, want exchange-penalty", kind)
		}
	})
}

// A kept test chain starts again where it was: same blocks, same faucet key,
// and the faucet doesn't try to spend a coinbase it already spent.
func TestKeptChainRestarts(t *testing.T) {
	cfg := nodes.BTCConfig(goBin("btcd"))
	keepChain(&cfg, filepath.Join(t.TempDir(), "btc"), 0)
	start := func() *demo.UTXOEngine {
		e := demo.NewUTXOEngine(cfg)
		if !e.Available {
			t.Skip("btcd isn't installed")
		}
		e.Start()
		t.Cleanup(e.Stop)
		for i := 0; ; i++ {
			s := e.Snapshot()
			if s.Ready {
				return e
			}
			if s.InitErr != "" || i > 600 {
				t.Fatalf("the chain didn't start: %s", s.InitErr)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	e := start()
	c, err := nodes.DialChain(e.RPCAddr())
	fineOn(t, err)
	tag := c.Tag()
	if _, err := e.Faucet(append([]byte{0x51, 0x20}, basics.Xonly(e.Miner)...), basics.Unit); err != nil { // any address will do
		t.Fatal(err)
	}
	e.Mine(1)
	h := e.Snapshot().Height
	e.Stop()

	e = start()
	c, err = nodes.DialChain(e.RPCAddr())
	fineOn(t, err)
	if got := c.Tag(); got != tag {
		t.Fatalf("a different chain after the restart: %s, want %s", got, tag)
	}
	if got := e.Snapshot().Height; got != h {
		t.Fatalf("height %d after the restart, want %d", got, h)
	}
	if _, err := e.Faucet(append([]byte{0x51, 0x20}, basics.Xonly(e.Miner)...), basics.Unit); err != nil {
		t.Fatalf("the faucet after a restart: %v", err)
	}
}

func fineOn(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
