// Trade: what happened on the coin's chain, and its transactions.

function renderLog() {
  let events = S.events || []; // none yet: null
  if (!tools) { // only what happened: no blocks, no signatures, nothing twice
    events = events.filter(e => /^(bad|warn)$/.test(e.kind) || !/^(Mined |Moved the |Order filled|Penalty watch)/.test(e.title) && (e.kind !== "sign" || /^State #/.test(e.title)));
    events = events.filter((e, i) => ![events[i - 1], events[i + 1]].some((o, j) => o && o.kind !== "bad" && o.title !== e.title && o.height === e.height && brief(o.title).startsWith(brief(e.title)) && (brief(o.title) !== brief(e.title) || j === 1)));
  }
  const log = $("log"), key = [exs.key, S.chain.id, newestEvent(S), events.length ? events[0].time : "", tools].join(":");
  if (log.dataset.key === key) return;
  log.dataset.key = key;
  log.innerHTML = !events.length ? `<li><div class="d">${say("Nothing yet since this wallet was opened.", "Nothing yet.")}</div></li>` : events.slice().reverse().map(e => `
    <li class="${esc(e.kind)}"><div class="t">${esc(/^(bad|warn)$/.test(e.kind) ? e.title : brief(e.title))}</div>
    ${e.detail && (tools || /^(bad|warn)$/.test(e.kind)) ? `<div class="d">${esc(e.detail)}</div>` : ""}
    <div class="m"><span>Block ${e.height}, ${esc(e.time)}</span>
    ${e.txid ? `<button class="link tt" data-tx="${esc(e.txid)}">Inspect transaction</button>` : ""}</div></li>`).join("");
}

function renderTxs() {
  const txs = S.txs || [];
  if (!txs.find(x => x.txid === selectedTx)) selectedTx = txs.length ? txs[0].txid : null;
  const label = st => st === "mempool" ? "waiting" : st;
  $("txlist").innerHTML = txs.map(t => `<li><button data-tx="${esc(t.txid)}" aria-current="${t.txid === selectedTx}">
    <span>${esc(t.label)}</span><span class="chip ${t.status}">${label(t.status)}</span></button></li>`).join("");
  const t = txs.find(x => x.txid === selectedTx);
  if (!t) { $("inspector").innerHTML = `<p class="muted small">No transactions yet.</p>`; return; }
  const refText = ref => { const i = ref.lastIndexOf(":"); return i > 0 ? shortId(ref.slice(0, i)) + ref.slice(i) : shortId(ref); };
  const ioRows = list => (list || []).map(io => `<tr><td>${esc(io.label)}<div class="mono muted">${esc(refText(io.ref || ""))}</div></td><td class="r num">${io.sats ? esc(coin(io.sats)) : ""}</td></tr>`).join("");
  const eth = S.chain.evm;
  const statusText = t.status === "mempool" ? "Waiting for a block" : t.status === "confirmed" ? "Confirmed in block " + t.height : eth ? "Refused" : "Rejected by the node";
  $("inspector").innerHTML = `
    <h3>${esc(t.label)}</h3>
    <span class="chip ${t.status}">${statusText}</span>
    ${t.error ? `<div class="err">${esc(t.error)}</div>` : ""}
    <dl><dt>${eth ? "Transaction" : "Transaction ID"}</dt><dd class="mono">${esc(t.txid.startsWith("not-sent") ? "Never sent: the simulation was refused" : t.txid)}</dd>
    <dt>${isSol(S.chain) ? "Program step" : eth ? "Contract call" : "Unlocked by"}</dt><dd>${esc(t.path)}</dd></dl>
    ${t.script ? `<p class="small muted" style="margin:12px 0 4px">${eth ? "Rules checked" : "Script used"}</p><pre class="mono" style="background:var(--card);border:1px solid var(--rule-soft);border-radius:6px;padding:8px;white-space:pre-wrap;margin:0">${esc(t.script)}</pre>` : ""}
    ${t.inputs && t.inputs.length ? `<p class="small muted" style="margin:14px 0 2px">${eth ? "From" : "Spends"}</p><table class="io">${ioRows(t.inputs)}</table>` : ""}
    ${t.outputs && t.outputs.length ? `<p class="small muted" style="margin:14px 0 2px">${eth ? "Pays" : "Creates"}</p><table class="io">${ioRows(t.outputs)}</table>` : ""}`;
}
document.addEventListener("click", e => {
  const t = e.target.closest("[data-tx]");
  if (!t) return;
  selectedTx = t.dataset.tx; renderTxs();
  if (t.classList.contains("link")) { goPage("trade", "deal"); $("actBox").open = true; document.querySelector(".insp").scrollIntoView({behavior: "smooth", block: "start"}); }
});
