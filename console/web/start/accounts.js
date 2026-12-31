  // Accounts (wallet/accounts.go): signing in, a new account, the recovery code.

  async function signIn() {
    const user = $("bwUser").value.trim(), pass = $("bwPass").value;
    if (!validUser(user)) { say("Type your username: 3 to 24 letters, digits, - and _.", "bad"); $("bwUser").focus(); return; }
    if (!pass) { say("Type your password.", "bad"); $("bwPass").focus(); return; }
    // Two-step sign-in (watchtower/twostep.go): the box shows once the server asks for a code.
    const code = $("bwTwoBox").hidden ? "" : $("bwTwo").value.replace(/[\s-]/g, "");
    if (!$("bwTwoBox").hidden && !/^\d{6}$/.test(code)) { say("Type the 6-digit code your authenticator app shows for Castlekeep.", "bad"); $("bwTwo").focus(); return; }
    await accountGo(user, "Signing in…", () => window.castlekeepWallet.signIn(user, pass, SERVER, device(), t => say(t, "busy"), code));
  }
  async function recover() {
    const user = $("bwRUser").value.trim(), code = $("bwCode").value.trim(), p1 = $("bwRP1").value, p2 = $("bwRP2").value;
    if (!validUser(user)) { say("Type your username.", "bad"); $("bwRUser").focus(); return; }
    if (code.replace(/[-\s]/g, "").length !== 20) { say("A recovery code has 20 letters and digits.", "bad"); $("bwCode").focus(); return; }
    if ([...p1].length < 12) { say("Use a new password of at least 12 characters.", "bad"); $("bwRP1").focus(); return; }
    if (p1 !== p2) { say("The two new passwords aren't the same.", "bad"); $("bwRP2").focus(); return; }
    await accountGo(user, "Checking the recovery code…", () => window.castlekeepWallet.recover(user, code, p1, SERVER, device(), t => say(t, "busy")), "Your password is changed.");
  }
  // accountGo signs in (fn) and opens the wallet.
  async function accountGo(user, first, fn, done) {
    lockForm(true);
    say(first, "busy");
    try {
      await boot;
      await lockTab("account-" + user, "This account");
      const r = await fn();
      rememberAcct(r.user); remember("");
      if (r.code) { // the recovery code just used is spent: here's the next one
        say(done);
        await showCode(r.user, r.code, "Your new recovery code", "The code you just typed won't work again. If you forget your password once more, you'll need this one instead: write it down, or keep the file somewhere safe. It's shown only now.",
          "The old one is used up. Shown only now.");
        done = "";
      }
      opened(r.user, true);
      const note = [done, r.elsewhere ? `${r.user} was signed in on ${r.elsewhere} (since ${r.since}); that device is signed out now.` : "",
        r.twoStepOff ? "Two-step sign-in is off now, since you used your recovery code. Turn it on again on the Account page." : "",
        r.pinOff ? "The PIN is off now. Set a new one in Settings." : ""].filter(Boolean).join(" ");
      if (note) setTimeout(() => window.toast ? window.toast(note, false, 12000) : alert(note), 1500);
    } catch (e) {
      letGo();
      lockForm(false);
      const m = msgOf(e);
      if (m.startsWith("twostep:")) {
        $("bwTwoBox").hidden = false;
        say(m.slice(8));
        $("bwTwo").focus();
        return;
      }
      say(m, "bad");
      if (!$("bwTwoBox").hidden && /code from the authenticator/.test(m)) { $("bwTwo").select(); $("bwTwo").focus(); }
    }
  }
  async function signUp() {
    const user = $("bwNUser").value.trim(), p1 = $("bwNP1").value, p2 = $("bwNP2").value;
    if (!validUser(user)) { say("Pick a username of 3 to 24 letters, digits, - and _.", "bad"); $("bwNUser").focus(); return; }
    if ([...p1].length < 12) { say("Use a password of at least 12 characters, for example four random words.", "bad"); $("bwNP1").focus(); return; }
    if (p1 !== p2) { say("The two passwords aren't the same.", "bad"); $("bwNP2").focus(); return; }
    lockForm(true);
    say("Checking the username…", "busy");
    try {
      await boot;
      if (!(await window.castlekeepWallet.accountFree(user, SERVER))) throw new Error(`The username ${user} is taken. Pick another.`);
      await lockTab("account-" + user, "This account");
      say("Making your wallet…", "busy");
      const r = await window.castlekeepWallet.signUp(user, p1, SERVER, device(), t => say(t, "busy"));
      rememberAcct(r.name); remember("");
      say("Account made. One more step.");
      await showCode(r.name, r.code);
      opened(r.name, true);
    } catch (e) {
      letGo();
      lockForm(false);
      say(msgOf(e), "bad");
    }
  }
  // showCode shows a recovery code once, and waits until it's kept: only then
  // does the wallet open.
  function showCode(name, code, title, long, short) {
    for (const p of document.querySelectorAll("[data-bwpane]")) p.hidden = true;
    $("bwTabs").hidden = true;
    $("bwCodeBox").hidden = false;
    $("bwCodeText").textContent = code;
    if (title) {
      $("bwCodeBox").querySelector("h2").textContent = title;
      $("bwCodeBox").querySelector(".hint.tt").textContent = long;
      $("bwCodeBox").querySelector(".hint.plain").textContent = short;
    }
    lockForm(false);
    return new Promise(kept => {
      $("bwCodeOk").onchange = () => { $("bwCodeGo").disabled = !$("bwCodeOk").checked; };
      $("bwCodeCopy").onclick = async () => {
        try { await navigator.clipboard.writeText(code); say("Copied. Paste it somewhere safe."); } catch (e) { say("Couldn't copy: select the code and copy it.", "bad"); }
      };
      $("bwCodeSave").onclick = () => {
        const text = `Castlekeep recovery code (test networks only)\n\nServer: ${HOST}\nUsername: ${name}\nRecovery code: ${code}\n\nIf you forget your password, choose "Forgot your password?" on the sign-in screen and type this code. It works once: you get a new one then. Anyone with it and your username can take over your account.\n`;
        const a = document.createElement("a");
        a.href = URL.createObjectURL(new Blob([text], {type: "text/plain"}));
        a.download = `castlekeep-recovery-${name}.txt`;
        document.body.appendChild(a); a.click(); a.remove();
        setTimeout(() => URL.revokeObjectURL(a.href), 10000);
      };
      $("bwCodeGo").onclick = () => kept();
    });
  }
  // resume opens the account signed in on this browser, unless another
  // device signed in since.
  async function resume(user, pin) {
    if (!pin) opening(user);
    lockForm(true);
    say(pin ? "Checking…" : "Opening your wallet…", "busy");
    try {
      await boot;
      await lockTab("account-" + user, "This account");
      await window.castlekeepWallet.resume(user, SERVER, t => say(t, "busy"), pin || handed);
      opened(user, true);
    } catch (e) {
      letGo();
      lockForm(false);
      const m = msgOf(e);
      if (pinError(m)) { askPin(user, p => resume(user, p), m.replace(/^pin:/, "")); return; }
      if (m.startsWith("elsewhere:")) rememberAcct("");
      tab("in");
      $("bwUser").value = user;
      say(m.replace(/^elsewhere:/, ""), "bad");
      $("bwPass").focus();
    }
  }
