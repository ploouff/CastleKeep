  // Small window: what's known about the wallet, and asking it for things.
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
