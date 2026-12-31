//go:build !js

package main

// The bug hunt: a robot that uses Castlekeep at random. Two exchanges, three
// wallets and a separate watchtower run on the local test chains. The robot
// presses the same buttons as the page does (through /api/action), and on the
// way it loses requests and answers, stops programs in the middle of a save
// and starts them again from their files. Every so often it lets everything
// come to rest and checks (hunt_checks_test.go) that no coin and no cent
// appeared or vanished, and that both sides agree.
//
// The usual test run does one short hunt. A long one:
//
//	set CASTLEKEEP_HUNT=30m
//	go test -run TestHunt$ -timeout 60m
//
// CASTLEKEEP_HUNT_SEED repeats one: the seed picks every step (keys, and what
// depends on the clock, still differ). CASTLEKEEP_HUNT_STEPS is how many steps
// each seed takes, CASTLEKEEP_HUNT_LOG a folder for what went wrong.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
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
	"castlekeep-console/rules"
	"castlekeep-console/store"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
	"castlekeep-console/watchtower"

	"github.com/btcsuite/btcd/wire"
)

var huntChains = []string{"btc", "ltc", third}

// huntEVM: the coin's vaults are in a contract on the third chain. Dollars
// (wallet/dollars.go) are there too, if it has them.
func huntEVM(c string) bool { return c == third || c == usdThird }

// huntCoins are the coins with vaults: the chains', and dollars.
func huntCoins() []string {
	if nodes.USDOn(third) == "" {
		return huntChains
	}
	return append(append([]string{}, huntChains...), usdThird)
}

// huntCrash is what a program "stops" with: the robot catches it.
type huntCrash struct{ p *huntProg }

// huntProg is one running program with its file.
type huntProg struct {
	h          *hunt
	name, file string
	lines      map[string]string // its lines to the Bitcoin and Litecoin nodes
	dead       bool              // it stopped: nothing it does counts until it's started again
	crashIn    int               // it stops at its crashIn-th save from now; 0: it doesn't
	before     bool              // just before that save, instead of just after
	full       int               // so many saves fail (a full disk)
	wake       int               // when dead: the step at which it's started again
	copies     [][]byte          // a wallet: older copies of its file
	writes     int
}

type huntX struct {
	huntProg
	x    *exchange.Exchange
	srv  *httptest.Server
	away int // its line is cut until this step
}

type huntW struct {
	huntProg
	w    *wallet.Wallet
	page http.Handler
	mail []huntMail // coins sent to it while it was closed
	old  bool       // it was opened from an older copy: its history and orders may have gaps
	far  bool       // and that copy may be from long ago (not one the server kept)
}

type huntMail struct {
	chain string
	op    wire.OutPoint
	amt   int64
}

type huntT struct {
	huntProg
	tw  *watchtower.Tower
	srv *httptest.Server
}

type hunt struct {
	t     *testing.T
	seed  int64
	step  int
	dir   string
	moves atomic.Int64 // goes up while something happens

	solPaid map[string]huntPaid // Solana: vaults that paid both sides
	solOld  map[string]bool     // and the ones from before this seed
	shared  bool                // the exchanges and the tower are on a server for friends (-shared)
	gifts   []huntGift          // addresses wallets were paid at

	btc, ltc *demo.UTXOEngine
	ee       *nodes.EthEngine
	xs       []*huntX
	ws       []*huntW
	tw       *huntT

	mu      sync.Mutex
	rnd     *rand.Rand
	running map[uint64]*huntProg // which program each goroutine is part of
	faults  bool                 // things go wrong
	spells  map[string]*huntSpell
	log     []string
	found   []string // what's wrong
	texts   map[string]int

	// how rough this seed is
	loss, crash, node, disk float64
	busy                    int          // how often several things happen at once, in a hundred
	older                   float64      // how often a wallet is opened from an older copy of its file
	skew                    atomic.Int64 // how wrong the wallet's clock is now

	// what the checks need to know (hunt_checks_test.go)
	ledger *huntLedger
	exits  map[string]bool // vaults in an exit
	taint  map[string]bool // vaults whose exchange wasn't there, or wasn't honest, during the exit
	cheats map[string]bool // vaults their user cheated with
	alone  map[string]bool // vaults whose exchange wasn't there for their wallet during the exit
}

var huntDry bool

// huntSpell is a line that's bad for a while.
type huntSpell struct {
	left   int
	answer bool // answers get lost, instead of requests
}

func gid() uint64 {
	var b [64]byte
	s := strings.TrimPrefix(string(b[:runtime.Stack(b[:], false)]), "goroutine ")
	n, _ := strconv.ParseUint(s[:strings.IndexByte(s, ' ')], 10, 64)
	return n
}

func (h *hunt) say(f string, a ...any) {
	h.moves.Add(1)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.log = append(h.log, fmt.Sprintf("%4d  ", h.step)+fmt.Sprintf(f, a...))
}

// wrong notes a bug.
func (h *hunt) wrong(f string, a ...any) {
	s := fmt.Sprintf(f, a...)
	h.say("!!! %s", s)
	h.mu.Lock()
	h.found = append(h.found, s)
	h.mu.Unlock()
}

func (h *hunt) ok(err error) {
	if err != nil {
		h.t.Helper()
		h.t.Fatalf("seed %d, step %d: %v\n%s", h.seed, h.step, err, debug.Stack())
	}
}

// ---- chance (only the robot's own steps use it, so a seed repeats them)

func (h *hunt) chance(p float64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.rnd.Float64() < p
}

func (h *hunt) n(n int) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.rnd.Intn(n)
}

func huntPick[T any](h *hunt, of ...T) T { return of[h.n(len(of))] }

// ---- programs that stop

// as runs f as part of program p. It says whether p stopped in the middle.
func (h *hunt) as(p *huntProg, f func()) (stopped bool) {
	id := gid()
	h.mu.Lock()
	was := h.running[id]
	h.running[id] = p
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		if h.running[id] = was; was == nil {
			delete(h.running, id)
		}
		h.mu.Unlock()
		if e := recover(); e != nil {
			stopped = true
			if c, ok := e.(huntCrash); ok {
				if c.p != p {
					panic(e)
				}
				return
			}
			h.wrong("%s panicked: %v\n%s", p.name, e, debug.Stack())
			h.stop(p, "it panicked")
		}
	}()
	f()
	return p.dead
}

func (h *hunt) stop(p *huntProg, why string) {
	wake := h.step + 1 + h.n(8)
	h.mu.Lock()
	p.dead, p.crashIn, p.full, p.wake = true, 0, 0, wake
	h.mu.Unlock()
	h.say("%s stops: %s", p.name, why)
}

func (h *hunt) runs() *huntProg {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.running[gid()]
}

// write and add stand in for WriteStored and AddStored: the places where
// programs stop.
func (h *hunt) write(path string, data []byte) error { return h.save(path, data, store.WriteDisk) }
func (h *hunt) add(path string, data []byte) error   { return h.save(path, data, store.AddDisk) }

func (h *hunt) save(path string, data []byte, write func(string, []byte) error) error {
	h.mu.Lock()
	var p *huntProg
	for _, q := range h.progs() {
		if q.file == path || store.ChangesFile(q.file) == path {
			p = q
		}
	}
	mine := p != nil && h.running[gid()] == p
	if p == nil {
		h.mu.Unlock()
		return write(path, data)
	}
	if p.dead {
		h.mu.Unlock()
		if mine {
			panic(huntCrash{p})
		}
		return errors.New("this program has stopped")
	}
	if p.full > 0 {
		p.full--
		h.mu.Unlock()
		if strings.HasSuffix(path, store.ChangesName) {
			store.AddDisk(path, data[:h.n(len(data))]) // part of it still fitted
		}
		return errors.New("there is not enough space on the disk")
	}
	now := false
	if p.crashIn > 0 && mine {
		p.crashIn--
		now = p.crashIn == 0
	}
	before := p.before
	h.mu.Unlock()
	if now && before && strings.HasSuffix(path, store.ChangesName) && h.chance(0.5) {
		store.AddDisk(path, data[:h.n(len(data))]) // it stops in the middle of the line
	}
	if !now || !before {
		if err := write(path, data); err != nil {
			return err
		}
		if strings.Contains(path, "wallet-") {
			h.mu.Lock()
			if p.writes++; p.writes%5 == 0 {
				p.copies = append(p.copies, data)
			}
			if n := len(p.copies); n > 40 {
				p.copies = append([][]byte(nil), p.copies[n-40:]...)
			}
			h.mu.Unlock()
		}
	}
	if now {
		h.stop(p, map[bool]string{true: "just before a save", false: "just after a save"}[before])
		panic(huntCrash{p})
	}
	return nil
}

func (h *hunt) progs() (out []*huntProg) {
	for _, x := range h.xs {
		out = append(out, &x.huntProg)
	}
	for _, w := range h.ws {
		out = append(out, &w.huntProg)
	}
	if h.tw != nil {
		out = append(out, &h.tw.huntProg)
	}
	return
}

// ---- lines that lose things

type huntLine struct {
	h    *hunt
	node bool // to an Ethereum node
}

// RoundTrip is every request a program sends to another, or to its Ethereum node.
func (l huntLine) RoundTrip(r *http.Request) (*http.Response, error) {
	h := l.h
	p := h.runs()
	if p == nil || !h.faults {
		return http.DefaultTransport.RoundTrip(r)
	}
	if p.dead {
		panic(huntCrash{p})
	}
	odds, crash := h.loss, h.crash/4
	if l.node {
		odds, crash = h.node, h.crash/40
	}
	what := r.URL.Path
	if l.node {
		what = "the node"
	}
	key := p.name + ">" + r.URL.Host
	h.mu.Lock()
	s := h.spells[key]
	if s == nil {
		s = &huntSpell{}
		h.spells[key] = s
	}
	if s.left == 0 && h.rnd.Float64() < odds {
		s.left, s.answer = 1+h.rnd.Intn(5), h.rnd.Intn(2) == 0
	}
	bad := s.left > 0
	if bad {
		s.left--
	}
	answer := s.answer
	stop := h.rnd.Float64() < crash
	after := h.rnd.Intn(2) == 0
	h.mu.Unlock()
	if stop && !after {
		h.stop(p, "before asking "+what)
		panic(huntCrash{p})
	}
	if bad && !answer {
		h.say("  lost: %s's request %s", p.name, what)
		return nil, errors.New("connection refused (the robot lost the request)")
	}
	resp, err := http.DefaultTransport.RoundTrip(r)
	if stop {
		if err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
		h.stop(p, "after asking "+what)
		panic(huntCrash{p})
	}
	if bad {
		if err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
		h.say("  lost: the answer to %s's %s", p.name, what)
		return nil, errors.New("unexpected EOF (the robot lost the answer)")
	}
	return resp, err
}

func (x *huntX) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	x.h.mu.Lock()
	h, off := x.x, x.dead || x.away > x.h.step
	x.h.mu.Unlock()
	if off {
		panic(http.ErrAbortHandler)
	}
	x.h.serve(&x.huntProg, h.Handler(), rw, r)
}

func (t *huntT) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	t.h.mu.Lock()
	tw, off := t.tw, t.dead
	t.h.mu.Unlock()
	if off {
		panic(http.ErrAbortHandler)
	}
	t.h.serve(&t.huntProg, tw.Handler(), rw, r)
}

// closeAtEnd stops a server when the run is over. A request inside a program
// that stopped with a lock held never ends, so it isn't waited for.
func (h *hunt) closeAtEnd(srv *httptest.Server) {
	h.t.Cleanup(func() {
		done := make(chan struct{})
		go func() { srv.Close(); close(done) }()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	})
}

// serve answers a request; nothing leaves a program that stopped meanwhile.
func (h *hunt) serve(p *huntProg, hd http.Handler, rw http.ResponseWriter, r *http.Request) {
	rec := httptest.NewRecorder()
	if h.as(p, func() { hd.ServeHTTP(rec, r) }) {
		panic(http.ErrAbortHandler)
	}
	for k, v := range rec.Header() {
		rw.Header()[k] = v
	}
	rw.WriteHeader(rec.Code)
	rw.Write(rec.Body.Bytes())
}

// ---- starting

// conns is how a program reaches the Bitcoin and Litecoin nodes: through a
// line of its own that can fail.
func (h *hunt) conns(p *huntProg) (map[string]nodes.UTXOConfig, map[string]string) {
	if p.lines == nil {
		p.lines = map[string]string{}
		for _, c := range []string{"btc", "ltc"} {
			srv := httptest.NewUnstartedServer(h.nodeLine(p, c, h.utxoEngine(c).RPCAddr()))
			srv.Config.ConnState = func(c net.Conn, s http.ConnState) {
				if t, ok := c.(*net.TCPConn); ok && s == http.StateNew {
					t.SetLinger(0) // these are thousands: Windows would keep each port busy for minutes
				}
			}
			srv.Start()
			h.closeAtEnd(srv)
			p.lines[c] = strings.TrimPrefix(srv.URL, "http://")
		}
	}
	return map[string]nodes.UTXOConfig{"btc": h.btc.Cfg, "ltc": h.ltc.Cfg}, p.lines
}

var huntNodes = &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
	c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
	if t, ok := c.(*net.TCPConn); ok {
		t.SetLinger(0)
	}
	return c, err
}}

func (h *hunt) nodeLine(p *huntProg, chain, node string) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		s := h.spells[p.name+">"+chain]
		if s == nil {
			s = &huntSpell{}
			h.spells[p.name+">"+chain] = s
		}
		if !h.faults {
			s.left = 0
		} else if s.left == 0 && h.rnd.Float64() < h.node/2 {
			s.left, s.answer = 1+h.rnd.Intn(40), h.rnd.Intn(3) == 0
		}
		bad, answer := s.left > 0, s.answer
		if bad {
			s.left--
		}
		h.mu.Unlock()
		if bad && !answer {
			http.Error(rw, "the robot lost the request", http.StatusBadGateway)
			return
		}
		req, _ := http.NewRequest(r.Method, "http://"+node, bytes.NewReader(body))
		req.Header = r.Header.Clone()
		resp, err := huntNodes.RoundTrip(req)
		if err != nil {
			http.Error(rw, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		if bad {
			if bytes.Contains(body, []byte("sendrawtransaction")) {
				h.say("  lost: the %s node's answer to %s, who sent a transaction", chain, p.name)
			}
			http.Error(rw, "the robot lost the answer", http.StatusBadGateway)
			return
		}
		rw.WriteHeader(resp.StatusCode)
		rw.Write(out)
	}
}

func (h *hunt) utxoEngine(chain string) *demo.UTXOEngine {
	if chain == "btc" {
		return h.btc
	}
	return h.ltc
}

func newHunt(t *testing.T, seed int64) *hunt {
	h := &hunt{t: t, seed: seed, dir: t.TempDir(), rnd: rand.New(rand.NewSource(seed)), running: map[uint64]*huntProg{}, spells: map[string]*huntSpell{},
		texts: map[string]int{}, exits: map[string]bool{}, taint: map[string]bool{}, cheats: map[string]bool{}, alone: map[string]bool{}}
	h.btc, h.ltc, h.ee = engine(t, "btc").(*demo.UTXOEngine), engine(t, "ltc").(*demo.UTXOEngine), engine(t, third).(*demo.EthDemo).EthEngine
	looked, wait, between, retry := wallet.LookAgain, wallet.BackupWait, wallet.BackupEvery, wallet.BackupRetry
	wallet.LookAgain, wallet.BackupWait, wallet.BackupEvery, wallet.BackupRetry = 0, 20*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond
	// Every now and then the wallet is on a device whose clock is wrong.
	clock := wallet.BackupClock
	wallet.BackupClock = func() time.Time { return time.Now().Add(time.Duration(h.skew.Load())) }
	t.Cleanup(func() { wallet.BackupClock = clock })
	t.Cleanup(func() {
		wallet.LookAgain, wallet.BackupWait, wallet.BackupEvery, wallet.BackupRetry = looked, wait, between, retry
	})
	setup := nodes.SetupEvery
	nodes.SetupEvery = 0
	few, wMost, wKeep := exchange.OrdersMost, wallet.WOrdersMost, wallet.WOrdersKeep // finished orders are forgotten soon
	exchange.OrdersMost, wallet.WOrdersMost, wallet.WOrdersKeep = 4, 14, 10
	t.Cleanup(func() { exchange.OrdersMost, wallet.WOrdersMost, wallet.WOrdersKeep = few, wMost, wKeep })
	t.Cleanup(func() { nodes.SetupEvery = setup })
	was, again, knock, look, every, resend := store.WriteStored, wallet.AskAgain, wallet.KnockEvery, wallet.ReservesLook, exchange.ReservesEvery, nodes.SendAgainEvery
	store.WriteStored, store.AddStored, wallet.AskAgain, wallet.KnockEvery, wallet.ReservesLook, exchange.ReservesEvery, nodes.SendAgainEvery = h.write, h.add, time.Millisecond, 0, 1, time.Second, 0
	door.HttpClient.Transport, wallet.ManyClient.Transport, door.TowerClient.Transport = huntLine{h, false}, huntLine{h, false}, huntLine{h, false}
	nodes.RPCClient.Transport = huntLine{h, true}
	t.Cleanup(func() {
		store.WriteStored, store.AddStored, wallet.AskAgain, wallet.KnockEvery, wallet.ReservesLook, exchange.ReservesEvery, nodes.SendAgainEvery = was, store.AddDisk, again, knock, look, every, resend
		door.HttpClient.Transport, wallet.ManyClient.Transport, door.TowerClient.Transport, nodes.RPCClient.Transport = nil, nil, nil, nil
	})
	h.ok(h.ee.MineEth(1, 0)) // what the last seed left waiting isn't this one's
	h.ledger = newLedger(h)
	h.shared = h.chance(0.4)
	for i, name := range []string{"North", "South"} {
		x := &huntX{huntProg: huntProg{h: h, name: name, file: filepath.Join(h.dir, "exchange"+strconv.Itoa(i)+".json")}}
		h.newExchange(x)
		x.x.SetName(name)
		h.asServer(x.x, nil)
		x.srv = httptest.NewServer(x)
		h.closeAtEnd(x.srv)
		h.xs = append(h.xs, x)
		x.x.SaveTo(x.file)
		for _, c := range []string{"btc", "ltc"} {
			op := h.coin(c, x.x.WalletScript(c), 4*basics.Unit)
			x.x.AddCoins(c, op, 4*basics.Unit)
		}
		h.ok(h.ee.FundAddress(x.x.EVM[third].Addr, 10*basics.Unit))
		if h.chance(0.5) {
			x.x.DefaultMaker()
		}
		if h.seed%3 != 0 { // (its own numbers, so the seeds do what they did before there were fees)
			x.x.DefaultFees()
		}
	}
	h.tw = &huntT{huntProg: huntProg{h: h, name: "tower", file: filepath.Join(h.dir, "tower.json")}}
	h.newTower()
	h.asServer(nil, h.tw.tw)
	h.tw.srv = httptest.NewServer(h.tw)
	h.closeAtEnd(h.tw.srv)
	h.tw.tw.SaveTo(h.tw.file)
	h.ok(h.ee.FundAddress(h.tw.tw.EVM[third].Addr(h.tw.tw), 10*basics.Unit))
	for i, name := range []string{"ann", "bob", "cat", "dan"} {
		w := &huntW{huntProg: huntProg{h: h, name: name, file: filepath.Join(h.dir, "wallet-"+name+".json")}}
		h.newWallet(w)
		w.w.SetName(name)
		h.ws = append(h.ws, w)
		w.w.SaveTo(w.file)
		h.ok(w.w.FindExchanges())
		if i < 2 {
			w.w.UseTower(h.tw.srv.URL)
		}
		if name == "dan" { // has only cash: the exchange has to send the first coins (exchange/first.go)
			continue
		}
		for _, c := range []string{"btc", "ltc"} {
			for k := 0; k < 2; k++ {
				amt := basics.Unit/2 + int64(h.n(basics.Unit/2))
				w.w.AddCoins(c, h.coin(c, w.w.WalletScript(c), amt), amt)
			}
		}
		h.ok(h.ee.FundAddress(w.w.EthAddress(third), 2*basics.Unit))
	}
	h.mine(1)
	h.mine(1)
	// Some seeds are calm, some are rough.
	h.loss = huntPick(h, 0, 0.01, 0.04, 0.12)
	h.crash = huntPick(h, 0, 0.01, 0.03, 0.08)
	h.node = huntPick(h, 0, 0, 0.001, 0.005)
	h.disk = huntPick(h, 0, 0, 0, 0.01)
	h.busy = huntPick(h, 0, 5, 15, 40)
	h.older = huntPick(h, 0, 0, 0.01, 0.03)
	if h.chance(0.4) { // one wallet keeps a copy on the server
		h.ok(h.ws[0].w.BackupOn(huntPassword))
	}
	h.say("seed %d: loses %v of the requests, stops programs with %v, loses %v of the node's answers, full disks %v, several things at once %d, shared %v, older copies %v, a copy on the server %v",
		seed, h.loss, h.crash, h.node, h.disk, h.busy, h.shared, h.older, h.ws[0].w.KeptCopy != nil)
	return h
}

func (h *hunt) coin(chain string, script []byte, amt int64) wire.OutPoint {
	op, err := h.utxoEngine(chain).Faucet(script, amt)
	if err != nil && strings.Contains(err.Error(), "No mature test coins") {
		huntDry = true // each block of a test chain makes fewer coins than the last ones
		h.t.Skip("this test chain has no coins left")
	}
	h.ok(err)
	h.ledger.given(chain, op, amt)
	return op
}

func (h *hunt) newExchange(x *huntX) {
	cfgs, rpc := h.conns(&x.huntProg)
	n, err := exchange.NewExchange(cfgs, rpc)
	h.ok(err)
	n.AttachEVM(third, h.ee.Endpoint(), h.ee.Cfg.DefaultPrice)
	h.mu.Lock()
	x.x = n
	h.mu.Unlock()
}

func (h *hunt) newTower() {
	cfgs, rpc := h.conns(&h.tw.huntProg)
	n, err := watchtower.NewTower(cfgs, rpc)
	h.ok(err)
	n.AttachEVM(third, h.ee.Endpoint())
	h.mu.Lock()
	h.tw.tw = n
	h.mu.Unlock()
}

func (h *hunt) newWallet(w *huntW) {
	cfgs, rpc := h.conns(&w.huntProg)
	n, err := wallet.NewWallet(h.xs[0].srv.URL, cfgs, rpc)
	h.ok(err)
	n.AttachEVM(third, h.ee.Endpoint())
	n.List.Ask = func() (out []talk.ExchangeEntry, err error) {
		for i, x := range h.xs {
			a := x.x.ID
			out = append(out, talk.ExchangeEntry{ID: a, Name: x.name, URL: x.srv.URL, Path: []string{exchange.FirstPath, "/x/south"}[i]})
		}
		return
	}
	w.w = n
}

// start starts a program again from its file as it is.
func (h *hunt) start(p *huntProg) {
	faults := h.faults
	h.faults = false
	defer func() { h.faults = faults }()
	h.mu.Lock()
	p.dead, p.crashIn, p.full = false, 0, 0
	h.mu.Unlock()
	h.say("%s starts", p.name)
	load := func(loaded bool, err error) bool {
		if err != nil || !loaded {
			h.wrong("%s can't read its own file: %v (there: %v)", p.name, err, loaded)
			h.keep()
			h.t.Fatalf("seed %d: %s doesn't start again: %v", h.seed, p.name, err)
		}
		return true
	}
	for _, x := range h.xs {
		if &x.huntProg == p {
			h.newExchange(x)
			h.as(p, func() { load(x.x.Load(p.file)); x.x.SaveTo(p.file); h.asServer(x.x, nil) })
		}
	}
	for _, w := range h.ws {
		if &w.huntProg == p {
			h.newWallet(w)
			h.as(p, func() {
				load(w.w.Load(p.file))
				w.w.SaveTo(p.file)
				cfgs, _ := h.conns(p)
				ep := h.ee.Endpoint()
				engines := wallet.WalletEngines(w.w, cfgs, map[string]*nodes.EthEndpoint{third: &ep}, "http://127.0.0.1:1", true, func(string) {})
				w.w.FindExchanges()
				w.page = &exchangePages{w: w.w, engines: engines, pages: map[string]http.Handler{}}
				for _, m := range w.mail {
					w.w.AddCoins(m.chain, m.op, m.amt)
				}
				w.mail = nil
				w.w.Save()
			})
		}
	}
	if h.tw != nil && &h.tw.huntProg == p {
		h.newTower()
		h.as(p, func() { load(h.tw.tw.Load(p.file)); h.tw.tw.SaveTo(p.file); h.asServer(nil, h.tw.tw) })
	}
}

// asServer puts a program in shared mode, as on a server for friends: every
// request is signed and checked. (The robot is far busier than a person, so
// it may ask more often.)
func (h *hunt) asServer(x *exchange.Exchange, t *watchtower.Tower) {
	if !h.shared {
		return
	}
	l := door.DefaultLimits()
	l.PerAddress, l.PerAddressBurst, l.PerAccount, l.PerAccountBurst = 1e6, 1e6, 1e6, 1e6
	l.NewPerAddressPerDay, l.CashCents = 1e6, 1e12
	if x != nil {
		x.Shared()
		x.SetLimits(l)
	} else {
		t.Shared()
		t.SetLimits(l)
	}
}

const huntPassword = "the robot's password"

// oldCopy opens a wallet from an older copy of its file, or from the
// server's copy, as on a new computer.
func (h *hunt) oldCopy(w *huntW) {
	var data []byte
	what := ""
	if w.w.KeptCopy != nil && !h.tw.dead && h.chance(0.6) {
		faults := h.faults
		h.faults = false
		b, _, err := wallet.FetchBackup(h.tw.srv.URL, w.name, huntPassword)
		h.faults = faults
		if err != nil {
			h.wrong("%s can't get its copy from the server: %v", w.name, err)
			return
		}
		data, what = b, "the server's copy"
	} else {
		h.mu.Lock()
		n := len(w.copies)
		h.mu.Unlock()
		if n == 0 {
			return
		}
		k := 1 + h.n(n)
		if h.chance(0.6) {
			k = 1 + h.n(1+n/8)
		}
		h.mu.Lock()
		data = w.copies[n-k]
		h.mu.Unlock()
		what, w.far = fmt.Sprintf("a copy of its file from %d saves ago", 5*k), true
	}
	h.mu.Lock()
	w.dead, w.old, w.mail = true, true, nil
	h.mu.Unlock()
	h.say("%s is opened from %s", w.name, what)
	h.ok(store.WriteDisk(w.file, data))
	h.start(&w.huntProg)
	h.coinsBack(w)
}

// coinsBack gives a wallet that was opened from an older copy the coins at
// its addresses, which a wallet on signet finds by itself (scan).
func (h *hunt) coinsBack(w *huntW) {
	for _, c := range []string{"btc", "ltc"} {
		h.ledger.read(c)
		w.w.Mu.Lock()
		wc := w.w.Chains[c]
		for op, o := range h.ledger.outs[c] {
			if o.PkScript == nil || h.ledger.spent[c][op] != nil {
				continue
			}
			n, ok := wc.HD.NumberOf(o.PkScript)
			if !ok {
				continue
			}
			wc.HD.SkipTo(n)
			known := false
			for _, u := range wc.Coins {
				known = known || u.Op == op
			}
			if !known {
				wc.AddCoin(op, o.Value, o.PkScript)
			}
		}
		w.w.Mu.Unlock()
	}
	h.as(&w.huntProg, w.w.Save)
}

func (h *hunt) startAll() {
	for _, p := range h.progs() {
		if p.dead {
			h.start(p)
		}
	}
	for _, x := range h.xs {
		x.away = 0
	}
}

// again closes a program properly and starts it from its file: it must come
// back the same.
func (h *hunt) again(p *huntProg) {
	if p.dead {
		return
	}
	p.full = 0 // closed properly, with room for its file
	record := func() string {
		var v any
		for _, x := range h.xs {
			if &x.huntProg == p {
				x.x.Mu.Lock()
				x.x.Save()
				r := x.x.Record()
				if x.x.Maker.On {
					r.Books, r.Stats = nil, nil // its new quotes may fill orders that wait
				}
				v = r
				x.x.Mu.Unlock()
			}
		}
		for _, w := range h.ws {
			if &w.huntProg == p {
				w.w.Save()
				w.w.Mu.Lock()
				v = w.w.Record()
				w.w.Mu.Unlock()
			}
		}
		if &h.tw.huntProg == p {
			h.tw.tw.Mu.Lock()
			v = h.tw.tw.Record(true)
			h.tw.tw.Mu.Unlock()
		}
		b, _ := json.MarshalIndent(v, "", " ")
		return string(b)
	}
	faults := h.faults
	h.faults = false
	before := ""
	if h.as(p, func() { before = record() }) {
		h.faults = faults
		return
	}
	h.start(p)
	after := record()
	h.faults = faults
	if p != &h.tw.huntProg { // the exchange makes its own quotes again
		before, after = huntSeq.ReplaceAllString(before, ""), huntSeq.ReplaceAllString(after, "")
	}
	if before != after {
		h.wrong("%s after a restart differs from before: %s", p.name, firstDifference(before, after))
	}
}

func firstDifference(a, b string) string {
	x, y := strings.Split(a, "\n"), strings.Split(b, "\n")
	for i := 0; i < len(x) && i < len(y); i++ {
		if x[i] != y[i] {
			from := i - 6
			if from < 0 {
				from = 0
			}
			to := func(s []string) string {
				end := i + 6
				if end > len(s) {
					end = len(s)
				}
				return strings.Join(s[from:end], "\n")
			}
			return "\nbefore:\n" + to(x) + "\nafter:\n" + to(y)
		}
	}
	return fmt.Sprintf("%d lines and %d lines", len(x), len(y))
}

// ---- time

func (h *hunt) tick() {
	for _, i := range h.order(len(h.xs)) {
		if x := h.xs[i]; !x.dead {
			h.as(&x.huntProg, x.x.Tick)
		}
	}
	if !h.tw.dead {
		h.as(&h.tw.huntProg, h.tw.tw.Tick)
	}
	for _, i := range h.order(len(h.ws)) {
		if w := h.ws[i]; !w.dead {
			h.as(&w.huntProg, w.w.Tick)
			h.proof(w)
		}
	}
}

func (h *hunt) order(n int) []int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.rnd.Perm(n)
}

func (h *hunt) blocks(chain string, n int, secs int64) {
	h.moves.Add(1)
	if huntEVM(chain) {
		h.ok(h.ee.MineEth(n, secs))
		return
	}
	for n > 0 {
		k := n
		if k > 500 {
			k = 500
		}
		h.ok(h.utxoEngine(chain).Mine(k))
		n -= k
	}
}

func (h *hunt) mine(n int) {
	for _, c := range huntChains {
		h.blocks(c, n, 0)
	}
	h.tick()
}

// window lets an exit window pass on a chain, with every program running.
func (h *hunt) window(chain string) {
	h.say("an exit window passes on %s", chain)
	faults := h.faults
	h.faults = false
	h.startAll()
	for i := 0; i < 3; i++ {
		h.blocks(chain, 1, 0)
		h.tick()
	}
	if huntEVM(chain) {
		h.blocks(chain, 1, h.ee.Cfg.ExitDelay+1)
	} else {
		h.blocks(chain, int(h.utxoEngine(chain).Cfg.ExitDelay), 0)
	}
	h.tick()
	h.faults = faults
}

// ---- one step

var (
	huntNumbers = regexp.MustCompile(`[0-9][0-9,.:]*`)
	huntSeq     = regexp.MustCompile(`"Seq": [0-9]+`)
	huntHexes   = regexp.MustCompile(`0x[0-9a-fA-F]+|[0-9a-f]{16,}`)
)

// heard keeps the different answers the page got, to read through afterwards.
func (h *hunt) heard(what, text string) {
	text = huntNumbers.ReplaceAllString(huntHexes.ReplaceAllString(text, "HEX"), "N")
	h.mu.Lock()
	h.texts[what+": "+text]++
	h.mu.Unlock()
}

// do presses a button on a wallet's page, at exchange number at.
func (h *hunt) do(w *huntW, at int, r talk.ActionReq) string {
	out, ran := "", false
	h.as(&w.huntProg, func() {
		b, _ := json.Marshal(r)
		url := "/api/action"
		if at > 0 {
			url += "?ex=x" + strconv.Itoa(at)
		}
		rec := httptest.NewRecorder()
		w.page.ServeHTTP(rec, httptest.NewRequest("POST", url, bytes.NewReader(b)))
		var a struct{ Error string }
		if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil {
			h.wrong("%s's page got an answer to %q it can't read: %v", w.name, r.Action, err)
		}
		out, ran = a.Error, true
	})
	b, _ := json.Marshal(r)
	var short map[string]any
	json.Unmarshal(b, &short)
	for k, v := range short {
		if v == float64(0) || v == "" || v == false {
			delete(short, k)
		}
	}
	b, _ = json.Marshal(short)
	switch {
	case !ran:
		h.say("%s at %s: %s -> it stopped", w.name, h.xs[at].name, b)
		return "stopped"
	case out != "":
		h.say("%s at %s: %s -> %s", w.name, h.xs[at].name, b, out)
		h.heard(r.Action, out)
		if strings.Contains(out, "Something went wrong") && !h.faults {
			h.wrong("%s at %s: %s was answered with %q", w.name, h.xs[at].name, b, out)
		}
	default:
		h.say("%s at %s: %s", w.name, h.xs[at].name, b)
		h.heard(r.Action, "ok")
	}
	return out
}

// look opens what the page shows: it mustn't break, whatever is going on.
func (h *hunt) look(w *huntW, at int) {
	h.as(&w.huntProg, func() {
		for _, u := range []string{"/api/account", "/api/state?chain=btc", "/api/state?chain=ltc", "/api/state?chain=" + third, "/api/state?chain=" + huntCoins()[len(huntCoins())-1], "/api/orders", "/api/history", "/api/notices?since=0",
			"/api/reserves", "/api/markets", "/api/exchanges?chain=btc&side=buy&sats=1000000", "/api/candles?chain=btc&interval=1m"} {
			if at > 0 {
				u += map[bool]string{true: "&", false: "?"}[strings.Contains(u, "?")] + "ex=x" + strconv.Itoa(at)
			}
			rec := httptest.NewRecorder()
			w.page.ServeHTTP(rec, httptest.NewRequest("GET", u, nil))
			var v any
			if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil || rec.Code != 200 && rec.Code != 502 {
				h.wrong("%s's page: %s answered %d %q", w.name, u, rec.Code, rec.Body)
			}
		}
	})
}

// share is the wallet's side of its vault at an exchange, and the exchange's.
func (h *hunt) share(w *huntW, at int, chain string) (user, exch int64) {
	h.as(&w.huntProg, func() {
		e := w.at(at)
		if huntEVM(chain) {
			user, exch, _, _ = e.EthVault(chain)
		} else {
			user, exch, _, _, _ = e.Vault(chain)
		}
	})
	return
}

func (w *huntW) at(at int) *wallet.Wallet {
	if e := w.w.ExchangeAt([]string{wallet.MainKey, "x1"}[at]); e != nil {
		return e
	}
	return w.w
}

// amount is a random number of coins, now and then an awkward one.
func (h *hunt) amount(most int64) int64 {
	switch h.n(12) {
	case 0:
		return most
	case 1:
		return most - int64(h.n(2000))
	case 2:
		return most + 1 + int64(h.n(1000))
	case 3:
		return 1 + int64(h.n(2000))
	case 4:
		return int64(h.n(3)) - 1
	}
	if most < 2 {
		most = basics.Unit / 10
	}
	n := int64(h.n(int(most))) + 1
	for k := h.n(4); k > 0; k-- {
		n = n/10 + 1
	}
	return n
}

func (h *hunt) priceAt(at int, chain string) int64 {
	p, _, err := h.xs[at].x.PriceOf(chain)
	h.ok(err)
	return p
}

// near is a price up to so many percent away from the exchange's.
func (h *hunt) near(at int, chain string, percent float64) int64 {
	p := float64(h.priceAt(at, chain))
	h.mu.Lock()
	f := 1 + (h.rnd.Float64()*2-1)*percent/100
	h.mu.Unlock()
	return basics.RoundPrice(int64(p * f))
}

func (h *hunt) oneStep() {
	h.step++
	if r := rand.New(rand.NewSource(h.seed*1_000_003 + int64(h.step))); h.seed%3 == 2 && r.Intn(25) == 0 { // the operator changes a fee
		if x := h.xs[r.Intn(len(h.xs))]; !x.dead {
			h.as(&x.huntProg, func() {
				x.x.SetFees(exchange.FeesReq{Now: r.Int63n(rules.FeeMost + 1), Book: r.Int63n(rules.FeeMost + 1)})
			})
		}
	}
	// Programs that stopped come back after a while.
	for _, p := range h.progs() {
		if p.dead && h.step >= p.wake {
			h.start(p)
		}
	}
	// New trouble.
	if h.chance(h.crash) {
		p := huntPick(h, h.progs()...)
		if !p.dead {
			n, before := 1+h.n(6), h.chance(0.5)
			h.mu.Lock()
			p.crashIn, p.before = n, before
			h.mu.Unlock()
		}
	}
	if h.chance(h.disk) {
		if p := huntPick(h, h.progs()...); !p.dead {
			p.full = 1 + h.n(4)
			h.say("%s's disk is full for %d saves", p.name, p.full)
		}
	}
	if h.chance(h.loss / 8) {
		x := huntPick(h, h.xs...)
		x.away = h.step + 2 + h.n(12)
		h.say("%s can't be reached until step %d", x.name, x.away)
	}
	h.watchExits()
	for _, x := range h.xs { // a match that waits for a signature may have waited long enough (exchange/book_pairs.go)
		if x.dead {
			continue
		}
		x.x.Mu.Lock()
		for _, c := range huntChains {
			b := x.x.Books[c]
			if b == nil {
				continue
			}
			waits := false
			for _, l := range b.Legs {
				waits = waits || l.Waits()
			}
			if waits && h.chance(0.25) {
				was := len(b.Legs)
				x.x.UndoWaiting(c, b, time.Now().Add(exchange.FillWaitMost+time.Second))
				h.say("%s undoes a match on %s that wasn't signed (%d fills)", x.name, c, was-len(b.Legs))
			}
		}
		x.x.Mu.Unlock()
	}
	if h.chance(h.older) {
		h.oldCopy(huntPick(h, h.ws...))
	}
	if a := h.ws[0]; a.w.KeptCopy != nil {
		if h.chance(0.02) {
			h.skew.Store(int64(huntPick(h, 0, -time.Minute, -3*time.Hour, 2*time.Hour)))
			h.say("%s's clock is %v off", a.name, time.Duration(h.skew.Load()))
		}
		if b := a.w.Backup(); b.Err != "" && !a.dead && h.chance(0.3) {
			h.say("%s picks its copy as the one that counts (%s)", a.name, b.Err)
			h.as(&a.huntProg, a.w.BackupResume)
		}
	}

	w := huntPick(h, h.ws...)
	at := h.n(len(h.xs))
	chain := huntPick(h, huntCoins()...)
	switch k := h.n(100); {
	case k < 14: // a block, on one chain or all
		c := huntPick(h, "btc", "ltc", third, "")
		for _, id := range huntChains {
			if c == "" || c == id {
				h.blocks(id, 1, 0)
			}
		}
		h.say("a block on %s", map[bool]string{true: "every chain", false: c}[c == ""])
		if h.chance(0.8) {
			h.tick()
		}
		return
	case k < 20:
		h.tick()
		return
	case k < 21:
		p := huntPick(h, h.progs()...)
		h.again(p)
		return
	case k < 23: // the exchange's price
		x := huntPick(h, h.xs...)
		if x.dead {
			return
		}
		to := h.near(h.xIndex(x), chain, 6)
		h.say("%s's price of %s is %s", x.name, chain, basics.FmtPrice(to))
		h.as(&x.huntProg, func() {
			if _, err := x.x.Admin(talk.AdminReq{Chain: chain, Price: to}); err != nil && !errors.Is(err, basics.ErrUser) {
				h.wrong("setting a price: %v", err)
			}
		})
		return
	case k < 24:
		x := huntPick(h, h.xs...)
		mode := huntPick(h, "honest", "honest", "honest", "offline", "malicious")
		if x.dead {
			return
		}
		h.say("%s is %s on %s", x.name, mode, chain)
		h.as(&x.huntProg, func() { x.x.Admin(talk.AdminReq{Chain: chain, Mode: mode}) })
		return
	case k < 25:
		h.window(chain)
		return
	case k < 25+h.busy:
		h.together()
		return
	}
	if w.dead {
		return
	}
	req := h.request(w, at, chain)
	if req.Action == "" {
		return
	}
	key := h.vaultKey(w, at, chain)
	h.agree(at, &req)
	h.do(w, at, req)
	h.noteExit(w, at, chain, key, req.Action)
}

// agree puts the fee the page showed in a request, as the page does: mostly
// the exchange's fee now, sometimes an older one.
func (h *hunt) agree(at int, r *talk.ActionReq) {
	book := r.Action == "place" || r.Action == "edit"
	if r.Fee != nil || !book && r.Action != "order" && r.Action != "buy" && r.Action != "convert" || h.chance(0.3) {
		return
	}
	fee := int64(h.n(rules.FeeMost + 1))
	if x := h.xs[at].x; h.chance(0.9) && !h.xs[at].dead { // (one that stopped may have done so with its lock held)
		x.Mu.Lock()
		fee = map[bool]int64{true: x.Fees.Book, false: x.Fees.Now}[book]
		x.Mu.Unlock()
	}
	r.Fee = &fee
}

// quote asks the page what a buy or a one-step swap takes.
func (h *hunt) quote(w *huntW, at int, r wallet.BuyReq) (q wallet.BuyQuote) {
	h.as(&w.huntProg, func() {
		b, _ := json.Marshal(r)
		rec := httptest.NewRecorder()
		w.page.ServeHTTP(rec, httptest.NewRequest("POST", "/api/buy"+map[bool]string{true: "?ex=x1"}[at > 0], bytes.NewReader(b)))
		if err := json.Unmarshal(rec.Body.Bytes(), &q); err != nil {
			h.wrong("%s's page got a quote for %s it can't read: %v", w.name, b, err)
		}
		if strings.Contains(q.Error, "Something went wrong") && !h.faults {
			h.wrong("%s's page got %q for %s", w.name, q.Error, b)
		}
	})
	return
}

// convert is a one-step swap into chain, or a buy as the page asks for it:
// with a quote first.
func (h *hunt) convert(w *huntW, at int, chain string) (req talk.ActionReq) {
	req = talk.ActionReq{Chain: chain, Action: "convert"}
	var from []string
	for _, c := range huntCoins() {
		if u, _ := h.share(w, at, c); u > 0 && c != chain && (c != usdThird || h.chance(0.05)) {
			from = append(from, c)
		}
	}
	if len(from) == 0 || h.chance(0.3) {
		q := h.quote(w, at, wallet.BuyReq{Chain: chain, Sats: h.amount(basics.Unit / 20)})
		if h.chance(0.2) && q.Can > 0 {
			q = h.quote(w, at, wallet.BuyReq{Chain: chain, Sats: q.Can})
		}
		if q.Error == "" && q.Cost < 0 || q.CostMost < q.Cost || q.TradeFeeMost < q.TradeFee {
			h.wrong("%s at %s got a quote that doesn't add up: %+v", w.name, h.xs[at].name, q)
		}
		return talk.ActionReq{Chain: chain, Action: "buy", Sats: q.Sats, Price: q.Most, Fee: &q.Rate}
	}
	req.With = huntPick(h, from...)
	u, _ := h.share(w, at, req.With)
	give := h.amount(u)
	q := h.quote(w, at, wallet.BuyReq{Chain: chain, With: req.With, Give: give})
	if (h.chance(0.25) || q.Give > q.Can && h.chance(0.8)) && q.Can > 0 { // Max
		q = h.quote(w, at, wallet.BuyReq{Chain: chain, With: req.With, Give: q.Can})
		give = q.Give
	}
	if w.dead { // it stopped while asking
		return talk.ActionReq{}
	}
	if q.Error == "" && (q.Least > q.Sats || q.Give != give) {
		h.wrong("%s at %s got a quote for a swap that doesn't add up: %+v", w.name, h.xs[at].name, q)
	}
	req.Sats, req.Least, req.Fee = give, q.Least, &q.Rate
	return req
}

// together does several things at the same moment, as different people and
// tabs do. (No program stops meanwhile: here that would only stop one of the
// things it's doing.)
func (h *hunt) together() {
	crash := h.crash
	h.mu.Lock()
	h.crash = 0
	for _, p := range h.progs() {
		p.crashIn = 0
	}
	h.mu.Unlock()
	h.say("several things at once:")
	var all, after []func()
	run := func(f func()) { all = append(all, f) }
	for n := 2 + h.n(6); n > 0; n-- {
		w, at, chain := huntPick(h, h.ws...), h.n(len(h.xs)), huntPick(h, huntCoins()...)
		if w.dead {
			continue
		}
		req := h.request(w, at, chain)
		if req.Action == "" {
			continue
		}
		key := h.vaultKey(w, at, chain)
		h.agree(at, &req)
		run(func() { h.do(w, at, req) })
		after = append(after, func() { h.noteExit(w, at, chain, key, req.Action) })
	}
	for _, x := range h.xs {
		if x := x; !x.dead && h.chance(0.7) {
			run(func() { h.as(&x.huntProg, x.x.Tick) })
		}
	}
	for _, w := range h.ws {
		if w := w; !w.dead {
			at := h.n(len(h.xs))
			if h.chance(0.7) {
				run(func() { h.as(&w.huntProg, w.w.Tick) })
			}
			if h.chance(0.3) {
				run(func() { h.look(w, at) })
			}
		}
	}
	if !h.tw.dead && h.chance(0.5) {
		run(func() { h.as(&h.tw.huntProg, h.tw.tw.Tick) })
	}
	if h.chance(0.5) {
		c := huntPick(h, huntChains...)
		run(func() { h.blocks(c, 1, 0) })
	}
	var wg sync.WaitGroup
	for _, f := range all {
		f := f
		wg.Add(1)
		go func() { defer wg.Done(); f() }()
	}
	wg.Wait()
	h.crash = crash
	for _, f := range after {
		f()
	}
}

// request is something a wallet's owner asks for at random. A few things it
// does itself; then there's no action in the answer.
func (h *hunt) request(w *huntW, at int, chain string) (req talk.ActionReq) {
	user, exch := h.share(w, at, chain)
	req.Chain = chain
	if chain == usdThird {
		return h.requestUSD(w, at, user, exch)
	}
	dollars := huntHas(huntCoins(), usdThird) && h.chance(0.35) // from or into the dollar vault
	defer func() {
		if !dollars {
			return
		}
		switch {
		case req.Action == "order" && req.Side == "sell":
			req.To = usdThird
		case req.Action == "buy", req.Action == "place":
			req.With = usdThird
		}
	}()
	switch k := h.n(100); {
	case user+exch == 0 && k < 45: // no vault: open one
		req.Action, req.Sats = "lock", 100_000+int64(h.n(basics.Unit/3))
		if h.chance(0.1) {
			req.Sats = h.amount(basics.Unit)
		}
		if chain == third {
			req.PQ = h.chance(0.25) && third == third
		} else {
			req.Hidden = h.chance(0.5)
		}
	case k < 26:
		req.Action, req.Side = "order", huntPick(h, "buy", "sell")
		if h.chance(0.8) { // the side that has coins
			req.Side = map[bool]string{true: "buy", false: "sell"}[exch > user]
		}
		req.Sats = h.amount(map[bool]int64{true: exch, false: user}[req.Side == "buy"])
	case k < 34:
		req.Action, req.Sats = "capacity", 100_000+int64(h.n(basics.Unit/4))
		if h.chance(0.1) {
			req.Sats = h.amount(basics.Unit)
		}
	case k < 58:
		req = h.place(w, at, chain, user, exch)
	case k < 64:
		req.Action, req.ID = "cancel", h.someOrder(w, at)
	case k < 67:
		req.Action, req.ID = "edit", h.someOrder(w, at)
		req.Price, req.Sats = h.near(at, chain, 3), h.amount(basics.Unit/20)
	case k < 70:
		req = h.convert(w, at, chain)
	case k < 73:
		req.Action, req.Sats, req.Price = "buy", h.amount(basics.Unit/20), h.near(at, chain, 3)
	case k < 74:
		req.Action = "stopbuy"
	case k < 77:
		req = h.convert(w, at, chain)
	case k < 82:
		req.Action, req.To = "swap", huntPick(h, huntCoins()...)
		req.Sats = h.amount(user)
		if h.chance(0.85) { // a swap that has a chance: two open vaults, and no more than the other side can pay
			h.goodSwap(w, at, &req)
		}
	case k < 86:
		req.Action = "settle"
	case k < 88:
		req.Action = "exit"
	case k < 89:
		req.Action = "claim"
	case k < 90:
		if chain != third {
			req.Action = "cheat"
			if user+exch > 0 && h.chance(0.8) { // an older state can only follow an exit request
				h.exitFirst(w, at, chain)
			}
		}
	case k < 92:
		h.cash(w, at)
	case k < 94:
		h.send(w, chain)
	case k < 95:
		req.Action = "speedup"
	default:
		h.look(w, at)
	}
	return req
}

func huntHas(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// requestUSD is request for dollars.
func (h *hunt) requestUSD(w *huntW, at int, user, exch int64) (req talk.ActionReq) {
	req.Chain = usdThird
	cents := func(most int64) int64 {
		n := h.amount(most)
		if h.chance(0.95) {
			n = n / basics.USDCent * basics.USDCent
		}
		return n
	}
	switch k := h.n(100); {
	case k < 35 || user+exch == 0 && k < 60: // move some in
		req.Action, req.Sats = "buy", cents(3000*basics.Unit)
	case k < 38: // the dollars in the wallet
		req.Action, req.Sats = "lock", cents(1000*basics.Unit)
	case k < 52: // move some out
		req.Action, req.Side, req.Sats = "order", "sell", cents(user)
	case k < 58:
		req.Action, req.Side, req.Sats = "order", "buy", cents(exch)
	case k < 72:
		req.Action = "swap"
		h.goodSwap(w, at, &req)
	case k < 75:
		req.Action, req.Sats = "capacity", cents(2000*basics.Unit)
	case k < 76:
		req.Action = "stopbuy"
	case k < 81:
		req.Action = "settle"
	case k < 84:
		req.Action = "exit"
	case k < 87:
		req.Action = "claim"
	case k < 93:
		h.send(w, usdThird)
	default:
		h.look(w, at)
	}
	return req
}

// goodSwap picks the coins and the amount so the swap can go through.
func (h *hunt) goodSwap(w *huntW, at int, req *talk.ActionReq) {
	have := map[string][2]int64{}
	var open []string
	for _, c := range huntCoins() {
		if u, e := h.share(w, at, c); u+e > 0 {
			have[c] = [2]int64{u, e}
			open = append(open, c)
		}
	}
	if len(open) < 2 { // open another vault first
		for _, c := range huntChains {
			if _, ok := have[c]; !ok {
				*req = talk.ActionReq{Chain: c, Action: "lock", Sats: 100_000 + int64(h.n(basics.Unit/3))}
			}
		}
		return
	}
	i := h.n(len(open))
	j := (i + 1 + h.n(len(open)-1)) % len(open)
	from, to := open[i], open[j]
	most := have[from][0]
	if p, q := h.priceAt(at, from), h.priceAt(at, to); p > 0 && q > 0 {
		most = min(most, int64(float64(have[to][1])*float64(q)/float64(p)))
	}
	if most < 2 { // the exchange needs coins in the other vault first
		*req = talk.ActionReq{Chain: to, Action: "capacity", Sats: 100_000 + int64(h.n(basics.Unit/4))}
		return
	}
	req.Chain, req.To, req.Sats = from, to, h.amount(most)
	if from == usdThird && h.chance(0.9) {
		req.Sats = req.Sats / basics.USDCent * basics.USDCent
	}
}

// exitFirst requests an exit and lets a block in, as someone about to publish
// an older state would.
func (h *hunt) exitFirst(w *huntW, at int, chain string) {
	key := h.vaultKey(w, at, chain)
	h.do(w, at, talk.ActionReq{Chain: chain, Action: "exit"})
	h.noteExit(w, at, chain, key, "exit")
	if h.chance(0.7) {
		h.blocks(chain, 1, 0)
	}
}

func (h *hunt) xIndex(x *huntX) int {
	for i := range h.xs {
		if h.xs[i] == x {
			return i
		}
	}
	return 0
}

func (h *hunt) someOrder(w *huntW, at int) int {
	var ids []int
	h.as(&w.huntProg, func() {
		e := w.at(at)
		e.Mu.Lock()
		defer e.Mu.Unlock()
		for id := range e.Placed {
			ids = append(ids, id)
		}
	})
	if len(ids) == 0 || h.chance(0.05) {
		return h.n(20)
	}
	sort.Ints(ids)
	return ids[len(ids)-1-h.n(min(len(ids), 4))]
}

func (h *hunt) place(w *huntW, at int, chain string, user, exch int64) talk.ActionReq {
	r := talk.ActionReq{Chain: chain, Action: "place", Side: huntPick(h, "buy", "sell"), Price: h.near(at, chain, 2)}
	if h.chance(0.7) { // the side that has coins
		r.Side = map[bool]string{true: "buy", false: "sell"}[exch > user]
	}
	r.Sats = h.amount(map[bool]int64{true: exch, false: user}[r.Side == "buy"] / 2)
	p := h.priceAt(at, chain)
	switch h.n(10) {
	case 0, 1: // a stop order
		r.Trigger, r.Above = h.near(at, chain, 5), h.chance(0.5)
		if h.chance(0.8) { // on the right side of the price
			r.Above = r.Trigger > p
		}
		r.Price = h.near(at, chain, 8)
	case 2: // a trailing stop
		r.Trail = int64(10 + h.n(600))
		r.Above = r.Side == "buy"
		d := p * r.Trail / 10_000
		if r.Above {
			r.Trigger = basics.RoundPrice(p + d)
			r.Price = basics.RoundPrice(r.Trigger + r.Trigger/100)
		} else {
			r.Trigger = basics.RoundPrice(p - d)
			r.Price = basics.RoundPrice(r.Trigger - r.Trigger/100)
		}
	case 3:
		r.Link = h.someOrder(w, at)
	case 4:
		r.FillNow = true
	case 5:
		r.Until = time.Now().Unix() + 61 + int64(h.n(100))
	}
	return r
}

// cash adds test cash. Nothing goes wrong on the way: the exchange says how
// much it added, and that's the only record of it.
func (h *hunt) cash(w *huntW, at int) {
	x := h.xs[at]
	if x.dead || x.away > h.step || x.crashIn > 0 || w.crashIn > 0 || x.full > 0 || w.full > 0 {
		return
	}
	faults := h.faults
	h.faults = false
	h.do(w, at, talk.ActionReq{Chain: "btc", Action: "cash"})
	h.faults = faults
}

// send pays another wallet.
func (h *hunt) send(w *huntW, chain string) {
	to := huntPick(h, h.ws...)
	if to == w {
		return
	}
	var q wallet.SendQuote
	var err error
	req := wallet.SendReq{Chain: chain, Sats: h.amount(basics.Unit / 10), All: h.chance(0.05)}
	if chain == usdThird {
		req.Sats = h.amount(500*basics.Unit) / basics.USDCent * basics.USDCent
	}
	if to.dead {
		return
	}
	var script []byte
	if huntEVM(chain) {
		req.Address = to.w.EthAddress(chain)
	} else {
		script = to.w.WalletScript(chain)
		req.Address = to.w.Address(chain)
	}
	h.as(&w.huntProg, func() { q, err = w.w.Send(req, true) })
	h.say("%s sends %s %d to %s -> %v %v", w.name, chain, req.Sats, to.name, q.Txid, err)
	if err != nil {
		h.heard("send", err.Error())
		if !errors.Is(err, basics.ErrUser) && !h.faults {
			h.wrong("sending: %v", err)
		}
	}
	if !huntEVM(chain) {
		// Whatever the sender heard, look in the node for what arrived.
		h.arrived(chain, to, script)
	}
}

// arrivedLate: a payment the node didn't take at first was sent again later.
func (h *hunt) arrivedLate() {
	for _, g := range h.gifts {
		h.ledger.read(g.chain)
		for op, o := range h.ledger.outs[g.chain] {
			if !bytes.Equal(o.PkScript, g.script) || h.ledger.spent[g.chain][op] != nil {
				continue
			}
			known := false
			g.to.w.Mu.Lock()
			for _, u := range g.to.w.Chains[g.chain].Coins {
				known = known || u.Op == op
			}
			g.to.w.Mu.Unlock()
			if !known {
				h.as(&g.to.huntProg, func() { g.to.w.AddCoins(g.chain, op, o.Value); g.to.w.Save() })
			}
		}
	}
}

type huntGift struct {
	chain  string
	to     *huntW
	script []byte
}

// arrived tells a wallet about the coins paid to one of its addresses.
func (h *hunt) arrived(chain string, to *huntW, script []byte) {
	h.gifts = append(h.gifts, huntGift{chain, to, script})
	rpc := h.utxoEngine(chain).RPC
	ids, err := rpc.GetRawMempool()
	h.ok(err)
	for _, id := range ids {
		tx, err := rpc.GetRawTransaction(id)
		if err != nil {
			continue
		}
		for i, o := range tx.MsgTx().TxOut {
			if bytes.Equal(o.PkScript, script) {
				m := huntMail{chain, wire.OutPoint{Hash: *id, Index: uint32(i)}, o.Value}
				if to.dead {
					to.mail = append(to.mail, m)
				} else {
					faults := h.faults
					h.faults = false
					h.as(&to.huntProg, func() { to.w.AddCoins(chain, m.op, m.amt); to.w.Save() })
					h.faults = faults
				}
			}
		}
	}
}

// ---- keeping track of exits

func (h *hunt) vaultKey(w *huntW, at int, chain string) (key string) {
	h.as(&w.huntProg, func() {
		e := w.at(at)
		e.Mu.Lock()
		defer e.Mu.Unlock()
		if huntEVM(chain) {
			if v := e.EVM[chain].Vault; v != nil && v.Closed == "" {
				key = h.xs[at].name + "/" + chain + "/" + v.Key()
			}
		} else if v := e.Chains[chain].Vault; v != nil && v.Closed == "" {
			key = h.xs[at].name + "/" + chain + "/" + v.ID
		}
	})
	return
}

func (h *hunt) noteExit(w *huntW, at int, chain, key, action string) {
	if key == "" {
		return
	}
	switch action {
	case "cheat":
		h.cheats[key] = true
		h.exits[key] = true
	case "exit", "claim", "settle":
		h.exits[key] = true
	}
}

// watchExits remembers when an exchange isn't there, or isn't honest, while
// one of its vaults is in an exit: then it may lose out itself.
func (h *hunt) watchExits() {
	for _, x := range h.xs {
		for _, c := range huntCoins() {
			mode := ""
			if huntEVM(c) {
				mode = x.x.EVM[c].Mode
			} else {
				mode = x.x.Chains[c].Mode
			}
			if x.away > h.step || x.dead || mode != "honest" {
				for key := range h.exits {
					if strings.HasPrefix(key, x.name+"/"+c+"/") {
						h.alone[key] = true
					}
				}
			}
			if mode == "honest" && !x.dead {
				continue
			}
			for key := range h.exits {
				if strings.HasPrefix(key, x.name+"/"+c+"/") {
					h.taint[key] = true
				}
			}
		}
	}
}

// ---- the hunt

func (h *hunt) run(steps int) bool {
	for _, w := range h.ws { // the pages open
		h.start(&w.huntProg)
	}
	for _, w := range h.ws {
		for at := range h.xs {
			h.cash(w, at)
			h.cash(w, at)
		}
	}
	h.faults = true
	for i := 0; i < steps && len(h.found) == 0; i++ {
		h.oneStep()
		if i%60 == 59 {
			h.rest("on the way")
		}
	}
	if len(h.found) == 0 {
		h.finish()
	}
	h.faults = false
	if len(h.found) > 0 {
		h.keep()
	}
	return len(h.found) == 0
}

// keep writes down what happened, and the programs' files as they are.
func (h *hunt) keep() {
	dir := os.Getenv("CASTLEKEEP_HUNT_LOG")
	h.mu.Lock()
	log := strings.Join(h.log, "\n")
	h.mu.Unlock()
	if dir == "" {
		tail := h.log
		if len(tail) > 80 {
			tail = tail[len(tail)-80:]
		}
		h.t.Logf("seed %d, the last steps:\n%s", h.seed, strings.Join(tail, "\n"))
		return
	}
	dir = filepath.Join(dir, fmt.Sprintf("seed-%d", h.seed))
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "log.txt"), []byte(log+"\n"), 0o644)
	for _, p := range h.progs() {
		if b, err := os.ReadFile(p.file); err == nil {
			os.WriteFile(filepath.Join(dir, filepath.Base(p.file)), b, 0o644)
		}
		if b, err := os.ReadFile(store.ChangesFile(p.file)); err == nil {
			os.WriteFile(filepath.Join(dir, filepath.Base(store.ChangesFile(p.file))), b, 0o644)
		}
	}
}

func envInt(name string, or int64) int64 {
	if n, err := strconv.ParseInt(os.Getenv(name), 10, 64); err == nil {
		return n
	}
	return or
}

func TestHunt(t *testing.T) {
	seed, steps := envInt("CASTLEKEEP_HUNT_SEED", 1), int(envInt("CASTLEKEEP_HUNT_STEPS", 180))
	long, _ := time.ParseDuration(os.Getenv("CASTLEKEEP_HUNT"))
	texts := map[string]int{}
	until := time.Now().Add(long)
	bad := 0
	for n := int64(0); n == 0 || time.Now().Before(until); n++ {
		t.Run(fmt.Sprint("seed", seed+n), func(t *testing.T) {
			at := time.Now()
			done := make(chan struct{})
			defer close(done)
			h := newHunt(t, seed+n)
			go func() { // a program that hangs
				for last := int64(-1); ; {
					select {
					case <-done:
						return
					case <-time.After(90 * time.Second):
					}
					if n := h.moves.Load(); n != last {
						last = n
						continue
					}
					buf := make([]byte, 4<<20)
					h.wrong("nothing moves any more (step %d):\n%s", h.step, buf[:runtime.Stack(buf, true)])
					h.keep()
					stopEngines()
					os.Exit(3)
				}
			}()
			if !h.run(steps) {
				bad++
				t.Errorf("seed %d, step %d: %s", h.seed, h.step, strings.Join(h.found, "\n"))
			}
			t.Logf("seed %d: %d steps in %s", h.seed, h.step, time.Since(at).Round(time.Second))
			for k, v := range h.texts {
				texts[k] += v
			}
		})
		if bad >= 5 || huntDry {
			break
		}
	}
	if dir := os.Getenv("CASTLEKEEP_HUNT_LOG"); dir != "" {
		var lines []string
		for k, v := range texts {
			lines = append(lines, fmt.Sprintf("%6d  %s", v, k))
		}
		sort.Strings(lines)
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, fmt.Sprintf("texts-%d.txt", seed)), []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	}
}
