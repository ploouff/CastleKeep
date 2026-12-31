// The top corner: the money menu and the settings, the PIN lock's row, and
// what the exchange's operator announces.

// ---- The corner: the wallet and settings buttons, which drop down. One is
// open at a time; a click anywhere else, Esc or another page closes it.
function openDrop(id) { // "" closes them
  document.querySelectorAll("#corner .drop").forEach(d => {
    d.hidden = d.id !== id;
    document.querySelector(`[aria-controls=${d.id}]`).setAttribute("aria-expanded", String(d.id === id));
  });
  if (id === "setDrop") renderSettings();
}
document.querySelectorAll("#corner .dropbtn").forEach(b => b.onclick = () => openDrop(b.getAttribute("aria-expanded") === "true" ? "" : b.getAttribute("aria-controls")));
document.addEventListener("click", e => {
  if (e.target.closest("[data-settings]")) openDrop("setDrop");
  else if (e.target.isConnected && !e.target.closest("#corner")) openDrop("");
});
document.addEventListener("keydown", e => {
  const b = e.key === "Escape" && document.querySelector("#corner [aria-expanded=true]");
  if (b) { openDrop(""); b.focus(); }
});
document.addEventListener("focusin", e => { if (!$("corner").contains(e.target)) openDrop(""); });

// Settings: what this browser remembers about the page. Colours are ckTheme's
// (the script at the top of the page).
function renderSettings() {
  document.querySelectorAll("#setTheme [data-pick]").forEach(b => b.setAttribute("aria-pressed", String(b.dataset.pick === ckTheme.pick())));
  const can = "Notification" in window, perm = can ? Notification.permission : "none";
  $("setNote").disabled = !can || perm === "denied";
  $("setNote").checked = canNotify() && perm === "granted";
  $("setNoteHint").textContent = !can ? say("This browser can't show them for this page. Messages still show on the page itself.", "Not available here.")
    : perm === "denied" ? say("Blocked in this browser. To allow them, use the icon beside the page's address. Messages still show on the page itself.", "Blocked in this browser.")
    : window.castlekeepExtension ? say("When an order fills or a price alert goes off, also with Castlekeep closed, and when somebody else closes your vault. Your browser has to be running.")
    : say("When an order fills or a price alert goes off, also while you're on another tab. A page of this wallet has to be open.");
  $("setGuide").checked = !startHidden;
  $("setAcctRow").hidden = $("browserBox").hidden;
  $("setOutRow").hidden = $("outBtn").hidden;
  renderPin();
}
// The PIN lock and Delete account (browser wallet): boot.js asks and does them.
let pinOn = false;
async function renderPin() {
  const P = window.castlekeepPin, there = !!P && !$("outBtn").hidden;
  $("setPinRow").hidden = !there;
  $("setDelRow").hidden = !there || !(me && me.User);
  if (!there) return;
  try { pinOn = (await P.state()).on; } catch (e) { return; }
  $("setPinHint").textContent = pinOn ? say("On. This browser asks for your PIN before it opens this wallet.", "On") : say("Off. Anyone who uses this browser can open this wallet.", "Off");
  $("pinSet").textContent = pinOn ? "Change PIN" : "Set a PIN";
  $("pinLock").hidden = $("pinOff").hidden = $("pinIdleBox").hidden = !pinOn;
  $("pinIdle").value = String(P.idle());
}
$("pinSet").onclick = async () => { const had = pinOn; openDrop(""); if (await window.castlekeepPin.ask("set", had)) toast(had ? "PIN changed." : "PIN set. This browser asks for it from now on."); };
$("pinOff").onclick = async () => { openDrop(""); if (await window.castlekeepPin.ask("off", true)) toast("The PIN lock is off."); };
$("pinLock").onclick = () => { openDrop(""); window.castlekeepPin.lock(); };
$("pinIdle").onchange = e => window.castlekeepPin.setIdle(+e.target.value);
$("setDel").onclick = async () => {
  openDrop("");
  const has = (A && A.holdings || []).filter(h => h.walletSats > 0).map(h => coin(h.walletSats) + " " + h.ticker).join(", ");
  const name = await window.castlekeepDelete(!!(me && me.TwoStep), has);
  if (!name) return;
  toast(`The account is deleted. This wallet stays in this browser as ${name}, without an account.`, false, 9000);
  acctMode = ""; try { await userCall(); } catch (e) {}
  $("bwKeptTitle").textContent = "Kept in this browser";
};
// The exchanges' announcements (exchange/announce.go), until closed here.
const annSeen = k => { try { return +localStorage.getItem("ck-ann-" + k) || 0; } catch (e) { return 0; } };
let annTimer = null;
async function pollAnnounce() {
  clearTimeout(annTimer);
  try {
    const list = await (await fetch("/api/announce")).json();
    if (Array.isArray(list)) setHTML("annBars", list.filter(a => a.ID > annSeen(a.Key)).map(a =>
      `<div class="banner upd ann" role="status"><span><b>${list.length > 1 || manyEx() ? "From " + esc(a.Name) : "Announcement"}</b><span style="white-space:pre-line">${esc(a.Text)}</span></span><button class="btn" type="button" data-ann="${esc(a.Key)}" data-annid="${a.ID}">Got it</button></div>`).join(""));
  } catch (e) {}
  annTimer = setTimeout(pollAnnounce, every(30000));
}
$("annBars").addEventListener("click", e => {
  const b = e.target.closest("[data-ann]");
  if (!b) return;
  try { localStorage.setItem("ck-ann-" + b.dataset.ann, b.dataset.annid); } catch (err) {}
  b.closest(".ann").remove(); pollAnnounce();
});
$("setTheme").addEventListener("click", e => { const b = e.target.closest("[data-pick]"); if (b) ckTheme.set(b.dataset.pick); });
$("setNote").onchange = async e => {
  remember("ck-notes-off", !e.target.checked);
  if (window.castlekeepExtension) castlekeepExtension.soon();
  if (e.target.checked && Notification.permission === "default") { try { await Notification.requestPermission(); } catch (err) {} }
  renderSettings(); renderAlerts();
};
$("setGuide").onchange = e => { startHidden = !e.target.checked; remember("ck-start-hidden", startHidden); if (S && S.ready) renderStart(); };
$("setAcct").onclick = () => { goPage("account"); openDrop(""); };
$("setOutRow").addEventListener("click", e => { if (e.target.closest("button")) openDrop(""); }); // boot.js's button asks first
addEventListener("ck-theme", renderSettings);
addEventListener("ck-theme", () => { drawChart(); drawDepth(true); drawValues(); }); // the charts read the colours when they draw
$("toolsOn").onchange = e => {
  setTools(e.target.checked);
  if (S && S.ready) { lastChain = lastChain && lastChain + "?"; render(); } // (every text again)
  renderAccount(); renderUser(); renderReserves(); renderWatch(); renderAlerts(); renderSettings(); drawChart(); renderNews();
};
