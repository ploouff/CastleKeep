// Castlekeep browser extension (test networks only): the wallet behind the
// small window (extension-small.js). A browser closes such a window at every
// click beside it, so the wallet runs here, in a page of the extension that
// isn't shown, and what it was doing goes on. The wallet only runs in one
// place: when the full page opens it, this page hands it over and closes. It
// also closes ten minutes after the small window was last open, unless the
// wallet still has something to do (wallet/rest.go). The extension's button
// script opens it by itself when an order needs the wallet, or a vault does
// (extension-button.js; for a vault it closes after two minutes).
// What the wallet has to say while the small window is closed goes out as
// notifications of the browser.
(async () => {
  "use strict";
  const X = window.castlekeepExtension, W = X.which(), MIN = 60000, LONG = location.hash === "#guard" ? 2 : 10;
  const IDLE = "ck-pin-idle"; // as in boot.js: lock after so many minutes unused
  const sleep = ms => new Promise(r => setTimeout(r, ms));
  const msgOf = e => String(e && e.message ? e.message : e).replace(/^The watchtower said: /, "");
  // state: opening, pin (its file needs the PIN), open, locked, busy (another
  // page has it and doesn't answer), out (signed in elsewhere), failed.
  let state = "opening", text = "", name = W.name, pinOn = false, pin = "";
  let seen = Date.now(), used = Date.now(), doing = 0, stopping = false, release = null, watched = false;

  const now = () => X.tell({op: "now", key: W.key}); // (the small window asks again at once)
  const loaded = new Promise(r => { window.castlekeepLoaded = r; });
  const boot = (async () => {
    await new Promise((ok, fail) => {
      const s = document.createElement("script");
      s.src = "wasm_exec.js"; s.onload = ok; s.onerror = () => fail(new Error("Couldn't load the wallet."));
      document.head.appendChild(s);
    });
    const go = new Go();
    const got = await WebAssembly.instantiateStreaming(fetch("castlekeep.wasm"), go.importObject)
      .catch(async () => WebAssembly.instantiate(await (await fetch("castlekeep.wasm")).arrayBuffer(), go.importObject));
    go.run(got.instance).finally(() => { state = "failed"; text = "The wallet stopped."; });
    await loaded;
  })();

  // The same lock as the full page's (boot.js, lockTab).
  const take = () => new Promise(res => navigator.locks.request("castlekeep-" + W.key, {ifAvailable: true},
    lock => lock ? new Promise(r => { release = r; res(true); }) : res(false)));
  const letGo = () => { if (release) { release(); release = null; } };

  async function open(typed) {
    if (state !== "busy") { state = "opening"; text = ""; }
    try {
      await boot;
      if (!release && !(await take())) { state = "busy"; text = "Your wallet is open in a tab that isn't answering."; return; }
      state = "opening"; text = "";
      const say = t => { text = t; }, wallet = window.castlekeepWallet;
      if (W.acct) await wallet.resume(W.name, X.server, say, typed || ""); // (shown by its username)
      else {
        // (never a new one: that's for the full page)
        if (!(await wallet.wallets()).some(n => n.toLowerCase() === W.name.toLowerCase())) throw new Error(`${W.name}'s wallet isn't in this browser any more.`);
        name = await wallet.start(W.name, X.server, say, typed || "");
      }
      pinOn = (await wallet.pin("state")).on;
      pin = pinOn ? typed || "" : "";
      used = Date.now(); state = "open"; text = "";
      if (!watched) { watched = true; X.watch(wallet, () => W.key); }
    } catch (e) {
      letGo();
      const m = msgOf(e);
      if (/^pin:|^Wrong PIN|^Too many wrong tries:/.test(m)) {
        state = "pin"; pinOn = true; text = m.replace(/^pin:/, "");
        if (text === "Type your PIN.") text = "";
      } else { state = m.startsWith("elsewhere:") ? "out" : "failed"; text = m.replace(/^elsewhere:/, ""); if (state === "out") X.unwatch(); }
    }
    now();
  }
  async function lock() {
    if (state !== "open" || !pinOn) return;
    await window.castlekeepWallet.pin("lock");
    state = "locked"; pin = "";
    now();
  }
  async function unlock(typed) {
    if (state === "pin") { await open(typed); return; }
    if (state !== "locked") return;
    try {
      await window.castlekeepWallet.pin("unlock", typed);
      used = Date.now(); state = "open"; text = ""; pin = typed;
    } catch (e) { text = msgOf(e).replace(/^pin:/, ""); }
  }
  async function call(m) {
    if (stopping || state !== "open") return {gone: true};
    const acts = m.method === "POST";
    if (acts) { doing++; used = Date.now(); }
    try { return await window.castlekeepWallet.api(m.method, m.url, m.body); } catch (e) { return {error: msgOf(e)}; } finally { if (acts) { doing--; X.soon(); } }
  }
  // tell: messages of the wallet (wallet/notices.go) the small window didn't
  // show. A locked wallet only says that there's something.
  let told = {run: "", id: 0};
  async function tell() {
    if (X.quiet() || state !== "open" && state !== "locked" || Date.now() - seen < 5000 && state === "open") return;
    const n = await window.castlekeepWallet.news();
    let k = {};
    try { k = JSON.parse(localStorage.getItem("ck-notice") || "{}"); } catch (e) {}
    const from = k.run === n.run ? k.seen || 0 : 0;
    if (n.id <= from || told.run === n.run && n.id <= told.id) return;
    told = n;
    if (state === "locked") { await X.note({id: "locked", text: "There's news about your orders. Unlock Castlekeep to see it."}); return; }
    const v = JSON.parse((await window.castlekeepWallet.api("GET", "/api/notices?since=" + from)).body);
    try { localStorage.setItem("ck-notice", JSON.stringify({run: v.Run, seen: Math.max(from, ...v.Notices.map(n => n.ID))})); } catch (e) {}
    for (const n of v.Notices.filter(n => n.T > Date.now() / 1000 - 600).slice(-3)) await X.note({id: v.Run + n.ID, text: n.Text, chain: n.Chain, at: "trade"});
  }
  // stop hands the wallet over: what's being sent is finished first. The full
  // page gets the PIN that was typed here, so it isn't asked for twice.
  function stop() {
    const out = {ok: true, pin: state === "open" ? pin : ""};
    stopping = true;
    (async () => {
      await sleep(30); // (the answer goes first)
      for (let i = 0; i < 100 && doing; i++) await sleep(100);
      window.close();
    })();
    return out;
  }

  X.hear(async m => {
    if (m.op === "stop") return m.any || m.key === W.key ? stop() : null;
    if (m.key !== W.key) return m.op === "hello" ? {other: true} : null;
    switch (m.op) {
    case "hello":
      seen = Date.now();
      if (!/^(opening|open|locked)$/.test(state)) await sleep(300); // (a page that has it answers first)
      return stopping ? null : {who: "keeper", state, text, name, pinOn};
    case "api": return call(m);
    case "fired": { // a price alert went off (extension-button.js)
      const r = await call({method: "POST", url: "/api/alerts", body: JSON.stringify({Op: "fired", ID: m.alert, Msg: m.text})});
      return r.body ? {fired: !!JSON.parse(r.body).Fired} : null;
    }
    case "used": used = Date.now(); return null;
    case "lock": await lock(); return {ok: true};
    case "unlock": await unlock(m.pin); return {state, text};
    }
  });
  addEventListener("pagehide", () => X.tell({op: "bye", key: W.key}));
  // Another device signed in: this copy of the wallet must not go on.
  window.castlekeepElsewhere = async msg => { X.tell({op: "out", key: W.key, text: msg}); await X.unwatch(); window.close(); };

  async function look() {
    const now = Date.now(), away = now - seen, idle = +localStorage.getItem(IDLE) || 0;
    // With a PIN: locked once the window has been closed for that long (a
    // minute, if the wallet only locks when it opens), or not used for that long.
    if (state === "open" && pinOn && (away > (idle || 1) * MIN || idle && now - used > idle * MIN)) await lock();
    if (state === "busy") open();
    // The full page has it by now.
    if (/^(pin|out|failed)$/.test(state) && (await navigator.locks.query()).held.some(l => l.name === "castlekeep-" + W.key)) window.close();
    if (state === "open" || state === "locked") {
      await tell().catch(() => {});
      if (away > LONG * MIN && !doing && !(await window.castlekeepWallet.busy())) { await X.reportNow(); window.close(); }
    } else if (away > MIN) window.close();
  }
  now();
  setInterval(() => { look().catch(() => {}); }, 5000);
  if (W.name) await open(); else window.close();
})();
