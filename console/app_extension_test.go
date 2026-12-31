//go:build !js

package main

// The browser extension (app_extension.go): what's in it, that it's built the
// same every time, who may use the page program, and the extension itself in
// a real browser (Edge or Chrome, hidden, with an empty profile of its own).
// Test networks only.

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"castlekeep-console/door"
	"castlekeep-console/wallet"
)

// fakeWallet is a folder with stand-ins for what webBuild makes.
func fakeWallet(t *testing.T) string {
	dir := t.TempDir()
	for _, n := range []string{wasmFile, loaderFile} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("a stand-in for "+n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestExtension(t *testing.T) {
	dir := fakeWallet(t)
	files, err := extensionFiles(dir, "0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}

	// The saved wallets belong to this name: another would leave them behind.
	if got := extensionID(); got != "gjiinhpcpbmnanbfhmlcdehmhcfcmcok" {
		t.Fatalf("the extension's name changed to %s: wallets kept in it would seem gone", got)
	}

	var m struct {
		Permissions []string `json:"permissions"`
		Hosts       []string `json:"host_permissions"`
		Optional    []string `json:"optional_host_permissions"`
		Reachable   []any    `json:"web_accessible_resources"`
		Scripts     []any    `json:"content_scripts"`
		Outside     any      `json:"externally_connectable"`
		Policy      struct {
			Pages string `json:"extension_pages"`
		} `json:"content_security_policy"`
		Action struct {
			Popup string `json:"default_popup"`
		} `json:"action"`
		Icons map[string]string `json:"icons"`
		Back  struct {
			Worker string `json:"service_worker"`
		} `json:"background"`
	}
	if err := json.Unmarshal(files["manifest.json"], &m); err != nil {
		t.Fatal(err)
	}
	// ("offscreen" is the hidden page its wallet runs in; the others are for
	// notifications while no page of it is open. None gives it a web page.)
	if strings.Join(m.Permissions, " ") != "alarms notifications offscreen storage" || len(m.Hosts)+len(m.Reachable)+len(m.Scripts) != 0 || m.Outside != nil {
		t.Fatalf("the extension asks for more than the servers its user picks: %s", files["manifest.json"])
	}
	for _, o := range m.Optional {
		if strings.HasPrefix(o, "http://*") || o == "<all_urls>" {
			t.Fatalf("it could be allowed to talk to %s without encryption", o)
		}
	}
	if s := policyPart(m.Policy.Pages, "script-src"); s != "'self' 'wasm-unsafe-eval'" {
		t.Fatalf("its page may run scripts from %s", s)
	}
	for _, want := range append([]string{m.Back.Worker, m.Action.Popup}, m.Icons["16"], m.Icons["32"], m.Icons["48"], m.Icons["128"]) {
		if len(files[want]) == 0 {
			t.Fatalf("the manifest names %q, which isn't there", want)
		}
	}

	// Its pages only use files of their own, in the order they run in.
	for name, want := range map[string]string{
		"index.html":  "extension.js boot.js page-1.js page-2.js page-3.js",
		"small.html":  "page-1.js extension.js small.js",
		"keeper.html": "extension.js keeper.js",
	} {
		page := string(files[name])
		if regexp.MustCompile(`(?i)<script>|<script [^>]*>[^<]|\son[a-z]+=["']|javascript:|(src|href)="(https?:)?//`).MatchString(page) {
			t.Fatalf("%s has a script inside, or something from elsewhere", name)
		}
		var order []string
		for _, s := range regexp.MustCompile(`<script src="([^"]+)">`).FindAllStringSubmatch(page, -1) {
			order = append(order, s[1])
			if len(files[s[1]]) == 0 {
				t.Fatalf("%s uses %s, which isn't there", name, s[1])
			}
		}
		if got := strings.Join(order, " "); got != want {
			t.Fatalf("the scripts of %s are %s", name, got)
		}
	}
	// The small window has the page's own colours, light and dark.
	for _, want := range []string{"\n:root{\n", "\n:root[data-theme=dark]{\n", "--pine:", "--sel-bg:"} {
		if small := string(files["small.html"]); !strings.Contains(small, want) || strings.Contains(small, "/*part ") {
			t.Fatalf("the small window's colours aren't the page's (%q)", want)
		}
	}
	for _, name := range []string{"index.html", "small.html"} {
		if !strings.Contains(string(files[name]), `<meta name="ck-version" content="0123456789abcdef">`) {
			t.Fatalf("%s doesn't know its version", name)
		}
	}
	for name, b := range files {
		if strings.HasSuffix(name, ".js") && bytes.Contains(b, []byte("\r")) {
			t.Fatalf("%s has Windows line endings: its fingerprint would depend on the computer", name)
		}
	}

	// The same files make the same zip; the zip has all of them.
	z1, err := zipFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := extensionFiles(dir, "0123456789abcdef")
	if z2, _ := zipFiles(again); !bytes.Equal(z1, z2) {
		t.Fatal("two builds from the same files differ")
	}
	zr, err := zip.NewReader(bytes.NewReader(z1), int64(len(z1)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r)
		r.Close()
		if !bytes.Equal(b, files[f.Name]) {
			t.Fatalf("%s isn't the same in the zip", f.Name)
		}
	}
	if len(zr.File) != len(files) {
		t.Fatalf("%d of %d files are in the zip", len(zr.File), len(files))
	}
}

func policyPart(policy, name string) string {
	for _, p := range strings.Split(policy, ";") {
		if n, rest, _ := strings.Cut(strings.TrimSpace(p), " "); n == name {
			return rest
		}
	}
	return ""
}

// The name of the sources doesn't depend on the computer; the wallet's build
// stamp does.
func TestExtensionSource(t *testing.T) {
	src := func(nl string) string {
		dir := t.TempDir()
		os.MkdirAll(filepath.Join(dir, "web", "page"), 0o755)
		os.Mkdir(filepath.Join(dir, "contract"), 0o755)
		for n, s := range map[string]string{"go.mod": "module x\n", "a.go": "package main\n\nfunc main() {}\n", "web/page/home.html": "<p>\n</p>\n", "contract/a.json": "{\n}\n"} {
			if err := os.WriteFile(filepath.Join(dir, n), []byte(strings.ReplaceAll(s, "\n", nl)), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	unix, windows := src("\n"), src("\r\n")
	a, err := sourceID(unix)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := sourceID(windows); a != b {
		t.Fatalf("the same source is %s and %s", a, b)
	}
	// The build reads the embedded files with the same line endings everywhere.
	os.WriteFile(filepath.Join(windows, "contract", "p.so"), []byte("\x00\r\n"), 0o644) // (not text: left alone)
	if list, _, clean, err := webSources(unix); err != nil {
		t.Fatal(err)
	} else {
		if b, _ := os.ReadFile(list); string(b) != `{"Replace":{}}` {
			t.Fatalf("nothing to change, and it changes %s", b)
		}
		clean()
	}
	list, _, clean, err := webSources(windows)
	if err != nil {
		t.Fatal(err)
	}
	var o struct{ Replace map[string]string }
	b, _ := os.ReadFile(list)
	if err := json.Unmarshal(b, &o); err != nil || len(o.Replace) != 1 {
		t.Fatalf("%v: it changes %s", err, b)
	}
	for was, now := range o.Replace {
		if b, _ := os.ReadFile(now); filepath.Base(was) != "a.json" || string(b) != "{\n}\n" {
			t.Fatalf("%s becomes %q", was, b)
		}
	}
	if clean(); allExist(filepath.Dir(list), filepath.Base(list)) {
		t.Fatal("its copies stay behind")
	}
	for n, s := range map[string]string{"a.go": "package main\n\nfunc main() { }\n", "web/page/home.html": "<p>.</p>\n"} {
		os.WriteFile(filepath.Join(unix, n), []byte(s), 0o644)
		b, _ := sourceID(unix)
		if a == b {
			t.Fatalf("with another %s the source has the same name", n)
		}
		a = b
	}
}

// Building into a folder with something else in it is refused.
func TestExtensionFolder(t *testing.T) {
	out := t.TempDir()
	mine := filepath.Join(out, "manifest.json")
	os.WriteFile(mine, []byte(`{"name": "something else"}`), 0o644)
	if _, err := buildExtension(".", t.TempDir(), out, "", func(string) {}); err == nil || !strings.Contains(err.Error(), "other files") {
		t.Fatalf("it answered %v", err)
	}
	if b, _ := os.ReadFile(mine); string(b) != `{"name": "something else"}` {
		t.Fatal("it wrote over a file that isn't its own")
	}
}

// The page program on this computer lets the extension in, and no other
// extension or website; the other programs don't let the extension in.
func TestExtensionMayUse(t *testing.T) {
	var got http.Header
	prog := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r.Header })
	page, other := ownPagesAnd(extensionOrigin(), prog), door.OwnPages(prog)
	try := func(h http.Handler, host, origin string) int {
		r := httptest.NewRequest("POST", "http://"+host+"/chains/chains", strings.NewReader("{}"))
		r.Header.Set("Origin", origin)
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if c := try(page, "127.0.0.1:9500", extensionOrigin()); c != 200 {
		t.Fatalf("the extension was answered %d", c)
	}
	if got.Get("Origin") != "" {
		t.Fatal("the programs behind would refuse it")
	}
	for _, o := range []string{"chrome-extension://abcdefghijklmnopabcdefghijklmnop", "https://" + extensionID(), "https://example.com", "null", extensionOrigin() + ".example.com"} {
		if c := try(page, "127.0.0.1:9500", o); c != 403 {
			t.Fatalf("%s was answered %d", o, c)
		}
	}
	if c := try(page, "example.com", extensionOrigin()); c != 403 {
		t.Fatalf("under another name it answered %d", c)
	}
	if c := try(other, "127.0.0.1:9300", extensionOrigin()); c != 403 {
		t.Fatalf("a wallet program answered the extension %d", c)
	}
}

// ------------------------------------------------------------ in a browser

// aBrowser finds Edge, Chrome or Chromium.
func aBrowser() string {
	for _, p := range []string{os.Getenv("CASTLEKEEP_BROWSER"),
		filepath.Join(os.Getenv("ProgramFiles(x86)"), `Microsoft\Edge\Application\msedge.exe`),
		filepath.Join(os.Getenv("ProgramFiles"), `Microsoft\Edge\Application\msedge.exe`),
		filepath.Join(os.Getenv("ProgramFiles"), `Google\Chrome\Application\chrome.exe`),
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"} {
		if info, err := os.Stat(p); p != "" && err == nil && !info.IsDir() {
			return p
		}
	}
	for _, n := range []string{"chromium", "chromium-browser", "google-chrome", "microsoft-edge"} {
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}
	return ""
}

// extensionDriver drives the browser: node ext.js <browser> <extension folder>
// <profile folder> <server>. A test's own steps come after it, as an async
// function run(out); what it leaves in out is the result. Without an extension
// folder ("") it opens the server's page.
const extensionDriver = `
"use strict";
const {spawn} = require("child_process");
const [exe, folder, profile, server] = process.argv.slice(2);
const p = spawn(exe, ["--headless=new", "--remote-debugging-pipe", "--enable-unsafe-extension-debugging", "--no-first-run", "--no-default-browser-check",
  "--disable-sync", "--disable-background-networking", "--user-data-dir=" + profile, "about:blank"], {stdio: ["ignore", "ignore", "ignore", "pipe", "pipe"]});
let n = 0, buf = "";
const waits = new Map(), errors = [];
p.stdio[4].on("data", d => {
  buf += d;
  for (let i; (i = buf.indexOf("\0")) >= 0;) {
    const m = JSON.parse(buf.slice(0, i)); buf = buf.slice(i + 1);
    if (m.id) { const w = waits.get(m.id); waits.delete(m.id); if (m.error) w[1](new Error(m.error.message)); else w[0](m.result); }
    else if (m.method === "Runtime.exceptionThrown") errors.push((m.params.exceptionDetails.exception || {}).description || m.params.exceptionDetails.text);
    else if (m.method === "Log.entryAdded" && /Content Security Policy/.test(m.params.entry.text)) errors.push(m.params.entry.text);
  }
});
const send = (method, params, sessionId) => new Promise((a, b) => { const from = new Error(method); waits.set(++n, [a, e => { from.message = e.message; b(from); }]); p.stdio[3].write(JSON.stringify({id: n, method, params: params || {}, sessionId}) + "\0"); });
const sleep = ms => new Promise(r => setTimeout(r, ms));
let page;
const ev = async (expression, userGesture) => {
  const r = await send("Runtime.evaluate", {expression, awaitPromise: true, returnByValue: true, userGesture: !!userGesture}, page);
  if (r.exceptionDetails) throw new Error((r.exceptionDetails.exception || {}).description || r.exceptionDetails.text);
  return r.result.value;
};
const until = async (x, what) => {
  for (let i = 0; i < 300; i++) { try { if (await ev(x)) return; } catch (e) {} await sleep(200); }
  throw new Error("waited too long for " + what + ": " + await ev("document.body.innerText.slice(0, 300)"));
};
const type = (id, v) => ev("document.getElementById('" + id + "').value = " + JSON.stringify(v));
const press = id => ev("document.getElementById('" + id + "').requestSubmit()", true);
const status = () => ev("document.getElementById('bwStatus').textContent");
const refused = async v => {
  await ev("document.getElementById('bwStatus').className = ''");
  await type("bwServerIn", v); await press("bwServer");
  await until("document.getElementById('bwStatus').classList.contains('bad')", "an answer to " + v);
  return status();
};
const opened = "document.readyState === 'complete' && !document.getElementById('bwShade') && typeof S === 'object' && S && S.chain";
// The extension's own pages: index.html, small.html, keeper.html.
let id = "";
const own = async name => (await send("Target.getTargets")).targetInfos.find(t => t.url.includes(id + "/" + name));
const see = async name => { // the page to look at from now on, once it's there
  let t;
  for (let i = 0; i < 100 && !(t = await own(name)); i++) await sleep(100);
  if (!t) throw new Error("the extension didn't open " + name);
  page = (await send("Target.attachToTarget", {targetId: t.targetId, flatten: true})).sessionId;
  await send("Runtime.enable", {}, page); await send("Log.enable", {}, page);
};
const open = async name => { await send("Target.createTarget", {url: "chrome-extension://" + id + "/" + name}); await see(name); };
const close = async name => { const t = await own(name); if (t) await send("Target.closeTarget", {targetId: t.targetId}); };
const click = s => ev("document.querySelector(" + JSON.stringify(s) + ").click()", true);
const gone = async (name, most) => { for (let i = 0; i < most * 10; i++) { if (!(await own(name))) return true; await sleep(100); } return false; };
setImmediate(async () => {
  const out = {};
  try {
    if (folder) {
      id = out.id = (await send("Extensions.loadUnpacked", {path: folder})).id;
      await see("index.html");
      await until("document.getElementById('bwServer') && !document.getElementById('bwServer').hidden", "the question which server");
    } else {
      const {targetId} = await send("Target.createTarget", {url: server + "/"});
      page = (await send("Target.attachToTarget", {targetId, flatten: true})).sessionId;
      await send("Runtime.enable", {}, page); await send("Log.enable", {}, page);
    }
    await run(out);
    out.errors = errors;
    console.log("RESULT " + JSON.stringify(out));
  } catch (e) { console.log("FAILED " + (e.stack || e) + "\n" + errors.join("\n")); process.exitCode = 1; }
  await Promise.race([send("Browser.close").catch(() => {}), sleep(3000)]);
  await sleep(500); p.kill(); process.exit();
});
`

// The full page: choosing a server, an account, trading, opening again.
const extensionSteps = `
async function run(out) {
  out.plain = await refused("http://example.com");
  out.nobody = await refused("127.0.0.1:1");
  await type("bwServerIn", server.replace("http://", "") + "/a/page"); await press("bwServer");
  await until("window.castlekeepExtension.server === '" + server + "' && !!window.castlekeepWallet", "the wallet");
  await ev("document.querySelector('[data-bwtab=up]').click()");
  await type("bwNUser", "Extra"); await type("bwNP1", "a long sign-up password"); await type("bwNP2", "a long sign-up password");
  await press("bwUp");
  await until("!document.getElementById('bwCodeBox').hidden", "the new account");
  await ev("bwCodeOk.checked = true; bwCodeOk.onchange(); bwCodeGo.click()");
  await until(opened + " && S.walletSats > 0", "the wallet's first coins");
  const act = b => ev("fetch('/api/action', {method: 'POST', body: '" + JSON.stringify(Object.assign({chain: "btc"}, b)) + "'}).then(r => r.json()).then(r => r.error || 'ok')");
  out.acts = [];
  for (const b of [{action: "lock", sats: 30000000}, {action: "mine", n: 1}, {action: "order", side: "sell", sats: 5000000}]) out.acts.push(await act(b));
  out.line = await ev("extLine.innerText");
  out.upd = await ev("checkVersion(true).then(() => !updBanner.hidden)");
  await send("Page.reload", {}, page); await sleep(500);
  await until(opened, "the wallet to open again");
  out.states = await ev("fetch('/api/state?chain=btc').then(r => r.json()).then(s => s.vault.states.length)");
  out.kept = await ev("Object.keys(localStorage).filter(k => k.startsWith('castlekeep:')).join(' ')");
  // Without Test tools no page explains itself at length; with them it does.
  const wordy = async on => {
    await ev("(() => { const b = document.getElementById('toolsOn'); if (b.checked !== " + on + ") b.click(); })()");
    const found = [];
    for (const p of ["home", "trade", "wallet", "history", "account"]) {
      await ev("location.hash = '#/" + p + "'"); await sleep(700);
      found.push(...await ev("[...document.querySelectorAll('main *, #app *')].filter(e => e.innerText && e.checkVisibility() && !e.closest('#news, details:not([open]) > :not(summary)') && [...e.childNodes].some(n => n.nodeType === 3 && n.textContent.trim()) && e.innerText.trim().length > 90).map(e => '" + p + ": ' + e.innerText.trim())"));
    }
    return [...new Set(found)];
  };
  out.explained = (await wordy(true)).length; out.wordy = await wordy(false);
  // Another server's wallets are kept apart.
  await ev("localStorage.setItem('ext-server', '" + server.replace("127.0.0.1", "localhost") + "')");
  await send("Page.reload", {}, page); await sleep(500);
  await until("document.getElementById('bwShade') && document.getElementById('bwStatus').textContent !== '' || !document.getElementById('bwIn').hidden", "the other server's start");
  out.other = await ev("castlekeepExtension.host + ': ' + (document.getElementById('bwUser').value || 'nobody') + ', ' + !document.getElementById('bwServer').hidden");
}
`

// The small window: the wallet runs in the full page, then in the hidden one
// (which finishes a buy with no window open, and rests once it has nothing to
// do), then in the full page again, with a PIN too. One of them at a time.
const extensionSmallSteps = `
const text = () => ev("document.getElementById('main').innerText.replace(/\\s+/g, ' ')");
const shows = (re, what) => until(re + ".test(document.getElementById('main').innerText.replace(/\\s+/g, ' ')) && !document.getElementById('main').classList.contains('old')", what);
const wallet = u => ev("castlekeepExtension.ask({op: 'api', key: castlekeepExtension.which().key, method: 'GET', url: '" + u + "', body: ''}, 20000).then(r => JSON.parse(r.body))");
const held = () => ev("navigator.locks.query().then(q => q.held.map(l => l.name).filter(n => n.startsWith('castlekeep-')).join())");
async function run(out) {
  await open("small.html");
  await until("/Set up/.test(document.getElementById('main').innerText)", "the way to set it up");
  await see("index.html");
  await type("bwServerIn", server); await press("bwServer");
  await until("window.castlekeepExtension.server === '" + server + "' && !!window.castlekeepWallet", "the wallet");
  await ev("document.querySelector('[data-bwtab=local]').click()");
  await type("bwName", "Tiny"); await ev("document.getElementById('bwName').form.requestSubmit()", true);
  await until(opened + " && S.walletSats > 0", "the wallet's first coins");
  await ev("fetch('/api/action', {method: 'POST', body: JSON.stringify({chain: 'btc', action: 'cash'})}).then(r => r.json())");

  // It shows the wallet in the full page, and buys with it.
  await close("small.html"); await open("small.html");
  await shows("/Dollars.*10,000\\.00.*Bitcoin/", "the wallet's money");
  await until("!!localStorage.getItem(castlekeepExtension.last)", "what it keeps for the next time");
  out.before = await ev("localStorage.getItem(castlekeepExtension.last) || ''");
  out.first = await text(); out.name = await ev("document.getElementById('title').textContent"); out.keepers = !!(await own("keeper.html"));
  await click("[data-coin=btc]"); await shows("/Wallet .* BTC/", "the coin");
  await click("[data-act=buy]");
  const about = async v => { await ev("(() => { const a = document.getElementById('amt'); a.value = '" + v + "'; a.dispatchEvent(new Event('input', {bubbles: true})); })()"); return ev("document.querySelector('[data-p=about]').textContent"); };
  out.typed = []; for (const v of ["0,5", "0.5", "1,000", "1000", "1x"]) out.typed.push(await about(v));
  await ev("(() => { const a = document.getElementById('amt'); a.value = '100'; a.dispatchEvent(new Event('input', {bubbles: true})); })()");
  await until("!document.querySelector('[data-p=go]').disabled", "what buying takes");
  out.plan = await text();
  await click("[data-p=go]"); await shows("/Buying .* BTC/", "the buy to start");

  // The full page closes: the hidden one carries on.
  await close("index.html");
  await see("keeper.html"); const keeper = page; await see("small.html");
  await shows("/Buying .* BTC/", "the buy in the hidden page");
  out.lock = await held();
  await close("small.html"); page = keeper;
  await ev("{ const now = Date.now.bind(Date); window.later = m => { Date.now = () => now() + m * 60000; }; later(11); }");
  out.stays = !(await gone("keeper.html", 7)); // (it has a buy to finish)
  await ev("later(0)"); // (or it closes as soon as the buy is done, before it's asked how that went)
  for (let i = 0; i < 12; i++) {
    const s = await ev("castlekeepWallet.api('GET', '/api/state?chain=btc', '').then(r => JSON.parse(r.body))");
    if (s.buy && s.buy.end) { out.bought = s.buy.end; out.states = s.vault.states.length; out.user = s.vault.userSats; break; }
    await ev("castlekeepWallet.api('POST', '/api/action', JSON.stringify({chain: 'btc', action: 'mine', n: 1})).then(() => 1)");
    await sleep(2500);
  }
  await ev("later(11)"); out.rests = await gone("keeper.html", 12);

  // It opens again by itself, and the full page takes the wallet back.
  await open("small.html"); await shows("/Bought .* BTC/", "how the buy ended");
  await click("#full"); out.closes = await gone("small.html", 5);
  await see("index.html"); await until(opened, "the full page");
  out.handed = await gone("keeper.html", 5);
  const s = await ev("fetch('/api/state?chain=btc').then(r => r.json())"); out.same = s.vault.states.length === out.states && s.vault.userSats === out.user;

  // With a PIN: asked for in the small window, then not again in the full page.
  await ev("castlekeepWallet.pin('set', '', 'river-stone-4488').then(() => 1)");
  await open("small.html"); await shows("/Dollars/", "the wallet"); await close("index.html");
  await until("!!document.getElementById('pin')", "the question for the PIN");
  const unlock = async pin => { await ev("document.getElementById('pin').focus()"); await send("Input.insertText", {text: pin}, page); await ev("document.querySelector('form').requestSubmit()"); };
  await unlock("111111"); await until("/Wrong PIN/.test(document.getElementById('main').innerText)", "the refusal of a wrong PIN");
  await unlock("river-stone-4488"); await shows("/Dollars/", "the wallet after the PIN");
  // The exchange stops answering: it says so, and still counts the coins.
  const small = page; await see("keeper.html"); const hidden = page;
  await ev("{ const f = window.fetch; window.back = () => { window.fetch = f; }; window.fetch = (u, o) => String(u.url || u).includes('/exchange/') ? Promise.reject(new TypeError('Failed to fetch')) : f(u, o); }");
  page = small; await shows("/isn't answering/", "the news that the exchange is away"); out.away = await text();
  page = hidden; await ev("back()"); page = small;
  await until("!/isn't answering/.test(document.getElementById('main').innerText)", "the exchange to be back");
  out.cached = await ev("Object.keys(localStorage).filter(k => k.startsWith('ck-small@')).map(k => k + '=' + localStorage.getItem(k)).join(' ')");
  await click("#full"); await gone("small.html", 5); await see("index.html"); await until(opened, "the full page without its PIN question");
  // Locked from the small window, the full page is locked too.
  await open("small.html"); await shows("/Dollars/", "the wallet"); await click("#lock"); await until("!!document.getElementById('pin')", "the lock");
  await see("index.html"); out.locked = await ev("!!document.getElementById('bwShade')");
}
`

// Swapping in the small window, then notifications with every page closed.
const extensionWorkerSteps = `
const post = (u, b) => ev("fetch('" + u + "', {method: 'POST', body: " + JSON.stringify(JSON.stringify(b)) + "}).then(r => r.json()).then(r => { if (r.error || r.Error) throw new Error(r.error || r.Error); return r; })");
const act = (chain, b) => post("/api/action", Object.assign({chain}, b));
const text = () => ev("document.getElementById('main').innerText.replace(/\\s+/g, ' ')");
const shows = (re, what) => until(re + ".test(document.getElementById('main').innerText.replace(/\\s+/g, ' ')) && !document.getElementById('main').classList.contains('old')", what);
const usd = async v => { const r = await fetch(server + "/test-price?usd=" + v); if (!r.ok) throw new Error("the price: " + await r.text()); };
// The part without a page (button.js). It may rest in between: then it starts
// again, and what it said is asked of the notes it wrote down.
const worker = async x => {
  let t;
  for (let i = 0; i < 50 && !t; i++) { t = (await send("Target.getTargets")).targetInfos.find(t => t.type === "service_worker" && t.url.includes(id)); if (!t) await sleep(100); }
  if (!t) throw new Error("the extension's worker isn't there");
  const was = page;
  page = (await send("Target.attachToTarget", {targetId: t.targetId, flatten: true})).sessionId;
  try { return await ev(x); } finally { await send("Target.detachFromTarget", {sessionId: page}).catch(() => {}); page = was; }
};
const listen = () => worker("(() => { if (self.said) return; self.said = []; const real = chrome.notifications.create.bind(chrome.notifications); chrome.notifications.create = (id, o) => { said.push(o.title + ': ' + o.message); return real(id, o); }; })()");
const said = () => worker("said.splice(0).join(' | ')");
const look1 = async () => { await listen(); await worker("look()"); };
const watching = (x, what) => (async () => { for (let i = 0; i < 100; i++) { const w = await worker("chrome.storage.local.get('watch').then(x => x.watch || {})"); if (x(w)) return w; await sleep(200); } throw new Error("waited too long for " + what + ": " + JSON.stringify(await worker("chrome.storage.local.get()"))); })();
`

const extensionAlertSteps = extensionWorkerSteps + `
async function run(out) {
  await usd(50000);
  await type("bwServerIn", server); await press("bwServer");
  await until("window.castlekeepExtension.server === '" + server + "' && !!window.castlekeepWallet", "the wallet");
  await ev("document.querySelector('[data-bwtab=local]').click()");
  await type("bwName", "Tiny"); await ev("document.getElementById('bwName').form.requestSubmit()", true);
  await until(opened + " && S.walletSats > 0", "the wallet's first coins");
  await act("ltc", {action: "faucet"}); await act("ltc", {action: "mine", n: 1});
  await act("btc", {action: "lock", sats: 30000000}); await act("btc", {action: "mine", n: 1});

  // A swap in the small window.
  await open("small.html"); await shows("/Bitcoin.*Litecoin/", "the wallet's coins");
  await click("[data-coin=btc]"); await shows("/Swap/", "the coin"); await click("[data-act=swap]");
  await until("!!document.getElementById('into')", "the coins to swap into");
  await ev("(() => { const u = document.querySelector('[data-p=unit]'); if (/In BTC/.test(u.textContent)) u.click(); const a = document.getElementById('amt'); a.value = '0.005'; a.dispatchEvent(new Event('input', {bubbles: true})); })()");
  await until("!document.querySelector('[data-p=go]').disabled", "what the swap comes to");
  out.plan = await text();
  await click("[data-p=go]"); await shows("/Swapping /", "the swap to start");
  for (let i = 0; i < 12; i++) {
    const m = (await text()).match(/Swapped .*? LTC/);
    if (m) { out.swapped = m[0]; break; }
    await see("index.html"); await act("ltc", {action: "mine", n: 1}); await see("small.html"); await sleep(1500);
  }

  // A price alert, made in the small window, and an order that waits.
  await close("small.html"); await open("small.html"); await shows("/Bitcoin/", "the wallet's coins");
  await click("[data-coin=btc]"); await shows("/Price alert/", "the coin"); await click("[data-act=alert]");
  await until("!!document.getElementById('ap')", "the page for alerts");
  await type("ap", "55000"); await ev("document.getElementById('ap').form.requestSubmit()", true);
  await shows("/Rises to/", "the new alert"); out.added = await text();
  await close("small.html"); await see("index.html");
  out.ltc = await ev("fetch('/api/state?chain=ltc').then(r => r.json()).then(s => s.vault ? s.vault.userSats : 0)");
  await act("btc", {action: "place", side: "sell", price: 58000e6, sats: 1000000});
  out.watch = await watching(w => w.waiting && (w.alerts || []).length === 1, "what to look out for");

  // Everything closed: it tells once, and opens the wallet for the order.
  await close("index.html"); out.slept = await gone("index.html", 5) && !(await own("keeper.html"));
  await usd(60000);
  await look1(); out.text = await said();
  out.keeper = !!(await own("keeper.html"));
  for (let i = 0; i < 60 && !/filled/.test(out.fill || ""); i++) { out.fill = (out.fill || "") + await said(); await sleep(250); }
  await look1(); out.again = await said();
  await open("index.html"); await until(opened, "the full page again");
  out.settled = await ev("fetch('/api/alerts').then(r => r.json()).then(v => !(v.Alerts || []).length && (v.Done || []).length === 1)");

  // With a PIN it can't open the wallet by itself: it says so once.
  await act("btc", {action: "place", side: "sell", price: 90000e6, sats: 1000000});
  await ev("castlekeepWallet.pin('set', '', 'river-stone-4488').then(() => 1)");
  await watching(w => w.waiting && w.pin, "the PIN");
  await close("index.html"); await gone("index.html", 5);
  await look1(); await look1(); out.pinNote = await said();

  // Notifications switched off: it doesn't look any more, and says nothing.
  await open("index.html"); await until("document.getElementById('bwPinIn') && !document.getElementById('bwPin').hidden && !!window.castlekeepWallet", "the question for the PIN");
  await type("bwPinIn", "river-stone-4488"); await press("bwPin"); await until(opened, "the full page after the PIN");
  await act("btc", {action: "cancel", id: await ev("S.book.Mine.find(o => o.Status === 'open').ID")});
  await post("/api/alerts", {Op: "add", Alert: {ID: "later", Chain: "btc", Ticker: "BTC", Price: 70000e6, Up: true}});
  await ev("(() => { document.getElementById('setBtn').click(); const n = document.getElementById('setNote'); if (!n.checked || n.disabled) throw new Error('notifications are off already: ' + n.checked + ' ' + n.disabled + ' ' + Notification.permission + ' ' + localStorage.getItem('ck-notes-off')); n.click(); })()");
  await watching(w => w.off && !w.waiting && (w.alerts || []).length === 1, "the switch");
  out.quiet = !(await worker("chrome.alarms.get('look')"));
  await close("index.html"); await gone("index.html", 5); await usd(75000);
  await look1(); out.off = await said();
}
`

// Nobody has the wallet open, and the exchange starts to close its vault: the
// part without a page notices, and starts the wallet; with a PIN it says so.
const extensionGuardSteps = extensionWorkerSteps + `
async function run(out) {
  await type("bwServerIn", server); await press("bwServer");
  await until("window.castlekeepExtension.server === '" + server + "' && !!window.castlekeepWallet", "the wallet");
  await ev("document.querySelector('[data-bwtab=local]').click()");
  await type("bwName", "Tiny"); await ev("document.getElementById('bwName').form.requestSubmit()", true);
  await until(opened + " && S.walletSats > 0", "the wallet's first coins");
  out.before = !!(await worker("chrome.alarms.get('guard')"));
  await act("btc", {action: "lock", sats: 30000000}); await act("btc", {action: "mine", n: 1});
  await act("btc", {action: "order", side: "sell", sats: 1000000});
  const was = (await watching(w => (w.lookout || []).length === 1, "the vault to look out for")).lookout;
  out.asks = was[0]; out.alarm = await worker("chrome.alarms.get('guard').then(a => a.periodInMinutes)");
  // A regular buy that waits for a lower price, and gets it with everything closed.
  await usd(50000); await act("btc", {action: "cash"});
  await post("/api/regular", {Op: "add", Chain: "btc", Cents: 5000, Every: "day", Most: 40000e6, Fee: await ev("S.fee || 0")});
  await until("fetch('/api/regular').then(r => r.json()).then(v => v.List.length === 1 && /above your limit/.test(v.List[0].Why))", "the regular buy to wait");
  const next = (await watching(w => w.regular > Date.now() / 1000, "the regular buy")).regular;
  await close("index.html"); await gone("index.html", 5);
  await listen(); await said(); await worker("guard()"); out.calm = !(await own("keeper.html")) && !(await said());
  await usd(30000); await worker("regular()"); out.early = !!(await own("keeper.html")); // (its time is in a minute)
  await worker("chrome.storage.local.get('watch').then(x => chrome.storage.local.set({watch: Object.assign(x.watch, {regular: 1700000000})}))");
  await worker("regular()"); out.bought = "";
  for (let i = 0; i < 80 && !/Bought/.test(out.bought); i++) { out.bought += await said(); await sleep(250); }
  await watching(w => w.regular > next + 80000, "the next regular buy, tomorrow");
  await worker("line.postMessage({op: 'stop', any: true})"); await gone("keeper.html", 5);

  const r = await fetch(server + "/test-exit"); if (!r.ok) throw new Error(await r.text());
  await listen(); await worker("guard()"); out.keeper = !!(await own("keeper.html"));
  out.told = "";
  for (let i = 0; i < 80 && !/being closed/.test(out.told); i++) { out.told += await said(); await sleep(250); }
  out.going = (await watching(w => (w.lookout || []).some(p => p.Going), "the vault that's being closed")).lookout;

  await open("index.html"); await until(opened, "the full page again");
  await ev("castlekeepWallet.pin('set', '', 'river-stone-4488').then(() => 1)");
  await watching(w => w.pin, "the PIN");
  await close("index.html"); await gone("index.html", 5);
  const again = async list => {
    await worker("chrome.storage.local.get('watch').then(x => chrome.storage.local.set({watch: Object.assign(x.watch, {told: {}, lookout: " + JSON.stringify(list) + "})}))");
    await listen(); await said(); await worker("guard()"); await worker("guard()");
    return said();
  };
  // A regular buy's time: it says so, once.
  await worker("chrome.storage.local.get('watch').then(x => chrome.storage.local.set({watch: Object.assign(x.watch, {told: {}, regular: 1700000000})}))");
  await listen(); await said(); await worker("regular()"); await worker("regular()"); out.pinRegular = await said();
  out.pinGoing = await again(out.going); out.pinBegun = await again(was);
  out.asleep = !(await own("keeper.html"));
}
`

// An account whose username isn't its wallet's name: the wallet Tiny, made
// into the account Second. It opens again by itself after signing in, in the
// small window, the full page and the website (without the extension).
const extensionNameSteps = `
const small = async () => {
  await open("small.html");
  await until("!!document.getElementById('main')", "the small window");
  for (let i = 0; i < 150; i++) {
    const t = await ev("document.getElementById('main').innerText.replace(/\\s+/g, ' ')");
    if (/Signed out here|^Couldn't|Dollars/.test(t) && !(await ev("document.getElementById('main').classList.contains('old')"))) return await ev("document.getElementById('title').textContent") + ": " + t;
    await sleep(200);
  }
  return "nothing";
};
const reopened = async () => {
  await send("Page.reload", {}, page); await sleep(500);
  await until("window.castlekeepWallet && (typeof S === 'object' && S && S.chain || document.getElementById('bwStatus') && document.getElementById('bwStatus').classList.contains('bad'))", "the page to open again");
  return ev("document.getElementById('bwShade') ? document.getElementById('bwUser').value + ': ' + document.getElementById('bwStatus').textContent : 'open'");
};
const signIn = async () => {
  await until("window.castlekeepWallet && document.getElementById('bwIn') && !document.getElementById('bwIn').hidden && !document.getElementById('bwUser').disabled", "the sign-in screen");
  await ev("document.querySelector('[data-bwtab=in]').click()");
  await type("bwUser", "second"); await type("bwPass", "a long sign-up password"); await press("bwIn");
  await until(opened, "the account's wallet");
};
// old: the wallet Second's file and name as an older version left them.
const old = key => "(() => { const k = Object.keys(localStorage).find(k => k.endsWith('accounts/wallet-second.json')), f = JSON.parse(localStorage.getItem(k)), was = f.Name;"
  + " f.Name = 'Tiny'; localStorage.setItem(k, JSON.stringify(f)); localStorage.setItem('" + key + "', 'Tiny'); return was; })()";
async function run(out) {
  await type("bwServerIn", server); await press("bwServer");
  await until("window.castlekeepExtension.server === '" + server + "' && !!window.castlekeepWallet", "the wallet");
  await ev("document.querySelector('[data-bwtab=local]').click()");
  await type("bwName", "Tiny"); await ev("document.getElementById('bwName').form.requestSubmit()", true);
  await until(opened + " && S.walletSats > 0", "the wallet's first coins");
  await ev("castlekeepMakeAccount('Second', 'a long sign-up password').then(() => 1)");
  out.made = await reopened();
  await ev("document.getElementById('outBtn').click()"); await ev("document.getElementById('bwOutGo').click()"); await sleep(500);
  await signIn();
  out.kept = await ev("localStorage.getItem('ck-account@' + castlekeepExtension.host)");
  out.beside = await small(); await close("small.html"); // the full page has the wallet
  await see("index.html"); out.again = await reopened();
  await close("index.html"); await gone("index.html", 5);
  out.alone = await small(); await close("small.html"); // the hidden page has it
  // The watchtower is restarting just as the wallet opens (a server's update
  // does that): it opens, and the account stays signed in.
  await close("keeper.html"); await gone("keeper.html", 5); await fetch(server + "/test-tower?away=1");
  out.away = await small(); out.awayKept = await ev("localStorage.getItem('ck-account@' + castlekeepExtension.host)");
  await close("small.html"); await fetch(server + "/test-tower");

  // What versions before 1.1.1 left: the wallet still goes by its old name, and
  // that was kept instead of the username. Both are put right.
  await close("keeper.html"); await gone("keeper.html", 5);
  await open("manifest.json"); await until("location.pathname === '/manifest.json' && document.readyState === 'complete'", "a page of it without the wallet");
  out.old = await ev(old("ck-account@" + server.replace("http://", ""))); await close("manifest.json");
  out.healed = await small();
  await click("#full"); await gone("small.html", 5); await see("index.html"); await until(opened, "the full page");
  out.who = await ev("S.who + ' ' + document.title");
  out.healedKept = await ev("localStorage.getItem('ck-account@' + castlekeepExtension.host)");

  // On the website.
  await send("Target.createTarget", {url: server + "/"}); await sleep(300);
  const web = (await send("Target.getTargets")).targetInfos.find(t => t.type === "page" && t.url.startsWith(server));
  page = (await send("Target.attachToTarget", {targetId: web.targetId, flatten: true})).sessionId;
  await send("Runtime.enable", {}, page);
  await signIn(); out.web = await reopened();
  await send("Page.navigate", {url: server + "/version"}, page); await until("location.pathname === '/version'", "a page without the wallet");
  out.webOld = await ev(old("ck-account"));
  await send("Page.navigate", {url: server + "/"}, page); await sleep(500);
  await until(opened, "the website with the wallet's old name");
  out.webKept = await ev("localStorage.getItem('ck-account')"); out.webWho = await ev("S.who + ' ' + document.title");
}
`

func TestExtensionAccountName(t *testing.T) {
	var out struct {
		Made, Kept, Beside, Again, Alone, Away, AwayKept, Old, Healed, HealedKept, Who, Web, WebOld, WebKept, WebWho string
		Errors                                                                                                       []string
	}
	inExtension(t, extensionNameSteps, &out)
	for _, c := range []struct{ what, got, want string }{
		{"the page after making the account", out.Made, "open"},
		{"the name kept at sign-in", out.Kept, "Second"},
		{"the page after signing in", out.Again, "open"},
		{"the name kept while the watchtower restarts", out.AwayKept, "Second"},
		{"the name put right", out.HealedKept, "Second"},
		{"the website after signing in", out.Web, "open"},
		{"the wallet's name in its file", out.Old, "Second"},
		{"the wallet's name in its file on the website", out.WebOld, "Second"},
		{"the full page's names", out.Who, "Second Castlekeep: Second, Bitcoin"},
		{"the website's names", out.WebWho, "Second Castlekeep: Second, Bitcoin"},
		{"the name put right on the website", out.WebKept, "Second"},
	} {
		if c.got != c.want {
			t.Errorf("%s: %q, not %q", c.what, c.got, c.want)
		}
	}
	for what, got := range map[string]string{"beside the full page": out.Beside, "alone": out.Alone, "with the wallet's name kept": out.Healed} {
		if !strings.HasPrefix(got, "Second: ") || !strings.Contains(got, "Bitcoin") {
			t.Errorf("the small window %s: %q", what, got)
		}
	}
	if len(out.Errors) > 0 {
		t.Errorf("errors in its pages: %q", out.Errors)
	}
}

func TestExtensionInBrowser(t *testing.T) {
	var out struct {
		ID, Plain, Nobody, Line, Kept, Other string
		Acts, Errors, Wordy                  []string
		Upd                                  bool
		States, Explained                    int
	}
	host := inExtension(t, extensionSteps, &out)
	switch {
	case out.ID != extensionID():
		t.Fatalf("the browser calls it %s, not %s", out.ID, extensionID())
	case !strings.Contains(out.Plain, "https://"):
		t.Fatalf("a server without encryption: %q", out.Plain)
	case !strings.Contains(out.Nobody, "no Castlekeep server"):
		t.Fatalf("no server there: %q", out.Nobody)
	case strings.Join(out.Acts, " ") != "ok ok ok":
		t.Fatalf("locking, mining and selling: %q", out.Acts)
	case !strings.Contains(out.Line, host):
		t.Fatalf("the Account page says %q", out.Line)
	case out.Upd:
		t.Fatal("it says its server runs another version, and it's the same")
	case out.States != 2:
		t.Fatalf("after opening again the vault has %d states", out.States)
	case !strings.Contains(out.Kept, "castlekeep:"+host+":accounts/wallet-extra.json"):
		t.Fatalf("it keeps %q", out.Kept)
	case len(out.Wordy) > 0 || out.Explained < 5:
		t.Fatalf("without Test tools the pages still explain: %q (with them: %d texts)", out.Wordy, out.Explained)
	case !strings.HasPrefix(out.Other, "localhost") || !strings.Contains(out.Other, "nobody, true"):
		t.Fatalf("at a server it has no permission for: %q", out.Other)
	case len(out.Errors) > 0:
		t.Fatalf("errors in its page: %q", out.Errors)
	}
}

func TestExtensionSmallWindow(t *testing.T) {
	var out struct {
		ID, First, Name, Plan, Lock, Bought, Before, Cached, Away string
		Keepers, Stays, Rests, Closes, Handed, Same, Locked       bool
		States                                                    int
		User                                                      int64
		Typed, Errors                                             []string
	}
	host := inExtension(t, extensionSmallSteps, &out)
	t.Logf("first: %s\nplan: %s\nend: %s", out.First, out.Plan, out.Bought)
	switch {
	case out.Name != "Tiny" || out.Keepers:
		t.Fatalf("with the full page open it shows %q; a hidden page as well: %v", out.Name, out.Keepers)
	case !strings.Contains(out.Plan, "Total $100.00") || !strings.Contains(out.Plan, "Locked in your vault"):
		t.Fatalf("buying for $100 says %q", out.Plan)
	case len(out.Typed) != 5 || out.Typed[0] != out.Typed[1] || out.Typed[2] != out.Typed[3] || out.Typed[0] == out.Typed[2] || out.Typed[4] != "≈ 0 BTC":
		t.Fatalf("$0,5, $0.5, $1,000, $1000 and 1x are read as %q", out.Typed)
	case out.Lock != "castlekeep-wallet-tiny@"+host:
		t.Fatalf("the wallet runs as %q", out.Lock)
	case !out.Stays:
		t.Fatal("the hidden page closed in the middle of a buy")
	case !strings.HasPrefix(out.Bought, "Bought "):
		t.Fatalf("the buy ended with %q", out.Bought)
	case !out.Rests:
		t.Fatal("the hidden page stays open with nothing to do")
	case !out.Closes || !out.Handed || !out.Same:
		t.Fatalf("the full page took the wallet back: window closed %v, hidden page closed %v, same vault %v", out.Closes, out.Handed, out.Same)
	case !regexp.MustCompile(`^The exchange isn't answering\. Your coins are still yours\. \$1[34]\d,\d{3}\.\d\d `).MatchString(out.Away):
		t.Fatalf("while the exchange is away it shows %q", out.Away)
	case !strings.Contains(out.Before, "cash"):
		t.Fatalf("without a PIN it remembers what it showed last, for the next time: %q", out.Before)
	case out.Cached != "ck-small@"+host+"-buy=btc": // (only the coin that was bought last)
		t.Fatalf("with a PIN it still remembers %q", out.Cached)
	case !out.Locked:
		t.Fatal("locked in the small window, the full page stays open")
	case len(out.Errors) > 0:
		t.Fatalf("errors in its pages: %q", out.Errors)
	}
}

// TestExtensionAlerts swaps in the small window, then closes every page: the
// extension still tells about a price alert, once, and opens the wallet for an
// order that waits.
func TestExtensionAlerts(t *testing.T) {
	var out struct {
		ID, Plan, Swapped, Added, Text, Again, Fill, Off, PinNote string
		Keeper, Slept, Settled, Quiet                             bool
		LTC                                                       int64
		Watch                                                     struct {
			Waiting, Pin, Off bool
			Alerts            []wallet.WAlert
		}
		Errors []string
	}
	inExtension(t, extensionAlertSteps, &out, "ltc")
	t.Logf("swap: %s\nalert: %s\norder: %s", out.Plan, out.Text, out.Fill)
	switch {
	case !strings.Contains(out.Plan, "You get ≈ ") || !strings.Contains(out.Plan, "At least ") || !strings.HasPrefix(out.Swapped, "Swapped 0.005 BTC for ") || out.LTC <= 0:
		t.Fatalf("the swap says %q, then %q (%d in the vault)", out.Plan, out.Swapped, out.LTC)
	case !strings.Contains(out.Added, "Rises to "):
		t.Fatalf("the new alert reads %q", out.Added)
	case !out.Slept || !out.Watch.Waiting || out.Watch.Pin || out.Watch.Off || len(out.Watch.Alerts) != 1:
		t.Fatalf("with every page closed (%v) it looks out for %+v", out.Slept, out.Watch)
	case !regexp.MustCompile(`^Castlekeep price alert: BTC rose to \$[\d,.]+ \(your alert at \$[\d,.]+\)\.$`).MatchString(out.Text):
		t.Fatalf("the price alert says %q", out.Text)
	case !out.Keeper:
		t.Fatal("nobody opened the wallet for the order that waits")
	case !regexp.MustCompile(`Order #\d+ filled: sold 0\.01 BTC at \$`).MatchString(out.Fill):
		t.Fatalf("about the order it says %q", out.Fill)
	case out.Again != "" || !out.Settled:
		t.Fatalf("a minute later it says %q; off the wallet's list: %v", out.Again, out.Settled)
	case out.PinNote != "Castlekeep: Your open orders wait until you unlock Castlekeep.":
		t.Fatalf("with a PIN it says %q", out.PinNote)
	case out.Off != "" || !out.Quiet:
		t.Fatalf("with notifications off it says %q; still looking every minute: %v", out.Off, !out.Quiet)
	case len(out.Errors) > 0:
		t.Fatalf("errors in its pages: %q", out.Errors)
	}
}

// TestExtensionGuards closes every page, and has the exchange start an exit.
func TestExtensionGuards(t *testing.T) {
	var out struct {
		ID, Told, PinGoing, PinBegun string
		PinRegular, Bought           string
		Early                        bool
		Before, Calm, Keeper, Asleep bool
		Alarm                        float64
		Asks                         wallet.Probe
		Going                        []wallet.Probe
		Errors                       []string
	}
	inExtension(t, extensionGuardSteps, &out)
	t.Logf("it asks %s; and says: %s", out.Asks.Ask, out.Told)
	switch {
	case out.Before || out.Alarm != 10:
		t.Fatalf("it looks every %v minutes; with no vault: %v", out.Alarm, out.Before)
	case out.Asks.Going || out.Asks.Kind != "tx" || out.Asks.Name != "Bitcoin":
		t.Fatalf("it asks %+v", out.Asks)
	case !out.Calm:
		t.Fatal("with nothing going on it started the wallet, or said something")
	case !out.Keeper || !strings.Contains(out.Told, "Castlekeep: Your Bitcoin vault is being closed: there's an exit request that this wallet didn't send."):
		t.Fatalf("somebody closes the vault: the wallet started: %v, and it says %q", out.Keeper, out.Told)
	case len(out.Going) != 1 || !out.Going[0].Going:
		t.Fatalf("then it looks out for %+v", out.Going)
	case out.PinGoing != "Your vault is being closed: Unlock Castlekeep, so that your share of your Bitcoin vault is collected.":
		t.Fatalf("with a PIN it says %q", out.PinGoing)
	case out.PinBegun != "Your vault is being closed: Somebody asked to close your Bitcoin vault. Unlock Castlekeep, so that your newest balance counts.":
		t.Fatalf("with a PIN it says %q", out.PinBegun)
	case out.Early || !strings.Contains(out.Bought, "Castlekeep: Regular buy: Bought "):
		t.Fatalf("a regular buy with every page closed: too early: %v; it says %q", out.Early, out.Bought)
	case out.PinRegular != "Castlekeep: It's time for a regular buy. Unlock Castlekeep to let it go ahead.":
		t.Fatalf("for a regular buy with a PIN it says %q", out.PinRegular)
	case !out.Asleep:
		t.Fatal("it started a wallet that needs its PIN")
	case len(out.Errors) > 0:
		t.Fatalf("errors in its pages: %q", out.Errors)
	}
}

// inExtension runs steps in a hidden browser with the extension, reads what
// they leave into out, and answers its server's name. more: its server's
// chains besides Bitcoin.
func inExtension(t *testing.T, steps string, out any, more ...string) string {
	node, err := exec.LookPath("node")
	browser := aBrowser()
	if err != nil || browser == "" {
		t.Skip("needs Node, and Edge or Chrome")
	}
	s := newBrowserSite(t, more...)
	if s.app.source, err = sourceID("."); err != nil {
		t.Fatal(err)
	}
	files, err := extensionFiles(s.dir, s.app.source)
	if err != nil {
		t.Fatal(err)
	}
	// Nobody is there to press Allow when the browser asks, so this copy may
	// talk to 127.0.0.1 from the start.
	files["manifest.json"] = bytes.Replace(files["manifest.json"], []byte("{"), []byte(`{"host_permissions": ["http://127.0.0.1/*"],`), 1)
	tmp := browserFolder(t)
	folder := filepath.Join(tmp, "extension")
	os.Mkdir(folder, 0o755)
	for n, b := range files {
		if err := os.WriteFile(filepath.Join(folder, n), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	driveBrowser(t, tmp, steps, out, 2*time.Minute, node, browser, folder, s.site.URL)
	return strings.TrimPrefix(s.site.URL, "http://")
}

// browserFolder is a folder for a browser's own files. It may hold on to them
// a little longer than the test runs.
func browserFolder(t *testing.T) string {
	tmp, err := os.MkdirTemp("", "castlekeep-browser-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; i < 50 && os.RemoveAll(tmp) != nil; i++ {
			time.Sleep(100 * time.Millisecond)
		}
	})
	return tmp
}

// driveBrowser runs steps in a new browser (extensionDriver) and reads what
// they found into out.
func driveBrowser(t *testing.T, tmp, steps string, out any, most time.Duration, node, browser, extension, server string) {
	t.Helper()
	script := filepath.Join(tmp, "ext.js")
	if err := os.WriteFile(script, []byte(extensionDriver+steps), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, script, browser, extension, filepath.Join(tmp, "profile"), server)
	cmd.Stderr = testLog{t}
	timer := time.AfterFunc(most, func() { cmd.Process.Kill() })
	defer timer.Stop()
	b, err := cmd.Output()
	_, res, ok := strings.Cut(string(b), "RESULT ")
	if err != nil || !ok {
		t.Fatalf("%v\n%s", err, b)
	}
	if err := json.Unmarshal([]byte(res), out); err != nil {
		t.Fatal(err)
	}
}
