// Trade: the vault's card (locking, settling, leaving), and Vault details.

// capInput stops an amount box at the most you can use. While you're typing
// in it, the number is left alone (the box is only marked if it's too much);
// it's brought down to the most you can use when you leave the box.
function capInput(id, sats) {
  const el = $(id);
  if (!el) return;
  if (!el.dataset.capped) {
    el.dataset.capped = "1";
    el.addEventListener("blur", () => {
      const m = parseFloat(el.max);
      if (el.max !== "" && (parseFloat(el.value) || 0) > m) el.value = String(m);
      el.classList.remove("over");
      el.dispatchEvent(new Event("input"));
    });
  }
  if (sats == null) { el.removeAttribute("max"); el.classList.remove("over"); return; } // nothing to go by (no vault yet)
  const max = Math.max(0, Math.floor(sats)) / 1e8;
  el.max = String(max);
  const over = (parseFloat(el.value) || 0) > max;
  if (document.activeElement === el) { el.classList.toggle("over", over); el.title = over ? `The most you can use is ${max}` : ""; return; }
  el.classList.remove("over"); el.title = "";
  if (over) el.value = String(el.dataset.fresh ? niceBelow(max) : max);
}

function statusInfo(v) {
  if (!tools) {
    const short = {funding: ["wait", moreComing(v) ? "Adding coins" : "Confirming"], agreeing: ["wait", "Opening"], open: ["open", "Open"], exit_pending: ["wait", "Exit requested"],
      exit_window: ["wait", "Exit window"], ready: ["wait", "Ready"], closing: ["closed", "Closing"], closed: ["closed", "Closed"]}[v.status];
    if (short) return short;
  }
  switch (v.status) {
    case "funding": return ["wait", moreComing(v) ? "Buying capacity waiting for a block" : "Deposit waiting for a block"];
    case "agreeing": return ["wait", "Deposit in, opening the vault"];
    case "open": return ["open", "Open for trading"];
    case "exit_pending": return ["wait", "Exit request waiting for a block"];
    case "exit_window": return ["wait", "Exit window running"];
    case "ready": return ["wait", S.chain.evm ? "Window over: ready to pay out" : "Ready to claim alone"];
    case "closing": return ["closed", "Closing, waiting for a block"];
    case "closed": return ["closed", "Closed"];
  }
  return ["", esc(v.status)];
}

function clockWords(v) {
  const c = S.chain, total = v.clockTotal, done = v.clockDone, left = total - done;
  const fmtSecs = s => { const h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60); return h ? `${h} h ${m} min` : `${m} min`; };
  if (c.clockUnit === "seconds") {
    return {
      head: v.clockReady ? `The full ${durWords(total)} have passed`.replace(/full 1 (hour|minute) have/, "full $1 has") : `${fmtSecs(done)} of ${durWords(total)} passed`,
      sub: v.clockReady ? say("Anyone can now pay the vault out.", "You can take your share out now.") : `${fmtSecs(left)} left on the chain's clock.`,
      foot: `${durWords(total)} on the chain's clock`
    };
  }
  return {
    head: v.clockReady ? `All ${total} blocks passed` : `${done} of ${total} blocks passed`,
    sub: v.clockReady ? say("You can now claim the coins without the exchange.", "You can take your coins out now.") : `${left} more before you can claim alone. That's ${dur(left * c.blockMinutes)} on the real network.`,
    foot: `${total} blocks, about 24 hours`
  };
}

// lockForm is where you lock coins into a new vault: in the empty vault
// panel, and on a closed vault to open the next one.
let lockPQ = false; // "Quantum-resistant vault" ticked (kept across re-renders)
let lockHidden = false; // "Hidden keys" ticked (Bitcoin/Litecoin, separate wallet)
document.addEventListener("change", e => {
  if (e.target.id === "lockPQ") lockPQ = e.target.checked;
  if (e.target.id === "lockHidden") lockHidden = e.target.checked;
});
function lockForm(c, title) {
  if (isUSD(c.id) && !(S.walletSats > 0)) return ""; // the form beside it moves money in, and opens the vault
  const confirm = isPublic(c) ? blockWait(c) : "mine a block";
  const hint = S.walletSats > 0
    ? say(`Then ${confirm} to confirm the deposit.`)
      + (!c.evm && S.feeNote ? ` <span title="${esc(S.feeNote)}. The deposit pays that for its size, at least 0.00001 ${esc(c.ticker)}.">${esc(S.feeNote.replace(/ \(.*\)$/, ""))}.</span>` : "")
    : S.walletPending > 0 ? say(`Your coins are on their way: they need a block first.`, `Your ${esc(c.ticker)} is waiting for a block.`)
    : say(`Get some test ${esc(c.ticker)} first, on the <a href="#/wallet">Wallet page</a>.`, `No ${esc(c.ticker)} in your wallet. <a href="#/wallet">Get some</a>`);
  const pq = c.evm && S.pqReady ? `<label class="switch"><input type="checkbox" id="lockPQ" ${lockPQ ? "checked" : ""} aria-describedby="pqHint"> Quantum-resistant vault</label>
      <p class="hint tt" id="pqHint" style="margin-top:4px">Every signature that moves the vault is a one-time hash-based signature instead of an ordinary (ECDSA) one, on a second contract. Your wallet address, gas and payouts stay ordinary. Each signature is about 2.5 KB, so settling or an exit costs about 4 to 5 times the gas. Our own build, for testing.</p>`
    : !c.evm && S.hiddenReady ? `<label class="switch"><input type="checkbox" id="lockHidden" ${lockHidden ? "checked" : ""} aria-describedby="hiddenHint"> Hidden keys</label>
      <p class="hint tt" id="hiddenHint" style="margin-top:4px">The same vault rules in the older SegWit form, so the chain shows only hashes of the scripts until coins move, and every step gets new keys. Settling shows two signatures instead of one combined one, so it costs a little more.</p>` : "";
  return `<div class="lockbox" id="lockBox">
      <label for="lockAmt">${title}</label>
      <div class="field"><input id="lockAmt" type="number" min="0.001" step="0.1" value="${esc(c.defaultLock)}" inputmode="decimal" aria-describedby="lockHint">
        <button class="btn mini" type="button" data-max="lockAmt" title="All your wallet holds, less the network fee">Max</button>
        <button class="btn primary" id="lock" ${S.walletSats > 0 && !S.exchangeDown ? "" : "disabled"}>Lock ${isUSD(c.id) ? "dollars" : esc(c.ticker)}</button></div>
      ${hint ? `<p class="hint" id="lockHint">${hint}</p>` : ""}
      ${pq ? `<details class="lockopt" id="lockOpt" ${lockOptOpen || (c.evm ? lockPQ : lockHidden) ? "open" : ""}><summary>More options</summary>${pq}</details>` : ""}
    </div>`;
}
// The most one lock can take: the wallet's own figure after the network fee
// (S.maxLock, separate programs), else the balance less room for the fee.
const lockable = () => S.maxLock > 0 ? S.maxLock : isUSD(S.chain.id) ? S.walletSats : Math.max(0, S.walletSats - (S.chain.evm ? 1e6 : 3000));
function bindLock() {
  if ($("lock")) $("lock").onclick = () => act({action: "lock", sats: Math.round((parseFloat($("lockAmt").value) || 0) * 1e8), pq: !!($("lockPQ") && $("lockPQ").checked), hidden: !!($("lockHidden") && $("lockHidden").checked)});
  capInput("lockAmt", lockable());
}

function renderVault() {
  const el = $("vaultPanel"), v = S.vault, c = S.chain;
  const title = `<h2 id="v-h">${coinIcon(c.id, 19)} ${isUSD(c.id) ? "Dollar" : esc(c.name)} vault${esc(atEx())}</h2>`;
  if (!v) {
    keepTyping(el, `${title}
      ${!tools ? (isUSD(c.id) ? `<p class="hint">No dollars in your vault yet.</p>` : "") : `<p class="hint">${isUSD(c.id) ? "No dollars in a vault yet. Move some in: then nobody can take them without your signature, and you can always get them back on your own."
        : `Lock some ${esc(c.ticker)} to trade. Moving it then needs your key and the exchange's, and you can always get it back on your own.`}</p>`}
      ${S.earlier ? `<p class="hint">${esc(S.earlier)}</p>` : ""}
      ${lockForm(c, isUSD(c.id) ? "Put the dollars in your wallet into a vault" : say(`Lock ${esc(c.ticker)} into a new vault`, "Open a vault"))}`);
    keepTyping($("vaultInfo"), `<p class="hint" style="margin:0">No vault yet.</p>${tools ? exposure(c, null) : ""}`);
    bindLock();
    return;
  }
  const [cls, label] = statusInfo(v);
  const exchLabel = c.dualFund ? "Exchange's side" : "Owed to buyers";
  const total = v.userSats + v.exchSats || 1;
  const youPct = 100 * v.userSats / total, buyPct = 100 * v.exchSats / total;

  const cells = 144, filled = v.clockStarted ? Math.floor(cells * v.clockDone / v.clockTotal) : 0;
  let head = "Not started", sub = c.evm
    ? "Starts when an exit request confirms. Only needed if the exchange stops cooperating."
    : "Starts when an exit request confirms. Only needed if the exchange stops cooperating.";
  let foot = c.clockUnit === "seconds" ? `${durWords(v.clockTotal)} on the chain's clock` : `${v.clockTotal} blocks, about 24 hours`;
  if (v.exitSent && !v.clockStarted) { head = "Waiting for the exit request to confirm"; sub = isPublic(c) ? "The clock starts in the next block." : "Mine a block to start the clock."; }
  if (v.clockStarted) { const w = clockWords(v); head = w.head; sub = w.sub; foot = w.foot; }
  const closeNotes = !tools ? {
    settled: "Settled. Your share is back in your wallet.",
    claimed: "Claimed. Your coins are back in your wallet.",
    published: `${v.publishedBy === "user" ? "You" : "The exchange"} closed this vault with a signed state.`,
    finalized: "Paid out. Your share is back in your wallet."
  } : {
    settled: "Settled with the exchange. Your share went back to your wallet.",
    claimed: c.evm ? "You claimed the whole vault alone after the exit window." : "You claimed alone after the exit window: each side got back what it deposited.",
    published: v.publishedBy === "user" ? "You closed the vault by publishing a state the exchange had signed." : "The exchange closed the vault by publishing a state you had signed.",
    finalized: "The vault paid out after the window, using the newest submitted state."
  };
  const ticks = Array.from({length: cells}, (_, i) => `<i class="${i < filled ? "on" : ""}"></i>`).join("");
  const closed = v.status === "closed" || v.status === "closing", clock = v.exitSent && !v.closeTxid;
  const canClaim = v.exitSent && !v.closeTxid;
  const best = tools && c.evm && v.clockStarted
    ? `<p class="best">${v.bestState >= 0 ? `Newest state submitted so far: <b>#${v.bestState}</b>. Only a higher number can replace it.` : "No state submitted yet. If none is, you get the whole vault after the window."}</p>` : "";

  const rev = !!v.revocation;
  const revCell = s => !rev ? "" : `<td class="mono small tt">${s.secret
    ? `secret <span title="${esc(s.secret)}">${esc(s.secret.slice(0, 10))}…</span>`
    : `hash <span title="${esc(s.revHash)}">${esc((s.revHash || "").slice(0, 10))}…</span>`}</td>`;
  const rows = (v.states || []).slice().reverse().map((s, i) => `
    <tr class="${i === 0 ? "latest" : ""}"><td>${s.index}</td><td>${esc(s.label)}</td>
    <td class="r">${esc(coin(s.userSats, 4))}</td><td class="r">${esc(coin(s.exchSats, 4))}</td>${revCell(s)}</tr>`).join("");
  const held = rev ? (v.states || []).filter(s => s.secret) : [];
  const revNote = !rev || !tools ? "" : `<p class="hint" style="margin:8px 0 0">${held.length
    ? `Revocation secrets you hold: <b>${held.map(s => "#" + s.index).join(", ")}</b>. Those states are replaced. If the exchange publishes one of them, your watchtower uses its secret to take the exchange's share (a penalty sweep). The exchange holds your secrets for the same states, so the same goes for you. For the latest state you only have the hash.`
    : "Revocation secrets you hold: none yet. Each time a newer state is signed, the exchange hands you the secret of the one it replaces."}</p>`;
  let sweepNote = "";
  if (v.sweepKind === "penalty") sweepNote = `The exchange published old state #${v.publishedState}, so your watchtower used revocation secret #${v.publishedState} to take the exchange's share (penalty sweep). You get the whole vault, less fees.`;
  if (v.sweepKind === "exchange") sweepNote = `The exchange collected its share of state #${v.publishedState} after its ${v.penaltyDelay}-block wait.`;
  if (v.sweepKind === "exchange-penalty") sweepNote = `You published old state #${v.publishedState}, so the exchange's watchtower used your revocation secret #${v.publishedState} to take your share (penalty sweep). The exchange gets the whole vault.`;
  if (v.sweepKind === "user") sweepNote = `You collected your share of state #${v.publishedState} after the ${v.penaltyDelay}-block wait.`;
  const scripts = (v.scripts || []).map(x => `<p class="small muted" style="margin:10px 0 4px">${esc(x.label)}</p><pre class="mono">${esc(x.text)}</pre>`).join("");

  // The card: what you look at and press day to day. The exit clock shows once
  // an exit is under way.
  keepTyping(el, `
    <div class="vault-head">${title}<span class="status ${cls}">${label}</span></div>
    ${closed && closeNotes[v.closeKind] ? `<p class="small" style="margin:8px 0 0;color:var(--slate)">${closeNotes[v.closeKind]}${sweepNote ? " " + esc(sweepNote) : ""}</p>` : ""}
    ${S.earlier ? `<p class="hint">${esc(S.earlier)}</p>` : ""}
    ${v.status === "closing" && c.evm && S.who ? tools ? `<p class="hint">This vault is closing. Once its payout is in a block you can ${isUSD(c.id) ? "open a new one" : `lock ${esc(c.ticker)} again`}.</p>` : "" : v.closeTxid ? lockForm(c, say(`This vault is ${v.status === "closed" ? "closed" : "closing"}. Lock ${isUSD(c.id) ? "the dollars in your wallet" : esc(c.ticker)} to open a new one`, "Open a new vault")) : `
    <div class="bar" role="img" aria-label="Yours ${esc(coin(v.userSats))}, ${exchLabel.toLowerCase()} ${esc(coin(v.exchSats))}" title="Who owns what now: the latest split you both signed">
      <i class="you" style="width:${youPct}%"></i><i class="buy" style="width:${buyPct}%"></i>
    </div>
    <div class="legend">
      <span style="--c:var(--pine)">Yours <b class="num">${esc(coin(v.userSats))}</b></span>
      <span style="--c:var(--slate)">${exchLabel} <b class="num">${esc(coin(v.exchSats))}</b></span>
    </div>`}
    ${clock ? `<div class="clock" aria-labelledby="clock-h">
      <div class="clock-head"><h3 id="clock-h">Exit clock</h3><span class="small">${head}</span></div>
      <div class="ticks ${v.clockReady ? "done" : ""}" role="progressbar" aria-valuemin="0" aria-valuemax="${v.clockTotal}" aria-valuenow="${v.clockDone}" aria-label="Exit clock">${ticks}</div>
      ${v.clockStarted ? "" : `<div class="clock-foot"><span>${foot}</span></div>`}
      <p class="hint" style="margin-top:6px">${sub}</p>${best}
    </div>` : ""}
    <div class="actions" id="vaultActions" ${v.closeTxid ? "hidden" : ""}>
      ${v.exitSent ? `<button class="btn ${v.clockReady ? "primary" : ""}" id="claim" ${canClaim ? "" : "disabled"}>${esc(say(c.claimLabel, v.clockReady ? `Take out my ${isUSD(c.id) ? "dollars" : c.ticker}` : c.claimLabel))}</button>
      ${rev ? `<button class="btn danger tt" id="cheat" data-confirm="Click again: you may lose your share" ${canClaim ? "" : "disabled"} title="Test tool: publish your copy of an older state that paid you more">Publish an older state yourself</button>` : ""}`
      : `<button class="btn primary" id="settle" ${v.status === "open" ? "" : "disabled"} title="You both sign, and your share goes back to your wallet">Settle</button>
      <button class="btn amber" id="exit" data-confirm="Click again to exit" ${v.status === "open" || S.who && (v.status === "agreeing" || moreComing(v)) ? "" : "disabled"} title="Get out without the exchange, after a waiting period">Request exit</button>`}
    </div>
    <p class="hint">${v.status === "agreeing" ? esc(v.waiting) + (v.exitSent ? "" : say(" If it stays like this, request an exit: your whole deposit comes back after the exit window.", " If it stays like this, request an exit.")) :
      v.status === "funding" && !tools ? `Confirms ${!isPublic(c) ? "in the next block" : c.signet ? "in about 10 minutes" : "in a few seconds"}.` :
      v.status === "funding" ? `${isPublic(c) ? "Waiting for the next block to confirm" : "Mine a block to confirm"} ${moreComing(v) ? "the exchange's deposit" : "your deposit"} before trading.` :
      v.status === "open" && tools ? `Settle brings ${isUSD(c.id) ? "these dollars to your own" : "your share back to your"} wallet. If the exchange doesn't answer, request an exit instead.` : ""} <button class="link" type="button" data-more>Vault details</button></p>
    ${capacityBlock(v, c)}`);
  // The rest, folded at the bottom of the page.
  keepTyping($("vaultInfo"), `
    <p class="small" style="margin:0">Locked <b class="num">${esc(coin(v.locked))}</b><span class="tt">. Your key and the exchange's must both sign to move these coins. The only exception is the exit window (${c.clockUnit === "seconds" ? durWords(v.clockTotal) : v.clockTotal + " blocks"} after an exit request confirms), which protects you if the exchange stops cooperating.</span></p>
    ${!tools ? (v.pq ? `<p class="hint">Quantum-resistant vault</p>` : v.hidden ? `<p class="hint">Hidden keys</p>` : "") : ""}
    ${v.pq && tools ? `<p class="hint">Quantum-resistant vault: each key is a book of one-time hash-based keys, and each signature uses a new one. You've used <b>${v.pq.used}</b> of ${v.pq.total.toLocaleString()}, the exchange <b>${v.pq.theirUsed}</b>. One more of yours is kept for an exit request.</p>` : ""}
    ${v.hidden && tools ? `<p class="hint">Hidden keys: the chain shows only a hash of each of this vault's scripts until coins move, and every output has new keys, yours and the exchange's. Payouts go to new addresses in your wallet.</p>` : ""}
    <h3 style="margin-top:16px">${say("States you've signed", "Signed so far")}</h3>
    <p class="hint tt" style="margin:0 0 6px">${c.evm ? "Each trade creates a new split that you and the exchange both sign. The highest number always wins." : "Each trade creates a new split that you sign before the order is sent. The highlighted row is the latest."}</p>
    <div class="hscroll"><table class="states"><thead><tr><th>#</th><th>What happened</th><th class="r">Yours</th><th class="r">${exchLabel}</th>${rev ? `<th class="tt">Revocation</th>` : ""}</tr></thead><tbody>${rows}</tbody></table></div>${revNote}
    ${tools || !(c.explorer && c.evm) ? "" : `<p class="small" style="margin:10px 0 0"><a href="${esc(addrLink(c, v.address.split(" ")[0]))}" target="_blank" rel="noopener">View the ${isSol(c) ? "vault" : "contract"}</a></p>`}
    <details class="tt" style="margin-top:14px"><summary>${isSol(c) ? "Show the program's rules" : c.evm ? "Show the contract's rules" : "Show the vault's scripts"}</summary>
      <p class="small muted" style="margin:10px 0 4px">${isSol(c) ? "Vault and program" : c.evm ? "Contract and vault" : "Vault address"}</p><pre class="mono">${esc(v.address)}</pre>${c.explorer && c.evm ? `<p class="small" style="margin:4px 0 0"><a href="${esc(addrLink(c, v.address.split(" ")[0]))}" target="_blank" rel="noopener">See the ${isSol(c) ? "vault" : "contract"} on the block explorer</a></p>` : ""}${scripts}
    </details>
    ${tools ? exposure(c, v) : ""}`);
  bindLock();
  const capBtn = $("capBtn");
  if (capBtn) capBtn.onclick =() => act({action: "capacity", sats: Math.round((parseFloat($("capAmt").value) || 0) * 1e8)});
  if ($("settle")) $("settle").onclick = () => act({action: "settle"});
  if ($("exit")) $("exit").onclick = confirmFirst(() => act({action: "exit", by: "user"}));
  if ($("claim")) $("claim").onclick = () => act({action: "claim"});
  if ($("cheat")) $("cheat").onclick = confirmFirst(() => act({action: "cheat"}));
}

function capacityBlock(v, c) {
  if (!c.dualFund || isUSD(c.id)) return "";
  const eth = c.evm;
  const info = tools && v.exchDeposit > 0 && !S.canBuy // (where Buy does this by itself, the card stays small)
    ? `<p class="hint" style="margin-top:10px">You put in <b>${esc(coin(v.userDeposit))}</b> and the exchange has locked <b>${esc(coin(v.exchDeposit))}</b> of buying capacity so far. You can buy up to <b>${esc(coin(v.exchSats))}</b> more.</p>` : "";
  if (v.status !== "open") return info;
  // The box stays while the vault is open, so you can ask again (to fix a
  // too-small amount, or to buy more). Only one request waits for a block at a time.
  const how = (S.canBuy ? `<b>Buy</b> does this for you. Do it here to have the coins ready for a limit order or a swap that buys ${esc(c.ticker)}. ` : "") + (eth
    ? `Ask the exchange to lock its own ${esc(c.ticker)} in your vault so you can buy from it. You can ask again later for more.`
    : `Ask the exchange to add its own ${esc(c.ticker)} to your vault so you can buy from it. You both sign one transaction that moves the vault and the exchange's coins into a bigger vault. You can ask again later for more.`);
  const wait = v.fundPending
    ? !tools ? `<p class="hint" style="margin:8px 0 0;color:var(--ink)">The last one is waiting for a block.</p>` : `<p class="hint" style="margin:8px 0 0;color:var(--ink)">The exchange's last deposit is waiting for a block. ${isPublic(c) ? "Once the next block comes" : "Mine one, and once it's in"}, the capacity is added and you can ask for more.</p>` : "";
  // Folded until you open it (or have used it): most first trades don't need it.
  const open = capOpen ?? (!S.canBuy && (v.exchDeposit > 0 || v.fundPending));
  return info + `<details class="capbox" id="capBox" ${open ? "open" : ""}>
      <summary>${!tools ? "Buying capacity" : S.canBuy ? "Add the exchange's coins yourself" : v.exchDeposit > 0 || v.fundPending ? "Add more buying capacity" : "Buy more than you sell"}</summary>
      <p class="hint" style="margin:6px 0 8px">${say(how + ` Up to 5 ${esc(c.ticker)} per request. Fee: 0.2% of the amount, taken from your share.`, "Fee 0.2%")}</p>
      <div class="field"><input id="capAmt" type="number" min="0.001" max="5" step="0.5" value="${esc(c.defaultLock)}" inputmode="decimal" aria-label="Buying capacity in ${esc(c.ticker)}">
      <button class="btn" id="capBtn" ${v.fundPending ? "disabled" : ""}>${say(`Ask the exchange to lock ${esc(c.ticker)}`, "Add")}</button></div>${wait}
    </details>`;
}
// Whether you opened or closed the buying-capacity box (null: not touched yet).
let capOpen = null, lockOptOpen = false;
document.addEventListener("toggle", e => { if (e.target.id === "capBox") capOpen = e.target.open; if (e.target.id === "lockOpt") lockOptOpen = e.target.open; }, true);

// exposure: which of your public keys can be seen on this chain right now,
// and what would be at stake if its signatures could ever be forged.
let exposeOpen = false;
document.addEventListener("toggle", e => { if (e.target.id === "exposeBox") exposeOpen = e.target.open; }, true);
function exposure(c, v) {
  const live = !!v && v.status !== "closed"; // coins still in the vault, or on their way out
  const hasCoins = S.walletSats + S.walletPending > 0;
  const items = [];
  const item = (what, badge, cls, why) => items.push(`<li><b>${what}</b><span class="ex ${cls}">${badge}</span><span class="why">${why}</span></li>`);
  const pq = c.evm && !!v && !!v.pq;
  if (isSol(c)) {
    item("Your wallet address", "Key visible", S.walletSats > 0 ? "seen" : "", "On Solana an address is a public key, not a hash of one, so anyone who sees the address sees the key.");
    item("Your vault", live ? "Guarded by signatures" : "Empty", live ? "seen" : "", live
      ? "The program holds the coins and pays out only with signatures from your key and the exchange's, or by its own rules after the exit window."
      : "No coins are in a vault on this chain right now.");
  } else if (c.evm) {
    const shown = S.keyShown === true || !!v;
    item("Your wallet address", shown ? "Key visible" : "Key hidden", shown ? "seen" : "hid", shown
      ? "Your address has sent a transaction, and every transaction shows the public key behind it."
      : "An address is a hash of your public key. The key only appears once the address sends a transaction (locking coins sends one).");
    if (pq) item("Your vault", live ? "Hash-based keys" : "Empty", live ? "hid" : "", live
      ? "The quantum-resistant contract holds the coins. On the chain are only the 32-byte keys of each side's book of one-time keys. A signature sent to the chain (a settlement, an exit request or a state during an exit) shows one one-time key, which is never used again. Forging a signature would mean breaking keccak256, not ECDSA."
      : "No coins are in a vault on this chain right now.");
    else item("Your vault", live ? "Guarded by signatures" : "Empty", live ? "seen" : "", live
      ? "The contract holds the coins and pays out only with signatures from your key and the exchange's, or by its own rules after the exit window."
      : "No coins are in a vault on this chain right now.");
  } else if (S.hiddenReady) {
    // The separate wallet: a new SegWit address for every use (nodes/addresses.go).
    const tap = S.taprootSats || 0;
    if (tap > 0) item("Your wallet's first address", "Key visible", "seen", `${esc(coin(tap))} sit at the Taproot address this wallet started with. A Taproot address holds a public key, not a hash of one. Locking or spending them moves them behind a hash.`);
    item(tap > 0 ? "Your other wallet addresses" : "Your wallet addresses", "Key hidden", "hid", "The wallet uses a new address each time it receives coins or gets change. Such an address is a hash of its key: the key appears only when coins are spent from it, and the wallet spends every coin at that address together, so none stays behind.");
    if (v && v.hidden) item("Your vault", live ? "Hash only" : "Empty", live ? "hid" : "", live
      ? "The vault's address is a hash of its script. Its keys appear only when its coins move (an exit request, a settlement, or the exchange adding coins), and each next output has new keys. While a transaction that spends an output waits for a block, that output's keys are visible."
      : "No coins are in a vault on this chain right now.");
    else item("Your vault", live ? "Key visible" : "Empty", live ? "seen" : "", live
      ? "The vault's address is a Taproot key. It's on the chain for as long as the coins are in it (and so is the exit output's, during an exit). Lock with Hidden keys to keep keys off the chain."
      : "No coins are in a vault on this chain right now.");
    if (v && v.revocation) item("Revocation secrets", "Hash locks", "hid", "The secrets rely on SHA-256, not on signatures, and the known quantum attacks only weaken hash functions. Using one still needs a signature, though.");
  } else {
    item("Your wallet address", "Key visible", hasCoins ? "seen" : "", `A Taproot address holds a public key, not a hash of one, so anyone who sees the address sees the key. ${hasCoins ? "Your wallet's coins sit behind it." : "No coins there right now."}`);
    item("Your vault", live ? "Key visible" : "Empty", live ? "seen" : "", live
      ? "The vault's address is a Taproot key too. It's on the chain for as long as the coins are in it (and so is the exit output's, during an exit)."
      : "No coins are in a vault on this chain right now.");
    if (v && v.revocation) item("Revocation secrets", "Hash locks", "hid", "The secrets rely on SHA-256, not on signatures, and the known quantum attacks only weaken hash functions. Using one still needs a signature, though.");
  }
  const stake = pq
    ? "Someone who could forge ordinary signatures (ECDSA) still couldn't sign states, settlements or exit requests for this vault. They could move coins out of your wallet address, and the vault pays out to that address, so your coins would be at risk once they leave the vault. The one-time keys are this program's own build, not a certified implementation, and nobody has audited it."
    : isSol(c)
    ? "Someone who could forge these signatures (Ed25519) could sign states and settlements as you and as the exchange, choose how the vault is split between your address and the exchange's, and then move coins out of your address. There is no quantum-resistant vault for Solana here."
    : c.evm
    ? `Someone who could forge these signatures (ECDSA) could sign states and settlements as you and as the exchange, choose how the vault is split between your address and the exchange's, and then move coins out of your address. A contract can check other kinds of signatures, such as hash-based ones, which would keep a vault's rules working even then. ${S.pqReady ? "Tick <b>Quantum-resistant vault</b> when you lock to use one." : "This one doesn't."}`
    : v && v.hidden
    ? "Someone who could work out a private key from a public key would only have the time a key is visible: from when a transaction spending that output is sent until it's in a block. A settlement or an exit shows the keys of the output it spends, so for those minutes they could try to replace it. The exchange knows your vault's public keys (it checks your signatures); someone who got its records and could break one key could work out your other keys for this vault. Bitcoin and Litecoin have no quantum-resistant signatures yet. Proposals exist for Bitcoin, but none is in use."
    : "Someone who could work out a private key from a public key could spend your wallet's coins, and the whole vault straight through Taproot's key path, without your signature or the exchange's. The exit window and the revocation secrets wouldn't stop that. Older address types show only a hash of the key until coins move, which leaves a much shorter window" + (S.hiddenReady ? " (tick <b>Hidden keys</b> when you lock to use them)" : "") + ". Bitcoin and Litecoin have no quantum-resistant signatures yet. Proposals exist for Bitcoin, but none is in use.";
  return `<details class="expose" id="exposeBox" ${exposeOpen ? "open" : ""}>
    <summary>What's exposed on the chain</summary>
    <p class="hint" style="margin:8px 0 12px">Coins on ${esc(c.name)} are guarded by signatures. This shows which of your public keys can be seen on the chain right now, and what would be at stake if those signatures could ever be forged. No one has shown that being done.</p>
    <ul>${items.join("")}</ul>
    <p class="small" style="margin:12px 0 0"><b>If they could be forged:</b> ${stake}</p>
  </details>`;
}
// getting started and test tools
$("vaultPanel").addEventListener("click", e => { if (e.target.closest("[data-more]")) { $("vaultMore").open = true; $("vaultMore").scrollIntoView({behavior: "smooth", block: "start"}); } });
$("wt").onchange = e => act({action: "watchtower", on: e.target.checked});
