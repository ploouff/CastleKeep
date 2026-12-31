  // The wallet's program: it runs in this page, and the page's own calls go to it.
  // And what this browser remembers: the wallet or account that was open last.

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
