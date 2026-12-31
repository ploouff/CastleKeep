//go:build !js

package main

// The browser wallet (app_browser_js.go, app_web.go), run in Node the way a
// browser runs it: built for the browser, loaded with Go's own wasm_exec.js,
// its files kept in a stand-in for the browser's localStorage. It trades on
// a local test chain through a shared exchange and the chains gateway, all
// at one address as on a server, then opens again from what it saved.
// Skipped if Node isn't installed. Test networks only.

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/demo"
	"castlekeep-console/door"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"
	"castlekeep-console/watchtower"
)

// nodeRunner drives the browser wallet: node run.js <dir> <origin> <storage file> <phase> [extra].
const nodeRunner = `
"use strict";
const fs = require("fs"), path = require("path");
const [dir, origin, storeFile, phase, extra] = process.argv.slice(2);
// Go's HTTP client uses the browser's fetch, except when it thinks it runs in
// Node (process.argv0 starts with "node"): give the wallet a process that doesn't.
const realProcess = process;
Object.defineProperty(globalThis, "process", {value: Object.create(realProcess, {argv0: {value: "browser-test"}}), configurable: true, writable: true});
const store = fs.existsSync(storeFile) ? JSON.parse(fs.readFileSync(storeFile, "utf8")) : {};
const keep = () => fs.writeFileSync(storeFile, JSON.stringify(store));
globalThis.localStorage = {
  get length() { return Object.keys(store).length; },
  key(i) { const k = Object.keys(store)[i]; return k === undefined ? null : k; },
  getItem(k) { return Object.prototype.hasOwnProperty.call(store, k) ? store[k] : null; },
  setItem(k, v) { store[k] = String(v); keep(); },
  removeItem(k) { delete store[k]; keep(); },
};
require(path.join(dir, "wasm_exec.js"));
const loaded = new Promise(r => { globalThis.castlekeepLoaded = r; });
const go = new Go();
WebAssembly.instantiate(fs.readFileSync(path.join(dir, "castlekeep.wasm")), go.importObject).then(r => go.run(r.instance));
const W = () => globalThis.castlekeepWallet;
async function api(method, url, body) {
  const r = await W().api(method, url, body ? JSON.stringify(body) : "");
  if (r.status !== 200) throw new Error(url + " answered " + r.status + ": " + r.body);
  return JSON.parse(r.body);
}
async function act(body) {
  const r = await api("POST", "/api/action", Object.assign({chain: "btc"}, body));
  if (r.error) throw new Error(body.action + ": " + r.error);
  return r;
}
const state = () => api("GET", "/api/state?chain=btc");
const PASS = "a long sign-up password", PASS2 = "a different long password", PASS3 = "a third long password";
const synced = async () => { // the newest copy is on the server
  for (let i = 0; i < 100; i++) {
    const u = (await api("GET", "/api/user")).user;
    if (u.Last && !u.Waiting && !u.Err) return u;
    await new Promise(r => setTimeout(r, 200));
  }
  throw new Error("the wallet's copy didn't reach the server");
};
// Accounts (wallet/accounts.go): browser A signs up and trades, browser B
// signs in (A is signed out), A finds out, browser C uses the recovery code.
async function accounts(out) {
  const p = t => console.error("progress: " + t);
  if (phase === "acct-up") {
    out.free = await W().accountFree("Sara", origin);
    try { await W().signUp("Sara", "short", origin, "Test A", p); } catch (e) { out.short = e.message; }
    const r = await W().signUp("Sara", PASS, origin, "Test A", p);
    out.up = r.name; out.code = r.code;
    out.freeAfter = await W().accountFree("sara", origin);
    for (let i = 0; i < 50 && !(await state()).walletSats; i++) await new Promise(r => setTimeout(r, 200));
    await act({action: "lock", sats: 30000000});
    await act({action: "mine", n: 1});
    await act({action: "order", side: "sell", sats: 5000000});
    const s = await state();
    out.states = s.vault ? s.vault.states.length : 0;
    out.walletAfter = s.walletSats;
    out.user = (await synced()).User;
    out.accounts = await W().accounts();
    out.wallets = await W().wallets();
  } else if (phase === "acct-in") {
    try { await W().signIn("sara", PASS + "?", origin, "Test B", p); } catch (e) { out.wrong = e.message; }
    const r = await W().signIn("sara", PASS, origin, "Test B", p);
    out.in = r.name; out.elsewhere = r.elsewhere;
    const s = await state();
    out.states = s.vault ? s.vault.states.length : 0;
    out.walletAfter = s.walletSats;
    const c = await api("POST", "/api/user", {op: "password", password: PASS, new: PASS2});
    out.changeError = c.error || "";
  } else if (phase === "acct-a") {
    try { await W().resume("Sara", origin, p); out.resumed = true; } catch (e) { out.resumeErr = e.message; }
  } else if (phase === "acct-make") {
    // The wallet "tom", kept only in this browser with a backup on the server, becomes an account.
    await W().start("tom", origin, p);
    const before = await state();
    const r = await W().makeAccount("Tom-Acct", PASS, origin, "Test M");
    out.made = r.name; out.code = r.code;
    out.wallets = await W().wallets();
    out.accounts = await W().accounts();
    out.user = (await synced()).User;
    const s = await state();
    out.same = s.walletSats === before.walletSats && (s.vault && s.vault.status) === (before.vault && before.vault.status);
    out.walletSats = s.walletSats;
    try { await W().restoreServer("tom", "correct horse battery staple", origin, false); out.oldBackup = "still there"; } catch (e) { out.oldBackup = e.message; }
  } else if (phase === "acct-make-again") {
    await W().resume("tom-acct", origin, p);
    out.user = (await api("GET", "/api/user")).user.User;
    out.walletSats = (await state()).walletSats;
  } else if (phase === "acct-pin") {
    // The PIN lock: set, locked and unlocked while running.
    await W().resume("tom-acct", origin, p);
    try { await W().pin("lock"); } catch (e) { out.noPin = e.message; }
    await W().pin("set", "", "kitchen7");
    out.on = (await W().pin("state")).on;
    const raw = store["castlekeep:accounts/wallet-tom-acct.json"];
    out.sealed = raw.includes('"sealed"') && !raw.includes("AcctKey");
    out.accounts = await W().accounts();
    await W().pin("lock");
    for (const [k, f] of Object.entries({api: () => state(), backup: () => W().backup(), signOut: () => W().signOut(), remove: () => W().deleteAccount(PASS, "", true),
      set: () => W().pin("off", ""), restore: () => W().restore("{}", true)})) {
      try { await f(); out["locked-" + k] = "went through"; } catch (e) { out["locked-" + k] = e.message; }
    }
    try { await W().pin("unlock", "kitchen8"); } catch (e) { out.wrong = e.message; }
    await W().pin("unlock", "kitchen7");
    out.walletSats = (await state()).walletSats;
    out.backupPlain = (await W().backup()).text.includes("AcctKey");
    await synced();
  } else if (phase === "acct-pin-open") {
    try { await W().resume("tom-acct", origin, p); } catch (e) { out.asks = e.message; }
    try { await W().resume("tom-acct", origin, p, "kitchen8"); } catch (e) { out.wrong = e.message; }
    await W().resume("tom-acct", origin, p, "kitchen7");
    out.walletSats = (await state()).walletSats;
    out.on = (await W().pin("state")).on;
  } else if (phase === "acct-pin-lost") {
    // The PIN is forgotten: the password opens it, and the PIN is off.
    const r = await W().signIn("tom-acct", PASS, origin, "Test M", p);
    out.pinOff = r.pinOff;
    out.on = (await W().pin("state")).on;
    out.walletSats = (await state()).walletSats;
    out.stored = Object.keys(store).filter(k => k.includes("wallet-")).join(",");
  } else if (phase === "acct-delete") {
    await W().resume("tom-acct", origin, p);
    await W().pin("set", "", "kitchen7");
    try { await W().deleteAccount(PASS + "?", "", false); } catch (e) { out.wrong = e.message; }
    const cash = async () => { await new Promise(r => setTimeout(r, 2500)); return (await api("GET", "/api/account")).cashCents; };
    out.cash = await cash();
    out.name = (await W().deleteAccount(PASS, "", false)).name;
    out.cashAfter = await cash();
    out.user = (await api("GET", "/api/user")).user.User;
    out.walletSats = (await state()).walletSats;
    out.accounts = await W().accounts();
    out.wallets = await W().wallets();
    out.free = await W().accountFree("tom-acct", origin);
  } else if (phase === "acct-delete-again") {
    out.wallets = await W().wallets();
    await W().start("Tom-Acct", origin, p, "kitchen7");
    out.walletSats = (await state()).walletSats;
    // An account of its own again, then everything goes.
    await W().makeAccount("Tom-Acct", PASS, origin, "Test M");
    await synced();
    await W().deleteAccount(PASS, "", true);
    out.left = Object.keys(store).filter(k => k.includes("wallet-") && !k.includes("-old-")).join(",");
    try { await state(); } catch (e) { out.after = e.message; }
  } else if (phase === "acct-out") {
    try { await W().signIn("Sara", PASS, origin, "Test C", p); } catch (e) { out.oldPassword = e.message; }
    const r = await W().recover("SARA", extra.toLowerCase(), PASS3, origin, "Test C", p);
    out.recovered = r.name; out.elsewhere = r.elsewhere; out.nextCode = r.code;
    const s = await state();
    out.states = s.vault ? s.vault.states.length : 0;
    await synced();
    await W().signOut();
    out.accountsAfter = await W().accounts();
  }
}
(async () => {
  await loaded;
  const out = {};
  if (phase.startsWith("acct")) {
    await accounts(out);
    console.log("RESULT " + JSON.stringify(out));
    realProcess.exit(0);
  }
  if (phase === "server") {
    // A new browser: the wallet comes back from the server's watchtower.
    out.walletsBefore = await W().wallets();
    try { await W().restoreServer("tom", "not the right password", origin, false); } catch (e) { out.wrongPassword = e.message; }
    const r = await W().restoreServer("TOM", "correct horse battery staple", origin, false);
    out.restored = r.name;
    out.restoredSaved = r.saved;
  }
  out.started = await W().start("tom", origin, p => console.error("progress: " + p));
  out.chains = (await api("GET", "/api/chains")).map(c => c.id);
  out.wallets = await W().wallets();
  if (phase === "first") {
    out.walletBefore = (await state()).walletSats;
    await act({action: "lock", sats: 50000000});
    await act({action: "mine", n: 1});
    await act({action: "order", side: "sell", sats: 10000000});
    await act({action: "settle"});
    await act({action: "mine", n: 1});
    const s = await state();
    out.vault = s.vault && s.vault.status;
    out.states = s.vault ? s.vault.states.length : 0;
    out.walletAfter = s.walletSats;
    out.cash = (await api("GET", "/api/account")).cashCents;
    const b = await W().backup();
    out.backupName = b.name;
    out.backupHasKeys = b.text.includes("AcctKey");
    try { await api("POST", "/api/backup", {op: "on", password: "short"}).then(r => { if (r.error) throw new Error(r.error); }); } catch (e) { out.shortPassword = e.message; }
    const on = await api("POST", "/api/backup", {op: "on", password: "correct horse battery staple"});
    out.backupError = on.error || "";
    out.backupOn = on.backup.On;
  } else if (phase === "server") {
    const s = await state();
    out.vault = s.vault && s.vault.status;
    out.walletAfter = s.walletSats;
    out.backupOn = (await api("GET", "/api/backup")).backup.On;
  } else {
    const s = await state();
    out.vault = s.vault && s.vault.status;
    out.walletAfter = s.walletSats;
    const b = await W().backup();
    out.sameBackup = await W().restore(b.text, false);
    const changed = JSON.parse(b.text); changed.WT = !changed.WT;
    try { await W().restore(JSON.stringify(changed), false); out.replacedUnasked = true; } catch (e) { out.refused = e.message; }
    out.replaced = await W().restore(JSON.stringify(changed), true);
    try { await W().restore("not a wallet", false); } catch (e) { out.notWallet = e.message; }
    try { await W().start("bob", origin); } catch (e) { out.secondInTab = e.message; }
  }
  console.log("RESULT " + JSON.stringify(out));
  realProcess.exit(0);
})().catch(e => { console.log("FAILED " + (e && e.message ? e.message : e)); realProcess.exit(1); });
`

// browserSite is a Bitcoin test chain with a shared exchange, the chains'
// gateway and a watchtower at one address, with the wallet page and the wallet
// built for the browser (in dir).
type browserSite struct {
	dir  string
	app  *webApp
	e    *demo.UTXOEngine
	x    *exchange.Exchange
	tw   *watchtower.Tower
	site *httptest.Server
}

func newBrowserSite(t *testing.T, more ...string) *browserSite { // more: chains besides Bitcoin (ltc)
	dir := t.TempDir()
	app := &webApp{dir: dir}
	if err := webBuild(".", dir, "", func(s string) { t.Log(s) }); err != nil {
		t.Fatal(err)
	}
	app.built = true
	e := engine(t, "btc").(*demo.UTXOEngine)
	ids, addrs := append([]string{"btc"}, more...), map[string]*demo.UTXOEngine{}
	cfgs, rpcs := map[string]nodes.UTXOConfig{}, map[string]string{}
	for _, id := range ids {
		n := engine(t, id).(*demo.UTXOEngine)
		addrs[id], cfgs[id], rpcs[id] = n, n.Cfg, n.RPCAddr()
	}
	x, err := exchange.NewExchange(cfgs, rpcs)
	if err != nil {
		t.Fatal(err)
	}
	x.Shared()
	for id, n := range addrs {
		op, err := n.Faucet(x.WalletScript(id), 10*basics.Unit)
		if err != nil {
			t.Fatal(err)
		}
		x.AddCoins(id, op, 10*basics.Unit)
	}
	exch := httptest.NewServer(exchangeSite(x))
	t.Cleanup(exch.Close)
	// The chains service, as the chains program answers on a shared server.
	cm := http.NewServeMux()
	cm.Handle("/chains", door.Handle(func(talk.Empty) ([]nodes.ChainStatus, error) {
		var list []nodes.ChainStatus
		for _, id := range ids {
			list = append(list, nodes.ChainStatus{ID: id, RPC: rpcs[id], Progress: "Ready", Ready: true, Gateway: "/rpc/" + id, Shared: true})
		}
		return list, nil
	}))
	for id, n := range addrs {
		cm.Handle("/rpc/"+id, nodes.RPCGateway(n.RPCAddr, nil))
	}
	cm.Handle("/faucet", door.Handle(func(r talk.FaucetReq) (talk.FaucetResp, error) {
		n := addrs[r.Chain]
		if n == nil {
			return talk.FaucetResp{}, errors.New("no such chain")
		}
		op, err := n.Faucet(r.Script, r.Sats)
		return talk.FaucetResp{Op: op, Amt: r.Sats}, err
	}))
	cm.Handle("/mine", door.Handle(func(r talk.MineReq) (talk.Empty, error) {
		n := addrs[r.Chain]
		if n == nil {
			return talk.Empty{}, errors.New("no such chain")
		}
		err := n.Mine(r.N)
		x.Tick()
		return talk.Empty{}, err
	}))
	chains := httptest.NewServer(cm)
	t.Cleanup(chains.Close)
	// The watchtower, which also keeps encrypted backups (wallet/backup.go).
	tw, err := watchtower.NewTower(cfgs, rpcs)
	if err != nil {
		t.Fatal(err)
	}
	tower := httptest.NewServer(towerSite(tw))
	t.Cleanup(tower.Close)
	// One address for the page and the programs, as Caddy gives on a server.
	h, err := app.handler(map[string]string{"/chains": chains.URL, "/exchange": exch.URL, "/tower": tower.URL})
	if err != nil {
		t.Fatal(err)
	}
	// (/test-tower?away=1: the watchtower restarts, so only the web server in front answers for it.
	// /test-price?usd=50000: that's Bitcoin's price now, and the exchange quotes around it.
	// /test-exit: the exchange asks to leave every Bitcoin vault, and a block has that.)
	var away atomic.Bool
	pages := ownPagesAnd(extensionOrigin(), h)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/test-tower" {
			away.Store(r.URL.Query().Get("away") != "")
		} else if r.URL.Path == "/test-price" {
			usd, _ := strconv.ParseInt(r.URL.Query().Get("usd"), 10, 64)
			x.DefaultMaker()
			if _, err := x.Admin(talk.AdminReq{Chain: "btc", Price: basics.Dollars(usd)}); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
			}
		} else if r.URL.Path == "/test-exit" {
			x.Mu.Lock()
			for _, v := range x.Vaults {
				if err := x.Chains["btc"].C.Send(v.Def.SignedExit(v.Gen())); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
				}
			}
			x.Mu.Unlock()
			e.Mine(1)
			x.Tick()
		} else if away.Load() && strings.HasPrefix(r.URL.Path, "/tower/") && r.Method == http.MethodPost {
			w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
			w.WriteHeader(http.StatusBadGateway)
		} else {
			pages.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(site.Close)
	return &browserSite{dir, app, e, x, tw, site}
}

func TestBrowserWallet(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node isn't installed, so the browser wallet isn't tested")
	}
	s := newBrowserSite(t)
	dir, tw, site := s.dir, s.tw, s.site
	if err := os.WriteFile(filepath.Join(dir, "run.js"), []byte(nodeRunner), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Run("Page", func(t *testing.T) {
		for path, want := range map[string]string{"/exchange/": "Castlekeep exchange", "/": `<script src="boot.js">`, "/boot.js": "castlekeepWallet", "/wasm_exec.js": "Go"} {
			r, err := http.Get(site.URL + path)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(r.Body)
			r.Body.Close()
			if r.StatusCode != 200 || !strings.Contains(string(b), want) {
				t.Fatalf("%s: %d, no %q in it", path, r.StatusCode, want)
			}
			if r.Header.Get("X-Frame-Options") != "DENY" {
				t.Fatalf("%s may be framed by another site", path)
			}
			if v := r.Header.Values("Cross-Origin-Opener-Policy"); len(v) != 1 {
				t.Fatalf("%s: a header came %d times", path, len(v))
			}
		}
		req, _ := http.NewRequest("GET", site.URL+"/castlekeep.wasm", nil)
		req.Header.Set("Accept-Encoding", "gzip")
		r, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.Header.Get("Content-Type") != "application/wasm" || r.Header.Get("Content-Encoding") != "gzip" {
			t.Fatalf("the wallet went out as %q, %q", r.Header.Get("Content-Type"), r.Header.Get("Content-Encoding"))
		}
		r, err = http.Get(site.URL + "/wallet-tom.json")
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != http.StatusNotFound {
			t.Fatalf("the page program answered %d for a path it doesn't have", r.StatusCode)
		}
	})

	store := filepath.Join(dir, "storage.json")
	// run runs one phase; browser names another browser's storage, extra is passed on.
	run := func(phase string, browserExtra ...string) map[string]any {
		t.Helper()
		st := store
		if phase == "server" {
			st = filepath.Join(dir, "other-browser.json") // nothing kept yet
		}
		args := []string{filepath.Join(dir, "run.js"), dir, site.URL, st, phase}
		if len(browserExtra) > 0 {
			args[3] = filepath.Join(dir, browserExtra[0]+".json")
			args = append(args, browserExtra[1:]...)
		}
		cmd := exec.Command(node, args...)
		cmd.Stderr = testLog{t}
		outPipe, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			select {
			case <-done:
			case <-time.After(5 * time.Minute):
				cmd.Process.Kill()
			}
		}()
		var result map[string]any
		sc := bufio.NewScanner(outPipe)
		sc.Buffer(make([]byte, 1<<16), 1<<22)
		for sc.Scan() {
			line := sc.Text()
			switch {
			case strings.HasPrefix(line, "RESULT "):
				if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "RESULT ")), &result); err != nil {
					t.Fatal(err)
				}
			case strings.HasPrefix(line, "FAILED "):
				t.Errorf("%s: %s", phase, strings.TrimPrefix(line, "FAILED "))
			default:
				t.Logf("wallet: %s", line)
			}
		}
		cmd.Wait()
		close(done)
		if result == nil {
			t.Fatalf("%s: the browser wallet gave no result", phase)
		}
		t.Logf("%s: %v", phase, result)
		return result
	}

	first := run("first")
	if first["started"] != "tom" || first["backupName"] != "tom" || first["backupHasKeys"] != true {
		t.Fatalf("first start: %v", first)
	}
	if fmtList(first["chains"]) != "btc" {
		t.Fatalf("chains %v", first["chains"])
	}
	if first["vault"] != "closed" {
		t.Fatalf("after settling the vault is %v", first["vault"])
	}
	if first["walletBefore"].(float64) < 2*basics.Unit-1 {
		t.Fatalf("a new wallet on a private test chain should get test coins first: %v", first["walletBefore"])
	}
	if first["cash"].(float64) <= 0 {
		t.Fatalf("selling should have paid cash: %v", first["cash"])
	}

	again := run("again")
	if again["started"] != "tom" || fmtList(again["wallets"]) != "tom" {
		t.Fatalf("second start: %v", again)
	}
	if again["vault"] != "closed" || again["walletAfter"] != first["walletAfter"] {
		t.Fatalf("the wallet didn't carry on from what the browser kept: %v, first %v", again, first)
	}
	if again["sameBackup"] != "tom" || again["refused"] != "exists" || again["replaced"] != "tom" || again["replacedUnasked"] != nil {
		t.Fatalf("restoring a backup: %v", again)
	}
	if !strings.Contains(asString(again["notWallet"]), "isn't a Castlekeep wallet") {
		t.Fatalf("a file that isn't a wallet: %v", again["notWallet"])
	}
	if !strings.Contains(asString(again["secondInTab"]), "already running in this tab") {
		t.Fatalf("a second wallet in the same tab: %v", again["secondInTab"])
	}

	// The backup on the server's watchtower, opened in another browser.
	if first["backupOn"] != true || first["backupError"] != "" || !strings.Contains(asString(first["shortPassword"]), "at least 12") {
		t.Fatalf("turning the backup on: %v", first)
	}
	other := run("server")
	if fmtList(other["walletsBefore"]) != "" || !strings.Contains(asString(other["wrongPassword"]), "No backup") {
		t.Fatalf("before restoring: %v", other)
	}
	if other["restored"] != "tom" || asString(other["restoredSaved"]) == "" || other["started"] != "tom" {
		t.Fatalf("restoring from the server: %v", other)
	}
	if other["vault"] != "closed" || other["walletAfter"] != first["walletAfter"] || other["backupOn"] != true {
		t.Fatalf("the restored wallet isn't the same one: %v, first %v", other, first)
	}

	// Accounts: sign up in browser A and trade; sign in from browser B, which
	// signs A out; A can't open it again; browser C uses the recovery code.
	up := run("acct-up", "browser-a")
	if up["free"] != true || up["freeAfter"] != false || up["up"] != "Sara" || up["user"] != "Sara" || !strings.Contains(asString(up["short"]), "at least 12") {
		t.Fatalf("signing up: %v", up)
	}
	if fmtList(up["accounts"]) != "Sara" || fmtList(up["wallets"]) != "" || up["states"].(float64) < 2 {
		t.Fatalf("after signing up and trading: %v", up)
	}
	in := run("acct-in", "browser-b")
	if !strings.Contains(asString(in["wrong"]), "Wrong password") || in["in"] != "Sara" || in["elsewhere"] != "Test A" {
		t.Fatalf("signing in on another browser: %v", in)
	}
	if in["states"] != up["states"] || in["walletAfter"] != up["walletAfter"] || in["changeError"] != "" {
		t.Fatalf("the other browser doesn't have the same wallet: %v, first %v", in, up)
	}
	a := run("acct-a", "browser-a")
	if a["resumed"] != nil || !strings.Contains(asString(a["resumeErr"]), "elsewhere:") || !strings.Contains(asString(a["resumeErr"]), "Test B") {
		t.Fatalf("the first browser after another signed in: %v", a)
	}
	rec := run("acct-out", "browser-c", asString(up["code"]))
	if !strings.Contains(asString(rec["oldPassword"]), "Wrong password") || rec["recovered"] != "Sara" || rec["elsewhere"] != "Test B" {
		t.Fatalf("the recovery code: %v", rec)
	}
	if next := asString(rec["nextCode"]); len(next) != 23 || next == asString(up["code"]) {
		t.Fatalf("no new recovery code after using the old one: %q", next)
	}
	if rec["states"] != up["states"] || fmtList(rec["accountsAfter"]) != "" {
		t.Fatalf("after recovering and signing out: %v", rec)
	}
	tw.Mu.Lock()
	acct := tw.Accounts["sara"]
	tw.Mu.Unlock()
	if acct == nil || acct.Session != "" {
		t.Fatalf("the watchtower after signing out: %+v", acct)
	}

	// A wallet kept only in this browser (tom, with a backup on the server)
	// becomes an account, then opens as one.
	made := run("acct-make", "storage")
	if made["made"] != "Tom-Acct" || len(asString(made["code"])) != 23 || made["user"] != "Tom-Acct" || made["same"] != true {
		t.Fatalf("making an account of a wallet: %v", made)
	}
	if fmtList(made["wallets"]) != "" || fmtList(made["accounts"]) != "Tom-Acct" || !strings.Contains(asString(made["oldBackup"]), "No backup") {
		t.Fatalf("after making an account of a wallet: %v", made)
	}
	again2 := run("acct-make-again", "storage")
	if again2["user"] != "Tom-Acct" || made["walletSats"] == nil || again2["walletSats"] != made["walletSats"] {
		t.Fatalf("opening the new account's wallet: %v", again2)
	}

	// The PIN lock (wallet/pin.go) on that account's wallet.
	pin := run("acct-pin", "storage")
	if !strings.Contains(asString(pin["noPin"]), "Set a PIN first") || pin["on"] != true || pin["sealed"] != true || fmtList(pin["accounts"]) != "Tom-Acct" {
		t.Fatalf("setting a PIN: %v", pin)
	}
	for _, k := range []string{"api", "backup", "signOut", "remove", "set", "restore"} {
		if !strings.HasPrefix(asString(pin["locked-"+k]), wallet.PinAsk) {
			t.Fatalf("%s while locked: %v", k, pin["locked-"+k])
		}
	}
	if !strings.Contains(asString(pin["wrong"]), "Wrong PIN") || pin["walletSats"] != made["walletSats"] || pin["backupPlain"] != true {
		t.Fatalf("unlocking: %v", pin)
	}
	open := run("acct-pin-open", "storage")
	if !strings.HasPrefix(asString(open["asks"]), wallet.PinAsk) || !strings.Contains(asString(open["wrong"]), "Wrong PIN") || open["walletSats"] != made["walletSats"] || open["on"] != true {
		t.Fatalf("opening with the PIN: %v", open)
	}
	lost := run("acct-pin-lost", "storage")
	if lost["pinOff"] != true || lost["on"] != false || lost["walletSats"] != made["walletSats"] || strings.Contains(asString(lost["stored"]), "-old-") {
		t.Fatalf("signing in without the PIN: %v", lost)
	}
	// Delete my account: the wallet stays here without one, then goes too.
	del := run("acct-delete", "storage")
	if !strings.Contains(asString(del["wrong"]), "Wrong password") || del["name"] != "Tom-Acct" || del["user"] != "" || del["free"] != true ||
		del["cash"].(float64) <= 0 || del["cashAfter"] != del["cash"] ||
		del["walletSats"] != made["walletSats"] || fmtList(del["accounts"]) != "" || fmtList(del["wallets"]) != "Tom-Acct" {
		t.Fatalf("deleting the account: %v", del)
	}
	gone := run("acct-delete-again", "storage")
	if fmtList(gone["wallets"]) != "Tom-Acct" || gone["walletSats"] != made["walletSats"] || gone["left"] != "" || asString(gone["after"]) == "" {
		t.Fatalf("deleting the account and the wallet: %v", gone)
	}
	tw.Mu.Lock()
	defer tw.Mu.Unlock()
	if tw.Accounts["tom-acct"] != nil {
		t.Fatal("the account is still there")
	}
}

func fmtList(v any) string {
	l, _ := v.([]any)
	var s []string
	for _, x := range l {
		s = append(s, asString(x))
	}
	return strings.Join(s, ",")
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

// testLog passes the Node program's error output (its progress lines) to the test log.
type testLog struct{ t *testing.T }

func (l testLog) Write(p []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
		l.t.Logf("node: %s", line)
	}
	return len(p), nil
}
