// Trade: the price chart and its indicators.

// ------------------------------------------------------------------ price chart
// The coin's candles from /api/candles (separate programs only; the one-program
// console has none, and the panel stays hidden). Every couple of seconds it
// asks again from the start of the newest candle it has, which may still be
// changing. A candle is [start (Unix seconds), open, high, low, close, volume].
// 1w and 1mo are UTC weeks (from Monday) and months, made from the days; "all"
// is every day there is, as days, weeks or months (the answer says which:
// chart.real), drawn to fit.
const ivSecs = {"1m": 60, "15m": 900, "1h": 3600, "1d": 86400};
const ivStart = (iv, t) => {
  if (iv === "1w") { const d = Math.floor(t / 86400); return (d - (d + 3) % 7) * 86400; } // 1 Jan 1970 was a Thursday
  if (iv === "1mo") { const d = new Date(t * 1000); return Date.UTC(d.getUTCFullYear(), d.getUTCMonth(), 1) / 1000; }
  return Math.floor(t / ivSecs[iv]) * ivSecs[iv];
};
const ivWords = {"1m": "one-minute", "15m": "15-minute", "1h": "one-hour", "1d": "one-day", "1w": "one-week", "1mo": "one-month"};
const chart = {
  iv: (() => { try { const v = localStorage.getItem("ck-chart-iv"); return ["1m", "15m", "1h", "1d", "1w", "1mo", "all"].includes(v) ? v : "15m"; } catch (e) { return "15m"; } })(),
  chain: null, shown: null, real: null, candles: [], mine: [], note: "", ok: false,
  ind: new Set((() => { try { return (localStorage.getItem("ck-chart-ind") || "").split(",").filter(k => ["a20", "a50", "bb", "rsi"].includes(k)); } catch (e) { return []; } })()),
  off: 0, hover: -1, drag: null, timer: null, geo: null
};
function mergeCandles(list) {
  if (!list.length) return;
  const from = list[0][0], cs = chart.candles;
  let i = cs.length;
  while (i > 0 && cs[i - 1][0] >= from) i--;
  cs.splice(i, cs.length - i, ...list);
  if (cs.length > 1500) cs.splice(0, cs.length - 1500);
}
async function pollChart() {
  clearTimeout(chart.timer);
  if (!isPage("trade")) return; // showPage starts it again
  const want = cur, iv = chart.iv, at = exs.key;
  if (want) {
    if (chart.chain !== want || chart.shown !== iv) {
      chart.chain = want; chart.shown = iv; chart.real = null; chart.candles = []; chart.mine = []; chart.off = 0; chart.hover = -1;
    }
    const cs = chart.candles, since = cs.length ? cs[cs.length - 1][0] : 0;
    try {
      const r = await fetch(api(`/api/candles?chain=${encodeURIComponent(want)}&interval=${iv}&since=${since}`));
      const c = r.ok ? await r.json() : null;
      if (at !== exs.key) return; // another exchange was picked: that one is being asked
      if (c && want === cur && chart.chain === want && chart.shown === iv) {
        if (chart.real && c.Interval !== chart.real) { chart.candles = []; if (since) { pollChart(); return; } } // "all" moved to longer candles: start again
        chart.real = c.Interval || iv;
        mergeCandles(c.Candles || []);
        chart.mine = c.Mine || []; chart.note = c.Note || ""; chart.ok = true;
      }
    } catch (e) { /* the one-program console has no chart; a wallet that lost the exchange keeps what it has */ }
    drawChart();
  }
  chart.timer = setTimeout(pollChart, every(2500));
}
// indicators:start (TestChartIndicators runs these with known answers)
// Each takes the closing prices, oldest first, and gives one value per candle:
// null until there are enough candles before it.
const sma = (p, n) => { let s = 0; return p.map((v, i) => { s += v - (i >= n ? p[i - n] : 0); return i >= n - 1 ? s / n : null; }); };
// Bollinger bands: k standard deviations below and above the average of n.
const bands = (p, n, k) => sma(p, n).map((m, i) => {
  if (m === null) return null;
  let s = 0;
  for (let j = i - n + 1; j <= i; j++) s += (p[j] - m) ** 2;
  const d = k * Math.sqrt(s / n);
  return [m - d, m + d];
});
// RSI as its author, Wilder, worked it out: the average rise as a share of
// the average rise and fall together, each average moving 1/n towards the newest.
const rsi = (p, n) => {
  let up = 0, down = 0;
  return p.map((v, i) => {
    if (!i) return null;
    const d = v - p[i - 1], u = Math.max(d, 0), f = Math.max(-d, 0);
    if (i <= n) { up += u / n; down += f / n; } else { up = (up * (n - 1) + u) / n; down = (down * (n - 1) + f) / n; }
    return i < n ? null : up + down === 0 ? 50 : 100 * up / (up + down);
  });
};
// indicators:end
const indWhat = {
  a20: "<b>Average 20</b>: the average closing price of the last 20 candles, which smooths out the jumps.",
  a50: "<b>Average 50</b>: the average closing price of the last 50 candles. It turns slowly, so it shows the longer trend.",
  bb: "<b>Bollinger bands</b>: wide when the price has been jumping around, narrow when it's been calm (two standard deviations either side of the average of the last 20 candles).",
  rsi: "<b>RSI</b>: rises against falls over about the last 14 candles, from 0 to 100. Above 70 the price has risen fast, below 30 it has fallen fast."
};
const rsiWords = v => v >= 70 ? "high: the price has been rising fast" : v <= 30 ? "low: the price has been falling fast" : "neither high nor low";
// An average as a price, with no more figures than the prices beside it.
const about = v => { const step = Math.min(1e4, Math.max(1, 10 ** (Math.floor(Math.log10(v || 1)) - 4))); return money(Math.round(v / step) * step); };
// Round grid lines: steps of 1, 2 or 5 times a power of ten (in price units).
function niceTicks(lo, hi, count) {
  const raw = (hi - lo) / count, mag = Math.pow(10, Math.floor(Math.log10(raw)));
  const step = [1, 2, 5, 10].map(m => m * mag).find(s => s >= raw) || raw;
  const out = [];
  for (let p = Math.ceil(lo / step) * step; p <= hi; p += step) out.push(p);
  return out;
}
const candleTime = (t, iv) => {
  const d = new Date(t * 1000);
  if (iv === "1mo") return d.toLocaleDateString([], {month: "short", year: "numeric", timeZone: "UTC"});
  if (iv === "1d" || iv === "1w") return d.toLocaleDateString([], {month: "short", day: "numeric", timeZone: "UTC"}); // days run in UTC
  if (iv === "1h") return d.toLocaleString([], {month: "short", day: "numeric", hour: "2-digit", minute: "2-digit"});
  return d.toLocaleTimeString([], {hour: "2-digit", minute: "2-digit"});
};
function drawChart() {
  const panel = $("chartPanel");
  panel.hidden = !chart.ok || !S || !S.book || S.chain.id !== chart.chain;
  if (panel.hidden) return;
  drawDepth();
  renderAlerts();
  $("chartNote").textContent = tools || oddPrice(chart.note) ? chart.note : "";
  document.querySelectorAll("[data-iv]").forEach(b => b.setAttribute("aria-pressed", String(b.dataset.iv === chart.iv)));
  $("chartLatest").hidden = chart.off === 0;
  const on = k => chart.ind.has(k);
  document.querySelectorAll("[data-ind]").forEach(b => b.setAttribute("aria-pressed", String(on(b.dataset.ind))));
  $("rsiBox").hidden = !on("rsi") || !chart.candles.length;
  setHTML("indWhat", Object.keys(indWhat).filter(on).map(k => indWhat[k]).join(" ") + " They only sum up past prices; none of them says what comes next.");
  $("indWhat").hidden = $("indLine").hidden = true;
  const cv = $("chart"), box = cv.parentElement, dpr = window.devicePixelRatio || 1;
  const W = box.clientWidth, H = box.clientHeight;
  if (!W || !H) return;
  if (cv.width !== Math.round(W * dpr) || cv.height !== Math.round(H * dpr)) { cv.width = Math.round(W * dpr); cv.height = Math.round(H * dpr); }
  const g = cv.getContext("2d");
  g.setTransform(dpr, 0, 0, dpr, 0, 0);
  g.clearRect(0, 0, W, H);
  const css = getComputedStyle(document.documentElement), col = n => css.getPropertyValue(n).trim();
  const upC = col("--pine"), downC = col("--red"), steel = col("--steel"), grid = col("--rule-soft"), slate = col("--slate"), card = col("--card"), ink = col("--ink");
  g.font = `12px ${css.getPropertyValue("--body") || "sans-serif"}`;
  const cs = chart.candles, tk = S.chain.ticker;
  if (!cs.length) {
    g.fillStyle = steel; g.textBaseline = "top";
    g.fillText("No price history yet: the first candle starts with the next price.", 10, 12);
    chart.geo = null; return;
  }
  const axisW = 92, axisH = 20, volH = Math.round((H - axisH) * 0.16), plotW = W - axisW, plotH = H - axisH - volH - 10;
  const fit = chart.shown === "all", real = chart.real || chart.shown;
  const cw = fit ? Math.max(2, Math.min(16, plotW / cs.length)) : W < 600 ? 6 : 8, n = Math.max(1, Math.floor(plotW / cw));
  if (fit) chart.off = 0;
  chart.off = Math.max(0, Math.min(chart.off, cs.length - n));
  const end = cs.length - chart.off, start = Math.max(0, end - n), vis = cs.slice(start, end);
  let hi = -Infinity, lo = Infinity, vmax = 0;
  vis.forEach(c => { hi = Math.max(hi, c[2]); lo = Math.min(lo, c[3]); vmax = Math.max(vmax, c[5]); });
  // Indicators, from every candle there is; the part on screen counts for the scale.
  const closes = cs.map(c => c[4]);
  const a20 = on("a20") ? sma(closes, 20) : null, a50 = on("a50") ? sma(closes, 50) : null, bb = on("bb") ? bands(closes, 20, 2) : null;
  for (let i = start; i < end; i++) {
    [a20 && a20[i], a50 && a50[i], ...(bb && bb[i] || [])].forEach(v => { if (v) { hi = Math.max(hi, v); lo = Math.min(lo, v); } });
  }
  const pad = (hi - lo) * 0.08 || hi * 0.005 || 1;
  hi += pad; lo = Math.max(0, lo - pad);
  const y = p => 6 + (hi - p) / (hi - lo) * (plotH - 6);
  const left = plotW - vis.length * cw, x = i => left + i * cw + cw / 2;
  chart.geo = {left, cw, vis, plotW};
  // Price grid and labels.
  g.lineWidth = 1; g.textBaseline = "middle"; g.textAlign = "left";
  niceTicks(lo, hi, 5).forEach(p => {
    const yy = Math.round(y(p)) + 0.5;
    g.strokeStyle = grid; g.beginPath(); g.moveTo(0, yy); g.lineTo(plotW, yy); g.stroke();
    g.fillStyle = steel; g.fillText(money(p), plotW + 6, yy);
  });
  // Times along the bottom, about every 90 pixels.
  const labelEvery = Math.max(1, Math.ceil(90 / cw));
  g.textBaseline = "top"; g.textAlign = "center"; g.fillStyle = steel;
  vis.forEach((c, i) => { if ((start + i) % labelEvery === 0 && x(i) > 30 && x(i) < plotW - 30) g.fillText(candleTime(c[0], real), x(i), H - axisH + 4); });
  // Volume on this exchange.
  if (vmax > 0) vis.forEach((c, i) => {
    if (!c[5]) return;
    const h = Math.max(1, c[5] / vmax * volH);
    g.fillStyle = c[4] >= c[1] ? upC : downC; g.globalAlpha = 0.4;
    g.fillRect(x(i) - cw * 0.35, plotH + 10 + volH - h, cw * 0.7, h);
    g.globalAlpha = 1;
  });
  // Candles.
  vis.forEach((c, i) => {
    const xx = Math.round(x(i)) + 0.5, rising = c[4] >= c[1];
    g.strokeStyle = g.fillStyle = rising ? upC : downC;
    g.beginPath(); g.moveTo(xx, y(c[2])); g.lineTo(xx, y(c[3])); g.stroke();
    const top = y(Math.max(c[1], c[4])), bot = y(Math.min(c[1], c[4]));
    g.fillRect(Math.round(xx - cw * 0.35), top, Math.max(1, Math.round(cw * 0.7)), Math.max(1, bot - top));
  });
  // Indicator lines, over the candles.
  const avgA = col("--avg-a"), avgB = col("--avg-b");
  const path = (vals, from, to, step, first) => {
    let open = !first;
    for (let i = from; i !== to; i += step) {
      const v = vals(i);
      if (v === null || v === undefined) { if (first) open = false; continue; }
      if (open) g.lineTo(x(i - start), y(v)); else { g.moveTo(x(i - start), y(v)); open = true; }
    }
  };
  g.lineJoin = "round";
  if (bb) {
    const known = bb.findIndex(b => b), from = known < 0 ? end : Math.max(start, known);
    if (from < end) {
      g.beginPath(); path(i => bb[i][1], from, end, 1, true); path(i => bb[i][0], end - 1, from - 1, -1, false); g.closePath();
      g.globalAlpha = 0.1; g.fillStyle = avgA; g.fill();
      g.globalAlpha = 0.75; g.strokeStyle = avgA; g.lineWidth = 1;
      [1, 0].forEach(k => { g.beginPath(); path(i => bb[i][k], from, end, 1, true); g.stroke(); });
      g.globalAlpha = 1;
    }
  }
  [[a20, avgA], [a50, avgB]].forEach(([vals, c]) => {
    if (!vals) return;
    g.strokeStyle = c; g.lineWidth = 2; g.beginPath(); path(i => vals[i], start, end, 1, true); g.stroke();
  });
  g.lineWidth = 1;
  // Your own trades.
  const at = new Map(vis.map((c, i) => [c[0], i]));
  chart.mine.forEach(t => {
    const i = at.get(ivStart(real, t.T));
    if (i === undefined) return;
    const xx = x(i), yy = y(t.Price), buy = t.Side === "buy", s = 6;
    g.beginPath();
    if (buy) { g.moveTo(xx, yy); g.lineTo(xx - s, yy + s * 1.6); g.lineTo(xx + s, yy + s * 1.6); }
    else { g.moveTo(xx, yy); g.lineTo(xx - s, yy - s * 1.6); g.lineTo(xx + s, yy - s * 1.6); }
    g.closePath(); g.fillStyle = buy ? upC : downC; g.strokeStyle = card; g.lineWidth = 1.5; g.fill(); g.stroke(); g.lineWidth = 1;
  });
  // The price now.
  const last = cs[cs.length - 1][4];
  if (chart.off === 0 && last >= lo && last <= hi) {
    const yy = Math.round(y(last)) + 0.5;
    g.setLineDash([3, 3]); g.strokeStyle = slate; g.beginPath(); g.moveTo(0, yy); g.lineTo(plotW, yy); g.stroke(); g.setLineDash([]);
    g.fillStyle = slate; g.fillRect(plotW + 1, yy - 9, axisW - 2, 18);
    g.fillStyle = card; g.textAlign = "left"; g.textBaseline = "middle"; g.fillText(money(last), plotW + 6, yy);
  }
  // Your stop orders' triggers (when they're in the range shown).
  ((S.book && S.book.Mine) || []).filter(o => o.Status === "waiting" && o.Trigger >= lo && o.Trigger <= hi).forEach(o => {
    const yy = Math.round(y(o.Trigger)) + 0.5, amber = col("--amber");
    g.setLineDash([6, 4]); g.strokeStyle = amber; g.beginPath(); g.moveTo(0, yy); g.lineTo(plotW, yy); g.stroke(); g.setLineDash([]);
    g.fillStyle = amber; g.textAlign = "right"; g.textBaseline = "bottom";
    g.fillText(`#${o.ID} ${stopName(o.Side, orderKind(o))} at ${money(o.Trigger)}`, plotW - 4, yy - 2);
  });
  // The candle under the pointer.
  const tip = $("chartTip"), hc = vis[chart.hover];
  if (hc) {
    const xx = Math.round(x(chart.hover)) + 0.5;
    g.strokeStyle = steel; g.setLineDash([2, 3]); g.beginPath(); g.moveTo(xx, 0); g.lineTo(xx, plotH + 10 + volH); g.stroke(); g.setLineDash([]);
    const mineHere = chart.mine.filter(t => ivStart(real, t.T) === hc[0]);
    const utcDay = {timeZone: "UTC", year: "numeric", month: "short", day: "numeric"}, d0 = new Date(hc[0] * 1000);
    const when = real === "1d" ? d0.toLocaleDateString([], utcDay) + " (UTC day)" // a day's candle runs midnight to midnight UTC
      : real === "1w" ? "Week of " + d0.toLocaleDateString([], utcDay) + " (UTC)"
      : real === "1mo" ? d0.toLocaleDateString([], {timeZone: "UTC", year: "numeric", month: "long"})
      : d0.toLocaleString();
    tip.innerHTML = `<b>${esc(when)}</b><br>Open ${money(hc[1])} · Close ${money(hc[4])}<br>High ${money(hc[2])} · Low ${money(hc[3])}` +
      `<br>Traded here: ${esc(coinOf(hc[5], tk, 8))}` +
      mineHere.map(t => `<br>You ${t.Side === "buy" ? "bought" : "sold"} ${esc(coinOf(t.Sats, tk, 8))} at ${money(t.Price)}`).join("");
    tip.hidden = false;
    const tw = tip.offsetWidth, th = tip.offsetHeight;
    tip.style.left = Math.max(0, xx + 12 + tw > plotW ? xx - 12 - tw : xx + 12) + "px";
    tip.style.top = Math.max(0, Math.min(y(hc[2]) - th / 2, H - th - 4)) + "px";
  } else tip.hidden = true;
  // What each indicator says at the candle under the pointer, or the newest one shown.
  const pick = hc ? start + chart.hover : end - 1, few = n => `needs ${n} candles`;
  const says = [];
  if (a20) says.push([`<i style="--c:var(--avg-a)"></i>`, "Average 20", a20[pick] === null ? few(20) : about(a20[pick])]);
  if (a50) says.push([`<i style="--c:var(--avg-b)"></i>`, "Average 50", a50[pick] === null ? few(50) : about(a50[pick])]);
  if (bb) says.push([`<i class="band" style="--c:var(--avg-a)"></i>`, "Bollinger bands", bb[pick] ? `${about(Math.max(0, bb[pick][0]))} to ${about(bb[pick][1])}` : few(20)]);
  $("indLine").innerHTML = says.map(([mark, name, val]) => `<span>${mark}${name} <b>${val}</b></span>`).join("");
  $("indLine").hidden = !says.length;
  $("indWhat").hidden = !chart.ind.size;
  if (on("rsi")) drawRSI(rsi(closes, 14), start, end, pick, {W, axisW, plotW, x, hover: hc ? chart.hover : -1, slate, steel, grid, card, font: g.font});
  const lastC = cs[cs.length - 1];
  cv.setAttribute("aria-label", `${tk} price chart, ${ivWords[real] || ""} candles${fit ? ", all of the history" : ""}. Last price ${money(lastC[4])}; ` +
    `highest shown ${money(Math.max(...vis.map(c => c[2])))}, lowest ${money(Math.min(...vis.map(c => c[3])))}.` + says.map(([, name, val]) => ` ${name}: ${val}.`).join(""));
}
// RSI in its own strip under the chart, on the same candles: its scale is 0 to 100, not dollars.
function drawRSI(vals, start, end, pick, o) {
  const cv = $("rsi"), box = cv.parentElement, dpr = window.devicePixelRatio || 1, W = o.W, H = box.clientHeight;
  const now = vals[pick];
  $("rsiNow").textContent = now === null ? "It needs 15 candles." : `${Math.round(now)}, ${rsiWords(Math.round(now))}`;
  if (!H) return;
  if (cv.width !== Math.round(W * dpr) || cv.height !== Math.round(H * dpr)) { cv.width = Math.round(W * dpr); cv.height = Math.round(H * dpr); }
  const g = cv.getContext("2d");
  g.setTransform(dpr, 0, 0, dpr, 0, 0); g.clearRect(0, 0, W, H); g.font = o.font;
  const y = v => 5 + (100 - v) / 100 * (H - 10);
  g.globalAlpha = 0.07; g.fillStyle = o.slate; g.fillRect(0, y(70), o.plotW, y(30) - y(70)); g.globalAlpha = 1;
  g.textBaseline = "middle"; g.textAlign = "left";
  [70, 30].forEach(v => {
    const yy = Math.round(y(v)) + 0.5;
    g.strokeStyle = o.steel; g.globalAlpha = 0.6; g.setLineDash([4, 4]); g.beginPath(); g.moveTo(0, yy); g.lineTo(o.plotW, yy); g.stroke(); g.setLineDash([]); g.globalAlpha = 1;
    g.fillStyle = o.steel; g.fillText(String(v), o.plotW + 6, yy);
  });
  g.strokeStyle = o.slate; g.lineWidth = 2; g.lineJoin = "round"; g.beginPath();
  for (let i = start, open = false; i < end; i++) {
    if (vals[i] === null) continue;
    if (open) g.lineTo(o.x(i - start), y(vals[i])); else { g.moveTo(o.x(i - start), y(vals[i])); open = true; }
  }
  g.stroke(); g.lineWidth = 1;
  if (o.hover >= 0) {
    const xx = Math.round(o.x(o.hover)) + 0.5;
    g.strokeStyle = o.steel; g.setLineDash([2, 3]); g.beginPath(); g.moveTo(xx, 0); g.lineTo(xx, H); g.stroke(); g.setLineDash([]);
    if (now !== null) { g.beginPath(); g.arc(xx, y(now), 4, 0, 7); g.fillStyle = o.slate; g.strokeStyle = o.card; g.lineWidth = 2; g.fill(); g.stroke(); g.lineWidth = 1; }
  }
}
// Which shown candle is at pointer x (or -1).
const chartIndex = mx => { const g = chart.geo; if (!g) return -1; const i = Math.floor((mx - g.left) / g.cw); return i >= 0 && i < g.vis.length && mx < g.plotW ? i : -1; };
for (const cv of [$("chart"), $("rsi")]) {
cv.addEventListener("pointermove", e => {
  const r = e.currentTarget.getBoundingClientRect(), mx = e.clientX - r.left;
  if (chart.drag) { chart.off = Math.max(0, chart.drag.off + Math.round((mx - chart.drag.x) / (chart.geo ? chart.geo.cw : 8))); chart.hover = -1; }
  else chart.hover = chartIndex(mx);
  drawChart();
});
cv.addEventListener("pointerdown", e => {
  const r = e.currentTarget.getBoundingClientRect(), mx = e.clientX - r.left;
  chart.drag = {x: mx, off: chart.off};
  e.currentTarget.setPointerCapture(e.pointerId);
  if (e.pointerType !== "mouse") { chart.hover = chartIndex(mx); drawChart(); } // a tap shows that candle
});
cv.addEventListener("pointerup", () => { chart.drag = null; });
cv.addEventListener("pointerleave", e => { if (!chart.drag && e.pointerType === "mouse") { chart.hover = -1; drawChart(); } });
}
$("chart").addEventListener("keydown", e => {
  const step = e.shiftKey ? 20 : 5;
  if (e.key === "ArrowLeft") chart.off += step;
  else if (e.key === "ArrowRight") chart.off = Math.max(0, chart.off - step);
  else if (e.key === "End") chart.off = 0;
  else return;
  e.preventDefault(); chart.hover = -1; drawChart();
});
$("chartLatest").onclick = () => { chart.off = 0; drawChart(); };
$("chartIvs").addEventListener("click", e => {
  const b = e.target.closest("[data-iv]");
  if (!b || b.dataset.iv === chart.iv) return;
  chart.iv = b.dataset.iv;
  try { localStorage.setItem("ck-chart-iv", chart.iv); } catch (err) {}
  pollChart();
});
$("indBtns").addEventListener("click", e => {
  const b = e.target.closest("[data-ind]");
  if (!b) return;
  if (!chart.ind.delete(b.dataset.ind)) chart.ind.add(b.dataset.ind);
  try { localStorage.setItem("ck-chart-ind", [...chart.ind].join(",")); } catch (err) {}
  drawChart();
});
window.addEventListener("resize", () => { drawChart(); drawDepth(true); });
