// Which exchange: their prices side by side, and picking one.

// ------------------------------------------------------------------ exchanges
// A wallet can use several exchanges (wallet/exchanges.go): the same coins, but
// at each one its own vault, cash, prices and orders. The page shows one at a
// time (exs.key, sent as ?ex= with every question about it). On Trade, asking
// /api/exchanges gives what the amount typed comes to at each of them.
const exs = {key: "", list: [], auto: false, none: false, fits: "", asked: "", timer: 0, soon: 0, n: 0, done: 0};
const manyEx = () => exs.list.length > 1;
const exOf = key => exs.list.find(e => e.Key === key);
const exNow = () => exOf(exs.key);
const atEx = () => manyEx() && exNow() ? " at " + exNow().Name : "";
const api = (path, ex) => ex || exs.key ? path + (path.includes("?") ? "&" : "?") + "ex=" + encodeURIComponent(ex || exs.key) : path;
const exSats = () => manyEx() && !isUSD(cur) && !(side === "buy" && S && buyGoing()) ? orderSats() : 0; // (dollars cost the same everywhere)
const exFor = () => [cur, side, exSats(), payUSD()].join("|");
async function askEx(post) {
  if (exs.none) return;
  const many = manyEx();
  clearTimeout(exs.timer); clearTimeout(exs.soon);
  const n = ++exs.n, sats = exSats(), fits = exs.asked = exFor();
  try {
    const r = await fetch(`/api/exchanges?chain=${encodeURIComponent(cur || "")}&side=${side}&sats=${sats}${payUSD() ? "&with=" + payUSD() : ""}`,
      post ? {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify(post)} : undefined);
    if (!r.ok) { exs.none = true; return; } // the one-program console has one exchange
    const v = await r.json();
    if (v.Error) toast(v.Error, true);
    if (n > exs.done) {
      exs.done = n; exs.list = v.List || []; exs.fits = sats && v.Sats === sats ? fits : "";
      if (!exs.key || post) exs.auto = v.Auto;
      exs.key = exs.key || v.Picked;
    }
  } catch (e) { /* tried again below */ }
  clearTimeout(exs.timer); exs.timer = setTimeout(askEx, every(!manyEx() ? 20000 : isPage("trade") ? 5000 : 15000));
  if (many !== manyEx() && lastChain) lastChain = cur + "?"; // another exchange turned up: the texts that name it
  if (S && S.ready && !busy) render(); else renderEx();
  autoEx();
}
// soonEx asks again once typing stops.
function soonEx() { clearTimeout(exs.soon); exs.soon = setTimeout(askEx, 300); }
// pickEx shows another exchange. byPrice: the page picked it for its price
// (autoEx); picking one by hand ends that.
async function pickEx(key, byPrice) {
  if (busy || !exOf(key) || key === exs.key) { renderEx(); return; }
  exs.key = key; exs.auto = !!byPrice;
  if (orderEdit && orderEdit.ex !== key) orderEdit = null;
  S = null; document.body.classList.add("loading");
  plan.key = ""; plan.q = null; chart.chain = null; mkt.data = null;
  renderEx();
  askEx({Op: "pick", Key: key, On: !!byPrice});
  loadAccount(); pollChart(); pollMarkets();
  if (res) { res = null; pollReserves(); }
  await poll();
}
// autoEx picks the best price for the amount typed, if that's switched on; not
// while something is going on here, or while another box is being filled in.
function autoEx() {
  if (!exs.auto || !manyEx() || busy || !S || isUSD(S.chain.id) || buyGoing() || orderEdit || !isPage("trade")) return;
  const on = document.activeElement;
  if (on && /^(INPUT|SELECT)$/.test(on.tagName) && !["orderAmt", "exAuto", "buyMost"].includes(on.id) && on.name !== "exPick") return;
  const best = exs.fits === exFor() && exs.list.find(e => e.Best && e.Can), here = exNow();
  const to = best || (here && here.Down && exs.list.find(e => !e.Down));
  if (to && to.Key !== exs.key) pickEx(to.Key, true);
}
function renderEx() {
  const many = manyEx(), here = exNow();
  document.querySelectorAll(".atex").forEach(el => el.textContent = say(atEx())); // (without explanations: the vault card and the list of exchanges say it)
  document.querySelectorAll(".onex").forEach(el => el.textContent = atEx().trim() || "on the exchange");
  $("walWhere").textContent = atEx().trim() || "on the exchange";
  $("exBox").hidden = !many;
  if (!many || !S || !S.ready) return;
  const c = S.chain, sats = exSats(), fits = sats > 0 && exs.fits === exFor(), buy = side === "buy";
  if (exs.asked !== exFor()) soonEx();
  $("exTitle").textContent = isUSD(c.id) ? "Exchange" : sats > 0 ? `${buy ? "What" : "What you'd get for"} ${coin(sats)}${buy ? " costs" : ""}` : `1 ${c.ticker}`;
  keepTyping($("exList"), exs.list.map(e => {
    const on = e.Key === exs.key;
    const vault = e.Vault === "busy" && !e.User ? "Vault opening or closing" : e.Vault ? say(`${coinOf(e.User, c.ticker, 6)} of yours in the vault`, `${coinOf(e.User, c.ticker, 6)} in your vault`) : say("No vault there yet", "No vault yet");
    const wait = tools && buy && fits && e.Can && e.Blocks ? `, takes ${e.Blocks} block${e.Blocks === 1 ? "" : "s"}` : "";
    const than = isUSD(c.id) ? (e.Cash == null ? "" : "<small>cash</small>") : !fits || e.Down ? "" : e.Best && e.Can ? `<small class="best1">✓ ${exs.list.some(o => o.Worse < 0) ? "Best you can do now" : "Best price"}</small>` : e.Best ? `<small>Best price</small>` : e.Worse > 0 ? `<small>${dollarsOf(e.Worse)} ${buy ? "more" : "less"}</small>` : e.Worse < 0 ? `<small>${dollarsOf(-e.Worse)} ${buy ? "less" : "more"}</small>` : `<small>the same</small>`;
    const why = e.Down ? say("Not answering just now.", "Not answering") : fits && !e.Can && (tools || !on && e.Vault) ? brief(e.Why) : ""; // (the picked one's reason is under the button)
    return `<label class="exrow${on ? " on" : ""}"><input type="radio" name="exPick" id="ex-${esc(e.Key)}" value="${esc(e.Key)}"${on ? " checked" : ""}>
      <b>${esc(e.Name)}</b><b class="r num">${e.Down ? "–" : isUSD(c.id) ? (e.Cash == null ? "–" : dollarsOf(e.Cash)) : sats > 0 ? (fits && e.Total ? dollarsOf(e.Total) : "…") : e.Price ? money(e.Price) : "no price yet"}</b>
      <small>${esc(vault + wait)}</small><span class="r">${than}</span>${why ? `<small class="why">${esc(why)}</small>` : ""}</label>`;
  }).join(""));
  if (here) $("ex-" + here.Key).checked = true;
  $("exAuto").checked = exs.auto;
}
$("exList").addEventListener("change", e => pickEx(e.target.value));
$("exAuto").onchange = e => { exs.auto = e.target.checked; askEx({Op: "auto", On: exs.auto}); };
document.addEventListener("click", e => { const b = e.target.closest("[data-expick]"); if (b) pickEx(b.dataset.expick); });
// exchangeName: the exchange's address in a few words (separate wallet).
function exchangeName(u) {
  try {
    const x = new URL(u), local = /^(127\.0\.0\.1|localhost)$/.test(x.hostname);
    return local ? `on this computer (port ${x.port || 80})` : x.host + x.pathname.replace(/\/exchange\/?$/, "").replace(/\/$/, "");
  } catch (e) { return u; }
}
