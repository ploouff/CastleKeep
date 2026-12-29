// The page where a visitor plays the exchange and tries to rob a vault
// (rob.html, at /rob). Everything that happens is worked out by the real
// programs in castlekeep.wasm (app_rob.go); this only shows it.
(() => {
  "use strict";
  const $ = id => document.getElementById(id);
  const still = matchMedia("(prefers-reduced-motion: reduce)");
  const wait = ms => new Promise(r => setTimeout(r, still.matches ? 0 : ms));
  const coins = n => (n / 1e8).toFixed(2);
  const esc = s => String(s).replace(/[&<>"']/g, c => ({"&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;"}[c]));
  const WHO = {you: "You", ann: "Ann", tower: "Watchtower", net: "The network"};
  const buttons = [...document.querySelectorAll("[data-move]")];
  let busy = true, block = 0;

  function say(text, bad) { $("say").textContent = text; $("say").className = bad ? "bad" : ""; }
  function lock(on) { busy = on; for (const b of buttons) b.disabled = on; }

  // show sets the vault: who holds what, and where it is.
  function show(s) {
    $("ann").textContent = coins(s.Ann); $("you").textContent = coins(s.You);
    const all = s.Ann + s.You + s.Wait || 1;
    let any = false;
    for (const [id, n] of [["barA", s.Ann], ["barW", s.Wait], ["barY", s.You]]) {
      const here = n > 1e6;
      $(id).style.width = here ? (n / all * 100).toFixed(2) + "%" : "0";
      $(id).classList.toggle("next", here && any);
      any = any || here;
    }
    $("stage").dataset.is = s.Vault ? "" : "open";
    $("where").textContent = s.Vault ? "In the vault" : s.Wait ? coins(s.Wait) + " waiting to be yours" : "Out of the vault";
  }
  // count runs the block number up to where the chain is now.
  async function count(to) {
    const from = block, steps = Math.min(to - from, 40);
    for (let i = 1; i <= steps; i++) {
      block = Math.round(from + (to - from) * i / steps);
      $("block").textContent = "Block " + block;
      if (i < steps) await wait(45);
    }
    block = to;
    $("block").textContent = "Block " + block;
  }

  async function ask(move) { return JSON.parse(await window.castlekeepWallet.rob(move)); }

  async function go(b) {
    if (busy) return;
    lock(true); say("");
    const item = b.closest("[data-try]"), move = b.dataset.move;
    for (const old of document.querySelectorAll(".told,.end,.more")) old.remove();
    let r;
    try {
      if (move === "guess") { say("Guessing…"); await wait(30); }
      const got = await ask(move);
      r = got.Result;
      say("");
      block = got.Before.Block; show(got.Before); $("block").textContent = "Block " + block;
    } catch (e) {
      lock(false);
      say("That try broke off: " + (e && e.message || e), true);
      return;
    }
    const told = document.createElement("ol");
    told.className = "told"; told.setAttribute("aria-live", "polite");
    item.appendChild(told);
    item.scrollIntoView({block: "nearest", behavior: still.matches ? "auto" : "smooth"});
    for (const s of r.Steps) {
      const li = document.createElement("li");
      li.dataset.who = s.Who;
      li.innerHTML = `<b>${WHO[s.Who] || ""}</b><p>${esc(s.Text)}</p>`;
      told.appendChild(li);
      li.scrollIntoView({block: "nearest", behavior: still.matches ? "auto" : "smooth"});
      await wait(350);
      await count(s.Block);
      show(s);
      await wait(1100);
    }
    const took = r.Took > 1e6, lost = r.Took < -1e6;
    if (!took && !r.Over) { $("stage").dataset.is = "no"; setTimeout(() => { if ($("stage").dataset.is === "no") $("stage").dataset.is = ""; }, 600); }
    const end = document.createElement("div");
    end.className = "end" + (took ? " took" : ""); end.setAttribute("role", "status");
    end.innerHTML = `<h3>${esc(r.Head)}</h3>${r.Quote ? `<p><q>${esc(r.Quote)}</q></p>` : ""}<p>${esc(r.Why).replace(/10\^(\d+)/g, "10<sup>$1</sup>")}</p>`;
    item.appendChild(end);
    if (r.Txs && r.Txs.length) {
      const more = document.createElement("details");
      more.className = "more";
      more.innerHTML = `<summary>${r.Txs.length > 1 ? "Look at the payments" : "Look at the payment"}</summary>` + r.Txs.map(t =>
        `<div class="tx"><b>${esc(t.What)}</b>${t.Said ? `<code>${esc(t.Said)}</code>` : ""}<code tabindex="0">${esc(t.Hex)}</code></div>`).join("");
      item.appendChild(more);
    }
    end.scrollIntoView({block: "nearest", behavior: still.matches ? "auto" : "smooth"});
    // What came of it stays beside the try.
    const at = b.classList.contains("go") ? item.querySelector("h2") : b;
    at.querySelector(".got")?.remove();
    const got = document.createElement("span");
    got.className = "got" + (took ? " took" : "");
    got.textContent = took ? "+" + coins(r.Took) : lost ? "\u2212" + coins(-r.Took) : "nothing";
    at.appendChild(got);
    if (b.classList.contains("go")) b.textContent = "Again";
    if (r.Over) await ask("").catch(() => {}); // a new vault for the next try
    lock(false);
  }

  for (const b of buttons) b.onclick = () => go(b);
  lock(true);
  $("share").onclick = async () => {
    const at = location.origin + location.pathname;
    try { await navigator.clipboard.writeText(at); $("share").textContent = "Copied"; }
    catch (e) { prompt("The link:", at); }
    setTimeout(() => { $("share").textContent = "Copy the link"; }, 2500);
  };

  // The wallet's program, as web/boot.js loads it. (From the front page the
  // browser has it already.)
  const newest = name => { const l = document.querySelector(`link[rel=preload][href^="${name}?v="]`); return l ? l.getAttribute("href") : name; };
  const ready = new Promise(res => { window.castlekeepLoaded = res; });
  const loader = document.createElement("script");
  loader.src = newest("wasm_exec.js");
  const slow = setTimeout(() => say("Getting the vault ready: a few MB to download the first time…"), 2500);
  const no = e => { clearTimeout(slow); say("The vault didn't load (" + (e && e.message || "no answer") + "). Reload the page to try again.", true); };
  loader.onerror = () => no();
  loader.onload = async () => {
    try {
      const g = new Go();
      let inst;
      try { inst = await WebAssembly.instantiateStreaming(fetch(newest("castlekeep.wasm")), g.importObject); }
      catch (e) {
        const r = await fetch("castlekeep.wasm");
        if (!r.ok) throw new Error("the server said " + r.status);
        inst = await WebAssembly.instantiate(await r.arrayBuffer(), g.importObject);
      }
      g.run(inst.instance).finally(() => { lock(true); no(new Error("it stopped")); });
      await ready;
      const first = await ask("");
      block = first.Before.Block; show(first.Before); $("block").textContent = "Block " + block;
      clearTimeout(slow); say("Pick a way in."); lock(false);
    } catch (e) { no(e); }
  };
  document.head.appendChild(loader);
})();
