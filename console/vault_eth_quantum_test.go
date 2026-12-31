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

	"github.com/btcsuite/btcd/btcec/v2"
)

// gasUsed reads a mined transaction's gas.
func gasUsed(t *testing.T, c *EthEngine, hash string) int64 {
	t.Helper()
	r, err := c.call("eth_getTransactionReceipt", hash)
	if err != nil {
		t.Fatal(err)
	}
	var rc struct{ GasUsed, Status string }
	json.Unmarshal(r, &rc)
	if rc.Status != "0x1" {
		t.Fatalf("transaction %s failed (status %q)", hash, rc.Status)
	}
	return hexBig(rc.GasUsed).Int64()
}

// TestPQContract: CastleVaultPQ accepts good one-time signatures and refuses
// forged, edited and reused ones, and runs a whole vault: open, fund, exit
// request, state, payout. It reports the gas each step takes.
func TestPQContract(t *testing.T) {
	ee := engine(t, "eth").(*EthEngine)
	if ee.pqContract == "" {
		t.Fatal("the test node has no CastleVaultPQ")
	}
	q := pqLight(ee)
	ub, xb := newPQBook(), newPQBook()
	uk, xk := ub.Key(), xb.Key()

	t.Run("Verify", func(t *testing.T) {
		msg := keccak([]byte("a message"))
		sig := ub.signPage(3, msg)
		check := func(what string, key, m, s []byte, want bool) {
			t.Helper()
			got, err := q.verifyOnChain(key, m, s)
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Fatalf("%s: contract says %v, want %v", what, got, want)
			}
			if pqVerify(key, m, s) != want {
				t.Fatalf("%s: Go says %v, want %v", what, !want, want)
			}
		}
		check("good signature", uk, msg, sig, true)
		check("another book's key", xk, msg, sig, false)
		check("edited message", uk, keccak([]byte("another message")), sig, false)
		for _, at := range []int{0, 40, 63, 64, 100, 64 + 66*32, 64 + pqLen*32 + 5, pqSigLen - 1} {
			s := append([]byte{}, sig...)
			s[at] ^= 0x01
			check("edited signature", uk, msg, s, false)
		}
		check("short signature", uk, msg, sig[:pqSigLen-32], false)
		page := append([]byte{}, sig...)
		page[63] = 4 // claims page 4 with page 3's chains
		check("wrong page number", uk, msg, page, false)
		big := append([]byte{}, sig...)
		big[62] = 4 // page 1027: outside the book
		check("page outside the book", uk, msg, big, false)
		gas, err := q.callStr("eth_estimateGas", map[string]string{"to": q.contract,
			"data": calldataArgs("verify(bytes32,bytes32,bytes)", word(uk), word(msg), abiBytes(sig))})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("checking one signature: about %d gas (including the transaction's own 21,000 and its %d bytes)", hexBig(gas).Int64(), pqSigLen)
	})

	t.Run("Vault", func(t *testing.T) {
		uKey, _ := btcec.NewPrivateKey()
		xKey, _ := btcec.NewPrivateKey()
		ua, xa := ethAddress(uKey), ethAddress(xKey)
		for _, a := range []string{ua, xa} {
			if err := ee.FundAddress(a, 5*unit); err != nil {
				t.Fatal(err)
			}
		}
		send := func(what, from string, value int64, data string) string {
			t.Helper()
			var v = toWei(value)
			hash, err := q.send(from, v, data, &TxInfo{Label: what}, "sent", "refused")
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
			_, err := q.send(from, toWei(value), data, &TxInfo{Label: what}, "sent", "refused")
			if err == nil || !strings.Contains(strings.ToLower(revertReason(err)), strings.ToLower(want)) {
				t.Fatalf("%s: got %v, want a refusal with %q", what, err, want)
			}
		}
		refused := func(what, from, data, want string) {
			t.Helper()
			refusedPaying(what, from, 0, data, want)
		}
		// The contract refuses a vault without two different keys.
		refusedPaying("same key twice", ua, oneCoin, pqOpenCall(xa, 60, uk, uk), "bad keys")
		refusedPaying("no key", ua, oneCoin, pqOpenCall(xa, 60, uk, make([]byte, 32)), "bad keys")

		id := q.openedID(send("open (locks 1, records both keys)", ua, oneCoin, pqOpenCall(xa, 60, uk, xk)), nil)
		if id == nil {
			t.Fatal("no Opened event")
		}
		gotU, gotX, err := q.readKeys(id)
		if err != nil || string(gotU) != string(uk) || string(gotX) != string(xk) {
			t.Fatal("the contract didn't record both keys")
		}
		send("fund (exchange adds 0.5)", xa, oneCoin/2, calldata("fund(uint256)", wordInt(id)))
		id2 := q.openedID(send("open a second vault", ua, oneCoin/10, pqOpenCall(xa, 60, uk, xk)), nil)

		// State #1: the user has 1.2 of the 1.5.
		const user1 = 120_000_000
		m1 := q.message("castlekeep-state", id, 1, user1)
		us1, xs1 := ub.signPage(0, m1), xb.signPage(0, m1)
		// Trade signatures can't settle (a separate message), and states
		// can't be submitted before an exit.
		refused("settle with state signatures", ua, pqSettleCall(id, 1, user1, us1, xs1), "missing a valid user signature")
		refused("submit with no exit", ua, pqSubmitCall(id, 1, user1, us1, xs1), "no exit has been requested")

		// Exit requests need a one-time signature from one of the two books.
		exitSig := ub.signPage(pqExitPage, q.exitMessage(id))
		refused("exit, no signature", xa, pqExitCall(id, false, nil), "missing a valid exit signature")
		refused("exit, user's signature claimed as exchange's", xa, pqExitCall(id, true, exitSig), "missing a valid exit signature")
		refused("exit, signature for another vault", xa, pqExitCall(id2, false, exitSig), "missing a valid exit signature")
		send("requestExit (user's one-time signature)", xa, 0, pqExitCall(id, false, exitSig)) // anyone may send it

		// State signatures: swapped, for another split, from another vault, or
		// a settle signature: all refused.
		refused("state, signatures swapped", ua, pqSubmitCall(id, 1, user1, xs1, us1), "missing a valid user signature")
		refused("state, another split", ua, pqSubmitCall(id, 1, user1+1, us1, xs1), "missing a valid user signature")
		refused("state, another vault", ua, pqSubmitCall(id2, 1, user1, us1, xs1), "no exit has been requested")
		ms := q.message("castlekeep-settle", id, 1, user1)
		refused("state, settle signatures", ua, pqSubmitCall(id, 1, user1, ub.signPage(1, ms), xb.signPage(1, ms)), "missing a valid user signature")
		send("submitState (two one-time signatures)", ua, 0, pqSubmitCall(id, 1, user1, us1, xs1))
		refused("the same state again", ua, pqSubmitCall(id, 1, user1, us1, xs1), "a newer state was already submitted")

		before := ee.balance(ua)
		if err := ee.MineEth(0, 61); err != nil {
			t.Fatal(err)
		}
		send("finalize (pays the state out)", xa, 0, calldata("finalize(uint256)", wordInt(id)))
		if got := fromWei(ee.balance(ua)) - fromWei(before); got != user1 {
			t.Fatalf("the user got %d, want %d", got, user1)
		}

		// The second vault settles at once with settle signatures.
		ms2 := q.message("castlekeep-settle", id2, 0, oneCoin/10)
		send("settle (two one-time signatures)", ua, 0, pqSettleCall(id2, 0, oneCoin/10, ub.signPage(2, ms2), xb.signPage(2, ms2)))
	})

	// The same steps on the ordinary CastleVault, for comparison.
	t.Run("OrdinaryForComparison", func(t *testing.T) {
		c := newEthLight(ee.Endpoint())
		uKey, _ := btcec.NewPrivateKey()
		xKey, _ := btcec.NewPrivateKey()
		ua, xa := ethAddress(uKey), ethAddress(xKey)
		for _, a := range []string{ua, xa} {
			if err := ee.FundAddress(a, 5*unit); err != nil {
				t.Fatal(err)
			}
		}
		send := func(what, from string, value int64, data string) string {
			t.Helper()
			hash, err := c.send(from, toWei(value), data, &TxInfo{Label: what}, "sent", "refused")
			if err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			if err := ee.MineEth(1, 0); err != nil {
				t.Fatal(err)
			}
			t.Logf("%-40s %7d gas", what, gasUsed(t, c, hash))
			return hash
		}
		open := calldata("open(address,uint64)", wordAddr(xa), wordU(60))
		id := c.openedID(send("open", ua, oneCoin, open), nil)
		id2 := c.openedID(send("open a second vault", ua, oneCoin/10, open), nil)
		send("requestExit", ua, 0, calldata("requestExit(uint256)", wordInt(id)))
		d := c.stateDigest(id, 1, 60_000_000)
		send("submitState (two ECDSA signatures)", ua, 0, c.submitCall(id, 1, 60_000_000, signDigest(uKey, d), signDigest(xKey, d)))
		d2 := c.settleDigest(id2, 0, oneCoin/10)
		send("settle (two ECDSA signatures)", ua, 0, c.settleCall(id2, 0, oneCoin/10, signDigest(uKey, d2), signDigest(xKey, d2)))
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
	s.ok(s.w.EthOrder("eth", "sell", 10_000_000))
	backup, err := os.ReadFile(path) // pages 0 and 1 used
	s.ok(err)
	s.ok(s.w.EthOrder("eth", "sell", 10_000_000))
	s.ok(s.w.EthOrder("eth", "sell", 10_000_000))
	we, v := s.w.evm["eth"], s.w.evm["eth"].vault
	if v.pq.book.next != 4 {
		t.Fatalf("pages used: %d, want 4", v.pq.book.next)
	}
	var xv *xEthVault
	for _, x := range s.x.evm["eth"].vaults {
		xv = x
	}
	if xv.pq.theirMax != 3 || xv.pq.book.next != 4 {
		t.Fatalf("the exchange saw page %d of the wallet's and used %d of its own, want 3 and 4", xv.pq.theirMax, xv.pq.book.next)
	}

	// The exchange refuses a signature from a page it has seen, even a
	// correct one for the new state.
	var off EthStateOffer
	s.ok(call(s.w.base, "/v1/eth/order", EthOrderReq{v.key(), "sell", 10_000_000, "eth", 0}, &off))
	reused := v.pq.book.signPage(2, we.q.message("castlekeep-state", v.id, int64(off.Nonce), off.UserSats))
	s.refused(call(s.w.base, "/v1/eth/commit", EthCommitReq{v.key(), off.Nonce, reused, "eth"}, nil), "doesn't check out")

	// The wallet is restored from the old backup: its file says only pages 0
	// and 1 are used. Before signing anything it asks the exchange.
	old := filepath.Join(dir, "old.json")
	s.ok(os.WriteFile(old, backup, 0o600))
	nw, err := NewWallet(s.w.base, map[string]UTXOConfig{}, map[string]string{})
	s.ok(err)
	nw.AttachEVM("eth", s.ee.Endpoint())
	loaded, err := nw.Load(old)
	s.ok(err)
	if !loaded {
		t.Fatal("the backup didn't load")
	}
	nw.SaveTo(old)
	nv := nw.evm["eth"].vault
	if nv == nil || nv.pq == nil || nv.pq.book.next != 2 || nv.pq.synced {
		t.Fatalf("restored vault: %+v", nv)
	}
	// It would catch up first (TestOldCopyEthereum). Without that, it asks to
	// settle an old state, and the exchange signs only the newest: the wallet
	// signs nothing.
	nv.sure = true
	s.refused(nw.EthSettle("eth"), "settle signature doesn't check out")
	if nv.pq.book.next != 2 || nv.settling {
		t.Fatalf("it signed without the exchange's signature: page %d, settling %v", nv.pq.book.next, nv.settling)
	}
	// What matters is which page it signs with when it does.
	nl := nv.latest()
	_, err = nw.ethSign(nw.evm["eth"], nv, forSettle, nl.split())
	s.ok(err)
	if nv.pq.book.next != 5 || !nv.pq.synced {
		t.Fatalf("restored wallet used page %d, want 4 (after the exchange's 3)", nv.pq.book.next-1)
	}
	if !strings.Contains(strings.Join(nv.Events, "\n"), "Skipped one-time keys 2 to 3") {
		t.Fatalf("no note about skipped keys: %v", nv.Events)
	}
	// The saved file now says page 4 is used too.
	var saved wSave
	data, err := os.ReadFile(old)
	s.ok(err)
	s.ok(json.Unmarshal(data, &saved))
	if n := saved.EVM["eth"].Vault.PQ.Book.Next; n != 5 {
		t.Fatalf("the saved file says %d pages are used, want 5", n)
	}

	// The exit request needs no page from the counter: it always uses the
	// last one, so even the restored wallet can leave with the exchange gone.
	s.ok(s.w.Admin("eth", "offline", 0))
	s.ok(nw.EthExit("eth"))
	s.ok(s.ee.MineEth(1, 0))
	cv, err := we.q.readVaultID(v.id)
	s.ok(err)
	if cv.exitStart == 0 {
		t.Fatal("the restored wallet's exit request didn't start the window")
	}
}

// TestQuantumLastPages: with nearly all of a vault's one-time keys used, it
// doesn't trade any more, but it still settles.
func TestQuantumLastPages(t *testing.T) {
	s := newSplitEth(t, "eth")
	s.pq = true
	s.open()
	we := s.w.evm["eth"]
	v, xv := we.vault, s.x.evm["eth"].vaults[we.vault.key()]
	v.pq.book.next, xv.pq.book.next = pqExitPage-1, pqExitPage-1
	s.refused(s.w.EthOrder("eth", "sell", 10_000_000), "nearly all used")
	user := v.latest().UserSats
	before, err := we.c.coinsOf(we.addr)
	s.ok(err)
	s.ok(s.w.EthSettle("eth"))
	s.ok(s.ee.MineEth(1, 0))
	s.w.Tick()
	after, err := we.c.coinsOf(we.addr)
	s.ok(err)
	if got := fromWei(after) - fromWei(before); v.closed == "" || got < user-unit/1000 || got > user {
		t.Fatalf("settling paid %d of %d (closed: %q)", got, user, v.closed)
	}
}
