  // Small window: its pages, and what each shows.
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
