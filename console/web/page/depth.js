// Trade: the picture of the order book's depth, under the chart.

// Depth chart (under the price chart): how much is waiting to be bought (bids,
// added up from the best bid down) and sold (asks, from the best ask up), from
// the book's levels, the exchange's own quotes included. Drawn again when the
// book changes, on resize and when the colours change.
const depth = {hover: null, key: ""};
function drawDepth(force) {
  const cv = $("depth");
  if (!cv || $("chartPanel").hidden || !S || !S.book) return;
  const b = S.book, tk = S.chain.ticker, box = cv.parentElement, dpr = window.devicePixelRatio || 1;
  const W = box.clientWidth, H = box.clientHeight;
  if (!W || !H) return;
  const bids = (b.Bids || []).slice().sort((p, q) => q.Price - p.Price), asks = (b.Asks || []).slice().sort((p, q) => p.Price - q.Price);
  const key = JSON.stringify([tk, bids, asks, W, H, dpr, depth.hover]);
  if (!force && key === depth.key) return;
  depth.key = key;
  if (cv.width !== Math.round(W * dpr) || cv.height !== Math.round(H * dpr)) { cv.width = Math.round(W * dpr); cv.height = Math.round(H * dpr); }
  const g = cv.getContext("2d");
  g.setTransform(dpr, 0, 0, dpr, 0, 0);
  g.clearRect(0, 0, W, H);
  const css = getComputedStyle(document.documentElement), col = n => css.getPropertyValue(n).trim();
  const bidC = col("--pine"), askC = col("--red"), steel = col("--steel"), grid = col("--rule-soft");
  g.font = `12px ${css.getPropertyValue("--body") || "sans-serif"}`;
  const tip = $("depthTip");
  if (!bids.length && !asks.length) {
    g.fillStyle = steel; g.textBaseline = "top"; g.textAlign = "left";
    g.fillText("Nobody is waiting to buy or sell yet.", 10, 12);
    $("depthSum").textContent = ""; tip.hidden = true; depth.geo = null;
    return;
  }
  const mid = bids.length && asks.length ? (bids[0].Price + asks[0].Price) / 2 : (bids[0] || asks[0]).Price;
  // 15% each side of the middle, more if the best prices are further out.
  let span = mid * 0.15;
  if (bids.length) span = Math.max(span, (mid - bids[0].Price) * 1.5);
  if (asks.length) span = Math.max(span, (asks[0].Price - mid) * 1.5);
  const lo = Math.max(0, mid - span), hi = mid + span;
  const steps = levels => { let s = 0, d = 0; return levels.map(l => ({p: l.Price, s: (s += l.Sats), d: (d += l.Price / PD * l.Sats / 1e8)})); };
  const bc = steps(bids.filter(l => l.Price >= lo)), ac = steps(asks.filter(l => l.Price <= hi));
  const top = Math.max(1, bc.length ? bc[bc.length - 1].s : 0, ac.length ? ac[ac.length - 1].s : 0) * 1.12;
  const axisW = 92, axisH = 20, plotW = W - axisW, plotH = H - axisH;
  const x = p => (p - lo) / (hi - lo) * plotW, y = s => plotH - s / top * (plotH - 6);
  depth.geo = {lo, hi, mid, plotW, bc, ac};
  // Amounts on the right, prices along the bottom.
  g.lineWidth = 1; g.textBaseline = "middle"; g.textAlign = "left";
  niceTicks(0, top, 3).forEach(s => {
    const yy = Math.round(y(s)) + 0.5;
    g.strokeStyle = grid; g.beginPath(); g.moveTo(0, yy); g.lineTo(plotW, yy); g.stroke();
    g.fillStyle = steel; g.fillText(coinOf(s, tk, 8), plotW + 6, yy);
  });
  g.textBaseline = "top"; g.textAlign = "center";
  niceTicks(lo, hi, W < 600 ? 3 : 5).forEach(p => { const xx = x(p); if (xx > 34 && xx < plotW - 34) g.fillText(money(p), xx, plotH + 4); });
  // Each side as steps: flat until the next price, then up by what waits there.
  const side = (pts, edge, color) => {
    if (!pts.length) return;
    g.beginPath(); g.moveTo(x(pts[0].p), y(0));
    pts.forEach((q, i) => { g.lineTo(x(q.p), i ? y(pts[i - 1].s) : y(0)); g.lineTo(x(q.p), y(q.s)); });
    g.lineTo(x(edge), y(pts[pts.length - 1].s));
    g.strokeStyle = color; g.lineWidth = 2; g.lineJoin = "round"; g.stroke();
    g.lineTo(x(edge), y(0)); g.closePath();
    g.globalAlpha = 0.18; g.fillStyle = color; g.fill(); g.globalAlpha = 1;
  };
  side(bc, lo, bidC); side(ac, hi, askC);
  // The middle.
  const mx = Math.round(x(mid)) + 0.5;
  g.lineWidth = 1; g.strokeStyle = steel; g.setLineDash([4, 4]); g.beginPath(); g.moveTo(mx, 0); g.lineTo(mx, plotH); g.stroke(); g.setLineDash([]);
  // What waits at the price under the pointer.
  const hx = depth.hover;
  if (hx != null && hx >= 0 && hx < plotW) {
    const raw = lo + hx / plotW * (hi - lo), unit = Math.pow(10, Math.max(0, Math.floor(Math.log10(raw)) - 4));
    const p = Math.round(raw / unit) * unit, buy = p < mid; // about 5 significant digits, like the prices themselves
    const pts = buy ? bc.filter(q => q.p >= p) : ac.filter(q => q.p <= p), at = pts[pts.length - 1];
    g.strokeStyle = steel; g.setLineDash([2, 3]); g.beginPath(); g.moveTo(Math.round(hx) + 0.5, 0); g.lineTo(Math.round(hx) + 0.5, plotH); g.stroke(); g.setLineDash([]);
    if (at) {
      g.beginPath(); g.arc(hx, y(at.s), 4.5, 0, 2 * Math.PI); g.fillStyle = buy ? bidC : askC; g.fill();
      g.lineWidth = 2; g.strokeStyle = col("--card"); g.stroke();
    }
    tip.innerHTML = at
      ? `<b>${buy ? `${money(p)} or more` : `${money(p)} or less`}</b><br>${buy ? "Buyers" : "Sellers"} waiting: ${esc(coinOf(at.s, tk, 8))}<br>Worth about ${usd(at.d)}` +
        `<br><span class="muted">${buy ? `Selling that much now would go down to ${money(at.p)}` : `Buying that much now would go up to ${money(at.p)}`}</span>`
      : `<b>${money(p)}</b><br>Nobody waiting ${buy ? "to buy" : "to sell"} between here and the middle`;
    tip.hidden = false;
    const tw = tip.offsetWidth, th = tip.offsetHeight;
    tip.style.left = Math.max(0, hx + 12 + tw > plotW ? hx - 12 - tw : hx + 12) + "px";
    tip.style.top = Math.max(0, Math.min((at ? y(at.s) : plotH / 2) - th / 2, H - th - 4)) + "px";
  } else tip.hidden = true;
  const bAll = bc.length ? bc[bc.length - 1] : null, aAll = ac.length ? ac[ac.length - 1] : null;
  const words = `Middle ${money(Math.round(mid))}. Within ${Math.round(span / mid * 100)}% of it: ` +
    `${bAll ? `buyers wait for ${coinOf(bAll.s, tk, 8)} (about ${usd(bAll.d)})` : "no buyers"}, ` +
    `${aAll ? `sellers offer ${coinOf(aAll.s, tk, 8)} (about ${usd(aAll.d)})` : "no sellers"}.`;
  $("depthSum").textContent = words;
}
const depthAt = e => { depth.hover = e.clientX - e.currentTarget.getBoundingClientRect().left; drawDepth(); };
$("depth").addEventListener("pointermove", depthAt);
$("depth").addEventListener("pointerdown", depthAt); // a tap on a phone shows that price
$("depth").addEventListener("pointerleave", e => { if (e.pointerType === "mouse") { depth.hover = null; drawDepth(); } });
