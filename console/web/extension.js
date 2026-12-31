// Castlekeep browser extension (test networks only): the wallet page and the
// wallet program are files of the extension, on this computer, instead of
// being sent by the server at every visit (app_extension.go). This part, run
// before boot.js, keeps which server the wallet trades at. The extension may
// only talk to a server the person using it chose and allowed.
(() => {
  "use strict";
  const KEY = "ext-server";
  const get = () => { try { return localStorage.getItem(KEY) || ""; } catch (e) { return ""; } };
  const allow = server => { const u = new URL(server); return {origins: [`${u.protocol}//${u.hostname}/*`]}; };

  // clean turns what was typed into a server's address. Only this computer
  // may be reached without encryption: on the way to another one, others could
  // read and change what's sent.
  function clean(text) {
    let t = text.trim();
    if (!t) throw new Error("Type your server's address, for example castlekeep.example.com.");
    if (!/^[a-z][a-z0-9+.-]*:\/\//i.test(t)) t = (/^(localhost|127\.0\.0\.1)([:/]|$)/i.test(t) ? "http://" : "https://") + t;
    let u;
    try { u = new URL(t); } catch (e) { throw new Error("That isn't a web address."); }
    if (u.username || u.password || !u.hostname) throw new Error("That isn't a web address.");
    if (u.protocol !== "https:" && !(u.protocol === "http:" && /^(localhost|127\.0\.0\.1)$/.test(u.hostname))) throw new Error("A server's address starts with https://.");
    return u.origin;
  }

  const server = get(), host = server ? new URL(server).host : ""; // the one this page was opened with

  // The wallet runs in one place at a time: in the full page (boot.js), or for
  // the small window (extension-small.js) in a hidden page of the extension
  // (extension-keeper.js). They talk over this line, which only the
  // extension's own pages can reach. hear answers what's asked (nothing: it's
  // for another page); ask waits for an answer, at most so long (then null).
  const line = new BroadcastChannel("castlekeep"), waits = new Map();
  let hear = null;
  line.onmessage = async e => {
    const m = e.data;
    if (!m || typeof m !== "object") return;
    if (m.re) { const w = waits.get(m.re); if (w) w(m); return; }
    const a = hear ? await hear(m) : null;
    if (a && m.id) line.postMessage({...a, re: m.id});
  };
  const kept = k => { try { return localStorage.getItem(k + "@" + host) || ""; } catch (e) { return ""; } };
  // Versions before 1.1.1 could keep the name of the account's wallet instead
  // of the username. Then it's the account here whose wallet has that name
  // (boot.js does the same on the website).
  function username(kept) {
    const name = kept.toLowerCase(), store = `castlekeep:${host}:`, found = [];
    try {
      for (let i = 0; i < localStorage.length; i++) {
        const key = localStorage.key(i), m = key.startsWith(store) && /^(?:testnets\/)?accounts\/wallet-(.+)\.json$/.exec(key.slice(store.length));
        if (!m || /-old-\d+$/.test(m[1])) continue;
        if (m[1] === name) return kept;
        const f = JSON.parse(localStorage.getItem(key)), p = f.pin || {}, user = p.user || f.Backup && f.Backup.User;
        if (user && String(p.name || f.Name).toLowerCase() === name) found.push(user);
      }
      if (found.length !== 1) return kept;
      localStorage.setItem("ck-account@" + host, found[0]);
      return found[0];
    } catch (e) { return kept; }
  }

  // What the extension looks out for while no page of the wallet is open
  // (extension-button.js): the pages that run it (boot.js, extension-keeper.js)
  // report it every few seconds, when it changed. Alerts that went off
  // meanwhile are taken off the wallet's list first. A locked wallet only says
  // whether it's needed.
  const send = m => chrome.runtime.sendMessage(m).catch(() => null);
  const quiet = () => { try { return localStorage.getItem("ck-notes-off") === "1"; } catch (e) { return false; } }; // (Settings)
  let sent = "", telling = null, over = false;
  async function reportNow(wallet, key) {
    const get = async (url, body) => JSON.parse((await wallet.api(body ? "POST" : "GET", url, body ? JSON.stringify(body) : "")).body);
    const pin = await wallet.pin("state"), w = {key, waiting: !!(await wallet.busy()), pin: !!pin.on, off: quiet()};
    if (!pin.locked) {
      const ex = await get("/api/exchanges").catch(() => ({})), at = (ex.List || []).find(e => e.Key === ex.Picked);
      w.prices = at && at.URL || server + "/exchange";
      w.alerts = ((await get("/api/alerts")).Alerts || []).map(a => ({id: a.ID, chain: a.Chain, ticker: a.Ticker, price: a.Price, up: !!a.Up}));
      w.regular = (await get("/api/regular").catch(() => ({}))).Next || 0; // when it has to be running for a regular buy
      w.lookout = await get("/api/lookout").catch(() => []); // what to ask the chains about its vaults (wallet/lookout.go)
    }
    const is = JSON.stringify([w, !!pin.locked]);
    if (is === sent || over) return;
    const r = await send({report: w});
    if (!r) return;
    sent = is;
    if (pin.locked || !r.fired.length) return;
    for (const f of r.fired) await get("/api/alerts", {Op: "fired", ID: f.id, Msg: f.msg});
    const done = r.fired.map(f => f.id);
    await send({report: {...w, alerts: w.alerts.filter(a => !done.includes(a.id))}, done});
  }

  window.castlekeepExtension = {
    server, host,
    hear: fn => { hear = fn; },
    tell: m => line.postMessage(m),
    ask: (m, most) => new Promise(ok => {
      const id = crypto.randomUUID(), done = a => { waits.delete(id); clearTimeout(t); ok(a); }, t = setTimeout(done, most, null);
      waits.set(id, done);
      line.postMessage({...m, id});
    }),
    // which is the wallet opened last here (boot.js keeps its name): an
    // account's, or one that's only in this browser. key names it on the line,
    // and its lock.
    which: () => {
      const at = kept("ck-account"), acct = at && username(at), name = acct || kept("ck-wallet");
      return {acct: !!acct, name, key: name ? `${acct ? "account" : "wallet"}-${name.toLowerCase()}@${host}` : ""};
    },
    // The small window keeps the last numbers it showed, to have something to
    // show while the wallet opens; never those of a wallet with a PIN.
    last: "ck-small@" + host,
    // watch starts reporting, and is done once the first one is.
    watch(wallet, key) {
      const now = () => telling = telling || (key() && !over ? reportNow(wallet, key()) : Promise.resolve()).catch(() => {}).finally(() => { telling = null; });
      let soon = 0;
      this.soon = () => { clearTimeout(soon); soon = setTimeout(now, 400); };
      this.reportNow = now;
      setInterval(now, 10000);
      return now();
    },
    soon: () => {}, reportNow: async () => {},
    // unwatch: signed out, or signed in on another device: nothing to look out for here.
    unwatch: () => { over = true; return send({report: {key: "", waiting: false, alerts: []}}); },
    note: n => send({note: n}), quiet,
    forget: () => { try { localStorage.removeItem("ck-small@" + host); } catch (e) {} },
    allowed: async () => !!server && chrome.permissions.contains(allow(server)),
    // permit asks the browser for one more address, a watchtower's (straight
    // from a click).
    permit: async text => {
      if (!(await chrome.permissions.request(allow(clean(text))))) throw new Error("Your browser didn't let the extension talk to that address, so it can't be used.");
    },
    // choose asks the browser to let the extension talk to a server (it has to
    // be called straight from a click), checks that one is there and keeps it.
    choose: async text => {
      const s = clean(text);
      if (!(await chrome.permissions.request(allow(s)))) throw new Error("Your browser didn't let the extension talk to that server, so it can't be used.");
      let ok = false;
      try {
        const r = await fetch(s + "/version", {cache: "no-store"});
        ok = r.status === 503 || r.ok && typeof (await r.json()).Version === "string";
      } catch (e) {}
      if (!ok) {
        if (s !== server) await chrome.permissions.remove(allow(s)).catch(() => {});
        throw new Error(`There's no Castlekeep server at ${s}, or it isn't running.`);
      }
      if (s !== server) send({report: {key: "", waiting: false, alerts: []}});
      localStorage.setItem(KEY, s);
      return s;
    },
  };
  // Each server's wallets are kept apart: the same name can be another
  // person's account, or another wallet, at each.
  if (server) window.castlekeepStore = `castlekeep:${window.castlekeepExtension.host}:`;
})();
