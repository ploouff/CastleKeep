  // Small window: reaching the wallet (in the full page, or in the extension's
  // hidden one), and opening the full page.
  let joining = false, again = false, wake = () => {};
  async function beat() {
    if (joining) { again = true; return; }
    joining = true; again = false;
    try {
      // (nobody to ask: start at once)
      const hello = ms => X.ask({op: "hello", key: W.key}, ms);
      let h = await kept(true) ? await hello(host ? 1500 : 700) || await hello(host ? 2500 : 700) : null;
      if (h && h.other) { // another wallet's: this one was opened since
        await X.ask({op: "stop", any: true}, 3000);
        for (let i = 0; i < 100 && await kept(); i++) await sleep(100);
        h = null;
      }
      for (let i = 0; i < 25 && !h; i++) {
        if (!(await kept())) await chrome.offscreen.createDocument({url: "keeper.html", reasons: ["LOCAL_STORAGE"],
          justification: "Runs your wallet, which is kept in the extension's storage, while its small window is closed."}).catch(() => {});
        h = await Promise.race([hello(1000), new Promise(r => { wake = r; })]);
      }
      const was = host || {};
      host = h || {state: "failed", text: "Your wallet didn't start."};
      if (host.state !== was.state || host.pinOn !== was.pinOn) { stage(); if (host.state === "open") refresh(true); }
      else if (host.state !== "open") stage(true);
    } finally { joining = false; if (again) setTimeout(beat, 0); }
  }
  // kept: whether the hidden page is there (or with a tab: that or the full page).
  const kept = async tab => (await chrome.runtime.getContexts({contextTypes: tab ? ["OFFSCREEN_DOCUMENT", "TAB"] : ["OFFSCREEN_DOCUMENT"]}))
    .some(c => c.contextType !== "TAB" || /\/index\.html([?#]|$)/.test(c.documentUrl));

  X.hear(m => {
    if (m.key !== W.key) return null;
    if (m.op === "bye") { lost(); stage(); setTimeout(beat, 300); }
    if (m.op === "now") { wake(); beat(); } // it's there, or open, or locked
    if (m.op === "out") { host = {state: "out", text: m.text}; X.forget(); stage(); }
    return null;
  });

  // full opens the full page (extension-button.js) and closes this window.
  async function full(chain, where) {
    try { await chrome.runtime.sendMessage({show: {key: W.key, chain: chain || "", at: where || ""}}); } catch (e) {}
    window.close();
  }
