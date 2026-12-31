  // Small window: amounts, prices and times as text.
  const group = (n, dp) => n.toLocaleString("en-US", {minimumFractionDigits: dp, maximumFractionDigits: dp});
  const dollars = cents => (cents < 0 ? "−$" : "$") + group(Math.abs(cents) / 100, 2);
  const short = p => p >= 1000 * PD ? "$" + Math.round(p / PD).toLocaleString("en-US") : money(p);
  const plain = (sats, dp = 8) => { const s = (sats / 1e8).toFixed(dp); return s.includes(".") ? s.replace(/0+$/, "").replace(/\.$/, "") : s; };
  const coinOf = (sats, ticker, dp) => ticker === "USD" ? dollars(Math.round(sats / 1e6)) : plain(sats, dp) + " " + ticker;
  const worth = (sats, price) => Math.round(sats * price / 1e12); // cents
  // read reads an amount as people type it: 1,000.50, or 0,5 (0: it isn't one).
  const read = t => {
    t = String(t || "").replace(/[\s$]/g, "");
    if (/^[1-9]\d{0,2}(,\d{3})+(\.\d*)?$/.test(t)) t = t.replace(/,/g, ""); // thousands
    else if (/^\d*,\d*$/.test(t)) t = t.replace(",", ".");
    return /^\d*\.?\d*$/.test(t) && +t > 0 ? +t : 0;
  };
  const shortId = t => t && t.length > 20 ? t.slice(0, 8) + "…" + t.slice(-6) : t || "";
  const chg = (now, was, words) => { // ▲ 1.23%
    if (!(was > 0) || !(now > 0)) return "";
    const pct = (now - was) / was * 100, a = Math.abs(pct), t = a.toFixed(a < 10 ? 2 : 1) + "%";
    const dir = a < 0.005 ? "flat" : pct > 0 ? "up" : "down";
    return `<span class="${dir}"><span class="vh">${dir === "flat" ? "no change" : dir + " " + t} ${words || "in 24 hours"}</span><span aria-hidden="true">${dir === "up" ? "▲ " : dir === "down" ? "▼ " : ""}${t}</span></span>`;
  };
  const icon = (c, s = 30) => coinDrawing(c, s);
