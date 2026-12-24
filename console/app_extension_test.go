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
		Icons map[string]string `json:"icons"`
		Back  struct {
			Worker string `json:"service_worker"`
		} `json:"background"`
	}
	if err := json.Unmarshal(files["manifest.json"], &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Permissions)+len(m.Hosts)+len(m.Reachable)+len(m.Scripts) != 0 || m.Outside != nil {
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
	for _, want := range append([]string{m.Back.Worker}, m.Icons["16"], m.Icons["32"], m.Icons["48"], m.Icons["128"]) {
		if len(files[want]) == 0 {
			t.Fatalf("the manifest names %q, which isn't there", want)
		}
	}

	// Its page only uses files of its own, in the order they run in.
	page := string(files["index.html"])
	if regexp.MustCompile(`(?i)<script>|<script [^>]*>[^<]|\son[a-z]+=["']|javascript:|(src|href)="(https?:)?//`).MatchString(page) {
		t.Fatal("the page has a script inside, or something from elsewhere")
	}
	var order []string
	for _, s := range regexp.MustCompile(`<script src="([^"]+)">`).FindAllStringSubmatch(page, -1) {
		order = append(order, s[1])
		if len(files[s[1]]) == 0 {
			t.Fatalf("the page uses %s, which isn't there", s[1])
		}
	}
	if got := strings.Join(order, " "); got != "extension.js boot.js page-1.js page-2.js page-3.js" {
		t.Fatalf("the page's scripts are %s", got)
	}
	if !strings.Contains(page, `<meta name="ck-version" content="0123456789abcdef">`) {
		t.Fatal("the page doesn't know its version")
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
		os.Mkdir(filepath.Join(dir, "web"), 0o755)
		for n, s := range map[string]string{"go.mod": "module x\n", "a.go": "package main\n\nfunc main() {}\n", "web/index.html": "<html>\n</html>\n"} {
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
	for _, dir := range []string{unix, windows} {
		os.Mkdir(filepath.Join(dir, "contract"), 0o755)
	}
	os.WriteFile(filepath.Join(windows, "contract", "p.so"), []byte("\x00\r\n"), 0o644) // (not text: left alone)
	if list, clean, err := unixPages(unix); err != nil {
		t.Fatal(err)
	} else {
		if b, _ := os.ReadFile(list); string(b) != `{"Replace":{}}` {
			t.Fatalf("nothing to change, and it changes %s", b)
		}
		clean()
	}
	list, clean, err := unixPages(windows)
	if err != nil {
		t.Fatal(err)
	}
	var o struct{ Replace map[string]string }
	b, _ := os.ReadFile(list)
	if err := json.Unmarshal(b, &o); err != nil || len(o.Replace) != 1 {
		t.Fatalf("%v: it changes %s", err, b)
	}
	for was, now := range o.Replace {
		if b, _ := os.ReadFile(now); filepath.Base(was) != "index.html" || string(b) != "<html>\n</html>\n" {
			t.Fatalf("%s becomes %q", was, b)
		}
	}
	if clean(); allExist(filepath.Dir(list), filepath.Base(list)) {
		t.Fatal("its copies stay behind")
	}
	os.WriteFile(filepath.Join(unix, "a.go"), []byte("package main\n\nfunc main() { }\n"), 0o644)
	if b, _ := sourceID(unix); a == b {
		t.Fatal("changed source has the same name")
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
	page, other := ownPagesAnd(extensionOrigin(), prog), ownPages(prog)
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

// extensionRunner drives the browser: node ext.js <browser> <extension folder> <profile folder> <server>.
const extensionRunner = `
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
const send = (method, params, sessionId) => new Promise((a, b) => { waits.set(++n, [a, b]); p.stdio[3].write(JSON.stringify({id: n, method, params: params || {}, sessionId}) + "\0"); });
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
(async () => {
  const out = {};
  out.id = (await send("Extensions.loadUnpacked", {path: folder})).id;
  let tab;
  for (let i = 0; i < 100 && !tab; i++) { await sleep(100); tab = (await send("Target.getTargets")).targetInfos.find(t => t.type === "page" && t.url.includes(out.id)); }
  if (!tab) throw new Error("the extension didn't open its page");
  page = (await send("Target.attachToTarget", {targetId: tab.targetId, flatten: true})).sessionId;
  await send("Runtime.enable", {}, page); await send("Log.enable", {}, page);
  await until("document.getElementById('bwServer') && !document.getElementById('bwServer').hidden", "the question which server");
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
  // Another server's wallets are kept apart.
  await ev("localStorage.setItem('ext-server', '" + server.replace("127.0.0.1", "localhost") + "')");
  await send("Page.reload", {}, page); await sleep(500);
  await until("document.getElementById('bwShade') && document.getElementById('bwStatus').textContent !== '' || !document.getElementById('bwIn').hidden", "the other server's start");
  out.other = await ev("castlekeepExtension.host + ': ' + (document.getElementById('bwUser').value || 'nobody') + ', ' + !document.getElementById('bwServer').hidden");
  out.errors = errors;
  console.log("RESULT " + JSON.stringify(out));
})().catch(e => { console.log("FAILED " + e.message + "\n" + errors.join("\n")); process.exitCode = 1; }).finally(async () => {
  await Promise.race([send("Browser.close").catch(() => {}), sleep(3000)]);
  await sleep(500); p.kill(); process.exit();
});
`

func TestExtensionInBrowser(t *testing.T) {
	node, err := exec.LookPath("node")
	browser := aBrowser()
	if err != nil || browser == "" {
		t.Skip("needs Node, and Edge or Chrome")
	}
	s := newBrowserSite(t)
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
	// The browser may hold on to its files a little longer than the test runs.
	tmp, err := os.MkdirTemp("", "castlekeep-extension-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; i < 50 && os.RemoveAll(tmp) != nil; i++ {
			time.Sleep(100 * time.Millisecond)
		}
	})
	folder := filepath.Join(tmp, "extension")
	os.Mkdir(folder, 0o755)
	for n, b := range files {
		if err := os.WriteFile(filepath.Join(folder, n), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	script := filepath.Join(tmp, "ext.js")
	if err := os.WriteFile(script, []byte(extensionRunner), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, script, browser, folder, filepath.Join(tmp, "profile"), s.site.URL)
	cmd.Stderr = testLog{t}
	timer := time.AfterFunc(2*time.Minute, func() { cmd.Process.Kill() })
	defer timer.Stop()
	b, err := cmd.Output()
	_, res, ok := strings.Cut(string(b), "RESULT ")
	if err != nil || !ok {
		t.Fatalf("%v\n%s", err, b)
	}
	var out struct {
		ID, Plain, Nobody, Line, Kept, Other string
		Acts, Errors                         []string
		Upd                                  bool
		States                               int
	}
	if err := json.Unmarshal([]byte(res), &out); err != nil {
		t.Fatal(err)
	}
	host := strings.TrimPrefix(s.site.URL, "http://")
	switch {
	case out.ID != extensionID():
		t.Fatalf("the browser calls it %s, not %s", out.ID, extensionID())
	case !strings.Contains(out.Plain, "https://"):
		t.Fatalf("a server without encryption: %q", out.Plain)
	case !strings.Contains(out.Nobody, "no Castlekeep server"):
		t.Fatalf("no server there: %q", out.Nobody)
	case strings.Join(out.Acts, " ") != "ok ok ok":
		t.Fatalf("locking, mining and selling: %q", out.Acts)
	case !strings.Contains(out.Line, "extension") || !strings.Contains(out.Line, host):
		t.Fatalf("the Account page says %q", out.Line)
	case out.Upd:
		t.Fatal("it says its server runs another version, and it's the same")
	case out.States != 2:
		t.Fatalf("after opening again the vault has %d states", out.States)
	case !strings.Contains(out.Kept, "castlekeep:"+host+":accounts/wallet-extra.json"):
		t.Fatalf("it keeps %q", out.Kept)
	case !strings.HasPrefix(out.Other, "localhost") || !strings.Contains(out.Other, "nobody, true"):
		t.Fatalf("at a server it has no permission for: %q", out.Other)
	case len(out.Errors) > 0:
		t.Fatalf("errors in its page: %q", out.Errors)
	}
}
