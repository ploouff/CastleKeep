  // The website's front page, and the payment that a link in the address asks for.
  // What Castlekeep is, for someone new to the website (web/front.html, which
  // the server puts into the page: app_front.go). The extension has none.
  const COINS = {btc: "Bitcoin", ltc: "Litecoin", eth: "Ethereum", pol: "Polygon", base: "Base", bnb: "BNB Chain", avax: "Avalanche", sol: "Solana"};
  // newcomer: nothing in this browser says that a wallet was ever open here
  // (ck-notice is there from the first wallet on, and stays after signing out).
  function newcomer() {
    try {
      for (let i = 0; i < localStorage.length; i++) if (/^(castlekeep:|ck-(wallet|account|notice)$)/.test(localStorage.key(i))) return false;
      return true;
    } catch (e) { return false; }
  }
  function front() {
    const t = $("ckFront");
    if (EXT || !t || $("fpPage")) return;
    document.body.appendChild(t.content.cloneNode(true));
    const page = $("fpPage"), rest = [...document.body.children].filter(e => e !== page && !e.inert);
    for (const e of rest) e.inert = true; // the Tab key stays on this page
    const shots = () => { for (const i of page.querySelectorAll("[data-shot]")) i.src = `front-${i.dataset.shot}-${document.documentElement.dataset.theme === "dark" ? "dark" : "light"}.webp`; };
    shots();
    askedFor($("fpAsk"), " Create an account or sign in to pay it.");
    addEventListener("ck-theme", shots);
    let timer = 0;
    const close = to => {
      clearInterval(timer);
      removeEventListener("ck-theme", shots);
      page.remove();
      for (const e of rest) e.inert = false;
      tab(to);
      if (!booted) say(LOADING, "busy"); else if (bootNo) say(bootNo, "bad");
    };
    for (const b of page.querySelectorAll("[data-fp]")) b.onclick = () => close(b.dataset.fp);
    // The drawing: what opens the vault, in three cases.
    const picks = [...page.querySelectorAll("button[data-now]")];
    const pick = b => { for (const x of picks) { x.setAttribute("aria-checked", String(x === b)); x.tabIndex = x === b ? 0 : -1; } $("fpDraw").dataset.now = b.dataset.now; };
    pick(picks[0]);
    picks.forEach((b, i) => {
      b.onclick = () => pick(b);
      b.onkeydown = e => {
        const step = {ArrowDown: 1, ArrowRight: 1, ArrowUp: -1, ArrowLeft: -1}[e.key];
        if (!step) return;
        e.preventDefault();
        const next = picks[(i + step + picks.length) % picks.length];
        pick(next); next.focus();
      };
    });
    const load = () => { if (!document.hidden) prices().catch(() => {}); };
    load();
    timer = setInterval(load, 30000);
    page.focus();
  }
  // askedFor says which payment the link in the address asks for
  // (wallet/requests.go): it waits there until a wallet is open.
  function askedFor(p, then) {
    const l = p && payLink(location.hash);
    if (!l) return;
    const who = document.createElement("b"), what = document.createElement("b");
    who.textContent = l.to.length > 24 ? l.to.slice(0, 10) + "…" + l.to.slice(-6) : l.to;
    what.textContent = /^usd/.test(l.coin) ? "$" + l.amount : (l.amount + " " + l.coin.toUpperCase()).trim();
    p.append(who, l.amount ? " asks for " : " asks for a payment", ...(l.amount ? [what] : []), (l.text ? " (" + l.text + ")" : "") + "." + then);
    p.hidden = false;
  }
  // prices fills the front page's list; without an answer it stays away.
  async function prices() {
    const r = await realFetch("exchange/v1/markets", {method: "POST", headers: {"Content-Type": "application/json"}, body: "{}"});
    if (!r.ok) return;
    const list = ((await r.json()).Coins || []).filter(c => COINS[c.Chain] && c.Price > 0);
    if (!$("fpCoins") || !list.length) return;
    $("fpCoins").innerHTML = list.map(c => {
      const now = c.Price / 1e6, ch = c.Open24 > 0 ? (c.Price / c.Open24 - 1) * 100 : 0;
      const p = "$" + now.toLocaleString("en-US", now >= 1 ? {minimumFractionDigits: 2, maximumFractionDigits: 2} : {maximumSignificantDigits: 4});
      const up = ch >= 0, way = Math.abs(ch) < .005 ? "" : ` <span class="${up ? "up" : "down"}"><span class="vh">${up ? "up" : "down"}</span><span aria-hidden="true">${up ? "▲" : "▼"}</span> ${Math.abs(ch).toFixed(2)}%</span>`;
      return `<li><span class="fp-ic">${coinIcon(c.Chain, 32)}</span><b>${COINS[c.Chain]}</b><span>${p}${way}</span></li>`;
    }).join("");
    $("fpPricesN").textContent = list.every(c => c.Live) ? "Real-world prices, with the change over 24 hours. The coins you trade here are test coins." : "Test prices, with the change over 24 hours.";
    $("fpPrices").hidden = false;
  }
