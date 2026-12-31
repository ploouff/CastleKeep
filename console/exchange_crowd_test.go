//go:build !js

package main

// A crowd: many people arrive within seconds, each makes an account and opens
// its page, and some of them trade. The exchange, the watchtower and the
// Bitcoin node's gateway run in a program of their own that may use one
// processor, like the small server friends use; the people are wallets in the
// test's own program, whose pages ask what a real page asks, as often.
// CASTLEKEEP_CROWD=1000 runs it with 1,000 people and CASTLEKEEP_CROWD_SECS
// for longer; it prints how long everything took, how much of the processor
// the server used and how many requests it got. Only against programs that the
// test itself starts. Test networks only.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/metrics"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/demo"
	"castlekeep-console/door"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/store"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
	"castlekeep-console/watchtower"
)

type crowdStart struct {
	BTC string // the node
	Eth nodes.EthEndpoint
	Dir string
	N   int // how many are coming
}

type crowdStats struct {
	Busy     float64          // seconds of processor time so far
	Requests map[string]int64 // per address
	Memory   uint64
}

// TestCrowdServer is the server's side (only in the program TestCrowd starts).
func TestCrowdServer(t *testing.T) {
	var s crowdStart
	if json.Unmarshal([]byte(os.Getenv("CASTLEKEEP_CROWD_SERVER")), &s) != nil {
		t.Skip("TestCrowd starts this one")
	}
	runtime.GOMAXPROCS(1)
	ok := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	store.CheckSaves = false
	cfg := nodes.BTCConfig("btcd")
	cfgs, rpc := map[string]nodes.UTXOConfig{"btc": cfg}, map[string]string{"btc": s.BTC}
	x, err := exchange.NewExchange(cfgs, rpc)
	ok(err)
	for _, id := range []string{"eth", "pol", "base", "bnb", "avax"} {
		x.AttachEVM(id, s.Eth, basics.Dollars(1000))
	}
	x.SaveTo(filepath.Join(s.Dir, "exchange.json"))
	x.DefaultMaker()
	x.Shared()
	tw, err := watchtower.NewTower(cfgs, rpc)
	ok(err)
	tw.SaveTo(filepath.Join(s.Dir, "watchtower.json"))
	tw.Shared()
	lim := door.DefaultLimits()
	lim.Accounts = max(lim.Accounts, s.N) // (to see what the server can take, not the limit)
	x.SetLimits(lim)
	tw.SetLimits(lim)
	g := door.NewGuard(lim)
	m := http.NewServeMux()
	m.Handle("/exchange/", http.StripPrefix("/exchange", x.Handler()))
	m.Handle("/tower/", http.StripPrefix("/tower", tw.Handler()))
	m.Handle("/rpc/btc", door.PerAddress(func() *door.Guard { return g }, nodes.RPCGateway(func() string { return s.BTC }, g)))
	var mu sync.Mutex
	asked := map[string]int64{}
	m.HandleFunc("/stats", func(w http.ResponseWriter, r *http.Request) {
		runtime.GC() // (the processor times are counted up to the last one)
		c := []metrics.Sample{{Name: "/cpu/classes/total:cpu-seconds"}, {Name: "/cpu/classes/idle:cpu-seconds"}, {Name: "/memory/classes/total:bytes"}}
		metrics.Read(c)
		mu.Lock()
		defer mu.Unlock()
		json.NewEncoder(w).Encode(crowdStats{c[0].Value.Float64() - c[1].Value.Float64(), asked, c[2].Value.Uint64()})
	})
	m.HandleFunc("/coins", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%x", x.WalletScript("btc"))
	})
	// Everyone comes from an address of their own: /from/7/exchange/v1/info.
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var n int
		if p := strings.SplitN(r.URL.Path, "/", 4); len(p) == 4 && p[1] == "from" {
			fmt.Sscan(p[2], &n)
			r.Header.Set("X-Forwarded-For", fmt.Sprintf("10.%d.%d.%d", n>>16, n>>8&255, n&255))
			r.URL.Path = "/" + p[3]
		}
		mu.Lock()
		asked[r.URL.Path]++
		mu.Unlock()
		m.ServeHTTP(w, r)
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	ok(err)
	go func() {
		for range time.Tick(time.Second) {
			x.Tick()
		}
	}()
	go func() {
		for range time.Tick(3 * time.Second) {
			tw.Tick()
		}
	}()
	go door.ServeHTTP(ln, h)
	fmt.Println("CROWD http://" + ln.Addr().String())
	io.Copy(io.Discard, os.Stdin) // until TestCrowd closes it, or is gone
	x.SaveAndStop()
	tw.SaveAndStop()
}

func TestCrowd(t *testing.T) {
	n, secs := int(envInt("CASTLEKEEP_CROWD", 30)), envInt("CASTLEKEEP_CROWD_SECS", 5)
	be, ee := engine(t, "btc").(*demo.UTXOEngine), engine(t, "eth").(*demo.EthDemo).EthEngine
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// (Many connections stay open to one server, as with a web server in front.)
	many := &http.Transport{MaxIdleConns: 4 * n, MaxIdleConnsPerHost: 4 * n, IdleConnTimeout: time.Minute}
	defer func(a, b http.RoundTripper) { door.HttpClient.Transport, nodes.BTCClient.Transport = a, b }(door.HttpClient.Transport, nodes.BTCClient.Transport)
	door.HttpClient.Transport, nodes.BTCClient.Transport = many, many
	defer many.CloseIdleConnections()

	set, err := json.Marshal(crowdStart{be.RPCAddr(), ee.Endpoint(), t.TempDir(), n})
	ok(err)
	cmd := exec.Command(os.Args[0], "-test.run", "^TestCrowdServer$")
	if p := os.Getenv("CASTLEKEEP_CROWD_PROFILE"); p != "" {
		cmd.Args = append(cmd.Args, "-test.cpuprofile", p)
	}
	cmd.Env = append(os.Environ(), "CASTLEKEEP_CROWD_SERVER="+string(set), "GOMAXPROCS=1")
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	ok(err)
	out, err := cmd.StdoutPipe()
	ok(err)
	ok(cmd.Start())
	defer func() { stdin.Close(); cmd.Wait() }()
	url := ""
	lines := bufio.NewScanner(out)
	for url == "" && lines.Scan() {
		if u, found := strings.CutPrefix(lines.Text(), "CROWD "); found {
			url = u
		} else {
			t.Log("server:", lines.Text())
		}
	}
	if url == "" {
		t.Fatal("the server didn't start")
	}
	go func() {
		for lines.Scan() {
			if s := lines.Text(); s != "PASS" {
				fmt.Println("server:", s)
			}
		}
	}()
	stats := func() (s crowdStats) {
		r, err := door.HttpClient.Get(url + "/stats")
		ok(err)
		defer r.Body.Close()
		ok(json.NewDecoder(r.Body).Decode(&s))
		return s
	}

	cfg := be.Cfg
	cfg.AddrIndex = true
	cfgs := map[string]nodes.UTXOConfig{"btc": cfg}
	k := &took{d: map[string][]time.Duration{}, errs: map[string]int{}}
	stop, soon := make(chan struct{}), time.Duration(secs)*time.Second
	var here, gone, busy atomic.Int64
	// again tries once more a few times while the server is too busy to take
	// the connection, as people do.
	again := func(f func() error) error {
		for i := 0; ; i++ {
			if err := f(); err == nil || i == 5 || !strings.Contains(err.Error(), "Couldn't reach") {
				return err
			}
			busy.Add(1)
			time.Sleep(time.Second)
		}
	}
	person := func(i int) {
		at := fmt.Sprintf("%s/from/%d", url, i+1)
		w, err := wallet.NewWallet(at+"/exchange", cfgs, map[string]string{"btc": at + "/rpc/btc"})
		if err != nil {
			t.Error(err)
			return
		}
		w.Chains["btc"].C.RPC.Kept = &nodes.BTCKept{} // as on the public network
		name := fmt.Sprintf("crowd%d", i)
		w.SetName(name)
		w.SaveTo(filepath.Join(t.TempDir(), "wallet.json"))
		if k.do("1 name free", func() error {
			return again(func() error { _, err := wallet.AccountNameFree(at+"/tower", name); return err })
		}) != nil {
			gone.Add(1)
			return
		}
		if k.do("2 sign up", func() error {
			return again(func() error {
				_, err := w.AccountSignUp(at+"/tower", name, "only for a crowd "+name, "a test")
				return err
			})
		}) != nil {
			gone.Add(1)
			return
		}
		engines := []talk.Engine{wallet.NewWalletEngine(w, "btc", cfg.Info, "")}
		page := pageMux(w, engines)
		ask := func(path string) error {
			r := httptest.NewRecorder()
			page.ServeHTTP(r, httptest.NewRequest("GET", path, nil))
			if r.Code != http.StatusOK {
				return errors.New(strings.TrimSpace(r.Body.String()))
			}
			return nil
		}
		coins := func() error { // the prices of the other coins, on every page
			var bad error
			for _, id := range []string{"eth", "pol", "base", "bnb", "avax"} {
				var info talk.InfoResp
				var eth talk.EthInfoResp
				bad = errors.Join(bad, w.Look("/v1/info", talk.InfoReq{Chain: id}, &info), w.Look("/v1/eth/info", talk.EthChainReq{Chain: id}, &eth))
			}
			return bad
		}
		k.do("3 page opens", func() error {
			return again(func() error {
				return errors.Join(coins(), ask("/api/state?chain=btc"), ask("/api/account"), ask("/api/candles?chain=btc&interval=1h"))
			})
		})
		k.do("4 test cash", func() error { return again(func() error { _, err := w.AddCash(); return err }) })
		here.Add(1)
		rnd := rand.New(rand.NewSource(int64(i)))
		next := map[string]time.Time{}
		due := func(what string, every time.Duration) bool {
			if time.Now().Before(next[what]) {
				return false
			}
			next[what] = time.Now().Add(every)
			return true
		}
		for {
			select {
			case <-stop:
				return
			case <-time.After(time.Duration(200+rnd.Intn(100)) * time.Millisecond):
			}
			if due("tick", 2*time.Second) {
				w.Tick()
			}
			if due("state", 2500*time.Millisecond) {
				k.do("page", func() error { return errors.Join(coins(), ask("/api/state?chain=btc"), ask("/api/account")) })
			}
			if due("chart", 2500*time.Millisecond) {
				k.do("chart", func() error {
					return ask(fmt.Sprintf("/api/candles?chain=btc&interval=1h&since=%d", time.Now().Unix()/3600*3600))
				})
			}
			if due("session", 20*time.Second) {
				k.do("still signed in", w.AccountStillHere)
			}
			if due("orders", 10*time.Second) {
				k.do("your orders", func() error { return ask("/api/orders") })
			}
			if due("cash", time.Duration(10+rnd.Intn(20))*time.Second) { // something that changes the books
				k.do("something done", func() error { _, err := w.AddCash(); return err })
			}
		}
	}
	before, start := stats(), time.Now()
	var all sync.WaitGroup
	arrive := min(20*time.Second, time.Duration(n)*50*time.Millisecond)
	for i := 0; i < n; i++ {
		i := i
		all.Add(1)
		go func() {
			defer all.Done()
			time.Sleep(time.Duration(i) * arrive / time.Duration(n))
			person(i)
		}()
	}
	time.Sleep(arrive)
	for i := 0; here.Load()+gone.Load() < int64(n) && i < 300; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	report := func(what string, a, b crowdStats, took time.Duration) (load float64) {
		var total int64
		var paths []string
		for p := range b.Requests {
			paths = append(paths, p)
		}
		more := func(p string) int64 { return b.Requests[p] - a.Requests[p] }
		sort.Slice(paths, func(i, j int) bool { return more(paths[i]) > more(paths[j]) })
		list := ""
		for i, p := range paths {
			if total += more(p); i < 8 {
				list += fmt.Sprintf("  %.1f %s", float64(more(p))/took.Seconds(), p)
			}
		}
		load = (b.Busy - a.Busy) / took.Seconds()
		t.Logf("%s: %d people here, %.0f s: %.0f%% of a processor, %.0f requests a second, %d MB\n%s",
			what, here.Load(), took.Seconds(), 100*load, float64(total)/took.Seconds(), b.Memory>>20, list)
		return load
	}
	in1, t1 := stats(), time.Now()
	report("arriving", before, in1, t1.Sub(start))
	k.mu.Lock()
	first := k.d
	k.d = map[string][]time.Duration{}
	k.mu.Unlock()
	time.Sleep(soon)
	in2, t2 := stats(), time.Now()
	report("all there", in1, in2, t2.Sub(t1))
	close(stop)
	all.Wait()
	t.Log("\n" + (&took{d: first}).String())
	t.Log("\n" + k.String())
	t.Logf("%d times the server was too busy to take a connection", busy.Load())
	if here.Load() < int64(n) {
		t.Errorf("only %d of %d got in", here.Load(), n)
	}
	for e, c := range k.errs {
		t.Errorf("%4d × %s", c, e)
	}
}
