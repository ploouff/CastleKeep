// The operator's two pages (exchange.html, tower.html): asking their program, the
// menu, long lists, what was refused lately, messages to the operator, the
// page's own link, and the light/dark button. Each page has operator(what, body),
// which asks for one of its program's operator things, and refreshOperator().

// On a shared server the page's address carries the operator's token
// (?token=...), and the page may sit under a path (/exchange/), so the
// requests go relative to it.
const adminToken = new URLSearchParams(location.search).get("token") || "";
async function post(path, body) {
  const r = await fetch(path.replace(/^\//, ""), {method: "POST", headers: {"Content-Type": "application/json", "X-Castlekeep-Admin": adminToken}, body: JSON.stringify(body || {})});
  const j = await r.json();
  if (!r.ok) { const e = new Error(j.Error || r.statusText); e.answered = true; e.link = r.status === 403; throw e; }
  return j;
}

// The menu: the end of the address says which page is open (#/funds), so Back, a
// reload and a bookmark keep the place (and the token before it).
const PAGES = [...document.querySelectorAll("#pages a")].map(a => a.dataset.page);
let pageNow = "";
function showPage() {
  const p = (location.hash.match(/^#\/(\w+)$/) || [])[1], page = PAGES.includes(p) ? p : "overview";
  document.body.dataset.page = page;
  for (const a of document.querySelectorAll("#pages a"))
    if (a.dataset.page === page) a.setAttribute("aria-current", "page"); else a.removeAttribute("aria-current");
  if (page !== pageNow) scrollTo(0, 0);
  pageNow = page;
}
addEventListener("hashchange", showPage);
showPage();

// longList draws a list of any length: 50 rows, then "Show more", and its Find
// box picks the rows that have those words in them. drawLists (each page's)
// draws the page's lists again.
const rowsShown = {}; // how many rows of each list, once Show more was pressed
const longList = (id, all, words, row, none) => {
  const find = $(id + "Find"), ask = find.value.trim().toLowerCase(), most = rowsShown[id] || 50;
  const list = ask ? all.filter(x => words(x).toLowerCase().includes(ask)) : all;
  find.parentElement.hidden = all.length < 10 && !ask;
  setHTML(id, list.slice(0, most).map(row).join("") || (!ask ? none : none.startsWith("<tr") ? `<tr><td colspan="9" class="muted">Nothing in this list has that in it.</td></tr>` : `<p class="muted">Nothing in this list has that in it.</p>`));
  setHTML(id + "More", list.length > most ? `<button class="btn" data-more="${id}">Show more</button> <span class="muted">${most} of ${list.length}</span>` : "");
};
document.addEventListener("click", e => {
  const b = e.target.closest("[data-more]");
  if (b) { rowsShown[b.dataset.more] = (rowsShown[b.dataset.more] || 50) + 50; drawLists(); }
});

// Refused lately, messages to the operator, and this page's link
// (door/odd.go, health/tell.go).
let oddAll = false, linkSure = 0;
function renderOperator(v) {
  const at = s => new Date(s * 1000).toLocaleString([], {day: "numeric", month: "short", hour: "2-digit", minute: "2-digit"});
  const odd = v.Refused || [], t = v.Tell || {};
  $("oddPanel").hidden = $("tellPanel").hidden = false;
  $("linkPanel").hidden = !v.Shared;
  setHTML("odd", odd.slice(0, oddAll ? odd.length : 10).map(o => `<tr><td style="white-space:nowrap">${esc(at(o.Last))}</td><td style="min-width:150px">${esc(o.What)}</td><td>${o.Times.toLocaleString("en-US")}</td>
    <td class="mono">${esc((o.Who || []).join(", "))}${o.More ? ` and ${o.More} more` : ""}</td><td class="mono">${o.From ? esc(o.From) : "this computer"}</td></tr>`).join("")
    || `<tr><td colspan="5" class="muted">Nothing.</td></tr>`);
  $("oddMore").hidden = oddAll || odd.length <= 10;
  $("tellTest").hidden = $("tellOff").hidden = !t.On;
  $("tellNow").textContent = !t.On ? "Off." : `On, through ${t.Where}.${t.Last ? ` Last message: ${at(t.Last)}.` : ""}${t.Err ? ` The last try didn't get through: ${t.Err}.` : ""}`;
}
document.addEventListener("click", async e => {
  const b = e.target.closest("button");
  if (!b || !/^(oddMore|tell(Set|Test|Off)|linkNew)$/.test(b.id)) return;
  if (b.id === "oddMore") { oddAll = true; refreshOperator(); return; }
  if (b.id === "linkNew" && linkSure < Date.now()) { // a second click within 4 s
    linkSure = Date.now() + 4000;
    b.textContent = "Click again: the old link stops working";
    setTimeout(() => { b.textContent = "Make a new link"; }, 4000);
    return;
  }
  const out = $(b.id === "linkNew" ? "linkNow" : "tellNow");
  b.disabled = true;
  out.textContent = b.id === "tellOff" ? "" : "Working…";
  try {
    if (b.id === "linkNew") {
      const r = await operator("newlink", {});
      location.replace("?token=" + encodeURIComponent(r.Token) + location.hash);
      return;
    }
    await operator("tell", {Op: b.id.slice(4).toLowerCase(), To: $("tellTo").value});
    $("tellTo").value = "";
    refreshOperator();
  } catch (err) { out.textContent = err.message; }
  b.disabled = false;
});

// The light/dark button (ckTheme is the script at the top of the page).
const themeWords = {auto: ["◐", "Auto", "Colours follow your computer's setting. Click for light."], light: ["☀", "Light", "Light colours. Click for dark."], dark: ["☾", "Dark", "Dark colours. Click to follow your computer's setting again."]};
function renderTheme() {
  const b = $("themeBtn"), [icon, name, what] = themeWords[ckTheme.pick()];
  b.innerHTML = `<span aria-hidden="true">${icon}</span> ${name}`;
  b.title = what; b.setAttribute("aria-label", "Colours: " + what);
}
$("themeBtn").onclick = () => ckTheme.set({auto: "light", light: "dark", dark: "auto"}[ckTheme.pick()]);
addEventListener("ck-theme", renderTheme);
renderTheme();
