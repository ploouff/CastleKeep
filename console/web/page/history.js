// History: what you did, what it came to, and the download for a spreadsheet.

// ------------------------------------------------------------------ history
// The wallet's history, trading result and value over time from /api/history
// (wallet/history.go; separate programs only: the one-program console has
// none, and the panel stays hidden). Asked for every 10 seconds and after
// each action.
const hist = {
  data: null, shown: 50, hover: -1, timer: null, geo: null,
  range: (() => { try { const v = localStorage.getItem("ck-val-range"); return v === null ? 7 : +v; } catch (e) { return 7; } })()
};
const histKinds = {buy: "Bought", sell: "Sold", cash: "Test cash added", lock: "Locked in a vault", settle: "Vault settled",
  exit: "Exit requested", claim: "Claimed alone", capacity: "Bought capacity", starter: "Starter coins", send: "Sent out", got: "Received", movein: "Moved into your vault", moveout: "Moved to the exchange"};

async function pollHistory() {
  clearTimeout(hist.timer);
  if (!isPage("history") && hist.data) return; // showPage starts it again
  try {
    const r = await fetch("/api/history");
    hist.data = r.ok ? await r.json() : null;
  } catch (e) { /* the one-program console has no history; a stopped wallet keeps what it showed */ }
  hist.asked = true;
  renderHistory(); renderPages();
  clearTimeout(hist.timer); hist.timer = setTimeout(pollHistory, every(10000));
}
// What an entry did, for the table and the spreadsheet.
function histWhat(e) {
  const with_ = e.With ? chainOf(e.With).ticker : "";
  const note = e.Note === "swap" && isUSD(e.With) ? (e.Kind === "buy" ? "paid from your dollar vault" : "into your dollar vault") : e.Note === "swap" ? (e.Kind === "buy" ? `swap, paid with ${with_}` : `swap, for ${with_}`) : isUSD(e.With) ? `${e.Note}, paid from your dollar vault` : e.Kind === "send" ? [e.Who ? `to ${e.Who}, ${e.Note}` : "to " + e.Note, e.Text].filter(Boolean).join(", ") : e.Kind === "got" ? [`from ${e.Who}`, e.Text].filter(Boolean).join(", ") : e.Note || "";
  const names = hist.data && hist.data.Names, at = names && e.Kind !== "send" && e.Kind !== "got" && names[e.At || ""] ? names[e.At || ""] : "";
  return {what: histKinds[e.Kind] || e.Kind, at, note, short: e.Kind === "send" || e.Kind === "got" ? (e.Kind === "got" ? "from " + e.Who : "to " + (e.Who || shortId(e.Note))) + (e.Text ? ": " + e.Text : "") : [note, at && "at " + at, e.Fee && `fee ${dollarsOf(e.Fee)}`].filter(Boolean).join(", "),
    cash: e.Kind === "buy" ? -e.Cents : e.Kind === "sell" || e.Kind === "cash" ? e.Cents : 0};
}
function renderHistory() {
  const d = hist.data, panel = $("histPanel");
  panel.hidden = !d;
  if (!d) return;
  const es = d.Entries || [], coins = d.Coins || [];
  $("histValue").textContent = dollarsOf(d.Value);
  const res = $("histResult");
  res.textContent = coins.length ? signedDollars(d.Result) : "–";
  res.className = "figure" + (d.Result > 0 ? " up" : d.Result < 0 ? " down" : "");
  const trades = coins.reduce((n, c) => n + c.Trades, 0);
  $("histTrades").textContent = trades.toLocaleString("en-US");
  $("histSince").textContent = es.length ? "since " + new Date(es[0].T * 1000).toLocaleDateString([], {year: "numeric", month: "short", day: "numeric"})
    + (d.Older ? ` (${d.Older} older trades kept as totals)` : "") : "none yet";
  const put = (id, html) => { const el = $(id); if (el._html !== html) el.innerHTML = el._html = html; };
  put("histCoins", coins.map(c => {
    const k = chainOf(c.Chain), side = (sats, avg) => sats ? `${esc(coinOf(sats, k.ticker, 8))}<div class="small muted">at ${money(avg)}<span class="avgword"> on average</span></div>` : `<span class="muted">–</span>`;
    return `<tr><td>${coinIcon(c.Chain, 16)} ${esc(k.name)}</td><td class="r">${side(c.Bought, c.AvgBuy)}</td><td class="r">${side(c.Sold, c.AvgSell)}</td>
      <td class="r ${c.Result > 0 ? "up" : c.Result < 0 ? "down" : ""}">${c.NoPrice ? `<span class="muted">no price now</span>` : signedDollars(c.Result)}</td></tr>`;
  }).join("") || `<tr><td colspan="4" class="muted">No trades yet.${say(" Trade now, a filled order or a swap shows up here.")}</td></tr>`);
  const rows = es.slice().reverse().slice(0, hist.shown);
  put("histRows", rows.map(e => {
    const k = e.Chain ? chainOf(e.Chain) : null, w = histWhat(e);
    const d = new Date(e.T * 1000), yr = d.getFullYear() === new Date().getFullYear() ? {} : {year: "numeric"};
    return `<tr><td style="white-space:nowrap">${esc(d.toLocaleString([], {...yr, month: "short", day: "numeric", hour: "2-digit", minute: "2-digit"}))}</td>
      <td>${esc(w.what)}${w.short ? `<div class="small muted" title="${esc(w.note || w.short)}">${esc(w.short)}</div>` : ""}</td>
      <td>${k ? `${coinIcon(e.Chain, 16)} ${esc(k.ticker)}` : ""}</td>
      <td class="r">${e.Sats ? esc(coinOf(e.Sats, k ? k.ticker : "", 8)) : ""}</td>
      <td class="r">${e.Price ? money(e.Price) : ""}</td>
      <td class="r ${w.cash > 0 ? "up" : w.cash < 0 ? "down" : ""}">${w.cash ? signedDollars(w.cash) : ""}</td></tr>`;
  }).join("") || `<tr><td colspan="6" class="muted">Nothing yet.</td></tr>`);
  $("histMore").hidden = es.length <= hist.shown;
  document.querySelectorAll("[data-vr]").forEach(b => b.setAttribute("aria-pressed", String(+b.dataset.vr === hist.range)));
  drawValues();
}
// The account's value over time: one line, time along the bottom, with a gap
// where no page was open.
function drawValues() {
  const d = hist.data, cv = $("valChart"), box = cv.parentElement, dpr = window.devicePixelRatio || 1;
  if (!d || $("histPanel").hidden) return;
  const W = box.clientWidth, H = box.clientHeight;
  if (!W || !H) return;
  if (cv.width !== Math.round(W * dpr) || cv.height !== Math.round(H * dpr)) { cv.width = Math.round(W * dpr); cv.height = Math.round(H * dpr); }
  const g = cv.getContext("2d");
  g.setTransform(dpr, 0, 0, dpr, 0, 0); g.clearRect(0, 0, W, H);
  const css = getComputedStyle(document.documentElement), col = n => css.getPropertyValue(n).trim();
  const steel = col("--steel"), grid = col("--rule-soft"), line = col("--slate"), card = col("--card");
  g.font = `12px ${css.getPropertyValue("--body") || "sans-serif"}`;
  const now = Date.now() / 1000, from = hist.range ? now - hist.range * 86400 : 0;
  const pts = (d.Values || []).map(v => [v.T, v.Cents]).concat([[Math.floor(now), d.Value]]).filter(p => p[0] >= from);
  const tip = $("valTip");
  if (pts.length < 2) {
    g.fillStyle = steel; g.textBaseline = "top";
    g.fillText("Not enough points yet: the chart fills in while a page of this wallet is open.", 10, 12);
    hist.geo = null; tip.hidden = true; return;
  }
  const axisW = 92, axisH = 20, plotW = W - axisW, plotH = H - axisH - 6;
  // From the first point if that's newer than the range (a young wallet), at least an hour.
  const t0 = Math.min(Math.max(from, pts[0][0]), now - 3600), t1 = now;
  let hi = -Infinity, lo = Infinity;
  pts.forEach(p => { hi = Math.max(hi, p[1]); lo = Math.min(lo, p[1]); });
  const pad = (hi - lo) * 0.1 || Math.abs(hi) * 0.01 || 100;
  hi += pad; lo -= pad;
  const x = t => (t - t0) / Math.max(1, t1 - t0) * plotW, y = c => 6 + (hi - c) / (hi - lo) * (plotH - 6);
  hist.geo = {pts, x, plotW};
  g.lineWidth = 1; g.textBaseline = "middle"; g.textAlign = "left";
  niceTicks(lo, hi, 4).forEach(c => {
    const yy = Math.round(y(c)) + 0.5;
    g.strokeStyle = grid; g.beginPath(); g.moveTo(0, yy); g.lineTo(plotW, yy); g.stroke();
    g.fillStyle = steel; g.fillText(dollarsOf(c).replace(/\.\d\d$/, ""), plotW + 6, yy);
  });
  const span = t1 - t0, fmt = span <= 2 * 86400 ? {hour: "2-digit", minute: "2-digit"} : span <= 90 * 86400 ? {month: "short", day: "numeric"} : {month: "short", year: "numeric"};
  g.textBaseline = "top"; g.textAlign = "center";
  const marks = plotW < 330 ? 3 : 5; // as many as fit next to each other
  for (let i = 0, last = ""; i < marks; i++) {
    const t = t0 + span * (i + 0.5) / marks, s = new Date(t * 1000).toLocaleString([], fmt);
    if (s !== last) g.fillText(s, x(t), H - axisH + 4); // the same day twice says nothing
    last = s;
  }
  // The line, broken where points are far apart for their age (no page open).
  const spacing = t => now - t <= 2 * 86400 ? 300 : now - t <= 60 * 86400 ? 3600 : 86400;
  g.strokeStyle = line; g.lineWidth = 2; g.lineJoin = "round"; g.beginPath();
  pts.forEach((p, i) => {
    const gap = i > 0 && p[0] - pts[i - 1][0] > Math.max(1200, 3 * spacing(pts[i - 1][0]));
    if (i === 0 || gap) g.moveTo(x(p[0]), y(p[1])); else g.lineTo(x(p[0]), y(p[1]));
  });
  g.stroke(); g.lineWidth = 1;
  const hp = pts[hist.hover];
  if (hp) {
    const xx = Math.round(x(hp[0])) + 0.5;
    g.strokeStyle = steel; g.setLineDash([2, 3]); g.beginPath(); g.moveTo(xx, 0); g.lineTo(xx, plotH); g.stroke(); g.setLineDash([]);
    g.fillStyle = line; g.strokeStyle = card; g.lineWidth = 2; g.beginPath(); g.arc(xx, y(hp[1]), 4, 0, 2 * Math.PI); g.fill(); g.stroke(); g.lineWidth = 1;
    tip.innerHTML = `<b>${esc(new Date(hp[0] * 1000).toLocaleString([], {year: "numeric", month: "short", day: "numeric", hour: "2-digit", minute: "2-digit"}))}</b><br>Account value ${dollarsOf(hp[1])}`;
    tip.hidden = false;
    const tw = tip.offsetWidth;
    tip.style.left = Math.max(0, xx + 12 + tw > plotW ? xx - 12 - tw : xx + 12) + "px";
    tip.style.top = Math.max(0, Math.min(y(hp[1]) - 20, H - tip.offsetHeight - 4)) + "px";
  } else tip.hidden = true;
  cv.setAttribute("aria-label", `Account value over ${hist.range ? hist.range + " day" + (hist.range === 1 ? "" : "s") : "all the time recorded"}: now ${dollarsOf(d.Value)}, highest ${dollarsOf(Math.max(...pts.map(p => p[1])))}, lowest ${dollarsOf(Math.min(...pts.map(p => p[1])))}.`);
}
$("valChart").addEventListener("pointermove", e => {
  const gm = hist.geo;
  if (!gm) return;
  const mx = e.clientX - e.currentTarget.getBoundingClientRect().left;
  let best = -1, bd = Infinity;
  gm.pts.forEach((p, i) => { const dd = Math.abs(gm.x(p[0]) - mx); if (dd < bd) { bd = dd; best = i; } });
  hist.hover = mx < gm.plotW ? best : -1; drawValues();
});
$("valChart").addEventListener("pointerleave", () => { hist.hover = -1; drawValues(); });
$("valIvs").addEventListener("click", e => {
  const b = e.target.closest("[data-vr]");
  if (!b) return;
  hist.range = +b.dataset.vr; hist.hover = -1;
  try { localStorage.setItem("ck-val-range", String(hist.range)); } catch (err) {}
  renderHistory();
});
$("histMore").onclick = () => { hist.shown += 100; renderHistory(); };
// The spreadsheet: every entry, oldest first, amounts as plain numbers.
// csv:start (TestHistoryFile in attack_review_test.go runs this part)
// csvCell is one cell of the file. Spreadsheets take a text that starts with
// one of these signs for a formula, and a friend's note or an exchange's name
// isn't one: the ' says it's text. (A number below zero stays a number.)
function csvCell(v) {
  let s = String(v);
  if (/^\s*[=+\-@]/.test(s) && !/^-?\d+(\.\d+)?$/.test(s)) s = "'" + s;
  return /[",\r\n]/.test(s) ? `"${s.replace(/"/g, '""')}"` : s;
}
// csv:end
$("histCsv").onclick = () => {
  const d = hist.data;
  if (!d) return;
  const lines = [["Date (UTC)", "What", "Coin", "Amount", "Price (USD)", "Cash (USD)", "Fee in that (USD)", "Note", ...(d.Names ? ["Exchange"] : [])].join(",")];
  for (const e of d.Entries || []) {
    const w = histWhat(e), k = e.Chain ? chainOf(e.Chain) : null;
    lines.push([new Date(e.T * 1000).toISOString().replace("T", " ").replace(/\.\d+Z$/, ""), w.what, k ? k.ticker + (k.id === "base" ? " (Base)" : "") : "",
      e.Sats ? (e.Sats / 1e8).toFixed(8) : "", e.Price ? priceIn(e.Price) : "", w.cash ? (w.cash / 100).toFixed(2) : "", e.Fee ? (e.Fee / 100).toFixed(2) : "", w.note, ...(d.Names ? [w.at] : [])].map(csvCell).join(","));
  }
  const url = URL.createObjectURL(new Blob([lines.join("\r\n") + "\r\n"], {type: "text/csv"}));
  const a = document.createElement("a");
  a.href = url; a.download = `castlekeep-history-${new Date().toISOString().slice(0, 10)}.csv`;
  document.body.appendChild(a); a.click(); a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
  toast("Downloaded your history as a spreadsheet file (CSV).");
};
window.addEventListener("resize", () => drawValues());
