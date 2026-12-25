//go:build !js

package main

// A small robot for the order book (separate programs): two wallets place
// orders at random prices, cancel them, and sign their fills or don't. The
// coin's price stays where it is, so at no moment may the two together be
// worth more than at the start, or the exchange gave something away
// (exchange_book_pairs.go); and once everything is signed they have exactly
// what they had.
//
// For longer: set CASTLEKEEP_HUNT_BOOK=5m

import (
	"fmt"
	"math/rand"
	"os"
	"strings"
	"testing"
	"time"
)

func TestHuntBook(t *testing.T) {
	long := 2 * time.Second
	if s := os.Getenv("CASTLEKEEP_HUNT_BOOK"); s != "" {
		var err error
		if long, err = time.ParseDuration(s); err != nil {
			t.Fatal(err)
		}
	}
	seed := time.Now().UnixNano() % 1e9
	if s := os.Getenv("CASTLEKEEP_HUNT_SEED"); s != "" {
		fmt.Sscan(s, &seed)
	}
	for _, chain := range []string{"btc", "eth"} {
		t.Run(chain, func(t *testing.T) { huntBook(t, chain, seed, long/2) })
	}
}

func huntBook(t *testing.T, chain string, seed int64, long time.Duration) {
	rnd := rand.New(rand.NewSource(seed))
	e := newBookEnv(t, chain)
	ws := []*Wallet{e.alice, e.bob}
	for _, w := range ws {
		e.open(w)
	}
	e.mine()
	for _, w := range ws {
		e.capacity(w)
		e.mine()
		e.mine()
		e.cash(w, 5_000_000)
	}
	x := e.x
	x.mu.Lock()
	x.feed.On, x.feed.live = true, map[string]bool{chain: true} // as with real-world prices: friends' trades don't move it
	x.mu.Unlock()
	b := x.bookFor(chain)
	have := func() (coins, cash int64) {
		for _, w := range ws {
			coins, cash = coins+e.share(w), cash+x.Cash(w.Account)
		}
		return
	}
	coins0, cash0 := have()
	var log []string
	say := func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) }
	names := map[*Wallet]string{e.alice: "alice", e.bob: "bob"}
	done, undone := map[string]int{}, 0
	fail := func(f string, a ...any) {
		t.Helper()
		if len(log) > 60 {
			log = log[len(log)-60:]
		}
		t.Fatalf("seed %d: %s\n%s", seed, fmt.Sprintf(f, a...), strings.Join(log, "\n"))
	}
	check := func() {
		t.Helper()
		coins, cash := have()
		worth := cash - cash0
		if d := coins - coins0; d > 0 {
			worth += orderCost(d, e.price)
		} else {
			worth -= orderCost(-d, e.price)
		}
		if worth > 1 {
			fail("the two are %s richer: %d coins and %d cents more", fmtUSD(worth), coins-coins0, cash-cash0)
		}
	}
	unsigned := func() (n int) {
		for _, l := range b.legs {
			if !l.done {
				n++
			}
		}
		return
	}
	rest := func() {
		t.Helper()
		for i := 0; i < 40 && unsigned() > 0; i++ {
			for _, w := range ws {
				w.Tick()
			}
			x.Tick()
		}
		if n := unsigned(); n > 0 {
			fail("%d fills are still not signed", n)
		}
		coins, cash := have()
		// (A buyer pays the next whole cent, a seller gets the last one.)
		if coins != coins0 || cash > cash0 || cash0-cash > int64(len(e.alice.hist)+len(e.bob.hist)) {
			fail("everything is signed, and together they have %d coins and %d cents more", coins-coins0, cash-cash0)
		}
		for _, o := range b.orders {
			if o.left < 0 || o.left > o.sats || o.status == "filled" && o.left != 0 || o.live() && o.left == 0 {
				fail("order #%d is %s with %d left of %d", o.id, o.status, o.left, o.sats)
			}
		}
	}
	for end := time.Now().Add(long); time.Now().Before(end); {
		w := ws[rnd.Intn(2)]
		switch k := rnd.Intn(20); {
		case k < 9:
			s := OrderSpec{Side: []string{"buy", "sell"}[rnd.Intn(2)], Sats: 1000 + rnd.Int63n(oneCoin/10), Price: roundPrice(e.price * int64(90+rnd.Intn(21)) / 100)}
			switch rnd.Intn(8) {
			case 0:
				s.FillNow = true
			case 1:
				s.Until = time.Now().Unix() + 61
			case 2: // (started below)
				s.Trigger, s.Above = roundPrice(e.price*98/100), false
			}
			var id int
			var err error
			if rnd.Intn(2) == 0 { // its owner's wallet closes before it can sign
				var r PlaceResp
				v, _ := w.vaultID(chain)
				r, err = x.place(PlaceReq{Account: w.Account, Chain: chain, VaultID: v, Side: s.Side, Price: s.Price, Sats: s.Sats, PriceUnit: perDollar, Proto: centProto,
					Trigger: s.Trigger, Above: s.Above, Until: s.Until, FillNow: s.FillNow})
				if id = r.OrderID; err == nil {
					w.mu.Lock()
					w.addOrder(id, chain, s, "open")
					w.mu.Unlock()
				}
			} else {
				id, err = w.Place(chain, s)
			}
			say("%s places #%d %+v -> %v", names[w], id, s, err)
			done["place"]++
		case k < 11:
			w.mu.Lock()
			var ids []int
			for id := range w.orders {
				ids = append(ids, id)
			}
			w.mu.Unlock()
			if len(ids) > 0 {
				id := ids[0]
				for _, i := range ids {
					if i > id && rnd.Intn(3) > 0 {
						id = i
					}
				}
				say("%s cancels #%d -> %v", names[w], id, w.CancelOrder(id))
				done["cancel"]++
			}
		case k < 15:
			w.Tick()
			say("%s signs", names[w])
			done["sign"]++
		case k < 16:
			x.Tick()
		case k < 18:
			was := unsigned()
			x.mu.Lock()
			x.undoWaiting(chain, b, time.Now().Add(fillWaitMost+time.Second))
			x.mu.Unlock()
			if n := was - unsigned(); n != 0 {
				say("%d fills are undone or matched again", n)
				undone++
			}
		case k < 19:
			x.mu.Lock()
			for _, o := range b.orders {
				if o.status == "waiting" { // the price got there (without moving it: what it does between two signatures is the exchange's risk)
					o.trigger = e.price
				}
			}
			x.fireTriggers(chain)
			x.mu.Unlock()
			say("stop orders start")
		default:
			check()
			rest()
			say("--- rest")
			done["rest"]++
		}
		if p, _, _ := x.priceOf(chain); p != e.price {
			fail("the price moved to %s", fmtPrice(p))
		}
		check()
	}
	rest()
	t.Logf("seed %d: done %v, %d times undone, %d trades", seed, done, undone, b.seq)
}
