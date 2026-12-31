  // The small dialog that asks for a password or a PIN, and deleting an account.

  // Delete my account (page/settings.js): needs the password, and a code
  // with two-step sign-in on. holds: what the wallet has now, in words.
  window.castlekeepDelete = (twoStep, holds) => new Promise(done => {
    let gone = false;
    box("bwDelBox", `Delete the account ${esc(openName)}?`, `<p>The username, the password and the server's copy of your wallet go for good. You can't sign in on another device any more.</p>
  <label for="bwDPass">Your password</label><div class="field"><input type="password" id="bwDPass" autocomplete="current-password"></div>
  ${twoStep ? `<label for="bwDCode">Code from your authenticator app</label><div class="field"><input type="text" id="bwDCode" inputmode="numeric" autocomplete="one-time-code" maxlength="7"></div>` : ""}
  <label class="bw-check"><input type="checkbox" id="bwDAll"> <span>Also remove the wallet from this browser</span></label>
  <p class="hint" id="bwDWhat"></p>`, "Delete account", async () => {
      const pass = $("bwDPass").value, code = twoStep ? $("bwDCode").value.replace(/[\s-]/g, "") : "";
      if (!pass) { $("bwDPass").focus(); throw new Error("Type your password."); }
      if (twoStep && !/^\d{6}$/.test(code)) { $("bwDCode").focus(); throw new Error("Type the 6-digit code from your app."); }
      const all = $("bwDAll").checked;
      const r = await window.castlekeepWallet.deleteAccount(pass, code, all);
      rememberAcct("");
      if (all) {
        gone = true;
        if (EXT) { EXT.forget(); EXT.unwatch(); }
        try { sessionStorage.setItem(OUT, JSON.stringify({deleted: openName})); } catch (e) {}
        location.reload();
        return;
      }
      remember(r.name); openName = r.name; openAcct = false;
      await relock("wallet-" + r.name);
      document.title = "Castlekeep: " + r.name;
    }, ok => { if (!gone) done(ok ? openName : ""); }, true);
    const what = () => {
      $("bwDWhat").innerHTML = $("bwDAll").checked
        ? `<b>${holds ? "This wallet holds " + esc(holds) + ". It's gone for good" : "The wallet is gone for good"}</b>, unless you have a backup file.`
        : "Your wallet stays in this browser, without an account: your coins and vaults carry on.";
    };
    $("bwDAll").onchange = what; what();
  });
  // box is a small dialog with a status line and two buttons. go does the work
  // (an error is shown and the box stays); done gets whether it worked.
  function box(id, title, inner, label, go, done, danger) {
    if ($(id)) return;
    const d = document.createElement("dialog");
    d.className = "bw-out"; d.id = id; d.setAttribute("aria-labelledby", id + "T");
    d.innerHTML = `<form novalidate><h2 id="${id}T">${title}</h2>${inner}
  <p class="bw-status" role="status" aria-live="polite" style="min-height:0"></p>
  <div class="field"><button class="btn ${danger ? "danger" : "primary"}" type="submit">${label}</button><button class="btn" type="button" data-no>Cancel</button></div></form>`;
    document.body.appendChild(d);
    const st = d.querySelector(".bw-status");
    let busy = false, ok = false;
    const set = on => { busy = on; for (const el of d.querySelectorAll("button, input")) el.disabled = on; };
    d.addEventListener("cancel", e => { if (busy) e.preventDefault(); });
    d.addEventListener("close", () => { d.remove(); done(ok); });
    d.querySelector("[data-no]").onclick = () => d.close();
    d.querySelector("form").onsubmit = async e => {
      e.preventDefault();
      if (busy) return;
      st.className = "bw-status"; st.textContent = "";
      const p = go(); // (reads the boxes before they're turned off)
      set(true); st.textContent = "One moment…";
      try { await p; ok = true; d.close(); } catch (err) {
        const at = document.activeElement;
        set(false);
        st.className = "bw-status bad"; st.textContent = msgOf(err).replace(/^(pin|twostep):/, "").replace(/^The watchtower said: /, "");
        if (d.contains(at)) at.focus();
      }
    };
    d.showModal();
  }
