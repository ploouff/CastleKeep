  // Which tab has the wallet, and handing the page over to it.

  // One tab per wallet: two copies of the same wallet would trip over each
  // other. In the extension its small window's wallet makes way for a page
  // (extension-keeper.js); that answers with the PIN if it was typed there.
  let lockRelease = null, held = "", handed = "";
  async function lockTab(key, what) {
    if (!navigator.locks || lockRelease) return;
    key = key.toLowerCase() + AT;
    const take = how => new Promise(res => navigator.locks.request("castlekeep-" + key, how,
      lock => lock ? new Promise(release => { lockRelease = release; held = key; res(true); }) : res(false)).catch(() => res(false)));
    let got = await take({ifAvailable: true});
    if (!got && EXT) {
      const r = await EXT.ask({op: "stop", key}, 3000);
      if (r && r.ok) { handed = r.pin || ""; got = await take({signal: AbortSignal.timeout(15000)}); }
    }
    if (!got) throw new Error(`${what} is already open in another tab of this browser. Use that tab, or close it and try again.`);
  }
  function letGo() {
    if (lockRelease) lockRelease();
    lockRelease = null; held = handed = "";
  }
  // relock: the wallet in this page goes by another name now.
  async function relock(key) {
    const old = lockRelease;
    lockRelease = null;
    try { await lockTab(key, "This wallet"); } catch (e) {}
    if (lockRelease) old && old(); else lockRelease = old;
  }
  // opened: the wallet is running; the page takes over. acct: it belongs to an
  // account, and name is the username.
  let openName = "", openAcct = false, leaving = false;
  function opened(name, acct) {
    openName = name; openAcct = !!acct; handed = "";
    document.title = "Castlekeep: " + name;
    uncover();
    showBox();
    // (the extension first takes alerts off the list that went off while no page was open)
    if (EXT) Promise.race([EXT.watch(window.castlekeepWallet, () => held), new Promise(r => setTimeout(r, 2000))]).then(started);
    else started();
    tellNow();
  }
  const tellNow = () => { if (EXT && held) EXT.tell({op: "now", key: held}); }; // (its small window asks again at once)
  // The extension's small window shows the wallet in this page while it's open here.
  if (EXT) EXT.hear(async m => {
    if (!held || m.key !== held || leaving || dead) return null;
    const wallet = window.castlekeepWallet, locked = !!$("bwShade");
    switch (m.op) {
    case "hello":
      if (!openName) return {who: "tab", state: "opening", text: "Your wallet is opening in its tab."};
      return {who: "tab", state: locked ? "locked" : "open", text: "", name: openName, pinOn: (await wallet.pin("state")).on};
    case "stop": return {ok: false}; // (another tab asks: this one stays)
    case "api":
      if (!openName || locked) return {gone: true};
      if (m.method === "POST") used = Date.now();
      try { return await wallet.api(m.method, m.url, m.body); } catch (e) { return {error: msgOf(e)}; }
    case "fired": // a price alert went off (extension-button.js); a page that already said so answers no
      if (!openName || locked) return null;
      try { return {fired: !!JSON.parse((await wallet.api("POST", "/api/alerts", JSON.stringify({Op: "fired", ID: m.alert, Msg: m.text}))).body).Fired}; } catch (e) { return null; }
    case "used": used = Date.now(); return null;
    case "lock": await lockNow().catch(() => {}); return {ok: true};
    case "unlock":
      if (!unlockNow || !locked) return {state: "open", text: ""};
      try { await unlockNow(m.pin); return {state: "open", text: ""}; } catch (e) { return {state: "locked", text: msgOf(e).replace(/^pin:/, "")}; }
    case "go":
      if (m.chain && window.goChain) window.goChain(m.chain);
      if (window.goPage) window.goPage(m.at);
    }
    return null;
  });
  if (EXT) addEventListener("pagehide", () => { if (held) EXT.tell({op: "bye", key: held}); });
  // Another device signed in (app_browser_js.go's watch): back to the start screen, saying why.
  window.castlekeepElsewhere = msg => {
    try { sessionStorage.setItem(OUT, JSON.stringify({msg, user: account()})); } catch (e) {}
    if (EXT) EXT.unwatch();
    location.reload();
  };
