//go:build !js

package main

// Can everyone use the pages? TestPagesForEveryone, TestWalletForEveryone and
// TestSmallWindowForEveryone open them in a real browser, in light and dark
// colours and as narrow as a phone, and check what a program can check of the
// web's accessibility rules (WCAG 2.2, level AA):
//
//   - text stands out from what's behind it (4.5 to 1; large text 3 to 1), and
//     so does the edge of a box to type in (3 to 1);
//   - every button, link, box, picture and chart has a name that can be read
//     aloud, and a box's name doesn't disappear when something is typed;
//   - whatever can be clicked can be reached with the Tab key, shows that it's
//     the one, and isn't hidden under the bars at the top or bottom then;
//   - headings are in order, no name (id) is there twice, and what one part
//     says about another exists;
//   - buttons are at least 24 pixels wide and high, or apart from each other;
//   - nothing has to be moved sideways at 320 pixels;
//   - what has the keyboard keeps it when the page is drawn again.
//
// What it can't check: whether the names and the order make sense.

import (
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"castlekeep-console/exchange"
)

// accessCheck is the part that runs in the page: castlekeepAccess(narrow)
// lists what is wrong with what's on the screen now.
const accessCheck = `
window.castlekeepAccess = narrow => {
  const bad = new Set();
  const words = e => (e.innerText || e.textContent || "").trim().replace(/\s+/g, " ").slice(0, 40);
  const where = e => { const n = e.closest("[id]"); return (n ? "#" + n.id + " " : "") + e.tagName.toLowerCase() + (typeof e.className === "string" && e.className ? "." + e.className.trim().replace(/\s+/g, ".") : "") + (words(e) ? " \"" + words(e) + "\"" : ""); };
  const say = (what, e, more) => bad.add(what + ": " + where(e) + (more ? " " + more : ""));
  const shown = e => e.checkVisibility({checkOpacity: true, checkVisibilityCSS: true}) && !e.closest("[inert]") && e.getClientRects().length > 0;
  const modal = document.querySelector("dialog:modal");
  const all = [...(modal || document.body).querySelectorAll("*")].filter(shown);
  // Colours.
  const colour = s => {
    let m = /^rgba?\(([\d.]+), ([\d.]+), ([\d.]+)(?:, ([\d.]+))?\)$/.exec(s);
    if (m) return [+m[1], +m[2], +m[3], m[4] === undefined ? 1 : +m[4]];
    m = /^color\(srgb ([\d.]+) ([\d.]+) ([\d.]+)(?: \/ ([\d.]+))?\)$/.exec(s);
    return m ? [255 * m[1], 255 * m[2], 255 * m[3], m[4] === undefined ? 1 : +m[4]] : null;
  };
  const over = (a, b) => [0, 1, 2].map(i => a[i] * a[3] + b[i] * (1 - a[3])).concat(1);
  const behind = e => {
    const layers = [];
    for (let x = e; x; x = x.parentElement) {
      const s = getComputedStyle(x), c = colour(s.backgroundColor);
      if (s.backgroundImage !== "none") return null; // (a picture or a gradient: looked at by eye)
      if (c && c[3] > 0) { layers.push(c); if (c[3] === 1) break; }
    }
    return layers.reverse().reduce((under, c) => over(c, under), colour(getComputedStyle(document.documentElement).backgroundColor) || [255, 255, 255, 1]);
  };
  const light = c => { const f = c.slice(0, 3).map(v => (v /= 255) <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4); return 0.2126 * f[0] + 0.7152 * f[1] + 0.0722 * f[2]; };
  const ratio = (a, b) => { const x = light(a) + 0.05, y = light(b) + 0.05; return Math.max(x, y) / Math.min(x, y); };
  const off = e => !!e.closest(":disabled, [aria-disabled=true]") || !!(e.closest("label") && e.closest("label").querySelector(":disabled"));
  for (const e of all) {
    if (e.closest("[aria-hidden=true]") && !/^(text|tspan)$/.test(e.tagName)) continue;
    const texts = [...e.childNodes].some(n => n.nodeType === 3 && n.textContent.trim());
    if (texts && !off(e) && !e.closest("option") && !/^(STYLE|SCRIPT|TITLE)$/i.test(e.tagName)) {
      const s = getComputedStyle(e), svg = e instanceof SVGElement;
      let c = colour(svg ? s.fill : s.color), b = behind(svg ? e.ownerSVGElement.parentElement : e);
      if (c && b && !svg) {
        let o = 1; for (let x = e; x; x = x.parentElement) o *= +getComputedStyle(x).opacity;
        c = over([c[0], c[1], c[2], c[3] * o], b);
        const px = parseFloat(s.fontSize), least = px >= 24 || px >= 18.66 && +s.fontWeight >= 700 ? 3 : 4.5, r = ratio(c, b);
        if (r < least - 0.005) say("Text too faint", e, r.toFixed(2) + " to 1");
      }
    }
    if (e.matches("input:not([type=checkbox], [type=radio], [type=file], [type=range]), select, textarea") && !off(e)) {
      // The box's edge, or the edge of what it's drawn in.
      const edges = []; let x = e;
      for (let i = 0; i < 3 && x; i++, x = x.parentElement) {
        const s = getComputedStyle(x), b = x.parentElement && behind(x.parentElement);
        for (const side of ["Top", "Bottom"]) { const c = colour(s["border" + side + "Color"]); if (b && c && c[3] > 0 && parseFloat(s["border" + side + "Width"]) > 0) edges.push(ratio(over(c, b), b)); }
      }
      if (!edges.some(r => r >= 3)) say("The edge of a box is too faint", e, edges.length ? Math.max(...edges).toFixed(2) + " to 1" : "none");
    }
  }
  // Names.
  const named = e => (e.getAttribute("aria-label") || "").trim() || (e.getAttribute("aria-labelledby") || "").split(/\s+/).filter(Boolean).some(i => document.getElementById(i));
  for (const e of all) {
    if (e.closest("[aria-hidden=true]")) continue;
    if (e.tagName === "IMG" && !e.hasAttribute("alt")) say("A picture without alt text", e);
    if (e.tagName === "CANVAS" && !named(e)) say("A drawing without a name", e);
    if (e.tagName === "svg" && !named(e) && !e.closest("button, a, [role=img]")) say("A drawing that's neither named nor hidden from screen readers", e);
    if (e.matches("input:not([type=hidden]), select, textarea") && !(e.labels && [...e.labels].some(l => l.textContent.trim())) && !named(e)) say("A box without a label", e);
    if (e.matches("button, a[href], summary, [role=button]") && !e.textContent.trim() && !named(e) && !e.querySelector("img[alt]:not([alt=''])")) say("A button without a name", e);
    if (e.matches("dialog, [role=dialog]") && !named(e)) say("A dialog without a name", e);
    if (e.matches("a:not([href])") && e.textContent.trim() && !e.hasAttribute("role")) say("A link that goes nowhere", e);
    for (const a of ["aria-labelledby", "aria-describedby", "aria-controls"]) for (const i of (e.getAttribute(a) || "").split(/\s+/)) if (i && !document.getElementById(i)) say(a + " names a part that isn't there", e, i);
    if (e.matches("[role=tab]") && !e.closest("[role=tablist]")) say("A tab outside a list of tabs", e);
    if (e.matches("[role=tab][aria-pressed]")) say("A tab that's also a switch", e);
    if (e.matches("[role=radio]") && !e.closest("[role=radiogroup]")) say("A choice outside a group", e);
  }
  if (!document.documentElement.lang) bad.add("The page doesn't say its language");
  if (!document.title.trim()) bad.add("The page has no title");
  const ids = new Map();
  for (const e of document.querySelectorAll("[id]")) ids.set(e.id, (ids.get(e.id) || 0) + 1);
  for (const [i, n] of ids) if (n > 1) bad.add("The id " + i + " is there " + n + " times");
  // Headings.
  if (!modal) {
    const heads = all.filter(e => /^H[1-6]$/.test(e.tagName)), top = heads.filter(e => e.tagName === "H1").length;
    if (top !== 1) bad.add("The page has " + top + " main headings: " + heads.filter(e => e.tagName === "H1").map(words).join(", "));
    let last = 0;
    for (const h of heads) { const n = +h.tagName[1]; if (n > last + 1 && last) say("A heading skips a level", h, "h" + last + " to h" + n); last = n; }
    if (!document.querySelector("main")) bad.add("The page has no main part");
  }
  // Clickable things the keyboard can't reach.
  const keys = "a[href], button, input, select, textarea, summary, label, [tabindex='0'], [role=radio], [role=tab]";
  for (const e of all) {
    const own = getComputedStyle(e).cursor === "pointer" && (!e.parentElement || getComputedStyle(e.parentElement).cursor !== "pointer");
    if ((own || e.onclick) && !e.closest(keys) && !e.querySelector(keys) && !e.closest("[role=status]")) say("Only a mouse can press it", e); // (a message goes away by itself, or with Escape)
  }
  // Small buttons close together.
  const hits = all.filter(e => e.matches("button, a[href], select, summary, input:not([type=file])") && !off(e)).map(e => {
    const l = e.matches("input[type=checkbox], input[type=radio]") && e.labels && e.labels[0];
    return [e, (l || e).getBoundingClientRect()];
  });
  for (const [e, r] of hits) {
    if (r.width >= 23.5 && r.height >= 23.5) continue;
    const p = e.parentElement;
    if (getComputedStyle(e).display.startsWith("inline") && [...p.childNodes].some(n => n.nodeType === 3 && n.textContent.trim())) continue; // (in a sentence)
    const x = r.left + r.width / 2, y = r.top + r.height / 2;
    if (hits.some(([o, q]) => o !== e && !o.contains(e) && !e.contains(o) && Math.hypot(Math.max(q.left - x, 0, x - q.right), Math.max(q.top - y, 0, y - q.bottom)) < 12)) say("Too small, and too close to another", e, Math.round(r.width) + " x " + Math.round(r.height));
  }
  // Too wide for a phone.
  if (narrow && document.scrollingElement.scrollWidth > innerWidth + 1) {
    const wide = all.filter(e => e.getBoundingClientRect().right > innerWidth + 1 && ![...e.children].some(c => c.getBoundingClientRect().right > innerWidth + 1));
    say("Wider than the screen", wide[0] || document.body, document.scrollingElement.scrollWidth + " of " + innerWidth);
  }
  return [...bad];
};
window.castlekeepWhere = e => (e.id ? "#" + e.id : e.outerHTML.replace(/ (?:data-h|class|style|aria-pressed|tabindex)="[^"]*"/g, "").slice(0, 110)) + " in " + (e.parentElement && e.parentElement.closest("[id]") || {}).id;
// What the Tab key didn't get to.
window.castlekeepNever = () => {
  const top = document.querySelector("dialog:modal") || document;
  return [...top.querySelectorAll("a[href], button, input, select, textarea, summary, [tabindex]")].filter(e => e.tabIndex >= 0 && !e.disabled && e.checkVisibility({visibilityProperty: true}) && !e.closest("[inert]") && !castlekeepSeen.has(e) && !castlekeepSeen.has(castlekeepWhere(e))
    && !(e.type === "radio" && e.name)).map(e => "The Tab key never gets to " + castlekeepWhere(e));
};
// What has the keyboard now: its name if something is wrong with it.
window.castlekeepFocus = async () => {
  const e = document.activeElement;
  if (!e || e === document.body) return {end: true};
  let r = e.getBoundingClientRect();
  for (let i = 0; i < 10 && (r.bottom <= 0 || r.top >= innerHeight); i++) { await new Promise(r => setTimeout(r, 50)); r = e.getBoundingClientRect(); } // (it may still be scrolling there)
  const seen = x => { const s = getComputedStyle(x); return s.outlineStyle !== "none" && parseFloat(s.outlineWidth) >= 1 || s.boxShadow !== "none"; };
  const n = e.closest("[id]");
  const name = (n ? "#" + n.id + " " : "") + e.tagName.toLowerCase() + " \"" + (e.innerText || e.getAttribute("aria-label") || "").trim().replace(/\s+/g, " ").slice(0, 40) + "\"";
  window.castlekeepSeen = window.castlekeepSeen || new Set();
  if (castlekeepSeen.has(e)) return {end: true};
  castlekeepSeen.add(e); castlekeepSeen.add(castlekeepWhere(e));
  const wrong = [];
  let marked = false;
  for (let x = e, i = 0; x && i < 3 && !marked; i++, x = x.parentElement) marked = seen(x);
  if (!marked) wrong.push("Doesn't show that it has the keyboard: " + name);
  if (r.width && r.height) {
    const x = Math.min(Math.max(r.left + r.width / 2, 0), innerWidth - 1), y = r.top + r.height / 2, hit = document.elementFromPoint(x, y);
    if (r.bottom <= 0 || r.top >= innerHeight) wrong.push("Has the keyboard outside the screen: " + name + " at " + Math.round(r.top) + " of " + innerHeight + ", scrolled " + Math.round(scrollY) + " of " + document.documentElement.scrollHeight);
    else if (hit && y > 0 && y < innerHeight && hit !== e && !e.contains(hit) && !hit.contains(e) && !(e.closest("label") && e.closest("label").contains(hit)) && r.height < innerHeight / 2) wrong.push("Has the keyboard but is covered: " + name + " by " + hit.tagName.toLowerCase() + "#" + hit.id + "." + hit.className);
  }
  return {wrong};
};
// Everything is drawn again while one thing after another has the keyboard:
// it should still be there afterwards, and not on another button.
window.castlekeepKeeps = async () => {
  const wrong = [], q = "#app button, #app a[href], #app summary, #app select, #app input, #tabs button, #acct button";
  const list = () => [...document.querySelectorAll(q)].filter(e => e.checkVisibility() && !e.disabled && e.tabIndex >= 0);
  const name = e => (e.innerText || e.getAttribute("aria-label") || (e.labels && e.labels[0] || e).textContent || "").trim().replace(/\s+/g, " ").slice(0, 40);
  for (let i = 0; i < list().length; i++) {
    const e = list()[i], was = name(e), its = castlekeepWhere(e);
    e.focus();
    if (document.activeElement !== e) continue;
    for (const x of document.querySelectorAll("[data-h]")) x.dataset.h = "";
    for (const x of document.querySelectorAll("#app *")) if (x._html) x._html = "";
    render(); renderMarkets(); renderOrders(); renderHistory(); renderAlerts(); renderAccount();
    await new Promise(r => setTimeout(r, 10));
    const now = document.activeElement;
    if (now === document.body) wrong.push("Loses the keyboard when the page is drawn again: " + its + (e.isConnected ? "" : ", now gone"));
    else if (now !== e && now.matches("button, a, input, select, summary") && name(now) !== was) wrong.push("The keyboard jumps from " + was + " to " + name(now));
  }
  return wrong;
};
// One of each mistake, to see that the check finds them.
window.castlekeepPlant = () => {
  const d = document.createElement("div"); d.id = "planted";
  d.innerHTML = '<h5>Skipped</h5><p style="color:#aaa;background:#fff">Faint words</p><img src="data:image/gif;base64,R0lGODlhAQABAAAAACw="><canvas></canvas><svg width="9" height="9"></svg>'
    + '<input style="border:1px solid #eee;background:#fff" placeholder="Not a label"><button></button><div style="cursor:pointer">Click me</div><i id="twice"></i><i id="twice"></i>'
    + '<button aria-controls="nowhere">x</button><button style="padding:0;border:0;width:9px;height:9px">a</button><button style="padding:0;border:0;width:9px;height:9px">b</button><a>No way</a><div style="width:2000px">Wide</div>';
  document.querySelector("main").append(d);
  const found = castlekeepAccess(true).join("\n"); d.remove();
  return ["Text too faint", "The edge of a box", "A picture without", "A drawing without a name", "neither named nor hidden", "A box without a label", "A button without a name", "Only a mouse", "The id twice", "isn't there", "Too small", "A heading skips", "goes nowhere", "Wider than"].filter(x => !found.includes(x));
};
0`

// accessSteps is a browser test's steps (extensionDriver) for some pages.
// look(name) checks what is open in both colours and both widths; walk(name)
// goes through it with the Tab key.
func accessSteps(pages string) string {
	check := strings.NewReplacer(`\`, `\\`, "`", "\\`", "${", "\\${").Replace(accessCheck)
	return strings.NewReplacer("ACCESSCHECK", check, "STEPS", pages).Replace(accessRun)
}

const accessRun = `
const CHECK = ` + "`" + `ACCESSCHECK` + "`" + `;
async function run(out) {
  out.found = []; out.looked = 0; out.tabs = 0;
  const add = (name, list) => { for (const x of list) { const s = name + " | " + x; if (!out.found.includes(s)) out.found.push(s); } };
  const wide = w => send("Emulation.setDeviceMetricsOverride", {width: w, height: w < 600 ? 700 : 900, deviceScaleFactor: 1, mobile: false}, page);
  const theme = t => ev("(() => { const now = window.ckTheme && ckTheme.pick(); if (now !== '" + t + "' && window.ckTheme) ckTheme.set('" + t + "'); })()");
  await send("Page.enable", {}, page); await send("Accessibility.enable", {}, page);
  await send("Page.addScriptToEvaluateOnNewDocument", {source: CHECK}, page);
  await until("document.readyState === 'complete' && location.href !== 'about:blank'", "the first page");
  await ev(CHECK);
  const look = async (name, only) => {
    for (const w of only || [1280, 320]) for (const t of ["light", "dark"]) {
      await wide(w); await theme(t); await sleep(250);
      add(name + " " + w + " " + t, await ev("castlekeepAccess(" + (w < 600) + ")"));
      out.looked++;
    }
    // The browser's own idea of the names it would read aloud.
    const {nodes} = await send("Accessibility.getFullAXTree", {}, page);
    add(name, nodes.filter(n => !n.ignored && /^(button|link|textbox|searchbox|combobox|listbox|checkbox|radio|switch|slider|spinbutton|tab|img|image|dialog|menuitem)$/.test(n.role && n.role.value) && !(n.name && n.name.value.trim())).map(n => "The browser has no name for a " + n.role.value));
    await wide(1280); await theme("light");
  };
  const tab = async () => { for (const type of ["rawKeyDown", "keyUp"]) await send("Input.dispatchKeyEvent", {type, key: "Tab", code: "Tab", windowsVirtualKeyCode: 9}, page); };
  const walk = async (name, only, from) => { // from: what has the keyboard at the start
    for (const w of only || [1280, 320]) {
      await wide(w); await sleep(150);
      await ev("window.castlekeepSeen = new Set(); document.activeElement && document.activeElement.blur(); scrollTo(0, 0)" + (from ? "; " + from + ".focus()" : ""));
      for (let i = 0, ends = 0; i < 400 && ends < 4; i++) {
        await tab(); await sleep(15);
        const r = await ev("castlekeepFocus()");
        if (r.end) { ends++; continue; }
        out.tabs++; add(name + " " + w + " keyboard", r.wrong);
      }
      add(name + " " + w + " keyboard", await ev("castlekeepNever()"));
    }
    await wide(1280);
  };
  const go = async (path, ready) => { await send("Page.navigate", {url: server + path}, page); await sleep(300); await until("document.readyState === 'complete' && (" + ready + ")", path); await ev(CHECK); };
  const click = async (s, most) => { await ev("(document.querySelector(" + JSON.stringify(s) + ")).click()", true); await sleep(most || 250); };
  STEPS
}
`

// sitePages goes through the site as a visitor does, and its operator's pages.
const sitePages = `
  // The website before signing in.
  await until("document.getElementById('fpPage')", "the front page");
  await sleep(1500);
  await look("front"); await walk("front");
  await ev("document.querySelector('[data-fp=in]').click()"); await sleep(300);
  await look("sign in"); await walk("sign in");
  await ev("bwForgot.click()"); await look("forgot password");
  await ev("document.querySelector('[data-bwtab=local]').click(); bwSrv.click()"); await sleep(200); await look("no account");
  // The other pages.
  await go("/rob", "!!document.querySelector('main')"); await sleep(1500); await look("rob"); await walk("rob");
  await go("/extension", "!!document.body"); await look("extension"); await walk("extension");
  // (As with a public network's node, whose address has a key in it.)
  const {identifier} = await send("Page.addScriptToEvaluateOnNewDocument", {source: "{ const real = window.fetch; window.fetch = async (u, o) => { const r = await real(u, o); return u === 'chains/chains' && r.ok ? new Response(JSON.stringify([...await r.json(), {ID: 'eth', Eth: {Public: true, URL: 'https://node.example.com/v3/a-key'}}])) : r; }; }"}, page);
  await go("/privacy", "/node/.test(document.getElementById('nodes').textContent)");
  out.acts = [await ev("document.getElementById('nodes').textContent"), await ev("document.getElementById('who').textContent"), await ev("[...document.querySelectorAll('#who a')].map(a => a.href).join(' ')")];
  await send("Page.removeScriptToEvaluateOnNewDocument", {identifier}, page);
  for (const p of ["privacy", "terms", "licences"]) { await go("/" + p, "!!document.querySelector('main')"); await ev("for (const d of document.querySelectorAll('details')) d.open = true;"); await sleep(300); await look(p); await walk(p); }
  await go("/exchange/reserves", "!!document.querySelector('main')"); await sleep(800); await look("reserves"); await walk("reserves");
  out.missed = await ev("castlekeepPlant()");
  // The operator's pages.
  for (const [at, pages] of [["/exchange/?token=ADMIN", ["overview", "funds", "prices", "vaults", "orders"]], ["/tower/?token=TOWER", ["overview", "accounts", "wallets"]]]) {
    await go(at, "!!document.querySelector('main .panel') && !/Loading/.test(document.body.innerText)"); await sleep(1000);
    for (const p of pages) { await ev("location.hash = '#/" + p + "'"); await sleep(400); await ev("for (const d of document.querySelectorAll('details')) d.open = true;"); await sleep(200); const n = at.split("/")[1] + " " + p; await look(n); await walk(n); }
  }
`

// walletPages makes an account and goes through the wallet.
const walletPages = `
  await until("document.getElementById('fpPage')", "the front page");
  await ev("document.querySelector('[data-fp=up]').click()"); await sleep(300);
  await ev("document.querySelector('[data-bwtab=up]').click()"); await look("new account"); await walk("new account");
  await until("!!window.castlekeepWallet", "the wallet's program");
  await type("bwNUser", "Extra"); await type("bwNP1", "a long sign-up password"); await type("bwNP2", "a long sign-up password");
  await press("bwUp");
  await until("!document.getElementById('bwCodeBox').hidden", "the new account");
  await look("recovery code");
  await ev("bwCodeOk.checked = true; bwCodeOk.onchange(); bwCodeGo.click()");
  await until(opened + " && S.walletSats > 0", "the wallet's first coins");
  await sleep(1500);
  const act = b => ev("fetch('/api/action', {method: 'POST', body: '" + JSON.stringify(Object.assign({chain: "btc"}, b)) + "'}).then(r => r.json()).then(r => r.error || 'ok')");
  const pages = ["home", "trade", "wallet", "history", "account"];
  const at = async p => { await ev("location.hash = '#/" + p + "'"); await sleep(700); };
  const tools = async on => { await ev("(() => { const b = document.getElementById('toolsOn'); if (b.checked !== " + on + ") b.click(); })()"); await sleep(200); };
  // With nothing in it.
  for (const p of pages) { await at(p); await look("empty " + p); }
  // With a vault, trades, orders, an alert and everything unfolded.
  out.acts = [];
  for (const b of [{action: "lock", sats: 30000000}, {action: "mine", n: 1}, {action: "order", side: "sell", sats: 5000000}, {action: "order", side: "buy", sats: 1000000},
    {action: "place", side: "sell", sats: 1000000, price: 900000000000}, {action: "place", side: "sell", sats: 1000000, price: 10000000000, trigger: 11000000000}]) out.acts.push(await act(b));
  const unfold = "for (const d of document.querySelectorAll('details')) d.open = true;";
  for (const on of [false, true]) {
    await tools(on);
    for (const p of pages) {
      await at(p); await ev(unfold); await sleep(400);
      await look((on ? "test tools " : "") + p); if (!on) await walk(p);
    }
  }
  await tools(false);
  for (const p of ["home", "trade", "wallet", "account"]) { await at(p); await ev(unfold); await sleep(300); add(p + " drawn again", await ev("castlekeepKeeps()")); }
  // The news, sending, asking for a payment, buying regularly, buying with every step, other dialogs.
  await at("home"); await ev("localStorage.setItem('ck-news-seen', '1'); renderNews();" + unfold); await sleep(200); await look("news"); await walk("news");
  await at("wallet");
  await ev("sendAddr.value = S.receiveAddr; sendAmt.value = '0.01'; document.getElementById('sendCheck').click()"); await sleep(1200); await look("sending");
  await ev("document.getElementById('askOpen').click()"); await sleep(400); await look("asking"); await walk("asking");
  await at("trade");
  await ev("document.querySelector('[data-side=buy]').click(); buyMost.value = '50'; orderAmt.value = '0.2'; orderAmt.dispatchEvent(new Event('input', {bubbles: true}))"); await sleep(1200); await look("buying");
  await ev("setBtn.click()"); await sleep(200);
  for (const [b, box] of [["pinSet", "bwPinBox"], ["setDel", "bwDelBox"]]) { await ev(b + ".click()"); await until("!!document.getElementById('" + box + "')", "the box of " + b); await sleep(200); await look(box); await walk(box); await ev(box + ".close()"); await sleep(200); }
  await ev("setBtn.click()");
  // What drops down, unfolds or asks.
  for (const b of ["setBtn", "walBtn"]) { await at("home"); await ev(b + ".click()"); await sleep(200); await look(b); await walk(b, [1280], b); await ev(b + ".click()"); await walk(b, [320], b); }
  await at("trade");
  for (const b of ["falls", "trails"]) { await ev("(document.querySelector('[data-when=" + b + "]') || document.body).click()"); await sleep(200); await look("order " + b); }
  await at("account");
  for (const b of ["acctPw", "acctRec", "twoOn", "acctOut"]) {
    await ev(b + ".click()"); await sleep(700); await look("account " + b);
    await ev("(() => { const d = document.querySelector('dialog[open]'); if (d) d.close(); for (const b of ['acctCancel', 'twoCancel']) { const x = document.getElementById(b); if (x && x.checkVisibility()) x.click(); } })()"); await sleep(200);
  }
  // An exit that has begun.
  out.acts.push(await act({action: "exit"})); await act({action: "mine", n: 1});
  await at("trade"); await sleep(1500); await look("leaving trade"); await at("home"); await look("leaving home");
`

func TestPagesForEveryone(t *testing.T) {
	out := everyone(t, sitePages)
	if want := []string{" Right now: node.example.com.", "This server is run by: " + testContact, "mailto:sam@example.com https://example.com/castlekeep"}; !slices.Equal(out.Acts, want) {
		t.Errorf("the privacy page says %q, not %q", out.Acts, want)
	}
	if len(out.Missed) > 0 {
		t.Errorf("mistakes put there on purpose weren't found: %q", out.Missed)
	}
}

// testContact is who runs the test's server, with a name that's no code.
const testContact = `Sam <b onclick="x">, (sam@example.com), https://example.com/castlekeep. javascript:alert(1)`

func TestWalletForEveryone(t *testing.T) { everyone(t, walletPages) }

// everyone goes through pages in a new browser and says what's wrong there.
func everyone(t *testing.T, pages string) (out accessFound) {
	node, err := exec.LookPath("node")
	browser := aBrowser()
	if err != nil || browser == "" {
		t.Skip("needs Node, and Edge or Chrome")
	}
	s := newBrowserSite(t)
	if _, err := s.x.ContactSet(exchange.ContactSetReq{Text: testContact}); err != nil {
		t.Fatal(err)
	}
	pages = strings.NewReplacer("ADMIN", s.x.AdminToken, "TOWER", s.tw.Shared()).Replace(pages)
	driveBrowser(t, browserFolder(t), accessSteps(pages), &out, 5*time.Minute, node, browser, "", s.site.URL)
	out.tell(t)
	return out
}

type accessFound struct {
	Found, Acts, Missed, Errors []string
	Looked, Tabs                int
}

func (out *accessFound) tell(t *testing.T) {
	t.Helper()
	t.Logf("%d looks, %d presses of the Tab key; the wallet: %q", out.Looked, out.Tabs, out.Acts)
	for _, f := range out.Found {
		t.Error(f)
	}
	for _, e := range out.Errors {
		t.Error("an error in a page: " + e)
	}
}

// smallPages goes through the extension's small window.
const smallPages = `
  await type("bwServerIn", server); await press("bwServer");
  await until("window.castlekeepExtension.server === '" + server + "' && !!window.castlekeepWallet", "the wallet");
  await look("extension's start");
  await ev("document.querySelector('[data-bwtab=local]').click()");
  await type("bwName", "Tiny"); await ev("document.getElementById('bwName').form.requestSubmit()", true);
  await until(opened + " && S.walletSats > 0", "the wallet's first coins");
  await ev("(async () => { for (const b of [{action: 'cash'}, {action: 'lock', sats: 30000000}, {action: 'mine', n: 1}, {action: 'order', side: 'sell', sats: 5000000}, {action: 'place', side: 'sell', sats: 1000000, price: 900000000000}]) await fetch('/api/action', {method: 'POST', body: JSON.stringify({chain: 'btc', ...b})}).then(r => r.json()); })()");
  await open("small.html");
  await ev(CHECK);
  await until("/Dollars.*Bitcoin/s.test(main.innerText) && !main.classList.contains('old')", "the wallet's money"); await sleep(800);
  const small = async n => { await look("small " + n, [360]); };
  await small("home"); await walk("small home", [360]);
  await click("[data-coin=btc]"); await sleep(1200); await small("coin"); await walk("small coin", [360]);
  for (const a of ["buy", "sell", "swap", "send", "get"]) {
    await click("[data-act=" + a + "]"); await sleep(900); await small(a); await walk("small " + a, [360]);
    if (await ev("!!document.getElementById('amt')")) { await ev("(() => { const a = document.getElementById('amt'); a.value = '20'; a.dispatchEvent(new Event('input', {bubbles: true})); })()"); await sleep(900); await small(a + " an amount"); }
    await click("#back"); await sleep(400);
  }
  await click("[data-go=activity]"); await sleep(500); await small("activity");
`

func TestSmallWindowForEveryone(t *testing.T) {
	var out accessFound
	inExtension(t, accessSteps(smallPages), &out)
	out.tell(t)
}
