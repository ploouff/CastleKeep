// Trade: buying regularly.

// ---- Buying regularly (wallet/regular.go): the wallet starts these by itself.
let regs = null, regAt = "";
async function regCall(body) {
  const at = exs.key, r = await fetch(api("/api/regular"), body ? {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify(body)} : undefined);
  if (!r.ok) throw new Error(r.statusText);
  const v = await r.json();
  if (at !== exs.key) return;
  regs = v.List; regAt = at;
  renderReg();
  if (window.castlekeepExtension) castlekeepExtension.soon();
  if (v.Error) throw new Error(v.Error);
}
async function pollReg() {
  if (document.hidden || document.body.dataset.page !== "trade" || !S || !S.canBuy) return;
  try { await regCall(); } catch (e) {}
}
setInterval(pollReg, 5000);
const regEvery = {day: "every day", week: "every week", "2weeks": "every two weeks", month: "every month"};
const regDay = t => { const d = new Date(t * 1000); return d.toLocaleDateString([], {weekday: "short", day: "numeric", month: "short"}) + ", " + d.toLocaleTimeString([], {hour: "2-digit", minute: "2-digit"}); };
function renderReg() {
  const c = S && S.chain;
  $("regBox").hidden = !c || !S.canBuy || isUSD(c.id);
  if ($("regBox").hidden) return;
  if (regAt !== exs.key) { regs = null; pollReg(); }
  const list = regs || [];
  $("regCount").textContent = list.length ? ` (${list.length})` : "";
  setHTML("regList", list.map(p => {
    const now = p.Next * 1000 <= Date.now();
    const next = p.Off ? `<small class="off">Paused: ${esc(p.Off)}.</small>` : p.Why && now ? `<small>Waiting. ${esc(p.Why)}</small>` : `<small>Next: ${now ? "now" : esc(regDay(p.Next))}${p.Most ? `, below ${money(p.Most)}` : ""}</small>`;
    return `<li><b>${dollarsOf(p.Cents)} of ${esc(p.Ticker)} ${regEvery[p.Every]}</b>${next}${
      p.Buys ? `<small>Bought ${esc(coinOf(p.Got, p.Ticker))} for ${dollarsOf(p.Spent)} so far, at ${money(roundPrice(p.Spent / p.Got * 1e12))} on average</small>` : ""}${
      p.Last && !p.LastOK ? `<small class="off">${esc(p.Last)}.</small>` : ""}
      <div class="do"><button class="btn mini" type="button" data-reg="${p.Off ? "resume" : "pause"}" data-id="${p.ID}">${p.Off ? "Resume" : "Pause"}</button><button class="btn mini" type="button" data-reg="remove" data-id="${p.ID}">Remove</button></div></li>`;
  }).join(""));
  $("regList").hidden = !list.length;
  const usdEach = parseFloat($("regUSD").value) || 0;
  $("regGo").textContent = `Buy ${usdEach > 0 ? dollarsOf(Math.round(usdEach * 100)) + " of " : ""}${c.ticker} now and ${regEvery[$("regEvery").value]}`;
}
["regUSD", "regEvery"].forEach(id => $(id).addEventListener("input", renderReg));
$("regForm").onsubmit = async e => {
  e.preventDefault();
  const cents = Math.round((parseFloat($("regUSD").value) || 0) * 100), b = $("regGo");
  if (!(cents > 0)) { toast("Type how many dollars to buy for each time.", true); $("regUSD").focus(); return; }
  b.disabled = true; b.classList.add("working");
  try {
    await regCall({Op: "add", Chain: S.chain.id, Cents: cents, Every: $("regEvery").value, Most: $("regMost").value ? priceFrom("regMost") || -1 : 0, Fee: S.fee || 0});
    $("regUSD").value = $("regMost").value = "";
    toast("Set up. The first one starts now.");
    renderReg();
  } catch (err) { toast(err.message, true); }
  finally { b.disabled = false; b.classList.remove("working"); }
};
$("regList").addEventListener("click", async e => {
  const b = e.target.closest("[data-reg]");
  if (!b) return;
  b.disabled = true;
  try { await regCall({Op: b.dataset.reg, ID: +b.dataset.id, Fee: S.fee || 0}); } catch (err) { toast(err.message, true); b.disabled = false; }
});
