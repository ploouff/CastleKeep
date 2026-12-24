package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	mrand "math/rand"
	"net/http/httptest"
	"testing"
	"time"
)

// simNode is the stand-in chain behind a real HTTP server.
func simNode(t *testing.T) (*solSim, *solNode) {
	s := newSolSim()
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	return s, newSolNode(srv.URL)
}

func solKey() (ed25519.PrivateKey, solAddr) {
	_, k, _ := ed25519.GenerateKey(rand.Reader)
	return k, solAddrOf(k)
}

// TestSolanaSame runs the same random steps on the stand-in chain and on the
// real vault program on Solana's own test chain, and wants the same answers,
// the same vaults and the same balances.
func TestSolanaSame(t *testing.T) {
	p := solProgram{solSimProgram}
	sim, a := simNode(t)
	b := startSolana(t, p.addr)
	keys := []ed25519.PrivateKey{}
	who := []solAddr{}
	for i := 0; i < 4; i++ { // the user, the exchange, a stranger, and whoever pays the fees
		k, at := solKey()
		keys, who = append(keys, k), append(who, at)
		if err := b.ask("requestAirdrop", nil, at.String(), uint64(1000e9)); err != nil {
			t.Fatal(err)
		}
		sim.give(at, 1000e9)
	}
	u, x := who[0], who[1]
	for i := 0; ; i++ {
		if n, _ := b.balance(who[3]); n > 0 {
			break
		} else if i == 100 {
			t.Fatal("no test coins came")
		}
		time.Sleep(200 * time.Millisecond)
	}
	r := mrand.New(mrand.NewSource(20261225))
	const vaults = 10
	at := func(id uint64) solAddr { return solVaultAddr(p.addr, u, x, id) }
	why := func(err error) (int, string) {
		var no *solRefused
		if err == nil {
			return 0, ""
		} else if errors.As(err, &no) {
			return no.code, no.why
		}
		t.Fatalf("no answer: %v", err)
		return 0, ""
	}
	started, counts := time.Now(), map[string]int{}
	left, ended := map[uint64]time.Time{}, map[uint64]time.Time{}
	for n := 0; time.Since(started) < 72*time.Second; n++ {
		id := uint64(r.Intn(vaults))
		v := at(id)
		kind := r.Intn(12)
		// Near the end of a window the two clocks could disagree.
		if e, ok := ended[id]; ok { // (removing it waits for a window too)
			if d := time.Since(e); d > 52*time.Second && d < 66*time.Second {
				continue
			}
		}
		if l, ok := left[id]; ok {
			if d := time.Since(l); d > 52*time.Second && d < 66*time.Second {
				continue
			}
		} else if kind == 3 && time.Since(started) > 5*time.Second {
			continue // (leave early, so there's time to see the end)
		}
		signer := r.Intn(8)
		nonce, share := uint64(r.Intn(9)), uint64(r.Intn(12))*1e9/2
		by := func(usual int) solAddr { // mostly who should, sometimes somebody else
			if signer < 3 {
				return who[signer]
			}
			return who[usual]
		}
		breakIt := r.Intn(6)
		steps := func(n *solNode) []solStep {
			signed := func(settle bool) []solStep {
				var opened uint64
				if k, err := n.vault(p.addr, v); err != nil {
					t.Fatal(err)
				} else if k != nil {
					opened = k.Opened
				}
				msg, st := solStateMsg(v, opened, nonce, share), p.submit(v, nonce, share)
				if settle != (breakIt == 1) { // (1: the other kind's signatures)
					msg = solSettleMsg(v, opened, nonce, share)
				}
				if settle {
					st = p.settle(v, nonce, share)
				}
				us, xs := ed25519.Sign(keys[0], msg), ed25519.Sign(keys[1], msg)
				if breakIt == 2 {
					us, xs = xs, us
				}
				check := solBothSigned(u, x, us, xs, msg)
				if breakIt == 3 {
					check.data[4]++
				}
				if breakIt == 4 {
					return []solStep{st, check}
				}
				return []solStep{check, st}
			}
			switch kind {
			case 0:
				return []solStep{p.open(u, x, id, time.Duration(59+r.Intn(1)+min(breakIt, 1))*time.Second, uint64(min(breakIt, 5))*1e9)}
			case 1, 2:
				return []solStep{p.fund(by(1), v, share)}
			case 3:
				return []solStep{p.exit(by(0), v)}
			case 4, 5, 6:
				return signed(false)
			case 7:
				return signed(true)
			case 8:
				return []solStep{p.finalize(v)}
			case 9:
				return []solStep{p.pay(v, by(0))}
			case 10:
				return []solStep{p.pay(v, by(1))}
			}
			return []solStep{p.remove(v, by(0))}
		}
		_, ea := a.send(steps(a), keys[3], keys[0], keys[1], keys[2])
		if ea == nil {
			sim.mine(1, 0)
		}
		idB, eb := b.send(steps(b), keys[3], keys[0], keys[1], keys[2])
		for eb == nil {
			done, err := b.done(idB)
			if err != nil {
				eb = err
			} else if done {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		ca, wa := why(ea)
		cb, wb := why(eb)
		// (Which step is refused, and why, has to be the same. Broken checks
		// by Solana's own programs have other words for it.)
		if (ea == nil) != (eb == nil) || ca != cb || ca == 0 && wa != wb && breakIt != 2 && breakIt != 3 {
			t.Fatalf("step %d (kind %d on vault %d, broken %d): the stand-in says %q, Solana says %q", n, kind, id, breakIt, wa, wb)
		}
		if ea == nil {
			counts["done"]++
			if kind == 0 { // settling is refused in the block that opened it: be past that on both
				k, err := b.vault(p.addr, v)
				for slot := uint64(0); err == nil && slot <= k.Opened; time.Sleep(50 * time.Millisecond) {
					err = b.ask("getSlot", &slot, map[string]string{"commitment": "confirmed"})
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if kind == 3 {
				left[id] = time.Now()
			}
		} else {
			counts[wa]++
		}
		va, err := a.vault(p.addr, v)
		vb, err2 := b.vault(p.addr, v)
		if err != nil || err2 != nil || (va == nil) != (vb == nil) {
			t.Fatalf("step %d: %v %v %+v %+v", n, err, err2, va, vb)
		}
		if _, ok := ended[id]; va == nil || va.Ended == 0 {
			delete(ended, id)
		} else if !ok {
			ended[id] = time.Now()
		}
		if va != nil {
			ka, kb := *va, *vb
			ka.Opened, ka.ExitStart, ka.Ended = 0, min(ka.ExitStart, 1), min(ka.Ended, 1)
			kb.Opened, kb.ExitStart, kb.Ended = 0, min(kb.ExitStart, 1), min(kb.Ended, 1)
			if ka != kb {
				t.Fatalf("step %d (kind %d): the stand-in has %+v, Solana has %+v", n, kind, ka, kb)
			}
		}
	}
	for i, name := range []string{"the user", "the exchange", "the stranger", "the payer"} {
		na, _ := a.balance(who[i])
		nb, _ := b.balance(who[i])
		if na != nb {
			t.Errorf("%s has %d lamports on the stand-in and %d on Solana", name, na, nb)
		}
	}
	t.Logf("%v", counts)
	if counts["done"] < 60 || len(counts) < 14 {
		t.Errorf("too few different things happened")
	}
}

// TestSolanaSim: what's different from a contract call: blocks, waiting
// transactions, the ones that got too old, and skipping time.
func TestSolanaSim(t *testing.T) {
	p := solProgram{solSimProgram}
	s, n := simNode(t)
	uk, u := solKey()
	xk, x := solKey()
	s.give(u, 10e9)
	s.give(x, 10e9)
	v := solVaultAddr(p.addr, u, x, 5)
	id, err := n.send([]solStep{p.open(u, x, 5, 24*time.Hour, 3e9)}, uk)
	if err != nil {
		t.Fatal(err)
	}
	if done, _ := n.done(id); done {
		t.Fatal("in a block before one was mined")
	}
	if _, err := n.send([]solStep{p.fund(x, v, 1e9)}, xk); err != nil {
		t.Fatalf("on top of what's waiting: %v", err)
	}
	s.mine(1, 0)
	if done, err := n.done(id); !done || err != nil {
		t.Fatal(done, err)
	}
	if k, err := n.vault(p.addr, v); err != nil || k.Amount != 4e9 {
		t.Fatal(k, err)
	}
	// Signed, but sent 150 blocks later: never happens.
	block, _ := n.block()
	old, _, err := solSign(block, []solStep{p.exit(u, v)}, uk)
	if err != nil {
		t.Fatal(err)
	}
	s.mine(solBlocksOld, 0)
	if err := n.ask("sendTransaction", nil, base64.StdEncoding.EncodeToString(old)); err == nil {
		t.Fatal("a transaction that's too old was taken")
	}
	step := func(st solStep, k ed25519.PrivateKey) error {
		_, err := n.send([]solStep{st}, k)
		s.mine(1, 0)
		return err
	}
	if err := step(p.exit(u, v), uk); err != nil {
		t.Fatal(err)
	}
	if err := step(p.finalize(v), uk); err == nil || err.Error() != solRefusals[14] {
		t.Fatal(err)
	}
	s.mine(1, 24*3600)
	if err := step(p.finalize(v), uk); err != nil {
		t.Fatal(err)
	}
	// Paying into an empty address less than it may hold is refused, as on Solana.
	_, nobody := solKey()
	tr := solStep{program: solSystem, accts: []solAcct{{u, true, true}, {nobody, false, true}}, data: append([]byte{2, 0, 0, 0}, le64(1000)...)}
	if err := step(tr, uk); err == nil {
		t.Fatal("1000 lamports in an empty account")
	}
}
