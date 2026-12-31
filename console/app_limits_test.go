//go:build !js

package main

// Limits on a shared server (door/limits.go). Test networks only.

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
	"castlekeep-console/watchtower"

	"github.com/btcsuite/btcd/btcec/v2"
)

// fwd is a signed request's headers plus the address the web server in front
// says it came from.
func fwd(h map[string]string, addr string) map[string]string {
	h["X-Forwarded-For"] = addr
	return h
}

func TestSharedLimits(t *testing.T) {
	s := newSplit(t, "btc")
	s.x.Shared()
	s.open()
	keys := func() talk.OpenKeysReq {
		k, _ := btcec.NewPrivateKey() // any key will do: these vaults are never finished
		return talk.OpenKeysReq{Account: s.w.Account, Chain: "btc", UserPub: basics.Xonly(k), UserPay: s.w.WalletScript("btc")}
	}

	t.Run("Vaults", func(t *testing.T) {
		lim := door.DefaultLimits()
		lim.Vaults = 2
		s.x.SetLimits(lim)
		// Unfinished vaults hold no coins, so a new one replaces them at the limit.
		for i := 0; i < 3; i++ {
			s.ok(s.w.Call("/v1/open/keys", keys(), &talk.OpenKeysResp{}))
		}
		mine := 0
		for _, v := range s.x.Vaults {
			if v.Account == s.w.Account {
				mine++
			}
		}
		if mine != 2 {
			t.Fatalf("%d vaults kept for the account, want 2 (its open one and the newest unfinished one)", mine)
		}
		lim.Vaults = 1
		s.x.SetLimits(lim)
		expectRefused(t, s.w.Call("/v1/open/keys", keys(), &talk.OpenKeysResp{}), "at most 1 vaults")
	})

	t.Run("Orders", func(t *testing.T) {
		lim := door.DefaultLimits()
		lim.Orders = 1
		s.x.SetLimits(lim)
		id, err := s.w.PlaceOrder("btc", "sell", basics.Dollars(9_000_000), 10_000) // far above the price: stays open
		s.ok(err)
		_, err = s.w.PlaceOrder("btc", "sell", basics.Dollars(9_000_000), 10_000)
		expectRefused(t, err, "at most 1 open orders")
		s.ok(s.w.CancelOrder(id))
		id, err = s.w.PlaceOrder("btc", "sell", basics.Dollars(9_000_000), 10_000)
		s.ok(err)
		s.ok(s.w.CancelOrder(id))
	})

	t.Run("TestCash", func(t *testing.T) {
		have := s.x.Cash(s.w.Account)
		lim := door.DefaultLimits()
		lim.CashCents = have + talk.TestCashCents + talk.TestCashCents/2
		s.x.SetLimits(lim)
		got, err := s.w.AddCash()
		s.ok(err)
		if got != have+talk.TestCashCents {
			t.Fatalf("cash %d after the first top-up, want %d", got, have+talk.TestCashCents)
		}
		if got, err = s.w.AddCash(); err != nil || got != lim.CashCents {
			t.Fatalf("the second top-up should stop at the limit: %d, %v", got, err)
		}
		_, err = s.w.AddCash()
		expectRefused(t, err, "stops at")
	})

	t.Run("NewAccounts", func(t *testing.T) {
		lim := door.DefaultLimits()
		lim.NewPerAddressPerDay = 1
		s.x.SetLimits(lim)
		newcomer := func(name, addr string) (int, string) {
			w, err := wallet.NewWallet(s.w.Base, nil, nil)
			s.ok(err)
			w.SetName(name)
			body, _ := json.Marshal(talk.CashReq{Account: w.Account})
			return rawPost(t, s.w.Base+"/v1/cashbalance", body, fwd(door.SignedHeaders(w.Account, w.AcctKey)("/v1/cashbalance", body), addr))
		}
		if code, out := newcomer("bob", "203.0.113.7"); code != http.StatusOK {
			t.Fatalf("a first new account was refused: %d %s", code, out)
		}
		if code, out := newcomer("carol", "203.0.113.7"); code != http.StatusTooManyRequests || !strings.Contains(out, "today") {
			t.Fatalf("a second new account from the same address: %d %s", code, out)
		}
		if code, out := newcomer("carol", "198.51.100.1"); code != http.StatusOK {
			t.Fatalf("a new account from another address was refused: %d %s", code, out)
		}
		lim.Accounts = len(s.x.AcctKeys)
		s.x.SetLimits(lim)
		if code, out := newcomer("dave", "192.0.2.1"); code == http.StatusOK || !strings.Contains(out, "most accounts") {
			t.Fatalf("an account past the most the exchange takes: %d %s", code, out)
		}
		s.ok(s.w.Call("/v1/cashbalance", talk.CashReq{Account: s.w.Account}, &talk.CashResp{})) // known accounts carry on
	})

	t.Run("RequestsPerAccountAndAddress", func(t *testing.T) {
		lim := door.DefaultLimits()
		lim.PerAccount, lim.PerAccountBurst = 0.0001, 3
		s.x.SetLimits(lim)
		for i := 0; i < 3; i++ {
			s.ok(s.w.Call("/v1/cashbalance", talk.CashReq{Account: s.w.Account}, &talk.CashResp{}))
		}
		expectRefused(t, s.w.Call("/v1/cashbalance", talk.CashReq{Account: s.w.Account}, &talk.CashResp{}), "Too many requests")

		lim = door.DefaultLimits()
		lim.PerAddress, lim.PerAddressBurst = 0.0001, 2
		s.x.SetLimits(lim)
		send := func(addr string) (int, string) {
			body, _ := json.Marshal(talk.CashReq{Account: s.w.Account})
			return rawPost(t, s.w.Base+"/v1/cashbalance", body, fwd(door.SignedHeaders(s.w.Account, s.w.AcctKey)("/v1/cashbalance", body), addr))
		}
		for i := 0; i < 2; i++ {
			if code, out := send("203.0.113.7"); code != http.StatusOK {
				t.Fatalf("request %d was refused: %d %s", i+1, code, out)
			}
		}
		if code, out := send("203.0.113.7"); code != http.StatusTooManyRequests {
			t.Fatalf("a third request at once from one address: %d %s", code, out)
		}
		if code, out := send("198.51.100.1"); code != http.StatusOK {
			t.Fatalf("another address was refused: %d %s", code, out)
		}
		s.ok(s.w.Call("/v1/cashbalance", talk.CashReq{Account: s.w.Account}, &talk.CashResp{})) // programs on the server itself aren't counted
	})

	t.Run("BigRequest", func(t *testing.T) {
		lim := door.DefaultLimits()
		lim.Body = 1024
		s.x.SetLimits(lim)
		body := []byte(fmt.Sprintf(`{"Account":%q,"Pad":%q}`, s.w.Account, strings.Repeat("x", 2000)))
		if code, out := rawPost(t, s.w.Base+"/v1/cashbalance", body, door.SignedHeaders(s.w.Account, s.w.AcctKey)("/v1/cashbalance", body)); code != http.StatusRequestEntityTooLarge {
			t.Fatalf("a request over the size limit: %d %s", code, out)
		}
	})

	// Without -shared there are no limits.
	x, err := exchange.NewExchange(nil, nil)
	s.ok(err)
	x.SetLimits(door.Limits{Vaults: 1, Orders: 1, CashCents: 1})
	x.Mu.Lock()
	if x.VaultRoom("a") != nil || x.OrderRoom("a") != nil {
		t.Fatal("limits apply to an exchange that isn't shared")
	}
	if add, err := x.CashToAdd("a"); err != nil || add != talk.TestCashCents {
		t.Fatal("the test cash limit applies to an exchange that isn't shared")
	}
	x.Mu.Unlock()

	// Alice carries on as normal.
	s.x.SetLimits(door.DefaultLimits())
	s.ok(s.w.Settle("btc"))
	s.mine(1)
}

// towerVault is a made-up vault record with gens generations (no signed
// transactions in it, so each generation takes 64 bytes: its exit request id).
func towerVault(id string, gens int) *talk.TowerUTXOVault {
	v := &talk.TowerUTXOVault{Chain: "btc", VaultID: id}
	for i := 0; i < gens; i++ {
		v.Gens = append(v.Gens, &talk.TowerGen{ExitTxid: strings.Repeat("0", 60-2*len(id)) + hex.EncodeToString([]byte(id)) + fmt.Sprintf("%04d", i)})
	}
	return v
}

func TestSharedTowerLimits(t *testing.T) {
	tw, err := watchtower.NewTower(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tw.Shared()
	lim := door.DefaultLimits()
	lim.TowerVaults, lim.TowerBytes, lim.Accounts, lim.NewPerAddressPerDay = 2, 200, 3, 1
	tw.SetLimits(lim)
	alice := talk.TowerAuth{Wallet: "alice-1", Token: basics.NewToken()}
	up := func(a talk.TowerAuth, from string, vs ...*talk.TowerUTXOVault) error {
		_, err := tw.UpdateFrom(from, talk.TowerUpdate{Wallet: a.Wallet, Token: a.Token, UTXO: vs})
		return err
	}
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	// Vaults and stored data per wallet.
	ok(up(alice, "203.0.113.7", towerVault("v1", 1), towerVault("v2", 1)))
	expectRefused(t, up(alice, "203.0.113.7", towerVault("v3", 1)), "at most 2 vaults")
	ok(up(alice, "203.0.113.7", towerVault("v1", 2)))                      // one more generation: 192 bytes
	ok(up(alice, "203.0.113.7", towerVault("v1", 2), towerVault("v2", 1))) // sending it all again adds nothing
	expectRefused(t, up(alice, "203.0.113.7", towerVault("v1", 3)), "at most 200 bytes")

	// New wallets: one a day from an address, and at most lim.Accounts in all.
	bob, carol, dave := talk.TowerAuth{Wallet: "bob-1", Token: basics.NewToken()}, talk.TowerAuth{Wallet: "carol-1", Token: basics.NewToken()}, talk.TowerAuth{Wallet: "dave-1", Token: basics.NewToken()}
	err = up(bob, "203.0.113.7")
	expectRefused(t, err, "today")
	if !basics.IsLimit(err) {
		t.Fatal("too many new wallets isn't reported as a limit on how often")
	}
	ok(up(bob, "198.51.100.1"))
	ok(up(carol, "")) // a program on the server itself
	expectRefused(t, up(dave, "192.0.2.1"), "most wallets")

	// Over HTTP: too many requests from one address get 429.
	lim.PerAddress, lim.PerAddressBurst = 0.0001, 1
	tw.SetLimits(lim)
	srv := httptest.NewServer(tw.Handler())
	defer srv.Close()
	body, _ := json.Marshal(alice)
	hdr := map[string]string{"X-Forwarded-For": "203.0.113.7"}
	if code, out := rawPost(t, srv.URL+"/v1/tower/status", body, hdr); code != http.StatusOK {
		t.Fatalf("a first request was refused: %d %s", code, out)
	}
	if code, out := rawPost(t, srv.URL+"/v1/tower/status", body, hdr); code != http.StatusTooManyRequests {
		t.Fatalf("a second request at once: %d %s", code, out)
	}
}

func TestGatewayNodeCalls(t *testing.T) {
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"result":42,"error":null,"id":1}`))
	}))
	defer node.Close()
	lim := door.DefaultLimits()
	lim.NodeCalls = 1
	g := door.NewGuard(lim)
	old := door.NodeWait
	door.NodeWait = 50 * time.Millisecond
	defer func() { door.NodeWait = old }()
	gw := httptest.NewServer(nodes.RPCGateway(func() string { return strings.TrimPrefix(node.URL, "http://") }, g))
	defer gw.Close()
	body := []byte(`{"jsonrpc":"1.0","method":"getblockcount","params":[],"id":1}`)
	outside := map[string]string{"X-Forwarded-For": "203.0.113.7"}

	if code, out := rawPost(t, gw.URL, body, outside); code != http.StatusOK || !strings.Contains(out, "42") {
		t.Fatalf("a call through the gateway: %d %s", code, out)
	}
	release, ok := g.EnterNode() // someone else's call is at the node
	if !ok {
		t.Fatal("couldn't take the free slot")
	}
	if code, out := rawPost(t, gw.URL, body, outside); code != http.StatusServiceUnavailable {
		t.Fatalf("a call while the node is busy: %d %s", code, out)
	}
	if code, out := rawPost(t, gw.URL, body, nil); code != http.StatusOK {
		t.Fatalf("the server's own programs should go straight through: %d %s", code, out)
	}
	release()
	if code, out := rawPost(t, gw.URL, body, outside); code != http.StatusOK {
		t.Fatalf("a call once the node is free: %d %s", code, out)
	}
}
