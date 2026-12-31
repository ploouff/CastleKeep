//go:build !js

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

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
)

// simNode is the stand-in chain behind a real HTTP server.
func simNode(t *testing.T) (*nodes.SolSim, *nodes.SolNode) {
	s := nodes.NewSolSim()
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	return s, nodes.NewSolNode(srv.URL)
}

func solKey() (ed25519.PrivateKey, nodes.SolAddr) {
	_, k, _ := ed25519.GenerateKey(rand.Reader)
	return k, nodes.SolAddrOf(k)
}

// TestSolanaSame runs the same random steps on the stand-in chain and on the
// real vault program on Solana's own test chain, and wants the same answers,
// the same vaults and the same balances.
func TestSolanaSame(t *testing.T) { solanaSame(t, nodes.SolProgram{Addr: nodes.SolSimProgram}) }

// TestSolanaSameDollars: the dollar program too, and what it needs of the
// token programs. Some steps also name a wrong account.
func TestSolanaSameDollars(t *testing.T) {
	solanaSame(t, nodes.SolProgram{Addr: nodes.SolSimDollars, USD: true})
}

func solanaSame(t *testing.T, p nodes.SolProgram) {
	const coin = uint64(1e9) // (10 of these to a dollar)
	sim, a := simNode(t)
	b := startSolana(t, p.Addr)
	keys := []ed25519.PrivateKey{}
	who := []nodes.SolAddr{}
	for i := 0; i < 4; i++ { // the user, the exchange, a stranger, and whoever pays the fees
		k, at := solKey()
		keys, who = append(keys, k), append(who, at)
		if err := b.Ask("requestAirdrop", nil, at.String(), uint64(1000e9)); err != nil {
			t.Fatal(err)
		}
		sim.Give(at, 1000e9)
	}
	u, x := who[0], who[1]
	for i := 0; ; i++ {
		if n, _ := b.Balance(who[3]); n > 0 {
			break
		} else if i == 100 {
			t.Fatal("no test coins came")
		}
		time.Sleep(200 * time.Millisecond)
	}
	r := mrand.New(mrand.NewSource(20261225))
	const vaults = 10
	waitB := func(id string) error {
		for {
			if done, err := b.Done(id); done || err != nil {
				return err
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	accounts := []nodes.SolAddr{}
	if p.USD {
		first := []nodes.SolStep{p.MakeDollar(who[3])}
		for _, a := range who[:3] {
			first = append(first, p.MakeAccount(who[3], a), p.Mint(p.DollarsOf(a), 1000*coin))
		}
		if _, err := a.Send(first, keys[3]); err != nil {
			t.Fatal(err)
		}
		sim.Mine(1, 0)
		id, err := b.Send(first, keys[3])
		if err == nil {
			err = waitB(id)
		}
		if err != nil {
			t.Fatal(err)
		}
		accounts = append(accounts, who...)
		for _, a := range who {
			accounts = append(accounts, p.DollarsOf(a))
		}
		accounts = append(accounts, p.Dollar(), p.Purse(nodes.SolVaultAddr(p.Addr, u, x, 0)), nodes.SolVaultAddr(p.Addr, u, x, 1), nodes.SolToken, nodes.SolSystem)
	}
	at := func(id uint64) nodes.SolAddr { return nodes.SolVaultAddr(p.Addr, u, x, id) }
	why := func(err error) (int, string) {
		var no *nodes.SolRefused
		if err == nil {
			return 0, ""
		} else if errors.As(err, &no) {
			return no.Code, no.Why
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
		if p.USD {
			kind = r.Intn(17)
		}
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
		nonce, share := uint64(r.Intn(9)), uint64(r.Intn(12))*coin/2
		by := func(usual int) nodes.SolAddr { // mostly who should, sometimes somebody else
			if signer < 3 {
				return who[signer]
			}
			return who[usual]
		}
		breakIt, wrong, instead := r.Intn(6), r.Intn(7), nodes.SolAddr{}
		if p.USD {
			instead = accounts[r.Intn(len(accounts))]
		}
		steps := func(n *nodes.SolNode) (out []nodes.SolStep) {
			defer func() {
				if last := len(out) - 1; p.USD && breakIt == 5 { // (another account in one place; it can still be the right one)
					accts := append([]nodes.SolAcct{}, out[last].Accts...)
					accts[wrong%len(accts)].Addr = instead
					if s := &accts[wrong%len(accts)]; s.Signs {
						s.Signs = instead == who[0] || instead == who[1] || instead == who[2]
					}
					out[last].Accts = accts
				}
			}()
			signed := func(settle bool) []nodes.SolStep {
				var opened uint64
				if k, err := n.Vault(p.Addr, v); err != nil {
					t.Fatal(err)
				} else if k != nil {
					opened = k.Opened
				}
				msg, st := nodes.SolStateMsg(v, opened, nonce, share), p.Submit(v, nonce, share)
				if settle != (breakIt == 1) { // (1: the other kind's signatures)
					msg = nodes.SolSettleMsg(v, opened, nonce, share)
				}
				if settle {
					st = p.Settle(v, nonce, share)
				}
				us, xs := ed25519.Sign(keys[0], msg), ed25519.Sign(keys[1], msg)
				if breakIt == 2 {
					us, xs = xs, us
				}
				check := nodes.SolBothSigned(u, x, us, xs, msg)
				if breakIt == 3 {
					check.Data[4]++
				}
				if breakIt == 4 {
					return []nodes.SolStep{st, check}
				}
				return []nodes.SolStep{check, st}
			}
			switch kind {
			case 0:
				return []nodes.SolStep{p.Open(u, x, id, time.Duration(59+r.Intn(1)+min(breakIt, 1))*time.Second, uint64(min(breakIt, 5))*coin)}
			case 1, 2:
				return []nodes.SolStep{p.Fund(by(1), v, share)}
			case 3:
				return []nodes.SolStep{p.Exit(by(0), v)}
			case 4, 5, 6:
				return signed(false)
			case 7:
				return signed(true)
			case 8:
				return []nodes.SolStep{p.Finalize(v)}
			case 9:
				return []nodes.SolStep{p.Pay(v, by(0))}
			case 10:
				return []nodes.SolStep{p.Pay(v, by(1))}
			case 12:
				from, to := by(0), who[signer%4]
				return []nodes.SolStep{nodes.SolMove(from, p.DollarsOf(from), p.DollarsOf(to), share*uint64(1+500*(breakIt/4)))}
			case 13:
				return []nodes.SolStep{p.MakeAccount(who[3], by(2))}
			case 14:
				return []nodes.SolStep{p.Mint(p.DollarsOf(by(2)), share+uint64(breakIt/4)*basics.USDStockMint)}
			case 15:
				return []nodes.SolStep{p.MakeDollar(who[3])}
			case 16: // something sent to a vault's purse by mistake
				return []nodes.SolStep{nodes.SolMove(who[2], p.DollarsOf(who[2]), p.Purse(v), share)}
			}
			return []nodes.SolStep{p.Remove(v, by(0))}
		}
		_, ea := a.Send(steps(a), keys[3], keys[0], keys[1], keys[2])
		if ea == nil {
			sim.Mine(1, 0)
		}
		idB, eb := b.Send(steps(b), keys[3], keys[0], keys[1], keys[2])
		if eb == nil {
			eb = waitB(idB)
		}
		ca, wa := why(ea)
		cb, wb := why(eb)
		// (Which step is refused, and why, has to be the same. Broken checks
		// by Solana's own programs have other words for it.)
		if (ea == nil) != (eb == nil) || ca != cb || ca == 0 && wa != wb && breakIt != 2 && breakIt != 3 && breakIt != 5 {
			t.Fatalf("step %d (kind %d on vault %d, broken %d): the stand-in says %q, Solana says %q", n, kind, id, breakIt, wa, wb)
		}
		if ea == nil {
			counts["done"]++
			if kind == 0 { // settling is refused in the block that opened it: be past that on both
				k, err := b.Vault(p.Addr, v)
				for slot := uint64(0); err == nil && slot <= k.Opened; time.Sleep(50 * time.Millisecond) {
					err = b.Ask("getSlot", &slot, map[string]string{"commitment": "confirmed"})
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
		va, err := a.Vault(p.Addr, v)
		vb, err2 := b.Vault(p.Addr, v)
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
		na, _ := a.Balance(who[i])
		nb, _ := b.Balance(who[i])
		if na != nb {
			t.Errorf("%s has %d lamports on the stand-in and %d on Solana", name, na, nb)
		}
		if p.USD {
			has := func(n *nodes.SolNode) uint64 {
				d, _, err := n.Data(nodes.SolToken, p.DollarsOf(who[i]))
				if err != nil {
					t.Fatal(err)
				}
				if a := nodes.ParseSolPurse(d); a != nil {
					return a.Units
				}
				return 0
			}
			if da, db := has(a), has(b); da != db {
				t.Errorf("%s has %d dollar parts on the stand-in and %d on Solana", name, da, db)
			}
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
	p := nodes.SolProgram{Addr: nodes.SolSimProgram}
	s, n := simNode(t)
	uk, u := solKey()
	xk, x := solKey()
	s.Give(u, 10e9)
	s.Give(x, 10e9)
	v := nodes.SolVaultAddr(p.Addr, u, x, 5)
	id, err := n.Send([]nodes.SolStep{p.Open(u, x, 5, 24*time.Hour, 3e9)}, uk)
	if err != nil {
		t.Fatal(err)
	}
	if done, _ := n.Done(id); done {
		t.Fatal("in a block before one was mined")
	}
	if _, err := n.Send([]nodes.SolStep{p.Fund(x, v, 1e9)}, xk); err != nil {
		t.Fatalf("on top of what's waiting: %v", err)
	}
	s.Mine(1, 0)
	if done, err := n.Done(id); !done || err != nil {
		t.Fatal(done, err)
	}
	if k, err := n.Vault(p.Addr, v); err != nil || k.Amount != 4e9 {
		t.Fatal(k, err)
	}
	// Signed, but sent 150 blocks later: never happens.
	block, _ := n.Block()
	old, _, err := nodes.SolSign(block, []nodes.SolStep{p.Exit(u, v)}, uk)
	if err != nil {
		t.Fatal(err)
	}
	s.Mine(nodes.SolBlocksOld, 0)
	if err := n.Ask("sendTransaction", nil, base64.StdEncoding.EncodeToString(old)); err == nil {
		t.Fatal("a transaction that's too old was taken")
	}
	step := func(st nodes.SolStep, k ed25519.PrivateKey) error {
		_, err := n.Send([]nodes.SolStep{st}, k)
		s.Mine(1, 0)
		return err
	}
	if err := step(p.Exit(u, v), uk); err != nil {
		t.Fatal(err)
	}
	if err := step(p.Finalize(v), uk); err == nil || err.Error() != nodes.SolRefusals[14] {
		t.Fatal(err)
	}
	s.Mine(1, 24*3600)
	if err := step(p.Finalize(v), uk); err != nil {
		t.Fatal(err)
	}
	// Paying into an empty address less than it may hold is refused, as on Solana.
	_, nobody := solKey()
	tr := nodes.SolStep{Program: nodes.SolSystem, Accts: []nodes.SolAcct{{Addr: u, Signs: true, Writes: true}, {Addr: nobody, Signs: false, Writes: true}}, Data: append([]byte{2, 0, 0, 0}, nodes.Le64(1000)...)}
	if err := step(tr, uk); err == nil {
		t.Fatal("1000 lamports in an empty account")
	}
}
