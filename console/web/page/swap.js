// Trade: swapping one coin for another.

function renderSwap() {
  const c = S.chain;
  const others = (A ? A.holdings : []).filter(h => h.chain !== c.id && !isUSD(h.chain) && h.ready);
  const sel = $("swapTo"), keep = sel.value;
  const opts = others.map(h => `<option value="${esc(h.chain)}">into ${esc(coinName(h.chain, h.ticker))}</option>`).join("");
  if (sel.dataset.opts !== opts) { sel.innerHTML = opts; sel.dataset.opts = opts; if (others.some(h => h.chain === keep)) sel.value = keep; }
  const to = others.find(h => h.chain === sel.value);
  capInput("swapAmt", S.vault ? S.vault.userSats - onHold().Sell : null);
  const amt = parseFloat($("swapAmt").value) || 0;
  $("swapEst").textContent = to && amt > 0 && !(S.price > 0 && to.price > 0) ? "" : to && amt > 0
    ? `${say("You'd get about", "≈")} ${coinOf(Math.floor(amt * S.price / to.price * 1e8), to.ticker, 6)} (${usd(amt * S.price / PD)})${say(".")}`
    : (others.length ? "" : "Start another chain to swap into it.");
  $("swap").disabled = busy || !to || !!tradeWhy();
  $("swapPlan").hidden = true;
  if (!S.canBuy) return;
  // The separate wallet does it in one step, also with no vault for the other
  // coin yet (wallet/buy.go): this is what that takes.
  const key = swapKey(), q = swp.q && swp.key === key ? swp.q : null;
  if (swp.q && swp.from === c.id && swp.q.Chain === (to && to.chain) && swp.q.Can > 0) capInput("swapAmt", swp.q.Can);
  if (!to || tradeWhy()) return;
  if (!q) swapChanged();
  $("swap").disabled = busy || !q || !!q.Error;
  if (!(amt > 0)) return;
  const est = $("swapEst"), t = to.ticker;
  est.classList.toggle("why", !!(q && q.Error));
  if (q && q.Error) {
    if (q.NeedCoins) { est.innerHTML = `${esc(brief(q.Error))}${say("", ".")} <a href="#/wallet" data-goto="${esc(to.chain)}">Get some</a>`; return; }
    est.textContent = q.Error;
    return;
  }
  if (!q) return;
  est.textContent = "";
  $("swapPlan").hidden = false;
  setHTML("swapPlan", sumList([feeRow(q), ["You get about", esc(coinOf(q.Sats, t, 6))], ["At least", esc(coinOf(q.Least, t, 6))],
    q.First > 0 && ["To open your vault", `${dollarsOf(q.FirstCents)} of your cash <span class="muted">(${esc(coinOf(q.First, q.FirstTicker))})</span>`],
    q.Lock > 0 && ["Locked in your vault", esc(coinOf(q.Lock, t))], q.Fee > 0 && ["Vault fee", esc(coinOf(q.Fee, t))],
    q.Blocks > 0 && ["Time", blocksIn(to.chain, q.Blocks)]])
    + (q.Blocks > 0 ? say(`<p class="hint">Your wallet gets the ${esc(t)} vault ready first. Your ${esc(c.ticker)} stays yours until then. If the prices move too far, it waits until they're back.</p>`) : ""));
}
$("swapEst").addEventListener("click", e => { // (coins for the other vault: that coin's Wallet page)
  const a = e.target.closest("[data-goto]");
  if (a) goChain(a.dataset.goto);
});
const swp = {key: "", q: null, from: "", asking: "", asked: 0, at: 0};
const swapSats = () => Math.round((parseFloat($("swapAmt").value) || 0) * 1e8);
const swapKey = () => [exs.key, S.chain.id, $("swapTo").value, swapSats()].join("|");
const blocksIn = (id, n) => { const c = chains.find(c => c.id === id) || {}; return !isPublic(c) ? `${n} block${n === 1 ? "" : "s"}` : c.signet ? `about ${n * 10} minutes` : "under a minute"; };
// loadSwap asks what a swap takes, like loadPlan for buying.
async function loadSwap() {
  if (!S || !S.ready || busy || document.hidden || !S.canBuy || isUSD(S.chain.id) || document.body.dataset.page !== "trade" || !$("swapTo").value || tradeWhy()) return;
  const key = swapKey(), now = Date.now(), from = S.chain.id;
  if (key === swp.key && now - swp.at < 5000 || now - swp.asked < 1500 && key === swp.asking) return;
  swp.asked = now; swp.asking = key;
  let q;
  try {
    q = await (await fetch(api("/api/buy"), {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({Chain: $("swapTo").value, With: from, Give: swapSats()})})).json();
  } catch (e) { q = {Error: "Lost contact with the wallet. Is it still running?"}; }
  if (!S || !S.ready || key !== swapKey()) return;
  Object.assign(swp, {key, q, from, at: Date.now()});
  if (!busy) renderSwap();
}
let swapSoon = 0;
function swapChanged() { clearTimeout(swapSoon); swapSoon = setTimeout(loadSwap, 350); }
setInterval(loadSwap, 1000);
async function doSwap() {
  const to = $("swapTo").value, sats = swapSats();
  if (!S.canBuy) return act({action: "swap", to, sats});
  if (!swp.q || swp.key !== swapKey()) return;
  const more = swp.q.Blocks > 0; // (then the other coin's page shows how far it is)
  if (await act({chain: to, action: "convert", with: S.chain.id, sats, least: swp.q.Least, fee: swp.q.Rate || 0}) && more) goChain(to);
}
$("swap").onclick = doSwap;
$("swapAmt").oninput = () => { if (S && S.ready) renderSwap(); };
$("swapTo").onchange = () => { if (S && S.ready) renderSwap(); };
