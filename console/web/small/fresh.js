  // Small window: asking for fresh numbers.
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
