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

  const server = get(); // the one this page was opened with
  window.castlekeepExtension = {
    server,
    host: server ? new URL(server).host : "",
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
