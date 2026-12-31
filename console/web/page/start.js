// Last: everything above is there, so the page starts asking the wallet.

if (window.castlekeepBrowser) pollBackup();
// The server's privacy page, terms and licences (app_papers.go).
if (window.castlekeepBrowser) {
  const ext = window.castlekeepExtension;
  $("setPapers").hidden = false;
  for (const a of $("setPapers").querySelectorAll("a")) { a.href = (ext ? ext.server + "/" : "") + a.getAttribute("href"); a.target = "_blank"; a.rel = "noopener"; }
}
if (window.castlekeepBrowser) pollUser();
pollReserves();
pollWatch();
pollAnnounce();
renderNews();
loadAlerts();
setTools(tools);
showPage();

Promise.all([pollChains(), askEx()]).then(() => { if (manyEx()) askEx(); loadAccount(); poll(); pollChart(); pollHistory(); pollMarkets(); pollOrders(); }); 
pollAccount();
