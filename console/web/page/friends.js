// Wallet: friends' names, payment links and requests.

// Paying by username (wallet/friends.go): friends pay "plouf" instead of an
// address once plouf has turned it on; the wallet checks who it pays.
let pals = null; // /api/friends
async function friendsCall(body) {
  const v = await (await fetch("/api/friends", body ? {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify(body)} : undefined)).json();
  pals = v; renderNames();
  if (v.Error) throw new Error(v.Error.replace(/^The watchtower said: /, ""));
  return v;
}
const pollFriends = () => friendsCall().catch(() => {});
function renderNames() {
  const has = !!(pals && pals.User), list = has ? pals.List || [] : [];
  $("nameBox").hidden = $("nameLine").hidden = !has;
  $("sendAddrL").textContent = has ? "To" : "To address";
  if (S && S.chain) $("sendAddr").placeholder = (has ? "Username or " : "") + sendHint(S.chain, has);
  setHTML("sendPals", list.slice(0, 6).map(f => `<button type="button" data-pal="${esc(f.User)}">${esc(f.User)}</button>`).join(""));
  $("sendPals").hidden = !list.length;
  if (!has) return;
  const me_ = `<b>${esc(pals.User)}</b>`, see = tools ? "Everyone signed in on this server can then see your addresses, and what's on them." : "Everyone on this server can then see your addresses.";
  if (!$("askBox").hidden) renderAsk();
  setHTML("nameLine", pals.On ? `Friends can also send to ${me_}.` : `<button class="btn mini" type="button" data-name-on>Let friends send to ${me_}</button> <span>${see}</span>`);
  setHTML("nameStatus", pals.On ? `On: friends can send to ${me_}. ${say(`The first time, their wallet shows a check code. Yours is <span class="code">${esc(pals.Code)}</span>: if they see another one, something is wrong.`, `Your check code: <span class="code">${esc(pals.Code)}</span>`)}`
    : `Off. ${say(`Turn it on and friends on this server can send to ${me_} instead of a long address. `)}${see}`);
  $("nameOn").hidden = pals.On; $("nameOff").hidden = !pals.On;
  $("palBox").hidden = !list.length;
  setHTML("palList", list.map(f => `<li><b>${esc(f.User)}</b> <span class="muted small">${f.Paid > 1 ? f.Paid + " payments, last" : "paid"} ${esc(new Date(f.Last * 1000).toLocaleDateString([], {month: "short", day: "numeric", year: "numeric"}))}${tools ? ` · code <span class="code">${esc(f.Code)}</span>` : ""}</span> <button class="btn mini" type="button" data-forget="${esc(f.User)}" aria-label="Forget ${esc(f.User)}">Forget</button></li>`).join(""));
}
async function nameSwitch(on, b) {
  b.disabled = true; b.classList.add("working");
  try { await friendsCall({Op: on ? "on" : "off"}); toast(on ? `Friends can now send to ${pals.User}.` : "Payments by username are off."); }
  catch (e) { toast(e.message, true); }
  b.disabled = false; b.classList.remove("working");
}
$("nameOn").onclick = e => nameSwitch(true, e.currentTarget);
$("nameOff").onclick = e => nameSwitch(false, e.currentTarget);
$("nameLine").addEventListener("click", e => { const b = e.target.closest("[data-name-on]"); if (b) nameSwitch(true, b); });
$("palList").addEventListener("click", e => { const b = e.target.closest("[data-forget]"); if (b) friendsCall({Op: "forget", User: b.dataset.forget}).catch(e => toast(e.message, true)); });
// Payment links (wallet/requests.go). One only fills in the box below and
// presses Check: Send stays with whoever opened it.
let payAsk = null; // a link waiting for its coin's tab
function sendCode(code, link) { snd.code = code; $("sendLink").hidden = !link; }
function openPayLink() {
  const l = payLink(location.hash);
  if (!l && !/^#\/pay\b/.test(location.hash) || !chains.length) return false;
  history.replaceState(null, "", location.pathname + location.search + "#/wallet");
  if (l) takePayLink(l); else toast("That payment link isn't complete.", true);
  showPage();
  return true;
}
function takePayLink(l) {
  if (!chains.some(c => c.id === l.coin)) return toast("That payment link asks for a coin this server doesn't have.", true);
  payAsk = l;
  if (l.coin !== cur) goChain(l.coin); else if (S && S.chain.id === cur) fillPayLink();
}
// fillPayLink runs once the link's coin is the one shown.
function fillPayLink() {
  const l = payAsk;
  if (!l || l.coin !== cur || !S.canSend) return;
  payAsk = null;
  $("sendAddr").value = l.to; $("sendAmt").value = l.amount; $("sendFor").value = l.text;
  sendReset();
  sendCode(l.code, true);
  $("sendBox").scrollIntoView({block: "nearest"});
  if (l.amount) sendCheck(); else $("sendAmt").focus();
}
// Asking for a payment: a link made here, from the username if friends can
// pay by it, else from the address.
function askLink() {
  const amount = $("askAmt").value.trim(), c = S && S.chain;
  if (!c || !(+amount > 0) || !S.receiveAddr) return "";
  const ext = window.castlekeepExtension, base = ext ? ext.server + "/" : (!window.castlekeepBrowser && pals && pals.Server || location.origin) + "/";
  const named = pals && pals.User && pals.On, q = new URLSearchParams({to: named ? pals.User : S.receiveAddr, coin: c.id, amount});
  if ($("askFor").value.trim()) q.set("for", $("askFor").value.trim());
  if (named) q.set("code", pals.Code);
  return base + "#/pay?" + q;
}
let askQR = "";
function renderAsk() {
  const link = askLink();
  $("askOut").hidden = !link;
  if (link === askQR) return;
  askQR = link;
  $("askLink").textContent = link;
  setTimeout(async () => { // (not for every key pressed)
    if (link !== askQR) return;
    let svg = "";
    try { const r = link && await fetch("/api/qr?text=" + encodeURIComponent(link)); svg = r && r.ok ? (await r.json()).SVG : ""; } catch (e) {}
    if (link !== askQR) return;
    $("askQR").innerHTML = svg; $("askQR").hidden = !svg; // (too long for a code: the link alone)
  }, 250);
}
function askToggle(on) {
  $("askBox").hidden = !on;
  $("askOpen").setAttribute("aria-expanded", String(on));
  renderAsk();
  if (on) $("askAmt").focus();
}
$("askOpen").onclick = () => askToggle($("askBox").hidden);
$("askAmt").addEventListener("input", renderAsk);
$("askFor").addEventListener("input", renderAsk);
$("askCopy").onclick = async () => { try { await navigator.clipboard.writeText($("askLink").textContent); toast("Link copied."); } catch (e) { toast("Couldn't copy: select the link and copy it.", true); } };
