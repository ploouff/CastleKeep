// Castlekeep browser wallet (test networks only). go run . web adds this to
// the usual wallet page. It loads the wallet program, built to run in the
// browser (castlekeep.wasm), into the page, asks which wallet to open, and
// sends the page's /api/... calls to that wallet instead of to a program on
// the computer. The wallet's keys are made and kept in this browser's own
// storage; they are never sent to the server.
(() => {
  "use strict";
  window.castlekeepBrowser = true;
  const LAST = "ck-wallet"; // the wallet opened last in this browser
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
.bw-keys{border-top:1px solid var(--rule-soft);margin-top:16px;padding-top:12px}`;

  function screen() {
    const st = document.createElement("style");
    st.textContent = css;
    document.head.appendChild(st);
    const d = document.createElement("div");
    d.className = "bw-shade"; d.id = "bwShade";
    d.innerHTML = `<div class="bw-card" role="dialog" aria-modal="true" aria-labelledby="bwTitle">
  <h1 id="bwTitle">Castlekeep</h1>
  <p class="bw-lede">Trade from a vault the exchange can't empty. Test networks only: the coins have no value.</p>
  <div id="bwPick" hidden><h2>Your wallets in this browser</h2><div class="bw-list" id="bwList"></div><h2>Or start a new one</h2></div>
  <form id="bwForm" novalidate>
    <label for="bwName" id="bwNameLabel">Your wallet's name</label>
    <div class="field"><input type="text" id="bwName" maxlength="32" autocomplete="off" spellcheck="false" placeholder="e.g. sam"><button class="btn primary" type="submit" id="bwGo">Start</button></div>
    <p class="hint">Letters, digits, - and _. It's only a label: other people can use the same name.</p>
  </form>
  <p class="bw-status" id="bwStatus" role="status" aria-live="polite"></p>
  <p class="hint bw-keys">Your wallet runs inside this page. Its keys are made and kept in this browser and never sent to the server, so the exchange can't move your coins on its own.
    <button class="link" type="button" id="bwLoad">Load a backup</button><input type="file" id="bwFile" accept=".json,application/json" hidden>
    · <button class="link" type="button" id="bwSrv">Restore from the server</button></p>
  <form id="bwRestore" novalidate hidden>
    <h2>Restore from the server</h2>
    <p class="hint">If you turned on <b>Backup on the server</b> in a wallet, its name and password get it back here.</p>
    <label for="bwRName">The wallet's name</label>
    <div class="field"><input type="text" id="bwRName" maxlength="32" autocomplete="username" spellcheck="false"></div>
    <label for="bwRPass">Its backup password</label>
    <div class="field"><input type="password" id="bwRPass" autocomplete="current-password" spellcheck="false"><button class="btn primary" type="submit">Restore</button></div>
  </form>
</div>`;
    document.body.appendChild(d);
    $("bwForm").onsubmit = e => { e.preventDefault(); open($("bwName").value.trim()); };
    $("bwLoad").onclick = () => $("bwFile").click();
    $("bwFile").onchange = () => { const f = $("bwFile").files[0]; $("bwFile").value = ""; if (f) loadBackup(f); };
    $("bwSrv").onclick = () => { $("bwRestore").hidden = false; $("bwRName").value = $("bwRName").value || $("bwName").value.trim(); ($("bwRName").value ? $("bwRPass") : $("bwRName")).focus(); };
    $("bwRestore").onsubmit = e => { e.preventDefault(); restoreServer($("bwRName").value.trim(), $("bwRPass").value); };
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
      // One tab per wallet: two copies of the same wallet would trip over each other.
      if (navigator.locks && !lockRelease) {
        const got = await new Promise(res => navigator.locks.request("castlekeep-wallet-" + name.toLowerCase(), {ifAvailable: true},
          lock => lock ? new Promise(release => { lockRelease = release; res(true); }) : res(false)));
        if (!got) throw new Error(`${name}'s wallet is already open in another tab of this browser. Use that tab, or close it and try again.`);
      }
      say("Connecting to the server…", "busy");
      const shown = await window.castlekeepWallet.start(name, location.origin, text => say(text, "busy"));
      remember(shown);
      document.title = "Castlekeep: " + shown;
      $("bwShade").remove();
      showBox();
      started();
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
  // wallet's name and password (split_backup.go) and opens it.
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
    $("bwSwitch").onclick = () => { remember(""); location.reload(); };
  }

  document.addEventListener("DOMContentLoaded", () => {
    screen();
    const name = last();
    if (valid(name)) {
      $("bwName").value = name;
      say("Opening " + name + "'s wallet…", "busy");
      open(name);
    } else {
      say("Loading the wallet (a few MB, quicker next time)…", "busy");
      boot.then(() => { say(""); showPick(); $("bwName").focus(); },
        e => say((e && e.message ? e.message : String(e)) + " Reload the page to try again.", "bad"));
    }
  });
})();
