// Castlekeep browser extension: its button in the browser's toolbar opens the
// wallet in a tab, or shows the tab it's already open in. This part has no
// access to any page you visit.
"use strict";
async function show() {
  try {
    const [open] = await chrome.runtime.getContexts({contextTypes: ["TAB"]});
    if (open) {
      await chrome.tabs.update(open.tabId, {active: true});
      await chrome.windows.update(open.windowId, {focused: true});
      return;
    }
  } catch (e) {}
  await chrome.tabs.create({url: "index.html"});
}
chrome.action.onClicked.addListener(show);
chrome.runtime.onInstalled.addListener(d => { if (d.reason === "install") show(); });
