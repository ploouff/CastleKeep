// Castlekeep browser extension: opens the full page in a tab, or shows the tab
// it's already open in. The button in the browser's toolbar opens the small
// window (extension-small.js), which asks for this. This part has no access to
// any page you visit.
"use strict";
async function show(to) {
  const page = chrome.runtime.getURL("index.html"), {key, chain, at} = to || {};
  try {
    const open = (await chrome.runtime.getContexts({contextTypes: ["TAB"]})).find(c => c.documentUrl.split(/[?#]/)[0] === page);
    if (open) {
      await chrome.tabs.update(open.tabId, {active: true});
      await chrome.windows.update(open.windowId, {focused: true});
      if (at) { const line = new BroadcastChannel("castlekeep"); line.postMessage({op: "go", key, chain, at}); line.close(); }
      return;
    }
  } catch (e) {}
  await chrome.tabs.create({url: "index.html" + (chain ? "?chain=" + encodeURIComponent(chain) : "") + (at ? "#/" + at : "")});
}
chrome.runtime.onMessage.addListener((m, from, answer) => {
  if (!m || !m.show || from.id !== chrome.runtime.id) return;
  show(m.show).finally(() => answer(true));
  return true; // (the answer comes later)
});
chrome.runtime.onInstalled.addListener(d => { if (d.reason === "install") show(); });
