// Castlekeep browser extension (test networks only): the small window under
// the toolbar button. It only shows the wallet and asks it for things: the
// wallet runs in the full page if that's open, else in a hidden page of the
// extension (extension-keeper.js), because this window closes at every click
// beside it. Setting a wallet up, exits, limit orders and settings are on the
// full page.
(() => {
  "use strict";
  const X = window.castlekeepExtension, W = X.which();
  const $ = id => document.getElementById(id), main = $("main");
  const esc = s => String(s == null ? "" : s).replace(/[&<>"']/g, m => ({"&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;"}[m]));
  const sleep = ms => new Promise(r => setTimeout(r, ms));
  const PD = 1e6; // prices are millionths of a dollar (basics/price.go), amounts 1e-8 coins

  // ------------------------------------------------------------- numbers
  const group = (n, dp) => n.toLocaleString("en-US", {minimumFractionDigits: dp, maximumFractionDigits: dp});
  const dollars = cents => (cents < 0 ? "−$" : "$") + group(Math.abs(cents) / 100, 2);
  const money = p => {
    p = Math.abs(Math.round(p || 0));
    return "$" + Math.floor(p / PD).toLocaleString("en-US") + "." + String(p % PD).padStart(6, "0").replace(/0+$/, "").padEnd(2, "0");
  };
  const short = p => p >= 1000 * PD ? "$" + Math.round(p / PD).toLocaleString("en-US") : money(p);
  const plain = (sats, dp = 8) => { const s = (sats / 1e8).toFixed(dp); return s.includes(".") ? s.replace(/0+$/, "").replace(/\.$/, "") : s; };
  const coinOf = (sats, ticker, dp) => ticker === "USD" ? dollars(Math.round(sats / 1e6)) : plain(sats, dp) + " " + ticker;
  const worth = (sats, price) => Math.round(sats * price / 1e12); // cents
  // read reads an amount as people type it: 1,000.50, or 0,5 (0: it isn't one).
  const read = t => {
    t = String(t || "").replace(/[\s$]/g, "");
    if (/^[1-9]\d{0,2}(,\d{3})+(\.\d*)?$/.test(t)) t = t.replace(/,/g, ""); // thousands
    else if (/^\d*,\d*$/.test(t)) t = t.replace(",", ".");
    return /^\d*\.?\d*$/.test(t) && +t > 0 ? +t : 0;
  };
  const shortId = t => t && t.length > 20 ? t.slice(0, 8) + "…" + t.slice(-6) : t || "";
  const chg = (now, was, words) => { // ▲ 1.23%
    if (!(was > 0) || !(now > 0)) return "";
    const pct = (now - was) / was * 100, a = Math.abs(pct), t = a.toFixed(a < 10 ? 2 : 1) + "%";
    const dir = a < 0.005 ? "flat" : pct > 0 ? "up" : "down";
    return `<span class="${dir}"><span class="vh">${dir === "flat" ? "no change" : dir + " " + t} ${words || "in 24 hours"}</span><span aria-hidden="true">${dir === "up" ? "▲ " : dir === "down" ? "▼ " : ""}${t}</span></span>`;
  };
  // The coins' logos, 32 by 32: the same lines in index.html, exchange.html and extension-small.js.
  const LOGOS = {
    btc: '<circle cx="16" cy="16" r="16" fill="#F7931A"/><path fill="#fff" d="M23.189 14.02c.314-2.096-1.283-3.223-3.465-3.975l.708-2.84-1.728-.43-.69 2.765c-.454-.114-.92-.22-1.385-.326l.695-2.783L15.596 6l-.708 2.839c-.376-.086-.746-.17-1.104-.26l.002-.009-2.384-.595-.46 1.846s1.283.294 1.256.312c.7.175.826.638.805 1.006l-.806 3.235c.048.012.11.03.18.057l-.183-.045-1.13 4.532c-.086.212-.303.531-.793.41.018.025-1.256-.313-1.256-.313l-.858 1.978 2.25.561c.418.105.828.215 1.231.318l-.715 2.872 1.727.43.708-2.84c.472.127.93.245 1.378.357l-.706 2.828 1.728.43.715-2.866c2.948.558 5.164.333 6.097-2.333.752-2.146-.037-3.385-1.588-4.192 1.13-.26 1.98-1.003 2.207-2.538zm-3.95 5.538c-.533 2.147-4.148.986-5.32.695l.95-3.805c1.172.293 4.929.872 4.37 3.11zm.535-5.569c-.487 1.953-3.495.96-4.47.717l.86-3.45c.975.243 4.118.696 3.61 2.733z"/>',
    ltc: '<circle cx="16" cy="16" r="16" fill="#345D9D"/><path fill="#fff" d="M10.427 19.214L9 19.768l.688-2.759 1.444-.58L13.213 8h5.129l-1.519 6.196 1.41-.571-.68 2.75-1.427.571-.848 3.483H23L22.127 24H9.252z"/>',
    eth: '<circle cx="16" cy="16" r="16" fill="#627EEA"/><g fill="#fff"><path fill-opacity=".602" d="M16.498 4v8.87l7.497 3.35z"/><path d="M16.498 4L9 16.22l7.498-3.35z"/><path fill-opacity=".602" d="M16.498 21.968v6.027L24 17.616z"/><path d="M16.498 27.995v-6.028L9 17.616z"/><path fill-opacity=".2" d="M16.498 20.573l7.497-4.353-7.497-3.348z"/><path fill-opacity=".602" d="M9 16.22l7.498 4.353v-7.701z"/></g>',
    pol: '<circle cx="16" cy="16" r="16" fill="#8247E5"/><path fill="#fff" d="M21.092 12.693c-.369-.215-.848-.215-1.254 0l-2.879 1.654-1.955 1.078-2.879 1.653c-.369.216-.848.216-1.254 0l-2.288-1.294c-.369-.215-.627-.61-.627-1.042V12.19c0-.431.221-.826.627-1.042l2.25-1.258c.37-.216.85-.216 1.256 0l2.25 1.258c.37.216.628.611.628 1.042v1.654l1.955-1.115v-1.653a1.16 1.16 0 00-.627-1.042l-4.17-2.372c-.369-.216-.848-.216-1.254 0l-4.244 2.372A1.16 1.16 0 006 11.076v4.78c0 .432.221.827.627 1.043l4.244 2.372c.369.215.849.215 1.254 0l2.879-1.618 1.955-1.114 2.879-1.617c.369-.216.848-.216 1.254 0l2.251 1.258c.37.215.627.61.627 1.042v2.552c0 .431-.22.826-.627 1.042l-2.25 1.294c-.37.216-.85.216-1.255 0l-2.251-1.258c-.37-.216-.628-.611-.628-1.042v-1.654l-1.955 1.115v1.653c0 .431.221.827.627 1.042l4.244 2.372c.369.216.848.216 1.254 0l4.244-2.372c.369-.215.627-.61.627-1.042v-4.78a1.16 1.16 0 00-.627-1.042l-4.28-2.409z"/>',
    base: '<circle cx="16" cy="16" r="16" fill="#0052FF"/><path fill="#fff" transform="translate(6.6 6.5) scale(.171)" d="M54.921 110.034c30.438 0 55.113-24.632 55.113-55.017S85.359 0 54.921 0C26.043 0 2.353 22.171 0 50.392h72.847v9.25H0c2.353 28.22 26.043 50.392 54.921 50.392z"/>',
    bnb: '<circle cx="16" cy="16" r="16" fill="#F3BA2F"/><path fill="#fff" d="M12.116 14.404L16 10.52l3.886 3.886 2.26-2.26L16 6l-6.144 6.144 2.26 2.26zM6 16l2.26-2.26L10.52 16l-2.26 2.26L6 16zm6.116 1.596L16 21.48l3.886-3.886 2.26 2.259L16 26l-6.144-6.144-.003-.003 2.263-2.257zM21.48 16l2.26-2.26L26 16l-2.26 2.26L21.48 16zm-3.188-.002h.002V16L16 18.294l-2.291-2.29-.004-.004.004-.003.401-.402.195-.195L16 13.706l2.293 2.293z"/>',
    avax: '<circle cx="16" cy="16" r="16" fill="#E84142"/><path fill="#fff" transform="scale(.02128)" d="M538.7 1050.9H392.9c-30.6 0-45.7 0-55-5.9-9.9-6.5-16-17.2-16.7-29-.6-10.900 7-24.200 22.100-50.700l359.900-634.400c15.300-26.900 23-40.400 32.800-45.300 10.500-5.400 23.100-5.400 33.600 0 9.800 4.900 17.500 18.400 32.800 45.300l74 129.200.400.700c16.500 28.900 24.900 43.500 28.600 58.900 4 16.800 4 34.500 0 51.300-3.700 15.500-12 30.300-28.800 59.600L687.600 964.700l-.5.900c-16.600 29.100-25.100 43.900-36.800 55-12.700 12.200-28 21-44.800 26-15.300 4.300-32.500 4.300-66.800 4.300zM906.800 1050.900h208.800c30.800 0 46.300 0 55.500-6.100 10-6.500 16.300-17.400 16.800-29.200.5-10.500-6.900-23.300-21.400-48.300l-1.500-2.600-104.600-178.900-1.200-2c-14.700-24.900-22.100-37.400-31.600-42.300-10.500-5.400-22.900-5.400-33.400 0-9.600 5-17.300 18.100-32.700 44.500L857.300 964.900l-.4.600c-15.200 26.300-22.900 39.500-22.300 50.300.7 11.800 6.800 22.700 16.800 29.200 9 5.900 24.500 5.900 55.400 5.900z"/>',
    sol: '<circle cx="16" cy="16" r="16" fill="#000"/><path transform="scale(1.3333)" d="M7.7 6.1h11l-2.4 2.6h-11zM5.3 10.7h11l2.4 2.6h-11zM7.7 15.3h11l-2.4 2.6h-11z" fill="url(#solG)" stroke="url(#solG)" stroke-width=".5" stroke-linejoin="round"/>',
  };
  function icon(c, s = 30) {
    if (LOGOS[c.id]) return `<svg width="${s}" height="${s}" viewBox="0 0 32 32" aria-hidden="true">${LOGOS[c.id]}</svg>`;
    // A coin without a logo here (dollars): a coloured disc with a letter.
    const txt = c.badge || String(c.ticker || "?").slice(0, 1), fs = txt.length > 2 ? s * 0.32 : txt.length > 1 ? s * 0.42 : s * 0.6;
    const col = /^#[0-9a-f]{6}$/i.test(c.color || "") ? c.color : "#8a8f98", rgb = parseInt(col.slice(1), 16);
    const light = 0.299 * (rgb >> 16) + 0.587 * ((rgb >> 8) & 255) + 0.114 * (rgb & 255) > 170;
    return `<svg width="${s}" height="${s}" viewBox="0 0 ${s} ${s}" aria-hidden="true"><circle cx="${s / 2}" cy="${s / 2}" r="${s / 2}" fill="${col}"/><text x="50%" y="52%" dominant-baseline="central" text-anchor="middle" fill="${light ? "#1d1d1b" : "#fff"}" font-family="system-ui,Segoe UI,sans-serif" font-weight="700" font-size="${fs.toFixed(1)}">${esc(txt)}</text></svg>`;
  }

  // ------------------------------------------------------------- what's known
  let host = null;       // where the wallet runs: {who, state, text, name, pinOn}
  let alerts = null;     // the wallet's price alerts
  let pals = null;       // friends paid by username (wallet/friends.go)
  let chains = [], acct = null, mkt = {}, hist = null, orders = null, exs = null, old = false;
  let snap = null;       // the coin that's shown: /api/state
  let view = {name: "home"}, busy = false;
  const chainOf = id => chains.find(c => c.id === id) || {id, name: id, ticker: String(id || "").toUpperCase()};
  const held = id => (acct && acct.holdings || []).find(h => h.chain === id);
  const isUSD = id => /^usd/.test(id || ""); // dollars, on any network
  const inAll = h => h.walletSats + h.vaultSats + (h.elseSats || 0);
  const priceOf = id => { const h = held(id); return h && h.price || (mkt[id] || {}).Price || 0; };
  const nameOf = id => { const c = chainOf(id); return id !== "eth" && chains.filter(x => x.ticker === c.ticker).length > 1 ? `${c.ticker} on ${c.name}` : c.name; };
  const plainName = id => nameOf(id).replace(/ (signet|testnet|devnet|Sepolia|Amoy|Fuji)$/, ""); // (beside "Test network")
  const exList = () => exs && exs.List || [], exKey = () => exs && exs.Picked || "main";
  const exName = key => (exList().find(e => e.Key === key) || {}).Name || "";
  const isPublic = c => !!(c.signet || c.public);

  // ------------------------------------------------------------- asking the wallet
  const losing = new Set();
  const clear = () => { acct = snap = hist = orders = alerts = pals = null; };
  function lost() { if (host && host.pinOn) clear(); host = null; old = !!acct; for (const f of [...losing]) f(new Error("Your wallet moved. One moment…")); }
  async function call(url, body) {
    if (!host || host.state !== "open") throw new Error("Your wallet is still opening.");
    let drop;
    const gone = new Promise((_, no) => { drop = no; losing.add(no); });
    try {
      const r = await Promise.race([gone, X.ask({op: "api", key: W.key, method: body ? "POST" : "GET", url, body: body ? JSON.stringify(body) : ""}, body ? 180000 : 30000)]);
      if (!r) throw new Error("Your wallet isn't answering.");
      if (r.gone) { setTimeout(beat, 0); throw new Error("Your wallet is locked or moving."); }
      if (r.error) throw new Error(r.error);
      if (r.status >= 400 && !/json/.test(r.type || "")) throw new Error(String(r.body || "").trim() || "That didn't work.");
      return JSON.parse(r.body);
    } finally { losing.delete(drop); }
  }
  const at = (url, ex) => url + (url.includes("?") ? "&" : "?") + "ex=" + encodeURIComponent(ex || exKey());

  // act does something with the wallet, and says how it went: said, or the
  // newest line of the wallet's own list.
  let turn = 0; // how many times it did: an answer from before the last one is out of date
  async function act(body, ex, said) {
    if (busy) return false;
    busy = true; line(); draw();
    const btn = document.activeElement && document.activeElement.closest("button"), off = [...main.querySelectorAll("button")].filter(b => !b.disabled);
    for (const b of off) b.disabled = true;
    const before = snap && snap.chain.id === body.chain ? last(snap) : -1;
    let ok = false;
    try {
      const j = await call(at("/api/action", ex), body);
      ok = !j.error;
      if (j.error) toast(j.error, true);
      else if (j.state) {
        const fresh = (j.state.events || []).filter(e => e.id > before && e.title !== "Refused" && e.title !== "Not finished yet");
        const of = k => fresh.filter(e => e.kind === k).pop(), e = before < 0 ? fresh[fresh.length - 1] : of("bad") || of("ok") || fresh[fresh.length - 1];
        if (e && (e.kind === "bad" || said !== "")) toast(e.kind === "bad" || !said ? e.title.split(/(?<=\.) |; /)[0] : said, e.kind === "bad");
        if (e && e.kind === "bad") ok = false;
        if (snap && snap.chain.id === j.state.chain.id) snap = j.state;
      }
    } catch (e) { toast(e.message, true); }
    busy = false; turn++; line();
    for (const b of off) b.disabled = false;
    draw();
    if (btn && btn.isConnected) btn.focus();
    refresh(true);
    return ok;
  }
  // The coin bought here last: how it's going shows on the first page too.
  const BOUGHT = X.last + "-buy";
  let bought = "";
  try { bought = localStorage.getItem(BOUGHT) || ""; } catch (e) {}
  const setBought = id => { bought = id; try { id ? localStorage.setItem(BOUGHT, id) : localStorage.removeItem(BOUGHT); } catch (e) {} };
  const last = s => { const ev = s.events || []; return ev.length ? ev[ev.length - 1].id : 0; };

  function toast(text, bad, ms) {
    const t = $("toast");
    t.textContent = text; t.className = bad ? "err" : ""; t.hidden = false;
    clearTimeout(toast.t); toast.t = setTimeout(() => { t.hidden = true; }, ms || (bad ? 7000 : 3500));
  }
  const line = () => { $("line").hidden = !(busy || old && host && host.state === "opening" || old && !host); };

  // ------------------------------------------------------------- reaching it
  let joining = false, again = false, wake = () => {};
  async function beat() {
    if (joining) { again = true; return; }
    joining = true; again = false;
    try {
      // (nobody to ask: start at once)
      const hello = ms => X.ask({op: "hello", key: W.key}, ms);
      let h = await kept(true) ? await hello(host ? 1500 : 700) || await hello(host ? 2500 : 700) : null;
      if (h && h.other) { // another wallet's: this one was opened since
        await X.ask({op: "stop", any: true}, 3000);
        for (let i = 0; i < 100 && await kept(); i++) await sleep(100);
        h = null;
      }
      for (let i = 0; i < 25 && !h; i++) {
        if (!(await kept())) await chrome.offscreen.createDocument({url: "keeper.html", reasons: ["LOCAL_STORAGE"],
          justification: "Runs your wallet, which is kept in the extension's storage, while its small window is closed."}).catch(() => {});
        h = await Promise.race([hello(1000), new Promise(r => { wake = r; })]);
      }
      const was = host || {};
      host = h || {state: "failed", text: "Your wallet didn't start."};
      if (host.state !== was.state || host.pinOn !== was.pinOn) { stage(); if (host.state === "open") refresh(true); }
      else if (host.state !== "open") stage(true);
    } finally { joining = false; if (again) setTimeout(beat, 0); }
  }
  // kept: whether the hidden page is there (or with a tab: that or the full page).
  const kept = async tab => (await chrome.runtime.getContexts({contextTypes: tab ? ["OFFSCREEN_DOCUMENT", "TAB"] : ["OFFSCREEN_DOCUMENT"]}))
    .some(c => c.contextType !== "TAB" || /\/index\.html([?#]|$)/.test(c.documentUrl));

  X.hear(m => {
    if (m.key !== W.key) return null;
    if (m.op === "bye") { lost(); stage(); setTimeout(beat, 300); }
    if (m.op === "now") { wake(); beat(); } // it's there, or open, or locked
    if (m.op === "out") { host = {state: "out", text: m.text}; X.forget(); stage(); }
    return null;
  });

  // full opens the full page (extension-button.js) and closes this window.
  async function full(chain, where) {
    try { await chrome.runtime.sendMessage({show: {key: W.key, chain: chain || "", at: where || ""}}); } catch (e) {}
    window.close();
  }

  // ------------------------------------------------------------- the frame
  // put only touches what changed, never under a pressed button (the click
  // would be lost), and keeps the keyboard where it was.
  let down = false;
  addEventListener("pointerdown", () => { down = true; });
  for (const k of ["pointerup", "pointercancel"]) addEventListener(k, () => { down = false; });
  function put(el, html) {
    if (!el || el._html === html || down) return;
    const on = [...el.querySelectorAll("button,select,input")].indexOf(document.activeElement);
    el._html = html; el.innerHTML = html;
    const b = on >= 0 && el.querySelectorAll("button,select,input")[on];
    if (b) b.focus();
  }
  const part = name => main.querySelector(`[data-p="${name}"]`);
  const door = `<svg class="door" viewBox="0 0 32 32" aria-hidden="true"><rect x="2" y="4" width="28" height="24" rx="5" fill="#2D5D4C"/><circle cx="16" cy="16" r="5.5" fill="none" stroke="#fff" stroke-width="2.5"/><path d="M16 7.5v3M16 21.5v3M7.5 16h3M21.5 16h3" stroke="#fff" stroke-width="2.5"/></svg>`;

  // stage shows the right thing for how the wallet is: its pages when it's
  // open, else what it needs (again: only the text may have changed).
  let wrong = ""; // what was wrong with the PIN typed here
  function stage(again) {
    const s = !X.server || !W.key ? "none" : host ? host.state : "opening", cached = s === "opening" && !!acct;
    $("lock").hidden = !(s === "open" && host.pinOn);
    $("full").hidden = false;
    if (s === "open" || cached) {
      $("nav").hidden = false;
      if (stage.now !== "wallet") { stage.now = "wallet"; go(view); } else if (cached) draw();
      main.classList.toggle("old", old);
      line();
      return;
    }
    line();
    $("nav").hidden = true; $("back").hidden = true; main.classList.remove("old");
    $("title").textContent = "Castlekeep";
    const text = host && host.text || (s === "pin" || s === "locked") && wrong || "";
    if (again && stage.now === s) { const p = part("say"); if (p) p.textContent = text || p.dataset.d || ""; return; }
    stage.now = s;
    const say = d => `<p class="muted" data-p="say" data-d="${esc(d)}" role="status">${esc(text || d)}</p>`;
    const page = `<button class="btn${s === "none" || s === "out" ? " primary" : ""}" type="button" data-do="full">${s === "none" ? "Set up" : "Open the full page"}</button>`;
    if (s === "pin" || s === "locked") {
      clear();
      main.innerHTML = `<div class="mid">${door}<h2>${esc(host.name || W.name)}</h2><form data-form="pin"><label for="pin">PIN</label>
        <div class="field"><input id="pin" type="password" autocomplete="off" spellcheck="false" autocapitalize="off" maxlength="64"></div>
        <p class="why bad" data-p="say" role="status">${esc(text)}</p><button class="btn primary block">Unlock</button></form>
        <button class="link" type="button" data-do="full">Forgot your PIN?</button></div>`;
      $("pin").focus();
      return;
    }
    main.innerHTML = `<div class="mid">${door}` + ({
      none: `<h2>${W.key ? "Choose your server" : "Set up your wallet"}</h2><p class="muted">Test networks only: the coins have no value.</p>${page}`,
      opening: `<h2>${esc(W.name)}</h2>${say("Opening your wallet…")}`,
      busy: `<h2>Open in a tab</h2>${say("")}${page}`,
      out: `<h2>Signed out here</h2>${say("Your account was signed in on another device.")}${page}`,
    }[s] || `<h2>Couldn't open your wallet</h2>${say("")}<button class="btn primary" type="button" data-do="again">Try again</button>${page}`) + `</div>`;
  }

  // ------------------------------------------------------------- the pages
  function go(v) {
    if (timer) clearTimeout(timer);
    if (v.chain && (!snap || snap.chain.id !== v.chain)) snap = null;
    view = v; form = {};
    const c = v.chain ? chainOf(v.chain) : null, top = v.name === "home" || v.name === "activity";
    $("title").textContent = v.name === "home" ? (host && host.name || W.name) : v.name === "activity" ? "Activity"
      : v.name === "pick" ? {buy: "Buy", sell: "Sell", swap: "Swap", send: "Send", get: "Receive"}[v.next] : ({coin: "", buy: "Buy ", sell: "Sell ", swap: "Swap ", send: "Send ", get: "Receive ", alert: "Price alert: "}[v.name]) + (v.name === "coin" ? nameOf : plainName)(v.chain);
    $("back").hidden = top;
    for (const b of $("nav").children) b.dataset.go === (v.name === "activity" ? "activity" : "home") ? b.setAttribute("aria-current", "page") : b.removeAttribute("aria-current");
    main.innerHTML = pages[v.name].html(c);
    for (const el of main.querySelectorAll("[data-p]")) el._html = null;
    main.scrollTop = 0;
    draw();
    refresh(true);
    const f = main.querySelector("[autofocus]");
    if (f) f.focus(); else if (!top) main.focus();
  }
  function draw() { if (stage.now === "wallet") { pages[view.name].draw(view.chain ? chainOf(view.chain) : null); main.classList.toggle("old", old); line(); } }
  const back = () => go(view.name === "coin" || view.name === "pick" ? {name: "home"} : view.from || {name: "home"});

  const acts = id => `<div class="acts">${[["buy", "Buy", "M12 5v14M5 12h14"], ["sell", "Sell", "M5 12h14"], ["swap", "Swap", "M4 8h15M15 4l4 4-4 4M20 16H5M9 12l-4 4 4 4"], ["send", "Send", "M7 17L17 7M9 7h8v8"], ["get", "Receive", "M17 7L7 17M15 17H7V9"]]
    .map(([k, t, d]) => `<button type="button" data-act="${k}"${id ? ` data-chain="${esc(id)}"` : ""}><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="${d}"/></svg>${t}</button>`).join("")}</div>`;
  const seg = (name, list, on, cls) => `<div class="seg ${cls || ""}" role="group">${list.map(([k, t, small]) => `<button type="button" data-${name}="${esc(k)}" aria-pressed="${k === on}">${t}${small ? `<small>${small}</small>` : ""}</button>`).join("")}</div>`;
  const facts = list => list.filter(Boolean).map(([k, v]) => `<dt>${k}</dt><dd>${v}</dd>`).join("");
  const blocks = (c, n) => !n ? "" : !isPublic(c) ? `${n} block${n === 1 ? "" : "s"}` : c.signet ? `about ${n * 10} minutes` : "under a minute";

  // --------------------------------------------- charts
  // A line of [seconds, value] points; the pointer or the arrow keys read
  // single ones.
  const CW = 360, CH = 112;
  function chart(el, pts, fmt, none) {
    const key = pts.length ? pts.length + "|" + pts[0] + "|" + pts[pts.length - 1] : none;
    if (el._key === key || el._at != null) return;
    el._key = key; el._pts = pts; el._fmt = fmt;
    if (pts.length < 2) { el.innerHTML = `<div class="none">${esc(none)}</div>`; return; }
    const vs = pts.map(p => p[1]), lo = Math.min(...vs), hi = Math.max(...vs), span = hi - lo || Math.abs(hi) || 1, t0 = pts[0][0], dt = pts[pts.length - 1][0] - t0 || 1;
    const flat = hi === lo, x = p => (p[0] - t0) / dt * CW, y = p => flat ? CH / 2 : 8 + (hi - p[1]) / span * (CH - 20);
    const up = vs[vs.length - 1] >= vs[0], col = up ? "var(--pine)" : "var(--red)", d = pts.map(p => x(p).toFixed(1) + " " + y(p).toFixed(1)).join("L");
    el._x = x; el._y = y;
    el.innerHTML = `<svg viewBox="0 0 ${CW} ${CH}" preserveAspectRatio="none" tabindex="0" role="img" aria-label="${esc(`From ${fmt(vs[0])} to ${fmt(vs[vs.length - 1])}, between ${fmt(lo)} and ${fmt(hi)}. Left and right arrows read single points.`)}">
      <path d="M${d}L${CW} ${CH}L0 ${CH}Z" fill="${col}" opacity=".1"/><line x1="0" x2="${CW}" y1="${y(pts[0]).toFixed(1)}" y2="${y(pts[0]).toFixed(1)}" stroke="var(--rule)" stroke-dasharray="3 3"/>
      <path d="M${d}" fill="none" stroke="${col}" stroke-width="2" stroke-linejoin="round"/><g data-x hidden><line y1="0" y2="${CH}" stroke="var(--steel)"/><circle r="4.5" fill="${col}" stroke="var(--paper)" stroke-width="2"/></g></svg><div class="tip" hidden role="status"></div>`;
  }
  function point(el, i) {
    const tip = el.querySelector(".tip"), g = el.querySelector("[data-x]");
    if (!g) { el._at = null; return; }
    g.toggleAttribute("hidden", i == null); tip.hidden = i == null; el._at = i;
    if (i == null) return;
    const p = el._pts[i], x = el._x(p), long = el._pts[el._pts.length - 1][0] - el._pts[0][0] > 40 * 86400, w = new Date(p[0] * 1000);
    g.firstChild.setAttribute("x1", x); g.firstChild.setAttribute("x2", x);
    g.lastChild.setAttribute("cx", x); g.lastChild.setAttribute("cy", el._y(p));
    tip.textContent = `${el._fmt(p[1])} · ${w.toLocaleString([], long ? {year: "numeric", month: "short", day: "numeric"} : {weekday: "short", hour: "numeric", minute: "2-digit"})}`;
    const wide = el.clientWidth;
    tip.style.left = Math.max(4, Math.min(wide - tip.offsetWidth - 4, x / CW * wide - tip.offsetWidth / 2)) + "px";
  }
  const near = (el, x) => { let b = 0; el._pts.forEach((p, i) => { if (Math.abs(el._x(p) - x) < Math.abs(el._x(el._pts[b]) - x)) b = i; }); return b; };
  main.addEventListener("pointermove", e => { const el = e.target.closest(".chart"); if (el && el._pts && el._pts.length > 1) point(el, near(el, (e.clientX - el.getBoundingClientRect().left) / el.clientWidth * CW)); });
  main.addEventListener("pointerout", e => { const el = e.target.closest(".chart"); if (el && !el.contains(e.relatedTarget)) point(el, null); });
  main.addEventListener("keydown", e => {
    const el = e.target.closest && e.target.closest(".chart"), by = {ArrowLeft: -1, ArrowRight: 1}[e.key];
    if (!el || !el._pts || !by) return;
    e.preventDefault();
    point(el, Math.max(0, Math.min(el._pts.length - 1, (el._at == null ? el._pts.length - 1 : el._at) + by)));
  });
  main.addEventListener("focusout", e => { const el = e.target.closest(".chart"); if (el) point(el, null); });
  function spark(id) {
    const m = mkt[id], ps = m && m.Spark || [];
    if (ps.length < 2) return "<span></span>";
    const w = 54, h = 24, lo = Math.min(...ps), hi = Math.max(...ps), up = ps[ps.length - 1] >= (m.Open24 || ps[0]);
    return `<svg width="${w}" height="${h}" viewBox="0 0 ${w} ${h}" aria-hidden="true"><polyline fill="none" stroke="var(${up ? "--pine" : "--red"})" stroke-width="1.6" stroke-linejoin="round" stroke-linecap="round" points="${
      ps.map((p, i) => `${(1 + i / (ps.length - 1) * (w - 2)).toFixed(1)},${(hi === lo ? h / 2 : 2 + (hi - p) / (hi - lo) * (h - 4)).toFixed(1)}`).join(" ")}"/></svg>`;
  }

  // --------------------------------------------- what's shown where
  const DAY = 86400, coinRanges = [["1D", DAY, "15m"], ["1W", 7 * DAY, "1h"], ["1M", 30 * DAY, "1h"], ["1Y", 365 * DAY, "1d"], ["All", 0, "all"]], valRanges = [["1D", DAY], ["1W", 7 * DAY], ["1M", 30 * DAY], ["All", 0]];
  let coinRange = "1D", valRange = "1W", candles = {key: "", list: []}, form = {};
  const live = o => o.Status === "open" || o.Status === "waiting";
  const cashAll = () => acct ? acct.cashCents + (acct.elsewhere || []).reduce((n, e) => n + (e.cashCents || 0), 0) : 0;

  // All of it, in cents. While the exchange doesn't answer there are no prices:
  // the last ones known count then (-1: there's none).
  const all = () => acct.holdings.reduce((n, h) => h.price > 0 || !inAll(h) || n < 0 ? n : priceOf(h.chain) ? n + worth(inAll(h), priceOf(h.chain)) : -1, acct.totalCents);
  // away: the exchange shown isn't answering.
  const away = () => !old && acct.holdings.some(h => !isUSD(h.chain) && h.ready) && !acct.holdings.some(h => !isUSD(h.chain) && h.price > 0);

  const pages = {
    home: {
      html: () => `<div data-p="note"></div><div class="big" data-p="total"></div><div class="chg" data-p="chg"></div><div class="chart" data-p="chart"></div>
        <div data-p="ranges"></div>${acts("")}<div data-p="going"></div><ul class="card" data-p="coins"></ul><div data-p="newer"></div>`,
      draw: () => {
        if (!acct) return;
        const hs = acct.holdings.filter(h => !isUSD(h.chain) || inAll(h) > 0);
        const total = all();
        const quiet = old && host && /isn't answering/.test(host.text || "");
        put(part("note"), quiet ? `<p class="note">${esc(host.text)}</p>` : away() ? `<p class="note">${esc(exName(exKey()) || "The exchange")} isn't answering. Your coins are still yours.</p>` : "");
        put(part("total"), total < 0 ? "–" : esc(dollars(total)));
        let was = 0, now = 0;
        for (const h of hs) { const m = mkt[h.chain], p = priceOf(h.chain); if (m && m.Open24 && p) { was += worth(inAll(h), m.Open24); now += worth(inAll(h), p); } }
        const by = now - was;
        put(part("chg"), was > 0 && now > 0 ? `${chg(now, was)} <span class="muted">${by < 0 ? "−" : "+"}${dollars(Math.abs(by))} in 24 hours</span>` : "");
        const span = valRanges.find(r => r[0] === valRange)[1], t = Math.floor(Date.now() / 1000);
        const vals = (hist && hist.Values || []).filter(v => !span || v.T >= t - span).map(v => [v.T, v.Cents]);
        if (vals.length && total >= 0) vals.push([Math.max(vals[vals.length - 1][0] + 1, t - t % 300), total]);
        chart(part("chart"), vals, dollars, hist ? "Your chart starts here" : "");
        put(part("ranges"), seg("val", valRanges.map(r => [r[0], r[0]]), valRange, "slim"));
        put(part("going"), snapGoing());
        const rows = hs.slice().sort((a, b) => (b.valueCents || 0) - (a.valueCents || 0)).map(h => {
          const c = chainOf(h.chain), price = priceOf(h.chain), m = mkt[h.chain] || {};
          return `<li><button class="row" type="button" data-coin="${esc(h.chain)}"><span class="ic">${icon(c)}</span><span><b>${esc(isUSD(h.chain) ? vaultOf(h.chain) : plainName(h.chain))}</b>
            <small>${isUSD(h.chain) ? "" : price ? short(price) + " " + chg(price, m.Open24) : "–"}</small></span>${isUSD(h.chain) ? "<span></span>" : spark(h.chain)}
            <span class="r"><b>${price ? dollars(worth(inAll(h), price)) : "–"}</b><small>${esc(coinOf(inAll(h), c.ticker, 6))}</small></span></button></li>`;
        });
        const where = [[exName(exKey()), acct.cashCents]].concat((acct.elsewhere || []).map(e => [e.name, e.cashCents || 0])).filter(e => e[1] > 0 && e[0]);
        rows.unshift(`<li class="row"><span class="ic">${icon({badge: "$", color: "#2D5D4C"})}</span><span><b>Dollars</b><small>${esc(where.length === 1 ? "at " + where[0][0] : where.map(e => `${e[0]} ${dollars(e[1])}`).join(" · "))}</small></span>
          <span></span><span class="r"><b>${dollars(cashAll())}</b><button class="link" type="button" data-do="cash" style="font-size:12.5px">Add test funds</button></span></li>`);
        put(part("coins"), rows.join(""));
        put(part("newer"), newer ? `<p class="newer">Your server has another version of this extension. <button class="link" type="button" data-do="newer">Get it</button></p>` : "");
      },
    },
    coin: {
      html: c => `<div class="big" data-p="price"></div><div class="chg" data-p="chg"></div><div class="chart" data-p="chart"></div><div data-p="ranges"></div>${acts(c.id)}
        <div data-p="note"></div><div data-p="going"></div><div class="card" data-p="have"></div><div data-p="more"></div>`,
      draw: c => {
        const price = snap && snap.price || priceOf(c.id), h = held(c.id), r = coinRanges.find(r => r[0] === coinRange);
        put(part("price"), price ? money(price) : "–");
        const pts = candles.key === c.id + r[0] ? candles.list.map(k => [k[0], k[4]]) : [];
        if (pts.length && price) pts.push([Math.max(pts[pts.length - 1][0] + 1, Math.floor(Date.now() / 1000)), price]);
        put(part("chg"), coinRange === "1D" ? (up => up && up + ` <span class="muted">in 24 hours</span>`)(chg(price, (mkt[c.id] || {}).Open24))
          : pts.length ? chg(price, pts[0][1], "since then") + ` <span class="muted">${coinRange === "All" ? "in all" : {"1W": "in a week", "1M": "in a month", "1Y": "in a year"}[coinRange]}</span>` : "");
        chart(part("chart"), pts, money, candles.key === c.id + r[0] ? "No prices yet" : "");
        put(part("ranges"), seg("range", coinRanges.map(r => [r[0], r[0]]), coinRange, "slim"));
        const waits = snap && !isPublic(c) && !(snap.buy && !snap.buy.end) && (snap.mempool > 0 || snap.walletPending > 0 || snap.vault && /^(funding|closing|exit_pending)$/.test(snap.vault.status));
        put(part("note"), trouble() + (waits && c.mineButtons ? `<p class="note">Waiting for the next block. <button class="btn mini" type="button" data-do="mine">${esc(c.mineButtons[0].label)}</button></p>` : ""));
        put(part("going"), going(c));
        const v = snap && snap.vault && snap.vault.status !== "closed" ? snap.vault : null, wallet = snap ? snap.walletSats : h ? h.walletSats : 0;
        const chip = v && {open: ["open", "Open"], funding: ["wait", "Confirming"], agreeing: ["wait", "Opening"], exit_pending: ["wait", "Exit requested"], exit_window: ["wait", "Exit window"], ready: ["wait", "Ready"], closing: ["", "Closing"]}[v.status];
        const row = (what, sats, tag) => `<div class="row two"><span><b>${what}${tag ? ` <span class="chip ${tag[0]}">${tag[1]}</span>` : ""}</b></span><span class="r"><b>${tag && tag[0] === "wait" && !sats ? "…" : esc(coinOf(sats, c.ticker))}</b><small>${price && (sats || !tag || tag[0] !== "wait") ? dollars(worth(sats, price)) : ""}</small></span></div>`;
        const els = h && h.elseSats || 0, many = exList().length > 1;
        put(part("have"), row("Wallet", wallet) + (snap && snap.walletPending > 0 ? row("On its way", snap.walletPending) : "")
          + row(many && (v || h && h.vaultSats) ? `Vault at ${esc(exName(exKey()))}` : "Vault", v ? v.userSats || (chip && chip[0] === "wait" ? v.userDeposit || v.locked : 0) : 0, chip) + (els ? row("Other vaults", els) : ""));
        const n = (alerts || []).filter(a => a.Chain === c.id).length;
        put(part("more"), `<div class="twob"><button class="btn" type="button" data-act="alert" data-chain="${esc(c.id)}">Price alert${n ? ` <span class="chip open">${n}</span>` : ""}</button><button class="btn" type="button" data-do="trade">Orders and vault</button></div>`);
      },
    },
    pick: {
      html: () => `<ul class="card" data-p="coins"></ul>`,
      draw: () => {
        if (!acct) return;
        const n = view.next, sats = h => n === "sell" || n === "swap" ? h.vaultSats + (h.elseSats || 0) + h.walletSats : h.walletSats;
        const hs = acct.holdings.filter(h => !isUSD(h.chain) && (n === "buy" || n === "get" || sats(h) > 0)).sort((a, b) => (b.valueCents || 0) - (a.valueCents || 0));
        put(part("coins"), hs.map(h => { const c = chainOf(h.chain); return `<li><button class="row" type="button" data-act="${n}" data-chain="${esc(h.chain)}"><span class="ic">${icon(c)}</span><span><b>${esc(plainName(h.chain))}</b><small>${esc(c.ticker)}</small></span><span></span><span class="r"><b>${esc(coinOf(sats(h), c.ticker, 6))}</b><small>${h.price ? dollars(worth(sats(h), h.price)) : ""}</small></span></button></li>`; }).join("")
          || `<li class="empty">No coins yet.</li>`);
      },
    },
    buy: {html: c => deal(c, "buy"), draw: c => drawDeal(c, "buy")},
    sell: {html: c => deal(c, "sell"), draw: c => drawDeal(c, "sell")},
    swap: {html: swapForm, draw: drawSwap},
    // It goes off as a notification of the browser (extension-button.js).
    alert: {
      html: () => `<form data-form="alert"><label for="ap">Tell me when the price reaches</label><div class="field"><input id="ap" inputmode="decimal" autocomplete="off" aria-label="Price in dollars" autofocus><button class="btn primary">Add alert</button></div>
        <div class="under"><span data-p="nowp"></span></div><p class="why" data-p="why" role="status"></p></form><div data-p="alerts"></div>`,
      draw: c => {
        const p = priceOf(c.id), list = (alerts || []).filter(a => a.Chain === c.id);
        put(part("nowp"), p ? "Now " + money(p) : "");
        const w = part("why");
        w.className = "why" + (form.error ? " bad" : ""); w.textContent = form.error || (X.quiet() ? "Notifications are off in Settings." : "");
        put(part("alerts"), !list.length ? "" : `<ul class="card" style="margin-top:14px">${list.map(a => `<li class="row two"><span><b>${a.Up ? "Rises" : "Falls"} to ${money(a.Price)}</b></span><button class="btn mini" type="button" data-unalert="${esc(a.ID)}" aria-label="Remove the alert at ${money(a.Price)}">Remove</button></li>`).join("")}</ul>`);
      },
    },
    send: {
      html: c => `<form data-form="send"><label for="to">To</label><div class="field"><input id="to" autocomplete="off" spellcheck="false" autocapitalize="off" placeholder="${pals && pals.User ? "Username or " : ""}${/^(usd)?sol$/.test(c.id) ? "Solana address" : c.evm ? "0x…" : c.signet ? "tb1…" : c.id === "ltc" ? "rltc1…" : "bcrt1…"}" autofocus></div>
        <div class="pals" data-p="pals" role="group" aria-label="Friends you paid before"></div>
        <label for="amt">Amount (${esc(c.ticker)})</label><div class="field"><input id="amt" inputmode="decimal" autocomplete="off" placeholder="0"><button class="btn" type="button" data-do="sendmax">Max</button></div>
        <div class="under"><span data-p="have"></span></div><label for="what">What for (optional)</label><div class="field"><input id="what" maxlength="80" autocomplete="off"></div><dl class="facts" data-p="facts"></dl><div data-p="tell"></div><div data-p="odd"></div><p class="why" data-p="why" role="status"></p><button class="btn primary block" data-p="go">Check</button></form>`,
      draw: c => {
        const h = held(c.id), q = form.quote, f = q && q.Friend, odd = !!(f && f.Changed), list = pals && pals.User && pals.List || [];
        put(part("pals"), q ? "" : list.slice(0, 5).map(p => `<button type="button" data-pal="${esc(p.User)}">${esc(p.User)}</button>`).join(""));
        put(part("odd"), !odd ? "" : `<div class="odd"><b>This is another wallet than the ${esc(f.User)} you paid on ${esc(new Date(f.Last * 1000).toLocaleDateString([], {month: "short", day: "numeric"}))}.</b> Ask ${esc(f.User)} for their check code.<label><input type="checkbox" id="trust"> They told me <span class="mono">${esc(f.Code)}</span></label></div>`);
        put(part("tell"), !f ? "" : `<label class="tell"><input type="checkbox" id="telling"${form.quiet ? "" : " checked"}> Tell ${esc(f.User)} it's from ${esc(pals && pals.User || "you")}</label>`);
        put(part("have"), h ? `${esc(coinOf(snap ? snap.walletSats : h.walletSats, c.ticker))} in your wallet` : "");
        put(part("facts"), !q ? "" : facts([["To", `${f ? `<b>${esc(f.User)}</b><br>` : ""}<span class="mono">${esc(q.Address)}</span>`], f && f.New && ["Check code", `<span class="mono">${esc(f.Code)}</span>${f.Match ? "<br>same as in the link" : ""}`], ["Arrives", esc(coinOf(q.Sats, c.ticker))], [c.evm ? "Fee, at most" : "Fee", esc(coinOf(q.Fee, q.FeeIn || c.ticker))],
          ["Total", esc(coinOf(q.Total, c.ticker))], ["Left in your wallet", esc(coinOf(q.Left, c.ticker))]]));
        const w = part("why");
        w.className = "why" + (form.error ? " bad" : "");
        w.textContent = form.error || (!q && form.code ? "From a payment link." : "") || (q ? [f && f.New ? `Your first payment to ${f.User}.` : "", /^Your vault is open/.test(q.Warn || "") ? "" : q.Warn, "This can't be undone."].filter(Boolean).join(" ") : "");
        part("go").textContent = form.checking ? "Checking…" : q ? `Send ${coinOf(q.Sats, c.ticker)}` : "Check";
        part("go").disabled = busy || !!form.checking || odd && !form.trust;
      },
    },
    get: {
      html: c => `<div data-p="addr"></div><div data-p="name"></div><div data-p="free"></div>
        <h2>Request a payment</h2><label for="askAmt">Amount (${esc(c.ticker)})</label><div class="field"><input id="askAmt" inputmode="decimal" autocomplete="off" placeholder="0"></div>
        <label for="askFor">What for (optional)</label><div class="field"><input id="askFor" maxlength="80" autocomplete="off"></div>`,
      draw: c => {
        const a = snap && snap.receiveAddr, link = a ? askLink(c, a) : "", what = link || a; // with an amount, the code above is the link's
        form.show = what;
        put(part("name"), !a || !pals || !pals.User ? "" : pals.On ? `<p class="muted" style="margin:8px 0 0">Friends can also send to <b>${esc(pals.User)}</b>.</p>`
          : `<button class="btn block" type="button" data-do="named">Let friends send to ${esc(pals.User)}</button><p class="muted" style="margin:6px 0 0;font-size:13px">Everyone on this server can then see your addresses.</p>`);
        put(part("addr"), a ? `<div class="qr" data-p="qr"></div><div class="addr">${esc(what)}</div><button class="btn block" type="button" data-do="copy">${link ? "Copy link" : "Copy"}</button>` : snap && isPublic(c) ? `<p class="muted">No address yet.</p>` : "");
        const box = part("qr");
        if (box) {
          box.hidden = form.qrOf !== what;
          if (form.qrOf === what) put(box, form.qr);
          else if (form.qrFor !== what) { const f = form; f.qrFor = what; call("/api/qr?text=" + encodeURIComponent(what)).then(r => { if (f.qrFor !== what) return; f.qr = r.SVG; f.qrOf = what; if (form === f) draw(); }).catch(() => {}); }
        }
        const s = snap && snap.starter, some = s && !s.got && !s.note;
        put(part("free"), !snap ? "" : some ? `<button class="btn primary block" type="button" data-do="starter">Get ${esc(coinOf(s.sats, c.ticker))} of starter coins</button>`
          : isPublic(c) ? "" : `<button class="btn primary block" type="button" data-do="faucet">Get 1 test ${esc(c.ticker)}</button>`);
      },
    },
    activity: {
      html: () => `<div data-p="orders"></div><div data-p="list"></div>`,
      draw: () => {
        const os = (orders && orders.Orders || []).filter(live);
        put(part("orders"), !os.length ? "" : `<h2 style="margin-top:0">Open orders</h2><ul class="card">${os.map(o => { const c = chainOf(o.Chain); return `<li class="row"><span class="ic">${icon(c)}</span><span><b>${o.Side === "sell" ? "Sell" : "Buy"} ${esc(coinOf(o.Left, c.ticker, 6))}</b>
          <small>${o.Trigger ? `when ${o.Above ? "above" : "below"} ${money(o.Trigger)}` : `at ${money(o.Price)}`}${o.ExName ? ` · ${esc(o.ExName)}` : ""}</small></span><span></span><button class="btn mini" type="button" data-cancel="${+o.ID}" data-chain="${esc(o.Chain)}" data-ex="${esc(o.Ex || "main")}" aria-label="Cancel order ${+o.ID}">Cancel</button></li>`; }).join("")}</ul>`);
        const es = hist && hist.Entries || [];
        let day = "";
        put(part("list"), !hist ? "" : !es.length ? `<p class="empty">Nothing yet.</p>` : es.slice(-60).reverse().map((e, i, all) => {
          const c = chainOf(e.Chain || "usd"), d = new Date(e.T * 1000), name = d.toDateString() === new Date().toDateString() ? "Today" : d.toLocaleDateString([], {month: "short", day: "numeric", year: d.getFullYear() === new Date().getFullYear() ? undefined : "numeric"});
          const w = what(e, c), top = name !== day ? `${i ? "</ul>" : ""}<h2${!i && !os.length ? ` style="margin-top:0"` : ""}>${esc(name)}</h2><ul class="card">` : "";
          day = name;
          return `${top}<li class="row"><span class="ic">${icon(e.Kind === "cash" ? {badge: "$", color: "#2D5D4C"} : c)}</span><span><b>${esc(w[0])}</b><small>${d.toLocaleTimeString([], {hour: "numeric", minute: "2-digit"})}${w[1] ? " · " + esc(w[1]) : ""}</small></span><span></span><span class="r"><b>${esc(w[2])}</b><small>${esc(w[3])}</small></span></li>${i === all.length - 1 ? "</ul>" : ""}`;
        }).join(""));
      },
    },
  };
  // what an entry of the wallet's history was: words, a detail, coins, dollars.
  function what(e, c) {
    const t = c.ticker, s = coinOf(e.Sats || 0, t, 6), at = hist.Names && hist.Names[e.At || ""] || "", $$ = e.Cents ? dollars(e.Cents) : "", more = [at, e.Fee && "fee " + dollars(e.Fee)].filter(Boolean).join(" · ");
    switch (e.Kind) {
    case "buy": return ["Bought " + t, more, "+" + s, "−" + $$];
    case "sell": return ["Sold " + t, more, "−" + s, "+" + $$];
    case "cash": return ["Test funds", at, "+" + $$, ""];
    case "send": return ["Sent " + t, "to " + (e.Who || shortId(e.Note)) + (e.Text ? ": " + e.Text : ""), "−" + s, ""];
    case "got": return ["Received " + t, "from " + e.Who + (e.Text ? ": " + e.Text : ""), "+" + s, ""];
    case "starter": return ["Starter coins", "", "+" + s, ""];
    }
    return [{lock: "Locked in a vault", settle: "Vault settled", exit: "Exit requested", claim: "Claimed alone", capacity: "Vault topped up", movein: "Moved into your vault", moveout: "Moved to the exchange"}[e.Kind] || e.Kind, at, e.Sats ? s : "", ""];
  }
  // (without the address: "North isn't answering (https://...)." )
  const bare = t => String(t || "").replace(/ \(https?:[^)]*\)/, "").replace(/^Can't reach the exchange at .*/, "The exchange isn't answering.");
  const trouble = () => { const t = snap && (snap.nodeDown || snap.exchangeDown || snap.unfinished); return t ? `<p class="note">${esc(bare(t).split(/(?<=[.:]) /)[0].replace(/:$/, "."))}</p>` : ""; };
  // going is a buy that's under way, step by step, or how it ended.
  function going(c) {
    const b = snap && snap.buy;
    if (!b) return "";
    const on = !b.end, m = c.mineButtons && c.mineButtons[0];
    return `<div class="card going"><div class="top"><b>${on ? b.give ? `Swapping ${esc(coinOf(b.give, chainOf(b.with).ticker))} into ${esc(c.ticker)}` : `Buying ${esc(coinOf(b.sats, c.ticker))}` : b.ok ? esc(b.end) : b.give ? "Not swapped" : "Not bought"}</b><button class="btn mini" type="button" data-do="stopbuy">${on ? "Stop" : "OK"}</button></div>${
      on ? `<ol class="steps">${b.steps.map((s, i) => `<li class="${esc(s.state)}"><span class="n">${s.state === "done" ? "✓" : i + 1}</span><span>${esc(s.text)}</span></li>`).join("")}</ol><p>${esc(b.why || (b.block ? "Waiting for the next block." : "Working on it."))}${b.block && !isPublic(c) && m ? ` <button class="btn mini" type="button" data-do="mine">${esc(m.label)}</button>` : ""}</p>`
        : b.ok ? "" : `<p>${esc(b.end)}.</p>`}</div>`;
  }
  const snapGoing = () => snap && snap.buy ? going(snap.chain) : "";

  // --------------------------------------------- buying and selling
  let unit = "usd", payWith = "";
  try { payWith = localStorage.getItem("ck-pay") || ""; } catch (e) {}
  if (!isUSD(payWith)) payWith = "";
  const dollarVaults = () => (acct && acct.holdings || []).filter(h => isUSD(h.chain) && h.vaultSats > 0);
  // With dollars on more than one network, which one.
  const vaultOf = id => chains.filter(c => isUSD(c.id) && c.ready).length > 1 && chainOf(id).net ? "Dollars on " + chainOf(id).net : "Dollar vault";
  const deal = (c, side) => `<div data-p="note"></div><div data-p="going"></div><form data-form="deal" data-p="form"><div class="amt"><span data-p="sign"></span><input id="amt" inputmode="decimal" autocomplete="off" placeholder="0" aria-label="Amount" autofocus><span data-p="tick"></span></div>
    <div class="under"><span data-p="about"></span><span><button class="link" type="button" data-do="unit" data-p="unit"></button> &nbsp;<button class="link" type="button" data-do="max">Max</button></span></div>
    <div data-p="pay"></div><div data-p="ex"></div><dl class="facts" data-p="facts"></dl><p class="why" data-p="why" role="status"></p><button class="btn primary block" data-p="go"></button></form><div data-p="lockbox"></div>`;
  // Dollars into coins. A buyer pays the next whole cent and a seller gets the last one, so a buy for $100 is rounded down
  // ($100.00, not $100.01) and a sale for $100 up.
  const buyFor = sats => view.name === "sell" ? Math.ceil(sats) : Math.floor(sats);
  // The amount in the coin, from what's typed in dollars or in the coin.
  function typed(c) {
    const n = read(($("amt") || {}).value), price = (form.offer && form.offer.Price) || snap && snap.price || priceOf(c.id);
    if (form.max && form.maxText === $("amt").value) return form.max;
    // (worked out once, when it's typed: it doesn't move with the price)
    return form.sats = form.sats || (unit === "usd" ? price ? buyFor(n * 1e14 / price) : 0 : Math.round(n * 1e8));
  }
  // Everything a buy costs, with the fee and the coins the exchange sends first to open the vault.
  const totalOf = q => { const now = q.Cost + (q.TradeFee || 0) + (q.First ? q.FirstCents : 0), most = q.CostMost + (q.TradeFeeMost || 0) + (q.First ? q.FirstMost : 0);
    return dollars(now) + (most > now ? ` <span class="muted">(at most ${dollars(most)})</span>` : ""); };
  // The exchange's fee on the trade, in the total (exchange/fee.go).
  const feeRow = (rate, cents) => rate > 0 && [`Fee (${+(rate / 100).toFixed(2)}%)`, dollars(cents || 0)];
  function drawDeal(c, side) {
    const sats = typed(c), buy = side === "buy", o = form.offer && form.offerFor === askFor(c, side) ? form.offer : null, q = form.quote && form.offerFor === askFor(c, side) ? form.quote : null;
    const price = o && o.Price || snap && snap.price || priceOf(c.id), on = snap && snap.buy && !snap.buy.end;
    put(part("note"), trouble()); put(part("going"), going(c));
    const lockFirst = !buy && form.offers && !form.offers.some(e => e.Vault || e.Down);
    part("form").hidden = !!(buy && on || lockFirst);
    drawLock(c, lockFirst);
    put(part("sign"), unit === "usd" ? "$" : ""); put(part("tick"), unit === "usd" ? "" : esc(c.ticker));
    put(part("about"), !price ? "" : unit === "usd" ? "≈ " + esc(coinOf(sats, c.ticker, 6)) : "≈ " + dollars(worth(sats, price)));
    put(part("unit"), unit === "usd" ? "In " + esc(c.ticker) : "In dollars");
    const dv = dollarVaults();
    put(part("pay"), !dv.length ? "" : `<span class="fl">${buy ? "Pay with" : "Get paid in"}</span>` + seg("pay", [["", "Cash", buy ? dollars(cashAt(form.ex)) : ""], ...dv.map(h => [h.chain, vaultOf(h.chain), buy ? coinOf(h.vaultSats, "USD") : ""])], paying()));
    const list = form.offers || [];
    put(part("ex"), list.length < 2 ? "" : `<span class="fl">Exchange</span>` + (list.length > 3 ? `<div class="field"><select id="exsel" aria-label="Exchange">${list.map(e => `<option value="${esc(e.Key)}"${e.Key === form.ex ? " selected" : ""}>${esc(e.Name)}${e.Down ? "" : " · " + (sats && e.Total ? dollars(e.Total) : money(e.Price))}</option>`).join("")}</select></div>`
      : seg("ex", list.map(e => [e.Key, esc(e.Name), e.Down ? "not answering" : (sats && e.Total ? dollars(e.Total) : e.Price ? money(e.Price) : "–") + (e.Best && sats && !list.some(o => o.Worse < 0) ? " ✓" : "")]), form.ex)));
    const err = !sats ? "" : bare(buy ? q && q.Error || "" : o && !o.Can ? o.Why : ""), said = !!err && trouble().includes(esc(err));
    put(part("facts"), !sats || !price || err ? "" : buy ? !q ? "" : facts([["Price", money(q.Price)], feeRow(q.Rate, q.TradeFee), q.First > 0 && ["To open your vault", `${dollars(q.FirstCents)} <span class="muted">(${esc(coinOf(q.First, q.FirstTicker))})</span>`], ["Total", totalOf(q)],
      q.Lock > 0 && ["Locked in your vault", esc(coinOf(q.Lock, c.ticker))], q.Fee > 0 && ["Vault fee", esc(coinOf(q.Fee, c.ticker))], q.Blocks > 0 && ["Time", blocks(c, q.Blocks)]])
      : facts([["Price", money(price)], o && feeRow(o.Rate, o.Charge), ["You get", o ? dollars(o.Total) : "…"]]));
    const w = part("why");
    w.className = "why" + (err ? " bad" : "");
    put(w, said ? "" : esc(err) + (q && q.NeedCoins && err ? ` <button class="link" type="button" data-act="get" data-chain="${esc(c.id)}">Get some</button>` : q && q.NeedCash && err ? ` <button class="link" type="button" data-do="cash">Add test funds</button>` : ""));
    const b = part("go"), label = (buy ? "Buy" : "Sell") + (sats ? " " + coinOf(sats, c.ticker) : "");
    b.textContent = busy ? (buy ? "Buying…" : "Selling…") : label;
    b.disabled = busy || !sats || !!err || !(buy ? q : o);
  }
  // Swapping gives a coin from its vault for another one. The wallet gets the
  // other coin's vault ready by itself (wallet/buy.go, "convert").
  let into = "";
  try { into = localStorage.getItem("ck-into") || ""; } catch (e) {}
  const intoList = c => (acct && acct.holdings || []).filter(h => !isUSD(h.chain) && h.chain !== c.id && h.ready).map(h => h.chain);
  const intoOf = c => { const l = intoList(c); return l.includes(into) ? into : l[0] || ""; };
  const swapFor = c => [c.id, "swap", typed(c), intoOf(c)].join("|");
  function swapForm() {
    return `<div data-p="note"></div><form data-form="swap" data-p="form"><div class="amt"><span data-p="sign"></span><input id="amt" inputmode="decimal" autocomplete="off" placeholder="0" aria-label="Amount to swap" autofocus><span data-p="tick"></span></div>
    <div class="under"><span data-p="about"></span><span><button class="link" type="button" data-do="unit" data-p="unit"></button> &nbsp;<button class="link" type="button" data-do="max">Max</button></span></div>
    <label for="into">Into</label><div class="field" data-p="into"></div>
    <div data-p="ex"></div><dl class="facts" data-p="facts"></dl><p class="why" data-p="why" role="status"></p><button class="btn primary block" data-p="go"></button></form><div data-p="lockbox"></div>`;
  }
  function drawSwap(c) {
    const sats = typed(c), id = intoOf(c), to = chainOf(id), ready = form.quotes && form.offerFor === swapFor(c), q = ready && form.quotes[form.ex] || null, price = snap && snap.price || priceOf(c.id);
    put(part("note"), trouble());
    const lockFirst = form.offers && !form.offers.some(e => e.Vault || e.Down);
    part("form").hidden = !!lockFirst;
    drawLock(c, lockFirst);
    put(part("sign"), unit === "usd" ? "$" : ""); put(part("tick"), unit === "usd" ? "" : esc(c.ticker));
    put(part("about"), !price ? "" : unit === "usd" ? "≈ " + esc(coinOf(sats, c.ticker, 6)) : "≈ " + dollars(worth(sats, price)));
    put(part("unit"), unit === "usd" ? "In " + esc(c.ticker) : "In dollars");
    put(part("into"), `<span class="ic">${icon(to)}</span><select id="into">${intoList(c).map(h => `<option value="${esc(h)}"${h === id ? " selected" : ""}>${esc(plainName(h))}</option>`).join("")}</select>`);
    const list = (form.offers || []).filter(e => e.Vault === "open" && !e.Down);
    put(part("ex"), list.length < 2 ? "" : `<span class="fl">Exchange</span>` + seg("ex", list.map(e => { const o = ready && form.quotes[e.Key]; return [e.Key, esc(e.Name), sats && o && !o.Error ? esc(coinOf(o.Sats, to.ticker, 6)) : ""]; }), form.ex));
    const busyVault = form.offers && !list.length && !lockFirst;
    const err = busyVault ? `Your ${c.ticker} vault isn't ready yet.` : sats && q ? bare(q.Error || "") : "", said = !!err && trouble().includes(esc(err));
    put(part("facts"), !sats || !q || err ? "" : facts([feeRow(q.Rate, q.TradeFee), ["You get", "≈ " + esc(coinOf(q.Sats, to.ticker, 6))], ["At least", esc(coinOf(q.Least, to.ticker, 6))],
      q.First > 0 && ["To open your vault", `${dollars(q.FirstCents)} of your cash`],
      q.Lock > 0 && ["Locked in your vault", esc(coinOf(q.Lock, to.ticker))], q.Fee > 0 && ["Vault fee", esc(coinOf(q.Fee, to.ticker))], q.Blocks > 0 && ["Time", blocks(to, q.Blocks)]]));
    const w = part("why");
    w.className = "why" + (err ? " bad" : "");
    put(w, said ? "" : esc(err) + (q && q.NeedCoins && err ? ` <button class="link" type="button" data-act="get" data-chain="${esc(id)}">Get some</button>` : ""));
    const b = part("go");
    b.textContent = busy ? "Swapping…" : "Swap" + (sats ? " " + coinOf(sats, c.ticker) : "");
    b.disabled = busy || !sats || !!err || !q;
  }
  // Ask every exchange that has a vault of this coin what it comes to there.
  async function askSwap() {
    const c = chainOf(view.chain), f = form, sats = typed(c), id = intoOf(c), n = f.n = (f.n || 0) + 1;
    if (!id) return;
    try {
      const v = await call(`/api/exchanges?chain=${encodeURIComponent(c.id)}&side=sell&sats=${sats}`);
      if (f !== form || n !== f.n) return;
      f.offers = v.List || [];
      const list = f.offers.filter(e => e.Vault === "open" && !e.Down), quotes = {};
      await Promise.all(list.map(async e => { quotes[e.Key] = await call(at("/api/buy", e.Key), {Chain: id, With: c.id, Give: sats}).catch(x => ({Error: x.message})); }));
      if (f !== form || n !== f.n || sats !== typed(c) || id !== intoOf(c)) return;
      const good = list.filter(e => !quotes[e.Key].Error).sort((a, b) => quotes[b.Key].Sats - quotes[a.Key].Sats);
      if (!f.hand || !quotes[f.ex]) f.ex = (good[0] || list.find(e => e.Key === exKey()) || list[0] || {Key: exKey()}).Key;
      f.quotes = quotes; f.offer = f.offers.find(e => e.Key === f.ex) || null; f.offerFor = swapFor(c);
      draw();
    } catch (e) { /* asked again below */ }
  }
  const ask = auto => view.name === "swap" ? askSwap() : askDeal(auto);
  // Selling is out of a vault: without one, this locks the coins first.
  function drawLock(c, on) {
    const box = part("lockbox");
    box.hidden = !on;
    if (!on) return;
    const most = snap ? snap.maxLock > 0 ? snap.maxLock : Math.max(0, snap.walletSats - (c.evm ? 1e6 : 3000)) : 0, v = snap && snap.vault, wait = v && v.status !== "closed" && v.status !== "open";
    form.most = most;
    put(box, !snap ? "" : wait ? "" : most <= 0 ? `<p>No ${esc(c.ticker)} in your wallet. <button class="link" type="button" data-act="get" data-chain="${esc(c.id)}">Get some</button></p>`
      : `<form data-form="lock"><p><b>Lock ${esc(c.ticker)} in your vault to ${view.name} it</b></p><label for="lk">Amount (${esc(c.ticker)})</label><div class="field"><input id="lk" inputmode="decimal" autocomplete="off" value="${plain(Math.min(most, 1e8))}"><button class="btn" type="button" data-do="lockmax">Max</button></div>
        <button class="btn primary block">Lock</button></form>`);
  }
  const cashAt = key => !acct ? 0 : key === exKey() || !key ? acct.cashCents : ((acct.elsewhere || []).find(e => e.key === key) || {}).cashCents || 0;
  const paying = () => dollarVaults().some(h => h.chain === payWith) ? payWith : "";
  const askFor = (c, side) => [c.id, side, typed(c), form.ex, paying()].join("|");
  // ask what the amount comes to at every exchange, and what buying it takes.
  async function askDeal(auto) {
    const c = chainOf(view.chain), side = view.name, f = form, sats = typed(c), n = f.n = (f.n || 0) + 1, w = paying();
    try {
      const v = await call(`/api/exchanges?chain=${encodeURIComponent(c.id)}&side=${side}&sats=${sats}${w ? "&with=" + w : ""}`);
      if (f !== form || n !== f.n) return;
      const list = v.List || [], best = list.find(e => e.Best && e.Can), here = list.find(e => e.Key === f.ex);
      f.offers = list;
      // The best price, unless one was picked here or on the full page.
      if (!f.hand && auto !== false) f.ex = v.Auto && best ? best.Key : here && !here.Down ? here.Key : (list.find(e => e.Key === v.Picked && !e.Down) || list.find(e => !e.Down) || list[0] || {}).Key;
      if (!f.hand && side === "sell") { const has = list.find(e => e.Key === f.ex && e.Vault) || list.find(e => e.Vault === "open"); if (has) f.ex = has.Key; }
      let q = null;
      if (side === "buy" && sats) q = await call(at("/api/buy", f.ex), {Chain: c.id, Sats: sats, Most: 0, With: w});
      if (f !== form || n !== f.n || sats !== typed(c)) return;
      f.offer = list.find(e => e.Key === f.ex) || null; f.quote = q;
      f.offerFor = [c.id, side, sats, f.ex, w].join("|");
      draw();
    } catch (e) { /* asked again below */ }
  }
  let soon = 0;
  const askSoon = () => { clearTimeout(soon); soon = setTimeout(ask, 250); };
  async function most() {
    const c = chainOf(view.chain), f = form;
    if (view.name === "swap") {
      const q = (f.quotes || {})[f.ex], e = (f.offers || []).find(e => e.Key === f.ex), free = e ? Math.max(0, e.User - (e.Hold || 0)) : 0;
      f.max = !q ? 0 : q.Can < free ? Math.floor(q.Can * .995) : free; // (the exchange's room moves with the prices)
    } else if (view.name === "sell") { const e = (f.offers || []).find(e => e.Key === f.ex); f.max = e ? Math.max(0, e.User - (e.Hold || 0)) : 0; }
    else {
      try { f.max = (await call(at("/api/buy", f.ex), {Chain: c.id, Sats: 1e4, Most: 0, With: paying()})).Can || 0; } catch (e) { toast(e.message, true); return; }
      f.max = Math.floor(f.max / 1e4) * 1e4; // (a little room for the price to move)
    }
    if (f !== form) return;
    const price = f.offer && f.offer.Price || priceOf(c.id);
    $("amt").value = f.maxText = unit === "usd" ? (worth(f.max, price) / 100).toFixed(2) : plain(f.max);
    draw(); askSoon();
  }

  // Payment links (wallet/requests.go), as on the full page: one pasted in the
  // To box fills in the rest and checks it; Send stays with the user.
  function payLink(t) {
    const m = String(t).match(/#\/pay\?([^#\s]+)/);
    if (!m) return null;
    const q = new URLSearchParams(m[1]), get = (k, most) => (q.get(k) || "").trim().slice(0, most), amount = get("amount", 24);
    const l = {to: get("to", 100), coin: get("coin", 16), amount: /^\d+(\.\d+)?$/.test(amount) && +amount > 0 ? amount : "", text: get("for", 80), code: get("code", 20)};
    return l.to && /^[a-z0-9]+$/.test(l.coin) ? l : null;
  }
  function fromLink(l) {
    if (!chains.some(c => c.id === l.coin)) { $("to").value = ""; toast("That link asks for a coin this server doesn't have.", true); return; }
    go({name: "send", chain: l.coin, from: view.from});
    $("to").value = l.to; $("amt").value = l.amount; $("what").value = l.text; form.code = l.code;
    if (l.amount) submit.send(); else { draw(); $("amt").focus(); }
  }
  function askLink(c, addr) {
    const sats = Math.round(read(form.askAmt || "") * 1e8);
    if (!(sats > 0)) return "";
    const named = pals && pals.User && pals.On, q = new URLSearchParams({to: named ? pals.User : addr, coin: c.id, amount: plain(sats)});
    if (form.askFor) q.set("for", form.askFor);
    if (named) q.set("code", pals.Code);
    return X.server + "/#/pay?" + q;
  }

  const submit = {
    async deal() {
      const c = chainOf(view.chain), buy = view.name === "buy", q = form.quote, sats = typed(c), ex = form.ex;
      if (form.offerFor !== askFor(c, view.name) || part("go").disabled) return;
      const ok = await act(buy ? {chain: c.id, action: "buy", sats, price: q.Most, fee: q.Rate || 0, ...(paying() ? {with: paying()} : {})} : {chain: c.id, action: "order", side: "sell", sats, price: Math.round((form.offer.Price || 0) * 0.99), fee: form.offer.Rate || 0, ...(paying() ? {to: paying()} : {})}, ex, buy ? "" : `Sold ${coinOf(sats, c.ticker)} for ${dollars(form.offer.Total)}`);
      if (!ok) return;
      if (buy) setBought(c.id);
      if (ex !== exKey()) await pick(ex);
      go({name: "coin", chain: c.id});
    },
    async swap() {
      const c = chainOf(view.chain), id = intoOf(c), sats = typed(c), ex = form.ex, q = form.quotes && form.quotes[ex];
      if (!q || form.offerFor !== swapFor(c) || part("go").disabled) return;
      if (!await act({chain: id, action: "convert", with: c.id, sats, least: q.Least, fee: q.Rate || 0}, ex, q.Blocks ? "" : undefined)) return;
      if (q.Blocks) setBought(id);
      if (ex !== exKey()) await pick(ex);
      go({name: "coin", chain: id});
    },
    async alert() {
      const c = chainOf(view.chain), p = Math.round(read($("ap").value) * PD), now = priceOf(c.id);
      form.error = !(p > 0) ? "Type a price in dollars." : !now ? "There's no price for this coin yet." : p === now ? "That's the price now." : "";
      if (!form.error) {
        try { alerts = await alertsDo({Op: "add", Alert: {ID: Date.now().toString(36) + Math.random().toString(36).slice(2, 6), Chain: c.id, Ticker: c.ticker, Price: p, Up: p > now}}); $("ap").value = ""; toast("Alert added"); }
        catch (e) { form.error = e.message; }
      }
      draw(); $("ap").focus();
    },
    async lock() {
      const c = chainOf(view.chain), sats = Math.min(form.most, Math.round(read($("lk").value) * 1e8));
      if (sats <= 0) { $("lk").focus(); return; }
      if (await act({chain: c.id, action: "lock", sats}, form.ex, `Locking ${coinOf(sats, c.ticker)} in your vault`)) go({name: "coin", chain: c.id});
    },
    async send() {
      const c = chainOf(view.chain), f = form, q = f.quote;
      if (q) {
        if (await act({chain: c.id, action: "send", address: f.req.address, sats: q.Sats, all: f.req.all, code: f.req.code, text: $("what").value.trim(), ...(q.Friend ? {tell: !f.quiet, pays: q.Friend.Pays, trust: !!f.trust} : {})}, "", `Sent ${coinOf(q.Sats, c.ticker)}${q.Who ? " to " + q.Who : ""}`)) go({name: "coin", chain: c.id});
        else { f.quote = null; draw(); }
        return;
      }
      const req = f.req = {chain: c.id, address: $("to").value.trim(), sats: Math.round(read($("amt").value) * 1e8), all: !!f.all, code: f.code || ""};
      f.trust = false;
      f.error = !req.address ? pals && pals.User ? "Type a username, or paste an address." : "Type or paste an address." : !req.all && req.sats <= 0 ? "Type how much to send." : "";
      if (f.error) { draw(); $(!req.address ? "to" : "amt").focus(); return; }
      f.checking = true; draw();
      let r;
      try { r = await call(at("/api/send"), req); } catch (e) { r = {Error: e.message}; }
      if (f !== form) return;
      f.checking = false;
      if (f.req !== req) return;
      f.error = r.Error || ""; f.quote = r.Error ? null : r;
      if (f.quote && req.all) $("amt").value = plain(r.Sats);
      draw();
    },
    async pin() {
      const pin = $("pin").value, b = main.querySelector("form button"), p = part("say");
      if (!pin) return;
      b.disabled = true; p.textContent = "";
      const r = await X.ask({op: "unlock", key: W.key, pin}, 60000);
      b.disabled = false;
      wrong = "";
      if (r && r.state === "open") { host.state = "open"; host.text = ""; old = false; stage(); refresh(true); return; }
      p.textContent = wrong = r && r.text || "That didn't work. Try again.";
      $("pin").value = ""; $("pin").focus();
    },
  };
  const alertsDo = async body => { const v = await call("/api/alerts", body); if (v.Error) throw new Error(v.Error); return v.Alerts || []; };
  const pick = async key => { try { exs = await call("/api/exchanges", {Op: "pick", Key: key, On: !!(exs && exs.Auto)}); } catch (e) {} };

  // ------------------------------------------------------------- clicks
  main.addEventListener("submit", e => { e.preventDefault(); const f = submit[e.target.dataset.form]; if (f) f(); });
  main.addEventListener("input", e => {
    if (e.target.id === "trust") { form.trust = e.target.checked; draw(); }
    else if (e.target.id === "telling") form.quiet = !e.target.checked;
    else if (e.target.id === "what") { /* sent along as it is then */ }
    else if (/^ask/.test(e.target.id)) { form[e.target.id] = e.target.value.trim(); draw(); }
    else if (view.name === "send" && stage.now === "wallet") {
      if (e.target.id === "to") { form.code = ""; const l = payLink(e.target.value); if (l) { fromLink(l); return; } }
      if (e.target.id === "amt") form.all = false; form.quote = null; form.req = null; form.error = ""; form.checking = false; draw(); }
    else if (e.target.id === "amt") { form.sats = 0; draw(); askSoon(); }
  });
  main.addEventListener("change", e => {
    if (e.target.id === "into") { into = e.target.value; try { localStorage.setItem("ck-into", into); } catch (x) {} draw(); askSwap(); }
    if (e.target.id === "exsel") { form.ex = e.target.value; form.hand = true; draw(); askDeal(false); }
  });
  document.addEventListener("click", async e => {
    const b = e.target.closest("button");
    if (!b || b.disabled) return;
    const d = b.dataset, c = view.chain ? chainOf(view.chain) : null;
    if (d.go) go({name: d.go});
    else if (b.id === "back") back();
    else if (b.id === "full") full(view.chain, {coin: "trade", buy: "trade", sell: "trade", swap: "trade", alert: "trade", send: "wallet", get: "wallet", activity: "history"}[view.name] || "");
    else if (b.id === "lock") { b.disabled = true; await X.ask({op: "lock", key: W.key}, 5000); b.disabled = false; X.forget(); clear(); view = {name: "home"}; lost(); beat(); }
    else if (isUSD(d.coin)) full(d.coin, "trade");
    else if (d.coin) go({name: "coin", chain: d.coin});
    else if (d.act) go(d.chain ? {name: d.act, chain: d.chain, from: view.name === "coin" ? {name: "coin", chain: d.chain} : view} : {name: "pick", next: d.act});
    else if (d.val) { valRange = d.val; draw(); }
    else if (d.range) { coinRange = d.range; draw(); loadCandles(); }
    else if (d.pay != null) { payWith = d.pay; try { payWith ? localStorage.setItem("ck-pay", payWith) : localStorage.removeItem("ck-pay"); } catch (x) {} if (form.max) { form.max = 0; form.sats = 0; } draw(); askDeal(); }
    else if (d.ex && d.cancel == null) { form.ex = d.ex; form.hand = true; draw(); ask(false); }
    else if (d.pal) { $("to").value = d.pal; form.code = ""; form.quote = null; form.req = null; form.error = ""; draw(); $("amt").focus(); }
    else if (d.unalert) { try { alerts = await alertsDo({Op: "remove", ID: d.unalert}); } catch (x) { toast(x.message, true); } draw(); }
    else if (d.cancel) act({chain: d.chain, action: "cancel", id: +d.cancel}, d.ex, "Order cancelled");
    else switch (d.do) {
    case "full": full(); break;
    case "newer": await chrome.tabs.create({url: X.server + "/extension"}); window.close(); break;
    case "trade": full(view.chain, "trade"); break;
    case "again": host = null; stage(); await X.ask({op: "stop", key: W.key}, 3000); for (let i = 0; i < 100 && await kept(); i++) await sleep(100); beat(); break;
    case "cash": act({chain: ((acct && acct.holdings || []).find(h => h.ready) || {chain: "btc"}).chain, action: "cash"}, form.ex, "Test funds added"); break;
    case "stopbuy": case "starter": case "faucet": act({chain: view.chain || snap.chain.id, action: d.do}, "", d.do === "stopbuy" ? "" : undefined); break;
    case "mine": { const m = (c || snap.chain).mineButtons[0]; act({chain: (c || snap.chain).id, action: "mine", n: m.n || 0, secs: m.secs || 0}); break; }
    case "unit": { const s = typed(c), p = form.offer && form.offer.Price || priceOf(c.id); const most = form.max && s === form.max; unit = unit === "usd" ? "coin" : "usd"; form.max = form.sats = 0; if (s) $("amt").value = unit === "usd" ? (worth(s, p) / 100).toFixed(2) : plain(s, most ? 8 : 6);
      if (most) { form.max = s; form.maxText = $("amt").value; } // (all of it, not a crumb less)
      draw(); askSoon(); $("amt").focus(); break; }
    case "max": most(); break;
    case "named":
      b.disabled = true;
      try { const v = await call("/api/friends", {Op: "on"}); if (v.Error) throw new Error(v.Error); pals = v; toast(`Friends can now send to ${v.User}`); } catch (x) { toast(x.message, true); }
      b.disabled = false; draw(); break;
    case "sendmax": form.all = true; form.quote = null; submit.send(); break;
    case "lockmax": $("lk").value = plain(form.most); break;
    case "copy": try { await navigator.clipboard.writeText(form.show); toast("Copied"); } catch (x) { toast("Select the text above and copy it.", true); }
    }
  });
  let touched = 0;
  for (const k of ["pointerdown", "keydown"]) addEventListener(k, () => { if (Date.now() - touched > 10000 && W.key) { touched = Date.now(); X.tell({op: "used", key: W.key}); } });

  // ------------------------------------------------------------- fresh numbers
  // Each has its own pace; what isn't shown isn't asked for.
  let timer = 0, due = {}, running = 0;
  async function loadCandles() {
    const id = view.chain, r = coinRanges.find(r => r[0] === coinRange), key = id + r[0];
    try {
      const v = await call(`/api/candles?chain=${encodeURIComponent(id)}&interval=${r[2]}&since=${r[1] ? Math.floor(Date.now() / 1000) - r[1] : 0}`);
      if (view.chain !== id || coinRange !== r[0]) return;
      candles = {key, list: (v.Candles || []).filter(k => !r[1] || k[0] >= Date.now() / 1000 - r[1])};
      draw();
    } catch (e) { /* next time */ }
  }
  const loads = {
    chains: [60000, () => true, async () => { chains = await call("/api/chains"); }],
    exs: [30000, () => true, async () => { const v = await call("/api/exchanges"); exs = v; }],
    acct: [4000, () => true, async () => { const a = await call(at("/api/account")); if (a && a.holdings) { acct = a; old = false; } }],
    mkt: [45000, () => true, async () => { const m = {}, list = (await call(at("/api/markets"))).Coins; if (!list) throw new Error("not now"); for (const k of list) m[k.Chain] = k; mkt = m; }],
    hist: [30000, () => view.name === "home" || view.name === "activity", async () => { hist = await call("/api/history"); }],
    orders: [8000, () => view.name === "activity", async () => { orders = await call("/api/orders"); }],
    snap: [2500, () => !!(view.chain || view.name === "home" && bought), async () => {
      const id = view.chain || bought, was = turn, s = await call(at("/api/state?chain=" + encodeURIComponent(id)));
      if ((view.chain || bought) !== id || was !== turn || !s || !s.chain) return;
      snap = s;
      if (id === bought && !s.buy && !busy) setBought("");
    }],
    pals: [60000, () => view.name === "send" || view.name === "get", async () => { const was = !!(pals && pals.User); pals = await call("/api/friends"); if (!was && pals.User && view.name === "send" && $("to")) $("to").placeholder = "Username or " + $("to").placeholder; }],
    alerts: [10000, () => view.name === "coin" || view.name === "alert", async () => { alerts = await alertsDo(); }],
    candles: [30000, () => view.name === "coin", loadCandles],
    deal: [5000, () => /^(buy|sell|swap)$/.test(view.name), () => ask()],
    notes: [4000, () => true, notices],
  };
  async function refresh(now) {
    clearTimeout(timer);
    if (now) for (const k of ["acct", "snap", "orders", "candles", "deal", "pals"]) due[k] = 0;
    if (now === true && view.name !== "coin") due.hist = 0;
    if (host && host.state === "open" && running < 2) {
      running++;
      const t = Date.now();
      await Promise.all(Object.entries(loads).map(async ([k, [every, wanted, load]]) => {
        if ((due[k] || 0) > t || !wanted()) return;
        due[k] = t + every;
        try { await load(); draw(); } catch (e) { due[k] = Math.min(due[k], Date.now() + 3000); }
      }));
      running--;
      if (acct && !old && !host.pinOn) try { localStorage.setItem(X.last, JSON.stringify({key: W.key, acct, chains, mkt, exs})); } catch (e) {}
      if (host && host.pinOn) X.forget();
    }
    clearTimeout(timer); timer = setTimeout(refresh, 1000);
  }
  // Fills and orders that ended, once, whichever page is open (as on the full page).
  const seen = {run: null, id: 0};
  async function notices() {
    const v = await call("/api/notices?since=0");
    let k = {};
    try { k = JSON.parse(localStorage.getItem("ck-notice") || "{}"); } catch (e) {}
    const from = Math.max(k.run === v.Run ? k.seen || 0 : 0, seen.run === v.Run ? seen.id : 0), list = (v.Notices || []).filter(n => n.ID > from && n.T > Date.now() / 1000 - 600);
    seen.run = v.Run; seen.id = Math.max(from, ...(v.Notices || []).map(n => n.ID));
    try { localStorage.setItem("ck-notice", JSON.stringify({run: seen.run, seen: seen.id})); } catch (e) {}
    if (list.length) toast(list[list.length - 1].Text, false, 8000);
  }

  // The extension only changes when its user updates it: say so if the
  // server's is another one (as on the full page, checkVersion).
  let newer = false;
  async function version() {
    const mine = (document.querySelector('meta[name="ck-version"]') || {}).content, r = await fetch(X.server + "/version", {cache: "no-store"}), its = r.ok && (await r.json()).Source;
    newer = !!mine && !!its && its !== mine;
    if (newer && host && host.state === "open") draw();
  }

  // ------------------------------------------------------------- start
  // On a low screen the browser makes the window lower than the page.
  setTimeout(() => { if (innerHeight > 300 && innerHeight < 600) document.body.style.height = innerHeight + "px"; }, 400);
  (async () => {
    if (!X.server || !W.key) { stage(); return; }
    if (!(await X.allowed())) { host = {state: "failed", text: `Your browser doesn't let the extension talk to ${X.host} any more.`}; stage(); return; }
    try {
      const k = JSON.parse(localStorage.getItem(X.last) || "null");
      if (k && k.key === W.key) { ({acct, chains, mkt} = k); exs = k.exs; old = true; }
    } catch (e) {}
    stage();
    await beat();
    setInterval(beat, 2000);
    version().catch(() => {});
  })();
})();
