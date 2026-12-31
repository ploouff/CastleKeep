//go:build !js

package main

// A robot for the all-in-one console (`go run .`): random actions on the three
// chains, with the exchange honest, offline or cheating, and then every vault
// is left. Whatever happened, your coins and cash together are worth what they
// were, less fees, as long as your watchtower is on; and no coin is lost
// between you and the exchange. For longer:
//
//	set CASTLEKEEP_HUNT_CONSOLE=5m
//	go test -run TestHuntConsole -timeout 60m -v

import (
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/demo"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
)

func TestHuntConsole(t *testing.T) {
	long := 8 * time.Second
	if s := os.Getenv("CASTLEKEEP_HUNT_CONSOLE"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil {
			t.Fatal(err)
		}
		long = d
	}
	seed := time.Now().UnixNano() % 1e9
	if s := os.Getenv("CASTLEKEEP_HUNT_SEED"); s != "" {
		seed, _ = strconv.ParseInt(s, 10, 64)
	}
	t.Logf("seed %d", seed)
	rnd := rand.New(rand.NewSource(seed))
	hs := []*harness{newHarness(t, "btc"), newHarness(t, "ltc"), newHarness(t, "eth")}
	price := map[string]int64{}
	for _, h := range hs {
		price[h.chain] = h.snap().Price
	}
	var steps []string
	say := func(f string, a ...any) { steps = append(steps, fmt.Sprintf(f, a...)) }
	fail := func(f string, a ...any) {
		t.Helper()
		t.Errorf(f, a...)
	}

	end := time.Now().Add(long)
	rounds, done := 0, map[string]int{}
	for ; !t.Failed() && (rounds == 0 || time.Now().Before(end)); rounds++ {
		steps = nil
		type start struct{ wallet, exch, given, fees int64 }
		was := map[string]*start{}
		for _, h := range hs {
			h.e.Do(talk.ActionReq{Chain: h.chain, Action: "mode", Mode: "honest"})
			if h.wallet() < 3*basics.Unit {
				h.do(talk.ActionReq{Action: "faucet"})
				h.do(talk.ActionReq{Action: "faucet"})
				h.mine(1)
			}
			s := h.snap()
			was[h.chain] = &start{wallet: s.WalletSats + s.WalletPend, exch: s.ExchSats}
		}
		cash0, added, trades := testAcct.Cash(), int64(0), int64(0)
		honest := rnd.Intn(2) == 0 // for the whole round
		for _, h := range hs {
			if sats := 100_000 + int64(rnd.Intn(basics.Unit)); rnd.Intn(6) > 0 {
				say("%s lock %d: %v", h.chain, sats, h.e.Do(talk.ActionReq{Chain: h.chain, Action: "lock", Sats: sats}))
				h.mine(1)
			}
		}
		for n := 20 + rnd.Intn(40); n > 0; n-- {
			h := hs[rnd.Intn(3)]
			w := was[h.chain]
			r := talk.ActionReq{Chain: h.chain}
			sats := []int64{int64(rnd.Intn(basics.Unit)), int64(rnd.Intn(basics.Unit / 10)), int64(rnd.Intn(basics.Unit / 100)), int64(rnd.Intn(basics.Unit / 100)), int64(rnd.Intn(1000)), basics.Unit / 2, -5}[rnd.Intn(7)]
			if v := h.snap().Vault; v != nil && rnd.Intn(8) == 0 {
				sats = []int64{v.UserSats, v.ExchSats}[rnd.Intn(2)] // everything
			}
			switch k := rnd.Intn(40); {
			case k < 2:
				r.Action, r.Sats = "lock", 100_000+int64(rnd.Intn(basics.Unit))
			case k < 18:
				r.Action, r.Side, r.Sats = "order", []string{"buy", "sell"}[rnd.Intn(2)], sats
			case k < 22:
				r.Action, r.Sats = "capacity", sats
			case k < 28:
				r.Action, r.N = "mine", 1+rnd.Intn(3)
				if rnd.Intn(6) == 0 {
					r.N = 1 + rnd.Intn(200)
				}
			case k < 29 && rnd.Intn(3) == 0:
				r.Action = "settle"
			case k < 30 && rnd.Intn(3) == 0:
				r.Action, r.By = "exit", []string{"user", "exchange"}[rnd.Intn(2)]
			case k < 31:
				r.Action = "claim"
			case k < 32:
				r.Action = "cash"
			case k < 33:
				r.Action = "steal"
			case k < 35 && !honest:
				r.Action, r.Mode = "mode", []string{"honest", "offline", "malicious"}[rnd.Intn(3)]
			default:
				to := hs[rnd.Intn(3)]
				err := demo.Swap(testAcct, h.e, to.e, sats)
				say("swap %d %s to %s: %v", sats, h.chain, to.chain, err)
				if err == nil {
					trades += 2
					done["swap"]++
				}
				continue
			}
			before := testAcct.Cash()
			err := h.e.Do(r)
			say("%s %s sats %d n %d %s%s%s: %v", h.chain, r.Action, r.Sats, r.N, r.Side, r.By, r.Mode, err)
			if err != nil {
				continue
			}
			done[r.Action]++
			switch r.Action {
			case "cash":
				added += testAcct.Cash() - before
			case "order":
				trades++
			case "capacity":
				w.given += rules.CapacityFee(r.Sats)
			}
		}

		// Every vault is left, with the exchange as it is now.
		for _, h := range hs {
			for try := 0; try < 3; try++ {
				v := h.snap().Vault
				if v == nil || v.Status == "closed" {
					break
				}
				say("leaving %s (%s)", h.chain, v.Status)
				h.mine(1)
				h.e.Do(talk.ActionReq{Chain: h.chain, Action: "exit", By: "user"})
				h.mine(1)
				if h.chain == "eth" {
					h.mine(1) // a block for the newest state, before the day passes in one
					h.do(talk.ActionReq{Action: "mine", Secs: v.ClockTotal + 1})
				} else {
					h.mine(int(v.ClockTotal))
				}
				if s := h.snap().Vault.Status; s != "closed" && s != "closing" {
					err := h.e.Do(talk.ActionReq{Chain: h.chain, Action: "claim"})
					say("%s claim: %v", h.chain, err)
				}
				h.mine(1)
			}
			if h.chain != "eth" {
				h.mine(30) // what waits for its delay
				h.mine(1)
			}
			if v := h.snap().Vault; v != nil && v.Status != "closed" {
				fail("the %s vault is still %q", h.chain, v.Status)
			}
		}
		up, fees := testAcct.Cash()-cash0-added, trades+2 // each trade rounds down to a cent
		for _, h := range hs {
			s, w := h.snap(), was[h.chain]
			mine, theirs := s.WalletSats+s.WalletPend-w.wallet, s.ExchSats-w.exch
			most := int64(40_000) // network fees
			if h.chain == "eth" {
				most = 3_000_000
			}
			if both := mine + theirs; both > 0 || both < -most {
				fail("%s: you %+d, the exchange %+d: %+d together", h.chain, mine, theirs, both)
			}
			if mine >= 0 {
				up += basics.OrderCost(mine, price[h.chain])
			} else {
				up -= basics.OrderCost(-mine, price[h.chain])
			}
			fees += basics.OrderCost(most+w.given, price[h.chain]) + 1
		}
		if up < -fees {
			fail("you lost %s, more than the fees (%s)", basics.FmtUSD(-up), basics.FmtUSD(fees))
		}
		if honest && up > 0 {
			fail("you gained %s with an honest exchange", basics.FmtUSD(up))
		}
		if t.Failed() {
			t.Logf("round %d, honest %v:\n%s", rounds, honest, strings.Join(steps, "\n"))
			for _, h := range hs {
				s := h.snap()
				out := ""
				for i, e := range s.Events {
					if i < 25 {
						out += fmt.Sprintf("\n  %d %s: %s", e.Height, e.Title, e.Detail)
					}
				}
				t.Logf("%s:%s", h.chain, out)
			}
		}
	}
	t.Logf("%d rounds, done: %v", rounds, done)
	if os.Getenv("CASTLEKEEP_HUNT_CONSOLE") != "" {
		t.Logf("the last round:\n%s", strings.Join(steps, "\n"))
	}
}
