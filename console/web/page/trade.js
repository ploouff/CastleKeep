// Trade: buying and selling now, at the exchange's price.

// niceBelow is a rounder number just under n (0.02186015 -> 0.021), for an
// amount the page filled in by itself.
const niceBelow = n => {
  if (!(n > 0)) return 0;
  const d = Math.max(0, Math.min(8, 1 - Math.floor(Math.log10(n)))), p = 10 ** d;
  return Math.floor(n * p + 1e-9) / p || n;
};
// tradeWhy says why trading is off right now ("" when it's on).
function tradeWhy() {
  const v = S.vault, c = S.chain;
  if (S.exchangeDown) return say("The exchange isn't answering, so trading waits until it's back.", "The exchange isn't answering.");
  if (!v || v.closeTxid) return isUSD(c.id) ? say("You have no dollars in a vault yet.", "No dollars in your vault yet.") : say(`Lock some ${c.ticker} in your vault first: you trade from it.`, `Lock some ${c.ticker} first.`);
  if (v.status === "agreeing") return v.waiting;
  if (v.status === "funding") return !tools ? "Waiting for a block." : `${moreComing(v) ? "The exchange's deposit" : "Your deposit"} needs a block first: ${isPublic(c) ? blockWait(c) : "mine one with the buttons at the top"}.`;
  if (v.status !== "open") return say("Trading has stopped on this vault while it's being exited.", "This vault is closing.");
  return S.unfinished || ""; // the wallet is still waiting for the exchange's answer to the last step
}
// The most you can buy: what the exchange's side holds, and what your cash pays for.
// What your orders in the order book set aside (separate programs).
const onHold = () => (S.book && S.book.Hold) || {Sell: 0, Buy: 0, Cash: 0};
const buyable = (exchSats, cashCents) => Math.min(exchSats, S.price > 0 ? Math.max(0, cashCents) / (1 + (S.fee || 0) / 1e4) / 100 / (S.price / PD) * 1e8 : 0);
// The exchange's fee on trades (exchange/fee.go; S.fee, and S.feeBook for the
// order book, in hundredths of a percent). The same sums as the wallet's, in whole cents:
// a buyer pays the next whole cent, a seller gets the last one, and a fee is rounded up.
const costOf = (buy, sats, price) => sats > 0 && price > 0 ? Number((BigInt(Math.round(sats)) * BigInt(Math.round(price)) + (buy ? 999999999999n : 0n)) / 1000000000000n) : 0;
const feeOf = (cents, rate) => Math.ceil(cents * (rate || 0) / 10000);
const rateText = rate => `${+((rate || 0) / 100).toFixed(2)}%`;
const feeName = rate => `Fee (${rateText(rate)})`;
const feeRow = q => q.Rate > 0 && [feeName(q.Rate), dollarsOf(q.TradeFee || 0)];
const sumList = rows => `<dl class="sumlist">${rows.filter(Boolean).map(([k, v]) => `<dt>${k}</dt><dd>${v}</dd>`).join("")}</dl>`;

// ---- Buying in one step (separate wallet, wallet/buy.go). When the vault
// doesn't hold enough of the exchange's coins (or there's no vault), the plan
// under the amount says what the wallet will do and what it costs (/api/buy),
// and the button starts it. S.buy is one that's going on, or how it ended.
const plan = {key: "", q: null, at: 0, asked: 0, most: ""};
let sideFor = "";
function setSide(s) {
  side = s;
  document.querySelectorAll("[data-side]").forEach(x => x.setAttribute("aria-pressed", String(x.dataset.side === s)));
}
const orderSats = () => Math.round((parseFloat($("orderAmt").value) || 0) * (S && isUSD(S.chain.id) ? 100 : 1e8)) * (S && isUSD(S.chain.id) ? 1e6 : 1); // (dollars: whole cents)
// Dollars in a vault (wallet/dollars.go) can pay for coins and take what a sale
// brings in: "Pay with" and "Get paid in", remembered in this browser (ck-pay).
// payWith is "" for cash, or the dollars: "usd", "usdbase"...
let payWith = (() => { try { const p = localStorage.getItem("ck-pay"); return isUSD(p) ? p : ""; } catch (e) { return ""; } })();
const usdHolds = () => (A && A.holdings || []).filter(h => isUSD(h.chain) && h.ready);
const usdHeld = () => usdHolds().find(h => h.chain === payWith);
const payUSD = () => S && S.canBuy && !isUSD(S.chain.id) && usdHeld() ? payWith : "";
// The vaults to pick from: those with dollars and the one that's picked, or else just one.
function payFrom() {
  const all = usdHolds(), some = all.filter(h => h.vaultSats > 0 || h.chain === payWith);
  return some.length ? some : all.slice(0, 1);
}
const payBtns = (list, on) => [["", "Cash", usd(S.cashCents / 100)], ...list.map(h => [h.chain, list.length > 1 ? "Vault on " + (chainOf(h.chain).net || h.name) : "Dollar vault", coinOf(h.vaultSats, "USD")])]
  .map(([id, name, has]) => `<button type="button" data-pay="${esc(id)}" aria-pressed="${id === on}">${esc(name)}<small>${esc(has)}</small></button>`).join("");
function renderPay() {
  // (without explanations: only once there are dollars in a vault, or it's been picked)
  const list = payFrom(), show = !!S.canBuy && !!list.length && (tools || list.some(h => h.vaultSats > 0) || !!payUSD()) && !isUSD(S.chain.id) && !(buyGoing() && side === "buy");
  $("payRow").hidden = !show;
  if (!show) return;
  $("payLabel").textContent = side === "buy" ? "Pay with" : "Get paid in";
  setHTML("payBtns", payBtns(list, payUSD()));
}
for (const id of ["payBtns", "lpPayBtns"]) $(id).addEventListener("click", e => {
  const b = e.target.closest("[data-pay]");
  if (!b) return;
  payWith = b.dataset.pay;
  try { payWith ? localStorage.setItem("ck-pay", payWith) : localStorage.removeItem("ck-pay"); } catch (e) {}
  if (S && S.ready) render();
});
// Whether buying the amount typed takes more than one trade.
function buyInSteps() {
  if (!S.canBuy || side !== "buy") return false;
  return payUSD() || !!tradeWhy() || orderSats() > S.vault.exchSats - onHold().Buy;
}
const buyGoing = () => !!S.buy && !S.buy.end;
const planKey = () => [exs.key, S.chain.id, orderSats(), $("buyMost").value, payUSD()].join("|");
const buyReady = () => !!plan.q && !plan.q.Error && plan.key === planKey() && !buyGoing();
// loadPlan asks what it takes: after typing stops, then every 5 seconds.
async function loadPlan() {
  if (!S || !S.ready || busy || document.hidden || !S.canBuy || side !== "buy" || buyGoing() || document.body.dataset.page !== "trade") return;
  const key = planKey(), now = Date.now();
  if (key === plan.key && now - plan.at < 5000 || now - plan.asked < 1500 && key === plan.asking) return;
  plan.asked = now; plan.asking = key;
  let q;
  try {
    q = await (await fetch(api("/api/buy"), {method: "POST", headers: {"Content-Type": "application/json"},
      body: JSON.stringify({Chain: S.chain.id, Sats: orderSats(), Most: isUSD(S.chain.id) ? 0 : priceFrom("buyMost") || 0, With: payUSD()})})).json();
  } catch (e) {
    q = {Error: "Lost contact with the wallet. Is it still running?"};
  }
  if (!S || !S.ready || key !== planKey()) return; // something else was typed meanwhile
  plan.key = key; plan.q = q; plan.at = Date.now();
  if (!busy) render();
}
let planSoon = 0;
// Everything a buy costs: the coins, the fee, and the coins the exchange sends first to open the vault.
const costMost = q => q.CostMost + (q.TradeFeeMost || 0) + (q.First ? q.FirstMost : 0);
const totalOf = (q, usd) => { const now = q.Cost + (q.TradeFee || 0) + (q.First ? q.FirstCents : 0), most = costMost(q);
  return `${usd(now)}${most > now ? ` <span class="muted nowrap">(at most ${usd(most)})</span>` : ""}`; };
function planChanged() { clearTimeout(planSoon); planSoon = setTimeout(loadPlan, 350); }
setInterval(loadPlan, 1000);
const blocksWait = (c, n) => !isPublic(c) ? `Needs ${n} block${n === 1 ? "" : "s"}: mine ${n === 1 ? "it" : "them"} with the buttons at the top.`
  : c.signet ? `Takes ${n} block${n === 1 ? "" : "s"}, about ${n * 10} minutes. You can close this page: your wallet carries on when it's open.`
  : `Takes ${n} block${n === 1 ? "" : "s"}: usually under a minute.`;
function renderBuy(steps) {
  const c = S.chain, t = esc(c.ticker), b = S.buy, going = buyGoing();
  $("buyCard").hidden = !b;
  if (b) setHTML("buyCard", `<div class="top"><b>${isUSD(c.id) ? (going ? `Moving ${coin(b.sats)} into your vault` : b.ok ? esc(b.end) : "Not moved") : going ? (b.give ? `Swapping ${esc(coinOf(b.give, tickerOf(b.with)))} into ${t}` : "Buying " + coin(b.sats)) : b.ok ? esc(b.end) : b.give ? "Not swapped" : "Not bought"}</b>
      <button class="btn mini" type="button" data-buy="stop">${going ? "Stop" : "OK"}</button></div>`
    + (going ? `<ol>${b.steps.map((s, i) => `<li class="${s.state}"${s.state === "now" ? ' aria-current="step"' : ""}><span class="n">${s.state === "done" ? "✓" : i + 1}</span><span>${esc(s.text)}</span></li>`).join("")}</ol>
      <p>${esc(b.why || (b.block ? (isPublic(c) ? "Waiting for the next block" + (c.signet ? " (about 10 minutes)" : "") + "." : "Waiting for a block.") : "Working on it."))}${b.block && !isPublic(c) && c.mineButtons.length ? ` <button class="btn mini" type="button" data-buy="mine">${esc(c.mineButtons[0].label)}</button>` : ""}</p>`
      : b.ok ? "" : `<p>${esc(b.end)}.</p>`));
  // While one is going on, the box for the next one waits.
  const wait = going && side === "buy";
  ["orderEst", "orderHint", "order"].forEach(id => $(id).hidden = wait);
  $("orderAmt").closest(".field").hidden = wait;
  if (wait) $("payRow").hidden = true;
  $("buyPlan").hidden = !steps || wait;
  if (!steps || wait) return;
  if (plan.chain !== c.id) { plan.chain = c.id; $("buyMost").value = ""; }
  if (plan.key !== planKey()) planChanged();
  const q = plan.q && plan.q.Chain === c.id ? plan.q : null, amt = orderSats();
  $("buyMostUnit").textContent = c.ticker;
  if (q && q.Most && !$("buyMost").value) $("buyMost").placeholder = priceIn(q.Most);
  const hint = $("orderHint");
  hint.classList.toggle("why", !!(q && q.Error));
  const firstLine = q && q.First ? `The exchange sends you ${esc(coinOf(q.First, q.FirstTicker))} for ${dollarsOf(q.FirstCents)} of your cash<small>For the vault's deposit and the network's fees. What isn't used stays yours.</small>` : "";
  const list = !q || q.Error || q.Sats !== amt ? [] : isUSD(c.id) ? (q.Add && tools ? [
    firstLine,
    q.New ? `Opens a vault${q.Lock ? ` with the ${esc(coin(q.Lock))} in your wallet` : ""}` : "",
    `The exchange puts ${esc(coin(q.Add))} of its own in`,
    "You both sign it over to you, and your cash pays for it"].filter(Boolean) : []) : [
    firstLine,
    q.Lock && `Locks ${esc(coin(q.Lock))} of yours in a vault<small class="tt">It stays yours: settle the vault to get it back.</small>`,
    q.Add && `The exchange adds ${esc(coin(q.Add))} of its own<small>Its fee is ${esc(coin(q.Fee))}, from your share of the vault.</small>`,
    `Buys ${esc(coin(q.Sats))} for about ${dollarsOf(q.Cost)} ${payUSD() ? "from your dollar vault" : "of your cash"}${q.Rate ? `<small>And the exchange's ${rateText(q.Rate)} fee: ${dollarsOf(q.TradeFee || 0)}.</small>` : ""}`].filter(Boolean);
  // Without explanations: the same facts as a short list.
  const facts = tools || !q || q.Error || q.Sats !== amt ? [] : [
    !isUSD(c.id) && ["Price", money(q.Price)], feeRow(q),
    q.First > 0 && ["To open your vault", `${dollarsOf(q.FirstCents)} <span class="muted">(${esc(coinOf(q.First, q.FirstTicker))})</span>`],
    (!isUSD(c.id) || q.First > 0) && ["Total", totalOf(q, dollarsOf)],
    q.Lock > 0 && ["Locked in your vault", esc(coin(q.Lock))],
    q.Fee > 0 && ["Vault fee", esc(coin(q.Fee))],
    q.Blocks > 0 && ["Time", !isPublic(c) ? `${q.Blocks} block${q.Blocks === 1 ? "" : "s"}` : c.signet ? `about ${q.Blocks * 10} minutes` : "under a minute"]].filter(Boolean);
  $("buySteps").hidden = !list.length && !facts.length;
  $("buyMost").closest(".field").hidden = !tools && !facts.length;
  if (facts.length) setHTML("buySteps", sumList(facts));
  else if (list.length) setHTML("buySteps", `${say("Your wallet does this for you:")}<ol>${list.map((s, i) => `<li><span class="n">${i + 1}</span><span>${s}</span></li>`).join("")}</ol>`);
  $("buyMostNote").hidden = !tools || !list.length || isUSD(c.id);
  $("buyMostNote").textContent = !list.length ? "" : `If the price goes above that meanwhile, it waits until it's back. So it all costs ${dollarsOf(costMost(q))} at most.`;
  $("order").textContent = isUSD(c.id) ? (amt > 0 ? `Move ${coin(amt)} into your vault` : "Move into your vault") : (amt > 0 ? `Buy ${coin(amt)}` : "Buy") + atEx();
  hint.textContent = !q ? say("Working out what it takes…", "…") : q.Error || (q.Blocks ? say(blocksWait(c, q.Blocks)) : "");
  hint.dataset.h = "";
  if (q && q.NeedCoins) setHTML("orderHint", `${esc(brief(q.Error))}${say("", ".")} <a href="#/wallet">${say("Get some on the Wallet page", "Get some")}</a>`);
}
document.addEventListener("click", e => {
  const b = e.target.closest("[data-buy]");
  if (!b) return;
  if (b.dataset.buy === "mine") { const m = S.chain.mineButtons[0]; return act({action: "mine", n: m.n || 0, secs: m.secs || 0}); }
  act({action: "stopbuy"});
});
$("buyMost").addEventListener("input", () => { if (S && S.ready) render(); });
$("order").onclick = async () => {
  // (price: the worst to trade at, 1% from the one that's shown)
  if (!buyInSteps()) return act({action: "order", side, sats: orderSats(), price: isUSD(S.chain.id) ? 0 : Math.round(S.price * (side === "sell" ? 0.99 : 1.01)), fee: S.fee || 0, ...(side === "sell" && payUSD() ? {to: payUSD()} : {})});
  if (!buyReady()) return;
  if (await act({action: "buy", sats: plan.q.Sats, price: isUSD(S.chain.id) ? 0 : plan.q.Most, fee: plan.q.Rate || 0, ...(payUSD() ? {with: payUSD()} : {})})) { $("buyMost").value = ""; plan.key = ""; plan.q = null; render(); }
};
$("orderAmt").oninput = () => { delete $("orderAmt").dataset.fresh; render(); };
document.querySelectorAll("[data-side]").forEach(b => b.onclick = () => {
  setSide(b.dataset.side);
  render();
});
// Test dollars: through the coin that's open, or any other that's running
// (there's one balance for all of them).
function addFunds() {
  const on = id => !!A && A.holdings.some(h => h.chain === id && h.ready), other = A && A.holdings.find(h => h.ready);
  act({action: "cash", chain: on(cur) || !other ? cur : other.chain});
}
$("tradeCashAdd").onclick = $("topAdd").onclick = addFunds;
