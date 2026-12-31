  // The PIN (wallet/pin.go).
  // A wallet with a PIN asks for it when the page opens it (pinOpen: what to do
  // with the PIN), and after "Lock now" or a while unused (the wallet in this
  // page then goes on running behind the lock).
  const IDLE = "ck-pin-idle"; // lock after so many minutes unused; none: only when the page opens
  let pinOpen = null, pinName = "";
  function askPin(name, fn, why) {
    pinOpen = fn; pinName = name;
    lockForm(false);
    tab("pin");
    $("bwPinWho").textContent = name + "'s wallet is locked";
    $("bwPinIn").value = "";
    $("bwOther").hidden = !!openName || account() === name;
    say(why === "Type your PIN." ? "" : why || "", why && why !== "Type your PIN." ? "bad" : "");
  }
  async function pinTyped() {
    const pin = $("bwPinIn").value;
    if (!pin) { say("Type your PIN.", "bad"); $("bwPinIn").focus(); return; }
    await pinOpen(pin);
  }
  // Without the PIN: an account signs in with its password, another wallet
  // comes back from a backup.
  function pinLost() {
    if (openName) { // this page's wallet is running: start again first
      try { sessionStorage.setItem(OUT, JSON.stringify({lost: openName, acct: openAcct})); } catch (e) {}
      location.reload();
      return;
    }
    pinHelp(pinName, account() === pinName);
  }
  function pinHelp(name, acct) {
    if (acct) {
      tab("in");
      $("bwUser").value = name;
      say("Sign in with your password. That takes the PIN off; you can set a new one in Settings.");
      $("bwPass").focus();
    } else {
      tab("local");
      say(`Without the PIN, ${name}'s wallet only opens from a backup: load the file you downloaded, or restore it from the server.`, "bad");
    }
  }
  // lockNow locks the page; the wallet refuses its calls until the PIN is typed
  // (unlockNow), here or in the extension's small window.
  let unlockNow = null;
  async function lockNow() {
    if ($("bwShade")) return;
    await window.castlekeepWallet.pin("lock");
    unlocked = new Promise(r => { setUnlocked = r; });
    for (const d of document.querySelectorAll("dialog[open]")) d.close();
    screen();
    unlockNow = async pin => {
      await window.castlekeepWallet.pin("unlock", pin);
      unlockNow = null;
      uncover();
      used = Date.now();
      setUnlocked();
      tellNow();
    };
    askPin(openName, async pin => {
      lockForm(true); say("Checking…", "busy");
      try { await unlockNow(pin); } catch (e) {
        lockForm(false);
        say(msgOf(e).replace(/^pin:/, ""), "bad");
        $("bwPinIn").select(); $("bwPinIn").focus();
      }
    });
  }
  let used = Date.now();
  const idle = () => { try { return +localStorage.getItem(IDLE) || 0; } catch (e) { return 0; } };
  for (const ev of ["pointerdown", "keydown", "wheel", "touchstart"]) window.addEventListener(ev, () => { used = Date.now(); }, {passive: true, capture: true});
  function idleCheck() {
    if (openName && idle() && Date.now() - used > idle() * 60000 && !$("bwShade")) {
      window.castlekeepWallet.pin("state").then(s => { if (s.on) lockNow(); }).catch(() => {});
    }
  }
  setInterval(idleCheck, 5000);
  document.addEventListener("visibilitychange", () => { if (!document.hidden) idleCheck(); });

  // The page's Settings use these (page/settings.js).
  window.castlekeepPin = {
    state: () => window.castlekeepWallet.pin("state"),
    lock: () => lockNow().catch(e => alert(msgOf(e))),
    idle, setIdle: m => { try { m ? localStorage.setItem(IDLE, m) : localStorage.removeItem(IDLE); } catch (e) {} },
    // ask opens the box to set, change or turn off the PIN, and answers whether it did.
    ask: (op, on) => new Promise(done => {
      const change = op === "set" && on, title = op === "off" ? "Turn off the PIN lock?" : change ? "Change your PIN" : "Set a PIN";
      box("bwPinBox", title, `${op === "off" ? "" : `<p>${openAcct
        ? "This browser asks for it before it opens your wallet. If you forget it, your password opens the wallet instead."
        : "This browser asks for it before it opens your wallet. <b>If you forget it, only a backup gets your coins back:</b> download one first, on the Account page."}</p>`}
  ${on ? `<label for="bwP0">Your PIN now</label><div class="field"><input type="password" id="bwP0" maxlength="64" autocomplete="off"></div>` : ""}
  ${op === "off" ? "" : `<label for="bwP1">New PIN <span class="muted small">(6 or more digits or letters)</span></label><div class="field"><input type="password" id="bwP1" maxlength="64" autocomplete="new-password"></div>
  <label for="bwP2">The same PIN again</label><div class="field"><input type="password" id="bwP2" maxlength="64" autocomplete="new-password"></div>`}`,
        op === "off" ? "Turn off" : "Save", async () => {
          const old = on ? $("bwP0").value : "";
          if (on && !old) { $("bwP0").focus(); throw new Error("Type your PIN now."); }
          if (op === "off") { await window.castlekeepWallet.pin("off", old); return; }
          const p1 = $("bwP1").value, p2 = $("bwP2").value;
          if ([...p1].length < 6) { $("bwP1").focus(); throw new Error("Use at least 6 digits or letters."); }
          if (p1 !== p2) { $("bwP2").focus(); throw new Error("The two PINs aren't the same."); }
          await window.castlekeepWallet.pin("set", old, p1);
          if (EXT) EXT.forget();
        }, done);
    }),
  };
