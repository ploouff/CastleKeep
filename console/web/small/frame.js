  // Small window: its frame, going from page to page, and drawing only what changed.
  // put only touches what changed, never under a pressed button (the click
  // would be lost), and keeps the keyboard where it was.
  let down = false;
  addEventListener("pointerdown", () => { down = true; });
  for (const k of ["pointerup", "pointercancel"]) addEventListener(k, () => { down = false; });
  function put(el, html) {
    if (!el || el._html === html || down) return;
    const on = [...el.querySelectorAll("button,select,input")].indexOf(document.activeElement);
    el._html = html; el.innerHTML = html;
    const b = on >= 0 && el.querySelectorAll("button,select,input")[on];
    if (b) b.focus();
  }
  const part = name => main.querySelector(`[data-p="${name}"]`);
  const door = `<svg class="door" viewBox="0 0 32 32" aria-hidden="true"><rect x="2" y="4" width="28" height="24" rx="5" fill="#2D5D4C"/><circle cx="16" cy="16" r="5.5" fill="none" stroke="#fff" stroke-width="2.5"/><path d="M16 7.5v3M16 21.5v3M7.5 16h3M21.5 16h3" stroke="#fff" stroke-width="2.5"/></svg>`;

  // stage shows the right thing for how the wallet is: its pages when it's
  // open, else what it needs (again: only the text may have changed).
  let wrong = ""; // what was wrong with the PIN typed here
  function stage(again) {
    const s = !X.server || !W.key ? "none" : host ? host.state : "opening", cached = s === "opening" && !!acct;
    $("lock").hidden = !(s === "open" && host.pinOn);
    $("full").hidden = false;
    if (s === "open" || cached) {
      $("nav").hidden = false;
      if (stage.now !== "wallet") { stage.now = "wallet"; go(view); } else if (cached) draw();
      main.classList.toggle("old", old);
      line();
      return;
    }
    line();
    $("nav").hidden = true; $("back").hidden = true; main.classList.remove("old");
    $("title").textContent = "Castlekeep";
    const text = host && host.text || (s === "pin" || s === "locked") && wrong || "";
    if (again && stage.now === s) { const p = part("say"); if (p) p.textContent = text || p.dataset.d || ""; return; }
    stage.now = s;
    const say = d => `<p class="muted" data-p="say" data-d="${esc(d)}" role="status">${esc(text || d)}</p>`;
    const page = `<button class="btn${s === "none" || s === "out" ? " primary" : ""}" type="button" data-do="full">${s === "none" ? "Set up" : "Open the full page"}</button>`;
    if (s === "pin" || s === "locked") {
      clear();
      main.innerHTML = `<div class="mid">${door}<h2>${esc(host.name || W.name)}</h2><form data-form="pin"><label for="pin">PIN</label>
        <div class="field"><input id="pin" type="password" autocomplete="off" spellcheck="false" autocapitalize="off" maxlength="64"></div>
        <p class="why bad" data-p="say" role="status">${esc(text)}</p><button class="btn primary block">Unlock</button></form>
        <button class="link" type="button" data-do="full">Forgot your PIN?</button></div>`;
      $("pin").focus();
      return;
    }
    main.innerHTML = `<div class="mid">${door}` + ({
      none: `<h2>${W.key ? "Choose your server" : "Set up your wallet"}</h2><p class="muted">Test networks only: the coins have no value.</p>${page}`,
      opening: `<h2>${esc(W.name)}</h2>${say("Opening your wallet…")}`,
      busy: `<h2>Open in a tab</h2>${say("")}${page}`,
      out: `<h2>Signed out here</h2>${say("Your account was signed in on another device.")}${page}`,
    }[s] || `<h2>Couldn't open your wallet</h2>${say("")}<button class="btn primary" type="button" data-do="again">Try again</button>${page}`) + `</div>`;
  }

  // ------------------------------------------------------------- the pages
  function go(v) {
    if (timer) clearTimeout(timer);
    if (v.chain && (!snap || snap.chain.id !== v.chain)) snap = null;
    view = v; form = {};
    const c = v.chain ? chainOf(v.chain) : null, top = v.name === "home" || v.name === "activity";
    $("title").textContent = v.name === "home" ? (host && host.name || W.name) : v.name === "activity" ? "Activity"
      : v.name === "pick" ? {buy: "Buy", sell: "Sell", swap: "Swap", send: "Send", get: "Receive"}[v.next] : ({coin: "", buy: "Buy ", sell: "Sell ", swap: "Swap ", send: "Send ", get: "Receive ", alert: "Price alert: "}[v.name]) + (v.name === "coin" ? nameOf : plainName)(v.chain);
    $("back").hidden = top;
    for (const b of $("nav").children) b.dataset.go === (v.name === "activity" ? "activity" : "home") ? b.setAttribute("aria-current", "page") : b.removeAttribute("aria-current");
    main.innerHTML = pages[v.name].html(c);
    for (const el of main.querySelectorAll("[data-p]")) el._html = null;
    main.scrollTop = 0;
    draw();
    refresh(true);
    const f = main.querySelector("[autofocus]");
    if (f) f.focus(); else if (!top) main.focus();
  }
  function draw() { if (stage.now === "wallet") { pages[view.name].draw(view.chain ? chainOf(view.chain) : null); main.classList.toggle("old", old); line(); } }
  const back = () => go(view.name === "coin" || view.name === "pick" ? {name: "home"} : view.from || {name: "home"});

  const acts = id => `<div class="acts">${[["buy", "Buy", "M12 5v14M5 12h14"], ["sell", "Sell", "M5 12h14"], ["swap", "Swap", "M4 8h15M15 4l4 4-4 4M20 16H5M9 12l-4 4 4 4"], ["send", "Send", "M7 17L17 7M9 7h8v8"], ["get", "Receive", "M17 7L7 17M15 17H7V9"]]
    .map(([k, t, d]) => `<button type="button" data-act="${k}"${id ? ` data-chain="${esc(id)}"` : ""}><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="${d}"/></svg>${t}</button>`).join("")}</div>`;
  const seg = (name, list, on, cls) => `<div class="seg ${cls || ""}" role="group">${list.map(([k, t, small]) => `<button type="button" data-${name}="${esc(k)}" aria-pressed="${k === on}">${t}${small ? `<small>${small}</small>` : ""}</button>`).join("")}</div>`;
  const facts = list => list.filter(Boolean).map(([k, v]) => `<dt>${k}</dt><dd>${v}</dd>`).join("");
  const blocks = (c, n) => !n ? "" : !isPublic(c) ? `${n} block${n === 1 ? "" : "s"}` : c.signet ? `about ${n * 10} minutes` : "under a minute";
