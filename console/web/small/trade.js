  // Small window: buying, selling, swapping, locking, sending and payment links.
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
