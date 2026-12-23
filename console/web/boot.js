// Castlekeep browser wallet (test networks only). go run . web adds this to
// the usual wallet page. It loads the wallet program, built to run in the
// browser (castlekeep.wasm), into the page, asks which wallet to open, and
// sends the page's /api/... calls to that wallet instead of to a program on
// the computer. The wallet's keys are made and kept in this browser's own
// storage; they are never sent to the server.
(() => {
  "use strict";
  window.castlekeepBrowser = true;
  const LAST = "ck-wallet"; // the wallet opened last in this browser (without an account)
  const ACCT = "ck-account"; // the account signed in on this browser (watchtower_accounts.go)
  const OUT = "ck-signed-out"; // why the page was stopped: another device signed in
  const realFetch = window.fetch.bind(window);
  let started, dead = false;
  const ready = new Promise(r => { started = r; });
  const loaded = new Promise(r => { window.castlekeepLoaded = r; });

  // The page's own calls go to the wallet in this page; the rest as usual.
  window.fetch = (input, init) => {
    const url = typeof input === "string" ? input : (input && input.url) || "";
    const path = url.startsWith(location.origin) ? url.slice(location.origin.length) : url;
    if (!path.startsWith("/api/")) return realFetch(input, init);
    return ready.then(() => {
      if (dead) throw new Error("The wallet in this page stopped.");
      return window.castlekeepWallet.api((init && init.method) || "GET", path, (init && init.body) || "");
    }).then(r => new Response(r.body, {status: r.status, headers: {"Content-Type": r.type || "application/json"}}));
  };

  const valid = n => /^[A-Za-z0-9_-]{1,32}$/.test(n);
  const last = () => { try { return localStorage.getItem(LAST) || ""; } catch (e) { return ""; } };
  const remember = n => { try { n ? localStorage.setItem(LAST, n) : localStorage.removeItem(LAST); } catch (e) {} };
  const account = () => { try { return localStorage.getItem(ACCT) || ""; } catch (e) { return ""; } };
  const rememberAcct = n => { try { n ? localStorage.setItem(ACCT, n) : localStorage.removeItem(ACCT); } catch (e) {} };
  const validUser = n => /^[A-Za-z0-9_-]{3,24}$/.test(n);
  // The watchtower's answers come as "The watchtower said: ..."; on the start screen the server is the one speaking.
  const msgOf = e => String(e && e.message ? e.message : e).replace(/^The watchtower said: /, "");
  // A few words about this device, so another device can say where the account is signed in.
  const device = () => {
    const u = navigator.userAgent;
    const b = /Edg\//.test(u) ? "Edge" : /OPR\//.test(u) ? "Opera" : /Firefox\//.test(u) ? "Firefox" : /Chrome\//.test(u) ? "Chrome" : /Safari\//.test(u) ? "Safari" : "a browser";
    const o = /Android/.test(u) ? "Android" : /iPhone|iPad/.test(u) ? "iPhone or iPad" : /Windows/.test(u) ? "Windows" : /Mac OS/.test(u) ? "a Mac" : /Linux/.test(u) ? "Linux" : "";
    return o ? `${b} on ${o}` : b;
  };
  const esc = s => String(s).replace(/[&<>"']/g, c => ({"&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;"}[c]));
  const $ = id => document.getElementById(id);

  // Load Go's loader, then the wallet.
  const loadScript = src => new Promise((ok, fail) => {
    const s = document.createElement("script");
    s.src = src; s.onload = ok; s.onerror = () => fail(new Error("Couldn't load " + src + "."));
    document.head.appendChild(s);
  });
  const boot = loadScript("wasm_exec.js").then(async () => {
    const go = new Go();
    let inst;
    try {
      inst = await WebAssembly.instantiateStreaming(realFetch("castlekeep.wasm"), go.importObject);
    } catch (e) {
      const r = await realFetch("castlekeep.wasm");
      if (!r.ok) throw new Error("The server didn't send the wallet (" + r.status + "). Reload in a minute.");
      inst = await WebAssembly.instantiate(await r.arrayBuffer(), go.importObject);
    }
    go.run(inst.instance).finally(() => { dead = true; });
    await loaded;
  });

  // ------------------------------------------------------------ the start screen
  const css = `
.bw-shade{position:fixed;inset:0;z-index:1000;background:var(--paper);overflow:auto;display:flex;align-items:flex-start;justify-content:center;padding:8vh 18px 40px}
.bw-card{width:100%;max-width:440px;background:var(--panel);border:1px solid var(--rule);border-radius:10px;padding:26px 26px 20px}
.bw-card h1{font:600 30px/1.1 var(--display, inherit);margin:0 0 6px}
.bw-card h2{font-size:15px;margin:18px 0 8px}
.bw-lede{margin:0 0 14px;color:var(--steel)}
.bw-card label{display:block;font-weight:600;margin:14px 0 6px}
.bw-card input[type=text],.bw-card input[type=password]{flex:1;min-width:0;font:inherit;color:inherit;background:var(--card);border:1px solid var(--rule);border-radius:6px;padding:8px 10px}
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

  function screen() {
    const st = document.createElement("style");
    st.textContent = css;
    document.head.appendChild(st);
    const d = document.createElement("div");
    d.className = "bw-shade"; d.id = "bwShade";
    d.innerHTML = `<div class="bw-card" role="dialog" aria-modal="true" aria-labelledby="bwTitle">
  <h1 id="bwTitle">Castlekeep</h1>
  <p class="bw-lede">Trade from a vault the exchange can't empty. Test networks only: the coins have no value.</p>
  <div class="seg bw-tabs" role="tablist" aria-label="How to open a wallet" id="bwTabs">
    <button type="button" role="tab" data-bwtab="in" aria-selected="true" aria-pressed="true">Sign in</button>
    <button type="button" role="tab" data-bwtab="up" aria-selected="false" aria-pressed="false">New account</button>
    <button type="button" role="tab" data-bwtab="local" aria-selected="false" aria-pressed="false">No account</button>
  </div>
  <form id="bwIn" data-bwpane="in" novalidate>
    <label for="bwUser">Username</label>
    <div class="field"><input type="text" id="bwUser" maxlength="24" autocomplete="username" spellcheck="false" autocapitalize="off"></div>
    <label for="bwPass">Password</label>
    <div class="field"><input type="password" id="bwPass" autocomplete="current-password" spellcheck="false"></div>
    <div id="bwTwoBox" hidden>
      <label for="bwTwo">Code from your authenticator app</label>
      <div class="field"><input type="text" id="bwTwo" inputmode="numeric" autocomplete="one-time-code" maxlength="7" spellcheck="false" placeholder="6 digits"></div>
      <p class="hint">Lost your phone? <button class="link" type="button" id="bwTwoLost">Use your recovery code</button> instead; that turns two-step sign-in off.</p>
    </div>
    <button class="btn primary block" type="submit">Sign in</button>
    <p class="hint"><button class="link" type="button" id="bwForgot">Forgot your password?</button></p>
  </form>
  <form id="bwRec" data-bwpane="rec" novalidate hidden>
    <h2>Reset your password</h2>
    <p class="hint">Type the recovery code you were shown when you made the account, and a new password. Your wallet stays as it was.</p>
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
    <p class="hint">3 to 24 letters, digits, - and _. Yours alone on this server; not case-sensitive.</p>
    <label for="bwNP1">Password <span class="muted small">(at least 12 characters)</span></label>
    <div class="field"><input type="password" id="bwNP1" autocomplete="new-password" spellcheck="false"></div>
    <label for="bwNP2">The same password again</label>
    <div class="field"><input type="password" id="bwNP2" autocomplete="new-password" spellcheck="false"></div>
    <button class="btn primary block" type="submit">Create account</button>
    <p class="hint">The server keeps your wallet locked with your password and gets a new copy after every change, so you can sign in on any device (one at a time). The password never leaves this page. Use a long one, for example four random words: anyone who copies the server's data can try passwords on their own computer, and whoever guesses yours has your wallet's keys.</p>
  </form>
  <div id="bwCodeBox" hidden>
    <h2>Your recovery code</h2>
    <p class="bw-code" id="bwCodeText"></p>
    <p class="hint">If you forget your password, this code is the only way back into your account: the server can't reset it. Write it down, or keep the file somewhere safe. It's shown only now (you can make a new one later on the Account page).</p>
    <div class="field" style="flex-wrap:wrap;margin-top:10px"><button class="btn mini" type="button" id="bwCodeCopy">Copy</button><button class="btn mini" type="button" id="bwCodeSave">Download as a file</button></div>
    <label class="bw-check"><input type="checkbox" id="bwCodeOk"> I've kept my recovery code somewhere safe</label>
    <button class="btn primary block" type="button" id="bwCodeGo" disabled>Open my wallet</button>
  </div>
  <div data-bwpane="local" hidden>
  <div id="bwPick" hidden><h2>Your wallets in this browser</h2><div class="bw-list" id="bwList"></div><h2>Or start a new one</h2></div>
  <form id="bwForm" novalidate>
    <label for="bwName" id="bwNameLabel">Your wallet's name</label>
    <div class="field"><input type="text" id="bwName" maxlength="32" autocomplete="off" spellcheck="false" placeholder="e.g. sam"><button class="btn primary" type="submit" id="bwGo">Start</button></div>
    <p class="hint">Letters, digits, - and _. It's only a label: other people can use the same name. Without an account the wallet is only in this browser: keep a backup.</p>
  </form>
  <p class="hint"><button class="link" type="button" id="bwLoad">Load a backup</button><input type="file" id="bwFile" accept=".json,application/json" hidden>
    · <button class="link" type="button" id="bwSrv">Restore from the server</button></p>
  <form id="bwRestore" novalidate hidden>
    <h2>Restore from the server</h2>
    <p class="hint">If you turned on <b>Backup on the server</b> in a wallet, its name and password get it back here.</p>
    <label for="bwRName">The wallet's name</label>
    <div class="field"><input type="text" id="bwRName" maxlength="32" autocomplete="username" spellcheck="false"></div>
    <label for="bwRPass">Its backup password</label>
    <div class="field"><input type="password" id="bwRPass" autocomplete="current-password" spellcheck="false"><button class="btn primary" type="submit">Restore</button></div>
  </form>
  </div>
  <p class="bw-status" id="bwStatus" role="status" aria-live="polite"></p>
  <p class="hint" id="bwOther" hidden><button class="link" type="button" id="bwOtherGo">Sign in to an account instead</button></p>
  <p class="hint bw-keys">Your wallet runs inside this page. Its keys are made here and never sent to the server unlocked, so the exchange can't move your coins on its own.</p>
</div>`;
    document.body.appendChild(d);
    for (const b of document.querySelectorAll("[data-bwtab]")) b.onclick = () => tab(b.dataset.bwtab);
    $("bwIn").onsubmit = e => { e.preventDefault(); signIn(); };
    $("bwUp").onsubmit = e => { e.preventDefault(); signUp(); };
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
    $("bwRestore").onsubmit = e => { e.preventDefault(); restoreServer($("bwRName").value.trim(), $("bwRPass").value); };
  }

  // tab shows one of the start screen's panes: in, up, rec, local.
  function tab(t) {
    for (const b of document.querySelectorAll("[data-bwtab]")) {
      const on = b.dataset.bwtab === t || (t === "rec" && b.dataset.bwtab === "in");
      b.setAttribute("aria-selected", String(on)); b.setAttribute("aria-pressed", String(on));
    }
    for (const p of document.querySelectorAll("[data-bwpane]")) p.hidden = p.dataset.bwpane !== t;
    if (t === "local") showPick();
    say("");
    const first = {in: $("bwUser").value ? "bwPass" : "bwUser", up: "bwNUser", local: "bwName"}[t];
    if (first) setTimeout(() => $(first).focus(), 0);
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
    $("bwOtherGo").disabled = false; // the way out of a wallet that opens by itself
    if (!on) $("bwCodeGo").disabled = !$("bwCodeOk").checked;
  }

  // ------------------------------------------------------------ accounts
  // One tab per wallet: two copies of the same wallet would trip over each other.
  async function lockTab(key, what) {
    if (!navigator.locks || lockRelease) return;
    const got = await new Promise(res => navigator.locks.request("castlekeep-" + key.toLowerCase(), {ifAvailable: true},
      lock => lock ? new Promise(release => { lockRelease = release; res(true); }) : res(false)));
    if (!got) throw new Error(`${what} is already open in another tab of this browser. Use that tab, or close it and try again.`);
  }
  // opened: the wallet is running; the page takes over. acct: it belongs to an account.
  let openName = "", openAcct = false, leaving = false;
  function opened(name, acct) {
    openName = name; openAcct = !!acct;
    document.title = "Castlekeep: " + name;
    $("bwShade").remove();
    showBox();
    started();
  }
  // Another device signed in (app_browser_js.go's watch): back to the start screen, saying why.
  window.castlekeepElsewhere = msg => {
    try { sessionStorage.setItem(OUT, JSON.stringify({msg, user: account()})); } catch (e) {}
    location.reload();
  };

  async function signIn() {
    const user = $("bwUser").value.trim(), pass = $("bwPass").value;
    if (!validUser(user)) { say("Type your username: 3 to 24 letters, digits, - and _.", "bad"); $("bwUser").focus(); return; }
    if (!pass) { say("Type your password.", "bad"); $("bwPass").focus(); return; }
    // Two-step sign-in (watchtower_twostep.go): the box shows once the server asks for a code.
    const code = $("bwTwoBox").hidden ? "" : $("bwTwo").value.replace(/[\s-]/g, "");
    if (!$("bwTwoBox").hidden && !/^\d{6}$/.test(code)) { say("Type the 6-digit code your authenticator app shows for Castlekeep.", "bad"); $("bwTwo").focus(); return; }
    await accountGo(user, "Signing in…", () => window.castlekeepWallet.signIn(user, pass, location.origin, device(), t => say(t, "busy"), code));
  }
  async function recover() {
    const user = $("bwRUser").value.trim(), code = $("bwCode").value.trim(), p1 = $("bwRP1").value, p2 = $("bwRP2").value;
    if (!validUser(user)) { say("Type your username.", "bad"); $("bwRUser").focus(); return; }
    if (code.replace(/[-\s]/g, "").length !== 20) { say("A recovery code has 20 letters and digits.", "bad"); $("bwCode").focus(); return; }
    if ([...p1].length < 12) { say("Use a new password of at least 12 characters.", "bad"); $("bwRP1").focus(); return; }
    if (p1 !== p2) { say("The two new passwords aren't the same.", "bad"); $("bwRP2").focus(); return; }
    await accountGo(user, "Checking the recovery code…", () => window.castlekeepWallet.recover(user, code, p1, location.origin, device(), t => say(t, "busy")), "Your password is changed.");
  }
  // accountGo signs in (fn) and opens the wallet.
  async function accountGo(user, first, fn, done) {
    lockForm(true);
    say(first, "busy");
    try {
      await boot;
      await lockTab("account-" + user, "This account");
      const r = await fn();
      rememberAcct(r.name); remember("");
      opened(r.name, true);
      const note = [done, r.elsewhere ? `${r.name} was signed in on ${r.elsewhere} (since ${r.since}); that device is signed out now.` : "",
        r.twoStepOff ? "Two-step sign-in is off now, since you used your recovery code. Turn it on again on the Account page." : ""].filter(Boolean).join(" ");
      if (note) setTimeout(() => window.toast ? window.toast(note, false, 12000) : alert(note), 1500);
    } catch (e) {
      if (lockRelease) { lockRelease(); lockRelease = null; }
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
      if (!(await window.castlekeepWallet.accountFree(user, location.origin))) throw new Error(`The username ${user} is taken. Pick another.`);
      await lockTab("account-" + user, "This account");
      say("Making your wallet…", "busy");
      const r = await window.castlekeepWallet.signUp(user, p1, location.origin, device(), t => say(t, "busy"));
      rememberAcct(r.name); remember("");
      // Show the recovery code once, before the wallet opens.
      for (const p of document.querySelectorAll("[data-bwpane]")) p.hidden = true;
      $("bwTabs").hidden = true;
      $("bwCodeBox").hidden = false;
      $("bwCodeText").textContent = r.code;
      say("Account made. One more step.");
      lockForm(false);
      $("bwCodeOk").onchange = () => { $("bwCodeGo").disabled = !$("bwCodeOk").checked; };
      $("bwCodeCopy").onclick = async () => {
        try { await navigator.clipboard.writeText(r.code); say("Copied. Paste it somewhere safe."); } catch (e) { say("Couldn't copy: select the code and copy it.", "bad"); }
      };
      $("bwCodeSave").onclick = () => {
        const text = `Castlekeep recovery code (test networks only)\n\nServer: ${location.host}\nUsername: ${r.name}\nRecovery code: ${r.code}\n\nIf you forget your password, choose "Forgot your password?" on the sign-in screen and type this code. Anyone with it and your username can take over your account.\n`;
        const a = document.createElement("a");
        a.href = URL.createObjectURL(new Blob([text], {type: "text/plain"}));
        a.download = `castlekeep-recovery-${r.name}.txt`;
        document.body.appendChild(a); a.click(); a.remove();
        setTimeout(() => URL.revokeObjectURL(a.href), 10000);
      };
      $("bwCodeGo").onclick = () => opened(r.name, true);
    } catch (e) {
      if (lockRelease) { lockRelease(); lockRelease = null; }
      lockForm(false);
      say(msgOf(e), "bad");
    }
  }
  // resume opens the account signed in on this browser, unless another
  // device signed in since.
  async function resume(user) {
    lockForm(true);
    say(`Opening ${user}'s wallet…`, "busy");
    try {
      await boot;
      await lockTab("account-" + user, "This account");
      const name = await window.castlekeepWallet.resume(user, location.origin, t => say(t, "busy"));
      opened(name, true);
    } catch (e) {
      if (lockRelease) { lockRelease(); lockRelease = null; }
      lockForm(false);
      const m = msgOf(e);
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
  let lockRelease = null;
  async function open(name) {
    if (!valid(name)) {
      say("Use only letters, digits, - and _ in the name (up to 32).", "bad");
      $("bwName").focus();
      return;
    }
    lockForm(true);
    say("Loading the wallet (a few MB, quicker next time)…", "busy");
    try {
      await boot;
      await lockTab("wallet-" + name, `${name}'s wallet`);
      say("Connecting to the server…", "busy");
      const shown = await window.castlekeepWallet.start(name, location.origin, text => say(text, "busy"));
      if (leaving) return;
      remember(shown); rememberAcct("");
      opened(shown);
    } catch (e) {
      if (lockRelease) { lockRelease(); lockRelease = null; }
      lockForm(false);
      say(e && e.message ? e.message : String(e), "bad");
      showPick();
    }
  }

  async function loadBackup(file) {
    lockForm(true);
    say("Reading the backup…", "busy");
    try {
      const text = await file.text();
      await boot;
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
      let r;
      try {
        r = await window.castlekeepWallet.restoreServer(name, password, location.origin, false);
      } catch (e) {
        if (!e || e.message !== "exists") throw e;
        if (!confirm(`This browser already has a different wallet called ${name}. Replace it with the backup from the server?\n\nThe wallet here is lost unless you have a backup of it.`)) {
          lockForm(false); say("");
          return;
        }
        say("Unlocking the backup again…", "busy");
        r = await window.castlekeepWallet.restoreServer(name, password, location.origin, true);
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
    window.castlekeepMakeAccount = async (user, pass) => {
      const r = await window.castlekeepWallet.makeAccount(user, pass, location.origin, device());
      rememberAcct(r.name); remember("");
      openName = r.name; openAcct = true;
      return r;
    };
  }

  // leave goes back to the start screen, ready to sign in. A wallet without
  // an account stays in this browser; name (if any) is the one to mention there.
  function leave(name) {
    leaving = true;
    remember("");
    try { if (name) sessionStorage.setItem(OUT, JSON.stringify({left: name})); } catch (e) {}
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
        location.reload();
      } catch (e) {
        busy = false;
        for (const b of d.querySelectorAll("button")) b.disabled = false;
        $("bwOutStatus").className = "bw-status bad"; $("bwOutStatus").textContent = msgOf(e);
      }
    };
    d.showModal();
  }

  document.addEventListener("DOMContentLoaded", () => {
    screen();
    let out = null;
    try { out = JSON.parse(sessionStorage.getItem(OUT) || "null"); sessionStorage.removeItem(OUT); } catch (e) {}
    const user = account(), name = last();
    if (out && out.left) {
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
      say("Opening " + name + "'s wallet…", "busy");
      open(name);
    } else {
      tab("in");
      say("Loading the wallet (a few MB, quicker next time)…", "busy");
      boot.then(() => say(""), e => say(msgOf(e) + " Reload the page to try again.", "bad"));
    }
  });
})();
