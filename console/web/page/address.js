// Which page the address asks for (#/trade), before anything shows.
document.body.dataset.page = (location.hash.replace(/^#\/pay\?.*/, "#/wallet").match(/^#\/(trade|vault|wallet|history|account)\b/) || [0, "home"])[1];
