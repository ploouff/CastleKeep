// Home: getting started, and the bar with your coins and cash.

// The words a newcomer meets on this page, in plain language.
function glossary(c) {
  const t = c.ticker, rev = !c.evm;
  return [
    ["Vault", "Coins locked so that moving them needs two signatures: yours and the exchange's. Neither of you can take them alone."],
    ["State", "A signed note of who owns what inside the vault. Every trade makes a new one that you both sign; the newest one counts."],
    ["Settle", "Closing the vault together with the exchange. Your share comes straight back to your wallet."],
    ["Exit and exit window", "What you do if the exchange stops answering. After you request an exit there's a waiting period, the exit window, shown on the exit clock. During it the exchange can only answer with a state you both signed; after it, you can take your coins on your own."],
    ["Watchtower", rev
      ? "A helper that watches the chain for you. If the exchange publishes an old state, it uses that state's revocation secret to take the exchange's share. It runs inside your wallet, and can also run as its own program so it keeps watching while your wallet is closed."
      : "A helper that watches the vault for you during an exit and submits your newest state if an older one shows up."],
    rev ? ["Revocation secret", "When a newer state is signed, the exchange hands you a secret for the one it replaces. If it ever publishes that old state, the secret lets you take its share. You hand it yours too, so neither side can go back to an old state."] : null,
    S.fee || S.feeBook ? ["Fee", `What the exchange keeps of a trade: ${rateText(S.fee)} when you buy, sell or swap at its price, and ${rateText(S.feeBook)} on orders in the order book. You see it in dollars before you press the button. Moving dollars in or out of your vault is free. The network's own fees are separate and don't go to the exchange.`] : null,
    c.dualFund ? ["Buying capacity", `${t} the exchange locks into your vault, so you can buy more than you put in. It costs a 0.2% fee.${S.canBuy ? " Buy asks for it by itself when it's needed." : ""}`] : null,
    manyEx() ? ["Several exchanges", "Your coins stay in one wallet. At each exchange you have a separate vault, cash and orders, and your wallet compares their prices. If one stops answering, the others go on, and you can still take your coins out of the vault you had with it."] : null,
    ["Block", isPublic(c)
      ? "Transactions count once they're in a block. On this public test network blocks come by themselves."
      : "Transactions count once they're in a block. On these private test chains you make blocks yourself with the Mine buttons at the top."],
    ["Test coins and faucets", "Coins with no value, only for testing. A faucet is a website that gives them away."],
    ["Cash on the exchange", "Pretend dollars for testing. The exchange holds them like any normal account; only the coins are in your vault."],
    ["Test tools", "A switch in Settings. It shows buttons that make the exchange go offline or cheat, change the price, and more, so you can see how the vault protects you."]
  ].filter(Boolean);
}

// The five steps of a first try, each ticked off from what the page shows.
function startSteps() {
  const c = S.chain, v = S.vault, t = c.ticker, pub = isPublic(c);
  const closedV = !!v && (v.status === "closed" || v.status === "closing");
  const mine1 = !pub && c.mineButtons.length ? c.mineButtons[0] : null;
  // The usual amount, or a round amount that leaves room for the fee.
  const def = parseFloat(c.defaultLock) || 0, spare = lockable() / 1e8;
  let amt = spare >= def ? def : Math.floor(spare * 100) / 100;
  if (amt <= 0 && spare > 0) amt = Math.floor(spare * 1e4) / 1e4;
  const lockBtn = amt > 0 ? ["lock:" + amt, `Lock ${amt} ${t}`]
    : S.walletPending > 0 && mine1 ? ["mine", mine1.label] : ["show:lockBox", "Go to your vault"];
  const sv = S.starter, starter = pub && !!sv && !sv.got && !sv.note;
  return [
    starter ? {done: S.walletSats + S.walletPending > 0 || !!v, title: `Get some ${say("test ")}${t}`,
     text: say(`This server gives each new wallet ${coin(sv.sats)} to start with. Press the button to get yours. They have no value.`, `A new wallet gets ${coin(sv.sats)} to start with.`),
     btn: ["starter", "Get starter coins"]} :
    {done: S.walletSats + S.walletPending > 0 || !!v, title: `Get some ${say("test ")}${t}`,
     text: !tools ? (pub ? (S.canBuy ? `Buy some with your dollars on Trade, or get free ${t} from a faucet.` : `Copy your ${c.name} address from the Wallet page and get free ${t} from a faucet.`) : "They're free.")
       : !pub ? "Free coins on this private test chain. They have no value."
       : c.signet ? `Copy your signet address from the Wallet page, get free coins from a signet faucet (search "signet faucet"), then press the button. They have no value.`
       : `Copy your ${c.name} address from the Wallet page, get free test ${t} from a faucet for this network, then press the button. They have no value.`,
     btn: pub ? ["faucet", "Check for coins"] : ["faucet", `Get 1 test ${t}`], link: pub ? ["wallet", "Open Wallet"] : null},
    {done: !!v, title: `Lock ${t} in a vault`,
     text: say("Moving it then needs your key and the exchange's, so neither of you can take it alone. You can always get it back, even without the exchange.", "Nobody can take it without your signature, and you can always get it back.")
       + (S.walletSats === 0 && S.walletPending > 0 ? " Your coins are on their way: they need a block first." : ""),
     btn: lockBtn},
    {done: !!v && !["funding", "agreeing"].includes(v.status), title: say("Wait for the deposit to confirm", "Wait for a block"),
     text: v && v.status === "agreeing" ? esc(v.waiting) : !tools ? (pub ? `Your deposit confirms in the next block${c.signet ? ", in about 10 minutes" : ", in a few seconds"}.` : "Your deposit confirms in the next block.") : pub ? `It counts once it's in a block: ${blockWait(c)}.` : "On a private test chain you make the next block yourself.",
     btn: mine1 ? ["mine", mine1.label] : null},
    {done: !!v && ((v.states || []).length > 1 || closedV || ["exit_pending", "exit_window", "ready"].includes(v.status)), title: "Make a trade",
     text: !tools ? `Sell some ${t} for dollars.` : `Sell some ${t} for test dollars on the Trade page. ` + (c.evm
       ? "You and the exchange both sign the new split, and a newer one always replaces an older one."
       : "You sign the new split before the order goes out, so a filled trade can't be undone."),
     btn: ["show:orderBox", "Go to Trade"]},
    exitStep(v, c, pub, mine1) || {done: closedV, title: "Get your coins back",
     text: !tools ? "Settle, and your share goes back to your wallet." : `Settle with the exchange: you both sign and your share comes back ${pub ? "in the next block" : "once you mine a block"}. If the exchange ever stops answering, request an exit instead: after the exit window you take your coins without it.`,
     btn: ["show:vaultActions", "Go to your vault"]}
  ];
}

// The last step while an exit is under way: what happens next, and the button for it.
function exitStep(v, c, pub, mine1) {
  if (!v) return null;
  const t = "Get your coins back";
  switch (v.status) {
  case "exit_pending":
    return {done: false, title: t, text: `Your exit request is on its way: it starts the exit clock once it's in a block${pub ? "" : " (mine one)"}.`,
      btn: mine1 ? ["mine", mine1.label] : ["show:vaultActions", "Go to your vault"]};
  case "exit_window":
    return {done: false, title: t, text: `The exit window is running (see the exit clock). During it the exchange can only answer with a state you both signed. When it's over, press "${c.claimLabel}".`
      + (pub ? "" : ` On this private chain you can move time forward with the buttons at the top.`),
      btn: ["show:vaultActions", "Go to your vault"]};
  case "ready":
    return {done: false, title: t, text: `The exit window is over: "${c.claimLabel}" takes your coins without the exchange.`,
      btn: ["claim", c.claimLabel]};
  }
  return null;
}

function renderStart() {
  const usdOpen = isUSD(S.chain.id); // the guide is about a coin
  // (without explanations: just how to get the first coins, while there are none)
  const off = startHidden || usdOpen || !tools && !(A && !S.vault && !(S.walletSats + S.walletPending > 0) && !A.holdings.some(h => h.walletSats + h.vaultSats > 0));
  $("start").hidden = off;
  $("startShow").hidden = !startHidden || usdOpen;
  if (off) return;
  const steps = startSteps(), now = steps.findIndex(s => !s.done);
  $("steps").hidden = !tools;
  // A row of the five steps, and under it what to do in the current one.
  setHTML("steps", steps.map((s, i) => `<li class="${s.done ? "done" : i === now ? "now" : ""}"${i === now ? ` aria-current="step"` : ""}>
    <h3><span class="n">${s.done ? "✓" : i + 1}</span>${esc(s.title)}</h3></li>`).join(""));
  const st = steps[now];
  setHTML("stepNow", !st ? "" : `<p>${tools ? `<b>Step ${now + 1}: ${esc(st.title)}.</b> ${esc(st.text)}` : `<b>${esc(st.title)}</b>`}</p>
    ${st.btn ? `<button class="btn ${st.btn[0].startsWith("show:") ? "" : "primary"}" data-step="${esc(st.btn[0])}">${esc(st.btn[1])}</button>` : ""}${st.link ? `<a class="btn" href="#/${esc(st.link[0])}">${esc(st.link[1])}</a>` : ""}`);
  const done = now < 0;
  // All five done: the steps fold away, leaving the next idea.
  $("steps").hidden = done || !tools; $("stepNow").hidden = done; $("startIntro").hidden = done;
  if (done && !tools) { $("start").hidden = true; return; } // nothing left to show
  $("startDone").hidden = !done;
  if (done) {
    setHTML("startDone", `That's the whole cycle: coins in, a trade, coins out. Next, see what happens when the exchange misbehaves:
      try the recipes on the <a href="#/trade">Trade page</a>, under <b>Things to try with the test tools</b>.
      To go round again, lock some more ${esc(S.chain.ticker)}.`);
  }
}
$("start").addEventListener("click", e => {
  const b = e.target.closest("[data-step]");
  if (!b) return;
  const [what, arg] = b.dataset.step.split(":");
  if (what === "show") return showMe(arg);
  if (what === "faucet") return act({action: "faucet"});
  if (what === "starter") return act({action: "starter"});
  if (what === "lock") return act({action: "lock", sats: Math.round(parseFloat(arg) * 1e8), pq: lockPQ && !!S.pqReady, hidden: lockHidden && !!S.hiddenReady});
  if (what === "mine") { const m = S.chain.mineButtons[0]; return act({action: "mine", n: m.n || 0, secs: m.secs || 0}); }
  if (what === "claim") return act({action: "claim"});
});
$("startHide").onclick = () => { startHidden = true; remember("ck-start-hidden", true); renderStart(); };
$("startShowBtn").onclick = () => { startHidden = false; remember("ck-start-hidden", false); renderStart(); };

// The account bar: every coin, the shared cash and the total, on every tab.
// Pick a coin to go to its tab. On a narrow screen only the totals show,
// with a button for the coins.
let acctOpen = false;
function renderAccount() {
  if (!A) return;
  $("topCash").textContent = $("walCash").textContent = usd(A.cashCents / 100); // the wallet button in the corner
  const dollars = A.holdings.filter(h => isUSD(h.chain) && h.ready);
  const cells = A.holdings.filter(h => !isUSD(h.chain) || h === dollars[0]).map(h => {
    const here = h.chain === cur || isUSD(h.chain) && isUSD(cur) ? ` aria-current="true"` : "";
    if (isUSD(h.chain)) { // one for all of them, whatever network they're on
      let inV = 0, inW = 0, vaults = 0;
      const where = dollars.map(d => {
        const v = d.vaultSats + (d.elseSats || 0), on = dollars.length > 1 ? " on " + (chainOf(d.chain).net || d.name) : "";
        inV += v; inW += d.walletSats; vaults += (d.vaultSats > 0) + (d.elseSats > 0);
        return [v > 0 ? `${coinOf(v, "USD")} in ${d.elseSats && d.vaultSats ? "vaults" : "a vault"}${on}` : "", d.walletSats > 0 ? `${coinOf(d.walletSats, "USD")} in your wallet${on}` : ""];
      }).flat().filter(Boolean);
      return `<button class="cell" data-goto="usd"${here} title="Dollars you control${where.length ? ": " + esc(where.join(", ")) : ""}. Go to Dollars.">
      <div class="k">${coinIcon(h.chain, 14)} Dollars</div><div class="v">${esc(coinOf(inV + inW, "USD"))}</div>
      <div class="d">${inV > 0 && inW > 0 ? "vault and wallet" : inV > 0 ? `in your vault${vaults > 1 ? "s" : ""}` : inW > 0 ? "in your wallet" : "none yet"}</div></button>`;
    }
    if (!h.ready) return `<button class="cell" data-goto="${esc(h.chain)}"${here} title="Go to ${esc(h.name)}"><div class="k">${coinIcon(h.chain, 14)} ${esc(h.name)}</div><div class="v muted">–</div><div class="d">starting or not installed</div></button>`;
    const away = h.elseSats || 0, total = h.walletSats + h.vaultSats + away;
    const where = h.vaultSats + away > 0 ? ` · ${esc(coinOf(h.vaultSats + away, "", 4))}in ${h.vaultSats && away ? "vaults" : "vault"}` : "";
    const ch = change(h.chain, h.price);
    return `<button class="cell" data-goto="${esc(h.chain)}"${here} title="${esc(h.name)} at ${money(h.price)}${ch ? ` (${ch.words})` : ""}: ${esc(coinOf(h.walletSats, h.ticker, 8))} in your wallet, ${esc(coinOf(h.vaultSats, h.ticker, 8))} yours in the vault${esc(atEx())}${away ? `, ${esc(coinOf(away, h.ticker, 8))} in vaults at other exchanges` : ""}. Go to ${esc(h.name)}.">
      <div class="k">${coinIcon(h.chain, 14)} ${esc(h.name)}</div><div class="v">${esc(coinOf(total, h.ticker, 4))}</div>
      <div class="d">${h.price > 0 ? usd(h.valueCents / 100) : "no price yet"}${ch ? ch.html : ""}${where}</div></button>`;
  }).join("");
  const html = `<div class="coins">${cells}</div>
    <div class="sums">
      <div class="cell total"><div class="k">${say("Total (test dollars)", "Total")}</div><div class="v">${A.holdings.some(h => h.ready && h.price <= 0) ? "–" : usd(A.totalCents / 100)}</div><div class="d">${say("coins at today's prices, plus your cash", "coins and cash")}</div></div>
      <button class="btn more" id="acctMore" aria-expanded="${acctOpen}">${acctOpen ? "Hide coins" : "Show coins"}</button>
    </div>`;
  // What's at the other exchanges, in the total above.
  const others = (A.elsewhere || []).map(o => {
    const vs = Object.entries(o.vaults || {}).filter(([, s]) => s > 0).map(([id, s]) => coinOf(s, (A.holdings.find(h => h.chain === id) || {ticker: id.toUpperCase()}).ticker, 4));
    if (!o.cashCents && !vs.length) return "";
    return `<span>At <b>${esc(o.name)}</b>: ${usd(o.cashCents / 100)}${vs.length ? ` and ${esc(vs.join(", "))} in ${vs.length === 1 ? "a vault" : "vaults"}` : ""}${o.down ? " (not answering just now)" : ""}
      <button class="link" type="button" data-expick="${esc(o.key)}">Show ${esc(o.name)}</button></span>`;
  }).join("");
  $("elsewhere").hidden = !others;
  setHTML("elsewhere", others);
  const el = $("acct");
  el.classList.toggle("open", acctOpen);
  if (el.dataset.h === html) return;
  el.innerHTML = html; el.dataset.h = html;
  $("acctMore").onclick = () => { acctOpen = !acctOpen; renderAccount(); };
  if (S && S.ready && !busy) renderSwap();
}
$("acct").addEventListener("click", e => {
  const b = e.target.closest("[data-goto]");
  if (b) { goChain(b.dataset.goto === "usd" ? isUSD(cur) ? cur : usdFirst() : b.dataset.goto); goPage(isUSD(b.dataset.goto) ? "trade" : "wallet"); }
});
