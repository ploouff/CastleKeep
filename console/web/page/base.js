// The base every other piece uses: finding elements, names and amounts of coins,
// prices, act (tells the wallet to do something), toasts, and the switches that
// this browser remembers.

let chains = [], cur = null, S = null, A = null, side = "sell", selectedTx = null, busy = false, lastChain = null;
function coinIcon(id, size) {
  return coinDrawing({id, ...chains.find(c => c.id === id)}, size || 18, ' class="coin"');
}
// coinName is the ticker, plus the chain when two chains share it (ETH on Base).
function coinName(id, ticker) {
  const twice = chains.filter(c => c.ticker === ticker).length > 1;
  const c = chains.find(x => x.id === id);
  return twice && c && c.id !== "eth" && !isUSD(id) ? `${ticker} on ${c.name}` : ticker;
}
const T = () => (S && S.chain.ticker) || "";
const coin = (u, dp = 8) => coinOf(u, T(), dp);
// A price as dollars for an input box ("47589.02"), and what's typed in one as a price.
const priceIn = p => (p / PD).toFixed(6).replace(/0+$/, "").replace(/\.$/, "");
const priceFrom = id => Math.round((parseFloat($(id).value) || 0) * PD);
// roundPrice as in basics/price.go: about five significant digits, at most a cent.
const roundPrice = p => { let t = 1; for (let q = p; q >= 100000; q = Math.floor(q / 10)) t *= 10; t = Math.min(t, PD / 100); return Math.max(t, Math.round(p / t) * t); };
const coinOf = (u, t, dp = 8) => {
  if (t === "USD") return (u < 0 ? "−$" : "$") + (Math.abs(u) / 1e8).toLocaleString("en-US", {minimumFractionDigits: 2, maximumFractionDigits: 2}); // dollars in a vault
  let s = (u / 1e8).toFixed(dp);
  if (s.includes(".")) s = s.replace(/0+$/, "").replace(/\.$/, "");
  return s + " " + t;
};
const shortId = t => t && t.length > 20 ? t.slice(0, 10) + "…" + t.slice(-6) : (t || "");
const dur = mins => {
  if (mins < 1) return `${Math.max(1, Math.round(mins * 60))} seconds`;
  if (mins < 60) return `about ${Math.round(mins)} minutes`;
  const h = Math.round(mins / 60);
  return `about ${h} hour${h === 1 ? "" : "s"}`;
};

const modeText = {
  honest: "Online. Signs settlements, and if you exit it publishes your latest signed state.",
  offline: "Gone. Won't take orders, sign settlements or answer an exit.",
  malicious: "Refuses to settle. If an exit happens it publishes whichever of your signed states pays it most."
};

// A note about the price that says something is wrong with it.
const oddPrice = t => /haven't answered|asking the price source again/.test(t || "");
// Public networks (Bitcoin signet, the EVM test networks): blocks come by themselves.
const isPublic = c => !!(c.signet || c.public);
const isSol = c => c.id === "sol" || c.id === "usdsol";
// Dollars (wallet/dollars.go) are a coin of their own on each network that has
// them: "usd" on Ethereum, "usdbase" on Base... One tab shows them, with the network picked in it.
const isUSD = id => /^usd/.test(id || "");
const usdReady = () => chains.filter(c => isUSD(c.id) && c.ready);
let usdPick = ""; 
try { usdPick = localStorage.getItem("ck-usd-net") || ""; } catch (e) {}
// The network shown first: the one picked last, or one with dollars on it.
function usdFirst() {
  const has = usdReady(), of = id => (A && A.holdings || []).find(h => h.chain === id) || {}, all = h => (h.vaultSats || 0) + (h.walletSats || 0) + (h.elseSats || 0);
  return (has.find(c => c.id === usdPick) || has.find(c => all(of(c.id)) > 0) || has[0] || {}).id || "";
}
// addrLink is an address's page on the network's block explorer.
const addrLink = (c, a) => `${c.explorer}/address/${encodeURIComponent(a)}${isSol(c) ? "?cluster=devnet" : ""}`;
const blockWait = c => c.signet ? "wait for the next block (about 10 minutes)" : "wait for the next block (a few seconds)";
// A length of time in words: "1 hour", "24 hours", "30 minutes".
const durWords = s => s % 3600 === 0 ? (s === 3600 ? "1 hour" : `${s / 3600} hours`) : s % 60 === 0 ? (s === 60 ? "1 minute" : `${s / 60} minutes`) : `${s} seconds`;

// ---------------------------------------------------------------- getting started

// Two choices the page remembers: test tools shown, and the guide hidden.
const remember = (k, v) => { try { localStorage.setItem(k, v ? "1" : "0"); } catch (e) {} };
const recall = k => { try { return localStorage.getItem(k) === "1"; } catch (e) { return false; } };
let tools = recall("ck-tools"), startHidden = recall("ck-start-hidden");
function setTools(on) {
  tools = on; remember("ck-tools", on);
  document.body.classList.toggle("tools", on);
  $("toolsOn").checked = on;
}
// say picks a text: the long one explains (Test tools on), the short one is
// all there is without them.
const say = (long, short = "") => tools ? long : short;
// An activity line or a reason without its explanations: the first sentence, up
// to a semicolon, without a state's number in front.
const brief = t => tools ? t : String(t || "").replace(/^State #\d+(?: signed)?: /, "").split(/; |\. (?=[A-Z])/)[0].replace(/\.$/, "");

// showMe goes to the page a part is on, scrolls to it and makes it blink once.
function showMe(id) {
  let el = $(id);
  if (!el) return;
  const on = el.closest("[data-on]"), part = el.closest("[data-in]");
  if (on) goPage(on.dataset.on.split(" ")[0], part ? part.dataset.in : "");
  for (let d = el; d; d = d.parentElement) if (d.tagName === "DETAILS") d.open = true;
  el.scrollIntoView({behavior: "smooth", block: "center"});
  el.classList.remove("flash"); void el.offsetWidth; el.classList.add("flash");
}

function toast(msg, isErr, ms) {
  const t = $("toast");
  t.textContent = msg; t.className = "toast" + (isErr ? " err" : ""); t.hidden = false;
  clearTimeout(toast._t); toast._t = setTimeout(() => t.hidden = true, ms || (isErr ? 6000 : 3000));
}
$("toast").onclick = () => $("toast").hidden = true;
document.addEventListener("keydown", e => { if (e.key === "Escape") $("toast").hidden = true; });

// The number of a snapshot's newest event (0: none yet). The list itself stops
// growing at 300: the oldest are dropped.
const newestEvent = s => { const ev = s.events || []; return ev.length ? ev[ev.length - 1].id : 0; };
async function act(body) {
  if (busy || !cur) return false;
  if (!S) { toast("Still loading: try again in a moment.", true); return false; }
  const {ex = exs.key, ...what} = body; // ex: another exchange than the one shown (All your orders)
  let worked = false;
  busy = true; document.body.classList.add("busy");
  // The button that was pressed shows it's working; the result shows as a
  // message (the newest line of the Activity log).
  const pressed = document.activeElement && document.activeElement.closest ? document.activeElement.closest("button") : null;
  if (pressed) pressed.classList.add("working");
  const before = S.chain.id === cur ? newestEvent(S) : -1;
  const btns = [...document.querySelectorAll("#app button, #mineBtns button, #topAdd")];
  const was = btns.map(b => b.disabled); btns.forEach(b => b.disabled = true);
  try {
    const r = await fetch(api("/api/action", ex), {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({chain: cur, ...what})});
    const j = await r.json();
    worked = !j.error;
    if (j.error) toast(j.error, true);
    if (j.state && j.state.chain.id === cur && ex === exs.key) {
      const ev = j.state.events || [];
      const from = newestEvent(j.state) < before ? 0 : before; // (it started again and counts from 1)
      if (!j.error && from >= 0 && newestEvent(j.state) > from) {
        // The headline: a refusal if there was one, else the newest result
        // ("ok"), else the newest line. A "Refused" is from an earlier press whose
        // answer got lost, or from another tab: this one wasn't refused.
        const all = ev.filter(e => e.id > from), own = all.filter(e => e.title !== "Refused" && e.title !== "Not finished yet");
        const fresh = own.length ? own : all, last = k => fresh.filter(e => e.kind === k).pop();
        const e = last("bad") || last("ok") || fresh[fresh.length - 1], more = fresh.length - 1;
        toast(e.title === "Refused" && e.detail ? e.detail : (e.kind === "bad" ? e.title : brief(e.title)) + (more > 0 && tools ? ` (${more} more line${more === 1 ? "" : "s"} under Activity, on the Trade page)` : ""), e.kind === "bad");
      }
      S = j.state;
    } else if (j.state && !j.error) {
      // Another coin or exchange (All your orders): its newest line is the result.
      const ev = j.state.events || [], e = ev[ev.length - 1];
      if (e) toast(e.kind === "bad" ? e.title : brief(e.title), e.kind === "bad");
    }
    await loadAccount();
    pollHistory(); pollOrders(); if (manyEx()) askEx();
  } catch (e) {
    toast(window.castlekeepBrowser ? "The wallet in this page stopped. Reload the page." : "Lost contact with the program. Is it still running?", true);
  } finally {
    busy = false; document.body.classList.remove("busy");
    if (pressed) pressed.classList.remove("working");
    btns.forEach((b, i) => b.disabled = was[i]);
    render();
  }
  return worked;
}
// Enter in an amount box presses its button.
const enterFor = {buyMost: "order", sendAddr: "sendCheck", sendAmt: "sendCheck", sendFor: "sendCheck", lockAmt: "lock", orderAmt: "order", swapAmt: "swap", lpAmt: "lpBtn", lpPrice: "lpBtn", lpTrig: "lpBtn", lpTrail: "lpBtn", capAmt: "capBtn", alertPrice: "alertAdd"};
document.addEventListener("keydown", e => {
  const to = e.key === "Enter" && e.target && enterFor[e.target.id];
  const b = to && $(to);
  if (b && !b.disabled) { e.preventDefault(); b.focus(); b.click(); }
});

// keepTyping redraws a panel without losing what you're typing in it: the
// panel is only rebuilt when its content changed, and the values, focus and
// cursor of its boxes are carried over.
function keepTyping(el, html) {
  if (el.dataset.h === html) return false;
  const kept = [...el.querySelectorAll("input[id]")].map(i => {
    let sel = null;
    try { sel = [i.selectionStart, i.selectionEnd]; } catch (e) {}
    return {id: i.id, value: i.value, focus: document.activeElement === i, sel};
  });
  el.innerHTML = html; el.dataset.h = html;
  for (const k of kept) {
    const i = el.querySelector("#" + CSS.escape(k.id));
    if (!i) continue;
    i.value = k.value;
    if (k.focus) { i.focus(); try { if (k.sel && k.sel[0] != null) i.setSelectionRange(k.sel[0], k.sel[1]); } catch (e) {} }
  }
  return true;
}
// confirmFirst: a button that can't be undone asks for a second click. The
// first click shows its data-confirm text for a few seconds.
function confirmFirst(fn) {
  return e => {
    const b = e.currentTarget;
    if (b.dataset.armed === "1") { b.dataset.armed = ""; b.textContent = b.dataset.label; clearTimeout(b._t); return fn(); }
    b.dataset.label = b.textContent; b.dataset.armed = "1"; b.textContent = b.dataset.confirm;
    b._t = setTimeout(() => { b.dataset.armed = ""; b.textContent = b.dataset.label; }, 4000);
  };
}
// Max fills an amount box with the most it takes (capInput keeps that in .max).
document.addEventListener("click", e => {
  const b = e.target.closest("[data-max]");
  const el = b && $(b.dataset.max);
  if (!el || el.max === "") return;
  el.value = el.max; el.dispatchEvent(new Event("input")); el.focus();
});
const tickerOf = id => (chains.find(c => c.id === id) || {ticker: String(id).toUpperCase()}).ticker;
const chainOf = id => chains.find(c => c.id === id) || {id, name: id, ticker: String(id || "").toUpperCase()};
const dollarsOf = c => "$" + (Math.abs(c) / 100).toLocaleString("en-US", {minimumFractionDigits: 2, maximumFractionDigits: 2});
const signedDollars = c => (c > 0 ? "+" : c < 0 ? "−" : "") + dollarsOf(c);
// change: how a coin's price moved since 24 hours ago (price = now), or null.
function change(id, price) {
  const m = marketOf(id);
  if (!m || !m.Open24 || !(price > 0)) return null;
  const pct = (price - m.Open24) / m.Open24 * 100, a = Math.abs(pct);
  const shown = (a < 10 ? a.toFixed(2) : a.toFixed(1)) + "%";
  const dir = a < 0.005 ? "flat" : pct > 0 ? "up" : "down";
  const sign = dir === "up" ? "▲ " : dir === "down" ? "▼ " : "";
  const words = dir === "flat" ? "no change in 24 hours" : `${dir} ${shown} in 24 hours`;
  return {pct, words, html: `<span class="chg ${dir}" title="${words}"><span class="vh">${words}</span><span aria-hidden="true">${sign}${shown}</span></span>`};
}
