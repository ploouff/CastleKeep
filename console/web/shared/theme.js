// Light or dark colours: "ck-theme" in this browser (light, dark, or none =
// follow the computer's own setting). Set before the page draws.
(() => {
  const root = document.documentElement, dark = matchMedia("(prefers-color-scheme: dark)");
  const pick = () => { let t = ""; try { t = localStorage.getItem("ck-theme") || ""; } catch (e) {} return t === "light" || t === "dark" ? t : "auto"; };
  const apply = () => { const t = pick(); root.dataset.theme = t === "auto" ? (dark.matches ? "dark" : "light") : t; dispatchEvent(new Event("ck-theme")); };
  apply();
  dark.addEventListener("change", apply);
  addEventListener("storage", e => { if (e.key === "ck-theme") apply(); });
  window.ckTheme = {pick, set(t) { try { if (t === "auto") localStorage.removeItem("ck-theme"); else localStorage.setItem("ck-theme", t); } catch (e) {} apply(); }};
})();
