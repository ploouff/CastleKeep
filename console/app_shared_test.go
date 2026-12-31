//go:build !js

package main

// Shared mode (exchange/shared.go): the exchange checks every wallet's signature
// and keeps wallets out of each other's vaults; the chains program's gateway
// passes on only the node calls the programs need. Test networks only.

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/demo"
	"castlekeep-console/door"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
	"castlekeep-console/watchtower"

	"github.com/btcsuite/btcd/btcec/v2/schnorr"
)

// rawPost sends body to the exchange with exactly these headers.
func rawPost(t *testing.T, url string, body []byte, hdr map[string]string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func expectRefused(t *testing.T, err error, contains string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), contains) {
		t.Fatalf("expected a refusal containing %q, got %v", contains, err)
	}
	t.Logf("refused as expected: %v", err)
}

func TestSharedExchange(t *testing.T) {
	s := newSplit(t, "btc")
	tok := s.x.Shared()
	// The wallet signs everything, so normal use carries on.
	s.open()
	s.ok(s.w.Order("btc", "sell", 10_000_000))
	v := s.vault()

	t.Run("UnsignedRefused", func(t *testing.T) {
		expectRefused(t, door.Call(s.w.Base, "/v1/cashbalance", talk.CashReq{Account: s.w.Account}, &talk.CashResp{}), "must sign every request")
	})

	// Mallory has her own wallet on the same exchange.
	mallory, err := wallet.NewWallet(s.w.Base, nil, nil)
	s.ok(err)
	mallory.SetName("mallory")
	s.ok(mallory.Call("/v1/cashbalance", talk.CashReq{Account: mallory.Account}, &talk.CashResp{}))

	t.Run("OthersVaultsAndCashRefused", func(t *testing.T) {
		_, uh := rules.NewSecret()
		expectRefused(t, mallory.Call("/v1/order", talk.OrderReq{VaultID: v.ID, Side: "buy", Sats: 1000, UHash: uh, Fee: 0}, &talk.StateOffer{}), "isn't yours")
		expectRefused(t, mallory.Call("/v1/settle", talk.SettleReq{VaultID: v.ID}, &talk.SettleResp{}), "isn't yours")
		expectRefused(t, mallory.Call("/v1/cashbalance", talk.CashReq{Account: s.w.Account}, &talk.CashResp{}), "isn't yours")
		expectRefused(t, mallory.Call("/v1/cash", talk.CashReq{Account: s.w.Account}, &talk.CashResp{}), "isn't yours")
		expectRefused(t, mallory.Call("/v1/fills/next", talk.FillReq{Account: s.w.Account, Chain: "btc"}, &talk.FillOffer{}), "isn't yours")
		expectRefused(t, mallory.Call("/v1/book/place", talk.PlaceReq{Account: mallory.Account, Chain: "btc", VaultID: v.ID, Side: "sell", Price: basics.Dollars(1), Sats: 1000, PriceUnit: basics.PerDollar, Proto: talk.CentProto}, &talk.PlaceResp{}), "isn't yours")
	})

	t.Run("BorrowedAccountRefused", func(t *testing.T) {
		// Alice's account name, Mallory's key.
		err := door.CallHeaders("the exchange", door.HttpClient, s.w.Base, "/v1/cashbalance", talk.CashReq{Account: s.w.Account}, &talk.CashResp{},
			door.SignedHeaders(s.w.Account, mallory.AcctKey))
		expectRefused(t, err, "belongs to another wallet")
	})

	t.Run("ReplayOldAndAlteredRefused", func(t *testing.T) {
		body, _ := json.Marshal(talk.CashReq{Account: s.w.Account})
		h := door.SignedHeaders(s.w.Account, s.w.AcctKey)("/v1/cashbalance", body)
		if code, out := rawPost(t, s.w.Base+"/v1/cashbalance", body, h); code != http.StatusOK {
			t.Fatalf("a good request was refused: %d %s", code, out)
		}
		if code, out := rawPost(t, s.w.Base+"/v1/cashbalance", body, h); code == http.StatusOK || !strings.Contains(out, "already used") {
			t.Fatalf("a replayed request: %d %s", code, out)
		}
		// Signed for one body, sent with another.
		other, _ := json.Marshal(talk.CashReq{Account: s.w.Account + " "})
		h = door.SignedHeaders(s.w.Account, s.w.AcctKey)("/v1/cashbalance", body)
		if code, out := rawPost(t, s.w.Base+"/v1/cashbalance", other, h); code == http.StatusOK || !strings.Contains(out, "doesn't check out") {
			t.Fatalf("an altered request: %d %s", code, out)
		}
		// A correct signature from an hour ago.
		ts := strconv.FormatInt(time.Now().Unix()-3600, 10)
		sig, _ := schnorr.Sign(s.w.AcctKey, door.RequestDigest("/v1/cashbalance", ts, "n1", body))
		h = map[string]string{door.HdrAccount: s.w.Account, door.HdrKey: hex.EncodeToString(basics.Xonly(s.w.AcctKey)), door.HdrTime: ts, door.HdrNonce: "n1", door.HdrSig: hex.EncodeToString(sig.Serialize())}
		if code, out := rawPost(t, s.w.Base+"/v1/cashbalance", body, h); code == http.StatusOK || !strings.Contains(out, "5 minutes") {
			t.Fatalf("an old request: %d %s", code, out)
		}
	})

	t.Run("OperatorOnly", func(t *testing.T) {
		expectRefused(t, s.w.Admin("btc", "offline", 0), "Only the operator")
		expectRefused(t, door.Call(s.w.Base, "/v1/state", talk.Empty{}, &exchange.XStateResp{}), "Only the operator")
		admin := func(string, []byte) map[string]string { return map[string]string{door.HdrAdmin: tok} }
		s.ok(door.CallHeaders("the exchange", door.HttpClient, s.w.Base, "/v1/admin", talk.AdminReq{Chain: "btc", Mode: "honest"}, nil, admin))
		s.ok(door.CallHeaders("the exchange", door.HttpClient, s.w.Base, "/v1/state", talk.Empty{}, &exchange.XStateResp{}, admin))
		wrong := func(string, []byte) map[string]string { return map[string]string{door.HdrAdmin: tok + "x"} }
		expectRefused(t, door.CallHeaders("the exchange", door.HttpClient, s.w.Base, "/v1/state", talk.Empty{}, &exchange.XStateResp{}, wrong), "Only the operator")
	})

	t.Run("KeptAcrossRestarts", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "exchange.json")
		s.x.SaveTo(file)
		x2, err := exchange.NewExchange(nil, nil)
		s.ok(err)
		_, err = x2.Load(file)
		s.ok(err)
		if x2.Shared() != tok || x2.AcctKeys[s.w.Account] != hex.EncodeToString(basics.Xonly(s.w.AcctKey)) {
			t.Fatal("the admin token or the account keys weren't kept")
		}
		wfile := filepath.Join(t.TempDir(), "wallet.json")
		s.w.SaveTo(wfile)
		w2, err := wallet.NewWallet(s.w.Base, nil, nil)
		s.ok(err)
		_, err = w2.Load(wfile)
		s.ok(err)
		s.ok(w2.Call("/v1/cashbalance", talk.CashReq{Account: s.w.Account}, &talk.CashResp{})) // same key, so the exchange still knows it
	})

	// Alice carries on as normal.
	s.ok(s.w.Settle("btc"))
	s.mine(1)
	s.balance("settled on a shared exchange", -10_000_000-2*nodes.TxFee, 1500)
}

// On a shared exchange an EVM vault is only registered for the account its
// owner signed for, so nobody can take its number first.
func TestSharedEVMClaim(t *testing.T) {
	s := newSplitEth(t, "eth")
	s.x.Shared()
	s.ok(s.w.EthOpen("eth", oneCoin, false))
	s.ok(s.ee.MineEth(1, 0)) // the deposit is on the chain; Alice's wallet hasn't registered it yet
	id := s.w.EVM["eth"].Vault.ID.String()
	mallory, err := wallet.NewWallet(s.w.Base, nil, nil)
	s.ok(err)
	mallory.SetName("mallory")
	mk := mallory.AttachEVM("eth", s.ee.Endpoint())
	_ = mk
	mc := mallory.EVM["eth"]
	off := &talk.EthStateOffer{}
	expectRefused(t, mallory.Call("/v1/eth/open", talk.EthOpenReq{Account: mallory.Account, VaultID: id, Chain: "eth"}, off), "isn't yours")
	claim := nodes.SignDigest(mc.Key, nodes.ClaimDigest(mc.C.ChainID, mc.C.Contract, id, mallory.Account))
	expectRefused(t, mallory.Call("/v1/eth/open", talk.EthOpenReq{Account: mallory.Account, VaultID: id, Chain: "eth", Claim: claim}, off), "isn't yours")
	// Alice's own wallet registers it and trades.
	s.mine(1)
	if _, _, n, _ := s.w.EthVault("eth"); n != 1 {
		t.Fatalf("Alice's vault wasn't registered (%d states)", n)
	}
	s.ok(s.w.Order("eth", "sell", 10_000_000))
}

// The gateway passes on only the node calls the programs use, and a wallet
// can do everything through it, as a friend's wallet would over the internet.
func TestSharedGateway(t *testing.T) {
	e := engine(t, "btc").(*demo.UTXOEngine)
	m := http.NewServeMux()
	m.Handle("/rpc/btc", nodes.RPCGateway(e.RPCAddr, nil))
	m.Handle("/faucet", door.LocalOnly(true, door.Handle(func(talk.Empty) (talk.Empty, error) { return talk.Empty{}, nil })))
	gw := httptest.NewServer(m)
	t.Cleanup(gw.Close)
	url := nodes.GatewayURL(gw.URL, nodes.ChainStatus{ID: "btc", RPC: e.RPCAddr(), Gateway: "/rpc/btc", Shared: true})
	if url != gw.URL+"/rpc/btc" {
		t.Fatalf("gateway address %q", url)
	}
	if nodes.GatewayURL(gw.URL, nodes.ChainStatus{ID: "btc", RPC: "127.0.0.1:1", Gateway: "/rpc/btc"}) != "127.0.0.1:1" {
		t.Fatal("a chains program that isn't shared should be reached directly")
	}

	t.Run("OnlyAllowedCalls", func(t *testing.T) {
		for _, method := range []string{"stop", "generatetoaddress", "getnewaddress", "addnode", "setgenerate"} {
			body := []byte(`{"jsonrpc":"1.0","id":1,"method":"` + method + `","params":[]}`)
			if code, out := rawPost(t, url, body, nil); code != http.StatusForbidden {
				t.Fatalf("%s went through the gateway: %d %s", method, code, out)
			}
		}
		for _, body := range []string{`[{"method":"getblockcount"},{"method":"stop"}]`, `[{"method":"generate","params":[1]}]`} { // (chain_btc_keep_test.go has more)
			if code, out := rawPost(t, url, []byte(body), nil); code != http.StatusForbidden {
				t.Fatalf("%s went through: %d %s", body, code, out)
			}
		}
		if code, out := rawPost(t, url, []byte(`[{"method":"getblockcount","id":3},{"method":"getrawmempool","params":[false],"id":4}]`), nil); code != http.StatusOK || !strings.Contains(out, `"id":4`) {
			t.Fatalf("two questions in one request: %d %s", code, out)
		}
		if code, out := rawPost(t, gw.URL+"/faucet", []byte(`{}`), map[string]string{"X-Forwarded-For": "203.0.113.9"}); code != http.StatusForbidden {
			t.Fatalf("the faucet answered a request from outside: %d %s", code, out)
		}
		if code, out := rawPost(t, gw.URL+"/faucet", []byte(`{}`), nil); code != http.StatusOK {
			t.Fatalf("the faucet refused a program on the same computer: %d %s", code, out)
		}
	})

	t.Run("RemoteWalletTradesThroughIt", func(t *testing.T) {
		cfgs := map[string]nodes.UTXOConfig{"btc": e.Cfg}
		x, err := exchange.NewExchange(cfgs, map[string]string{"btc": e.RPCAddr()})
		s := &splitEnv{t: t, chain: "btc", eng: e, x: x}
		s.ok(err)
		x.Shared()
		srv := httptest.NewServer(x.Handler())
		t.Cleanup(srv.Close)
		// The friend's wallet reaches the chain only through the gateway.
		w, err := wallet.NewWallet(srv.URL, cfgs, map[string]string{"btc": url})
		s.ok(err)
		s.w = w
		if h := w.Chains["btc"].C.Height(); h != e.Height() {
			t.Fatalf("height through the gateway %d, node %d", h, e.Height())
		}
		op, err := e.Faucet(x.WalletScript("btc"), 10*basics.Unit)
		s.ok(err)
		x.AddCoins("btc", op, 10*basics.Unit)
		op, err = e.Faucet(w.WalletScript("btc"), 2*basics.Unit)
		s.ok(err)
		w.AddCoins("btc", op, 2*basics.Unit)
		s.mine(1)
		s.start = w.Balance("btc")
		s.open()
		s.ok(w.Order("btc", "sell", 30_000_000))
		s.ok(w.Settle("btc"))
		s.mine(1)
		s.balance("traded and settled through the gateway", -30_000_000-2*nodes.TxFee, 1500)
	})
}

// A shared watchtower's page lists every wallet it watches, so it needs the
// admin token; wallets still sign up and get their own status with theirs.
func TestSharedTowerPage(t *testing.T) {
	tw, err := watchtower.NewTower(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	tok := tw.Shared()
	srv := httptest.NewServer(tw.Handler())
	t.Cleanup(srv.Close)
	expectRefused(t, door.CallAs("the watchtower", door.TowerClient, srv.URL, "/v1/tower/view", talk.Empty{}, &watchtower.TowerView{}), "Only the operator")
	admin := func(string, []byte) map[string]string { return map[string]string{door.HdrAdmin: tok} }
	if err := door.CallHeaders("the watchtower", door.TowerClient, srv.URL, "/v1/tower/view", talk.Empty{}, &watchtower.TowerView{}, admin); err != nil {
		t.Fatal(err)
	}
	wtok := strings.Repeat("ab", 16)
	if err := door.CallAs("the watchtower", door.TowerClient, srv.URL, "/v1/tower/update", talk.TowerUpdate{Wallet: "alice-1", Token: wtok}, &talk.TowerStatus{}); err != nil {
		t.Fatal(err)
	}
	if err := door.CallAs("the watchtower", door.TowerClient, srv.URL, "/v1/tower/status", talk.TowerAuth{Wallet: "alice-1", Token: wtok}, &talk.TowerStatus{}); err != nil {
		t.Fatal(err)
	}
}
