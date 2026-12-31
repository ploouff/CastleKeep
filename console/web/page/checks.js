// Account: checking the exchange (proof of reserves), and your watchtowers.

// Proof of reserves: the wallet's own check of the exchange's latest snapshot
// (exchange/reserves.go). Only the separate wallet programs answer /api/reserves.
let res = null, resTimer = null, resAsked = false;
async function reservesCall(post) {
  const at = exs.key, r = await fetch(api("/api/reserves"), post ? {method: "POST"} : undefined);
  if (!r.ok) throw new Error(r.statusText);
  const v = (await r.json()).reserves;
  if (at !== exs.key) return;
  res = v;
  renderReserves();
}
function renderReserves() {
  if (!res) return;
  $("resBox").hidden = !res.On && !res.Check;
  $("resPage").href = res.Page || "#";
  const c = res.Check;
  const st = $("resStatus");
  st.style.color = c && c.Bad ? "var(--red)" : "";
  st.textContent = res.Err && !c ? res.Err
    : !c ? say("The exchange hasn't taken a snapshot yet.", "Not checked yet.")
    : !tools ? `${c.Bad ? `${c.Bad} problem${c.Bad === 1 ? "" : "s"} found.` : c.Skipped ? "Nothing wrong found." : "✓ Everything you have here is accounted for."} Checked ${new Date(c.Checked).toLocaleTimeString([], {hour: "2-digit", minute: "2-digit"})}.`
    : `Snapshot #${c.N}, taken ${new Date(c.Time).toLocaleString()}: `
      + (c.Bad ? `${c.Bad} problem${c.Bad === 1 ? "" : "s"} found.` : c.Skipped ? "nothing wrong found; some items are checked again later." : "everything checked out.")
      + ` Checked ${new Date(c.Checked).toLocaleTimeString()}.`;
  const mark = {ok: "✓", bad: "✗", skip: "–"};
  $("resItems").hidden = !tools && !!c && !c.Bad;
  $("resItems").innerHTML = c ? c.Items.map(i => `<li class="r-${esc(i.Result)}"><span aria-hidden="true">${mark[i.Result] || "·"}</span> <b>${esc(i.What)}</b>: ${esc(i.Note)}</li>`).join("") : "";
}
async function pollReserves() {
  clearTimeout(resTimer);
  try { await reservesCall(); } catch (e) { resAsked = true; renderPages(); return; } // the one-program console has no exchange to check
  resAsked = true; renderPages();
  resTimer = setTimeout(pollReserves, every(20000));
}
$("resCheck").onclick = async () => {
  $("resCheck").disabled = true; $("resCheck").classList.add("working");
  try { await reservesCall(true); toast(res.Check && res.Check.Bad ? "Problems found: see Proof of reserves." : "Checked."); }
  catch (err) { toast(err.message, true); }
  finally { $("resCheck").disabled = false; $("resCheck").classList.remove("working"); }
};

// The watchtowers this wallet has (wallet/watchers.go). A web page may only
// talk to the server it came from, so more of them can be added in the
// extension and in the wallet program.
let wts = null, watchTimer = null;
const canAddWatch = () => !window.castlekeepBrowser || !!window.castlekeepExtension;
async function watchCall(body) {
  const r = await fetch("/api/watchers", body ? {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify(body)} : undefined);
  if (!r.ok) throw new Error(r.statusText);
  wts = await r.json();
  renderWatch();
  if (wts.Error) throw new Error(wts.Error);
}
function renderWatch() {
  if (!wts) return;
  const add = canAddWatch(), more = wts.List.filter(t => !t.Main).length;
  $("watchBox").hidden = !wts.List.length && !add;
  $("watchForm").hidden = !add || more >= wts.Most;
  $("watchWeb").hidden = add || !tools;
  $("watchWeb").textContent = "More watchtowers can be added in the browser extension and in the wallet program: a website can only ask its own server.";
  $("watchWhat").hidden = !add;
  setHTML("watchList", wts.List.map(t => {
    const look = t.LastCheck ? `looked ${new Date(t.LastCheck * 1000).toLocaleTimeString([], {hour: "2-digit", minute: "2-digit"})}` : "hasn't looked yet";
    const is = !t.OK ? `<span class="is off">${esc(t.Note)}</span>`
      : `<span class="is">${t.Vaults ? `watching ${t.Vaults} vault${t.Vaults === 1 ? "" : "s"}, ${look}` : "nothing to watch right now"}${t.FeeLow && t.FeeLow.length ? `; needs test coins for fees on ${esc(t.FeeLow.join(", "))}` : ""}</span>`;
    return `<li><span class="at">${esc(t.URL.replace(/^https:\/\//, ""))}</span>${t.Main ? ' <span class="tag">main</span>' : ""} ${is}${t.Main ? "" : `<button class="btn mini" type="button" data-unwatch="${esc(t.URL)}" aria-label="Remove ${esc(t.URL)}">Remove</button>`}</li>`;
  }).join("") + (window.castlekeepExtension ? '<li><span class="at">This browser</span> <span class="is">looks every 10 minutes while Castlekeep is closed</span></li>' : wts.List.length ? ""
    : `<li class="is">${say("None yet. Your wallet watches by itself while it's open.", "None yet")}</li>`));
}
async function pollWatch() {
  clearTimeout(watchTimer);
  try { await watchCall(); } catch (e) { if (!wts) return; } // (the one-program console has none)
  renderPages();
  if (asked().page === "account") watchTimer = setTimeout(pollWatch, every(15000));
}
$("watchForm").onsubmit = async e => {
  e.preventDefault();
  const at = $("watchAt").value.trim(), b = $("watchAdd");
  if (!at) { toast("Type the watchtower's address first.", true); $("watchAt").focus(); return; }
  b.disabled = true; b.classList.add("working");
  try {
    if (window.castlekeepExtension) await window.castlekeepExtension.permit(at); // (straight from the click)
    await watchCall({Op: "add", URL: at});
    $("watchAt").value = "";
    toast("It watches for you too, from now on.");
    setTimeout(pollWatch, 1500);
  } catch (err) { toast(err.message, true); }
  finally { b.disabled = false; b.classList.remove("working"); }
};
$("watchList").addEventListener("click", async e => {
  const b = e.target.closest("[data-unwatch]");
  if (!b) return;
  b.disabled = true;
  try { await watchCall({Op: "remove", URL: b.dataset.unwatch}); toast("Removed. It forgets your wallet."); }
  catch (err) { toast(err.message, true); b.disabled = false; }
});
