//go:build !js

package main

// The quantum-resistant vault: the contract on a test node, and the rules
// about one-time keys in the separate programs. Test networks only.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/demo"
	"castlekeep-console/door"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"

	"github.com/btcsuite/btcd/btcec/v2"
)

// gasUsed reads a mined transaction's gas.
func gasUsed(t *testing.T, c *nodes.EthEngine, hash string) int64 {
	t.Helper()
	r, err := c.Call("eth_getTransactionReceipt", hash)
	if err != nil {
		t.Fatal(err)
	}
	var rc struct{ GasUsed, Status string }
	json.Unmarshal(r, &rc)
	if rc.Status != "0x1" {
		t.Fatalf("transaction %s failed (status %q)", hash, rc.Status)
	}
	return nodes.HexBig(rc.GasUsed).Int64()
}

// TestPQContract: CastleVaultPQ accepts good one-time signatures and refuses
// forged, edited and reused ones, and runs a whole vault: open, fund, exit
// request, state, payout. It reports the gas each step takes.
func TestPQContract(t *testing.T) {
	ee := engine(t, "eth").(*demo.EthDemo).EthEngine
	if ee.PQContract == "" {
		t.Fatal("the test node has no CastleVaultPQ")
	}
	q := nodes.PQLight(ee)
	ub, xb := rules.NewPQBook(), rules.NewPQBook()
	uk, xk := ub.Key(), xb.Key()

	t.Run("Verify", func(t *testing.T) {
		msg := nodes.Keccak([]byte("a message"))
		sig := ub.SignPage(3, msg)
		check := func(what string, key, m, s []byte, want bool) {
			t.Helper()
			got, err := q.VerifyOnChain(key, m, s)
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Fatalf("%s: contract says %v, want %v", what, got, want)
			}
			if rules.PQVerify(key, m, s) != want {
				t.Fatalf("%s: Go says %v, want %v", what, !want, want)
			}
		}
		check("good signature", uk, msg, sig, true)
		check("another book's key", xk, msg, sig, false)
		check("edited message", uk, nodes.Keccak([]byte("another message")), sig, false)
		for _, at := range []int{0, 40, 63, 64, 100, 64 + 66*32, 64 + rules.PQLen*32 + 5, rules.PQSigLen - 1} {
			s := append([]byte{}, sig...)
			s[at] ^= 0x01
			check("edited signature", uk, msg, s, false)
		}
		check("short signature", uk, msg, sig[:rules.PQSigLen-32], false)
		page := append([]byte{}, sig...)
		page[63] = 4 // claims page 4 with page 3's chains
		check("wrong page number", uk, msg, page, false)
		big := append([]byte{}, sig...)
		big[62] = 4 // page 1027: outside the book
		check("page outside the book", uk, msg, big, false)
		gas, err := q.CallStr("eth_estimateGas", map[string]string{"to": q.Contract,
			"data": nodes.CalldataArgs("verify(bytes32,bytes32,bytes)", nodes.Word(uk), nodes.Word(msg), nodes.AbiBytes(sig))})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("checking one signature: about %d gas (including the transaction's own 21,000 and its %d bytes)", nodes.HexBig(gas).Int64(), rules.PQSigLen)
	})

	t.Run("Vault", func(t *testing.T) {
		uKey, _ := btcec.NewPrivateKey()
		xKey, _ := btcec.NewPrivateKey()
		ua, xa := nodes.EthAddress(uKey), nodes.EthAddress(xKey)
		for _, a := range []string{ua, xa} {
			if err := ee.FundAddress(a, 5*basics.Unit); err != nil {
				t.Fatal(err)
			}
		}
		send := func(what, from string, value int64, data string) string {
			t.Helper()
			var v = nodes.ToWei(value)
			hash, err := q.Send(from, v, data, &talk.TxInfo{Label: what}, "sent", "refused")
			if err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			if err := ee.MineEth(1, 0); err != nil {
				t.Fatal(err)
			}
			g := gasUsed(t, q, hash)
			t.Logf("%-40s %7d gas", what, g)
			return hash
		}
		refusedPaying := func(what, from string, value int64, data, want string) {
			t.Helper()
			_, err := q.Send(from, nodes.ToWei(value), data, &talk.TxInfo{Label: what}, "sent", "refused")
			if err == nil || !strings.Contains(strings.ToLower(nodes.RevertReason(err)), strings.ToLower(want)) {
				t.Fatalf("%s: got %v, want a refusal with %q", what, err, want)
			}
		}
		refused := func(what, from, data, want string) {
			t.Helper()
			refusedPaying(what, from, 0, data, want)
		}
		// The contract refuses a vault without two different keys.
		refusedPaying("same key twice", ua, oneCoin, nodes.PQOpenCall(xa, 60, uk, uk), "bad keys")
		refusedPaying("no key", ua, oneCoin, nodes.PQOpenCall(xa, 60, uk, make([]byte, 32)), "bad keys")

		id := q.OpenedID(send("open (locks 1, records both keys)", ua, oneCoin, nodes.PQOpenCall(xa, 60, uk, xk)), nil)
		if id == nil {
			t.Fatal("no Opened event")
		}
		gotU, gotX, err := q.ReadKeys(id)
		if err != nil || string(gotU) != string(uk) || string(gotX) != string(xk) {
			t.Fatal("the contract didn't record both keys")
		}
		send("fund (exchange adds 0.5)", xa, oneCoin/2, nodes.Calldata("fund(uint256)", nodes.WordInt(id)))
		id2 := q.OpenedID(send("open a second vault", ua, oneCoin/10, nodes.PQOpenCall(xa, 60, uk, xk)), nil)

		// State #1: the user has 1.2 of the 1.5.
		const user1 = 120_000_000
		m1 := q.Message("castlekeep-state", id, 1, user1)
		us1, xs1 := ub.SignPage(0, m1), xb.SignPage(0, m1)
		// Trade signatures can't settle (a separate message), and states
		// can't be submitted before an exit.
		refused("settle with state signatures", ua, nodes.PQSettleCall(id, 1, user1, us1, xs1), "missing a valid user signature")
		refused("submit with no exit", ua, nodes.PQSubmitCall(id, 1, user1, us1, xs1), "no exit has been requested")

		// Exit requests need a one-time signature from one of the two books.
		exitSig := ub.SignPage(rules.PQExitPage, q.ExitMessage(id))
		refused("exit, no signature", xa, nodes.PQExitCall(id, false, nil), "missing a valid exit signature")
		refused("exit, user's signature claimed as exchange's", xa, nodes.PQExitCall(id, true, exitSig), "missing a valid exit signature")
		refused("exit, signature for another vault", xa, nodes.PQExitCall(id2, false, exitSig), "missing a valid exit signature")
		send("requestExit (user's one-time signature)", xa, 0, nodes.PQExitCall(id, false, exitSig)) // anyone may send it

		// State signatures: swapped, for another split, from another vault, or
		// a settle signature: all refused.
		refused("state, signatures swapped", ua, nodes.PQSubmitCall(id, 1, user1, xs1, us1), "missing a valid user signature")
		refused("state, another split", ua, nodes.PQSubmitCall(id, 1, user1+1, us1, xs1), "missing a valid user signature")
		refused("state, another vault", ua, nodes.PQSubmitCall(id2, 1, user1, us1, xs1), "no exit has been requested")
		ms := q.Message("castlekeep-settle", id, 1, user1)
		refused("state, settle signatures", ua, nodes.PQSubmitCall(id, 1, user1, ub.SignPage(1, ms), xb.SignPage(1, ms)), "missing a valid user signature")
		send("submitState (two one-time signatures)", ua, 0, nodes.PQSubmitCall(id, 1, user1, us1, xs1))
		refused("the same state again", ua, nodes.PQSubmitCall(id, 1, user1, us1, xs1), "a newer state was already submitted")

		before := ee.Balance(ua)
		if err := ee.MineEth(0, 61); err != nil {
			t.Fatal(err)
		}
		send("finalize (pays the state out)", xa, 0, nodes.Calldata("finalize(uint256)", nodes.WordInt(id)))
		if got := nodes.FromWei(ee.Balance(ua)) - nodes.FromWei(before); got != user1 {
			t.Fatalf("the user got %d, want %d", got, user1)
		}

		// The second vault settles at once with settle signatures.
		ms2 := q.Message("castlekeep-settle", id2, 0, oneCoin/10)
		send("settle (two one-time signatures)", ua, 0, nodes.PQSettleCall(id2, 0, oneCoin/10, ub.SignPage(2, ms2), xb.SignPage(2, ms2)))
	})

	// The same steps on the ordinary CastleVault, for comparison.
	t.Run("OrdinaryForComparison", func(t *testing.T) {
		c := nodes.NewEthLight(ee.Endpoint())
		uKey, _ := btcec.NewPrivateKey()
		xKey, _ := btcec.NewPrivateKey()
		ua, xa := nodes.EthAddress(uKey), nodes.EthAddress(xKey)
		for _, a := range []string{ua, xa} {
			if err := ee.FundAddress(a, 5*basics.Unit); err != nil {
				t.Fatal(err)
			}
		}
		send := func(what, from string, value int64, data string) string {
			t.Helper()
			hash, err := c.Send(from, nodes.ToWei(value), data, &talk.TxInfo{Label: what}, "sent", "refused")
			if err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			if err := ee.MineEth(1, 0); err != nil {
				t.Fatal(err)
			}
			t.Logf("%-40s %7d gas", what, gasUsed(t, c, hash))
			return hash
		}
		open := nodes.Calldata("open(address,uint64)", nodes.WordAddr(xa), nodes.WordU(60))
		id := c.OpenedID(send("open", ua, oneCoin, open), nil)
		id2 := c.OpenedID(send("open a second vault", ua, oneCoin/10, open), nil)
		send("requestExit", ua, 0, nodes.Calldata("requestExit(uint256)", nodes.WordInt(id)))
		d := c.StateDigest(id, 1, 60_000_000)
		send("submitState (two ECDSA signatures)", ua, 0, c.SubmitCall(id, 1, 60_000_000, nodes.SignDigest(uKey, d), nodes.SignDigest(xKey, d)))
		d2 := c.SettleDigest(id2, 0, oneCoin/10)
		send("settle (two ECDSA signatures)", ua, 0, c.SettleCall(id2, 0, oneCoin/10, nodes.SignDigest(uKey, d2), nodes.SignDigest(xKey, d2)))
	})
}

// TestSplitQuantumPages: a page is never used twice. The exchange refuses a
// signature from a page it has already seen, and a wallet restored from an
// old backup asks the exchange which pages it has seen before signing.
func TestSplitQuantumPages(t *testing.T) {
	s := newSplitEth(t, "eth")
	s.pq = true
	dir := t.TempDir()
	path := filepath.Join(dir, "wallet.json")
	s.w.SaveTo(path)
	s.open()
	s.ok(s.w.Order("eth", "sell", 10_000_000))
	backup, err := os.ReadFile(path) // pages 0 and 1 used
	s.ok(err)
	s.ok(s.w.Order("eth", "sell", 10_000_000))
	s.ok(s.w.Order("eth", "sell", 10_000_000))
	we, v := s.w.EVM["eth"], s.w.EVM["eth"].Vault
	if v.PQ.Book.Next != 4 {
		t.Fatalf("pages used: %d, want 4", v.PQ.Book.Next)
	}
	var xv *exchange.XEthVault
	for _, x := range s.x.EVM["eth"].Vaults {
		xv = x
	}
	if xv.PQ.TheirMax != 3 || xv.PQ.Book.Next != 4 {
		t.Fatalf("the exchange saw page %d of the wallet's and used %d of its own, want 3 and 4", xv.PQ.TheirMax, xv.PQ.Book.Next)
	}

	// The exchange refuses a signature from a page it has seen, even a
	// correct one for the new state.
	var off talk.EthStateOffer
	s.ok(door.Call(s.w.Base, "/v1/eth/order", talk.EthOrderReq{VaultID: v.Key(), Side: "sell", Sats: 10_000_000, Chain: "eth", Fee: 0}, &off))
	reused := v.PQ.Book.SignPage(2, we.Q.Message("castlekeep-state", v.ID, int64(off.Nonce), off.UserSats))
	s.refused(door.Call(s.w.Base, "/v1/eth/commit", talk.EthCommitReq{VaultID: v.Key(), Nonce: off.Nonce, UserSig: reused, Chain: "eth"}, nil), "doesn't check out")

	// The wallet is restored from the old backup: its file says only pages 0
	// and 1 are used. Before signing anything it asks the exchange.
	old := filepath.Join(dir, "old.json")
	s.ok(os.WriteFile(old, backup, 0o600))
	nw, err := wallet.NewWallet(s.w.Base, map[string]nodes.UTXOConfig{}, map[string]string{})
	s.ok(err)
	nw.AttachEVM("eth", s.ee.Endpoint())
	loaded, err := nw.Load(old)
	s.ok(err)
	if !loaded {
		t.Fatal("the backup didn't load")
	}
	nw.SaveTo(old)
	nv := nw.EVM["eth"].Vault
	if nv == nil || nv.PQ == nil || nv.PQ.Book.Next != 2 || nv.PQ.Synced {
		t.Fatalf("restored vault: %+v", nv)
	}
	// It would catch up first (TestOldCopyEthereum). Without that, it asks to
	// settle an old state, and the exchange signs only the newest: the wallet
	// signs nothing.
	nv.Sure = true
	s.refused(nw.Settle("eth"), "settle signature doesn't check out")
	if nv.PQ.Book.Next != 2 || nv.Settling {
		t.Fatalf("it signed without the exchange's signature: page %d, settling %v", nv.PQ.Book.Next, nv.Settling)
	}
	// What matters is which page it signs with when it does.
	nl := nv.Latest()
	_, err = nw.EthSign(nw.EVM["eth"], nv, nodes.ForSettle, nl.Split())
	s.ok(err)
	if nv.PQ.Book.Next != 5 || !nv.PQ.Synced {
		t.Fatalf("restored wallet used page %d, want 4 (after the exchange's 3)", nv.PQ.Book.Next-1)
	}
	if !strings.Contains(strings.Join(nv.Events, "\n"), "Skipped one-time keys 2 to 3") {
		t.Fatalf("no note about skipped keys: %v", nv.Events)
	}
	// The saved file now says page 4 is used too.
	var saved wallet.WSave
	data, err := os.ReadFile(old)
	s.ok(err)
	s.ok(json.Unmarshal(data, &saved))
	if n := saved.EVM["eth"].Vault.PQ.Book.Next; n != 5 {
		t.Fatalf("the saved file says %d pages are used, want 5", n)
	}

	// The exit request needs no page from the counter: it always uses the
	// last one, so even the restored wallet can leave with the exchange gone.
	s.ok(s.w.Admin("eth", "offline", 0))
	s.ok(nw.Exit("eth"))
	s.ok(s.ee.MineEth(1, 0))
	cv, err := we.Q.ReadVaultID(v.ID)
	s.ok(err)
	if cv.ExitStart == 0 {
		t.Fatal("the restored wallet's exit request didn't start the window")
	}
}

// TestQuantumLastPages: with nearly all of a vault's one-time keys used, it
// doesn't trade any more, but it still settles.
func TestQuantumLastPages(t *testing.T) {
	s := newSplitEth(t, "eth")
	s.pq = true
	s.open()
	we := s.w.EVM["eth"]
	v, xv := we.Vault, s.x.EVM["eth"].Vaults[we.Vault.Key()]
	v.PQ.Book.Next, xv.PQ.Book.Next = rules.PQExitPage-1, rules.PQExitPage-1
	s.refused(s.w.Order("eth", "sell", 10_000_000), "nearly all used")
	user := v.Latest().UserSats
	before, err := we.C.CoinsOf(we.Addr)
	s.ok(err)
	s.ok(s.w.Settle("eth"))
	s.ok(s.ee.MineEth(1, 0))
	s.w.Tick()
	after, err := we.C.CoinsOf(we.Addr)
	s.ok(err)
	if got := nodes.FromWei(after) - nodes.FromWei(before); v.Closed == "" || got < user-basics.Unit/1000 || got > user {
		t.Fatalf("settling paid %d of %d (closed: %q)", got, user, v.Closed)
	}
}
