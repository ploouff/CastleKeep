// Castlekeep browser extension (test networks only): the wallet behind the
// small window (extension-small.js). A browser closes such a window at every
// click beside it, so the wallet runs here, in a page of the extension that
// isn't shown, and what it was doing goes on. The wallet only runs in one
// place: when the full page opens it, this page hands it over and closes. It
// also closes ten minutes after the small window was last open, unless the
// wallet still has something to do (wallet_rest.go).
(async () => {
  "use strict";
  const X = window.castlekeepExtension, W = X.which(), MIN = 60000;
  const IDLE = "ck-pin-idle"; // as in boot.js: lock after so many minutes unused
  const sleep = ms => new Promise(r => setTimeout(r, ms));
  const msgOf = e => String(e && e.message ? e.message : e).replace(/^The watchtower said: /, "");
  // state: opening, pin (its file needs the PIN), open, locked, busy (another
  // page has it and doesn't answer), out (signed in elsewhere), failed.
  let state = "opening", text = "", name = W.name, pinOn = false, pin = "";
  let seen = Date.now(), used = Date.now(), doing = 0, stopping = false, release = null;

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
    } catch (e) {
      letGo();
      const m = msgOf(e);
      if (/^pin:|^Wrong PIN|^Too many wrong tries:/.test(m)) {
        state = "pin"; pinOn = true; text = m.replace(/^pin:/, "");
        if (text === "Type your PIN.") text = "";
      } else { state = m.startsWith("elsewhere:") ? "out" : "failed"; text = m.replace(/^elsewhere:/, ""); }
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
    try { return await window.castlekeepWallet.api(m.method, m.url, m.body); } catch (e) { return {error: msgOf(e)}; } finally { if (acts) doing--; }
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
    case "used": used = Date.now(); return null;
    case "lock": await lock(); return {ok: true};
    case "unlock": await unlock(m.pin); return {state, text};
    }
  });
  addEventListener("pagehide", () => X.tell({op: "bye", key: W.key}));
  // Another device signed in: this copy of the wallet must not go on.
  window.castlekeepElsewhere = msg => { X.tell({op: "out", key: W.key, text: msg}); window.close(); };

  async function look() {
    const now = Date.now(), away = now - seen, idle = +localStorage.getItem(IDLE) || 0;
    // With a PIN: locked once the window has been closed for that long (a
    // minute, if the wallet only locks when it opens), or not used for that long.
    if (state === "open" && pinOn && (away > (idle || 1) * MIN || idle && now - used > idle * MIN)) await lock();
    if (state === "busy") open();
    // The full page has it by now.
    if (/^(pin|out|failed)$/.test(state) && (await navigator.locks.query()).held.some(l => l.name === "castlekeep-" + W.key)) window.close();
    if (state === "open" || state === "locked") {
      if (away > 10 * MIN && !doing && !(await window.castlekeepWallet.busy())) window.close();
    } else if (away > MIN) window.close();
  }
  now();
  setInterval(() => { look().catch(() => {}); }, 5000);
  if (W.name) await open(); else window.close();
})();
