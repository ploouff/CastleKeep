// Castlekeep browser wallet (test networks only). go run . web adds this to
// the usual wallet page. It loads the wallet program, built to run in the
// browser (castlekeep.wasm), into the page, asks which wallet to open, and
// sends the page's /api/... calls to that wallet instead of to a program on
// the computer. The wallet's keys are made and kept in this browser's own
// storage; they are never sent to the server. In the browser extension
// (web/extension.js) this file and the wallet are on the computer already, and
// the server is the one picked there.
(() => {
  "use strict";
  window.castlekeepBrowser = true;
  const EXT = window.castlekeepExtension || null;
  const SERVER = EXT ? EXT.server : location.origin, HOST = EXT ? EXT.host : location.host;
  const AT = EXT ? "@" + HOST : ""; // the extension keeps each server's apart
  const LAST = "ck-wallet" + AT; // the wallet opened last in this browser (without an account)
  const ACCT = "ck-account" + AT; // the account signed in on this browser (watchtower_accounts.go)
  const OUT = "ck-signed-out"; // why the page was stopped: another device signed in
  const realFetch = window.fetch.bind(window);
  let started, dead = false;
  const ready = new Promise(r => { started = r; });
  let unlocked = Promise.resolve(), setUnlocked = null; // while the page is locked with the PIN, its calls wait
  const loaded = new Promise(r => { window.castlekeepLoaded = r; });

  // The page's own calls go to the wallet in this page; the rest as usual.
  window.fetch = (input, init) => {
    const url = typeof input === "string" ? input : (input && input.url) || "";
    const path = url.startsWith(location.origin) ? url.slice(location.origin.length) : url;
    if (!path.startsWith("/api/")) return realFetch(input, init);
    return ready.then(() => unlocked).then(() => {
      if (dead) throw new Error("The wallet in this page stopped.");
      return window.castlekeepWallet.api((init && init.method) || "GET", path, (init && init.body) || "");
    }).finally(() => { if (EXT && init && init.method === "POST") EXT.soon(); }).then(r => new Response(r.body, {status: r.status, headers: {"Content-Type": r.type || "application/json"}}));
  };

  const valid = n => /^[A-Za-z0-9_-]{1,32}$/.test(n);
  const last = () => { try { return localStorage.getItem(LAST) || ""; } catch (e) { return ""; } };
  const remember = n => { try { n ? localStorage.setItem(LAST, n) : localStorage.removeItem(LAST); } catch (e) {} };
  const account = () => { try { return localStorage.getItem(ACCT) || ""; } catch (e) { return ""; } };
  // Versions before this one could keep the name of the account's wallet
  // instead of the username. Then it's the account here whose wallet has that
  // name (extension.js does the same for the extension).
  function mendAcct() {
    const name = account().toLowerCase(), found = [];
    if (!name) return;
    try {
      for (let i = 0; i < localStorage.length; i++) {
        const key = localStorage.key(i), m = /^castlekeep:(?:testnets\/)?accounts\/wallet-(.+)\.json$/.exec(key);
        if (!m || /-old-\d+$/.test(m[1])) continue;
        if (m[1] === name) return;
        const f = JSON.parse(localStorage.getItem(key)), p = f.pin || {}, user = p.user || f.Backup && f.Backup.User;
        if (user && String(p.name || f.Name).toLowerCase() === name) found.push(user);
      }
    } catch (e) {}
    if (found.length === 1) rememberAcct(found[0]);
  }
  const rememberAcct = n => { try { n ? localStorage.setItem(ACCT, n) : localStorage.removeItem(ACCT); } catch (e) {} };
  const validUser = n => /^[A-Za-z0-9_-]{3,24}$/.test(n);
  // The watchtower's answers come as "The watchtower said: ..."; on the start screen the server is the one speaking.
  const msgOf = e => String(e && e.message ? e.message : e).replace(/^The watchtower said: /, "");
  // A few words about this device, so another device can say where the account is signed in.
  const device = () => {
    const u = navigator.userAgent;
    const b = /Edg\//.test(u) ? "Edge" : /OPR\//.test(u) ? "Opera" : /Firefox\//.test(u) ? "Firefox" : /Chrome\//.test(u) ? "Chrome" : /Safari\//.test(u) ? "Safari" : "a browser";
    const o = /Android/.test(u) ? "Android" : /iPhone|iPad/.test(u) ? "iPhone or iPad" : /Windows/.test(u) ? "Windows" : /Mac OS/.test(u) ? "a Mac" : /Linux/.test(u) ? "Linux" : "";
    return (o ? `${b} on ${o}` : b) + (EXT ? " (extension)" : "");
  };
  const esc = s => String(s).replace(/[&<>"']/g, c => ({"&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;"}[c]));
  const $ = id => document.getElementById(id);

  // Load Go's loader, then the wallet.
  const loadScript = src => new Promise((ok, fail) => {
    const s = document.createElement("script");
    s.src = src; s.onload = ok; s.onerror = () => fail(new Error("Couldn't load " + src + "."));
    document.head.appendChild(s);
  });
  // The page names the newest ones, so the browser can keep them (app_web.go).
  const newest = name => { const l = document.querySelector(`link[rel=preload][href^="${name}?v="]`); return l ? l.getAttribute("href") : name; };
  const boot = loadScript(newest("wasm_exec.js")).then(async () => {
    const go = new Go();
    let inst;
    try {
      inst = await WebAssembly.instantiateStreaming(realFetch(newest("castlekeep.wasm")), go.importObject);
    } catch (e) {
      const r = await realFetch("castlekeep.wasm");
      if (!r.ok) throw new Error("The server didn't send the wallet (" + r.status + "). Reload in a minute.");
      inst = await WebAssembly.instantiate(await r.arrayBuffer(), go.importObject);
    }
    go.run(inst.instance).finally(() => { dead = true; });
    await loaded;
  });

  const LOADING = "Loading the wallet (a few MB, quicker next time)…";
  let booted = false, bootNo = ""; // the wallet's program is here; or why not

  // ------------------------------------------------------------ the start screen
  const css = `
.bw-shade{position:fixed;inset:0;z-index:1000;background:var(--paper);overflow:auto;display:flex;align-items:flex-start;justify-content:center;padding:8vh 18px 40px}
.bw-card{width:100%;max-width:440px;background:var(--panel);border:1px solid var(--rule);border-radius:10px;padding:26px 26px 20px}
.bw-card h1{font:600 30px/1.1 var(--display, inherit);margin:0 0 6px}
.bw-card h2{font-size:15px;margin:18px 0 8px}
.bw-lede{margin:0 0 14px;color:var(--steel)}
.bw-card label{display:block;font-weight:600;margin:14px 0 6px}
.bw-card input[type=text],.bw-card input[type=password]{flex:1;min-width:0;font:inherit;color:inherit;background:var(--card);border:1px solid var(--field);border-radius:6px;padding:8px 10px}
.bw-list{display:flex;flex-direction:column;gap:6px}
.bw-list .btn{text-align:left}
.bw-status{min-height:1.4em;margin:12px 0 0;font-size:14px}
.bw-status.bad{color:var(--red)}
.bw-busy .bw-status::before{content:"";display:inline-block;width:.8em;height:.8em;margin-right:.5em;vertical-align:-1px;border:2px solid currentColor;border-right-color:transparent;border-radius:50%;animation:bw-spin .8s linear infinite}
@keyframes bw-spin{to{transform:rotate(360deg)}}
.bw-keys{border-top:1px solid var(--rule-soft);margin-top:16px;padding-top:12px}
.bw-tabs{display:flex;margin:4px 0 6px}.bw-tabs button{flex:1}
.bw-card form .btn.primary.block{width:100%;margin-top:14px}
.bw-code{font:600 22px/1.3 ui-monospace,Consolas,monospace;letter-spacing:.04em;text-align:center;background:var(--card);border:1px dashed var(--rule);border-radius:8px;padding:14px 8px;margin:10px 0;user-select:all;word-break:break-all}
.bw-out{width:min(440px,calc(100vw - 28px));box-sizing:border-box;background:var(--panel);color:inherit;border:1px solid var(--rule);border-radius:10px;padding:22px 24px}
.bw-out::backdrop{background:rgba(10,18,26,.55)}
.bw-out h2{font:600 20px/1.2 var(--display, inherit);margin:0 0 8px}
.bw-out p{margin:0 0 10px}
.bw-out .field{flex-wrap:wrap;margin-top:14px}
.bw-check{display:flex;gap:8px;align-items:flex-start;font-weight:400 !important;margin-top:12px !important}
@media (max-width:480px){
  .bw-shade{padding:14px 10px 32px}
  .bw-card{padding:20px 16px 16px}
  .bw-card h1{font-size:26px}
  .bw-tabs button{padding:8px 3px;font-size:14px}
  .bw-card input[type=text],.bw-card input[type=password]{font-size:16px}
  .bw-code{font-size:19px}
}`;

  // cover puts the start screen over the page, which the keyboard and screen
  // readers can't reach meanwhile; uncover takes it away again.
  let covered = [];
  function uncover() {
    $("bwShade").remove();
    for (const e of covered) e.inert = false;
    covered = [];
  }
  function screen() {
    if (!$("bwCss")) {
      const st = document.createElement("style");
      st.id = "bwCss"; st.textContent = css;
      document.head.appendChild(st);
    }
    const d = document.createElement("div");
    d.className = "bw-shade"; d.id = "bwShade";
    d.innerHTML = `<div class="bw-card" role="dialog" aria-modal="true" aria-labelledby="bwTitle">
  <h1 id="bwTitle">Castlekeep</h1>
  <p class="bw-lede tt">Trade from a vault the exchange can't empty. Test networks only: the coins have no value.</p>
  <p class="bw-lede plain">Test networks only: the coins have no value.</p>
  <p id="bwAsk" style="margin:0 0 14px;overflow-wrap:anywhere" hidden></p>
  <div class="seg bw-tabs" role="tablist" aria-label="How to open a wallet" id="bwTabs">
    <button type="button" role="tab" data-bwtab="in" aria-selected="true">Sign in</button>
    <button type="button" role="tab" data-bwtab="up" aria-selected="false" tabindex="-1">New account</button>
    <button type="button" role="tab" data-bwtab="local" aria-selected="false" tabindex="-1">No account</button>
  </div>
  <form id="bwServer" data-bwpane="server" novalidate hidden>
    <h2>Which server?</h2>
    <label for="bwServerIn">Server address</label>
    <div class="field"><input type="text" id="bwServerIn" maxlength="200" autocomplete="off" autocapitalize="off" spellcheck="false" placeholder="castlekeep.example.com"></div>
    <button class="btn primary block" type="submit">Connect</button>
    <p class="hint tt">The address you were given, or the one of the wallet page you use now. Your browser then asks whether this extension may talk to it.</p>
    <p class="hint" id="bwServerNo" hidden><button class="link" type="button" id="bwServerBack">Keep the server I have</button></p>
  </form>
  <h2 id="bwOpening" data-bwpane="open" hidden></h2>
  <form id="bwIn" data-bwpane="in" novalidate>
    <label for="bwUser">Username</label>
    <div class="field"><input type="text" id="bwUser" maxlength="24" autocomplete="username" spellcheck="false" autocapitalize="off"></div>
    <label for="bwPass">Password</label>
    <div class="field"><input type="password" id="bwPass" autocomplete="current-password" spellcheck="false"></div>
    <div id="bwTwoBox" hidden>
      <label for="bwTwo">Code from your authenticator app</label>
      <div class="field"><input type="text" id="bwTwo" inputmode="numeric" autocomplete="one-time-code" maxlength="7" spellcheck="false" placeholder="6 digits"></div>
      <p class="hint"><span class="tt">Lost your phone? </span><button class="link" type="button" id="bwTwoLost">Use your recovery code</button><span class="tt"> instead; that turns two-step sign-in off.</span></p>
    </div>
    <button class="btn primary block" type="submit">Sign in</button>
    <p class="hint"><button class="link" type="button" id="bwForgot">Forgot your password?</button></p>
  </form>
  <form id="bwPin" data-bwpane="pin" novalidate hidden>
    <h2 id="bwPinWho">Locked</h2>
    <label for="bwPinIn">PIN</label>
    <div class="field"><input type="password" id="bwPinIn" maxlength="64" autocomplete="off" spellcheck="false" autocapitalize="off"></div>
    <button class="btn primary block" type="submit">Unlock</button>
    <p class="hint"><button class="link" type="button" id="bwPinLost">Forgot your PIN?</button></p>
  </form>
  <form id="bwRec" data-bwpane="rec" novalidate hidden>
    <h2>Reset your password</h2>
    <p class="hint tt">Type the recovery code you were shown when you made the account, and a new password. Your wallet stays as it was.</p>
    <label for="bwRUser">Username</label>
    <div class="field"><input type="text" id="bwRUser" maxlength="24" autocomplete="username" spellcheck="false" autocapitalize="off"></div>
    <label for="bwCode">Recovery code</label>
    <div class="field"><input type="text" id="bwCode" maxlength="40" autocomplete="off" spellcheck="false" autocapitalize="characters" placeholder="ABCDE-FGH23-JKLMN-PQRS4"></div>
    <label for="bwRP1">New password <span class="muted small">(at least 12 characters)</span></label>
    <div class="field"><input type="password" id="bwRP1" autocomplete="new-password" spellcheck="false"></div>
    <label for="bwRP2">The new password again</label>
    <div class="field"><input type="password" id="bwRP2" autocomplete="new-password" spellcheck="false"></div>
    <button class="btn primary block" type="submit">Reset and sign in</button>
    <p class="hint"><button class="link" type="button" id="bwBack">Back to sign in</button></p>
  </form>
  <form id="bwUp" data-bwpane="up" novalidate hidden>
    <label for="bwNUser">Username</label>
    <div class="field"><input type="text" id="bwNUser" maxlength="24" autocomplete="username" spellcheck="false" autocapitalize="off" placeholder="e.g. sam"></div>
    <p class="hint tt">3 to 24 letters, digits, - and _. Yours alone on this server; not case-sensitive.</p>
    <label for="bwNP1">Password <span class="muted small">(at least 12 characters)</span></label>
    <div class="field"><input type="password" id="bwNP1" autocomplete="new-password" spellcheck="false"></div>
    <label for="bwNP2">The same password again</label>
    <div class="field"><input type="password" id="bwNP2" autocomplete="new-password" spellcheck="false"></div>
    <button class="btn primary block" type="submit">Create account</button>
    <p class="hint tt">The server keeps your wallet locked with your password and gets a new copy after every change, so you can sign in on any device (one at a time). The password never leaves this page. Use a long one, for example four random words: anyone who copies the server's data can try passwords on their own computer, and whoever guesses yours has your wallet's keys.</p>
  </form>
  <div id="bwCodeBox" hidden>
    <h2>Your recovery code</h2>
    <p class="bw-code" id="bwCodeText"></p>
    <p class="hint tt">If you forget your password, this code is the only way back into your account: the server can't reset it. Write it down, or keep the file somewhere safe. It's shown only now (you can make a new one later on the Account page).</p>
    <p class="hint plain">Shown only now. It's the only way back in if you forget your password.</p>
    <div class="field" style="flex-wrap:wrap;margin-top:10px"><button class="btn mini" type="button" id="bwCodeCopy">Copy</button><button class="btn mini" type="button" id="bwCodeSave">Download as a file</button></div>
    <label class="bw-check"><input type="checkbox" id="bwCodeOk"> I've kept my recovery code somewhere safe</label>
    <button class="btn primary block" type="button" id="bwCodeGo" disabled>Open my wallet</button>
  </div>
  <div data-bwpane="local" hidden>
  <div id="bwPick" hidden><h2>Your wallets in this browser</h2><div class="bw-list" id="bwList"></div><h2>Or start a new one</h2></div>
  <form id="bwForm" novalidate>
    <label for="bwName" id="bwNameLabel">Your wallet's name</label>
    <div class="field"><input type="text" id="bwName" maxlength="32" autocomplete="off" spellcheck="false" placeholder="e.g. sam"><button class="btn primary" type="submit" id="bwGo">Start</button></div>
    <p class="hint tt">Letters, digits, - and _. It's only a label: other people can use the same name. Without an account the wallet is only in this browser: keep a backup.</p>
    <p class="hint plain">Only in this browser: keep a backup.</p>
  </form>
  <p class="hint"><button class="link" type="button" id="bwLoad">Load a backup</button><input type="file" id="bwFile" accept=".json,application/json" hidden>
    · <button class="link" type="button" id="bwSrv">Restore from the server</button></p>
  <form id="bwRestore" novalidate hidden>
    <h2>Restore from the server</h2>
    <p class="hint tt">If you turned on <b>Backup on the server</b> in a wallet, its name and password get it back here.</p>
    <label for="bwRName">The wallet's name</label>
    <div class="field"><input type="text" id="bwRName" maxlength="32" autocomplete="username" spellcheck="false"></div>
    <label for="bwRPass">Its backup password</label>
    <div class="field"><input type="password" id="bwRPass" autocomplete="current-password" spellcheck="false"><button class="btn primary" type="submit">Restore</button></div>
  </form>
  </div>
  <p class="bw-status" id="bwStatus" role="status" aria-live="polite"></p>
  <p class="hint" id="bwOther" hidden><button class="link" type="button" id="bwOtherGo">Sign in to an account instead</button></p>
  <p class="hint" id="bwAgree" hidden>By making one you accept the <a data-paper="terms">terms</a>. See also <a data-paper="privacy">privacy</a>.</p>
  <p class="hint" id="bwAbout" hidden><button class="link" type="button" id="bwAboutGo">What is Castlekeep?</button></p>
  <p class="hint" id="bwAt" hidden>Server: <b id="bwAtHost"></b> · <button class="link" type="button" id="bwAtGo">Use another</button></p>
  <p class="hint tt bw-keys">Your wallet runs inside this page. Its keys are made here and never sent to the server unlocked, so the exchange can't move your coins on its own.</p>
</div>`;
    covered = [...document.body.children].filter(e => !e.inert && e.id !== "toast");
    for (const e of covered) e.inert = true;
    document.body.appendChild(d);
    const tabs = [...document.querySelectorAll("[data-bwtab]")];
    tabs.forEach((b, i) => {
      b.onclick = () => tab(b.dataset.bwtab);
      b.onkeydown = e => {
        const step = {ArrowRight: 1, ArrowLeft: -1}[e.key], next = step && tabs[(i + step + tabs.length) % tabs.length];
        if (next) { e.preventDefault(); tab(next.dataset.bwtab, true); next.focus(); }
      };
    });
    papers(d);
    askedFor($("bwAsk"), "");
    if (EXT) {
      $("bwServer").onsubmit = e => { e.preventDefault(); pickServer(); };
      $("bwServerBack").onclick = () => location.reload();
      $("bwAtHost").textContent = HOST;
      $("bwAtGo").onclick = () => leave("", {server: true});
    }
    $("bwIn").onsubmit = e => { e.preventDefault(); signIn(); };
    $("bwUp").onsubmit = e => { e.preventDefault(); signUp(); };
    $("bwPin").onsubmit = e => { e.preventDefault(); pinTyped(); };
    $("bwPinLost").onclick = pinLost;
    $("bwRec").onsubmit = e => { e.preventDefault(); recover(); };
    $("bwUser").addEventListener("input", () => { $("bwTwoBox").hidden = true; $("bwTwo").value = ""; });
    $("bwTwoLost").onclick = () => $("bwForgot").click();
    $("bwForgot").onclick = () => { tab("rec"); $("bwRUser").value = $("bwUser").value.trim(); ($("bwRUser").value ? $("bwCode") : $("bwRUser")).focus(); };
    $("bwBack").onclick = () => tab("in");
    $("bwForm").onsubmit = e => { e.preventDefault(); open($("bwName").value.trim()); };
    $("bwLoad").onclick = () => $("bwFile").click();
    $("bwFile").onchange = () => { const f = $("bwFile").files[0]; $("bwFile").value = ""; if (f) loadBackup(f); };
    $("bwSrv").onclick = () => { $("bwRestore").hidden = false; $("bwRName").value = $("bwRName").value || $("bwName").value.trim(); ($("bwRName").value ? $("bwRPass") : $("bwRName")).focus(); };
    $("bwOtherGo").onclick = () => leave("");
    $("bwAboutGo").onclick = front;
    $("bwRestore").onsubmit = e => { e.preventDefault(); restoreServer($("bwRName").value.trim(), $("bwRPass").value); };
  }

  // opening: a wallet that opens by itself, with nothing to fill in meanwhile
  // (an empty sign-in form there looks like being signed out).
  function opening(name) { tab("open"); $("bwOpening").textContent = name; }
  // papers points links at the server's own pages (app_papers.go), in a new tab.
  function papers(el) {
    for (const a of el.querySelectorAll("a[data-paper]")) { a.href = (EXT ? SERVER + "/" : "") + a.dataset.paper; a.target = "_blank"; a.rel = "noopener"; }
  }
  // tab shows one of the start screen's panes: in, up, rec, local, pin, server, open.
  function tab(t, stay) { // stay: the keyboard stays where it is
    for (const b of document.querySelectorAll("[data-bwtab]")) {
      const on = b.dataset.bwtab === t || (t === "rec" && b.dataset.bwtab === "in");
      b.setAttribute("aria-selected", String(on)); b.tabIndex = on ? 0 : -1;
    }
    for (const p of document.querySelectorAll("[data-bwpane]")) p.hidden = p.dataset.bwpane !== t;
    if (t === "local") showPick();
    say("");
    $("bwTabs").hidden = /^(pin|server|open)$/.test(t);
    $("bwAt").hidden = !EXT || t === "server" || !!openName;
    $("bwAgree").hidden = !/^(up|local)$/.test(t) || !SERVER || !!openName;
    $("bwAbout").hidden = !!EXT || !$("ckFront") || !/^(in|up|local)$/.test(t) || !!openName;
    const first = {server: "bwServerIn", in: $("bwUser").value ? "bwPass" : "bwUser", up: "bwNUser", local: "bwName", pin: "bwPinIn"}[t];
    if (first && !stay) setTimeout(() => $(first).focus(), 0);
  }

  // ------------------------------------------------------------ the front page
  // What Castlekeep is, for someone new to the website (web/front.html, which
  // the server puts into the page: app_front.go). The extension has none.
  const COINS = {btc: "Bitcoin", ltc: "Litecoin", eth: "Ethereum", pol: "Polygon", base: "Base", bnb: "BNB Chain", avax: "Avalanche", sol: "Solana"};
  // newcomer: nothing in this browser says that a wallet was ever open here
  // (ck-notice is there from the first wallet on, and stays after signing out).
  function newcomer() {
    try {
      for (let i = 0; i < localStorage.length; i++) if (/^(castlekeep:|ck-(wallet|account|notice)$)/.test(localStorage.key(i))) return false;
      return true;
    } catch (e) { return false; }
  }
  function front() {
    const t = $("ckFront");
    if (EXT || !t || $("fpPage")) return;
    document.body.appendChild(t.content.cloneNode(true));
    const page = $("fpPage"), rest = [...document.body.children].filter(e => e !== page && !e.inert);
    for (const e of rest) e.inert = true; // the Tab key stays on this page
    const shots = () => { for (const i of page.querySelectorAll("[data-shot]")) i.src = `front-${i.dataset.shot}-${document.documentElement.dataset.theme === "dark" ? "dark" : "light"}.webp`; };
    shots();
    askedFor($("fpAsk"), " Create an account or sign in to pay it.");
    addEventListener("ck-theme", shots);
    let timer = 0;
    const close = to => {
      clearInterval(timer);
      removeEventListener("ck-theme", shots);
      page.remove();
      for (const e of rest) e.inert = false;
      tab(to);
      if (!booted) say(LOADING, "busy"); else if (bootNo) say(bootNo, "bad");
    };
    for (const b of page.querySelectorAll("[data-fp]")) b.onclick = () => close(b.dataset.fp);
    // The drawing: what opens the vault, in three cases.
    const picks = [...page.querySelectorAll("button[data-now]")];
    const pick = b => { for (const x of picks) { x.setAttribute("aria-checked", String(x === b)); x.tabIndex = x === b ? 0 : -1; } $("fpDraw").dataset.now = b.dataset.now; };
    pick(picks[0]);
    picks.forEach((b, i) => {
      b.onclick = () => pick(b);
      b.onkeydown = e => {
        const step = {ArrowDown: 1, ArrowRight: 1, ArrowUp: -1, ArrowLeft: -1}[e.key];
        if (!step) return;
        e.preventDefault();
        const next = picks[(i + step + picks.length) % picks.length];
        pick(next); next.focus();
      };
    });
    const load = () => { if (!document.hidden) prices().catch(() => {}); };
    load();
    timer = setInterval(load, 30000);
    page.focus();
  }
  // askedFor says which payment the link in the address asks for
  // (wallet_requests.go): it waits there until a wallet is open.
  function askedFor(p, then) {
    const l = p && window.ckPayLink && ckPayLink(location.hash);
    if (!l) return;
    const who = document.createElement("b"), what = document.createElement("b");
    who.textContent = l.to.length > 24 ? l.to.slice(0, 10) + "…" + l.to.slice(-6) : l.to;
    what.textContent = /^usd/.test(l.coin) ? "$" + l.amount : (l.amount + " " + l.coin.toUpperCase()).trim();
    p.append(who, l.amount ? " asks for " : " asks for a payment", ...(l.amount ? [what] : []), (l.text ? " (" + l.text + ")" : "") + "." + then);
    p.hidden = false;
  }
  // prices fills the front page's list; without an answer it stays away.
  async function prices() {
    const r = await realFetch("exchange/v1/markets", {method: "POST", headers: {"Content-Type": "application/json"}, body: "{}"});
    if (!r.ok) return;
    const list = ((await r.json()).Coins || []).filter(c => COINS[c.Chain] && c.Price > 0);
    if (!$("fpCoins") || !list.length) return;
    $("fpCoins").innerHTML = list.map(c => {
      const now = c.Price / 1e6, ch = c.Open24 > 0 ? (c.Price / c.Open24 - 1) * 100 : 0;
      const p = "$" + now.toLocaleString("en-US", now >= 1 ? {minimumFractionDigits: 2, maximumFractionDigits: 2} : {maximumSignificantDigits: 4});
      const up = ch >= 0, way = Math.abs(ch) < .005 ? "" : ` <span class="${up ? "up" : "down"}"><span class="vh">${up ? "up" : "down"}</span><span aria-hidden="true">${up ? "▲" : "▼"}</span> ${Math.abs(ch).toFixed(2)}%</span>`;
      return `<li><span class="fp-ic">${coinIcon(c.Chain, 32)}</span><b>${COINS[c.Chain]}</b><span>${p}${way}</span></li>`;
    }).join("");
    $("fpPricesN").textContent = list.every(c => c.Live) ? "Real-world prices, with the change over 24 hours. The coins you trade here are test coins." : "Test prices, with the change over 24 hours.";
    $("fpPrices").hidden = false;
  }

  function say(text, kind) {
    const s = $("bwStatus");
    if (!s) return;
    s.textContent = text || "";
    s.className = "bw-status" + (kind === "bad" ? " bad" : "");
    $("bwShade").classList.toggle("bw-busy", kind === "busy");
  }
  function lockForm(on) {
    for (const el of document.querySelectorAll("#bwShade button, #bwShade input")) el.disabled = on;
    $("bwOtherGo").disabled = $("bwAtGo").disabled = false; // the ways out of a wallet that opens by itself
    if (!on) $("bwCodeGo").disabled = !$("bwCodeOk").checked;
  }

  // askServer asks which server the extension's wallet trades at; pickServer
  // starts again there. Each server's wallets stay in the extension.
  function askServer(why) {
    lockForm(false);
    tab("server");
    $("bwServerIn").value = SERVER ? HOST : "";
    $("bwServerNo").hidden = !SERVER || !!why;
    say(why || "", why ? "bad" : "");
  }
  async function pickServer() {
    const go = EXT.choose($("bwServerIn").value); // (first: the browser only asks right after a click)
    lockForm(true);
    say("Looking for the server…", "busy");
    try { await go; location.reload(); } catch (e) {
      lockForm(false);
      say(msgOf(e), "bad");
      $("bwServerIn").focus();
    }
  }

  // ------------------------------------------------------------ accounts
  // One tab per wallet: two copies of the same wallet would trip over each
  // other. In the extension its small window's wallet makes way for a page
  // (extension-keeper.js); that answers with the PIN if it was typed there.
  let lockRelease = null, held = "", handed = "";
  async function lockTab(key, what) {
    if (!navigator.locks || lockRelease) return;
    key = key.toLowerCase() + AT;
    const take = how => new Promise(res => navigator.locks.request("castlekeep-" + key, how,
      lock => lock ? new Promise(release => { lockRelease = release; held = key; res(true); }) : res(false)).catch(() => res(false)));
    let got = await take({ifAvailable: true});
    if (!got && EXT) {
      const r = await EXT.ask({op: "stop", key}, 3000);
      if (r && r.ok) { handed = r.pin || ""; got = await take({signal: AbortSignal.timeout(15000)}); }
    }
    if (!got) throw new Error(`${what} is already open in another tab of this browser. Use that tab, or close it and try again.`);
  }
  function letGo() {
    if (lockRelease) lockRelease();
    lockRelease = null; held = handed = "";
  }
  // relock: the wallet in this page goes by another name now.
  async function relock(key) {
    const old = lockRelease;
    lockRelease = null;
    try { await lockTab(key, "This wallet"); } catch (e) {}
    if (lockRelease) old && old(); else lockRelease = old;
  }
  // opened: the wallet is running; the page takes over. acct: it belongs to an
  // account, and name is the username.
  let openName = "", openAcct = false, leaving = false;
  function opened(name, acct) {
    openName = name; openAcct = !!acct; handed = "";
    document.title = "Castlekeep: " + name;
    uncover();
    showBox();
    // (the extension first takes alerts off the list that went off while no page was open)
    if (EXT) Promise.race([EXT.watch(window.castlekeepWallet, () => held), new Promise(r => setTimeout(r, 2000))]).then(started);
    else started();
    tellNow();
  }
  const tellNow = () => { if (EXT && held) EXT.tell({op: "now", key: held}); }; // (its small window asks again at once)
  // The extension's small window shows the wallet in this page while it's open here.
  if (EXT) EXT.hear(async m => {
    if (!held || m.key !== held || leaving || dead) return null;
    const wallet = window.castlekeepWallet, locked = !!$("bwShade");
    switch (m.op) {
    case "hello":
      if (!openName) return {who: "tab", state: "opening", text: "Your wallet is opening in its tab."};
      return {who: "tab", state: locked ? "locked" : "open", text: "", name: openName, pinOn: (await wallet.pin("state")).on};
    case "stop": return {ok: false}; // (another tab asks: this one stays)
    case "api":
      if (!openName || locked) return {gone: true};
      if (m.method === "POST") used = Date.now();
      try { return await wallet.api(m.method, m.url, m.body); } catch (e) { return {error: msgOf(e)}; }
    case "fired": // a price alert went off (extension-button.js); a page that already said so answers no
      if (!openName || locked) return null;
      try { return {fired: !!JSON.parse((await wallet.api("POST", "/api/alerts", JSON.stringify({Op: "fired", ID: m.alert, Msg: m.text}))).body).Fired}; } catch (e) { return null; }
    case "used": used = Date.now(); return null;
    case "lock": await lockNow().catch(() => {}); return {ok: true};
    case "unlock":
      if (!unlockNow || !locked) return {state: "open", text: ""};
      try { await unlockNow(m.pin); return {state: "open", text: ""}; } catch (e) { return {state: "locked", text: msgOf(e).replace(/^pin:/, "")}; }
    case "go":
      if (m.chain && window.goChain) window.goChain(m.chain);
      if (window.goPage) window.goPage(m.at);
    }
    return null;
  });
  if (EXT) addEventListener("pagehide", () => { if (held) EXT.tell({op: "bye", key: held}); });
  // Another device signed in (app_browser_js.go's watch): back to the start screen, saying why.
  window.castlekeepElsewhere = msg => {
    try { sessionStorage.setItem(OUT, JSON.stringify({msg, user: account()})); } catch (e) {}
    if (EXT) EXT.unwatch();
    location.reload();
  };

  // ------------------------------------------------------------ the PIN (wallet_pin.go)
  // A wallet with a PIN asks for it when the page opens it (pinOpen: what to do
  // with the PIN), and after "Lock now" or a while unused (the wallet in this
  // page then goes on running behind the lock).
  const IDLE = "ck-pin-idle"; // lock after so many minutes unused; none: only when the page opens
  let pinOpen = null, pinName = "";
  function askPin(name, fn, why) {
    pinOpen = fn; pinName = name;
    lockForm(false);
    tab("pin");
    $("bwPinWho").textContent = name + "'s wallet is locked";
    $("bwPinIn").value = "";
    $("bwOther").hidden = !!openName || account() === name;
    say(why === "Type your PIN." ? "" : why || "", why && why !== "Type your PIN." ? "bad" : "");
  }
  async function pinTyped() {
    const pin = $("bwPinIn").value;
    if (!pin) { say("Type your PIN.", "bad"); $("bwPinIn").focus(); return; }
    await pinOpen(pin);
  }
  // Without the PIN: an account signs in with its password, another wallet
  // comes back from a backup.
  function pinLost() {
    if (openName) { // this page's wallet is running: start again first
      try { sessionStorage.setItem(OUT, JSON.stringify({lost: openName, acct: openAcct})); } catch (e) {}
      location.reload();
      return;
    }
    pinHelp(pinName, account() === pinName);
  }
  function pinHelp(name, acct) {
    if (acct) {
      tab("in");
      $("bwUser").value = name;
      say("Sign in with your password. That takes the PIN off; you can set a new one in Settings.");
      $("bwPass").focus();
    } else {
      tab("local");
      say(`Without the PIN, ${name}'s wallet only opens from a backup: load the file you downloaded, or restore it from the server.`, "bad");
    }
  }
  // lockNow locks the page; the wallet refuses its calls until the PIN is typed
  // (unlockNow), here or in the extension's small window.
  let unlockNow = null;
  async function lockNow() {
    if ($("bwShade")) return;
    await window.castlekeepWallet.pin("lock");
    unlocked = new Promise(r => { setUnlocked = r; });
    for (const d of document.querySelectorAll("dialog[open]")) d.close();
    screen();
    unlockNow = async pin => {
      await window.castlekeepWallet.pin("unlock", pin);
      unlockNow = null;
      uncover();
      used = Date.now();
      setUnlocked();
      tellNow();
    };
    askPin(openName, async pin => {
      lockForm(true); say("Checking…", "busy");
      try { await unlockNow(pin); } catch (e) {
        lockForm(false);
        say(msgOf(e).replace(/^pin:/, ""), "bad");
        $("bwPinIn").select(); $("bwPinIn").focus();
      }
    });
  }
  let used = Date.now();
  const idle = () => { try { return +localStorage.getItem(IDLE) || 0; } catch (e) { return 0; } };
  for (const ev of ["pointerdown", "keydown", "wheel", "touchstart"]) window.addEventListener(ev, () => { used = Date.now(); }, {passive: true, capture: true});
  function idleCheck() {
    if (openName && idle() && Date.now() - used > idle() * 60000 && !$("bwShade")) {
      window.castlekeepWallet.pin("state").then(s => { if (s.on) lockNow(); }).catch(() => {});
    }
  }
  setInterval(idleCheck, 5000);
  document.addEventListener("visibilitychange", () => { if (!document.hidden) idleCheck(); });

  // The page's Settings use these (index.html).
  window.castlekeepPin = {
    state: () => window.castlekeepWallet.pin("state"),
    lock: () => lockNow().catch(e => alert(msgOf(e))),
    idle, setIdle: m => { try { m ? localStorage.setItem(IDLE, m) : localStorage.removeItem(IDLE); } catch (e) {} },
    // ask opens the box to set, change or turn off the PIN, and answers whether it did.
    ask: (op, on) => new Promise(done => {
      const change = op === "set" && on, title = op === "off" ? "Turn off the PIN lock?" : change ? "Change your PIN" : "Set a PIN";
      box("bwPinBox", title, `${op === "off" ? "" : `<p>${openAcct
        ? "This browser asks for it before it opens your wallet. If you forget it, your password opens the wallet instead."
        : "This browser asks for it before it opens your wallet. <b>If you forget it, only a backup gets your coins back:</b> download one first, on the Account page."}</p>`}
  ${on ? `<label for="bwP0">Your PIN now</label><div class="field"><input type="password" id="bwP0" maxlength="64" autocomplete="off"></div>` : ""}
  ${op === "off" ? "" : `<label for="bwP1">New PIN <span class="muted small">(6 or more digits or letters)</span></label><div class="field"><input type="password" id="bwP1" maxlength="64" autocomplete="new-password"></div>
  <label for="bwP2">The same PIN again</label><div class="field"><input type="password" id="bwP2" maxlength="64" autocomplete="new-password"></div>`}`,
        op === "off" ? "Turn off" : "Save", async () => {
          const old = on ? $("bwP0").value : "";
          if (on && !old) { $("bwP0").focus(); throw new Error("Type your PIN now."); }
          if (op === "off") { await window.castlekeepWallet.pin("off", old); return; }
          const p1 = $("bwP1").value, p2 = $("bwP2").value;
          if ([...p1].length < 6) { $("bwP1").focus(); throw new Error("Use at least 6 digits or letters."); }
          if (p1 !== p2) { $("bwP2").focus(); throw new Error("The two PINs aren't the same."); }
          await window.castlekeepWallet.pin("set", old, p1);
          if (EXT) EXT.forget();
        }, done);
    }),
  };
  // Delete my account (index.html's Settings): needs the password, and a code
  // with two-step sign-in on. holds: what the wallet has now, in words.
  window.castlekeepDelete = (twoStep, holds) => new Promise(done => {
    let gone = false;
    box("bwDelBox", `Delete the account ${esc(openName)}?`, `<p>The username, the password and the server's copy of your wallet go for good. You can't sign in on another device any more.</p>
  <label for="bwDPass">Your password</label><div class="field"><input type="password" id="bwDPass" autocomplete="current-password"></div>
  ${twoStep ? `<label for="bwDCode">Code from your authenticator app</label><div class="field"><input type="text" id="bwDCode" inputmode="numeric" autocomplete="one-time-code" maxlength="7"></div>` : ""}
  <label class="bw-check"><input type="checkbox" id="bwDAll"> <span>Also remove the wallet from this browser</span></label>
  <p class="hint" id="bwDWhat"></p>`, "Delete account", async () => {
      const pass = $("bwDPass").value, code = twoStep ? $("bwDCode").value.replace(/[\s-]/g, "") : "";
      if (!pass) { $("bwDPass").focus(); throw new Error("Type your password."); }
      if (twoStep && !/^\d{6}$/.test(code)) { $("bwDCode").focus(); throw new Error("Type the 6-digit code from your app."); }
      const all = $("bwDAll").checked;
      const r = await window.castlekeepWallet.deleteAccount(pass, code, all);
      rememberAcct("");
      if (all) {
        gone = true;
        if (EXT) { EXT.forget(); EXT.unwatch(); }
        try { sessionStorage.setItem(OUT, JSON.stringify({deleted: openName})); } catch (e) {}
        location.reload();
        return;
      }
      remember(r.name); openName = r.name; openAcct = false;
      await relock("wallet-" + r.name);
      document.title = "Castlekeep: " + r.name;
    }, ok => { if (!gone) done(ok ? openName : ""); }, true);
    const what = () => {
      $("bwDWhat").innerHTML = $("bwDAll").checked
        ? `<b>${holds ? "This wallet holds " + esc(holds) + ". It's gone for good" : "The wallet is gone for good"}</b>, unless you have a backup file.`
        : "Your wallet stays in this browser, without an account: your coins and vaults carry on.";
    };
    $("bwDAll").onchange = what; what();
  });
  // box is a small dialog with a status line and two buttons. go does the work
  // (an error is shown and the box stays); done gets whether it worked.
  function box(id, title, inner, label, go, done, danger) {
    if ($(id)) return;
    const d = document.createElement("dialog");
    d.className = "bw-out"; d.id = id; d.setAttribute("aria-labelledby", id + "T");
    d.innerHTML = `<form novalidate><h2 id="${id}T">${title}</h2>${inner}
  <p class="bw-status" role="status" aria-live="polite" style="min-height:0"></p>
  <div class="field"><button class="btn ${danger ? "danger" : "primary"}" type="submit">${label}</button><button class="btn" type="button" data-no>Cancel</button></div></form>`;
    document.body.appendChild(d);
    const st = d.querySelector(".bw-status");
    let busy = false, ok = false;
    const set = on => { busy = on; for (const el of d.querySelectorAll("button, input")) el.disabled = on; };
    d.addEventListener("cancel", e => { if (busy) e.preventDefault(); });
    d.addEventListener("close", () => { d.remove(); done(ok); });
    d.querySelector("[data-no]").onclick = () => d.close();
    d.querySelector("form").onsubmit = async e => {
      e.preventDefault();
      if (busy) return;
      st.className = "bw-status"; st.textContent = "";
      const p = go(); // (reads the boxes before they're turned off)
      set(true); st.textContent = "One moment…";
      try { await p; ok = true; d.close(); } catch (err) {
        const at = document.activeElement;
        set(false);
        st.className = "bw-status bad"; st.textContent = msgOf(err).replace(/^(pin|twostep):/, "").replace(/^The watchtower said: /, "");
        if (d.contains(at)) at.focus();
      }
    };
    d.showModal();
  }

  async function signIn() {
    const user = $("bwUser").value.trim(), pass = $("bwPass").value;
    if (!validUser(user)) { say("Type your username: 3 to 24 letters, digits, - and _.", "bad"); $("bwUser").focus(); return; }
    if (!pass) { say("Type your password.", "bad"); $("bwPass").focus(); return; }
    // Two-step sign-in (watchtower_twostep.go): the box shows once the server asks for a code.
    const code = $("bwTwoBox").hidden ? "" : $("bwTwo").value.replace(/[\s-]/g, "");
    if (!$("bwTwoBox").hidden && !/^\d{6}$/.test(code)) { say("Type the 6-digit code your authenticator app shows for Castlekeep.", "bad"); $("bwTwo").focus(); return; }
    await accountGo(user, "Signing in…", () => window.castlekeepWallet.signIn(user, pass, SERVER, device(), t => say(t, "busy"), code));
  }
  async function recover() {
    const user = $("bwRUser").value.trim(), code = $("bwCode").value.trim(), p1 = $("bwRP1").value, p2 = $("bwRP2").value;
    if (!validUser(user)) { say("Type your username.", "bad"); $("bwRUser").focus(); return; }
    if (code.replace(/[-\s]/g, "").length !== 20) { say("A recovery code has 20 letters and digits.", "bad"); $("bwCode").focus(); return; }
    if ([...p1].length < 12) { say("Use a new password of at least 12 characters.", "bad"); $("bwRP1").focus(); return; }
    if (p1 !== p2) { say("The two new passwords aren't the same.", "bad"); $("bwRP2").focus(); return; }
    await accountGo(user, "Checking the recovery code…", () => window.castlekeepWallet.recover(user, code, p1, SERVER, device(), t => say(t, "busy")), "Your password is changed.");
  }
  // accountGo signs in (fn) and opens the wallet.
  async function accountGo(user, first, fn, done) {
    lockForm(true);
    say(first, "busy");
    try {
      await boot;
      await lockTab("account-" + user, "This account");
      const r = await fn();
      rememberAcct(r.user); remember("");
      if (r.code) { // the recovery code just used is spent: here's the next one
        say(done);
        await showCode(r.user, r.code, "Your new recovery code", "The code you just typed won't work again. If you forget your password once more, you'll need this one instead: write it down, or keep the file somewhere safe. It's shown only now.",
          "The old one is used up. Shown only now.");
        done = "";
      }
      opened(r.user, true);
      const note = [done, r.elsewhere ? `${r.user} was signed in on ${r.elsewhere} (since ${r.since}); that device is signed out now.` : "",
        r.twoStepOff ? "Two-step sign-in is off now, since you used your recovery code. Turn it on again on the Account page." : "",
        r.pinOff ? "The PIN is off now. Set a new one in Settings." : ""].filter(Boolean).join(" ");
      if (note) setTimeout(() => window.toast ? window.toast(note, false, 12000) : alert(note), 1500);
    } catch (e) {
      letGo();
      lockForm(false);
      const m = msgOf(e);
      if (m.startsWith("twostep:")) {
        $("bwTwoBox").hidden = false;
        say(m.slice(8));
        $("bwTwo").focus();
        return;
      }
      say(m, "bad");
      if (!$("bwTwoBox").hidden && /code from the authenticator/.test(m)) { $("bwTwo").select(); $("bwTwo").focus(); }
    }
  }
  async function signUp() {
    const user = $("bwNUser").value.trim(), p1 = $("bwNP1").value, p2 = $("bwNP2").value;
    if (!validUser(user)) { say("Pick a username of 3 to 24 letters, digits, - and _.", "bad"); $("bwNUser").focus(); return; }
    if ([...p1].length < 12) { say("Use a password of at least 12 characters, for example four random words.", "bad"); $("bwNP1").focus(); return; }
    if (p1 !== p2) { say("The two passwords aren't the same.", "bad"); $("bwNP2").focus(); return; }
    lockForm(true);
    say("Checking the username…", "busy");
    try {
      await boot;
      if (!(await window.castlekeepWallet.accountFree(user, SERVER))) throw new Error(`The username ${user} is taken. Pick another.`);
      await lockTab("account-" + user, "This account");
      say("Making your wallet…", "busy");
      const r = await window.castlekeepWallet.signUp(user, p1, SERVER, device(), t => say(t, "busy"));
      rememberAcct(r.name); remember("");
      say("Account made. One more step.");
      await showCode(r.name, r.code);
      opened(r.name, true);
    } catch (e) {
      letGo();
      lockForm(false);
      say(msgOf(e), "bad");
    }
  }
  // showCode shows a recovery code once, and waits until it's kept: only then
  // does the wallet open.
  function showCode(name, code, title, long, short) {
    for (const p of document.querySelectorAll("[data-bwpane]")) p.hidden = true;
    $("bwTabs").hidden = true;
    $("bwCodeBox").hidden = false;
    $("bwCodeText").textContent = code;
    if (title) {
      $("bwCodeBox").querySelector("h2").textContent = title;
      $("bwCodeBox").querySelector(".hint.tt").textContent = long;
      $("bwCodeBox").querySelector(".hint.plain").textContent = short;
    }
    lockForm(false);
    return new Promise(kept => {
      $("bwCodeOk").onchange = () => { $("bwCodeGo").disabled = !$("bwCodeOk").checked; };
      $("bwCodeCopy").onclick = async () => {
        try { await navigator.clipboard.writeText(code); say("Copied. Paste it somewhere safe."); } catch (e) { say("Couldn't copy: select the code and copy it.", "bad"); }
      };
      $("bwCodeSave").onclick = () => {
        const text = `Castlekeep recovery code (test networks only)\n\nServer: ${HOST}\nUsername: ${name}\nRecovery code: ${code}\n\nIf you forget your password, choose "Forgot your password?" on the sign-in screen and type this code. It works once: you get a new one then. Anyone with it and your username can take over your account.\n`;
        const a = document.createElement("a");
        a.href = URL.createObjectURL(new Blob([text], {type: "text/plain"}));
        a.download = `castlekeep-recovery-${name}.txt`;
        document.body.appendChild(a); a.click(); a.remove();
        setTimeout(() => URL.revokeObjectURL(a.href), 10000);
      };
      $("bwCodeGo").onclick = () => kept();
    });
  }
  // resume opens the account signed in on this browser, unless another
  // device signed in since.
  async function resume(user, pin) {
    if (!pin) opening(user);
    lockForm(true);
    say(pin ? "Checking…" : "Opening your wallet…", "busy");
    try {
      await boot;
      await lockTab("account-" + user, "This account");
      await window.castlekeepWallet.resume(user, SERVER, t => say(t, "busy"), pin || handed);
      opened(user, true);
    } catch (e) {
      letGo();
      lockForm(false);
      const m = msgOf(e);
      if (pinError(m)) { askPin(user, p => resume(user, p), m.replace(/^pin:/, "")); return; }
      if (m.startsWith("elsewhere:")) rememberAcct("");
      tab("in");
      $("bwUser").value = user;
      say(m.replace(/^elsewhere:/, ""), "bad");
      $("bwPass").focus();
    }
  }

  async function showPick() {
    let names = [];
    try { await boot; names = await window.castlekeepWallet.wallets(); } catch (e) {}
    $("bwPick").hidden = !names.length;
    $("bwNameLabel").textContent = names.length ? "A name for the new wallet" : "Your wallet's name";
    $("bwList").innerHTML = names.map(n => `<button class="btn" type="button" data-open="${esc(n)}">Open ${esc(n)}'s wallet</button>`).join("");
    for (const b of document.querySelectorAll("[data-open]")) b.onclick = () => open(b.dataset.open);
  }

  // open starts the wallet called name: a new one if this browser has none.
  const pinError = m => /^pin:|^Wrong PIN|^Too many wrong tries:/.test(m);
  async function open(name, pin) {
    if (!valid(name)) {
      say("Use only letters, digits, - and _ in the name (up to 32).", "bad");
      $("bwName").focus();
      return;
    }
    if (!pin) opening(name);
    lockForm(true);
    say(pin ? "Checking…" : "Loading the wallet (a few MB, quicker next time)…", "busy");
    try {
      await boot;
      await lockTab("wallet-" + name, `${name}'s wallet`);
      if (!pin) say("Connecting to the server…", "busy");
      const shown = await window.castlekeepWallet.start(name, SERVER, text => say(text, "busy"), pin || handed);
      if (leaving) return;
      remember(shown); rememberAcct("");
      opened(shown);
    } catch (e) {
      letGo();
      lockForm(false);
      const m = msgOf(e);
      if (pinError(m)) { askPin(name, p => open(name, p), m.replace(/^pin:/, "")); return; }
      tab("local");
      say(m, "bad");
    }
  }

  // alone: before a backup goes in, the small window's wallet stops, so it
  // doesn't save over it.
  async function alone() {
    const running = async () => (await navigator.locks.query()).held.some(l => l.name.startsWith("castlekeep-"));
    if (!EXT || !(await running()) || !(await EXT.ask({op: "stop", any: true}, 3000))) return;
    for (let i = 0; i < 100 && await running(); i++) await new Promise(r => setTimeout(r, 100));
  }

  async function loadBackup(file) {
    lockForm(true);
    say("Reading the backup…", "busy");
    try {
      const text = await file.text();
      await boot;
      await alone();
      let name;
      try {
        name = await window.castlekeepWallet.restore(text, false);
      } catch (e) {
        if (!e || e.message !== "exists") throw e;
        if (!confirm("This browser already has a different wallet with the same name as the backup. Replace it with the backup?\n\nThe wallet here is lost unless you have a backup of it.")) {
          lockForm(false); say("");
          return;
        }
        name = await window.castlekeepWallet.restore(text, true);
      }
      remember(name);
      location.reload();
    } catch (e) {
      lockForm(false);
      say(e && e.message ? e.message : String(e), "bad");
    }
  }

  // restoreServer gets the backup the server's watchtower keeps under a
  // wallet's name and password (watchtower_backup.go) and opens it.
  async function restoreServer(name, password) {
    if (!valid(name)) { say("Type the wallet's name: letters, digits, - and _.", "bad"); $("bwRName").focus(); return; }
    if (!password) { say("Type the backup's password.", "bad"); $("bwRPass").focus(); return; }
    lockForm(true);
    say("Unlocking the backup with the password (a few seconds)…", "busy");
    try {
      await boot;
      await alone();
      let r;
      try {
        r = await window.castlekeepWallet.restoreServer(name, password, SERVER, false);
      } catch (e) {
        if (!e || e.message !== "exists") throw e;
        if (!confirm(`This browser already has a different wallet called ${name}. Replace it with the backup from the server?\n\nThe wallet here is lost unless you have a backup of it.`)) {
          lockForm(false); say("");
          return;
        }
        say("Unlocking the backup again…", "busy");
        r = await window.castlekeepWallet.restoreServer(name, password, SERVER, true);
      }
      remember(r.name);
      say(`Restored ${r.name}'s wallet${r.saved ? " as it was on " + r.saved : ""}. Opening it…`, "busy");
      setTimeout(() => location.reload(), 1200);
    } catch (e) {
      lockForm(false);
      say(e && e.message ? e.message : String(e), "bad");
    }
  }

  // ------------------------------------------------------------ in the page
  function showBox() {
    const box = $("browserBox");
    if (!box) return;
    box.hidden = false;
    $("bwBackup").onclick = async () => {
      try {
        const b = await window.castlekeepWallet.backup();
        const a = document.createElement("a");
        a.href = URL.createObjectURL(new Blob([b.text], {type: "application/json"}));
        a.download = "castlekeep-wallet-" + (b.name || "backup") + ".json";
        document.body.appendChild(a); a.click(); a.remove();
        setTimeout(() => URL.revokeObjectURL(a.href), 10000);
      } catch (e) { alert("Couldn't make the backup: " + (e && e.message ? e.message : e)); }
    };
    // Sign out: at the top of every page, and on the Account page.
    for (const id of ["outBtn", "bwSwitch", "acctOut"]) if ($(id)) { $(id).hidden = false; $(id).onclick = askOut; }
    // The page's "Make this wallet an account" (index.html): from now on this
    // browser opens the account's wallet, which the same wallet has become.
    // The extension says which server it's at; the page says there is one.
    const at = $("extLine"), TT = t => `<span class="tt">${t}</span>`;
    if (at && EXT) {
      at.innerHTML = `${TT("This is the browser extension. ")}Server: <b>${esc(HOST)}</b> · <button class="link" type="button" id="extOther">Use another</button>`;
      $("extOther").onclick = () => leave("", {server: true});
    } else if (at && !/Android|iPhone|iPad/.test(navigator.userAgent)) at.innerHTML = `${TT("Rather keep the wallet's code on your own computer, where the server can't change it? ")}<a href="extension">Get the browser extension</a>`;
    if (at) at.hidden = !at.innerHTML;
    window.castlekeepMakeAccount = async (user, pass) => {
      const r = await window.castlekeepWallet.makeAccount(user, pass, SERVER, device());
      rememberAcct(r.name); remember("");
      openName = r.name; openAcct = true;
      await relock("account-" + r.name);
      return r;
    };
  }

  // leave goes back to the start screen, ready to sign in. A wallet without
  // an account stays in this browser; name (if any) is the one to mention there.
  // to: something else to do there.
  function leave(name, to) {
    leaving = true;
    if (EXT) { EXT.forget(); EXT.unwatch(); }
    if (!to) remember("");
    try { if (name || to) sessionStorage.setItem(OUT, JSON.stringify(to || {left: name})); } catch (e) {}
    location.reload();
  }
  // askOut says what signing out does to this wallet, then does it. An
  // account's wallet is sent to the server and removed from this browser; one
  // without an account only closes.
  function askOut() {
    if ($("bwOutBox")) return;
    const d = document.createElement("dialog"), acct = openAcct, n = esc(openName);
    d.className = "bw-out"; d.id = "bwOutBox"; d.setAttribute("aria-labelledby", "bwOutTitle");
    d.innerHTML = acct ? `<h2 id="bwOutTitle">Sign out of ${n}?</h2>
  <p>The newest copy of your wallet goes to the server, then it's removed from this browser. Sign in with your password to use it again, here or on another device.</p>`
      : `<h2 id="bwOutTitle">Sign out of ${n}'s wallet?</h2>
  <p>This wallet has no account, so there's no password for it. It stays in this browser: to open it again, pick <b>No account</b> on the start screen. Anyone who uses this browser can open it too.</p>
  <p>To use it on other devices, make it an account first.</p>`;
    d.innerHTML += `<p class="bw-status" id="bwOutStatus" role="status" aria-live="polite" style="min-height:0"></p>
  <div class="field"><button class="btn primary" type="button" id="bwOutGo">Sign out</button>${acct ? "" : `<button class="btn" type="button" id="bwOutMake">Make it an account</button>`}<button class="btn" type="button" id="bwOutNo">Cancel</button></div>`;
    document.body.appendChild(d);
    let busy = false;
    d.addEventListener("cancel", e => { if (busy) e.preventDefault(); });
    d.addEventListener("close", () => d.remove());
    $("bwOutNo").onclick = () => d.close();
    if (!acct) $("bwOutMake").onclick = () => { d.close(); location.hash = "#/account"; setTimeout(() => { if ($("acctMakeForm").hidden) $("acctMake").click(); $("amUser").focus(); }, 100); };
    $("bwOutGo").onclick = async () => {
      if (!acct) { leave(openName); return; }
      busy = true;
      for (const b of d.querySelectorAll("button")) b.disabled = true;
      $("bwOutStatus").className = "bw-status"; $("bwOutStatus").textContent = "Sending the newest copy to the server…";
      try {
        await window.castlekeepWallet.signOut();
        rememberAcct("");
        if (EXT) { EXT.forget(); EXT.unwatch(); }
        location.reload();
      } catch (e) {
        busy = false;
        for (const b of d.querySelectorAll("button")) b.disabled = false;
        $("bwOutStatus").className = "bw-status bad"; $("bwOutStatus").textContent = msgOf(e);
      }
    };
    d.showModal();
  }

  document.addEventListener("DOMContentLoaded", async () => {
    screen();
    let out = null;
    try { out = JSON.parse(sessionStorage.getItem(OUT) || "null"); sessionStorage.removeItem(OUT); } catch (e) {}
    if (EXT) EXT.which(); else mendAcct();
    const user = account(), name = last();
    if (EXT && (!SERVER || out && out.server)) {
      askServer();
    } else if (EXT && !(await EXT.allowed())) {
      askServer(`Your browser doesn't let the extension talk to ${HOST} any more. Press Connect and allow it.`);
    } else if (out && out.lost) {
      pinHelp(out.lost, out.acct);
      boot.catch(e => say(msgOf(e) + " Reload the page to try again.", "bad"));
    } else if (out && out.deleted) {
      tab("in");
      say(`The account ${out.deleted} is deleted, and its wallet is gone from this browser.`);
      boot.catch(e => say(msgOf(e) + " Reload the page to try again.", "bad"));
    } else if (out && out.left) {
      tab("in");
      say(`Signed out. ${out.left}'s wallet is still in this browser, under No account.`);
      boot.catch(e => say(msgOf(e) + " Reload the page to try again.", "bad"));
    } else if (out) {
      // Another device signed in: say so, and don't open the wallet again by itself.
      rememberAcct("");
      tab("in");
      $("bwUser").value = out.user || "";
      say(out.msg, "bad");
      boot.catch(e => say(msgOf(e) + " Reload the page to try again.", "bad"));
    } else if (validUser(user)) {
      resume(user);
    } else if (valid(name)) {
      tab("local");
      $("bwName").value = name;
      $("bwOther").hidden = false;
      open(name);
    } else {
      tab("in");
      say(LOADING, "busy");
      boot.then(() => { booted = true; say(""); }, e => { booted = true; bootNo = msgOf(e) + " Reload the page to try again."; say(bootNo, "bad"); });
      if (newcomer()) front();
    }
  });
})();
