//go:build !js

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
)

// These tests open the wallet from an older copy of its file, as someone who
// loads a backup does.

// copyFile is the wallet's file as it is now.
func (s *splitEnv) copyFile() []byte {
	s.t.Helper()
	file := filepath.Join(s.t.TempDir(), "wallet.json")
	s.w.SaveTo(file)
	data, err := os.ReadFile(file)
	s.ok(err)
	return data
}

func askAtOnce(t *testing.T) {
	was := lookAgain
	lookAgain = 0
	t.Cleanup(func() { lookAgain = was })
}

func (s *splitEnv) toldOf(text string) {
	s.t.Helper()
	for _, n := range s.w.notices {
		if strings.Contains(n.Text, text) {
			return
		}
	}
	s.t.Fatalf("no message with %q: %+v", text, s.w.notices)
}

func TestOldCopyBitcoin(t *testing.T)  { runOldCopy(t, "btc", false) }
func TestOldCopyLitecoin(t *testing.T) { runOldCopy(t, "ltc", false) }
func TestOldCopyHidden(t *testing.T)   { runOldCopy(t, "btc", true) }

func runOldCopy(t *testing.T, chain string, hidden bool) {
	askAtOnce(t)
	half := int64(oneCoin / 2)
	// start: a vault with 1.5 coins of which 1.5 - fee are the user's.
	start := func(t *testing.T) *splitEnv {
		s := newSplitKind(t, chain, hidden)
		s.open()
		s.cashFor(2 * oneCoin)
		s.ok(s.w.Capacity(chain, oneCoin))
		s.mine(1)
		s.ok(s.w.Order(chain, "buy", half))
		return s
	}
	fee := capacityFee(oneCoin)
	same := func(s *splitEnv) {
		s.t.Helper()
		v, xv := s.vault(), s.x.vaults[s.vault().id]
		if len(v.states) != len(xv.states) || v.latest().UserSats != xv.latest().UserSats || len(v.gens) != len(xv.gens) || v.exchFault != "" {
			s.t.Fatalf("wallet: %d states, %d; exchange: %d states, %d; fault %q", len(v.states), v.latest().UserSats, len(xv.states), xv.latest().UserSats, v.exchFault)
		}
	}

	t.Run("Trades", func(t *testing.T) {
		s := start(t)
		old := s.copyFile()
		s.ok(s.w.Order(chain, "buy", half/5))
		s.ok(s.w.Order(chain, "sell", half/2))
		s.from2(old, nil)
		s.ok(s.w.Order(chain, "sell", half/10)) // straight away
		same(s)
		s.toldOf("caught up with the exchange")
		// An old state of the exchange's is still punished.
		s.ok(s.w.Admin(chain, "malicious", 0))
		s.ok(s.w.Exit(chain))
		s.mine(3)
		if v := s.vault(); v.sweepKind != "penalty" {
			t.Fatalf("closed %q by %q, sweep %q", v.closed, v.publishedBy, v.sweepKind)
		}
		s.balance("the whole vault", oneCoin, 12_000)
	})

	t.Run("Capacity", func(t *testing.T) {
		s := newSplitKind(t, chain, hidden)
		s.open()
		old := s.copyFile()
		s.cashFor(2 * oneCoin)
		s.ok(s.w.Capacity(chain, oneCoin))
		early := s.copyFile() // the secrets aren't swapped yet
		s.mine(1)
		s.ok(s.w.Order(chain, "buy", half))
		for i, data := range [][]byte{old, early} {
			s.from2(data, nil)
			if i == 0 {
				s.ok(s.w.Exit(chain)) // an exit from the first deposit alone can't work any more
				if v := s.vault(); len(v.gens) != 2 {
					t.Fatalf("%d vault outputs", len(v.gens))
				}
				s.from2(data, nil) // (nothing was mined; the exit is in the mempool, so no trade now)
			}
			s.w.Tick()
			same(s)
		}
		s.mine(int(s.vault().def.d2) + 2)
		s.balance("all of it back", half-fee, 12_000)
	})

	t.Run("CapacityTrade", func(t *testing.T) {
		s := newSplitKind(t, chain, hidden)
		s.open()
		s.cashFor(2 * oneCoin)
		s.ok(s.w.Capacity(chain, oneCoin))
		old := s.copyFile()
		s.eng.Mine(1) // the wallet stops before the secrets are swapped
		s.x.Tick()
		s.from2(old, nil)
		s.w.Tick()
		s.ok(s.w.Order(chain, "buy", half))
		s.ok(s.w.Capacity(chain, oneCoin))
		s.mine(1)
		s.ok(s.w.Order(chain, "buy", half))
		same(s)
		s.ok(s.w.Settle(chain))
		s.mine(1)
		s.balance("settled", oneCoin-2*fee, 12_000)
	})

	t.Run("Offline", func(t *testing.T) {
		s := start(t)
		old := s.copyFile()
		s.ok(s.w.Order(chain, "sell", half/2))
		s.from2(old, nil)
		s.x.chains[chain].mode = "offline"
		s.ok(s.w.Exit(chain))
		s.mine(3)
		v := s.vault()
		if v.closed != "" || !strings.Contains(strings.Join(v.Events, "\n"), "could be older than your last trade") {
			t.Fatalf("closed %q by %q: %v", v.closed, v.publishedBy, v.Events)
		}
		s.x.chains[chain].mode = "honest" // it's back in time
		s.mine(1)
		if v := s.vault(); v.closed != "published" || len(v.states) != 4 || v.published != v.latest() {
			t.Fatalf("closed %q, %d states", v.closed, len(v.states))
		}
		s.mine(int(v.def.d2) + 1)
		s.balance("the newest split", half/2-fee, 12_000)
	})

	t.Run("Gone", func(t *testing.T) {
		// The file is the newest, but nobody can say so: half the window later
		// the wallet publishes it all the same.
		s := start(t)
		s.from2(s.copyFile(), nil)
		s.x.chains[chain].mode = "offline"
		s.ok(s.w.Exit(chain))
		s.mine(int(s.vault().def.delay)/2 - 1)
		if v := s.vault(); v.closed != "" {
			t.Fatalf("too early: closed %q", v.closed)
		}
		s.mine(1)
		if v := s.vault(); v.closed != "published" || v.publishedBy != "user" {
			t.Fatalf("closed %q by %q", v.closed, v.publishedBy)
		}
		s.mine(int(s.vault().def.d2) + 1)
		s.balance("the split", half-fee, 12_000)
	})

	t.Run("Tower", func(t *testing.T) {
		s := start(t)
		tw, srv := s.withTower()
		s.w.UseTower(srv.URL)
		s.w.Tick()
		old := s.copyFile()
		s.x.chains[chain].mode = "honest"
		s.ok(s.w.Order(chain, "buy", half/5))
		newest := s.copyFile()
		for _, data := range [][]byte{old, newest} {
			s.from2(data, nil)
			s.x.chains[chain].mode = "offline"
			s.w.Tick() // the watchtower says what it has
			g := s.vault().gen()
			yes := s.w.mayPublish(s.w.chains[chain], s.vault(), g, s.vault().latest())
			if want := string(data) == string(newest); yes != want {
				t.Fatalf("publish: %v, want %v (the watchtower has %+v)", yes, want, s.w.towerKnew)
			}
		}
		s.from2(old, nil)
		s.ok(s.w.Exit(chain))
		s.eng.Mine(1)
		s.w.Tick()
		tw.Tick() // publishes the newest state
		s.x.chains[chain].mode = "honest"
		s.mine(int(s.vault().def.d2) + 2)
		s.balance("the newest split", half+half/5-fee, 12_000)
	})

	t.Run("OlderSecrets", func(t *testing.T) {
		// A vault from before the secrets followed from its key.
		s := start(t)
		old := s.copyFile()
		s.vault().next, _ = newSecret()
		s.vault().offered = false
		s.ok(s.w.Order(chain, "sell", half/2))
		s.from2(old, nil)
		s.refused(s.w.Order(chain, "sell", half/10), "press Settle")
		if n := s.w.unfinishedNote(chain); !strings.Contains(n, "press Settle") {
			t.Fatalf("the page says %q", n)
		}
		s.toldOf("press Settle")
		s.ok(s.w.Settle(chain))
		s.mine(1)
		s.balance("settled", half/2-fee, 12_000)
	})

	t.Run("Settled", func(t *testing.T) {
		s := start(t)
		old := s.copyFile()
		s.ok(s.w.Settle(chain))
		s.mine(1)
		want := s.w.Balance(chain)
		s.from2(old, nil)
		s.w.Tick()
		if v := s.vault(); v.closed != "settled" || s.w.Balance(chain) != want {
			t.Fatalf("closed %q, balance %d, want %d", v.closed, s.w.Balance(chain), want)
		}
	})

	t.Run("Vault", func(t *testing.T) {
		s := newSplitKind(t, chain, hidden)
		old := s.copyFile()
		s.open()
		s.cashFor(2 * oneCoin)
		s.ok(s.w.Capacity(chain, oneCoin))
		s.mine(1)
		s.ok(s.w.Order(chain, "buy", half))
		id := s.vault().id
		s.from2(old, nil)
		s.refused(s.lock(oneCoin/4), "just found it again")
		if v := s.vault(); v == nil || v.id != id {
			t.Fatal("the vault wasn't found")
		}
		same(s)
		s.toldOf("found it again")
		s.from2(s.copyFile(), nil) // it's in the file now
		s.ok(s.w.Order(chain, "sell", half/2))
		s.ok(s.w.Settle(chain))
		s.mine(1)
		if v := s.vault(); v.closed != "settled" {
			t.Fatalf("closed %q", v.closed)
		}
	})

	t.Run("VaultLeft", func(t *testing.T) {
		// The vault is closed already, and the user's share of it comes later.
		s := newSplitKind(t, chain, hidden)
		old := s.copyFile()
		s.open()
		s.cashFor(2 * oneCoin)
		s.ok(s.w.Capacity(chain, oneCoin))
		s.mine(1)
		s.ok(s.w.Order(chain, "buy", half))
		s.ok(s.w.Admin(chain, "offline", 0))
		s.ok(s.w.Exit(chain))
		s.mine(1)
		if v := s.vault(); v.closed != "published" || v.publishedBy != "user" {
			t.Fatalf("the vault is %q by %q", v.closed, v.publishedBy)
		}
		s.ok(s.w.Admin(chain, "honest", 0))
		s.from2(old, nil)
		// (A coin from the faucet: on a private chain a copy doesn't find the
		// change of a deposit it doesn't know. On signet scan does.)
		op, err := s.eng.Faucet(s.w.WalletScript(chain), oneCoin)
		s.ok(err)
		s.w.AddCoins(chain, op, oneCoin)
		s.ok(s.lock(oneCoin / 4)) // straight away
		wc := s.w.chains[chain]
		if len(wc.old) != 1 || wc.vault.closed != "" {
			t.Fatalf("%d earlier vaults, the new one is %q", len(wc.old), wc.vault.closed)
		}
		s.toldOf("you have left since. It collects your share of it by itself: 1.49")
		s.mine(int(s.vault().def.d2) + 2)
		s.toldOf("Collected your share of your earlier vault: 1.49")
		s.ok(s.w.Settle(chain))
		s.mine(1)
		s.balance("both vaults back", half-fee, 12_000)
	})

	t.Run("VaultCapacity", func(t *testing.T) {
		// Nothing of the vault is in the file, and the buying capacity's last
		// step (giving up the state from before it) wasn't done yet.
		s := newSplitKind(t, chain, hidden)
		old := s.copyFile()
		s.open()
		s.cashFor(2 * oneCoin)
		s.ok(s.w.Capacity(chain, oneCoin))
		s.from2(old, nil)
		s.w.Tick()
		s.mine(1)
		if v := s.vault(); v == nil || !v.spliceFinished || !v.states[0].revoked || v.stuck() {
			t.Fatalf("the buying capacity wasn't finished: %+v", v)
		}
		same(s)
		s.ok(s.w.Order(chain, "buy", half))
		s.ok(s.w.Settle(chain))
	})
}

// TestOldCopyUnregistered: a deposit the exchange never heard of, because the
// wallet stopped right after sending it, and then a copy from before it.
func TestOldCopyUnregistered(t *testing.T) {
	askAtOnce(t)
	for _, pq := range []bool{false, true} {
		pq := pq
		t.Run(map[bool]string{false: "Ordinary", true: "Quantum"}[pq], func(t *testing.T) {
			s := newSplitEth(t, "eth")
			old := s.copyFile()
			s.ok(s.w.EthOpen("eth", unit, pq))
			id := s.w.evm["eth"].vault.id
			s.from2(old, func(w *Wallet) { w.AttachEVM("eth", s.ee.Endpoint()) })
			s.w.Tick() // the deposit still waits for a block: nobody can see it yet
			if err := s.w.EthOpen("eth", unit/10, pq); err == nil || !strings.Contains(err.Error(), "still looking") {
				t.Fatalf("a second deposit while the first one waits: %v", err)
			}
			s.ok(s.ee.MineEth(1, 0))
			for i := 0; i < 4; i++ {
				s.w.Tick() // (a test chain can have many vaults: 25 at a time)
				if v := s.w.evm["eth"].vault; v != nil && len(v.states) > 0 {
					break
				}
			}
			if v := s.w.evm["eth"].vault; v == nil || v.id.Cmp(id) != 0 || len(v.states) != 1 {
				t.Fatalf("the vault wasn't found: %+v", v)
			}
			s.toldOf("found it again: 1 ETH of it is yours")
			s.ok(s.w.EthOrder("eth", "sell", unit/10))
			s.ok(s.w.EthSettle("eth"))
			s.mine(1)
			if _, _, _, closed := s.w.EthVault("eth"); closed != "settled" {
				t.Fatalf("closed %q", closed)
			}
		})
	}
}

// TestOldCopyHalfRegistered: the exchange knows the vault, but the wallet's
// signature on its opening balance got lost, and then a copy from before the
// deposit was opened.
func TestOldCopyHalfRegistered(t *testing.T) {
	askAtOnce(t)
	for _, pq := range []bool{false, true} {
		pq := pq
		t.Run(map[bool]string{false: "Ordinary", true: "Quantum"}[pq], func(t *testing.T) {
			s := newSplitEth(t, "eth")
			old := s.copyFile()
			s.ok(s.w.EthOpen("eth", unit, pq))
			key := s.w.evm["eth"].vault.key()
			s.ok(s.ee.MineEth(1, 0))
			s.ok(s.w.call("/v1/eth/open", EthOpenReq{Account: s.w.Account, VaultID: key, Chain: "eth"}, nil))
			if v := s.x.evm["eth"].vaults[key]; v == nil || len(v.states) != 0 {
				t.Fatalf("the exchange has %+v", v)
			}
			s.from2(old, func(w *Wallet) { w.AttachEVM("eth", s.ee.Endpoint()) })
			for i := 0; i < 4; i++ {
				s.w.Tick()
				if v := s.w.evm["eth"].vault; v != nil && len(v.states) > 0 {
					break
				}
			}
			if v := s.w.evm["eth"].vault; v == nil || v.key() != key || len(v.states) != 1 {
				t.Fatalf("the vault wasn't found: %+v", v)
			}
			s.ok(s.w.EthSettle("eth"))
		})
	}
}

// TestOldCopyGuess: a copy from right after the deposit was sent, when its
// vault number was still a guess, and somebody else's deposit took that number.
func TestOldCopyGuess(t *testing.T) {
	askAtOnce(t)
	s := newSplitEth(t, "eth")
	b, err := s.ee.ethCall(calldata("nextId()"))
	s.ok(err)
	guess := new(big.Int).SetBytes(b[:32])
	s.ok(s.w.EthOpen("eth", unit, false))
	v := s.w.evm["eth"].vault
	v.id = new(big.Int).Add(guess, big.NewInt(1000)) // the guess was wrong
	old := s.copyFile()
	s.mine(1)
	s.ok(s.w.EthOrder("eth", "sell", unit/10))
	// The file is opened while its node hasn't seen the block yet, then has.
	s.from2(old, func(w *Wallet) { w.AttachEVM("eth", s.ee.Endpoint()) })
	we := s.w.evm["eth"]
	s.w.mu.Lock()
	s.ok(s.w.ethSureOf(we, we.vault, true))
	s.w.mu.Unlock()
	s.w.Tick()
	if v := we.vault; v == nil || v.id.Cmp(guess) != 0 || len(v.states) != 2 || v.openWhy != "" {
		t.Fatalf("the vault wasn't taken over: %+v", v)
	}
	s.ok(s.w.EthOrder("eth", "sell", unit/10))
}

// TestOldCopyLeaving: a copy from before the vault was registered, opened while
// that vault is on its way out. The wallet still gets the newest split, and
// publishes it if the exchange doesn't.
func TestOldCopyLeaving(t *testing.T) {
	askAtOnce(t)
	for _, pq := range []bool{false, true} {
		pq := pq
		t.Run(map[bool]string{false: "Ordinary", true: "Quantum"}[pq], func(t *testing.T) {
			s := newSplitEth(t, "eth")
			s.ok(s.w.EthOpen("eth", unit, pq))
			old := s.copyFile()
			s.mine(1)
			s.ok(s.w.EthOrder("eth", "sell", unit/10))
			s.ok(s.w.EthExit("eth"))
			s.mine(1)
			s.from2(old, func(w *Wallet) { w.AttachEVM("eth", s.ee.Endpoint()) })
			s.w.Tick()
			v := s.w.evm["eth"].vault
			if v == nil || len(v.states) != 2 || v.latest().UserSats != unit*9/10 || v.openWhy != "" {
				t.Fatalf("the vault wasn't taken over: %+v", v)
			}
		})
	}
}

// TestOldCopyCapacity: buying capacity asked for after the copy was made, on
// its way or already in the contract, but not in a state yet.
// TestOldCopySettled: the vault an old copy finds again, or has as open, is
// settled just before or just after that, and the exchange hasn't noticed yet.
func TestOldCopySettled(t *testing.T) {
	askAtOnce(t)
	for _, had := range []bool{false, true} { // the copy has the vault
		for _, first := range []bool{false, true} { // it's settled before the copy is opened
			t.Run(fmt.Sprintf("had %v, before %v", had, first), func(t *testing.T) {
				s := newSplit(t, "btc")
				copied := s.copyFile()
				s.open()
				if had {
					copied = s.copyFile()
				}
				mine := s.w
				if first {
					s.ok(mine.Settle("btc"))
				}
				s.from2(copied, nil)
				s.w.Tick()
				if !first {
					if v := s.vault(); v == nil || v.closed != "" || !v.sure {
						t.Fatalf("the copy has the vault as %+v", v)
					}
					s.ok(mine.Settle("btc"))
					s.w.Tick()
				}
				if v := s.vault(); v == nil || v.closed != "settled" {
					t.Fatalf("the copy has the settled vault as %+v", v)
				}
				s.mine(1)
				s.ok(s.lock(oneCoin / 4))
			})
		}
	}
}

func TestOldCopyCapacity(t *testing.T) {
	askAtOnce(t)
	for _, mined := range []bool{false, true} {
		mined := mined
		t.Run(map[bool]string{false: "Waiting", true: "Mined"}[mined], func(t *testing.T) {
			s := newSplitEth(t, "eth")
			s.ok(s.w.EthOpen("eth", unit, false))
			s.mine(1)
			old := s.copyFile()
			s.ok(s.w.EthCapacity("eth", unit/2))
			if mined {
				s.ok(s.ee.MineEth(1, 0))
			}
			s.from2(old, func(w *Wallet) { w.AttachEVM("eth", s.ee.Endpoint()) })
			s.w.Tick()
			s.mine(1)
			s.mine(1)
			if l := s.w.evm["eth"].vault.latest(); l.Index != 1 || l.ExchSats != unit/2+capacityFee(unit/2) {
				t.Fatalf("the buying capacity isn't in the newest state: %+v", l)
			}
			s.ok(s.w.EthOrder("eth", "sell", unit/10))
			s.ok(s.w.EthSettle("eth"))
		})
	}
}

// TestOldCopyOffer: a trade was interrupted after the exchange offered it, and
// the wallet is opened from a copy from before that.
func TestOldCopyOffer(t *testing.T) {
	askAtOnce(t)
	for _, hidden := range []bool{false, true} {
		for _, tower := range []string{"", "knows the offer", "knows the trade"} {
			hidden, tower := hidden, tower
			t.Run(fmt.Sprintf("Bitcoin hidden=%v tower=%q", hidden, tower), func(t *testing.T) {
				s := newSplitKind(t, "btc", hidden)
				if tower != "" {
					_, srv := s.withTower()
					s.w.UseTower(srv.URL)
				}
				s.open()
				s.ok(s.w.Order("btc", "sell", oneCoin/10))
				s.w.Tick()
				old := s.copyFile()
				v := s.vault()
				h, err := s.w.nextHash("btc", v)
				s.ok(err)
				off, err := s.x.order(OrderReq{VaultID: v.id, Side: "sell", Sats: oneCoin / 10, UHash: h})
				s.ok(err)
				switch tower {
				case "knows the offer":
					st, err := v.def.buildState(v.gen(), off.Index, 0, off.Label, off.UserSats, off.ExchSats, off.RHash, h)
					s.ok(err)
					st.exchSigU = off.ExchSigU
					s.ok(s.w.towerBefore(v, st))
				case "knows the trade":
					// It was finished, but the exchange says that it wasn't.
					s.ok(s.w.Order("btc", "sell", oneCoin/10))
					s.w.Tick()
					xv := s.x.vaults[v.id]
					last := xv.latest()
					xv.states, xv.dropped = xv.states[:len(xv.states)-1], nil
					xv.pend = &xPending{deal: deal{kind: "order", side: "sell", sats: oneCoin / 10}, st: last}
				}
				s.from2(old, nil)
				s.w.Tick()
				xv := s.x.vaults[v.id]
				if tower == "knows the trade" {
					if xv.pend == nil || len(xv.dropped) != 0 {
						t.Fatal("the wallet gave up a secret its watchtower may need")
					}
					s.refused(s.w.Order("btc", "sell", oneCoin/10), "can't trade in this vault any more")
				} else {
					if xv.pend != nil || len(xv.dropped) != 1 {
						t.Fatalf("the offer is still out: %+v", xv.pend)
					}
					s.ok(s.w.Order("btc", "sell", oneCoin/10))
					if l := s.vault().latest(); l.Index != 2 || bytes.Equal(l.uHash, h) {
						t.Fatal("the next state uses the secret that was given up")
					}
				}
				s.ok(s.w.Settle("btc"))
				s.mine(1)
				if s.vault().closed != "settled" {
					t.Fatalf("closed %q", s.vault().closed)
				}
			})
		}
	}
	t.Run("Ethereum", func(t *testing.T) {
		s := newSplitEth(t, "eth")
		s.ok(s.w.EthOpen("eth", unit, false))
		s.mine(1)
		old := s.copyFile()
		id := s.w.evm["eth"].vault.key()
		_, err := s.x.ethOrder(EthOrderReq{id, "sell", unit / 10, "eth", 0})
		s.ok(err)
		s.from2(old, func(w *Wallet) { w.AttachEVM("eth", s.ee.Endpoint()) })
		s.w.Tick()
		if p := s.x.evm["eth"].vaults[id].pend; p != nil {
			t.Fatalf("the offer is still out: %+v", p)
		}
		s.ok(s.w.EthOrder("eth", "sell", unit/10))
	})
}

// TestOldCopySecondExchange: a copy from before the wallet used another
// exchange has the same account there: its cash and its vault are back.
func TestOldCopySecondExchange(t *testing.T) {
	askAtOnce(t)
	e := newTwo(t)
	south := e.at("South")
	account := south.Account
	_, err := south.AddCash()
	e.ok(err)
	e.ok(south.Open("btc", unit/2))
	e.mineAll()
	// The copy: the same wallet before it knew South.
	data, err := os.ReadFile(filepath.Join(e.dir, "wallet.json"))
	e.ok(err)
	var f map[string]any
	e.ok(json.Unmarshal(data, &f))
	delete(f, "Exchanges")
	data, _ = json.Marshal(f)
	file := filepath.Join(e.dir, "older.json")
	e.ok(os.WriteFile(file, data, 0o600))
	cfgs, rpc := e.conns()
	w, err := NewWallet(e.w.base, cfgs, rpc)
	e.ok(err)
	w.AttachEth(e.ee.Endpoint())
	w.list.ask = e.w.list.ask
	_, err = w.Load(file)
	e.ok(err)
	e.ok(w.FindExchanges())
	e.w = w
	south = e.at("South")
	if south.Account != account {
		t.Fatalf("the account at South is %s, was %s", south.Account, account)
	}
	w.Tick()
	if v := south.chains["btc"].vault; v == nil || v.closed != "" || v.latest().UserSats != unit/2 {
		t.Fatalf("the vault at South wasn't found: %+v", v)
	}
	if got := e.south.Cash(account); got == 0 {
		t.Fatal("no cash")
	}
	e.ok(south.Order("btc", "sell", unit/10))
}

// TestOldCopySilentNode: a question the exchange's node doesn't answer isn't
// "you have no vault": the wallet asks again.
func TestOldCopySilentNode(t *testing.T) {
	askAtOnce(t)
	s := newSplit(t, "btc")
	old := s.copyFile()
	s.open()
	s.from2(old, nil)
	c := s.x.chains["btc"].c
	was := c.rpc
	quiet := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { http.Error(rw, "no answer", http.StatusBadGateway) }))
	defer quiet.Close()
	broken, err := dialChain(quiet.URL)
	s.ok(err)
	c.rpc = broken.rpc
	if err := s.w.findVault(s.w.chains["btc"]); err == nil && s.vault() == nil {
		t.Fatal("the wallet stopped looking")
	}
	c.rpc = was
	s.w.Tick()
	if s.vault() == nil {
		t.Fatal("the vault wasn't found")
	}
}

// TestOldCopyOrders: limit orders placed after the copy was made. The wallet
// signs no fill for an order it doesn't know, and they don't block others.
func TestOldCopyOrders(t *testing.T) {
	askAtOnce(t)
	s := newSplit(t, "btc")
	s.open()
	price, _, _ := s.x.priceOf("btc")
	mine := func() map[int]string {
		b, err := s.w.Book("btc")
		s.ok(err)
		out := map[int]string{}
		for _, m := range b.Mine {
			out[m.ID] = m.Status
		}
		return out
	}
	known, err := s.w.PlaceOrder("btc", "sell", price*110/100, oneCoin/100)
	s.ok(err)
	old := s.copyFile()
	a, err := s.w.PlaceOrder("btc", "sell", price*120/100, oneCoin/100)
	s.ok(err)
	b, err := s.w.PlaceStop("btc", "sell", price*80/100, oneCoin/100, price*90/100, false)
	s.ok(err)
	s.from2(old, nil)
	s.w.Tick()
	if m := mine(); m[known] != "open" || m[a] != "cancelled" || m[b] != "cancelled" {
		t.Fatalf("orders: %v", m)
	}
	s.toldOf("cancelled them")

	// One that has matched already, and one of the copy's own behind it.
	old = s.copyFile()
	c, err := s.w.PlaceOrder("btc", "sell", price*105/100, oneCoin/100)
	s.ok(err)
	s.ok(s.w.Admin("btc", "honest", 0))
	s.from2(old, nil)
	s.x.mu.Lock()
	for _, o := range s.x.books["btc"].orders {
		if o.id == c || o.id == known {
			o.status, o.left = "filled", 0
			s.x.books["btc"].legs = append(s.x.books["btc"].legs, &fillLeg{order: o, side: "sell", price: o.price, sats: o.sats})
		}
	}
	legs := s.x.books["btc"].legs
	if len(legs) != 2 || legs[0].order.id != known {
		t.Fatalf("%d fills", len(legs))
	}
	legs[0], legs[1] = legs[1], legs[0]
	s.x.mu.Unlock()
	was := s.vault().latest().UserSats
	s.w.Tick()
	s.w.Tick()
	if got := s.vault().latest().UserSats; got != was-oneCoin/100 {
		t.Fatalf("the vault went from %d to %d: only the known order's fill should count", was, got)
	}
	if m := mine(); m[known] != "filled" || m[c] != "cancelled" {
		t.Fatalf("orders: %v", m)
	}
	s.toldOf("didn't sign its fill")
	s.ok(s.w.Order("btc", "sell", oneCoin/100))
}

// TestOldCopyBuy: a one-step buy that was finished after the copy was made
// doesn't happen again.
func TestOldCopyBuy(t *testing.T) {
	askAtOnce(t)
	s := newSplit(t, "btc")
	s.open()
	s.cashFor(2 * oneCoin)
	s.ok(s.w.Capacity("btc", oneCoin))
	s.mine(1)
	price, _, _ := s.x.priceOf("btc")
	s.w.buys = map[string]*wBuy{"btc": {Sats: oneCoin / 10, Most: price * 2, At: "buy", Until: time.Now().Add(time.Hour).Unix()}}
	old := s.copyFile()
	s.w.Tick()
	s.w.buyTick()
	if b := s.w.buys["btc"]; !b.OK {
		t.Fatalf("the buy ended %q (%s)", b.End, b.Why)
	}
	want := s.x.vaults[s.vault().id].latest().UserSats
	s.from2(old, nil)
	for i := 0; i < 3; i++ {
		s.w.Tick()
		s.w.buyTick()
	}
	if got := s.x.vaults[s.vault().id].latest().UserSats; got != want {
		t.Fatalf("bought again: %d, was %d", got, want)
	}
	if b := s.w.buys["btc"]; b.End == "" || b.OK {
		t.Fatalf("the buy: %+v", b)
	}
	s.toldOf("in one step stopped")
}

// TestSecretsOnce: no secret comes twice for a state, however often offers
// for it are dropped, and the newest one can be found again.
func TestSecretsOnce(t *testing.T) {
	k, _ := btcec.NewPrivateKey()
	var n secrets
	seen := map[string]bool{}
	for i := 0; i < 3; i++ {
		tries := 1 + 1000*(i%2)
		for j := 0; j < tries; j++ {
			s := n.secret(k, i)
			if seen[string(s)] {
				t.Fatalf("state %d: a secret came twice", i)
			}
			seen[string(s)] = true
			if j == 0 && !bytes.Equal(findSecret(k, i, hash32(s)), s) {
				t.Fatalf("state %d: its secret can't be found again", i)
			}
		}
	}
	other, _ := btcec.NewPrivateKey()
	at := time.Now()
	if findSecret(other, 0, hash32(n.secret(k, 3))) != nil {
		t.Fatal("found with another key")
	}
	t.Logf("a search that finds nothing takes %v", time.Since(at).Round(time.Millisecond))
}

// TestOldCopyLies: the wallet takes over only what it can check.
func TestOldCopyLies(t *testing.T) {
	s := newSplit(t, "btc")
	s.open()
	s.ok(s.w.Order("btc", "sell", oneCoin/10))
	old := s.copyFile()
	s.ok(s.w.Order("btc", "sell", oneCoin/10))
	s.ok(s.w.Order("btc", "sell", oneCoin/10))
	id := s.vault().id
	xv := s.x.vaults[id]
	look := func(have int) LookResp {
		r, err := s.x.lookVault(LookReq{Account: s.w.Account, Chain: "btc", VaultID: id, Have: have, Gens: 1})
		s.ok(err)
		return r
	}
	for _, r := range look(0).States {
		if r.USecret != nil || r.RSecret != nil && r.Index == 3 {
			t.Fatalf("the exchange gives away a secret of state #%d", r.Index)
		}
	}
	for name, lie := range map[string]func(r *LookResp){
		"split":        func(r *LookResp) { r.States[2].UserSats -= 1000; r.States[2].ExchSats += 1000 },
		"signature":    func(r *LookResp) { r.States[2].UserSigE = r.States[1].UserSigE },
		"no signature": func(r *LookResp) { r.States[2].UserSigE = nil },
		"gap":          func(r *LookResp) { r.States = append(r.States[:1:1], r.States[2:]...) },
		"short":        func(r *LookResp) { r.States = r.States[:2] },
		"secret":       func(r *LookResp) { r.States[1].RSecret = r.States[0].RSecret },
		"other past":   func(r *LookResp) { r.States[0].RHash = r.States[1].RHash },
		"generation":   func(r *LookResp) { r.States[2].Gen = 1 },
		"new output": func(r *LookResp) {
			g := genRecOf(xv.gens[0])
			g.ExitSigX = nil
			r.Gens = []genRec{g}
		},
	} {
		s.from2(old, nil)
		r := look(1)
		lie(&r)
		if err := s.w.takeOver(s.w.chains["btc"], s.vault(), r); err == nil {
			t.Errorf("%s: taken over", name)
		} else {
			t.Logf("%s: %v", name, err)
		}
		if v := s.vault(); len(v.states) != 2 || v.states[1].revoked || len(v.gens) != 1 {
			t.Errorf("%s: something changed", name)
		}
	}
	// A secret the exchange knows, in the wallet's own copy: that copy must not
	// be published, and the state can't be traded from.
	s.from2(old, nil)
	r := look(1)
	l := xv.latest()
	_, theirs := newSecret()
	st, err := xv.def.buildState(xv.gens[0], l.Index, 0, l.Label, l.UserSats, l.ExchSats, l.rHash, theirs)
	s.ok(err)
	r.States[2].UHash, r.States[2].ExchSigU = theirs, xv.def.statePath(xv.gens[0]).sign(st.utx, xv.key)
	s.ok(s.w.takeOver(s.w.chains["btc"], s.vault(), r))
	v := s.vault()
	v.sure = true
	if !v.stuck() || s.w.mayPublish(s.w.chains["btc"], v, v.gen(), v.latest()) {
		t.Fatal("the wallet would publish a state with a secret that isn't its own")
	}
	// Someone else's vault.
	if _, err := s.x.lookVault(LookReq{Account: "mallory", Chain: "btc", VaultID: id}); err == nil {
		t.Fatal("anyone can look at the vault")
	}
}

func TestOldCopyEthereum(t *testing.T) {
	askAtOnce(t)
	for _, pq := range []bool{false, true} {
		pq := pq
		name := map[bool]string{false: "Ordinary", true: "Quantum"}[pq]
		t.Run(name, func(t *testing.T) {
			s := newSplitEth(t, "eth")
			back := func(data []byte) {
				s.from2(data, func(w *Wallet) { w.AttachEVM("eth", s.ee.Endpoint()) })
			}
			empty := s.copyFile()
			s.ok(s.w.EthOpen("eth", unit, pq))
			unregistered := s.copyFile()
			s.mine(1)
			s.ok(s.w.EthOrder("eth", "sell", unit/10))
			early := s.copyFile()
			s.ok(s.w.EthOrder("eth", "sell", unit/10))
			s.ok(s.w.EthCapacity("eth", unit))
			capacity := s.copyFile()
			s.ee.MineEth(1, 0) // (the wallet doesn't sign the new split yet)
			s.x.Tick()
			check := func(what string, user int64) {
				t.Helper()
				v, xv := s.w.evm["eth"].vault, s.x.evm["eth"].vaults
				if v == nil || v.latest().UserSats != user || xv[v.key()].latest().UserSats != user || len(v.states) != len(xv[v.key()].states) {
					t.Fatalf("%s: %+v", what, v)
				}
			}
			back(early)
			s.w.Tick()
			s.w.Tick()
			fee := capacityFee(unit)
			check("before the last trade and the capacity", unit*8/10-fee)
			s.toldOf("caught up with the exchange")
			left := unit*8/10 - fee
			for what, data := range map[string][]byte{"no vault": empty, "not registered": unregistered, "early": early, "capacity": capacity} {
				back(data)
				s.w.Tick()
				s.ok(s.w.EthOrder("eth", "sell", unit/100))
				left -= unit / 100
				check(what, left)
				if v := s.w.evm["eth"].vault; pq && v.pq.book.next < len(v.states) {
					t.Fatalf("%s: only %d one-time keys marked as used after %d states", what, v.pq.book.next, len(v.states))
				}
			}
			back(empty)
			s.refused(s.w.EthOpen("eth", unit/10, false), "just found it again")
			s.ok(s.w.EthSettle("eth"))
			s.mine(1)
			back(early)
			s.mine(1)
			if _, _, _, closed := s.w.EthVault("eth"); closed != "finalized" {
				t.Fatalf("closed %q", closed)
			}
		})
	}
}

// TestSafeCopy: with a backup on the server, the copy there is up to date
// before each step that can't be undone; if it can't be, the step isn't taken.
func TestSafeCopy(t *testing.T) {
	askAtOnce(t)
	askAgain = time.Millisecond
	defer func() { askAgain = 300 * time.Millisecond }()
	s := newSplit(t, "btc")
	tw, err := NewTower(map[string]UTXOConfig{}, map[string]string{})
	s.ok(err)
	var down, deaf bool // unreachable; takes copies without answering
	h := tw.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if down || deaf && r.URL.Path == "/v1/backup/put" {
			if deaf {
				h.ServeHTTP(httptest.NewRecorder(), r)
			}
			panic(http.ErrAbortHandler)
		}
		h.ServeHTTP(rw, r)
	}))
	defer srv.Close()
	s.w.SetName("alice")
	s.w.SaveTo(filepath.Join(t.TempDir(), "wallet-alice.json"))
	s.w.tower = srv.URL // (only for turning it on: the test is about the copy)
	s.ok(s.w.BackupOn(testBackupPass))
	s.w.tower = ""
	fromServer := func() {
		t.Helper()
		data, _, err := FetchBackup(srv.URL, "alice", testBackupPass)
		s.ok(err)
		s.from2(data, nil)
		s.w.SaveTo(filepath.Join(t.TempDir(), "wallet-alice.json"))
	}

	down = true
	s.refused(s.w.Open("btc", oneCoin), "couldn't be brought up to date")
	if s.vault() != nil {
		t.Fatal("a vault without a deposit is left")
	}
	down = false
	s.open()
	fromServer() // straight away: no waiting for the next copy
	if s.vault() == nil {
		t.Fatal("the server's copy doesn't have the vault")
	}
	s.ok(s.w.Order("btc", "sell", oneCoin/10))
	n := len(s.vault().states)
	fromServer()
	if len(s.vault().states) != n || s.vault().latest().UserSats != s.x.vaults[s.vault().id].latest().UserSats {
		t.Fatalf("the server's copy has %d states, want %d", len(s.vault().states), n)
	}

	down = true
	s.refused(s.w.Order("btc", "sell", oneCoin/10), "nothing was handed over")
	if x := s.x.vaults[s.vault().id]; len(x.states) != n || len(s.vault().states) != n {
		t.Fatalf("a trade happened: %d and %d states", len(x.states), len(s.vault().states))
	}
	// The offer couldn't be given back either. It is as soon as the server
	// answers again, without another trade.
	if s.x.vaults[s.vault().id].pend == nil {
		t.Fatal("no offer is out")
	}
	down = false
	s.w.Tick()
	if s.x.vaults[s.vault().id].pend != nil {
		t.Fatal("the offer is still out")
	}
	deaf = true
	s.refused(s.w.Order("btc", "sell", oneCoin/10), "couldn't be brought up to date")
	deaf = false
	// The server has a copy with the trade that never was: the next copy
	// replaces it before that trade's secret is given up.
	fromServer()
	s.w.Tick()
	s.ok(s.w.Order("btc", "sell", oneCoin/20))
	fromServer()
	s.ok(s.w.Settle("btc"))
	s.mine(1)
	if v := s.vault(); v.closed != "settled" {
		t.Fatalf("closed %q", v.closed)
	}

	// Another device took over: this one stops.
	s.ok(s.w.Open("btc", oneCoin/2))
	s.mine(1)
	one := s.w
	fromServer()
	s.ok(s.w.Order("btc", "sell", oneCoin/20))
	two := s.w
	s.w = one
	s.refused(s.w.Order("btc", "sell", oneCoin/20), "different split")
	s.w = two
	s.ok(s.w.Order("btc", "sell", oneCoin/20))
}

// TestOldCopySwap: a copy from the middle of a swap: bought, not sold yet. By
// the time it's opened the swap is still waiting, was finished, or was given up.
func TestOldCopySwap(t *testing.T) {
	askAtOnce(t)
	e := newFinish(t)
	e.ready("btc", "eth")
	file := filepath.Join(e.dir, "wallet.json")
	for i, dir := range [][2]string{{"btc", "eth"}, {"eth", "btc"}, {"btc", "eth"}, {"eth", "btc"}} {
		from, to := dir[0], dir[1]
		poor := i >= 2 // the sale goes first
		first, last := to, from
		if poor {
			first, last = from, to
		}
		sats := map[string]int64{"btc": 100_000, "eth": 1_000_000}[from]
		for _, since := range []string{"waiting", "finished", "given up"} {
			what := from + " to " + to + ", " + since + map[bool]string{true: ", no cash"}[poor]
			if poor {
				e.x.mu.Lock()
				e.x.cash[e.w.Account] = 0
				e.x.mu.Unlock()
			}
			f0, t0 := e.agree(from), e.agree(to)
			got := coinsFor(orderCost(sats, e.price(from)), e.price(to))
			e.line.lose(commitPath(first), 2, false) // the first side's answer
			e.unfinished(e.w.Swap(from, to, sats))
			copied, err := os.ReadFile(file)
			e.ok(err)
			sold, bought := sats, got
			switch since {
			case "finished":
				e.w.Tick()
				more := map[string]int64{"btc": 10_000, "eth": 100_000}[last]
				e.ok(e.trade(last, "sell", more))
				if last == from {
					sold += more
				} else {
					bought -= more
				}
			case "given up":
				if last == from {
					sold = 0
				} else {
					bought = 0
				}
				if isEVM(last) {
					e.x.evm[last].vaults[e.w.evm[last].vault.key()].pend = nil
				} else {
					e.x.vaults[e.w.chains[last].vault.id].pend = nil
				}
			}
			e.ok(os.WriteFile(file, copied, 0o600))
			e.restartWallet()
			told := e.said("Only half of a swap happened")
			e.w.Tick()
			if a, b := e.agree(from), e.agree(to); a != f0-sold || b < t0+bought-1 || b > t0+bought+1 {
				t.Fatalf("%s: shares %d and %d, want %d and %d", what, a, b, f0-sold, t0+bought)
			}
			if n := e.said("Only half of a swap happened") - told; e.w.swap != nil || n != map[bool]int{true: 1}[since == "given up"] {
				t.Fatalf("%s: swap left: %v, told %d times", what, e.w.swap != nil, n)
			}
			e.ok(e.trade(from, "sell", sats/10)) // it can go on trading
			e.ok(e.trade(to, "sell", sats/100))
		}
	}
}

// TestOldCopyLeftUnregistered: a copy from before the owner left a vault that
// the exchange never heard of. The wallet keeps the vault, and gets
// the deposit back alone.
func TestOldCopyLeftUnregistered(t *testing.T) {
	askAtOnce(t)
	for _, pq := range []bool{false, true} {
		pq := pq
		t.Run(map[bool]string{false: "Ordinary", true: "Quantum"}[pq], func(t *testing.T) {
			s := newSplitEth(t, "eth")
			s.ok(s.w.EthOpen("eth", unit, pq))
			key := s.w.evm["eth"].vault.key()
			s.ok(s.ee.MineEth(1, 0)) // nobody tells the exchange
			old := s.copyFile()
			s.ok(s.w.EthExit("eth"))
			s.ok(s.ee.MineEth(1, 0))
			if v := s.x.evm["eth"].vaults[key]; v != nil {
				t.Fatalf("the exchange has %+v", v)
			}
			s.from2(old, func(w *Wallet) { w.AttachEVM("eth", s.ee.Endpoint()) })
			for i := 0; i < 3; i++ {
				s.w.Tick()
			}
			v := s.w.evm["eth"].vault
			if v == nil || v.key() != key || v.closed != "" {
				t.Fatalf("the copy lost the vault: %+v", v)
			}
			s.refused(s.w.EthClaim("eth"), "")
			s.skipDay()
			before := s.w.EthBalance("eth")
			s.ok(s.w.EthClaim("eth"))
			s.mine(1)
			if got := s.w.EthBalance("eth") - before; got < unit-1_000_000 {
				t.Fatalf("got %d back of %d", got, int64(unit))
			}
			if v := s.w.evm["eth"].vault; v != nil && v.closed == "" {
				t.Fatalf("the vault is still open: %+v", v)
			}
		})
	}
}

// TestOldCopyCalledOff: a copy from the moment a trade was being agreed, which
// was then called off because the server's copy couldn't be updated. The state
// in the file was never finished, and its secret has been given up since:
// publishing it would cost the vault.
func TestOldCopyCalledOff(t *testing.T) {
	askAtOnce(t)
	was := askAgain
	askAgain = time.Millisecond
	defer func() { askAgain = was }()
	for _, k := range []struct {
		name            string
		hidden, offline bool
	}{{"Taproot", false, false}, {"Hidden", true, false}, {"ExchangeAway", false, true}} {
		k := k
		t.Run(k.name, func(t *testing.T) {
			s := newSplitKind(t, "btc", k.hidden)
			tw, err := NewTower(map[string]UTXOConfig{"btc": s.eng.cfg}, map[string]string{"btc": s.eng.RPCAddr()})
			s.ok(err)
			deaf, took, h := false, 0, tw.Handler() // takes one copy without answering, then none
			srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				if deaf && r.URL.Path == "/v1/backup/put" {
					if took++; took == 1 {
						h.ServeHTTP(httptest.NewRecorder(), r)
					}
					panic(http.ErrAbortHandler)
				}
				h.ServeHTTP(rw, r)
			}))
			defer srv.Close()
			s.w.SetName("alice")
			s.w.SaveTo(filepath.Join(t.TempDir(), "wallet-alice.json"))
			s.w.UseTower(srv.URL)
			s.ok(s.w.BackupOn(testBackupPass))
			s.open()
			_, err = s.w.AddCash()
			s.ok(err)
			s.ok(s.w.Capacity("btc", oneCoin/2))
			s.mine(1)
			s.ok(s.w.Order("btc", "buy", oneCoin/10)) // so the state pays more than the deposit
			s.w.Tick()
			v := s.vault()
			agreed := v.latest()
			deaf = true
			s.refused(s.w.Order("btc", "buy", oneCoin/20), "couldn't be brought up to date")
			mid, _, err := FetchBackup(srv.URL, "alice", testBackupPass)
			s.ok(err)
			deaf = false
			s.w.Tick() // puts the copy right, then gives the offer up
			xv := s.x.vaults[v.id]
			if xv.pend != nil || len(xv.dropped) != 1 {
				t.Fatalf("the offer is still out: %+v, %d given up", xv.pend, len(xv.dropped))
			}

			if k.offline {
				s.x.chains["btc"].mode = "offline"
			}
			s.from2(mid, nil)
			if v = s.vault(); v.wait == nil || v.latest().Index != agreed.Index+1 {
				t.Fatalf("the copy isn't from the middle of the trade: %+v", v.latest())
			}
			s.w.Tick()
			if !k.offline {
				if v.wait != nil || v.latest().Index != agreed.Index {
					t.Fatalf("still at state #%d, waiting for %+v", v.latest().Index, v.wait)
				}
				s.toldOf("was called off")
				s.ok(s.w.Order("btc", "buy", oneCoin/20))
				if !bytes.Equal(s.x.vaults[v.id].latest().uHash, v.latest().uHash) || bytes.Equal(v.latest().uHash, xv.dropped[0].uHash) {
					t.Fatal("the next state isn't a new one")
				}
				s.ok(s.w.Settle("btc"))
				s.mine(1)
				if v.closed != "settled" {
					t.Fatalf("closed %q", v.closed)
				}
				return
			}
			s.ok(s.w.Exit("btc"))
			for i := 0; i < int(v.def.delay)/2+2; i++ { // past the point where the wallet stops waiting for the exchange
				s.ok(s.eng.Mine(1))
				if i%12 == 0 || i > int(v.def.delay)/2-2 {
					s.w.Tick()
				}
			}
			if v.published != nil {
				t.Fatalf("the wallet published state #%d (called off: %v)", v.published.Index, v.published.Index > agreed.Index)
			}
			tw.Tick() // it holds the agreed one
			if !s.w.chains["btc"].c.isSeen(agreed.utx) {
				t.Fatal("the watchtower didn't publish the agreed state")
			}
		})
	}
}

// TestOldCopyExchangeAway: a copy from before the vault was registered, opened
// while the exchange answers nothing useful. "Offline" doesn't mean that it
// doesn't know the vault.
func TestOldCopyExchangeAway(t *testing.T) {
	askAtOnce(t)
	for _, pq := range []bool{false, true} {
		pq := pq
		t.Run(map[bool]string{false: "Ordinary", true: "Quantum"}[pq], func(t *testing.T) {
			s := newSplitEth(t, "eth")
			s.ok(s.w.EthOpen("eth", unit, pq))
			old := s.copyFile()
			s.mine(1)
			s.ok(s.w.EthOrder("eth", "sell", unit/10))
			s.x.evm["eth"].mode = "offline"
			s.from2(old, func(w *Wallet) { w.AttachEVM("eth", s.ee.Endpoint()) })
			s.w.Tick()
			s.w.Tick()
			s.x.evm["eth"].mode = "honest"
			s.w.Tick()
			if v := s.w.evm["eth"].vault; len(v.states) != 2 || v.openWhy != "" {
				t.Fatalf("%d states, waiting for %q", len(v.states), v.openWhy)
			}
			s.ok(s.w.EthOrder("eth", "sell", unit/10))
			s.ok(s.w.EthSettle("eth"))
		})
	}
}

// TestCapacityAskedAway: the request for buying capacity got lost, and then the
// exchange wouldn't say (too many requests). That's no sign that it's adding any.
func TestCapacityAskedAway(t *testing.T) {
	s := newSplitEth(t, "eth")
	s.ok(s.w.EthOpen("eth", unit, false))
	s.mine(1)
	busy := true
	real := s.w.base
	h := s.x.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if busy {
			http.Error(rw, tooManyWallet, http.StatusTooManyRequests)
			return
		}
		h.ServeHTTP(rw, r)
	}))
	defer srv.Close()
	s.w.base = srv.URL
	defer func() { s.w.base = real }()
	v := s.w.evm["eth"].vault
	v.capPending, v.capUnsure, v.capSats = true, true, unit/10 // as after a request without an answer
	s.w.Tick()
	if !v.capPending || !v.capUnsure {
		t.Fatal("it isn't waiting for an answer any more")
	}
	busy = false
	s.w.Tick()
	s.toldOf("the request never reached the exchange")
	for _, n := range s.w.notices {
		if strings.Contains(n.Text, "after all") {
			t.Fatalf("told that it is being added: %q", n.Text)
		}
	}
	for _, h := range s.w.hist {
		if h.Kind == "capacity" {
			t.Fatal("the history has buying capacity that was never added")
		}
	}
	if v.capPending || v.capUnsure {
		t.Fatal("still waiting for it")
	}
}

// TestOldCopyOtherCapacity: the copy was waiting for buying capacity that was
// never added, and another amount was asked for since.
func TestOldCopyOtherCapacity(t *testing.T) {
	askAtOnce(t)
	s := newSplitEth(t, "eth")
	s.ok(s.w.EthOpen("eth", unit, false))
	s.mine(1)
	v := s.w.evm["eth"].vault
	v.capPending, v.capUnsure, v.capSats = true, true, unit/20 // as while asking for it
	old := s.copyFile()
	v.capPending, v.capUnsure = false, false
	s.ok(s.w.EthCapacity("eth", unit/10))
	s.from2(old, func(w *Wallet) { w.AttachEVM("eth", s.ee.Endpoint()) })
	s.w.Tick()
	s.mine(1)
	s.w.Tick()
	if v = s.w.evm["eth"].vault; len(v.states) != 2 || v.capPending || v.latest().ExchSats != unit/10+capacityFee(unit/10) {
		t.Fatalf("still waiting (%v): %+v", v.capPending, v.latest())
	}
	s.ok(s.w.EthOrder("eth", "sell", unit/10))
}

// TestTooManyRequests: a server that is asked too often turns requests away
// without looking at them. That says nothing about the request before.
func TestTooManyRequests(t *testing.T) {
	askAtOnce(t)
	was := askAgain
	askAgain = time.Millisecond
	defer func() { askAgain = was }()
	s := newSplit(t, "btc")
	tw, err := NewTower(map[string]UTXOConfig{"btc": s.eng.cfg}, map[string]string{"btc": s.eng.RPCAddr()})
	s.ok(err)
	placed, busy := 0, false
	xh, th := s.x.Handler(), tw.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/tower"):
			if busy {
				http.Error(rw, "{}", http.StatusTooManyRequests)
				return
			}
			th.ServeHTTP(rw, r)
			return
		case r.URL.Path == "/v1/book/place":
			if placed++; placed == 1 { // it arrives, but the answer doesn't
				xh.ServeHTTP(httptest.NewRecorder(), r)
				panic(http.ErrAbortHandler)
			}
			http.Error(rw, "{}", http.StatusTooManyRequests)
			return
		}
		xh.ServeHTTP(rw, r)
	}))
	defer srv.Close()
	s.open()
	s.w.base = srv.URL
	if _, err := s.w.PlaceOrder("btc", "sell", dollars(70_000), oneCoin/10); !isUnfinished(err) {
		t.Fatalf("the wallet is sure of what happened to its order: %v", err)
	}
	s.w.Tick()
	if len(s.w.orders) != 1 {
		t.Fatalf("the wallet knows %d orders", len(s.w.orders))
	}
	s.toldOf("was placed after all")

	s.w.UseTower(srv.URL)
	s.w.Tick()
	old := s.copyFile()
	busy = true
	s.from2(old, nil)
	s.x.chains["btc"].mode = "offline" // so the wallet can't be sure of its newest state
	s.w.towerSend(true)
	if s.w.towerAsked {
		t.Fatal("the wallet takes that for its watchtower's answer")
	}
	busy = false
	s.ok(s.w.towerSend(true))
	if !s.w.towerAsked || len(s.w.towerKnew) != 1 {
		t.Fatalf("the watchtower's answer: asked %v, %d", s.w.towerAsked, len(s.w.towerKnew))
	}
}

// TestManyVaultsLooked: among many vaults of other wallets the exchange still
// finds one that nobody registered, and it remembers how far it looked.
func TestManyVaultsLooked(t *testing.T) {
	most, back := ownedMost, ownersBack
	ownedMost, ownersBack = 4, 3
	t.Cleanup(func() { ownedMost, ownersBack = most, back })
	e := newFinish(t)
	c := e.ee
	crowd := func(n int) {
		t.Helper()
		for i := 0; i < n; i++ {
			_, err := c.callStr("eth_sendTransaction", map[string]string{"from": c.faucetAddr, "to": e.x.evm[third].c.contract, "value": "0x3e8", "gas": "0x493e0",
				"data": calldata("open(address,uint64)", wordAddr(e.x.evm[third].addr), wordU(60))})
			e.ok(err)
		}
		_, err := c.call("evm_mine")
		e.ok(err)
	}
	next := func() int64 {
		b, err := c.ethCallTo(e.x.evm[third].c.contract, calldata("nextId()"))
		e.ok(err)
		return new(big.Int).SetBytes(b).Int64()
	}
	at := func() int64 { return e.x.evm[third].ownersAt[strings.ToLower(e.x.evm[third].c.contract)] }
	for i := 0; at() != next(); i++ { // first the vaults that earlier tests left on this chain
		if i > 500 {
			t.Fatalf("%d of %d", at(), next())
		}
		e.x.evm[third].scanned = time.Time{}
		e.x.Tick()
	}
	crowd(13)
	we := e.w.evm[third]
	we.seek = seek{seeking: true}
	e.w.mu.Lock()
	err := e.w.ethFind(we)
	e.w.mu.Unlock()
	if err != nil || we.seeking || at() != next() {
		t.Fatalf("still looking: %v, %d of %d", err, at(), next())
	}
	// By itself, a few at a time.
	crowd(6)
	e.x.evm[third].scanned = time.Time{}
	e.x.Tick()
	if got := next() - at(); got != 2 {
		t.Fatalf("%d left to look at, want 2", got)
	}
	e.x.evm[third].scanned = time.Time{}
	e.x.Tick()
	e.ok(e.x.saveNow())
	e.restartExchange()
	if xe := e.x.evm[third]; at() != next() || len(xe.owners) < 19 {
		t.Fatalf("after a restart at %d of %d, %d known", at(), next(), len(xe.owners))
	}
	// A vault whose wallet never got to register it is found among them.
	e.line.lose("/v1/eth/open", 1, true)
	e.w.EthOpen(third, unit/2, false)
	e.line.lose("", 0, false)
	e.mineAll()
	v := we.vault
	if v == nil {
		t.Fatal("no vault")
	}
	crowd(5)
	key := v.key()
	we.vault, we.seek = nil, seek{seeking: true}
	e.w.mu.Lock()
	err = e.w.ethFind(we)
	e.w.mu.Unlock()
	if err != nil || we.vault == nil || we.vault.key() != key {
		t.Fatalf("not found: %v, %+v", err, we.vault)
	}
	e.mineAll()
	e.agree(third)
}

// TestUnaskedCapacity: the exchange puts its own coins into a vault and wants
// the fee for them. The wallet pays it only for what it asked for, at that
// moment, also when it's opened again or from an older copy.
func TestUnaskedCapacity(t *testing.T)        { runUnasked(t, "eth", false) }
func TestUnaskedCapacityQuantum(t *testing.T) { runUnasked(t, "eth", true) }
func TestUnaskedCapacitySolana(t *testing.T)  { runUnasked(t, solID, false) }

func runUnasked(t *testing.T, chain string, pq bool) {
	askAtOnce(t)
	const small = unit / 10
	start := func(t *testing.T) (s *splitEth, back func([]byte), adds func(sats int64, ask []byte)) {
		s = newSplitEth(t, chain)
		s.pq = pq
		s.open()
		back = func(data []byte) { s.from2(data, func(w *Wallet) { w.AttachEVM(chain, s.ee.Endpoint()) }) }
		adds = func(sats int64, ask []byte) {
			t.Helper()
			_, err := s.x.ethCapacity(EthCapacityReq{VaultID: s.w.evm[chain].vault.key(), Sats: sats, Chain: chain, Ask: ask})
			s.ok(err)
		}
		return s, back, adds
	}
	settle := func(s *splitEth) {
		for i := 0; i < 4; i++ {
			s.mine(1)
		}
	}
	// noFee: the wallet still has all of want, says why it doesn't trade, and
	// gets its share out alone.
	noFee := func(t *testing.T, s *splitEth, want int64) {
		t.Helper()
		settle(s)
		v := s.w.evm[chain].vault
		if got := v.latest().UserSats; got != want {
			t.Fatalf("your share went from %d to %d", want, got)
		}
		s.toldOf("you never asked for")
		if n := s.w.unfinishedNote(chain); !strings.Contains(n, "never asked for") || !strings.Contains(n, "Request an exit") {
			t.Fatalf("the page says %q", n)
		}
		s.refused(s.w.EthOrder(chain, "sell", 1000), "never asked for")
		s.ok(s.w.Admin(chain, "offline", 0))
		was := s.w.EthBalance(chain)
		s.ok(s.w.EthExit(chain))
		s.mine(1)
		s.mine(1)
		s.finish()
		if n := s.w.unfinishedNote(chain); n != "" {
			t.Fatalf("after leaving, the page says %q", n)
		}
		if got := s.w.EthBalance(chain) - was; got < want-ethGas || v.closed == "" {
			t.Fatalf("%q: leaving gave %d of %d", v.closed, got, want)
		}
	}

	t.Run("NeverAsked", func(t *testing.T) {
		s, back, adds := start(t)
		adds(5*unit, nil)
		s.mine(1)
		if got := s.w.evm[chain].vault.latest().UserSats; got != oneCoin {
			t.Fatalf("your share is %d", got)
		}
		back(s.copyFile())
		noFee(t, s, oneCoin)
	})

	t.Run("AnotherAmount", func(t *testing.T) {
		s, back, adds := start(t)
		old := s.copyFile()
		we := s.w.evm[chain]
		ask := s.w.capAsk(we, we.vault, 1, small)
		adds(5*unit, ask)
		back(old)
		noFee(t, s, oneCoin)
	})

	t.Run("Twice", func(t *testing.T) {
		for _, older := range []bool{false, true} {
			s, back, adds := start(t)
			we := s.w.evm[chain]
			ask := s.w.capAsk(we, we.vault, 1, small)
			s.ok(s.w.EthCapacity(chain, small))
			asking := s.copyFile()
			settle(s)
			want := oneCoin - capacityFee(small)
			if l := we.vault.latest(); l.Index != 1 || l.UserSats != want {
				t.Fatalf("the buying capacity isn't there: %+v", l)
			}
			adds(small, ask) // the same request once more
			if !older {
				asking = s.copyFile()
			}
			back(asking)
			noFee(t, s, want)
		}
	})

	t.Run("AskedBeforeTheUpdate", func(t *testing.T) {
		// The wallet's file and the exchange are from before requests were signed.
		s, back, _ := start(t)
		s.ok(s.w.EthCapacity(chain, small))
		file := s.copyFile()
		old := regexp.MustCompile(`,?\s*"CapFor":\s*1`).ReplaceAll(file, nil)
		if bytes.Equal(old, file) {
			t.Fatal("the file doesn't say what it was asked for with")
		}
		s.x.evm[chain].vaults[s.w.evm[chain].vault.key()].fundAsk = nil
		back(old)
		settle(s)
		if l := s.w.evm[chain].vault.latest(); l.Index != 1 || l.UserSats != oneCoin-capacityFee(small) {
			t.Fatalf("the buying capacity isn't in the newest state: %+v", l)
		}
	})

	t.Run("AskedAndToldNo", func(t *testing.T) {
		s, back, _ := start(t)
		h, real := s.x.Handler(), s.w.base
		srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/eth/capacity" {
				h.ServeHTTP(rw, r)
				return
			}
			h.ServeHTTP(httptest.NewRecorder(), r)
			http.Error(rw, `{"Error":"No."}`, http.StatusBadRequest)
		}))
		defer srv.Close()
		s.w.base = srv.URL
		s.refused(s.w.EthCapacity(chain, small), "No.")
		s.w.base = real
		back(s.copyFile())
		settle(s)
		if l := s.w.evm[chain].vault.latest(); l.Index != 1 || l.UserSats != oneCoin-capacityFee(small) || l.ExchSats != small+capacityFee(small) {
			t.Fatalf("the buying capacity isn't in the newest state: %+v", l)
		}
		s.ok(s.w.EthOrder(chain, "sell", small/2))
	})
}
