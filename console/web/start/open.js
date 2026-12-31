  // Opening a wallet without an account, and putting a backup in.

  async function showPick() {
    let names = [];
    try { await boot; names = await window.castlekeepWallet.wallets(); } catch (e) {}
    $("bwPick").hidden = !names.length;
    $("bwNameLabel").textContent = names.length ? "A name for the new wallet" : "Your wallet's name";
    $("bwList").innerHTML = names.map(n => `<button class="btn" type="button" data-open="${esc(n)}">Open ${esc(n)}'s wallet</button>`).join("");
    for (const b of document.querySelectorAll("[data-open]")) b.onclick = () => open(b.dataset.open);
  }

  // open starts the wallet called name: a new one if this browser has none.
  const pinError = m => /^pin:|^Wrong PIN|^Too many wrong tries:/.test(m);
  async function open(name, pin) {
    if (!valid(name)) {
      say("Use only letters, digits, - and _ in the name (up to 32).", "bad");
      $("bwName").focus();
      return;
    }
    if (!pin) opening(name);
    lockForm(true);
    say(pin ? "Checking…" : "Loading the wallet (a few MB, quicker next time)…", "busy");
    try {
      await boot;
      await lockTab("wallet-" + name, `${name}'s wallet`);
      if (!pin) say("Connecting to the server…", "busy");
      const shown = await window.castlekeepWallet.start(name, SERVER, text => say(text, "busy"), pin || handed);
      if (leaving) return;
      remember(shown); rememberAcct("");
      opened(shown);
    } catch (e) {
      letGo();
      lockForm(false);
      const m = msgOf(e);
      if (pinError(m)) { askPin(name, p => open(name, p), m.replace(/^pin:/, "")); return; }
      tab("local");
      say(m, "bad");
    }
  }

  // alone: before a backup goes in, the small window's wallet stops, so it
  // doesn't save over it.
  async function alone() {
    const running = async () => (await navigator.locks.query()).held.some(l => l.name.startsWith("castlekeep-"));
    if (!EXT || !(await running()) || !(await EXT.ask({op: "stop", any: true}, 3000))) return;
    for (let i = 0; i < 100 && await running(); i++) await new Promise(r => setTimeout(r, 100));
  }

  async function loadBackup(file) {
    lockForm(true);
    say("Reading the backup…", "busy");
    try {
      const text = await file.text();
      await boot;
      await alone();
      let name;
      try {
        name = await window.castlekeepWallet.restore(text, false);
      } catch (e) {
        if (!e || e.message !== "exists") throw e;
        if (!confirm("This browser already has a different wallet with the same name as the backup. Replace it with the backup?\n\nThe wallet here is lost unless you have a backup of it.")) {
          lockForm(false); say("");
          return;
        }
        name = await window.castlekeepWallet.restore(text, true);
      }
      remember(name);
      location.reload();
    } catch (e) {
      lockForm(false);
      say(e && e.message ? e.message : String(e), "bad");
    }
  }

  // restoreServer gets the backup the server's watchtower keeps under a
  // wallet's name and password (wallet/backup.go) and opens it.
  async function restoreServer(name, password) {
    if (!valid(name)) { say("Type the wallet's name: letters, digits, - and _.", "bad"); $("bwRName").focus(); return; }
    if (!password) { say("Type the backup's password.", "bad"); $("bwRPass").focus(); return; }
    lockForm(true);
    say("Unlocking the backup with the password (a few seconds)…", "busy");
    try {
      await boot;
      await alone();
      let r;
      try {
        r = await window.castlekeepWallet.restoreServer(name, password, SERVER, false);
      } catch (e) {
        if (!e || e.message !== "exists") throw e;
        if (!confirm(`This browser already has a different wallet called ${name}. Replace it with the backup from the server?\n\nThe wallet here is lost unless you have a backup of it.`)) {
          lockForm(false); say("");
          return;
        }
        say("Unlocking the backup again…", "busy");
        r = await window.castlekeepWallet.restoreServer(name, password, SERVER, true);
      }
      remember(r.name);
      say(`Restored ${r.name}'s wallet${r.saved ? " as it was on " + r.saved : ""}. Opening it…`, "busy");
      setTimeout(() => location.reload(), 1200);
    } catch (e) {
      lockForm(false);
      say(e && e.message ? e.message : String(e), "bad");
    }
  }
