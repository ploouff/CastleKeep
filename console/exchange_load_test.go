//go:build !js

package main

// Many wallets at one exchange and one watchtower at the same time: each has
// a vault on Bitcoin and one on Ethereum, trades, places and cancels orders
// and reads what its page shows, every second or two, while the programs do
// their own rounds and save. Afterwards the cash and the vaults have to add up.
// CASTLEKEEP_LOAD=300 runs it with 300 wallets and CASTLEKEEP_LOAD_SECS for
// longer; it prints how long everything took. Test networks only.

import (
	"errors"
	"fmt"
	"math/rand"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

var anyNumber = regexp.MustCompile(`[0-9][0-9.,]*`)

// took keeps how long each kind of thing takes.
type took struct {
	mu   sync.Mutex
	d    map[string][]time.Duration
	errs map[string]int
}

func (k *took) do(kind string, f func() error) error {
	t := time.Now()
	err := f()
	k.mu.Lock()
	defer k.mu.Unlock()
	k.d[kind] = append(k.d[kind], time.Since(t))
	if err != nil {
		k.errs[kind+": "+anyNumber.ReplaceAllString(err.Error(), "N")]++
	}
	return err
}

func (k *took) String() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	var kinds []string
	for n := range k.d {
		kinds = append(kinds, n)
	}
	sort.Strings(kinds)
	var b strings.Builder
	fmt.Fprintf(&b, "%-18s %7s %9s %9s %9s\n", "", "times", "half", "95%", "longest")
	for _, n := range kinds {
		d := k.d[n]
		sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
		ms := func(x time.Duration) string { return fmt.Sprintf("%.1f ms", float64(x.Microseconds())/1000) }
		fmt.Fprintf(&b, "%-18s %7d %9s %9s %9s\n", n, len(d), ms(d[len(d)/2]), ms(d[len(d)*95/100]), ms(d[len(d)-1]))
	}
	return b.String()
}

func TestManyWallets(t *testing.T) {
	n, secs := int(envInt("CASTLEKEEP_LOAD", 12)), envInt("CASTLEKEEP_LOAD_SECS", 6)
	if n > 20 { // (it looks at everything after every save)
		checkSaves = false
		defer func() { checkSaves = true }()
	}
	be, ee := engine(t, "btc").(*UTXOEngine), engine(t, "eth").(*EthEngine)
	dir := t.TempDir()
	cfgs, rpc := map[string]UTXOConfig{"btc": be.cfg}, map[string]string{"btc": be.RPCAddr()}
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	x, err := NewExchange(cfgs, rpc)
	ok(err)
	xa := x.AttachEVM("eth", ee.Endpoint(), ee.cfg.DefaultPrice)
	xf, tf := filepath.Join(dir, "exchange.json"), filepath.Join(dir, "watchtower.json")
	x.SaveTo(xf)
	x.Shared()
	lim := DefaultLimits()
	lim.PerAddress, lim.PerAddressBurst, lim.Accounts, lim.NewPerAddressPerDay = 1e6, 1e6, 1e6, 1e6
	x.SetLimits(lim)
	xs := httptest.NewServer(x.Handler())
	t.Cleanup(xs.Close)
	tw, err := NewTower(cfgs, rpc)
	ok(err)
	tw.AttachEVM("eth", ee.Endpoint())
	tw.SaveTo(tf)
	ts := httptest.NewServer(tw.Handler())
	t.Cleanup(ts.Close)
	op, err := be.Faucet(x.WalletScript("btc"), 5*unit)
	ok(err)
	x.AddCoins("btc", op, 5*unit)
	ok(ee.FundAddress(xa, 100*unit))

	start := time.Now()
	ws := make([]*Wallet, n)
	btc := 0
	for i := range ws {
		w, err := NewWallet(xs.URL, cfgs, rpc)
		ok(err)
		ok(ee.FundAddress(w.AttachEVM("eth", ee.Endpoint()), 5*unit))
		if amt := int64(unit / 2); btc == i {
			if op, err := be.Faucet(w.WalletScript("btc"), amt); err == nil {
				w.AddCoins("btc", op, amt)
				btc++
			}
		}
		ws[i] = w
	}
	ok(be.Mine(1))
	ok(ee.MineEth(1, 0))
	k := &took{d: map[string][]time.Duration{}, errs: map[string]int{}}
	all := func(what string, f func(i int, w *Wallet) error) { // all wallets, 16 at a time
		var wg sync.WaitGroup
		slots := make(chan struct{}, 16)
		for i, w := range ws {
			i, w := i, w
			wg.Add(1)
			slots <- struct{}{}
			go func() {
				defer func() { <-slots; wg.Done() }()
				k.do(what, func() error { return f(i, w) })
			}()
		}
		wg.Wait()
	}
	all("0 tower", func(i int, w *Wallet) error { w.UseTower(ts.URL); return nil })
	all("0 cash", func(i int, w *Wallet) error { _, err := w.AddCash(); return err })
	all("0 lock BTC", func(i int, w *Wallet) error {
		if i >= btc {
			return nil
		}
		return w.Open("btc", 30_000_000)
	})
	all("0 lock ETH", func(i int, w *Wallet) error { return w.EthOpen("eth", 2*unit, false) })
	for i := 0; i < 3; i++ {
		ok(be.Mine(1))
		ok(ee.MineEth(1, 0))
		x.Tick()
		all("0 agree", func(i int, w *Wallet) error { w.Tick(); return nil })
	}
	all("0 first sale", func(i int, w *Wallet) error { // so there is something to buy back
		err := w.EthOrder("eth", "sell", unit)
		if i < btc {
			err = errors.Join(err, w.Order("btc", "sell", 10_000_000))
		}
		return err
	})
	t.Logf("%d wallets, %d with a Bitcoin vault, ready in %v", n, btc, time.Since(start).Round(time.Millisecond))

	stop := make(chan struct{})
	time.AfterFunc(time.Duration(secs)*time.Second, func() { close(stop) })
	var wg sync.WaitGroup
	every := func(d time.Duration, f func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			time.Sleep(time.Duration(rand.Int63n(int64(d))))
			for {
				select {
				case <-stop:
					return
				case <-time.After(d):
					f()
				}
			}
		}()
	}
	every(3*time.Second, func() { k.do("round: exchange", func() error { x.Tick(); return nil }) })
	every(3*time.Second, func() { k.do("round: tower", func() error { tw.Tick(); return nil }) })
	every(4*time.Second, func() { ok2(t, be.Mine(1)); ok2(t, ee.MineEth(1, 0)) })
	for i, w := range ws {
		w, rnd, hasBTC := w, rand.New(rand.NewSource(int64(i))), i < btc
		every(2*time.Second, func() { w.Tick() })
		every(2*time.Second, func() { // what an open page asks for
			k.do("page", func() error {
				w.mu.Lock()
				defer w.mu.Unlock()
				var info InfoResp
				var book BookResp
				return errors.Join(w.look("/v1/info", InfoReq{"eth"}, &info), w.look("/v1/book", BookReq{"eth", w.Account}, &book))
			})
		})
		var mine []int
		every(1500*time.Millisecond, func() {
			chain, order := "eth", w.EthOrder
			amt := int64(1+rnd.Intn(20)) * unit / 1000
			if hasBTC && rnd.Intn(2) == 0 {
				chain, amt = "btc", amt/50
				order = func(chain, side string, sats int64) error { return w.Order(chain, side, sats) }
			}
			side := []string{"sell", "buy"}[rnd.Intn(2)]
			switch p := rnd.Intn(10); {
			case p < 6:
				k.do("trade "+chain, func() error { return order(chain, side, amt) })
			case p < 9:
				k.do("limit order", func() error {
					x.mu.Lock()
					price, _, _ := x.priceOf(chain)
					x.mu.Unlock()
					price = roundPrice(price + price*int64(rnd.Intn(200)-100)/10000)
					id, err := w.PlaceOrder(chain, side, price, amt)
					if err == nil {
						mine = append(mine, id)
					}
					return err
				})
			case len(mine) > 0:
				id := mine[0]
				mine = mine[1:]
				k.do("cancel", func() error { return w.CancelOrder(id) })
			}
		})
	}
	wg.Wait()
	t.Log("\n" + k.String())
	var bad []string
	for e, c := range k.errs {
		bad = append(bad, fmt.Sprintf("%4d × %s", c, e))
	}
	sort.Sort(sort.Reverse(sort.StringSlice(bad)))
	t.Log("refused:\n" + strings.Join(bad, "\n"))
	for _, f := range []string{xf, changesFile(xf), tf, changesFile(tf)} {
		if info, err := os.Stat(f); err == nil {
			t.Logf("%s: %.2f MB", filepath.Base(f), float64(info.Size())/1e6)
		}
	}
	// What's in the files is what the programs know, stopped now or later.
	again := func(when string) {
		x2, err := NewExchange(cfgs, rpc)
		ok(err)
		x2.AttachEVM("eth", ee.Endpoint(), ee.cfg.DefaultPrice)
		if loaded, err := x2.Load(xf); err != nil || !loaded {
			t.Fatal("the exchange's file", when, loaded, err)
		}
		sameRecord(t, "exchange "+when, x.record(), x2.record())
		tw2, err := NewTower(cfgs, rpc)
		ok(err)
		tw2.AttachEVM("eth", ee.Endpoint())
		if loaded, err := tw2.Load(tf); err != nil || !loaded {
			t.Fatal("the watchtower's file", when, loaded, err)
		}
		sameRecord(t, "watchtower "+when, tw.record(true), tw2.record(true))
	}
	again("with its changes")
	x.log.at, tw.log.at = time.Time{}, time.Time{}
	x.Tick()
	tw.Tick()
	if x.log.n != 0 || tw.log.n != 0 {
		t.Errorf("the changes weren't put into the files: %d and %d lines left", x.log.n, tw.log.n)
	}
	again("written again")
	x.SaveAndStop()
	tw.SaveAndStop()
	for _, f := range []string{xf, tf} {
		if data, err := os.ReadFile(f); err != nil || strings.Contains(string(data[:min(len(data), 40)]), `"Version":2`) {
			t.Errorf("%s isn't a file by itself after stopping: %v", f, err)
		}
		if _, err := os.Stat(changesFile(f)); err == nil {
			t.Errorf("%s has changes left after stopping", f)
		}
	}
	again("after stopping")
}

func ok2(t *testing.T, err error) {
	if err != nil {
		t.Error(err)
	}
}
