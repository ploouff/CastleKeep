// Wallet: receiving a coin and sending it.

$("copyAddr").onclick = async () => {
  const a = $("recvAddr").textContent;
  try { await navigator.clipboard.writeText(a); toast("Address copied. Paste it into the faucet."); }
  catch (e) { // no clipboard: select it for Ctrl+C
    const r = document.createRange(); r.selectNodeContents($("recvAddr"));
    const s = getSelection(); s.removeAllRanges(); s.addRange(r);
    toast("Press Ctrl+C to copy the selected address.");
  }
};
$("faucet").onclick = () => act({action: "faucet"});
// Sending coins out (separate wallet, wallet/send.go): Check asks /api/send
// what it would cost, then Send sends it. Max asks for everything the wallet
// can send; the exact amount is then worked out when it goes.
const snd = {chain: "", all: false, quote: null};
const sendHint = (c, short) => isSol(c) ? (short ? "Solana address" : "A Solana address") : c.evm ? "0x…" : c.signet ? "tb1…" : c.id === "ltc" ? "rltc1…" : "bcrt1…";
function renderSend(c) {
  $("sendBox").hidden = !S.canSend;
  if (snd.chain === c.id) return fillPayLink();
  snd.chain = c.id;
  $("sendAddr").value = $("sendAmt").value = $("sendFor").value = "";
  sendReset();
  sendCode("");
  $("sendUnit").textContent = $("askUnit").textContent = `(${c.ticker})`;
  $("sd-h").textContent = isUSD(c.id) ? "Send dollars" : "Send coins out";
  $("sendAmt").step = isUSD(c.id) ? "0.01" : "any";
  $("askAmt").step = $("sendAmt").step;
  $("askAmt").value = $("askFor").value = "";
  askToggle(false);
  renderNames();
  fillPayLink();
}
function sendReset(keepAll) {
  snd.quote = null;
  if (!keepAll) snd.all = false;
  $("sendQuote").hidden = $("sendErr").hidden = true;
}
function sendSay(msg, focus) {
  $("sendErr").textContent = msg;
  $("sendErr").hidden = false;
  if (focus) $(focus).focus();
}
async function sendCheck() {
  const req = {chain: cur, address: $("sendAddr").value.trim(), sats: Math.round((parseFloat($("sendAmt").value) || 0) * 1e8), all: snd.all, code: snd.code || ""};
  sendReset(true);
  if (!req.address) return sendSay(snd.all ? "Type who it's for first: Max works out the network fee for it." : pals && pals.User ? "Type a friend's username, or paste an address." : "Type or paste the address to send to.", "sendAddr");
  if (!req.all && req.sats <= 0) return sendSay("Type how much to send, or press Max.", "sendAmt");
  const b = $("sendCheck");
  b.classList.add("working"); b.disabled = true;
  let q;
  try {
    q = await (await fetch(api("/api/send"), {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify(req)})).json();
  } catch (e) {
    q = {Error: "Lost contact with the wallet. Is it still running?"};
  } finally {
    b.classList.remove("working"); b.disabled = false;
  }
  if (req.chain !== cur) return;
  if (q.Error) return sendSay(q.Error);
  snd.quote = {...q, req};
  if (req.all) $("sendAmt").value = (q.Sats / 1e8).toFixed(8).replace(/0+$/, "").replace(/\.$/, "");
  const c = S.chain, row = (k, v, cls) => `<dt>${k}</dt><dd${cls ? ` class="${cls}"` : ""}>${v}</dd>`;
  const f = q.Friend;
  $("sendQList").innerHTML = row("To", `${f ? `<b style="font:600 15px var(--body)">${esc(f.User)}</b><br>` : ""}${esc(q.Address)}<div class="small muted" style="font-family:var(--body)">${esc(c.name)} ${esc(q.Kind)}</div>`, "addr")
    + (f && f.New ? row(tools ? "Their check code" : "Check code", `<span class="code">${esc(f.Code)}</span>${f.Match ? `<div class="small muted">Same as in the link</div>` : ""}`) : "")
    + row("Arrives there", esc(coin(q.Sats)), "big")
    + row(c.evm ? "Network fee, at most" : "Network fee", esc(q.FeeIn ? coinOf(q.Fee, q.FeeIn) : coin(q.Fee)))
    + row("Leaves your wallet", esc(coin(q.Total)))
    + row("Left in your wallet", esc(coin(q.Left)));
  const odd = !!(f && f.Changed);
  $("sendTellBox").hidden = !f;
  if (f) setHTML("sendTellText", `Tell ${esc(f.User)} it's from <b>${esc(pals && pals.User || "you")}</b>`);
  $("sendNew").hidden = !odd;
  $("sendTrust").checked = false;
  if (odd) {
    setHTML("sendNewText", `<b>This isn't the ${esc(f.User)} you paid on ${esc(new Date(f.Last * 1000).toLocaleDateString([], {month: "long", day: "numeric"}))}</b>, but another wallet with that name. Ask ${esc(f.User)} for their check code, not through this server.`);
    setHTML("sendTrustText", `They told me <span class="code">${esc(f.Code)}</span>`);
  }
  $("sendGo").disabled = odd;
  $("sendQNote").textContent = [f && f.New ? `Your first payment to ${f.User}${say(`: they can read you the same check code on their Account page. If it's another one, don't pay`)}.` : "", q.Note ? q.Note + "." : "", q.Warn || "", req.all ? say("With Max the exact amount is worked out as it's sent, in case the fee has moved.") : "", say("", "This can't be undone.")].filter(Boolean).join(" ");
  $("sendGo").textContent = `Send ${coin(q.Sats)}`;
  $("sendQuote").hidden = false;
  if (!odd) $("sendGo").focus();
}
$("sendTrust").onchange = e => { $("sendGo").disabled = !e.target.checked; };
$("sendCheck").onclick = sendCheck;
$("sendMax").onclick = () => { snd.all = true; sendCheck(); };
$("sendAddr").addEventListener("input", () => {
  sendReset(true); sendCode("");
  const l = payLink($("sendAddr").value); // a link pasted here
  if (l) { $("sendAddr").value = ""; takePayLink(l); }
});
$("sendAmt").addEventListener("input", () => sendReset());
$("sendCancel").onclick = () => { sendReset(true); $("sendAmt").focus(); };
$("sendGo").onclick = async () => {
  const q = snd.quote;
  if (!q || q.req.chain !== cur) return sendReset();
  if (await act({action: "send", address: q.req.address, sats: q.Sats, all: q.req.all, code: q.req.code, text: $("sendFor").value.trim(), ...(q.Friend ? {tell: $("sendTell").checked, pays: q.Friend.Pays, trust: q.Friend.Changed && $("sendTrust").checked} : {})})) {
    $("sendAddr").value = $("sendAmt").value = $("sendFor").value = "";
    sendReset(); sendCode("");
    if (q.Friend) pollFriends();
  }
};
$("sendPals").addEventListener("click", e => {
  const b = e.target.closest("[data-pal]");
  if (!b) return;
  $("sendAddr").value = b.dataset.pal; sendReset(true); $("sendAmt").focus();
});
$("starter").onclick = () => act({action: "starter"});
$("speedup").onclick = () => act({action: "speedup"});
