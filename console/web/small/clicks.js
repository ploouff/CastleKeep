  // Small window: what a click or a key does.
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
