  // The start screen: sign in, a new account, a wallet without one, a backup.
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
