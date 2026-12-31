//go:build !js

package main

// Starter coins (exchange/starter.go): a new wallet can get a little test coin
// from the exchange's wallet, once on each network, within the limits. The
// exchange only offers them on public test networks; these tests switch that
// off (StarterLocal) to use the private test chains. Test networks only.

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/btcec/v2"
)

func i64(n int64) *int64 { return &n }
func intp(n int) *int    { return &n }

func TestStarterCoins(t *testing.T) {
	s := newSplit(t, "btc")
	x, w := s.x, s.w
	script := func() []byte { k, _ := btcec.NewPrivateKey(); return rules.WalletScript(k) }

	t.Run("OnlyOnPublicNetworks", func(t *testing.T) {
		_, err := x.StarterSet(exchange.StarterSetReq{Chain: "btc", Sats: i64(100_000)})
		expectRefused(t, err, "only for public test networks")
		_, err = w.Starter("btc")
		expectRefused(t, err, "only for public test networks")
		if v := w.StarterView("btc", false); v != nil {
			t.Fatalf("the page offers starter coins on a private chain: %+v", v)
		}
	})

	nodes.StarterLocal = true
	defer func() { nodes.StarterLocal = false }()
	tok := x.Shared()
	admin := func(string, []byte) map[string]string { return map[string]string{door.HdrAdmin: tok} }
	set := func(r exchange.StarterSetReq) error {
		return door.CallHeaders("the exchange", door.HttpClient, w.Base, "/v1/admin/starter", r, nil, admin)
	}

	t.Run("OffByDefault", func(t *testing.T) {
		if v := w.StarterView("btc", true); v != nil {
			t.Fatalf("starter coins are offered before the operator turned them on: %+v", v)
		}
		_, err := w.Starter("btc")
		expectRefused(t, err, "doesn't give starter coins")
	})

	t.Run("OperatorOnly", func(t *testing.T) {
		expectRefused(t, door.Call(w.Base, "/v1/admin/starter", exchange.StarterSetReq{Chain: "btc", Sats: i64(100_000)}, nil), "Only the operator")
		expectRefused(t, set(exchange.StarterSetReq{Chain: "btc", Sats: i64(2 * basics.Unit)}), "Set between")
		expectRefused(t, set(exchange.StarterSetReq{PerDay: intp(0)}), "Set between")
		s.ok(set(exchange.StarterSetReq{Chain: "btc", Sats: i64(100_000)}))
		var st exchange.XStateResp
		s.ok(door.CallHeaders("the exchange", door.HttpClient, w.Base, "/v1/state", talk.Empty{}, &st, admin))
		if st.Starter == nil || len(st.Starter.Chains) != 1 || st.Starter.Chains[0].Sats != 100_000 || st.Starter.PerDay != exchange.StarterPerDayDef {
			t.Fatalf("the admin page's view: %+v", st.Starter)
		}
	})

	t.Run("CoinsArrive", func(t *testing.T) {
		if v := w.StarterView("btc", true); v == nil || v.Sats != 100_000 || v.Got || v.Note != "" {
			t.Fatalf("the page's view before: %+v", v)
		}
		before := w.Balance("btc")
		got, err := w.Starter("btc")
		s.ok(err)
		if got != 100_000 || w.Balance("btc")-before != 100_000 {
			t.Fatalf("got %d; the wallet went up by %d", got, w.Balance("btc")-before)
		}
		s.mine(1)
		if w.Balance("btc")-before != 100_000 {
			t.Fatalf("after a block the wallet is up by %d", w.Balance("btc")-before)
		}
		if v := w.StarterView("btc", true); v == nil || !v.Got {
			t.Fatalf("the page's view after: %+v", v)
		}
	})

	t.Run("OncePerWallet", func(t *testing.T) {
		_, err := w.Starter("btc")
		expectRefused(t, err, "already had its starter coins")
	})

	t.Run("PerConnection", func(t *testing.T) {
		const addr = "203.0.113.5"
		for i := 0; i < exchange.StarterPerAddress; i++ {
			_, err := x.StarterGive(talk.StarterReq{Account: "friend" + string(rune('a'+i)), Chain: "btc", Script: script()}, addr)
			s.ok(err)
		}
		_, err := x.StarterGive(talk.StarterReq{Account: "friendz", Chain: "btc", Script: script()}, addr)
		expectRefused(t, err, "from your internet connection today")
		// Another connection is fine, and only a hash of the address is kept.
		_, err = x.StarterGive(talk.StarterReq{Account: "friendz", Chain: "btc", Script: script()}, "198.51.100.7")
		s.ok(err)
		for _, g := range x.Starter.Given {
			if g.Addr == addr || g.Addr == "198.51.100.7" {
				t.Fatal("an internet address was saved as it is")
			}
		}
		// Not in the file at all, and tomorrow nowhere.
		if b, _ := json.Marshal(x.StarterRecord()); strings.Contains(string(b), exchange.AddrHash(addr)) {
			t.Fatal("the scrambled address is in the file")
		}
		x.StarterTrim("tomorrow")
		for _, g := range x.Starter.Given {
			if g.Addr != "" {
				t.Fatal("the scrambled address is still there the day after")
			}
		}
	})

	t.Run("BadAddressRefused", func(t *testing.T) {
		_, err := x.StarterGive(talk.StarterReq{Account: "friendy", Chain: "btc", Script: []byte{0x6a, 0x01, 0x00}}, "")
		expectRefused(t, err, "isn't an address")
	})

	t.Run("PerDay", func(t *testing.T) {
		n := x.StarterToday("btc")
		s.ok(set(exchange.StarterSetReq{PerDay: intp(n + 1)}))
		_, err := x.StarterGive(talk.StarterReq{Account: "friendx", Chain: "btc", Script: script()}, "")
		s.ok(err)
		_, err = x.StarterGive(talk.StarterReq{Account: "friendw", Chain: "btc", Script: script()}, "")
		expectRefused(t, err, "all been given out")
		if r, _ := x.StarterInfo(talk.StarterInfoReq{Account: "friendw", Chain: "btc"}); r.Note == "" {
			t.Fatal("the page isn't told today's are gone")
		}
	})

	t.Run("KeptAcrossRestarts", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "exchange.json")
		x.SaveTo(file)
		x2, err := exchange.NewExchange(map[string]nodes.UTXOConfig{"btc": s.eng.Cfg}, map[string]string{"btc": s.eng.RPCAddr()})
		s.ok(err)
		_, err = x2.Load(file)
		s.ok(err)
		if x2.Starter.Sats["btc"] != 100_000 || x2.Starter.PerDay != x.Starter.PerDay || len(x2.Starter.Given) != len(x.Starter.Given) {
			t.Fatalf("the setting or the record wasn't kept: %+v", x2.Starter)
		}
		r, _ := x2.StarterInfo(talk.StarterInfoReq{Account: w.Account, Chain: "btc"})
		if !r.Got {
			t.Fatal("after a restart the wallet could get its starter coins again")
		}
		_, err = x2.StarterGive(talk.StarterReq{Account: "friendv", Chain: "btc", Script: script()}, "")
		expectRefused(t, err, "all been given out")
	})
}

func TestStarterCoinsEVM(t *testing.T) {
	nodes.StarterLocal = true
	defer func() { nodes.StarterLocal = false }()
	s := newSplitEth(t, "eth")
	x, w := s.x, s.w
	_, err := w.Starter("eth")
	expectRefused(t, err, "doesn't give starter coins")
	s.ok(func() error {
		_, err := x.StarterSet(exchange.StarterSetReq{Chain: "eth", Sats: i64(1_000_000)})
		return err
	}())
	if v := w.StarterView("eth", true); v == nil || v.Sats != 1_000_000 {
		t.Fatalf("the page's view: %+v", v)
	}
	got, err := w.Starter("eth")
	s.ok(err)
	s.mine(1)
	if got != 1_000_000 || w.EthBalance("eth")-s.start != 1_000_000 {
		t.Fatalf("got %d; the wallet went up by %d", got, w.EthBalance("eth")-s.start)
	}
	_, err = w.Starter("eth")
	expectRefused(t, err, "already had its starter coins")
	_, err = x.StarterGive(talk.StarterReq{Account: "friend", Chain: "eth", Addr: "not an address"}, "")
	expectRefused(t, err, "isn't an address")
	_, err = x.StarterGive(talk.StarterReq{Account: "friend", Chain: "eth", Addr: s.ee.Endpoint().Contract}, "")
	expectRefused(t, err, "not to a contract's")
	// The exchange keeps back enough for its own gas: with exactly the
	// starter amount left, it refuses.
	s.ok(func() error {
		_, err := x.StarterSet(exchange.StarterSetReq{Chain: "eth", Sats: i64(basics.Unit)})
		return err
	}())
	s.ee.Mu.Lock()
	_, err = s.ee.Call(s.ee.Client+"_setBalance", x.EVM["eth"].Addr, "0x"+nodes.ToWei(basics.Unit).Text(16))
	s.ee.Mu.Unlock()
	s.ok(err)
	_, err = x.StarterGive(talk.StarterReq{Account: "late", Chain: "eth", Addr: w.EVM["eth"].Addr}, "")
	expectRefused(t, err, "doesn't hold enough")
}
