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
    forget: () => { try { localStorage.removeItem("ck-small@" + host); } catch (e) {} },
    allowed: async () => !!server && chrome.permissions.contains(allow(server)),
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
      localStorage.setItem(KEY, s);
      return s;
    },
  };
  // Each server's wallets are kept apart: the same name can be another
  // person's account, or another wallet, at each.
  if (server) window.castlekeepStore = `castlekeep:${window.castlekeepExtension.host}:`;
})();
