// The menu and the five pages (#/home, #/trade...), and the tabs that pick a coin.

// ------------------------------------------------------------------ pages
// The menu shows one page at a time: anything with data-on is only on the
// pages it names (see the style). The end of the address says which one is
// open (#/trade), so Back, a reload and a bookmark keep the place. On a phone
// Trade has three parts (#/trade/chart): buying and selling, chart, order book.
const PAGES = ["home", "trade", "wallet", "history", "account"], PARTS = ["deal", "chart", "book"];
const isPage = p => document.body.dataset.page === p;
const asked = () => { let [, p, part] = location.hash.match(/^#\/(\w+)(?:\/(\w+))?(?:\?.*)?$/) || []; if (p === "vault") p = "trade"; /* the vault had its own page once */ if (p === "pay") p = "wallet"; return {page: PAGES.includes(p) ? p : "home", part: PARTS.includes(part) ? part : "deal"}; };
let shown = "";
function showPage() {
  if (openPayLink()) return; // (comes back here)
  const {page, part} = asked(), d = document.body.dataset, moved = shown !== page + "/" + part;
  d.page = page;
  renderPages();
  if (!moved) return;
  shown = page + "/" + part;
  openDrop("");
  scrollTo(0, 0);
  const t = document.querySelector("#tabs [aria-selected=true]"); // the chosen coin, if its row scrolls
  if (t) $("tabs").scrollLeft = t.offsetLeft - ($("tabs").clientWidth - t.offsetWidth) / 2;
  // What this page shows is asked for again now; the charts need their size to draw.
  if (page === "home") { pollMarkets(); pollOrders(); }
  if (page === "trade") { drawChart(); drawDepth(true); pollChart(); }
  if (page === "history") { drawValues(); pollHistory(); }
  if (page === "account" && res) pollReserves();
  if (page === "account" && wts) pollWatch();
  if (page === "account" || page === "wallet") pollFriends();
}
function goPage(page, part) {
  const h = "#/" + page + (part ? "/" + part : "");
  if (location.hash !== h) location.hash = h;
  showPage();
}
// renderPages marks the menu, and leaves out pages with nothing on them (the
// one-program console has no history or account).
function renderPages() {
  const {page, part} = asked(), split = !$("chartPanel").hidden || !$("bookPanel").hidden;
  const none = {history: !!hist.asked && $("histPanel").hidden, account: resAsked && $("resBox").hidden && $("browserBox").hidden && $("watchBox").hidden};
  document.querySelectorAll("#pages a").forEach(a => {
    a.hidden = !!none[a.dataset.page];
    if (a.dataset.page === page) a.setAttribute("aria-current", "page"); else a.removeAttribute("aria-current");
  });
  document.body.dataset.part = split ? part : "deal";
  $("parts").hidden = !split;
  document.querySelectorAll("#parts button").forEach(b => b.setAttribute("aria-pressed", String(b.dataset.part === part)));
  $("pageEmpty").hidden = !(page === "history" && $("histPanel").hidden || page === "account" && $("resBox").hidden && $("browserBox").hidden && $("watchBox").hidden);
  $("pageEmpty").textContent = none[page] ? "There's nothing here in this version of Castlekeep." : "Loading…";
  // Trade is marked while its vault needs watching.
  const v = S && S.vault, wait = !!v && ["exit_pending", "exit_window", "ready"].includes(v.status);
  $("vaultMark").hidden = !wait;
  if (wait) setHTML("vaultMark", `<span class="vh"> (${esc(S.chain.name)}: ${esc(statusInfo(v)[1])})</span>`);
}
addEventListener("hashchange", showPage);
$("parts").addEventListener("click", e => { const b = e.target.closest("[data-part]"); if (b) goPage("trade", b.dataset.part); });

// Dollars show once the exchange has them ready (an older one has none).
const tabsNow = () => { const at = isUSD(cur) ? cur : usdFirst(); return chains.filter(c => !isUSD(c.id) || c.id === at); };
function renderTabs() {
  { // the networks dollars are on
    const has = chains.filter(c => isUSD(c.id) && (c.ready || c.id === cur)), held = id => { const h = (A && A.holdings || []).find(h => h.chain === id); return h ? h.vaultSats + h.walletSats + (h.elseSats || 0) : 0; };
    $("usdNets").hidden = has.length < 2;
    setHTML("usdNetBtns", has.map(c => `<button type="button" data-usdnet="${esc(c.id)}" aria-pressed="${c.id === cur}">${esc(c.net || c.name)}${has.some(c => held(c.id) > 0) ? `<small>${esc(coinOf(held(c.id), "USD"))}</small>` : ""}</button>`).join(""));
  }
  const html = tabsNow().map(c => {
    const st = !c.available ? "missing" : c.ready ? "ready" : "starting";
    const note = !c.available ? "not installed" : c.ready ? "" : "starting";
    return `<button class="tab" role="tab" aria-selected="${c.id === cur}" tabindex="${c.id === cur ? 0 : -1}" data-chain="${esc(c.id)}"><span class="dot ${st}"></span>${coinIcon(c.id, 18)}${isUSD(c.id) ? "Dollars" : esc(c.name)}${note ? ` <small>${note}</small>` : ""}</button>`;
  }).join("");
  const el = $("tabs");
  if (el.dataset.h === html) return;
  // Redrawn only when something changed, keeping the keyboard on the chosen tab.
  const hadFocus = el.contains(document.activeElement);
  el.innerHTML = html; el.dataset.h = html;
  if (hadFocus) { const t = el.querySelector(`[data-chain="${cur}"]`); if (t) t.focus(); }
}

// The vault is open and only the exchange's extra coins are waiting for a block.
const moreComing = v => v.status === "funding" && v.fundPending && (v.states || []).length > 0;

// goChain switches to another chain's tab.
function goChain(id) {
  if (!id || id === cur || !chains.some(c => c.id === id)) return;
  cur = id; S = null; lastChain = null;
  if (isUSD(id)) { usdPick = id; try { localStorage.setItem("ck-usd-net", id); } catch (e) {} }
  renderTabs(); renderAccount(); renderMarkets(); renderOrders();
  document.body.classList.add("loading");
  poll();
  pollChart();
}
$("tabs").addEventListener("click", e => {
  const b = e.target.closest("[data-chain]");
  if (b) goChain(b.dataset.chain);
});
$("usdNets").addEventListener("click", e => {
  const b = e.target.closest("[data-usdnet]");
  if (b) goChain(b.dataset.usdnet);
});
// Left and right arrows move between the chain tabs.
$("tabs").addEventListener("keydown", e => {
  if (e.key !== "ArrowLeft" && e.key !== "ArrowRight") return;
  const list = tabsNow(), i = list.findIndex(c => c.id === cur), n = list.length;
  if (i < 0 || !n) return;
  const next = list[(i + (e.key === "ArrowRight" ? 1 : n - 1)) % n].id;
  e.preventDefault(); goChain(next);
  setTimeout(() => { const t = document.querySelector(`[data-chain="${next}"]`); if (t) t.focus(); }, 0);
});
$("skip").onclick = () => $("app").focus();
// Whatever has the keyboard keeps it when its part of the page is drawn again,
// or when it was off while an action ran; if it's gone, its part gets it (never
// another button, which the next press would then use).
(() => {
  let at = null, soon = 0;
  addEventListener("pointerdown", () => { at = null; }, true);
  addEventListener("focusin", e => {
    const el = e.target, boxes = [];
    for (let b = el; (b = b.parentElement && b.parentElement.closest("[id]")); ) boxes.push(b);
    at = boxes.length ? {el, boxes, is: [el.localName, el.id && "#" + CSS.escape(el.id), ...[...el.attributes].filter(a => a.name.startsWith("data-") && a.name !== "data-h").map(a => `[${a.name}="${CSS.escape(a.value)}"]`)].filter(Boolean).join("")} : null;
  });
  const back = () => {
    soon = 0;
    if (!at || busy || document.activeElement !== document.body || document.querySelector("[inert] #app, #app[inert]")) return;
    const {el, boxes, is} = at, box = boxes.map(b => b.isConnected ? b : $(b.id)).find(b => b); // (its part can be new too)
    if (el.isConnected ? el.disabled || !el.checkVisibility() : !box || !box.checkVisibility()) return;
    let to = el.isConnected ? el : is && box.querySelector(is);
    if (!to || to.disabled) { to = box; if (!box.hasAttribute("tabindex")) box.tabIndex = -1; }
    to.focus({preventScroll: true});
  };
  // (A moment later: while the Tab key moves on, nothing has the keyboard either.)
  new MutationObserver(() => { if (at && !soon && document.activeElement === document.body) soon = setTimeout(back, 0); }).observe(document.body, {childList: true, subtree: true, attributes: true, attributeFilter: ["disabled", "class"]});
})();
