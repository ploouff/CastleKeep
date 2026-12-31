// Trade: the order book, and placing, changing and cancelling limit orders.

// The order book panel: only the separate wallet program sends a book.
let bside = "sell", lpChain = null, lpWhen = "now";
// A stop order's name, for the button, your orders and the chart.
const stopName = (side, when) => when === "trails" ? "trailing stop" : side === "sell" ? (when === "falls" ? "stop-loss" : "take-profit") : (when === "falls" ? "buy-the-dip order" : "buy stop");
const orderKind = o => o.Trail ? "trails" : o.Above ? "rises" : "falls";
const trailPct = t => `${+(t / 100).toFixed(2)}%`;
// A trailing stop's starting trigger: trail% under the price for a sell, over it for a buy.
const trailStart = (now, pct, side) => roundPrice(now * (side === "sell" ? 1 - pct / 100 : 1 + pct / 100));
const lpUSD = () => S && S.book && S.book.Dollars && usdHeld() ? payWith : ""; // limit orders
const withTag = o => !isUSD(o.With) ? "" : `<span class="house" title="${o.Side === "buy" ? "Paid from your dollar vault" : "The money goes into your dollar vault"}">dollar vault${usdHolds().length > 1 && chainOf(o.With).net ? " on " + esc(chainOf(o.With).net) : ""}</span>`;
const lpHintText = $("lpHint").textContent;
function renderBook() {
  const b = S.book, c = S.chain;
  $("bookPanel").hidden = !b;
  $("bookLink").hidden = !b;
  $("who").textContent = S.who ? `${S.who}'s wallet` : "";
  if (S.who) document.title = `Castlekeep: ${S.who}, ${c.name}`;
  if (!b) return;
  if (lpChain !== c.id) { lpChain = c.id; lpWhen = "now"; $("lpPrice").value = priceIn(b.Price || S.price); $("lpUnit").textContent = c.ticker; }
  $("bookMaker").hidden = !b.Maker || !tools && !/taken its own orders/.test(b.Maker);
  $("bookMaker").textContent = b.Maker || "";
  const asks = (b.Asks || []).slice().reverse(), bids = b.Bids || [];
  const row = (cls, l) => {
    const s = cls === "ask" ? "buy" : "sell";
    const who = l.House ? (l.House === l.Sats ? "the exchange" : "the exchange and other wallets") : s === "buy" ? "this seller" : "this buyer";
    return `<tr class="${cls} pick" data-bookprice="${l.Price}" data-bookside="${s}" title="${s === "buy" ? "Buy from" : "Sell to"} ${who} at ${money(l.Price)}: fills in a limit order"><td><button type="button" data-at="${l.Price}">${money(l.Price)}<span class="vh">, ${s === "buy" ? "buy from" : "sell to"} ${who}</span></button>${l.House ? `<span class="house">exchange</span>` : ""}</td><td class="r">${esc(coin(l.Sats, 6))}</td><td class="r">${usd(l.Price / PD * l.Sats / 1e8)}</td></tr>`;
  };
  setHTML("bookTable", `<tr><th>Price</th><th class="r">Amount</th><th class="r">Total</th></tr>` +
    (asks.length ? asks.map(l => row("ask", l)).join("") : `<tr><td colspan="3" class="muted small">No sell orders</td></tr>`) +
    `<tr class="mid"><td colspan="3">Price ${money(b.Price)}</td></tr>` +
    (bids.length ? bids.map(l => row("bid", l)).join("") : `<tr><td colspan="3" class="muted small">No buy orders</td></tr>`));
  const mine = (b.Mine || []).slice().reverse();
  const live = o => o.Status === "open" || o.Status === "waiting";
  const editable = o => live(o) && !o.Link && !o.Trail; // linked orders and trailing stops: cancel and place again
  if (orderEdit && orderEdit.chain === c.id && orderEdit.ex === exs.key && !mine.some(o => o.ID === orderEdit.id && editable(o))) orderEdit = null;
  const edRow = o => !orderEdit || orderEdit.id !== o.ID ? "" : `<tr class="edrow"><td colspan="5">
      <div class="edf">${o.Trigger ? `<label>Trigger (USD)<input id="edTrig" type="number" min="0.000001" step="any" inputmode="decimal" value="${priceIn(orderEdit.trig)}"></label>` : ""}
        <label>${o.Trigger ? "Then a limit order at (USD)" : "Price (USD)"}<input id="edPrice" type="number" min="0.000001" step="any" inputmode="decimal" value="${priceIn(orderEdit.price)}"></label>
        <label>Amount (${esc(c.ticker)})<input id="edAmt" type="number" min="0" step="any" inputmode="decimal" value="${orderEdit.amt}"></label>
        <span><button class="btn primary" type="button" data-editsave="${o.ID}">Save</button> <button class="btn" type="button" data-editback>Back</button></span></div>
      <p class="hint tt" style="margin:6px 0 0">Saving cancels order #${o.ID} and places the new one in its place, with a new number${o.Until ? " (good until the same time)" : ""}. If the exchange refuses the new one, what's left of this one is put back as it was.</p></td></tr>`;
  keepTyping($("myOrders"), mine.length
    ? `<tr><th>#</th><th>Side</th><th class="r">Price</th><th class="r">Filled</th><th></th></tr>` + mine.map(o =>
      `<tr><td>${o.ID}</td><td>${esc(o.Side)}${o.Trigger ? `<span class="house" title="A stop order">${esc(stopName(o.Side, orderKind(o)))}${o.Trail ? " " + trailPct(o.Trail) : ""}</span>` : ""}${withTag(o)}</td><td class="r">${money(o.Price)}</td><td class="r">${esc(coin(o.Sats - o.Left, 6))} of ${esc(coin(o.Sats, 6))}</td>
       <td class="r acts">${live(o) ? `${editable(o) ? `<button class="btn" data-edit="${o.ID}" aria-expanded="${!!orderEdit && orderEdit.id === o.ID}">Edit</button>` : ""}<button class="btn" data-cancel="${o.ID}">Cancel</button>` : `<span class="muted small">${esc(o.Status)}</span>`}</td></tr>` +
      (o.Status === "waiting" ? `<tr><td colspan="5" class="small muted">${!tools ? `Starts when the price ${o.Above ? "rises" : "falls"} to ${money(o.Trigger)}` : `Waiting outside the book until the price ${o.Above ? "rises" : "falls"} to ${money(o.Trigger)}${o.Trail
        ? ` (${trailPct(o.Trail)} ${o.Above ? "over its lowest" : "under its highest"} since you placed it; the trigger and the limit price move ${o.Above ? "down" : "up"} with the price, never back)` : ""}; what it needs is set aside.`}</td></tr>` : "") +
      (o.Link && live(o) ? `<tr><td colspan="5" class="small muted">Linked with order #${o.Link}${say(": once one of them starts or fills, the other is cancelled")}.</td></tr>` : "") +
      (o.Until && live(o) ? `<tr><td colspan="5" class="small muted">Good until ${esc(whenLocal(o.Until))}${say(", then what's left is cancelled")}.</td></tr>` : "") +
      (o.Note ? `<tr><td colspan="5" class="small muted">${esc(o.Note)}</td></tr>` : "") + edRow(o)).join("")
    : `<tr><td class="muted small">No orders yet on ${esc(c.ticker)}.</td></tr>`);
  if (orderEdit && orderEdit.focus && orderEdit.chain === c.id && orderEdit.ex === exs.key && $("edPrice")) { // opened from All your orders
    orderEdit.focus = false;
    showMe("myOrders");
    $("edPrice").focus({preventScroll: true});
  }
  const tr = (b.Trades || []).slice().reverse().slice(0, 12);
  setHTML("trades", tr.length
    ? `<tr><th>Time</th><th class="r">Price</th><th class="r">Amount</th></tr>` + tr.map(t => `<tr><td>${esc(t.Time)}</td><td class="r">${money(t.Price)}</td><td class="r">${esc(coin(t.Sats, 6))}</td></tr>`).join("")
    : `<tr><td class="muted small">No trades yet.</td></tr>`);
  { // the most you can still promise, after your other open orders
    // Of two linked orders only the bigger is set aside; one linked with the
    // new order gives its room to it.
    const v = S.vault, link = +$("lpLink").value || 0, all = (b.Mine || []).filter(live);
    const cost = o => o.Side === "buy" ? o.Left / 1e8 * o.Price / PD * 100 : o.Left;
    const open = all.filter(o => {
      const p = all.find(q => q.ID === o.Link && q.Link === o.ID);
      return o.ID !== link && (!p || cost(o) > cost(p) || (cost(o) === cost(p) && o.ID < p.ID));
    });
    const held = s => open.filter(o => o.Side === s).reduce((t, o) => t + o.Left, 0);
    const heldCash = open.filter(o => o.Side === "buy" && (o.With || "") === lpUSD()).reduce((t, o) => t + o.Left / 1e8 * o.Price / PD * 100, 0) * (1 + (S.feeBook || 0) / 1e4);
    const lp = parseFloat($("lpPrice").value) || 0;
    capInput("lpAmt", !v ? null : bside === "sell" ? v.userSats - held("sell")
      : Math.min(v.exchSats - held("buy"), lp > 0 ? Math.max(0, (lpUSD() ? usdHeld().vaultSats / 1e6 : S.cashCents) - heldCash) / (1 + (S.feeBook || 0) / 1e4) / 100 / lp * 1e8 : 0));
  }
  { // with cash, or with the dollars in a vault
    const list = payFrom();
    $("lpPayRow").hidden = !b.Dollars || !list.length;
    $("lpPayLabel").textContent = bside === "buy" ? "Pay with" : "Get paid in";
    if (list.length) setHTML("lpPayBtns", payBtns(list, lpUSD()));
  }
  const p = parseFloat($("lpPrice").value) || 0, a = parseFloat($("lpAmt").value) || 0;
  // Stop orders, if this exchange takes them.
  if (!b.Triggers || (!b.Trailing && lpWhen === "trails")) lpWhen = "now";
  $("lpWhenBox").hidden = !b.Triggers;
  $("lpTrails").hidden = !b.Trailing;
  document.querySelectorAll("[data-when]").forEach(x => x.setAttribute("aria-pressed", String(x.dataset.when === lpWhen)));
  const trails = lpWhen === "trails", stop = lpWhen !== "now", now = b.Price || S.price;
  const tp = parseFloat($("lpTrail").value) || 0;
  const trig = trails ? (now > 0 && tp > 0 ? trailStart(now, tp, bside) : 0) : priceFrom("lpTrig");
  $("lpTrigBox").hidden = !stop || trails;
  $("lpTrailBox").hidden = !trails;
  $("lpPriceLabel").textContent = trails ? say("Then a limit order, starting at (USD per coin)", "Limit price (USD)") : stop ? say("Then a limit order at (USD per coin)", "Limit price (USD)") : say("Price per coin (USD)", "Price (USD)");
  { // link with one of your waiting or open orders on the same side
    const can = b.Trailing ? (b.Mine || []).filter(o => live(o) && !o.Link && o.Side === bside && (bside === "sell" || (o.With || "") === lpUSD())) : [];
    const was = $("lpLink").value;
    setHTML("lpLink", `<option value="">Not linked</option>` + can.map(o => `<option value="${o.ID}">#${o.ID}: ${esc(o.Trigger ? stopName(o.Side, orderKind(o)) : o.Side + " order")} at ${money(o.Price)}${o.Trigger ? `, trigger ${money(o.Trigger)}` : ""}</option>`).join(""));
    $("lpLink").value = can.some(o => String(o.ID) === was) ? was : "";
    $("lpLinkBox").hidden = !can.length;
  }
  { // how long it stays, if this exchange takes orders that expire
    $("lpKeepBox").hidden = !b.Expiry;
    if (!b.Expiry) $("lpKeep").value = "";
    const noNow = stop || !!$("lpLink").value; // "fill now" never waits, so it can't be a stop order or linked
    $("lpKeepNow").disabled = noNow;
    if (noNow && $("lpKeep").value === "now") $("lpKeep").value = "";
    const k = $("lpKeep").value, u = untilFor(k);
    $("lpUntilBox").hidden = k !== "at";
    $("lpKeepHint").textContent = k === "" ? say("It stays until it fills or you cancel it.")
      : k === "now" ? !tools ? "" : "Fill now or cancel: it matches what it can straight away, at your price or better, and whatever doesn't match is cancelled instead of waiting in the book."
      : u > 0 ? `Good until ${whenLocal(u)}${say(" (your computer's time), then the exchange cancels what's left")}.`
      : say("Pick a date and time (your computer's time).", "Pick a date and time.");
  }
  let passed = "";
  if (trails) {
    $("lpTrailHint").textContent = !(tp >= 0.1 && tp <= 50) ? "Pick between 0.1% and 50%."
      : !tools ? `Starts at ${money(trig)}.`
      : bside === "sell"
      ? `Trailing stop: the trigger starts at ${money(trig)}, ${trailPct(tp * 100)} under the price, and moves up as the price rises, never down. Once the price falls to it, a sell goes in the book at your limit price, which moves up with the trigger. For keeping most of a gain.`
      : `Trailing buy stop: the trigger starts at ${money(trig)}, ${trailPct(tp * 100)} over the price, and moves down as the price falls, never up. Once the price rises to it, a buy goes in the book at your limit price, which moves down with the trigger.`;
    if (p > 0 && trig > 0 && (bside === "sell" ? priceFrom("lpPrice") > trig : priceFrom("lpPrice") < trig))
      passed = `The limit price must be ${bside === "sell" ? "at or under" : "at or over"} where the trigger starts (${money(trig)}).`;
  } else if (stop) {
    const name = stopName(bside, lpWhen);
    $("lpTrigLabel").textContent = say(`Trigger: when the price ${lpWhen === "falls" ? "falls" : "rises"} to (USD)`, "Trigger price (USD)");
    $("lpTrigHint").textContent = ({
      "stop-loss": "Stop-loss: to limit a loss if the price drops. Set the limit price a little under the trigger, so it finds buyers when the price is falling.",
      "take-profit": "Take-profit: to sell at a gain once the price has risen.",
      "buy-the-dip order": "Buy the dip: to buy once the price has come down.",
      "buy stop": "Buy stop: to buy once the price starts rising past a level. Set the limit price a little over the trigger."
    })[name] + " Until then it waits outside the book, where nobody sees it, and what it needs is set aside. It isn't sure to fill: if the price moves past your limit price, it waits in the book like any order.";
    if (trig > 0 && now > 0 && (lpWhen === "falls" ? now <= trig : now >= trig))
      passed = `The price (${money(now)}) is already ${lpWhen === "falls" ? "at or under" : "at or over"} that trigger${say(": pick another, or place an ordinary order (Now)")}.`;
  }
  { // at the limit price, with the order book's fee: it may well do better
    const cents = costOf(bside === "buy", Math.round(a * 1e8), priceFrom("lpPrice")), fee = feeOf(cents, S.feeBook), all = dollarsOf(bside === "sell" ? cents - fee : cents + fee);
    setHTML("lpEst", passed ? esc(passed) : !(p > 0 && a > 0) ? ""
      : !tools ? (S.feeBook ? sumList([[feeName(S.feeBook), dollarsOf(fee)], bside === "sell" ? ["You get", "≈ " + all] : ["Total", `${all} <span class="muted">(at most)</span>`]]) : `≈ ${usd(p * a)}`)
      : (bside === "sell" ? `You'd receive about ${all}${lpUSD() ? " in your dollar vault" : ""} if it all fills` : `It would cost up to ${all}${lpUSD() ? " from your dollar vault" : " of cash"}`) + (S.feeBook ? `, ${bside === "sell" ? "after" : "with"} the exchange's ${rateText(S.feeBook)} fee (${dollarsOf(fee)}).` : "."));
  }
  $("lpEst").classList.toggle("why", !!passed);
  $("lpBtn").textContent = $("lpKeep").value === "now" ? `${bside === "sell" ? "Sell" : "Buy"} now, cancel the rest`
    : (stop ? `Place ${stopName(bside, lpWhen)}` : bside === "sell" ? `Place sell order` : `Place buy order`) + ($("lpLink").value ? ` linked with #${$("lpLink").value}` : "");
  if (!busy) $("lpBtn").disabled = !!tradeWhy();
  const why = tradeWhy();
  $("lpHint").textContent = why || say(lpHintText);
  $("lpHint").classList.toggle("why", !!why);
}
document.querySelectorAll("[data-bside]").forEach(b => b.onclick = () => {
  bside = b.dataset.bside;
  document.querySelectorAll("[data-bside]").forEach(x => x.setAttribute("aria-pressed", String(x === b)));
  if (lpWhen === "trails") $("lpTrail").oninput(); // the suggested limit is on the other side of the trigger now
  else if (S && S.ready) renderBook();
});
$("lpPrice").oninput = $("lpAmt").oninput = $("lpTrig").oninput = $("lpLink").onchange = $("lpUntil").oninput = () => { if (S && S.ready) renderBook(); };
// Picking "Until a time I pick" suggests this time tomorrow.
$("lpKeep").onchange = () => {
  if ($("lpKeep").value === "at" && !$("lpUntil").value) {
    const d = new Date(Date.now() + 86400000), p = n => String(n).padStart(2, "0");
    $("lpUntil").value = `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`;
  }
  if (S && S.ready) renderBook();
};
// Orders that expire: when "How long it stays" ends (Unix seconds), or 0.
function untilFor(k) {
  const secs = {"1h": 3600, "1d": 86400, "7d": 7 * 86400}[k];
  if (secs) return Math.floor(Date.now() / 1000) + secs;
  if (k === "at" && $("lpUntil").value) return Math.floor(new Date($("lpUntil").value).getTime() / 1000) || 0;
  return 0;
}
// whenLocal writes a time in this computer's time zone: "12 Dec, 15:04".
const whenLocal = s => new Date(s * 1000).toLocaleString([], {day: "numeric", month: "short", hour: "2-digit", minute: "2-digit"});
// keepOf is what the order form sends for "How long it stays", or null if it's not right yet.
function keepOf() {
  const k = $("lpKeep").value;
  if (k === "now") return {fillNow: true};
  const until = untilFor(k);
  if (k && !(until > Date.now() / 1000 + 60)) {
    toast(k === "at" && !$("lpUntil").value ? "Pick the date and time the order is good until." : "Pick a time at least a minute from now.", true);
    $("lpUntil").focus();
    return null;
  }
  return until ? {until} : {};
}
// A new trailing distance moves the suggested limit with the trigger.
$("lpTrail").oninput = () => {
  const now = S && S.book ? S.book.Price || S.price : 0, tp = parseFloat($("lpTrail").value) || 0;
  if (now > 0 && tp >= 0.1 && tp <= 50) $("lpPrice").value = priceIn(roundPrice(trailStart(now, tp, bside) * (bside === "sell" ? 0.99 : 1.01)));
  if (S && S.ready) renderBook();
};
// Picking "falls to" or "rises to" suggests a trigger 5% from the price and a
// limit price next to it; both can be changed.
document.querySelectorAll("[data-when]").forEach(b => b.onclick = () => {
  if (lpWhen === b.dataset.when) return;
  lpWhen = b.dataset.when;
  const now = S && S.book ? S.book.Price || S.price : 0;
  if (lpWhen === "trails" && now > 0) {
    const tp = parseFloat($("lpTrail").value) || 5;
    $("lpPrice").value = priceIn(roundPrice(trailStart(now, tp, bside) * (bside === "sell" ? 0.99 : 1.01)));
  } else if (lpWhen !== "now" && now > 0) {
    const t = now * (lpWhen === "falls" ? 0.95 : 1.05);
    const lim = bside === "sell" && lpWhen === "falls" ? t * 0.99 : bside === "buy" && lpWhen === "rises" ? t * 1.01 : t;
    $("lpTrig").value = priceIn(roundPrice(t)); $("lpPrice").value = priceIn(roundPrice(lim));
  } else if (now > 0) $("lpPrice").value = priceIn(now);
  if (S && S.ready) renderBook();
});
$("lpBtn").onclick = () => {
  // So the browser can say when it fills, even while you're on another tab.
  if (canNotify() && Notification.permission === "default") Notification.requestPermission().catch(() => {});
  const link = +$("lpLink").value || 0, sats = Math.round((parseFloat($("lpAmt").value) || 0) * 1e8);
  const keep = $("lpKeepBox").hidden ? {} : keepOf();
  if (!keep) return;
  if (lpUSD()) keep.with = lpUSD();
  if (lpWhen === "trails") {
    const now = S.book.Price || S.price, tp = parseFloat($("lpTrail").value) || 0;
    if (!(tp >= 0.1 && tp <= 50)) { toast("Pick a trailing distance between 0.1% and 50%.", true); $("lpTrail").focus(); return; }
    if (!(now > 0)) { toast("There's no price for this coin yet.", true); return; }
    act({action: "place", side: bside, price: priceFrom("lpPrice"), sats, trigger: trailStart(now, tp, bside), above: bside === "buy", trail: Math.round(tp * 100), link, fee: S.feeBook || 0, ...keep});
    return;
  }
  // Without a trigger it would be an ordinary order, placed at once.
  if (lpWhen !== "now" && !(priceFrom("lpTrig") > 0)) { toast("Type the trigger price, or pick Now for an ordinary order.", true); $("lpTrig").focus(); return; }
  act({action: "place", side: bside, price: priceFrom("lpPrice"), sats, link, fee: S.feeBook || 0, ...keep,
    ...(lpWhen === "now" ? {} : {trigger: priceFrom("lpTrig"), above: lpWhen === "rises"})});
};
// Editing an order (Wallet.Replace): orderEdit is the order being changed, with what the boxes start at.
let orderEdit = null;
$("myOrders").addEventListener("click", e => {
  const b = e.target.closest("[data-cancel],[data-edit],[data-editback],[data-editsave]");
  if (!b) return;
  if (b.dataset.cancel) { orderEdit = null; act({action: "cancel", id: +b.dataset.cancel}); return; }
  if (b.dataset.edit) {
    const id = +b.dataset.edit, o = ((S.book && S.book.Mine) || []).find(x => x.ID === id);
    orderEdit = orderEdit && orderEdit.id === id || !o ? null : {id, ex: exs.key, chain: S.chain.id, price: o.Price, trig: o.Trigger, amt: +(o.Left / 1e8).toFixed(8)};
    renderBook();
    if (orderEdit) setTimeout(() => { const i = $("edPrice"); if (i) i.focus(); }, 0);
    return;
  }
  if (b.dataset.editback !== undefined && !b.dataset.editsave) { orderEdit = null; renderBook(); return; }
  const id = +b.dataset.editsave, o = ((S.book && S.book.Mine) || []).find(x => x.ID === id);
  if (!o) return;
  const price = priceFrom("edPrice"), sats = Math.round((parseFloat($("edAmt").value) || 0) * 1e8), trigger = o.Trigger ? priceFrom("edTrig") : 0;
  if (!(price > 0)) { toast("Type the price.", true); $("edPrice").focus(); return; }
  if (!(sats > 0)) { toast("Type the amount.", true); $("edAmt").focus(); return; }
  if (o.Trigger && !(trigger > 0)) { toast("Type the trigger price.", true); $("edTrig").focus(); return; }
  orderEdit = null;
  act({action: "edit", id, side: o.Side, price, sats, trigger, fee: S.feeBook || 0});
});
$("myOrders").addEventListener("keydown", e => {
  if (e.key === "Enter" && e.target.closest(".edrow input")) { e.preventDefault(); const s = document.querySelector("[data-editsave]"); if (s) s.click(); }
  if (e.key === "Escape" && orderEdit) { orderEdit = null; renderBook(); }
});
$("toBook").onclick = () => showMe("bookPanel");
// A price in the order book: a limit order against it (buy from a seller,
// sell to a buyer) at that price.
$("bookTable").addEventListener("click", e => {
  const r = e.target.closest("[data-bookprice]");
  if (!r) return;
  const s = r.dataset.bookside;
  document.querySelector(`[data-bside="${s}"]`).click();
  $("lpPrice").value = priceIn(+r.dataset.bookprice);
  $("lpPrice").dispatchEvent(new Event("input"));
  $("lpAmt").focus();
});
