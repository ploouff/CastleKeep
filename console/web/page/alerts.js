// Trade: price alerts.

// ------------------------------------------------------------------ price alerts
// Kept in the wallet's own file (/api/alerts, wallet/alerts.go), so they go
// with it to another device or a backup; in the one-program console, which
// has no such file, in this browser (localStorage "ck-alerts", the last few
// that went off in "ck-alerts-done"). Alerts an older page kept in the
// browser move into the wallet once. They're checked against the account's
// prices each time the page reads them, so only while a page of this wallet
// is open. Each goes off once: a notification from the browser if it allows
// them, and a message here.
const local = {
  get(k) { try { return JSON.parse(localStorage.getItem(k) || "[]"); } catch (e) { return []; } },
  set(k, v) { try { localStorage.setItem(k, JSON.stringify(v)); } catch (e) {} }
};
const al = {list: [], done: [], inWallet: false, loaded: false};
const fromWallet = a => ({id: a.ID, chain: a.Chain, ticker: a.Ticker, price: a.Price, up: a.Up});
const toWallet = a => ({ID: a.id, Chain: a.chain, Ticker: a.ticker, Price: a.price, Up: !!a.up});
function alertsFrom(v) {
  al.list = (v.Alerts || []).map(fromWallet);
  al.done = (v.Done || []).map(d => ({msg: d.Msg, at: d.At}));
}
// alertsCall reads or changes the wallet's alerts; it throws the wallet's error.
async function alertsCall(body) {
  const r = await fetch("/api/alerts", body ? {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify(body)} : {});
  if (!r.ok) throw new Error("no alerts here");
  const v = await r.json();
  alertsFrom(v);
  if (v.Error) throw new Error(v.Error);
  return v;
}
async function loadAlerts() {
  try {
    await alertsCall();
    al.inWallet = true;
    const old = local.get("ck-alerts"), oldDone = local.get("ck-alerts-done");
    if (old.length || oldDone.length) { // kept in this browser by an older page: into the wallet, once
      await alertsCall({Op: "import", Alerts: old.map(toWallet), Done: oldDone.map(d => ({Msg: d.msg, At: d.at}))});
      try { localStorage.removeItem("ck-alerts"); localStorage.removeItem("ck-alerts-done"); } catch (e) {}
    }
  } catch (e) {
    if (!al.inWallet) { al.list = local.get("ck-alerts"); al.done = local.get("ck-alerts-done"); }
  }
  al.loaded = true;
  renderAlerts();
}
setInterval(() => { if (!document.hidden) loadAlerts(); }, 15000); // another page of this wallet may have changed them
function renderAlerts() {
  const tk = S && S.chain ? S.chain.ticker : "";
  const put = (id, html) => { const el = $(id); if (el._html !== html) el.innerHTML = el._html = html; }; // only when it changed, so a click isn't lost
  put("alertLabel", esc(say(`Price alert: tell me when ${tk ? tk + "'s" : "the"} price reaches`, "Price alert")));
  const perm = canNotify() ? Notification.permission : "none";
  put("alertHint", esc((perm === "granted" ? "This browser shows a notification when it happens"
    : perm === "denied" || perm === "none" ? "Notifications are off for this page (see Settings), so it shows a message here"
    : "This browser will ask whether this page may show notifications")
    + (window.castlekeepExtension ? ", also with Castlekeep closed, as long as your browser is running. " : ", while a page of this wallet is open. ") + (al.inWallet ? "Alerts are kept in the wallet, so they come with it to another device." : "Alerts are kept in this browser only.")));
  const list = al.list, done = al.done;
  put("alertList", list.map(a => `<li><span>${esc(a.ticker)} ${a.up ? "rises" : "falls"} to <b>${money(a.price)}</b></span><button class="link" type="button" data-unalert="${esc(a.id)}">Remove</button></li>`).join("")
    + done.slice().reverse().map(d => `<li class="done"><span>Went off ${esc(new Date(d.at).toLocaleString([], {month: "short", day: "numeric", hour: "2-digit", minute: "2-digit"}))}: ${esc(d.msg)}</span></li>`).join(""));
}
let alertsFiring = false;
async function checkAlerts() {
  if (!al.loaded || alertsFiring || !al.list.length || !A || !A.holdings) return;
  const tell = (a, msg) => {
    if (canNotify() && Notification.permission === "granted") {
      try { new Notification("Castlekeep price alert", {body: msg + " Test coins only.", tag: "ck-alert-" + a.id}); } catch (e) {}
    }
    toast("🔔 " + msg, false, 15000);
  };
  alertsFiring = true;
  try {
    for (const a of al.list.slice()) {
      const h = A.holdings.find(h => h.chain === a.chain), p = h ? h.price : 0;
      if (!(p > 0) || (a.up ? p < a.price : p > a.price)) continue;
      const msg = `${a.ticker} ${a.up ? "rose" : "fell"} to ${money(p)} (your alert at ${money(a.price)}).`;
      if (al.inWallet) {
        try { if ((await alertsCall({Op: "fired", ID: a.id, Msg: msg})).Fired) tell(a, msg); } catch (e) {} // not fired: another page of this wallet said so
      } else {
        al.list = al.list.filter(x => x.id !== a.id);
        al.done = al.done.concat([{msg, at: Date.now()}]).slice(-5);
        local.set("ck-alerts", al.list); local.set("ck-alerts-done", al.done);
        tell(a, msg);
      }
    }
  } finally { alertsFiring = false; }
  renderAlerts();
}
$("alertAdd").onclick = async () => {
  const p = priceFrom("alertPrice");
  if (!S || !S.chain || !(S.price > 0)) { toast("There's no price for this coin yet.", true); return; }
  if (!(p > 0)) { toast("Type the price to be told about, in dollars.", true); return; }
  if (p === S.price) { toast("That's the price now: pick one above or below it.", true); return; }
  if (al.list.length >= 20) { toast("That's 20 alerts already: remove one first.", true); return; }
  const a = {id: Date.now().toString(36) + Math.random().toString(36).slice(2, 6), chain: S.chain.id, ticker: S.chain.ticker, price: p, up: p > S.price};
  if (al.inWallet) {
    try { await alertsCall({Op: "add", Alert: toWallet(a)}); } catch (e) { toast(e.message, true); return; }
  } else { al.list.push(a); local.set("ck-alerts", al.list); }
  $("alertPrice").value = "";
  toast(`Alert added: you'll be told when ${a.ticker} ${a.up ? "rises" : "falls"} to ${money(p)}.`);
  if (canNotify() && Notification.permission === "default") { try { await Notification.requestPermission(); } catch (e) {} }
  renderAlerts();
};
$("alertList").addEventListener("click", async e => {
  const b = e.target.closest("[data-unalert]");
  if (!b) return;
  if (al.inWallet) {
    try { await alertsCall({Op: "remove", ID: b.dataset.unalert}); } catch (err) { toast(err.message, true); }
  } else { al.list = al.list.filter(a => a.id !== b.dataset.unalert); local.set("ck-alerts", al.list); }
  renderAlerts();
});
window.addEventListener("storage", e => {
  if (!al.inWallet && (e.key === "ck-alerts" || e.key === "ck-alerts-done")) { al.list = local.get("ck-alerts"); al.done = local.get("ck-alerts-done"); renderAlerts(); }
});
