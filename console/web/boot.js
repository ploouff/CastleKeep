// Castlekeep browser wallet (test networks only). go run . web adds this to
// the usual wallet page. It loads the wallet program, built to run in the
// browser (castlekeep.wasm), into the page, asks which wallet to open, and
// sends the page's /api/... calls to that wallet instead of to a program on
// the computer. The wallet's keys are made and kept in this browser's own
// storage; they are never sent to the server. In the browser extension
// (web/extension.js) this file and the wallet are on the computer already, and
// the server is the one picked there.
// Its pieces are in web/start (web.go puts them in).
(() => {
  "use strict";
/*part shared/base.js*/
/*part shared/paylink.js*/

  window.castlekeepBrowser = true;
  const EXT = window.castlekeepExtension || null;
  const SERVER = EXT ? EXT.server : location.origin, HOST = EXT ? EXT.host : location.host;
  const AT = EXT ? "@" + HOST : ""; // the extension keeps each server's apart
  const LAST = "ck-wallet" + AT; // the wallet opened last in this browser (without an account)
  const ACCT = "ck-account" + AT; // the account signed in on this browser (wallet/accounts.go)
  const OUT = "ck-signed-out"; // why the page was stopped: another device signed in
  const realFetch = window.fetch.bind(window);
  let started, dead = false;
  const ready = new Promise(r => { started = r; });
  let unlocked = Promise.resolve(), setUnlocked = null; // while the page is locked with the PIN, its calls wait
  const loaded = new Promise(r => { window.castlekeepLoaded = r; });

/*part start/program.js*/
/*part start/screen.js*/
/*part start/front.js*/
/*part start/tabs.js*/
/*part start/pin.js*/
/*part start/box.js*/
/*part start/accounts.js*/
/*part start/open.js*/
/*part start/page.js*/
})();
