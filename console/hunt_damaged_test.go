package main

// Damaged files: the exchange's, a wallet's and the watchtower's files with
// something in them changed at random. A program either says what's wrong with
// its file or starts with it; it never crashes, not when it starts and not
// when it looks at the chains and shows its page afterwards. For longer:
//
//	set CASTLEKEEP_DAMAGED=5m
//	go test -run TestDamagedFiles -timeout 60m -v

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

var stackFunc = regexp.MustCompile(`(?m)^\s+\S*/([a-z_]+\.go:\d+)`)

func TestDamagedFiles(t *testing.T) {
	long := 6 * time.Second
	if s := os.Getenv("CASTLEKEEP_DAMAGED"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil {
			t.Fatal(err)
		}
		long = d
	}
	seed := time.Now().UnixNano() % 1e9
	if s := os.Getenv("CASTLEKEEP_HOSTILE_SEED"); s != "" {
		seed, _ = strconv.ParseInt(s, 10, 64)
	}
	t.Logf("seed %d", seed)

	// Something of everything: vaults, trades, orders, a waiting deposit.
	e := newFinish(t)
	cfgs, rpc := e.conns()
	tw, err := NewTower(cfgs, rpc)
	e.ok(err)
	tw.AttachEVM("eth", e.ee.Endpoint())
	tw.SaveTo(filepath.Join(e.dir, "tower.json"))
	srv := httptest.NewServer(tw.Handler())
	t.Cleanup(srv.Close)
	e.w.UseTower(srv.URL)
	e.x.DefaultMaker()
	e.ready("btc", "ltc", "eth")
	for _, c := range []string{"btc", "ltc", "eth"} {
		e.ok(e.trade(c, "sell", unit/10))
		e.ok(e.trade(c, "buy", unit/20))
		_, err := e.w.PlaceOrder(c, "sell", 2*e.price(c), unit/10)
		e.ok(err)
	}
	e.ok(e.w.Swap("btc", "eth", unit/100))
	if rand.New(rand.NewSource(seed)).Intn(2) == 0 {
		e.ok(e.w.Exit("ltc"))
		e.ok(e.w.EthSettle("eth"))
	}
	e.x.Tick()
	tw.Tick()
	e.w.Tick()
	files := map[string][]byte{}
	for _, name := range []string{"exchange.json", "wallet.json", "tower.json"} {
		b, err := os.ReadFile(filepath.Join(e.dir, name))
		e.ok(err)
		files[name] = b
	}
	e.w.SaveTo(filepath.Join(e.dir, "unused.json"))
	names := []string{"exchange.json", "wallet.json", "tower.json"}

	h := &hostile{t: t, rnd: rand.New(rand.NewSource(seed)), pool: map[string][]any{}}
	for _, n := range names {
		h.learn(files[n])
	}
	nobody := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "{}", 500) }))
	t.Cleanup(nobody.Close)
	crashes, said, started := map[string]string{}, map[string]int{}, 0
	tries := 0
	for end := time.Now().Add(long); time.Now().Before(end); tries++ {
		name := names[h.rnd.Intn(3)]
		data := files[name]
		if h.rnd.Intn(15) == 0 {
			data = data[:h.rnd.Intn(len(data))]
		} else {
			v := loadJSON(data)
			for n := 1 + h.rnd.Intn(2); n > 0; n-- {
				v = h.change(v)
			}
			data, err = json.Marshal(v)
			e.ok(err)
		}
		path := filepath.Join(t.TempDir(), name)
		e.ok(os.WriteFile(path, data, 0o600))
		func() {
			at := "loading"
			defer func() {
				if p := recover(); p != nil {
					var where []string
					for _, m := range stackFunc.FindAllStringSubmatch(string(debug.Stack()), -1) {
						if !strings.Contains(m[1], "_test.go") && !strings.HasPrefix(m[1], "panic.go") && !strings.HasPrefix(m[1], "stack.go") {
							where = append(where, m[1])
						}
					}
					if len(where) > 5 {
						where = where[:5]
					}
					k := fmt.Sprintf("%s, %s: %v at %s", name, at, p, strings.Join(where, " < "))
					if crashes[k] == "" {
						crashes[k] = path
					}
				}
			}()
			var ok bool
			var err error
			var after func()
			switch name {
			case "exchange.json":
				x, err2 := NewExchange(cfgs, rpc)
				e.ok(err2)
				x.AttachEth(e.ee.Endpoint(), e.ee.cfg.DefaultPrice)
				ok, err = x.Load(path)
				after = func() {
					x.Tick()
					x.state(empty{})
					x.save()
				}
			case "wallet.json":
				w, err2 := NewWallet(nobody.URL, cfgs, rpc)
				e.ok(err2)
				w.AttachEth(e.ee.Endpoint())
				ok, err = w.Load(path)
				after = func() {
					w.Tick()
					ep := e.ee.Endpoint()
					for _, en := range walletEngines(w, cfgs, map[string]*EthEndpoint{"eth": &ep}, "", true, func(string) {}) {
						en.Snapshot()
					}
					w.MyOrders()
					w.save()
				}
			default:
				tw, err2 := NewTower(cfgs, rpc)
				e.ok(err2)
				tw.AttachEVM("eth", e.ee.Endpoint())
				ok, err = tw.Load(path)
				after = func() {
					tw.Tick()
					tw.View()
					tw.save()
				}
			}
			if err != nil {
				said[huntNumbers.ReplaceAllString(huntHexes.ReplaceAllString(strings.ReplaceAll(err.Error(), path, "FILE"), "H"), "N")]++
				return
			}
			if !ok {
				t.Errorf("%s: neither loaded nor refused", name)
				return
			}
			started++
			at = "running"
			after()
			if s := trippedOver(); s != "" {
				crashes[name+", "+s] = path
				tripped.last = map[string]string{}
			}
		}()
	}
	for k, path := range crashes {
		t.Errorf("a crash: %s (%s)", k, path)
	}
	var list []string
	for k, n := range said {
		list = append(list, fmt.Sprintf("%4d %s", n, k))
	}
	sort.Sort(sort.Reverse(sort.StringSlice(list)))
	t.Logf("%d damaged files, %d started all the same; what the others said:\n%s", tries, started, strings.Join(list, "\n"))
}
