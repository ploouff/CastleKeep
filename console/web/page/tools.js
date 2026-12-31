// Trade: things to try with the test tools, and what makes the exchange misbehave.

function recipes(c) {
  if (isUSD(c.id)) {
    const next = isPublic(c) ? "wait for the next block" : "mine a block";
    return [
      ["In and out", `Move in $100 and ${next}. Move some of it out again: that's one new state you both sign, so it needs no block. Settle, and the rest goes to your own wallet.`],
      ["Buy a coin with it", "On a coin's tab, choose Buy and pay with your vault. Your dollar vault and the coin's vault each get a new state, and none of your cash on the exchange is used."],
      ["The exchange disappears", `Move in $100, set the exchange to offline and request an exit. After the exit window, press "${c.claimLabel}": the dollars are in your own wallet. Your cash on the exchange has no such way out.`]
    ];
  }
  if (c.public) {
    const t = c.ticker;
    return [
      [`Get test ${t}`, `Copy your address (on the Wallet page), get free test ${t} from a faucet for this network, and send them there. Send some to the exchange's address too (on its admin page): it needs them to put the ${isSol(c) ? "program" : "contract"} on this network, and to lock ${t} when you buy.`],
      ["A normal trade", `Lock ${c.defaultLock} ${t} and wait a few seconds for the next block. Sell ${c.defaultOrder}, then settle. Your coins come back in the next block.`],
      ["Buy into the vault", `Ask the exchange to lock some ${t} in your vault, wait a block, add test cash, then buy. You can ask again later for more.`],
      ["The exchange disappears", "Set the exchange to offline and request an exit. Once the exit window is over (shown on the clock), press the pay-out button. Your watchtower and the exchange's keep running, and everything is saved if you close the programs."],
      ["See it on the network", "Every transaction is public: the link under your address opens it on the network's block explorer."]
    ];
  }
  if (c.signet) return [
    ["Get signet coins", "Copy your signet address (on the Wallet page), get coins from a public signet faucet, and press \"Check for coins sent to your address\". Send some to the exchange's address too (on its admin page) if you want to buy."],
    ["A normal trade", "Lock 0.002 and wait for the next block (about 10 minutes). Sell 0.001, then settle. Your coins come back in the next block."],
    ["Buy into the vault", "Once the exchange's wallet has coins, ask it to lock some in your vault, wait a block, add test cash, then buy."],
    ["The exchange disappears", "Set the exchange to offline and request an exit. The exit window is 144 blocks, about one day on signet, before you can claim alone. Your watchtower and the exchange's keep running, and everything is saved if you close the programs."]
  ];
  const day = (c.mineButtons.find(b => /day/i.test(b.label)) || {}).label || "the 1-day button";
  const t = c.ticker;
  const eth = c.evm;
  return [
    ["A normal trade", `Lock 1 ${t}, mine a block, sell 0.6 ${t}, then settle and mine a block. Your unsold ${t} returns with no waiting.`],
    ["The exchange disappears", `Lock and confirm, set the exchange to offline, request an exit, mine a block. Try "${c.claimLabel}" (refused), press "${day}", mine a block, then try again.`],
    ["Try to undo a sale", `Sell 0.6, raise the price, request an exit and mine a block. The exchange ${eth ? "submits" : "publishes"} the sale you already signed.`],
    eth
      ? ["A malicious exchange", `Sell 0.5, buy 0.5 back, set the exchange to malicious, request an exit and mine twice. It submits your old state, then your watchtower replaces it with the newer one. Turn the watchtower off (under Vault details) to see what happens without it.`]
      : ["A malicious exchange", `Sell 0.5, buy 0.5 back, set the exchange to malicious, request an exit and mine twice. It publishes your older state, and your watchtower uses that state's revocation secret to take the exchange's share (a penalty sweep). Mine once more: you get the whole vault. Turn the watchtower off (under Vault details) to see the exchange keep its share instead.`],
    ["Attempted theft", `With a vault open, press "Have the exchange try to steal". It's refused because your signature is missing.`],
    ...(eth ? [] : [["Cheat as the user", `Sell 0.6, request an exit, and before mining press "Publish an older state yourself". It publishes the state from before your sale. Mine a block: the exchange's watchtower uses your revocation secret to take your share. Try it with the exchange offline to see the old state stand.`]]),
    ["Swap coins", eth
      ? `Open a vault on Bitcoin too. Here, lock 1 ${t}, ask the exchange to lock 1 ${t}, and mine a block. On the Bitcoin tab, swap 0.04 BTC into ${t}: both vaults get a new state, and the Home page shows the result.`
      : `Lock 1 ${t} here. On Ethereum, lock 1 ETH, ask the exchange to lock 1 ETH and mine a block. Back here, swap 0.04 ${t} into ETH. Once the exchange has locked some ${t} here too, you can also swap other coins into new ${t}.`]
  ].concat(c.dualFund ? [["Buy new " + t, `Lock 1 ${t} and mine a block. Ask the exchange to lock 1 ${t}, mine a block, add enough test cash, then buy 0.8 ${t}. Settle and mine: your wallet gets about 1.8 ${t}.`]] : []);
}
$("setPrice").onclick = () => { const v = priceFrom("priceInput"); if (v > 0) act({action: "price", price: v}); };
$("priceInput").onkeydown = e => { if (e.key === "Enter") $("setPrice").click(); };
$("steal").onclick = () => act({action: "steal"});
document.querySelectorAll("#modes button").forEach(b => b.onclick = () => act({action: "mode", mode: b.dataset.mode}));
