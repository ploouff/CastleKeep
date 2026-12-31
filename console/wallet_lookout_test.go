//go:build !js

package main

// The look-out for a closed wallet's vaults (wallet/lookout.go): the questions,
// asked by the extension's own code (web/extension-button.js) of real nodes,
// and what the wallet tells its user. In the browser: TestExtensionGuards
// (app_extension_test.go).

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
)

// begunAt asks as the extension does: has an exit begun? punishAt has it
// answer an old balance.
func begunAt(t *testing.T, list []wallet.Probe) []bool  { return extensionDoes(t, "begun", list) }
func punishAt(t *testing.T, list []wallet.Probe) []bool { return extensionDoes(t, "punish", list) }

func extensionDoes(t *testing.T, what string, list []wallet.Probe) (yes []bool) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node isn't installed")
	}
	js, err := os.ReadFile("web/extension-button.js")
	if err != nil {
		t.Fatal(err)
	}
	_, code, ok := strings.Cut(strings.ReplaceAll(string(js), "\r\n", "\n"), "\nconst node = ")
	code, _, ok2 := strings.Cut(code, "\nasync function guard() {")
	if !ok || !ok2 {
		t.Fatal("the extension asks no questions")
	}
	ask, _ := json.Marshal(list)
	cmd := exec.Command(node, "-e", "const node = "+code+"\n(async () => { const out = []; for (const p of "+string(ask)+") out.push(await "+what+"(p)); console.log(JSON.stringify(out)); })()")
	cmd.Stderr = testLog{t}
	b, err := cmd.Output()
	if err == nil {
		err = json.Unmarshal(b, &yes)
	}
	if err != nil || len(yes) != len(list) {
		t.Fatalf("%v: %s", err, b)
	}
	return yes
}

func lastNotice(w *wallet.Wallet) string {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if len(w.NoticeList) == 0 {
		return ""
	}
	return w.NoticeList[len(w.NoticeList)-1].Text
}

func TestLookoutBitcoin(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		s := newSplitKind(t, "btc", hidden)
		gate := httptest.NewServer(nodes.RPCGateway(s.eng.RPCAddr, nil)) // (as in the browser: the nodes ask for a password)
		t.Cleanup(gate.Close)
		look := func() []wallet.Probe {
			l := s.w.Lookout()
			for i := range l {
				l[i].URL = gate.URL
			}
			return l
		}
		if l := look(); len(l) != 0 {
			t.Fatalf("with no vault it asks %+v", l)
		}
		s.open()
		s.ok(s.w.Order("btc", "sell", 50_000_000))
		s.ok(s.w.Capacity("btc", 20_000_000))
		s.mine(2)
		l := look()
		if len(l) != 2 || l[0].Going || !strings.HasPrefix(l[0].Key, "btc/") || l[0].Key != l[1].Key {
			t.Fatalf("for a vault with buying capacity it asks %+v", l)
		}
		if b, _ := json.Marshal(l); strings.Contains(string(b), "sats") || strings.Contains(string(b), s.w.Account) {
			t.Fatalf("the questions say more than they have to: %s", b)
		}
		if yes := begunAt(t, l); yes[0] || yes[1] {
			t.Fatalf("an exit nobody asked for: %v", yes)
		}
		// The exchange starts the exit, with an old balance after it.
		v := s.vault()
		s.ok(s.w.Chains["btc"].C.Send(v.Def.SignedExit(v.Gen())))
		if yes := begunAt(t, l); yes[0] || !yes[1] {
			t.Fatalf("an exit that waits for its block: %v", yes)
		}
		s.ok(s.eng.Mine(1))
		if yes := begunAt(t, l); yes[0] || !yes[1] {
			t.Fatalf("an exit in a block: %v", yes)
		}
		s.w.Tick()
		if n := lastNotice(s.w); n != "Your Bitcoin vault is being closed: there's an exit request that this wallet didn't send. Your wallet makes sure that your newest balance counts." {
			t.Fatalf("the wallet says %q", n)
		}
		if l := look(); len(l) != 1 || !l[0].Going || l[0].Ask != "" {
			t.Fatalf("once the vault is being closed it asks %+v", l)
		}
		s.w.Tick()
		if n := len(s.w.Notices(0).Notices); n != 1 {
			t.Fatalf("it said so %d times", n)
		}
		for i := 0; i < 160 && len(look()) > 0; i++ {
			s.mine(1)
		}
		if l, n := look(), lastNotice(s.w); len(l) != 0 || !strings.HasPrefix(n, "Your Bitcoin vault is closed, and your share is ") {
			t.Fatalf("after the exit it asks %+v and says %q", l, n)
		}
	}
}

// TestLookoutPunishes: the wallet has a PIN and is closed, and the exchange
// closes the vault with an old balance.
func TestLookoutPunishes(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		s := newSplitKind(t, "btc", hidden)
		gate := httptest.NewServer(nodes.RPCGateway(s.eng.RPCAddr, nil))
		t.Cleanup(gate.Close)
		s.w.SaveTo(filepath.Join(t.TempDir(), "wallet-tiny.json"))
		s.open()
		for i := 0; i < 25; i++ { // (more than it asks about at once)
			s.ok(s.w.Order("btc", "sell", 1_000_000))
		}
		s.ok(s.w.Order("btc", "buy", 25_000_000))
		if l := s.w.Lookout(); len(l) != 1 || l[0].Old != nil {
			t.Fatalf("without a PIN it leaves %d signed payments", len(l[0].Old))
		}
		s.ok(s.w.SetPin("", "river-stone-4488"))
		l := s.w.Lookout()
		if len(l) != 1 || len(l[0].Old) != 25 { // (the first balance has nothing in it for the exchange)
			t.Fatalf("with a PIN it leaves %d signed payments", len(l[0].Old))
		}
		l[0].URL = gate.URL
		if punishAt(t, l)[0] {
			t.Fatal("it punished nobody for nothing")
		}
		s.ok(s.w.Admin("btc", "malicious", 0))
		s.ok(s.w.Exit("btc"))
		s.ok(s.eng.Mine(1))
		if punishAt(t, l)[0] {
			t.Fatal("it punished an exit")
		}
		s.x.Tick() // publishes the old balance that gives it the most
		if v := s.x.Vaults[s.vault().ID]; v.Published == nil || v.Published.Index != 25 {
			t.Fatal("expected the exchange to publish balance #25")
		}
		if first, second := punishAt(t, l)[0], punishAt(t, l)[0]; !first || second {
			t.Fatalf("it should punish that, once: %v, then %v", first, second)
		}
		s.ok(s.eng.Mine(1))
		s.w.Tick() // it's opened again
		if v := s.vault(); v.SweepKind != "penalty" {
			t.Fatalf("sweep %q, want penalty", v.SweepKind)
		}
		if n := lastNotice(s.w); !strings.HasPrefix(n, "The exchange closed your Bitcoin vault with an old balance.") {
			t.Fatalf("the wallet says %q", n)
		}
		s.mine(int(s.vault().Def.D2))
		s.balance("whole vault back", -4*nodes.TxFee, 1500)
	}
}

func TestLookoutEVM(t *testing.T) {
	for _, c := range []struct {
		chain, name string
		pq          bool
	}{{"eth", "Ethereum", false}, {"eth", "Ethereum", true}, {basics.SolID, "Solana", false}} {
		s := newSplitEth(t, c.chain)
		s.pq = c.pq
		s.open()
		s.ok(s.w.Order(c.chain, "sell", 10_000_000))
		l := s.w.Lookout()
		if len(l) != 1 || l[0].Going || l[0].Name != c.name {
			t.Fatalf("%s: it asks %+v", c.chain, l)
		}
		if begunAt(t, l)[0] {
			t.Fatalf("%s: an exit nobody asked for", c.chain)
		}
		we, xe := s.w.EVM[c.chain], s.x.EVM[c.chain]
		theirs := func(data string) {
			t.Helper()
			_, err := xe.Cv(s.x.EVM[c.chain].Vaults[we.Vault.Key()]).Send(xe.Addr, nil, data, &talk.TxInfo{}, "", "")
			s.ok(err)
			s.ok(s.ee.MineEth(1, 0))
		}
		if c.pq { // (from an older copy of the wallet, say)
			s.ok(s.w.Exit(c.chain))
			we.Vault.ExitTx = ""
		} else {
			theirs(xe.C.ExitCall(xe.Addr, we.Vault.ID))
		}
		s.ok(s.ee.MineEth(1, 0))
		if !begunAt(t, l)[0] {
			t.Fatalf("%s: it doesn't see that an exit began", c.chain)
		}
		s.w.Tick()
		if n, want := lastNotice(s.w), "Your "+c.name+" vault is being closed: "; !strings.HasPrefix(n, want) {
			t.Fatalf("%s: the wallet says %q", c.chain, n)
		}
		if l := s.w.Lookout(); len(l) != 1 || !l[0].Going {
			t.Fatalf("%s: once the vault is being closed it asks %+v", c.chain, l)
		}
		s.skipDay()
		theirs(we.Cv(we.Vault).FinalizeCall(we.Vault.ID)) // (anyone may)
		s.w.Tick()
		if l, n := s.w.Lookout(), lastNotice(s.w); len(l) != 0 || n != "Your "+c.name+" vault is closed, and your share is in your wallet." {
			t.Fatalf("%s: after the exit it asks %+v and says %q", c.chain, l, n)
		}
	}
}
