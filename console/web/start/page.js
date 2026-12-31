  // In the wallet's page: the box on Account, signing out, and what happens first
  // when the page opens.

  function showBox() {
    const box = $("browserBox");
    if (!box) return;
    box.hidden = false;
    $("bwBackup").onclick = async () => {
      try {
        const b = await window.castlekeepWallet.backup();
        const a = document.createElement("a");
        a.href = URL.createObjectURL(new Blob([b.text], {type: "application/json"}));
        a.download = "castlekeep-wallet-" + (b.name || "backup") + ".json";
        document.body.appendChild(a); a.click(); a.remove();
        setTimeout(() => URL.revokeObjectURL(a.href), 10000);
      } catch (e) { alert("Couldn't make the backup: " + (e && e.message ? e.message : e)); }
    };
    // Sign out: at the top of every page, and on the Account page.
    for (const id of ["outBtn", "bwSwitch", "acctOut"]) if ($(id)) { $(id).hidden = false; $(id).onclick = askOut; }
    // The page's "Make this wallet an account" (page/account.html): from now on this
    // browser opens the account's wallet, which the same wallet has become.
    // The extension says which server it's at; the page says there is one.
    const at = $("extLine"), TT = t => `<span class="tt">${t}</span>`;
    if (at && EXT) {
      at.innerHTML = `${TT("This is the browser extension. ")}Server: <b>${esc(HOST)}</b> · <button class="link" type="button" id="extOther">Use another</button>`;
      $("extOther").onclick = () => leave("", {server: true});
    } else if (at && !/Android|iPhone|iPad/.test(navigator.userAgent)) at.innerHTML = `${TT("Rather keep the wallet's code on your own computer, where the server can't change it? ")}<a href="extension">Get the browser extension</a>`;
    if (at) at.hidden = !at.innerHTML;
    window.castlekeepMakeAccount = async (user, pass) => {
      const r = await window.castlekeepWallet.makeAccount(user, pass, SERVER, device());
      rememberAcct(r.name); remember("");
      openName = r.name; openAcct = true;
      await relock("account-" + r.name);
      return r;
    };
  }

  // leave goes back to the start screen, ready to sign in. A wallet without
  // an account stays in this browser; name (if any) is the one to mention there.
  // to: something else to do there.
  function leave(name, to) {
    leaving = true;
    if (EXT) { EXT.forget(); EXT.unwatch(); }
    if (!to) remember("");
    try { if (name || to) sessionStorage.setItem(OUT, JSON.stringify(to || {left: name})); } catch (e) {}
    location.reload();
  }
  // askOut says what signing out does to this wallet, then does it. An
  // account's wallet is sent to the server and removed from this browser; one
  // without an account only closes.
  function askOut() {
    if ($("bwOutBox")) return;
    const d = document.createElement("dialog"), acct = openAcct, n = esc(openName);
    d.className = "bw-out"; d.id = "bwOutBox"; d.setAttribute("aria-labelledby", "bwOutTitle");
    d.innerHTML = acct ? `<h2 id="bwOutTitle">Sign out of ${n}?</h2>
  <p>The newest copy of your wallet goes to the server, then it's removed from this browser. Sign in with your password to use it again, here or on another device.</p>`
      : `<h2 id="bwOutTitle">Sign out of ${n}'s wallet?</h2>
  <p>This wallet has no account, so there's no password for it. It stays in this browser: to open it again, pick <b>No account</b> on the start screen. Anyone who uses this browser can open it too.</p>
  <p>To use it on other devices, make it an account first.</p>`;
    d.innerHTML += `<p class="bw-status" id="bwOutStatus" role="status" aria-live="polite" style="min-height:0"></p>
  <div class="field"><button class="btn primary" type="button" id="bwOutGo">Sign out</button>${acct ? "" : `<button class="btn" type="button" id="bwOutMake">Make it an account</button>`}<button class="btn" type="button" id="bwOutNo">Cancel</button></div>`;
    document.body.appendChild(d);
    let busy = false;
    d.addEventListener("cancel", e => { if (busy) e.preventDefault(); });
    d.addEventListener("close", () => d.remove());
    $("bwOutNo").onclick = () => d.close();
    if (!acct) $("bwOutMake").onclick = () => { d.close(); location.hash = "#/account"; setTimeout(() => { if ($("acctMakeForm").hidden) $("acctMake").click(); $("amUser").focus(); }, 100); };
    $("bwOutGo").onclick = async () => {
      if (!acct) { leave(openName); return; }
      busy = true;
      for (const b of d.querySelectorAll("button")) b.disabled = true;
      $("bwOutStatus").className = "bw-status"; $("bwOutStatus").textContent = "Sending the newest copy to the server…";
      try {
        await window.castlekeepWallet.signOut();
        rememberAcct("");
        if (EXT) { EXT.forget(); EXT.unwatch(); }
        location.reload();
      } catch (e) {
        busy = false;
        for (const b of d.querySelectorAll("button")) b.disabled = false;
        $("bwOutStatus").className = "bw-status bad"; $("bwOutStatus").textContent = msgOf(e);
      }
    };
    d.showModal();
  }

  document.addEventListener("DOMContentLoaded", async () => {
    screen();
    let out = null;
    try { out = JSON.parse(sessionStorage.getItem(OUT) || "null"); sessionStorage.removeItem(OUT); } catch (e) {}
    if (EXT) EXT.which(); else mendAcct();
    const user = account(), name = last();
    if (EXT && (!SERVER || out && out.server)) {
      askServer();
    } else if (EXT && !(await EXT.allowed())) {
      askServer(`Your browser doesn't let the extension talk to ${HOST} any more. Press Connect and allow it.`);
    } else if (out && out.lost) {
      pinHelp(out.lost, out.acct);
      boot.catch(e => say(msgOf(e) + " Reload the page to try again.", "bad"));
    } else if (out && out.deleted) {
      tab("in");
      say(`The account ${out.deleted} is deleted, and its wallet is gone from this browser.`);
      boot.catch(e => say(msgOf(e) + " Reload the page to try again.", "bad"));
    } else if (out && out.left) {
      tab("in");
      say(`Signed out. ${out.left}'s wallet is still in this browser, under No account.`);
      boot.catch(e => say(msgOf(e) + " Reload the page to try again.", "bad"));
    } else if (out) {
      // Another device signed in: say so, and don't open the wallet again by itself.
      rememberAcct("");
      tab("in");
      $("bwUser").value = out.user || "";
      say(out.msg, "bad");
      boot.catch(e => say(msgOf(e) + " Reload the page to try again.", "bad"));
    } else if (validUser(user)) {
      resume(user);
    } else if (valid(name)) {
      tab("local");
      $("bwName").value = name;
      $("bwOther").hidden = false;
      open(name);
    } else {
      tab("in");
      say(LOADING, "busy");
      boot.then(() => { booted = true; say(""); }, e => { booted = true; bootNo = msgOf(e) + " Reload the page to try again."; say(bootNo, "bad"); });
      if (newcomer()) front();
    }
  });
