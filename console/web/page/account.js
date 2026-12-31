// Account: making a wallet an account, its password and recovery code, two-step
// sign-in, and backups.

// The account a browser wallet belongs to (wallet/accounts.go): its state from
// /api/user, changing the password, a new recovery code. Signing out is
// boot.js's (askOut: an account's wallet is removed from this browser, one
// without an account stays in it).
let me = null, meTimer = null, acctMode = ""; // acctMode: "", "password" or "recovery"
async function userCall(body) {
  const r = await fetch("/api/user", body ? {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify(body)} : undefined);
  const j = await r.json();
  if (j.user) { me = j.user; renderUser(); }
  if (j.error) throw new Error(j.error.replace(/^The watchtower said: /, ""));
  return j;
}
function renderUser() {
  if (!me) return;
  const on = !!me.User;
  $("acctBox").hidden = !on;
  $("bwSwitch").hidden = on;
  $("acctMakeBox").hidden = on || typeof window.castlekeepMakeAccount !== "function"; // boot.js, browser wallet only
  renderBackup();
  if ((pals && pals.User || "") !== me.User) pollFriends();
  if (!on) return;
  $("bwKeptTitle").textContent = `Your account: ${me.User}`;
  $("bwKeptHint").textContent = !tools ? "" : "The server keeps this wallet locked with your password and gets a new copy after every change, so you can sign in on any device. One device at a time: signing in somewhere else stops this page. The password and the wallet's keys never reach the server unlocked.";
  $("acctForm").hidden = !acctMode || acctMode === "code";
  $("acctNewBox").hidden = acctMode !== "password";
  $("acctGo").textContent = acctMode === "recovery" ? "Make a new code" : "Change password";
  $("acctCodeBox").hidden = acctMode !== "code";
  $("acctBtns").hidden = !!acctMode;
  $("acctStatus").style.color = me.Err ? "var(--red)" : "";
  $("acctStatus").textContent = me.Err ? `Not saved on the server since ${me.Last || "you signed in"}: ${me.Err}`
    : acctMode === "password" ? "Type your password now, then the new one twice."
    : acctMode === "recovery" ? "Type your password to make a new recovery code. The old code stops working."
    : `Signed in. Last copy on the server: ${me.Last || "being sent"}${me.Waiting ? " (a newer one is on its way)" : ""}.`;
  renderTwo();
  renderNames();
}
async function pollUser() {
  clearTimeout(meTimer);
  try { await userCall(); } catch (e) {}
  meTimer = setTimeout(pollUser, every(5000));
}
const acctSet = m => { acctMode = m; $("acctCur").value = $("acctNew").value = $("acctNew2").value = ""; renderUser(); if (m === "password" || m === "recovery") $("acctCur").focus(); };
$("acctPw").onclick = () => acctSet("password");
$("acctRec").onclick = () => acctSet("recovery");
$("acctCancel").onclick = $("acctCodeDone").onclick = () => { $("acctCode").textContent = ""; acctSet(""); };
$("acctCodeCopy").onclick = async () => { try { await navigator.clipboard.writeText($("acctCode").textContent); toast("Copied. Keep it somewhere safe."); } catch (e) { toast("Couldn't copy: select the code and copy it.", true); } };
$("acctForm").onsubmit = async e => {
  e.preventDefault();
  const cur = $("acctCur").value, n1 = $("acctNew").value, n2 = $("acctNew2").value;
  if (!cur) { toast("Type your password now.", true); $("acctCur").focus(); return; }
  if (acctMode === "password") {
    if ([...n1].length < 12) { toast("Use a new password of at least 12 characters, for example four random words.", true); $("acctNew").focus(); return; }
    if (n1 !== n2) { toast("The two new passwords aren't the same.", true); $("acctNew2").focus(); return; }
  }
  $("acctGo").disabled = true; $("acctGo").classList.add("working");
  $("acctStatus").textContent = "Checking your password (a few seconds)…";
  try {
    if (acctMode === "password") {
      await userCall({op: "password", password: cur, new: n1});
      toast("Your password is changed. Use the new one to sign in from now on.");
      acctSet("");
    } else {
      const j = await userCall({op: "recovery", password: cur});
      $("acctCodeIntro").textContent = say("Your new recovery code. The old one no longer works. Keep this one somewhere safe: it's shown only now.", "Your new recovery code, shown only now. The old one no longer works.");
      $("acctCode").textContent = j.code;
      acctSet("code");
    }
  } catch (err) { toast(err.message, true); renderUser(); }
  finally { $("acctGo").disabled = false; $("acctGo").classList.remove("working"); }
};
// Making the wallet open now (kept only in this browser) an account.
const amOpen = open => { $("acctMakeForm").hidden = !open; $("acctMake").hidden = open; if (open) $("amUser").focus(); };
$("acctMake").onclick = () => amOpen(true);
$("amCancel").onclick = () => { $("amPass").value = $("amPass2").value = ""; amOpen(false); };
$("acctMakeForm").onsubmit = async e => {
  e.preventDefault();
  const u = $("amUser").value.trim(), p1 = $("amPass").value, p2 = $("amPass2").value;
  if (!/^[A-Za-z0-9_-]{3,24}$/.test(u)) { toast("Use 3 to 24 letters, digits, - and _ for the username.", true); $("amUser").focus(); return; }
  if ([...p1].length < 12) { toast("Use a password of at least 12 characters, for example four random words.", true); $("amPass").focus(); return; }
  if (p1 !== p2) { toast("The two passwords aren't the same.", true); $("amPass2").focus(); return; }
  $("amGo").disabled = true; $("amGo").classList.add("working");
  try {
    const r = await window.castlekeepMakeAccount(u, p1);
    $("amPass").value = $("amPass2").value = "";
    amOpen(false);
    $("acctCodeIntro").textContent = say("Your recovery code. If you forget your password, it's the only way back into your account: the server can't reset it. Write it down or keep it somewhere safe; it's shown only now (you can make a new one later).", "Your recovery code, shown only now. It's the only way back in if you forget your password.");
    $("acctCode").textContent = r.code;
    acctMode = "code";
    await userCall();
    toast(`This wallet is now the account ${r.name}. Sign in with it on any device.`);
  } catch (err) { toast(String(err && err.message || err).replace(/^The watchtower said: /, ""), true); }
  finally { $("amGo").disabled = false; $("amGo").classList.remove("working"); }
};
// Two-step sign-in (watchtower/twostep.go): set up with a QR code, turned on once
// a code from the app checks out; turned off with the password.
let twoMode = ""; // "", "setup" or "off"
function renderTwo() {
  const on = !!me.TwoStep;
  if (on && twoMode === "setup") twoMode = "";
  $("twoStatus").textContent = twoMode === "off" ? say("Type your password to turn two-step sign-in off. Signing in will then need only your password.", "Type your password to turn it off.")
    : twoMode === "setup" ? ""
    : !tools ? (on ? "On" : "Off")
    : on ? "On: signing in on another device needs your password and a 6-digit code from your authenticator app. Lost the phone? Your recovery code still signs you in, and turns this off."
    : "Off. With it on, signing in on another device also needs a 6-digit code from an app on your phone, so your password alone isn't enough.";
  $("twoStatus").hidden = twoMode === "setup";
  $("twoSetup").hidden = twoMode !== "setup";
  $("twoOffForm").hidden = twoMode !== "off";
  $("twoBtns").hidden = !!twoMode;
  $("twoOn").hidden = on;
  $("twoOff").hidden = !on;
}
const twoSet = m => {
  twoMode = m;
  $("twoCode").value = $("twoPass").value = $("twoOffPass").value = "";
  if (!m) $("twoQR").innerHTML = $("twoKey").textContent = "";
  renderTwo();
};
$("twoOn").onclick = async () => {
  const b = $("twoOn");
  b.disabled = true; b.classList.add("working");
  try {
    const j = await userCall({op: "twostep-new"});
    twoSet("setup");
    $("twoQR").innerHTML = j.setup.QR || "";
    $("twoQR").hidden = !j.setup.QR;
    $("twoKey").textContent = j.setup.Key;
    $("twoSetup").scrollIntoView({block: "nearest"});
  } catch (err) { toast(err.message, true); }
  finally { b.disabled = false; b.classList.remove("working"); }
};
$("twoKeyCopy").onclick = async () => { try { await navigator.clipboard.writeText($("twoKey").textContent.replace(/ /g, "")); toast("Copied the setup key."); } catch (e) { toast("Couldn't copy: select the key and copy it.", true); } };
$("twoCancel").onclick = $("twoOffCancel").onclick = () => twoSet("");
$("twoOff").onclick = () => { twoSet("off"); $("twoOffPass").focus(); };
$("twoForm").onsubmit = async e => {
  e.preventDefault();
  const code = $("twoCode").value.replace(/[\s-]/g, ""), pass = $("twoPass").value;
  if (!/^\d{6}$/.test(code)) { toast("Type the 6-digit code the app shows for Castlekeep.", true); $("twoCode").focus(); return; }
  if (!pass) { toast("Type your password.", true); $("twoPass").focus(); return; }
  $("twoGo").disabled = true; $("twoGo").classList.add("working");
  try {
    await userCall({op: "twostep-on", password: pass, code});
    twoSet("");
    toast("Two-step sign-in is on. Signing in on another device now needs a code from your app too.", false, 9000);
  } catch (err) { toast(err.message, true); $("twoCode").select(); $("twoCode").focus(); }
  finally { $("twoGo").disabled = false; $("twoGo").classList.remove("working"); }
};
$("twoOffForm").onsubmit = async e => {
  e.preventDefault();
  const pass = $("twoOffPass").value;
  if (!pass) { toast("Type your password.", true); $("twoOffPass").focus(); return; }
  $("twoOffGo").disabled = true; $("twoOffGo").classList.add("working");
  try {
    await userCall({op: "twostep-off", password: pass});
    twoSet("");
    toast("Two-step sign-in is off.");
  } catch (err) { toast(err.message, true); }
  finally { $("twoOffGo").disabled = false; $("twoOffGo").classList.remove("working"); }
};

// The browser wallet's backup on the server's watchtower (wallet/backup.go).
let bk = null, bkTimer = null, bkMode = "on"; // bkMode: what the password form does ("on" or "change")
async function backupCall(body) {
  const r = await fetch("/api/backup", body ? {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify(body)} : undefined);
  const j = await r.json();
  if (j.backup) { bk = j.backup; renderBackup(); }
  if (j.error) throw new Error(j.error);
}
function renderBackup() {
  if (!bk) return;
  $("bkBox").hidden = (!bk.Available && !bk.On) || !!(me && me.User); // an account's wallet is always kept on the server
  const form = !bk.On || bkMode === "change";
  $("bkForm").hidden = !form;
  $("bkOnBtns").hidden = !bk.On || bkMode === "change";
  $("bkGo").textContent = bkMode === "change" ? "Change" : "Back up";
  $("bkResume").hidden = !bk.Err;
  $("bkStatus").style.color = bk.Err ? "var(--red)" : "";
  $("bkStatus").textContent = !bk.On ? "Off. This wallet is only in this browser."
    : bk.Err ? `Not backed up since ${bk.Last || "it was turned on"}: ${bk.Err}`
    : bkMode === "change" ? "Type the new password twice."
    : `On, under the name "${bk.Name}". Last copy: ${bk.Last || "being sent"}${bk.Waiting ? " (a newer one is on its way)" : ""}.`;
}
async function pollBackup() {
  clearTimeout(bkTimer);
  try { await backupCall(); } catch (e) {}
  bkTimer = setTimeout(pollBackup, every(4000));
}
$("bkForm").onsubmit = async e => {
  e.preventDefault();
  const p = $("bkPass").value, p2 = $("bkPass2").value;
  if (p !== p2) { toast("The two passwords aren't the same.", true); return; }
  if ([...p].length < 12) { toast("Use at least 12 characters, for example four random words.", true); return; }
  $("bkGo").disabled = true; $("bkGo").classList.add("working");
  $("bkStatus").textContent = "Locking the wallet with the password and sending it (a few seconds)…";
  try {
    await backupCall({op: bkMode, password: p});
    toast(bkMode === "change" ? "The backup is now under the new password." : "Backed up. The server gets a new copy after every change.");
    $("bkPass").value = $("bkPass2").value = ""; bkMode = "on";
  } catch (err) { toast(err.message, true); }
  finally { $("bkGo").disabled = false; $("bkGo").classList.remove("working"); renderBackup(); }
};
$("bkChange").onclick = () => { bkMode = "change"; renderBackup(); $("bkPass").focus(); };
$("bkResume").onclick = async () => { try { await backupCall({op: "resume"}); toast("Sending from here again."); } catch (err) { toast(err.message, true); } };
$("bkOff").onclick = async () => {
  if (!confirm("Delete the backup from the server and stop backing up? This wallet is then only in this browser.")) return;
  try { await backupCall({op: "off"}); toast("The backup was deleted from the server."); } catch (err) { toast(err.message, true); }
};
document.addEventListener("keydown", e => { if (e.key === "Escape" && bkMode === "change") { bkMode = "on"; renderBackup(); } });
