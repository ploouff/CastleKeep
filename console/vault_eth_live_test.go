//go:build !js

package main

// The whole life of a vault on a public EVM test network, run the way the
// live site runs: blocks come by themselves, the programs keep what they read
// for a moment, and the page, the wallet and the exchange all look at the
// chain at the same time. (The other tests mine when they want and read
// everything fresh, which hid a vault that never opened.)

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
)

type liveSite struct {
	*publicEnv
	page *wallet.WalletEngine
	stop chan struct{}
	wg   sync.WaitGroup
}

func newLiveSite(t *testing.T, exitSecs int64) *liveSite {
	s, page := openReady(t, exitSecs)
	l := &liveSite{publicEnv: s, page: page, stop: make(chan struct{})}
	nodes.CacheFor = 700 * time.Millisecond // 4 s with blocks every 12: here a block takes 1.5 to 2
	s.automine(false)
	every := func(d time.Duration, do func()) {
		l.wg.Add(1)
		go func() {
			defer l.wg.Done()
			for {
				select {
				case <-l.stop:
					return
				case <-time.After(d):
					do()
				}
			}
		}()
	}
	every(1500*time.Millisecond, func() { (&nodes.EthEngine{URL: s.url}).Call("evm_mine") })
	every(170*time.Millisecond, s.x.Tick)
	every(330*time.Millisecond, s.w.Tick)
	every(230*time.Millisecond, func() { page.Snapshot() })
	t.Cleanup(l.end)
	return l
}

func (l *liveSite) end() {
	select {
	case <-l.stop:
	default:
		close(l.stop)
	}
	l.wg.Wait()
}

// wait is what a person does: look at the page until it says so.
func (l *liveSite) wait(status string) *talk.VaultView {
	l.t.Helper()
	var v *talk.VaultView
	for at := time.Now(); time.Since(at) < 15*time.Second; time.Sleep(100 * time.Millisecond) {
		if v = l.page.Snapshot().Vault; v != nil && v.Status == status {
			return v
		}
	}
	l.t.Fatalf("the vault didn't get to %q: %+v (fault %q)", status, v, l.we.Vault.ExchFault)
	return nil
}

func (l *liveSite) do(r talk.ActionReq) {
	l.t.Helper()
	if err := l.page.Do(r); err != nil {
		l.t.Fatalf("%s: %v", r.Action, err)
	}
}

func TestLiveSite(t *testing.T) {
	for _, pq := range []bool{false, true} {
		t.Run(map[bool]string{false: "Ordinary", true: "Quantum"}[pq], func(t *testing.T) {
			l := newLiveSite(t, 60)
			start := l.w.EthBalance("eth")

			// Lock, trade, get buying capacity twice, trade it away, settle.
			l.do(talk.ActionReq{Action: "lock", Sats: 10_000_000, PQ: pq})
			l.wait("open")
			l.do(talk.ActionReq{Action: "order", Side: "sell", Sats: 4_000_000})
			for i := 0; i < 2; i++ {
				l.do(talk.ActionReq{Action: "capacity", Sats: 5_000_000})
				l.wait("funding")
				l.wait("open")
				l.do(talk.ActionReq{Action: "order", Side: "buy", Sats: 1_000_000})
				l.do(talk.ActionReq{Action: "order", Side: "sell", Sats: 500_000})
			}
			v := l.wait("open")
			want := int64(10_000_000-4_000_000+2*500_000) - 2*rules.CapacityFee(5_000_000)
			if v.UserSats != want || v.UserSats+v.ExchSats != 20_000_000 {
				t.Fatalf("yours %d, the exchange's %d, want yours %d of 20000000", v.UserSats, v.ExchSats, want)
			}
			l.do(talk.ActionReq{Action: "settle"})
			l.wait("closed")
			if got := l.balanceAfter(start); got > want-10_000_000 || got < want-10_000_000-ethGas {
				t.Fatalf("wallet change %d, want %d less gas", got, want-10_000_000)
			}

			// Straight on to a second vault, and out of it alone.
			start = l.w.EthBalance("eth")
			l.do(talk.ActionReq{Action: "lock", Sats: 10_000_000, PQ: pq})
			l.wait("open")
			l.do(talk.ActionReq{Action: "order", Side: "sell", Sats: 1_000_000})
			l.do(talk.ActionReq{Action: "exit"})
			for at := time.Now(); l.wait("exit_window").BestState != l.states()-1; time.Sleep(100 * time.Millisecond) {
				if time.Since(at) > 15*time.Second {
					t.Fatal("nobody submitted the newest state during the exit window")
				}
			}
			nodeCall(t, l.url, "evm_increaseTime", 61)
			l.wait("ready")
			l.do(talk.ActionReq{Action: "claim"})
			l.wait("closed")
			if got := l.balanceAfter(start); got > -1_000_000 || got < -1_000_000-2*ethGas {
				t.Fatalf("after the exit: wallet change %d, want -1000000 less gas", got)
			}
			if n := len(l.w.NoticeList); n != 0 {
				t.Fatalf("problems were reported: %+v", l.w.NoticeList)
			}
			for _, e := range l.page.Snapshot().Events {
				if e.Kind == "bad" {
					t.Fatalf("a problem in the activity list: %+v", e)
				}
			}
		})
	}
}

// balanceAfter is how much the wallet's coins changed since start, read once
// nothing remembered can be older than the last block.
func (l *liveSite) balanceAfter(start int64) int64 {
	time.Sleep(nodes.CacheFor + 100*time.Millisecond)
	return l.w.EthBalance("eth") - start
}

// TestNodeSilent: the public node stops answering, or hangs. The page keeps
// showing what you own and says so, and the wallet doesn't freeze.
func TestNodeSilent(t *testing.T) {
	s, page := openReady(t, 3600)
	oldRest, oldClient := nodes.NodeRest, nodes.PublicClient
	nodes.NodeRest, nodes.PublicClient = 400*time.Millisecond, &http.Client{Timeout: 700 * time.Millisecond}
	defer func() { nodes.NodeRest, nodes.PublicClient = oldRest, oldClient }()

	var trouble atomic.Int32 // 0 = fine, 1 = answers with an error page, 2 = hangs
	asked := new(atomic.Int32)
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		switch trouble.Load() {
		case 1:
			rw.WriteHeader(http.StatusBadGateway)
			return
		case 2:
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
			return
		}
		b, _ := io.ReadAll(r.Body)
		resp, err := http.Post(s.url, "application/json", bytes.NewReader(b))
		if err != nil {
			return
		}
		defer resp.Body.Close()
		io.Copy(rw, resp.Body)
	}))
	defer srv.Close()
	s.we.C.URL, s.we.Q.URL = srv.URL, srv.URL

	s.ok(s.w.EthOpen("eth", 10_000_000, false))
	s.tick()
	s.ok(s.w.Order("eth", "sell", 4_000_000))
	s.ok(s.w.Exit("eth"))
	s.tick()
	before := page.Snapshot()
	if before.NodeDown != "" || before.Vault.Status != "exit_window" || before.WalletSats == 0 {
		t.Fatalf("while all is well: %+v", before)
	}
	engines := []talk.Engine{page}
	for _, how := range []int32{1, 2} {
		trouble.Store(how)
		at := time.Now()
		var now talk.Snapshot
		for i := 0; i < 4; i++ {
			s.w.Tick()
			now = page.Snapshot()
		}
		took := time.Since(at)
		if now.NodeDown == "" || now.Height != before.Height || now.WalletSats != before.WalletSats || now.Vault.Status != "exit_window" || now.Vault.Locked != before.Vault.Locked {
			t.Fatalf("trouble %d: the page shows block %d, %d in the wallet, %+v (%q)", how, now.Height, now.WalletSats, now.Vault, now.NodeDown)
		}
		if took > 5*time.Second {
			t.Fatalf("trouble %d: the wallet was held up for %v", how, took)
		}
		t.Logf("trouble %d: four rounds in %v. %s", how, took.Round(time.Millisecond), now.NodeDown)
		s.w.Values = nil
		s.w.NoteValue(talk.ShowAccount(talk.NewAccount(), engines))
		if len(s.w.Values) != 0 {
			t.Fatal("the value chart got a point while the node was silent")
		}
		trouble.Store(0)
		for at := time.Now(); time.Since(at) < 7*nodes.NodeRest; time.Sleep(50 * time.Millisecond) {
			s.w.Tick()
			if now = page.Snapshot(); now.NodeDown == "" {
				break
			}
		}
		if now.NodeDown != "" {
			t.Fatalf("the node is back, but the page says %q", now.NodeDown)
		}
		s.w.NoteValue(talk.ShowAccount(talk.NewAccount(), engines))
		if len(s.w.Values) != 1 {
			t.Fatal("no point on the value chart once the node was back")
		}
	}
}
