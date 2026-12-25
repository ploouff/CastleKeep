// Castlekeep browser extension: opens the full page in a tab, or shows the tab
// it's already open in. The button in the browser's toolbar opens the small
// window (extension-small.js), which asks for this. It also looks out for the
// wallet while none of its pages is open: once a minute, and only when there's
// something to look out for (report in extension.js), it compares the price
// alerts with the exchange's prices, and starts the hidden page
// (extension-keeper.js) if an order or a buy needs the wallet. This part has no
// access to any page you visit.
"use strict";
async function show(to) {
  const page = chrome.runtime.getURL("index.html"), {key, chain, at} = to || {};
  try {
    const open = (await chrome.runtime.getContexts({contextTypes: ["TAB"]})).find(c => c.documentUrl.split(/[?#]/)[0] === page);
    if (open) {
      await chrome.tabs.update(open.tabId, {active: true});
      await chrome.windows.update(open.windowId, {focused: true});
      if (at) line.postMessage({op: "go", key, chain, at});
      return;
    }
  } catch (e) {}
  await chrome.tabs.create({url: "index.html" + (chain ? "?chain=" + encodeURIComponent(chain) : "") + (at ? "#/" + at : "")});
}

// The extension's own line (extension.js): whoever has the wallet open answers.
const line = new BroadcastChannel("castlekeep"), waits = new Map();
line.onmessage = e => { const m = e.data, w = m && m.re && waits.get(m.re); if (w) w(m); };
const ask = (m, most) => new Promise(ok => {
  const id = crypto.randomUUID(), done = a => { waits.delete(id); clearTimeout(t); ok(a); }, t = setTimeout(done, most, null);
  waits.set(id, done);
  line.postMessage({...m, id});
});

// ---- what's kept: watch, what a page of the wallet reported last (key: whose
// it is; alerts; prices: where the exchange is; waiting: an order or a buy
// needs the wallet; pin: it only opens with its PIN; off: no notifications),
// and fired, the alerts that went off while the wallet wasn't open, for it to
// take off its list.
const kept = async k => (await chrome.storage.local.get(k))[k];
let turn = Promise.resolve();
const alone = fn => { const r = turn.then(fn); turn = r.catch(() => {}); return r; }; // one change at a time

const report = (w, done) => alone(async () => {
  const had = await kept("watch") || {}, same = had.key === w.key;
  if (!w.alerts) { w.alerts = same && had.alerts || []; w.prices = same && had.prices || ""; } // (locked: it can't say)
  let fired = await kept("fired") || [];
  if (done) fired = fired.filter(f => f.key !== w.key || !done.includes(f.id));
  await chrome.storage.local.set({watch: w, fired});
  await chrome.storage.session.remove("woken");
  await plan();
  return {fired: fired.filter(f => f.key === w.key)};
});
async function plan() {
  const w = await kept("watch") || {}, on = !!(w.waiting || !w.off && (w.alerts || []).length), has = await chrome.alarms.get("look");
  if (on && !has) await chrome.alarms.create("look", {periodInMinutes: 1});
  if (!on && has) await chrome.alarms.clear("look");
}

// note shows a notification; a click on it opens the page it's about.
const note = n => chrome.notifications.create(["ck", n.chain || "", n.at || "", n.id || crypto.randomUUID()].join("|"),
  {type: "basic", iconUrl: "icon-128.png", title: n.title || "Castlekeep", message: String(n.text).slice(0, 300), contextMessage: "Test coins only"});
chrome.notifications.onClicked.addListener(async id => {
  const [, chain, at] = id.split("|"), w = await kept("watch") || {};
  chrome.notifications.clear(id);
  show({key: w.key, chain, at});
});

const money = p => "$" + Math.floor(p / 1e6).toLocaleString("en-US") + "." + String(p % 1e6).padStart(6, "0").replace(/0+$/, "").padEnd(2, "0"); // (as on the page)
// The price alerts, against the prices everyone can read at the exchange.
async function alerts() {
  const w = await kept("watch");
  if (!w || w.off || !w.prices || !(w.alerts || []).length) return;
  const gone = new Set((await kept("fired") || []).filter(f => f.key === w.key).map(f => f.id)), list = w.alerts.filter(a => !gone.has(a.id));
  if (!list.length) return;
  const r = await fetch(w.prices + "/v1/markets", {method: "POST", headers: {"Content-Type": "application/json"}, body: "{}", cache: "no-store", signal: AbortSignal.timeout(20000)});
  if (!r.ok) return;
  const price = {};
  for (const c of (await r.json()).Coins || []) price[c.Chain] = c.Price;
  for (const a of list) {
    const p = price[a.chain];
    if (!(p > 0) || (a.up ? p < a.price : p > a.price)) continue;
    const text = `${a.ticker} ${a.up ? "rose" : "fell"} to ${money(p)} (your alert at ${money(a.price)}).`;
    // An open wallet takes it off its list, and says whether it still was on
    // it: the page may have shown it already. Else it's done once it opens.
    const said = await ask({op: "fired", key: w.key, alert: a.id, text}, 3000);
    if (said && !said.fired) continue;
    if (!said) await alone(async () => chrome.storage.local.set({fired: [...await kept("fired") || [], {key: w.key, id: a.id, msg: text}].slice(-100)}));
    await note({id: a.id, title: "Castlekeep price alert", text, chain: a.chain, at: "trade"});
  }
}
// An order only fills while the wallet runs: it checks and signs every fill.
async function wake() {
  const w = await kept("watch");
  if (!w || !w.waiting) return;
  const page = chrome.runtime.getURL("index.html");
  if ((await chrome.runtime.getContexts({contextTypes: ["TAB", "POPUP", "OFFSCREEN_DOCUMENT"]})).some(c => c.contextType !== "TAB" || c.documentUrl.split(/[?#]/)[0] === page)) return;
  if (w.pin) {
    if (w.off || w.said) return;
    await alone(async () => { const now = await kept("watch"); if (now && now.key === w.key) await chrome.storage.local.set({watch: {...now, said: true}}); });
    await note({id: "pin", text: "Your open orders wait until you unlock Castlekeep."});
    return;
  }
  // (a server that isn't there: a longer pause each time, up to half an hour)
  const s = (await chrome.storage.session.get("woken")).woken || {n: 0, next: 0};
  if (Date.now() < s.next) return;
  await chrome.storage.session.set({woken: {n: s.n + 1, next: Date.now() + Math.min(30, 2 ** s.n) * 60000}});
  await chrome.offscreen.createDocument({url: "keeper.html", reasons: ["LOCAL_STORAGE"],
    justification: "Runs your wallet, which is kept in the extension's storage, while its small window is closed."});
}
let looking = null;
const look = () => looking = looking || (async () => {
  await alerts().catch(() => {}); // (no internet: the next minute)
  await wake().catch(() => {});
  looking = null;
})();
chrome.alarms.onAlarm.addListener(a => { if (a.name === "look") look(); });
chrome.runtime.onStartup.addListener(() => { plan(); look(); });

chrome.runtime.onMessage.addListener((m, from, answer) => {
  if (!m || from.id !== chrome.runtime.id) return;
  const todo = m.show ? show(m.show).then(() => true) : m.report ? report(m.report, m.done) : m.note ? note(m.note).then(() => true) : null;
  if (!todo) return;
  todo.then(answer, () => answer(null));
  return true; // (the answer comes later)
});
chrome.runtime.onInstalled.addListener(d => { if (d.reason === "install") show(); else { plan(); look(); } });
