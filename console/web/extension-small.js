// Castlekeep browser extension (test networks only): the small window under
// the toolbar button. It only shows the wallet and asks it for things: the
// wallet runs in the full page if that's open, else in a hidden page of the
// extension (extension-keeper.js), because this window closes at every click
// beside it. Setting a wallet up, exits, limit orders and settings are on the
// full page.
(() => {
  "use strict";
  const X = window.castlekeepExtension, W = X.which();
/*part shared/base.js*/
/*part shared/money.js*/
/*part shared/logos.js*/
/*part shared/paylink.js*/
  const main = $("main");
  const sleep = ms => new Promise(r => setTimeout(r, ms));

/*part small/numbers.js*/
/*part small/wallet.js*/
/*part small/reach.js*/
/*part small/frame.js*/
/*part small/charts.js*/
/*part small/views.js*/
/*part small/trade.js*/
/*part small/clicks.js*/
/*part small/fresh.js*/

  // ------------------------------------------------------------- start
  // On a low screen the browser makes the window lower than the page.
  setTimeout(() => { if (innerHeight > 300 && innerHeight < 600) document.body.style.height = innerHeight + "px"; }, 400);
  (async () => {
    if (!X.server || !W.key) { stage(); return; }
    if (!(await X.allowed())) { host = {state: "failed", text: `Your browser doesn't let the extension talk to ${X.host} any more.`}; stage(); return; }
    try {
      const k = JSON.parse(localStorage.getItem(X.last) || "null");
      if (k && k.key === W.key) { ({acct, chains, mkt} = k); exs = k.exs; old = true; }
    } catch (e) {}
    stage();
    await beat();
    setInterval(beat, 2000);
    version().catch(() => {});
  })();
})();
