  // Small window: the charts.
  // A line of [seconds, value] points; the pointer or the arrow keys read
  // single ones.
  const CW = 360, CH = 112;
  function chart(el, pts, fmt, none) {
    const key = pts.length ? pts.length + "|" + pts[0] + "|" + pts[pts.length - 1] : none;
    if (el._key === key || el._at != null) return;
    el._key = key; el._pts = pts; el._fmt = fmt;
    if (pts.length < 2) { el.innerHTML = `<div class="none">${esc(none)}</div>`; return; }
    const vs = pts.map(p => p[1]), lo = Math.min(...vs), hi = Math.max(...vs), span = hi - lo || Math.abs(hi) || 1, t0 = pts[0][0], dt = pts[pts.length - 1][0] - t0 || 1;
    const flat = hi === lo, x = p => (p[0] - t0) / dt * CW, y = p => flat ? CH / 2 : 8 + (hi - p[1]) / span * (CH - 20);
    const up = vs[vs.length - 1] >= vs[0], col = up ? "var(--pine)" : "var(--red)", d = pts.map(p => x(p).toFixed(1) + " " + y(p).toFixed(1)).join("L");
    el._x = x; el._y = y;
    el.innerHTML = `<svg viewBox="0 0 ${CW} ${CH}" preserveAspectRatio="none" tabindex="0" role="img" aria-label="${esc(`From ${fmt(vs[0])} to ${fmt(vs[vs.length - 1])}, between ${fmt(lo)} and ${fmt(hi)}. Left and right arrows read single points.`)}">
      <path d="M${d}L${CW} ${CH}L0 ${CH}Z" fill="${col}" opacity=".1"/><line x1="0" x2="${CW}" y1="${y(pts[0]).toFixed(1)}" y2="${y(pts[0]).toFixed(1)}" stroke="var(--rule)" stroke-dasharray="3 3"/>
      <path d="M${d}" fill="none" stroke="${col}" stroke-width="2" stroke-linejoin="round"/><g data-x hidden><line y1="0" y2="${CH}" stroke="var(--steel)"/><circle r="4.5" fill="${col}" stroke="var(--paper)" stroke-width="2"/></g></svg><div class="tip" hidden role="status"></div>`;
  }
  function point(el, i) {
    const tip = el.querySelector(".tip"), g = el.querySelector("[data-x]");
    if (!g) { el._at = null; return; }
    g.toggleAttribute("hidden", i == null); tip.hidden = i == null; el._at = i;
    if (i == null) return;
    const p = el._pts[i], x = el._x(p), long = el._pts[el._pts.length - 1][0] - el._pts[0][0] > 40 * 86400, w = new Date(p[0] * 1000);
    g.firstChild.setAttribute("x1", x); g.firstChild.setAttribute("x2", x);
    g.lastChild.setAttribute("cx", x); g.lastChild.setAttribute("cy", el._y(p));
    tip.textContent = `${el._fmt(p[1])} · ${w.toLocaleString([], long ? {year: "numeric", month: "short", day: "numeric"} : {weekday: "short", hour: "numeric", minute: "2-digit"})}`;
    const wide = el.clientWidth;
    tip.style.left = Math.max(4, Math.min(wide - tip.offsetWidth - 4, x / CW * wide - tip.offsetWidth / 2)) + "px";
  }
  const near = (el, x) => { let b = 0; el._pts.forEach((p, i) => { if (Math.abs(el._x(p) - x) < Math.abs(el._x(el._pts[b]) - x)) b = i; }); return b; };
  main.addEventListener("pointermove", e => { const el = e.target.closest(".chart"); if (el && el._pts && el._pts.length > 1) point(el, near(el, (e.clientX - el.getBoundingClientRect().left) / el.clientWidth * CW)); });
  main.addEventListener("pointerout", e => { const el = e.target.closest(".chart"); if (el && !el.contains(e.relatedTarget)) point(el, null); });
  main.addEventListener("keydown", e => {
    const el = e.target.closest && e.target.closest(".chart"), by = {ArrowLeft: -1, ArrowRight: 1}[e.key];
    if (!el || !el._pts || !by) return;
    e.preventDefault();
    point(el, Math.max(0, Math.min(el._pts.length - 1, (el._at == null ? el._pts.length - 1 : el._at) + by)));
  });
  main.addEventListener("focusout", e => { const el = e.target.closest(".chart"); if (el) point(el, null); });
  function spark(id) {
    const m = mkt[id], ps = m && m.Spark || [];
    if (ps.length < 2) return "<span></span>";
    const w = 54, h = 24, lo = Math.min(...ps), hi = Math.max(...ps), up = ps[ps.length - 1] >= (m.Open24 || ps[0]);
    return `<svg width="${w}" height="${h}" viewBox="0 0 ${w} ${h}" aria-hidden="true"><polyline fill="none" stroke="var(${up ? "--pine" : "--red"})" stroke-width="1.6" stroke-linejoin="round" stroke-linecap="round" points="${
      ps.map((p, i) => `${(1 + i / (ps.length - 1) * (w - 2)).toFixed(1)},${(hi === lo ? h / 2 : 2 + (hi - p) / (hi - lo) * (h - 4)).toFixed(1)}`).join(" ")}"/></svg>`;
  }
