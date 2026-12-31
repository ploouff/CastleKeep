// Keeping the page up to date: it asks the wallet for what's new, draws it
// (render), shows the wallet's messages, and says when Castlekeep was updated.

async function pollChains() {
  try {
    chains = await (await fetch("/api/chains")).json();
    if (!cur) {
      // ?chain=eth in the address picks the tab; otherwise the one used last.
      const saved = new URLSearchParams(location.search).get("chain") || (() => { try { return localStorage.getItem("ck-chain"); } catch (e) { return null; } })();
      cur = (chains.find(c => c.id === saved) || chains.find(c => c.available) || chains[0]).id;
      openPayLink();
    }
    renderTabs();
  } catch (e) {}
  setTimeout(pollChains, every(4000));
}

// While this tab is hidden the page asks far less often, and catches up as
// soon as it's shown again.
const every = ms => document.hidden ? 15000 : ms;
let pollTimer = null, acctTimer = null, lostFor = 0;
// In the browser wallet (go run . web, web/boot.js) the wallet runs inside this page.
if (window.castlekeepBrowser) $("lostBanner").innerHTML = "<b>The wallet in this page stopped</b>Reload the page to start it again. (The numbers below are from before.)";
// lost shows (after two failed refreshes) or hides the "lost contact" banner.
function lost(failed) {
  const back = !failed && lostFor >= 2; // reconnected: the program may have been updated meanwhile
  lostFor = failed ? lostFor + 1 : 0;
  $("lostBanner").hidden = lostFor < 2;
  if (back) checkVersion(true);
}
// A newer version: the page came with its version (ck-version) and asks
// /version (app_version.go) every few minutes, when the tab is shown again
// and after reconnecting. Another answer means the server or program has been
// updated since, and a reload gets the new page.
const myVersion = (document.querySelector('meta[name="ck-version"]') || {}).content || "";
let verAsked = 0;
async function checkVersion(now) {
  const ext = window.castlekeepExtension; // the browser extension: its server can't update it, only say so
  if (!myVersion || !$("updBanner").hidden || (!now && Date.now() - verAsked < 60000)) return;
  verAsked = Date.now();
  try {
    const r = await fetch((ext ? ext.server : "") + "/version", {cache: "no-store"});
    if (!r.ok) return; // being prepared again, or an older program without it
    const a = await r.json(), v = ext ? a.Source : a.Version;
    if (!v || v === myVersion) return;
    if (ext) {
      $("updBanner").firstElementChild.innerHTML = "<b>Your server runs another version of Castlekeep</b>This extension only changes when you update it. If something doesn't work, get the new one.";
      $("updReload").textContent = "See how";
    }
    $("updBanner").hidden = false;
  } catch (e) {}
}
setInterval(checkVersion, 5 * 60000);
document.addEventListener("visibilitychange", () => { if (!document.hidden) checkVersion(); });
$("updReload").onclick = () => window.castlekeepExtension ? window.open(window.castlekeepExtension.server + "/extension", "_blank", "noopener") : location.reload();
async function poll() {
  clearTimeout(pollTimer);
  if (cur) {
    try {
      const want = cur, at = exs.key;
      const s = await (await fetch(api("/api/state?chain=" + want))).json();
      lost(false);
      if (want === cur && at === exs.key && s.chain) { S = s; if (!busy) render(); }
    } catch (e) { lost(true); }
  }
  clearTimeout(pollTimer); pollTimer = setTimeout(poll, every(S && S.ready ? 2500 : 800));
}

// While the exchange isn't answering (it's being updated, say) there are no
// prices: the last ones go on showing, and counting.
const lastPrice = {};
function keepPrices(a, at) {
  for (const h of a.holdings) {
    const k = at + "/" + h.chain;
    if (h.price > 0) lastPrice[k] = h.price;
    else if (h.ready && lastPrice[k]) {
      const cents = Math.floor((h.walletSats + h.vaultSats + (h.elseSats || 0)) * lastPrice[k] / 1e12);
      a.totalCents += cents - h.valueCents;
      h.price = lastPrice[k]; h.valueCents = cents;
    }
  }
  return a;
}
async function loadAccount() {
  const at = exs.key;
  try {
    const a = await (await fetch(api("/api/account"))).json();
    if (at !== exs.key || !a.holdings) return; // another exchange was picked meanwhile
    A = keepPrices(a, at);
  } catch (e) {}
  renderAccount();
  checkAlerts();
}
async function pollAccount() {
  clearTimeout(acctTimer);
  if (!busy) await loadAccount();
  clearTimeout(acctTimer); acctTimer = setTimeout(pollAccount, every(2500));
}
document.addEventListener("visibilitychange", () => { if (!document.hidden) { poll(); pollAccount(); pollChart(); pollHistory(); pollMarkets(); pollOrders(); } });

function renderStatic() {
  const c = S.chain;
  if (lastChain === c.id + exs.key) return;
  const same = lastChain && lastChain.startsWith(c.id); // the same coin at another exchange
  lastChain = c.id + exs.key; selectedTx = null;
  try { localStorage.setItem("ck-chain", c.id); } catch (e) {}
  document.title = `Castlekeep: ${c.name}`;
  $("where").textContent = (isPublic(c) ? "This coin runs on a public test network: real blocks, coins with no value." : "Running on private test chains on this computer: you make blocks with the Mine buttons.")
    + (S.exchange ? ` Exchange: ${manyEx() && exNow() ? exNow().Name + ", " : ""}${exchangeName(S.exchange)}.` : "");
  $("modelSum").textContent = `How the ${c.name} vault works, in detail`;
  $("gloss").innerHTML = glossary(c).map(([k, d]) => `<dt>${esc(k)}</dt><dd>${esc(d)}</dd>`).join("");
  $("mineBtns").innerHTML = c.mineButtons.map((b, i) => `<button class="btn" data-mi="${i}" ${b.title ? `title="${esc(b.title)}"` : ""}>${esc(b.label)}</button>`).join("");
  $("mineBtns").querySelectorAll("button").forEach(b => b.onclick = () => { const m = c.mineButtons[+b.dataset.mi]; act({action: "mine", n: m.n || 0, secs: m.secs || 0}); });
  $("recipes").innerHTML = recipes(c).map(([h, p]) => `<div><h3>${esc(h)}</h3><p>${esc(p)}</p></div>`).join("");
  $("faucet").textContent = isPublic(c) ? say("Check for coins sent to your address", "Check for new coins") : `Get 1 test ${c.ticker}`;
  $("recvText").textContent = isUSD(c.id) ? `Your address${say(`, the same as for ${c.net || "Ethereum"}.`, ` (the same as for ${c.net || "Ethereum"})`)}${say(" Someone else with a Castlekeep wallet on this network can send you dollars here.")}` : !tools ? "Your address" : c.public
    ? `Your ${c.name} address. Get free test ${c.ticker} from a faucet for this network and send them here. They have no value.`
    : !c.signet && !c.evm ? "Your address. Somebody else with a wallet on these test chains can send you coins here. Once some arrive the wallet shows a new address (older ones still work), so each address is used once."
    : "Your next signet address. Get free signet coins from a public signet faucet (search \"signet faucet\") and send them here. They have no value. Once coins arrive the wallet shows a new address (older ones still work), so each address is used once.";
  // A new chain: the vault panel starts again from that chain's amounts.
  for (const id of ["vaultPanel", "vaultInfo"]) { $(id).innerHTML = ""; $(id).dataset.h = ""; }
  if (!same) { $("orderAmt").value = c.defaultOrder; $("orderAmt").dataset.fresh = "1"; }
  $("chartPair").textContent = c.ticker + " / USD";
  $("orderUnit").textContent = c.ticker;
  $("swapUnit").textContent = c.ticker; $("swapFrom").textContent = c.ticker;
  $("priceLabel").textContent = `${c.ticker} price (USD)`;
  const d = S.price / PD, step = d >= 10000 ? 1000 : d >= 1000 ? 100 : d >= 10 ? 10 : d >= 1 ? 0.1 : 0.001;
  $("priceSteps").innerHTML = `<button class="btn" style="flex:1" data-ps="-${step}">−$${step.toLocaleString("en-US")}</button><button class="btn" style="flex:1" data-ps="${step}">+$${step.toLocaleString("en-US")}</button>`;
  $("priceSteps").querySelectorAll("button").forEach(b => b.onclick = () => act({action: "price", price: S.price + Math.round(+b.dataset.ps * PD)}));
  const usdTab = isUSD(c.id);
  document.querySelector('[data-side="buy"]').textContent = usdTab ? "Move in" : c.dualFund ? "Buy" : "Buy back";
  document.querySelector('[data-side="sell"]').textContent = usdTab ? "Move out" : "Sell";
  $("x-t").textContent = usdTab ? "Move dollars" : "Buy and sell";
  $("orderAmt").step = usdTab ? "1" : "0.1";
  $("exTitle").textContent = "Exchange";
  $("model").innerHTML = `<b>${esc(c.name)}:</b> ${esc(c.model)}`;
  $("log").dataset.key = "";
}

function render() {
  if (!S) return;
  document.body.classList.remove("loading");
  renderTabs(); renderEx();
  const c = S.chain;
  const showApp = S.available && S.ready && !S.initErr;
  document.body.classList.toggle("nocoin", !showApp);
  document.body.classList.toggle("usd", isUSD(c.id));
  document.body.classList.toggle("mines", showApp && c.mineButtons.length > 0);
  $("overlay").hidden = showApp;
  renderPages();
  if (!S.available) {
    $("model").innerHTML = `<b>${esc(c.name)}:</b> ${esc(c.model)}`;
    $("mineBtns").innerHTML = ""; $("height").textContent = "–"; $("mempool").textContent = "Not installed"; lastChain = null;
    $("overlayBox").innerHTML = `<div class="missing-box"><h2>${esc(c.name)} isn't set up yet</h2>
      <p class="muted">Castlekeep needs a local ${esc(c.name)} test node. Install it, then restart Castlekeep.</p>
      <pre class="mono">${esc(S.unavailable)}</pre><p class="small muted">The other chains keep working in the meantime. See the README for step-by-step instructions.</p></div>`;
    return;
  }
  if (!showApp) {
    $("model").innerHTML = `<b>${esc(c.name)}:</b> ${esc(c.model)}`;
    $("mineBtns").innerHTML = ""; lastChain = null;
    $("overlayBox").innerHTML = `<h2>${isUSD(c.id) ? "Dollars aren't ready yet" : `Starting your private ${esc(c.name)} test chain`}</h2>
      <p class="muted">${esc(S.initErr ? "Couldn't start: " + S.initErr : S.progress)}</p>
      ${S.initErr ? "" : `<div class="loading"><i></i></div>`}
      <p class="small muted" style="margin-top:18px">Everything runs on this computer. The coins are test coins with no value.</p>`;
    return;
  }
  renderStatic();
  $("height").textContent = "Block " + S.height.toLocaleString("en-US");
  $("mempool").textContent = (S.chainTime ? S.chainTime + ". " : "") + (S.nodeDown ? S.nodeDown : S.who && c.evm ? (S.mempool ? `${S.mempool} of yours waiting for a block` : "Nothing of yours is waiting for a block") : S.mempool ? `${S.mempool} waiting for a block` : "Nothing waiting for a block") + (c.signet ? ". Blocks come by themselves, about every 10 minutes" : c.public ? `. Blocks come by themselves, about every ${Math.round(c.blockMinutes * 60)} seconds` : "");
  $("wallet").textContent = coin(S.walletSats);
  $("walletPending").textContent = S.walletPending ? `Plus ${coin(S.walletPending)} waiting for a block` : "";
  $("walletGas").textContent = isUSD(c.id) ? "" : isSol(c) ? "Network fees come out of this, as on the real network. While a vault is open, about 0.002 SOL more is set aside for its place on the chain; it comes back once the vault is closed and the exit window has passed." : c.evm ? "Gas fees come out of this, as on the real network." : "";
  // On a private chain you just mine a block, so speeding up is a test tool there.
  $("bumpBox").hidden = !S.bumpable || (!isPublic(c) && !tools);
  if (S.bumpable) {
    $("speedup").textContent = S.bumpable === 1 ? "Speed up your waiting transaction" : `Speed up your ${S.bumpable} waiting transactions`;
    $("feeNote").textContent = !tools ? `${S.feeNote || ""}.` : `Pays a higher fee with a new transaction that spends your output of the waiting one, so miners take both together. ${S.feeNote || ""}.`;
  }
  const inVault = S.vault && S.vault.userSats > 0 && S.vault.status !== "closed" ? S.vault.userSats : 0;
  $("walletVault").hidden = !inVault;
  if (inVault) setHTML("walletVault", say(`${esc(coin(inVault))} more of yours is in your vault. <a href="#/trade">Go to your vault</a>`, `<a href="#/trade">In your vault: ${esc(coin(inVault))}</a>`));
  renderSend(c);
  $("recvBox").hidden = !S.receiveAddr;
  $("recvAddr").textContent = S.receiveAddr || "";
  if (!$("askBox").hidden) renderAsk();
  $("recvLink").innerHTML = c.explorer && S.receiveAddr
    ? `<a href="${esc(addrLink(c, S.receiveAddr))}" target="_blank" rel="noopener">${say("See this address and its transactions on the block explorer", "View on the block explorer")}</a>` : "";
  // Starter coins (separate programs, public test networks): the server gives each new wallet a little, once.
  const sv = S.starter, starterOK = !!sv && !sv.got && !sv.note;
  $("starter").hidden = !starterOK;
  if (starterOK) $("starter").textContent = `Get ${coin(sv.sats)} of starter coins`;
  $("starterNote").hidden = !(sv && !sv.got && sv.note);
  $("starterNote").textContent = sv && !sv.got && sv.note ? sv.note : "";
  $("price").textContent = S.exchangeDown ? "–" : money(S.price);
  // Real-world or test prices (separate programs, exchange/chart_prices.go).
  $("tradeCash").textContent = usd(S.cashCents / 100);
  $("cashLine").hidden = side !== "buy" && !isUSD(c.id);
  renderPay();
  $("priceNote").hidden = !S.priceNote || !!S.exchangeDown || !tools && !oddPrice(S.priceNote);
  $("priceNote").textContent = S.priceNote || "";
  $("priceTools").hidden = !!S.priceLive;
  $("priceToolsNote").hidden = !S.priceLive;
  // The exchange not answering (separate programs): say so, and what still works.
  $("exchDown").hidden = !S.exchangeDown;
  if (S.exchangeDown) setHTML("exchDown", `<b>${manyEx() && exNow() ? esc(exNow().Name) : "The exchange"} isn't answering</b>${manyEx() && exNow() && S.exchangeDown.startsWith(exNow().Name + " isn't answering") || !tools && /^Can't reach the exchange at /.test(S.exchangeDown) ? "" : esc(S.exchangeDown)}
    ${/127\.0\.0\.1|localhost/.test(S.exchangeDown) ? " If it runs on this computer, is its window still open?" : ""}
    ${say("Your coins stay in your vault either way: trading waits until it's back, and if it stays away you can request an exit and take them back after the exit window.", "Your coins are still yours. If it stays away, request an exit to take them back.")}${
    exs.list.filter(e => e.Key !== exs.key && !e.Down).slice(0, 3).map(e => ` <button class="btn mini" type="button" data-expick="${esc(e.Key)}">Trade at ${esc(e.Name)} instead</button>`).join("")}`);
  $("exchWallet").textContent = (S.exchWalletSats > 0 ? "+" : S.exchWalletSats < 0 ? "−" : "") + coin(Math.abs(S.exchWalletSats));
  document.querySelectorAll("#modes button").forEach(b => b.setAttribute("aria-pressed", String(b.dataset.mode === S.mode)));
  $("modeDesc").textContent = modeText[S.mode];
  // With the test tools hidden, still say when the exchange isn't behaving normally.
  $("modeNote").hidden = tools || !S.mode || S.mode === "honest";
  $("modeNote").textContent = `The exchange is set to ${S.mode}, a test setting. Test tools in Settings changes it.`;
  $("wtBox").hidden = !S.hasUserWatchtower;
  $("wt").checked = !!S.watchtower;
  $("wtLabel").textContent = S.watchtower ? "Your watchtower is on" : "Your watchtower is off";
  $("wtHint").textContent = c.evm
    ? "It watches exits for you and submits your newest signed state if an older one shows up."
    : "It watches the chain during an exit. If the exchange publishes a state you hold the revocation secret for, it uses the secret to take the exchange's share. If your latest state pays you more than you put in, it publishes that state for you.";
  $("towerNote").hidden = !S.tower || !tools && !/wait until|isn't watching/.test(S.tower);
  $("towerNote").textContent = S.tower || "";
  const v = S.vault;
  // Without a vault there's nothing to sell, so the box starts on Buy.
  if (S.canBuy && sideFor !== c.id) { sideFor = c.id; setSide(!v || v.closeTxid ? "buy" : "sell"); }
  const steps = buyInSteps();
  capInput("orderAmt", side === "buy" && S.canBuy ? (plan.q && plan.q.Chain === c.id && plan.q.Can > 0 ? plan.q.Can : null) : side === "sell" && manyEx() ? Math.max(v ? v.userSats - onHold().Sell : 0, ...exs.list.filter(e => e.Key !== exs.key).map(e => e.User - (e.Hold || 0))) || null : !v ? null : side === "sell" ? v.userSats - onHold().Sell : buyable(v.exchSats - onHold().Buy, S.cashCents - onHold().Cash));
  const amt = parseFloat($("orderAmt").value) || 0;
  { // what it comes to, with the exchange's fee
    const cents = costOf(side === "buy", orderSats(), S.price), fee = feeOf(cents, S.fee), all = dollarsOf(side === "sell" ? cents - fee : cents + fee);
    setHTML("orderEst", isUSD(c.id) || !(amt > 0) || !(S.price > 0) || !tools && steps ? "" // (then it's in the list below)
      : !tools ? (S.fee ? sumList([["Price", money(S.price)], [feeName(S.fee), dollarsOf(fee)], [side === "sell" ? "You get" : "Total", all]]) : `≈ ${usd(amt * S.price / PD)}`)
      : (side === "sell" ? `You'd receive about ${all}${payUSD() ? ", in your dollar vault" : ""}` : `That would cost about ${all}`) + (S.fee ? `, ${side === "sell" ? "after" : "with"} the exchange's ${rateText(S.fee)} fee (${dollarsOf(fee)}).` : "."));
  }
  $("order").textContent = (isUSD(c.id) ? `Move ${amt > 0 ? coin(orderSats()) + " " : ""}${side === "sell" ? "to the exchange" : "into your vault"}` : !tools ? `${side === "sell" ? "Sell" : "Buy"}${amt > 0 ? " " + coin(orderSats()) : ""}` : side === "sell" ? "Sign and sell" : (c.dualFund ? "Sign and buy" : "Sign and buy back")) + (isUSD(c.id) ? "" : atEx());
  // Why trading is off, when it is; or why not for this amount at this exchange.
  const offer = !steps && manyEx() && amt > 0 && exs.fits === exFor() ? exNow() : null;
  const why = tradeWhy() || (offer && !offer.Can ? offer.Why : "");
  $("orderHint").textContent = why || (!tools ? "" : isUSD(c.id)
    ? "One new state that you both sign: it counts at once, without a block or a fee."
    : c.evm
    ? "You sign the new vault state with the order and the exchange signs it on the fill. A newer state always beats an older one."
    : "You sign the new vault state before the order is sent, so a filled trade can't be undone.");
  $("orderHint").classList.toggle("why", !!why);
  renderBuy(steps);
  if (!busy) {
    $("order").disabled = steps ? !buyReady() : !!why;
    $("steal").disabled = !v || v.status === "closed" || v.status === "closing";
  }
  renderSwap();
  renderReg();
  renderBook();
  if ($("chartPanel").hidden !== (!chart.ok || !S.book || S.chain.id !== chart.chain)) drawChart();
  drawDepth(); // the book may have changed
  renderVault(); renderLog(); renderTxs();
  renderStart();
  renderPages();
}
const canNotify = () => "Notification" in window && !recall("ck-notes-off"); // (off in Settings)

// ------------------------------------------------------------------ fill messages
// Fills, stop orders that started and orders the exchange cancelled, from
// /api/notices (separate programs + browser wallet; the one-program console
// has none). Each is shown once, whichever coin's tab is open, as a message
// and as a system notification if the browser allows them. The last one seen
// is kept in this browser (ck-notice), so a page opened again shows what came
// in the last ten minutes while it was closed.
const notes = {run: null, seen: 0, off: false};
async function pollNotices() {
  if (notes.off) return;
  let v;
  try {
    const r = await fetch("/api/notices?since=" + (notes.run ? notes.seen : 0));
    if (r.status === 404) { notes.off = true; return; }
    if (!r.ok) return;
    v = await r.json();
  } catch (e) { return; }
  let list = v.Notices || [];
  if (notes.run !== v.Run) { // first look, or the wallet started again
    let kept = {};
    try { kept = JSON.parse(localStorage.getItem("ck-notice") || "{}"); } catch (e) {}
    const seen = kept.run === v.Run ? kept.seen : 0, since = Date.now() / 1000 - 600;
    list = list.filter(n => n.ID > seen && n.T > since).slice(-3);
    notes.run = v.Run; notes.seen = Math.max(0, ...(v.Notices || []).map(n => n.ID));
  } else if (list.length) notes.seen = Math.max(notes.seen, ...list.map(n => n.ID));
  try { localStorage.setItem("ck-notice", JSON.stringify({run: notes.run, seen: notes.seen})); } catch (e) {}
  if (!list.length) return;
  const name = id => (chains.find(c => c.id === id) || {}).ticker || id;
  const text = n => isUSD(n.Chain) || n.Text.includes(" " + name(n.Chain)) ? n.Text : `${name(n.Chain)}: ${n.Text}`;
  toast("🔔 " + text(list[list.length - 1]) + (list.length > 1 ? ` (and ${list.length - 1} more)` : ""), false, 12000);
  if (canNotify() && Notification.permission === "granted")
    list.slice(-3).forEach(n => { try { new Notification("Castlekeep", {body: text(n) + " Test coins only.", tag: "ck-note-" + notes.run + "-" + n.ID}); } catch (e) {} });
}
setInterval(pollNotices, 3000);
