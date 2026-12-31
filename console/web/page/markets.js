// Home: every coin's last day, and all your orders.

// Markets: every coin's last 24 hours (/api/markets, wallet/chart_markets.go), for
// the markets list and the 24-hour change in the account bar. Not in the
// one-program console, which has no price history.
// Favourite coins (kept in the wallet: /api/favourites, wallet/chart_markets.go) come
// first; a column's name sorts by it (remembered in this browser, ck-mkt-sort).
const mkt = {data: null, timer: 0, favs: []};
let mktSort = (() => { try { return JSON.parse(localStorage.getItem("ck-mkt-sort")) || null; } catch (e) { return null; } })() || {by: "", desc: false};
async function pollMarkets() {
  clearTimeout(mkt.timer);
  if (!isPage("home") && mkt.data) return; // showPage starts it again
  try {
    const at = exs.key, r = await fetch(api("/api/markets")), d = r.ok ? await r.json() : null;
    if (at !== exs.key) return;
    mkt.data = d || mkt.data; // (not answering just now: the last ones)
  } catch (e) {}
  try {
    const r = await fetch("/api/favourites");
    if (r.ok) mkt.favs = (await r.json()).Favourites || [];
  } catch (e) {}
  renderMarkets(); renderAccount();
  mkt.timer = setTimeout(pollMarkets, every(60000));
}
async function setFav(chain, on) {
  mkt.favs = mkt.favs.filter(x => x !== chain).concat(on ? [chain] : []); // shown at once, then as the wallet kept it
  renderMarkets();
  try {
    const r = await fetch("/api/favourites", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({Chain: chain, On: on})});
    const j = await r.json();
    if (j.Error) toast(j.Error, true);
    mkt.favs = j.Favourites || [];
  } catch (e) { toast("Couldn't change your favourites just now.", true); }
  renderMarkets();
}
const marketOf = id => mkt.data && (mkt.data.Coins || []).find(m => m.Chain === id);
// spark draws the last day's hourly prices, with the price 24 hours ago dashed.
function spark(m, dir) {
  const ps = m.Spark || [];
  if (ps.length < 2) return "";
  const W = 96, H = 28, all = m.Open24 ? ps.concat([m.Open24]) : ps;
  const lo = Math.min(...all), hi = Math.max(...all), span = hi - lo || 1;
  const y = p => (H - 3 - (p - lo) / span * (H - 6)).toFixed(1);
  const pts = ps.map((p, i) => `${(i / (ps.length - 1) * (W - 2) + 1).toFixed(1)},${y(p)}`).join(" ");
  const ref = m.Open24 ? `<line x1="0" x2="${W}" y1="${y(m.Open24)}" y2="${y(m.Open24)}" stroke="var(--rule)" stroke-width="1" stroke-dasharray="3 3"/>` : "";
  const colour = dir === "up" ? "var(--pine)" : dir === "down" ? "var(--red)" : "var(--steel)";
  return `<svg class="spark" width="${W}" height="${H}" viewBox="0 0 ${W} ${H}" aria-hidden="true">${ref}<polyline points="${pts}" fill="none" stroke="${colour}" stroke-width="1.75" stroke-linejoin="round" stroke-linecap="round"/></svg>`;
}
// Sorting: a column's value for a row (null = none, always last), and which
// way it goes first. by "" is the usual order (the order of the tabs).
const mktSorts = {
  coin: {name: "coin", val: r => r.c.name.toLowerCase(), desc: false},
  price: {name: "price", val: r => r.price > 0 ? r.price : null, desc: true},
  chg: {name: "24-hour change", val: r => r.ch ? r.ch.pct : null, desc: true},
  vol: {name: "dollars traded here", val: r => r.price > 0 ? r.m.Vol24 / 1e8 * r.price : null, desc: true},
};
function renderMarkets() {
  const panel = $("mktPanel"), d = mkt.data;
  panel.hidden = !d || !(d.Coins || []).length;
  if (panel.hidden) return;
  const list = d.Coins.map(m => {
    const c = chains.find(x => x.id === m.Chain);
    if (!c) return null;
    const h = A && A.holdings.find(x => x.chain === m.Chain);
    const price = h && h.price > 0 ? h.price : m.Price;
    return {m, c, price, ch: change(m.Chain, price), fav: mkt.favs.includes(m.Chain), pos: chains.indexOf(c)};
  }).filter(Boolean);
  const s = mktSorts[mktSort.by];
  const cmp = (x, y) => x === y ? 0 : x === null ? 1 : y === null ? -1 : (x < y) === !mktSort.desc ? -1 : 1;
  list.sort((a, b) => (b.fav - a.fav) || (s ? cmp(s.val(a), s.val(b)) : 0) || a.pos - b.pos);
  const lastFav = list.filter(r => r.fav).length - 1;
  const rows = list.map(({m, c, price, ch, fav}, i) => {
    const here = m.Chain === cur ? ` aria-current="true"` : "";
    const hl = m.High24 > 0 ? `${money(m.High24)} / ${money(m.Low24)}` : "–";
    const star = `<button type="button" class="star" data-fav="${esc(m.Chain)}" aria-pressed="${fav}" aria-label="Favourite: ${esc(c.name)}" title="${fav ? `Take ${esc(c.name)} off your favourites` : `Keep ${esc(c.name)} at the top of this list`}">${fav ? "★" : "☆"}</button>`;
    return `<tr data-goto="${esc(m.Chain)}"${here}${i === lastFav && i < list.length - 1 ? ` class="lastfav"` : ""}>
      <td><div class="cc">${star}<button type="button" class="go" data-goto="${esc(m.Chain)}" title="See ${esc(c.name)}'s chart and order book">${coinIcon(m.Chain, 16)} ${esc(c.name)}</button></div></td>
      <td class="r">${price > 0 ? money(price) : `<span class="muted">no price yet</span>`}</td>
      <td class="r">${ch ? ch.html : `<span class="chg flat" title="No price from 24 hours ago yet">–</span>`}</td>
      <td>${spark(m, ch ? (ch.pct > 0 ? "up" : ch.pct < 0 ? "down" : "flat") : "flat")}</td>
      <td class="r wide">${hl}</td>
      <td class="r wide">${m.Vol24 > 0 ? esc(coinOf(m.Vol24, c.ticker, 4)) : `<span class="muted">none</span>`}</td></tr>`;
  }).join("");
  const th = (by, label, cls) => {
    const on = mktSort.by === by, way = mktSort.desc ? "descending" : "ascending";
    const next = !on ? "" : mktSort.desc === mktSorts[by].desc ? "; again to turn it round" : "; again for the usual order";
    return `<th class="${cls}"${on ? ` aria-sort="${way}"` : ""}><button type="button" class="sortb" data-sort="${by}" title="Sort by ${mktSorts[by].name}${next}">${label}${on ? `<span aria-hidden="true"> ${mktSort.desc ? "▼" : "▲"}</span>` : ""}</button></th>`;
  };
  const html = `<thead><tr>${th("coin", "Coin", "")}${th("price", "Price", "r")}${th("chg", "24 hours", "r")}<th><span class="vh">Price over the last day</span><span aria-hidden="true">Last day</span></th><th class="r wide">High / low</th>${th("vol", "Traded here", "r wide")}</tr></thead><tbody>${rows}</tbody>`;
  const t = $("mktTable");
  if (t.dataset.h !== html) { t.innerHTML = html; t.dataset.h = html; }
}
$("mktTable").addEventListener("click", e => {
  // A star or a column's name: change it, then keep the keyboard on the same button.
  const again = sel => { renderMarkets(); const b = document.querySelector(`#mktTable ${sel}`); if (b) b.focus(); };
  const f = e.target.closest("[data-fav]");
  if (f) { const id = f.dataset.fav; setFav(id, f.getAttribute("aria-pressed") !== "true"); again(`[data-fav="${id}"]`); return; }
  const s = e.target.closest("[data-sort]");
  if (s) {
    const by = s.dataset.sort, first = mktSorts[by].desc;
    // A new column starts its usual way round; the second click turns it, the third goes back to the usual order.
    mktSort = mktSort.by !== by ? {by, desc: first} : mktSort.desc === first ? {by, desc: !first} : {by: "", desc: false};
    try { localStorage.setItem("ck-mkt-sort", JSON.stringify(mktSort)); } catch (e) {}
    again(`[data-sort="${by}"]`);
    return;
  }
  const r = e.target.closest("[data-goto]");
  if (r) { goChain(r.dataset.goto); goPage("trade", "chart"); }
});

// All your orders: the open and waiting ones on every coin (/api/orders,
// wallet/orders.go). Cancel works from here; Edit opens the order's edit row
// in its coin's order book. Not in the one-program console (no order book).
const ords = {data: null, timer: 0};
async function pollOrders() {
  clearTimeout(ords.timer);
  if (!isPage("home") && ords.data) return; // showPage starts it again
  try {
    const r = await fetch("/api/orders");
    ords.data = r.ok ? await r.json() : null;
  } catch (e) { /* the console has none (its answer isn't JSON); a stopped wallet keeps what it showed */ }
  renderOrders();
  clearTimeout(ords.timer);
  ords.timer = setTimeout(pollOrders, every(10000));
}
function renderOrders() {
  const d = ords.data, list = (d && d.Orders) || [], unread = (d && d.Unread) || [], away = (d && d.Away) || [];
  const panel = $("ordPanel");
  panel.hidden = !list.length && !unread.length && !away.length;
  if (panel.hidden) return;
  const chainOf = id => chains.find(x => x.id === id) || {id, name: id, ticker: id.toUpperCase()};
  $("o-h").textContent = list.length ? `All your orders (${list.length})` : "All your orders";
  $("ordNote").hidden = !unread.length && !away.length;
  $("ordNote").textContent = away.length ? `${away.join(" and ")} didn't answer just now, so your orders there aren't listed. Your wallet asks again in a few seconds.` : unread.length ? `The exchange didn't answer for ${unread.map(id => chainOf(id).name).join(", ")} just now, so ${unread.length === 1 ? "those orders aren't" : "their orders aren't"} listed. It asks again in a few seconds.` : "";
  const rows = list.map(o => {
    const c = chainOf(o.Chain), here = o.Chain === cur ? ` aria-current="true"` : "";
    const kind = o.Trigger ? `<span class="house" title="A stop order">${esc(stopName(o.Side, orderKind(o)))}${o.Trail ? " " + trailPct(o.Trail) : ""}</span>` : "";
    const more = o.Status === "waiting" ? `starts when the price ${o.Above ? "rises" : "falls"} to ${money(o.Trigger)}` : "";
    const link = o.Link ? `linked with #${o.Link}` : "";
    const sub = [o.ExName ? "at " + esc(o.ExName) : "", more, link].filter(Boolean).join("; ");
    return `<tr${here}>
      <td><button type="button" class="go" data-goto="${esc(o.Chain)}" data-oex="${esc(o.Ex || "")}" title="Go to ${esc(c.name)}">${coinIcon(o.Chain, 14)} ${esc(c.ticker)}</button></td>
      <td>#${o.ID} ${esc(o.Side)}${kind}${withTag(o)}${sub ? `<span class="sub2">${sub}</span>` : ""}</td>
      <td class="r">${money(o.Price)}</td>
      <td class="r">${esc(coinOf(o.Sats - o.Left, c.ticker, 6))}<span class="sub2"> of ${esc(coinOf(o.Sats, c.ticker, 6))}<span class="ph"> filled</span></span></td>
      <td class="wide">${o.Until ? esc(whenLocal(o.Until)) : `<span class="muted">until cancelled</span>`}</td>
      <td class="r acts">${!o.Link && !o.Trail ? `<button class="btn" type="button" data-oedit="${o.ID}" data-of="${esc(o.Chain)}" data-oex="${esc(o.Ex || "")}">Edit</button>` : ""}<button class="btn" type="button" data-ocancel="${o.ID}" data-of="${esc(o.Chain)}" data-oex="${esc(o.Ex || "")}">Cancel</button></td></tr>`;
  }).join("");
  setHTML("ordTable", list.length ? `<tr><th>Coin</th><th>Order</th><th class="r">Price</th><th class="r">Filled</th><th class="wide">Good until</th><th><span class="vh">Change it</span></th></tr>` + rows : "");
}
$("ordTable").addEventListener("click", e => {
  const g = e.target.closest("[data-goto]");
  if (g) { if (g.dataset.oex) pickEx(g.dataset.oex); goChain(g.dataset.goto); goPage("trade", "book"); return; }
  const b = e.target.closest("[data-ocancel],[data-oedit]");
  if (!b) return;
  const chain = b.dataset.of, id = +(b.dataset.ocancel || b.dataset.oedit), ex = b.dataset.oex || exs.key;
  if (b.dataset.ocancel) {
    if (orderEdit && orderEdit.id === id && orderEdit.ex === ex) orderEdit = null;
    act({action: "cancel", id, chain, ex});
    return;
  }
  const o = ((ords.data && ords.data.Orders) || []).find(x => x.ID === id && (!x.Ex || x.Ex === ex));
  if (!o || busy) return;
  // The edit row shows in that coin's order book once its tab has loaded (renderBook).
  orderEdit = {id, ex, chain, price: o.Price, trig: o.Trigger, amt: +(o.Left / 1e8).toFixed(8), focus: true};
  if (ex !== exs.key) pickEx(ex);
  if (chain !== cur) goChain(chain); else renderBook();
  goPage("trade", "book");
});
