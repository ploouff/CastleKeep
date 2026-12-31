// Home: what's new in Castlekeep. For an update worth telling people about, add an
// entry with a higher id at the top of NEWS.

// ------------------------------------------------------------------ what's new
// After an update, people who used this page before see what changed, once
// (until they press Got it). The newest entry first; id goes up with each.
// Someone opening the page for the first time sees none of it.
const NEWS = [
  {id: 25, when: "December 2026", items: [
    "<b>What the server keeps about you.</b> The new pages <b>Privacy</b> and <b>Terms</b> say it in plain words. They are in the settings.",
    "<b>Easier without a mouse, or with weak eyes.</b> The Tab key now reaches everything, also the prices in the order book, and stays where you are when the page changes. Boxes to type in have a clearer edge.",
  ]},
  {id: 24, when: "December 2026", items: [
    "<b>Recovery codes work once.</b> If you ever sign in with your recovery code, you get a new one straight away, and the old one stops working. The one you have now still works.",
    "<b>Trades carry on after a server problem.</b> If the exchange has to go back to an older copy of its records, your wallet shows it your newest balance by itself.",
  ]},
  {id: 23, when: "December 2026", items: [
    "<b>Buy regularly.</b> On the <b>Trade</b> page your wallet can buy a coin for the same amount every day, week, two weeks or month. You can set the highest price it may pay. It buys while your wallet is open, or as soon as you open it.",
    "<b>More watchtowers.</b> On the <b>Account</b> page you can add up to four besides the server's own, a friend's for example. They get none of your keys, and they can only act for you.",
    "<b>The browser extension keeps watch too.</b> While your wallet is closed, it looks every ten minutes whether somebody is closing your vault, and tells you. The extension doesn't change by itself: download it again with <b>Get it</b>.",
    "<b>Holes closed.</b> A long search through all the code found several ways to cheat, on both sides: a swap that gave away the exchange's coins, and an exchange that filled limit orders you had already cancelled, among others. All that were found are fixed.",
    "<b>No trades on an old price.</b> If the real-world price hasn't come in for five minutes, the exchange waits for it before it trades.",
  ]},
  {id: 22, when: "December 2026", web: true, items: [ // (only the website has that page)
    "<b>Try to rob a vault.</b> On <a href=\"rob\" target=\"_blank\" rel=\"noopener\">a page of its own</a> you run a crooked exchange and try to get at somebody's bitcoin. It runs the real programs with practice coins, and one way works if nobody is watching. No account needed, so you can send the link to anyone.",
  ]},
  {id: 21, when: "December 2026", items: [
    "<b>No fee you didn't ask for.</b> An exchange could add its own coins to a vault without being asked and, once the wallet was opened again, take a 0.2% fee for it. Your wallet now pays only for what you asked for, and tells you if an exchange tries.",
  ]},
  {id: 20, when: "December 2026", items: [
    "<b>Ask a friend for money.</b> <b>Request a payment</b> on the <b>Wallet</b> page makes a link and a QR code with your name, the coin, the amount and what it's for. Your friend opens it and everything is filled in; nothing is sent until they press <b>Send</b>.",
    "<b>See who paid you.</b> When a friend pays you by username, you get a message with their name and what it's for, and <b>History</b> keeps it. The one who pays decides whether to say so.",
    "<b>Room for more people.</b> The server takes 1,000 people now instead of 100, and stays quick when many come at once.",
  ]},
  {id: 19, when: "December 2026", items: [
    "<b>Pay a friend by username.</b> On the <b>Wallet</b> page you can type a friend's username instead of a long address. They turn it on first, on their <b>Account</b> page (everyone signed in on this server can then see their addresses). The first time, your wallet shows a check code your friend can read to you, and it stops if the name ever leads to another wallet.",
    "<b>Dollars on Base and Solana.</b> A dollar vault can be on Ethereum, Base or Solana now, each with its own network fee. Buy coins with any of them, or get paid into one.",
    "<b>The page opens faster.</b> The first visit downloads about half as much as before, and later visits nothing that hasn't changed.",
    "<b>Bug fixes,</b> among them: prices and fees are rounded up to a whole cent now, so a very small trade no longer costs nothing.",
  ]},
  {id: 18, when: "December 2026", items: [
    "<b>Buy a coin with only dollars.</b> Opening a vault takes a little of the coin itself, so a new wallet had to find some first. Now the exchange sends that bit when you buy, and its price comes out of your dollars. You see what it costs before you press the button, and what isn't used stays in your wallet.",
    "<b>A fee on trades.</b> Exchanges here can take a small fee now, usually 0.5% when you buy, sell or swap and 0.1% on limit orders. It has its own line next to the total before you press the button, and your wallet never pays more than it showed. It's in test dollars, like everything else.",
  ]},
  {id: 17, when: "December 2026", items: [
    "<b>Swap into any coin.</b> You don't need a vault of the coin you want any more: one button opens it, gets the exchange's coins into it, and then swaps. Your own coin is only touched at the very end.",
    "<b>The browser extension</b> has a <b>Swap</b> button in its small window, and price alerts there too. It tells you when an order fills or a price is reached, also with Castlekeep closed, as long as the browser is running. Switch that off under <b>Settings</b>. The extension doesn't change by itself: download it again with <b>Get it</b>.",
  ]},
  {id: 16, when: "December 2026", items: [
    "<b>Solana.</b> A new coin on its public test network, devnet: receive, send, lock, buy and sell, like the others. Your wallet has an address for it already; free test SOL comes from faucet.solana.com.",
    "<b>You stay signed in while the server is updated.</b> Opening your wallet at that moment used to sign you out. The last prices stay on the page meanwhile, too.",
    "<b>The browser extension's small window</b> takes longer PINs, reads amounts with a comma, and says when there's a new version. The extension doesn't change by itself: download it again from the <b>Account</b> page's link on the website, or with <b>Get it</b>.",
  ]},
  {id: 15, when: "December 2026", items: [
    "<b>A small window for the browser extension.</b> Press its button in the browser's toolbar: your money, the coins and their charts, and buying, selling, sending and receiving. The arrow at its top opens the full page. A buy carries on if you close the window.",
    "<b>A cleaner look.</b> With <b>Test tools</b> off, the pages show prices, amounts and buttons, and what a button is about to cost. The explanations come back when you turn Test tools on, in the settings.",
  ]},
  {id: 14, when: "December 2026", items: [
    "<b>Limit orders with your dollar vault.</b> Under <b>Pay with</b> or <b>Get paid in</b>, pick your dollar vault for a limit order too, not only for Trade now.",
    "<b>Dollars can be sent out</b> to another address, on the <b>Wallet</b> page, like any other coin.",
    "<b>The wallet as a browser extension</b> for Chrome, Edge and Brave on a computer. Its code stays on your computer, so the server can't change it. The link is on the <b>Account</b> page.",
    "<b>Swaps and trades are safer.</b> A trade that both sides have to sign can't leave one of them out of pocket any more, and your watchtower also answers in the last moments of an exit.",
    "<b>Much faster with many friends online.</b> If one network stops answering, the other coins carry on as usual.",
  ]},
  {id: 13, when: "December 2026", items: [
    "<b>Dollars in a vault.</b> Under <b>Trade</b>, the new <b>Dollars</b> tab moves cash from the exchange into a vault of your own. Buy coins straight from it, or get paid into it when you sell. If the exchange disappears you can still get them out. They're test dollars, like the rest.",
    "<b>A cleaner page.</b> With <b>Test tools</b> off (in Settings) the page is short and tidy. Turn it on to get every explanation and test button back.",
    "<b>PIN lock.</b> In Settings, for wallets in the browser: your wallet asks for a PIN when it opens, or after a while without use.",
    "<b>Delete your account</b> in Settings, with everything the server keeps for it.",
    "Messages from whoever runs the exchange, for example before a restart, show at the top of the page.",
    "Fixed: the price chart of a second exchange had no history.",
  ]},
  {id: 12, when: "December 2026", items: [
    "<b>Coins in an open order stay set aside for it.</b> Trade now, swaps and buying-capacity fees no longer use them, so an order can always be filled. Cancel the order to free them.",
    "<b>Open orders end when their vault closes</b> or you request an exit, with a message.",
    "<b>You can open a new vault right after an exit.</b> Your wallet keeps looking after the last one until your share of it has arrived, and tells you when it has.",
    "Payments, deposits and settlements are written down before they're sent, so your wallet still knows about them if it's closed at that moment or the network doesn't answer.",
    "<b>An older backup catches up.</b> Your wallet asks the exchange what it missed and checks it. Before, a copy from before your last trades couldn't trade or settle.",
    "<b>Buying capacity is checked more strictly.</b> Your wallet looks at the exchange's coins before it signs, and trades only once its own node sees them in a block. If they never come, you can still exit.",
    "<b>With an account, the server's copy is brought up to date before each trade,</b> so signing in on another device always has your last trade. If that copy can't be updated, nothing is signed and a message says so.",
  ]},
  {id: 11, when: "December 2026", items: [
    "<b>Your wallet can use several exchanges.</b> Where there's more than one, the Trade page shows what your amount costs or brings in at each of them, fees included, with the best one marked. Tick <b>Pick the best price for me</b> and it chooses by itself.",
    "Your coins stay in one wallet. At each exchange you have a separate vault, cash and orders. If one stops answering, you carry on at another, and can still take your coins out of the vault at the one that's gone.",
  ]},
  {id: 10, when: "December 2026", items: [
    "<b>The wallet in the top corner</b> shows the dollars you have on the exchange, on every page. Press it to <b>Add test funds</b>.",
    "<b>The gear beside it</b> has the settings: colours, notifications, the getting-started guide and Test tools. <b>Sign out</b> is in there now too.",
  ]},
  {id: 9, when: "December 2026", items: [
    "<b>Buying coins is one step now</b>: on the Trade page, choose Buy, type how much you want and press the button. You don't have to lock coins and ask for \"buying capacity\" first: your wallet does whatever is missing, and shows how far it is.",
    "Before you press it you see each step and what it costs, and you set the most you'll pay. You can stop it at any time before the trade itself.",
  ]},
  {id: 8, when: "December 2026", items: [
    "<b>Deposits on Ethereum and the other EVM networks open by themselves again</b>: a vault could stay on \"Deposit waiting for a block\" for good, although its block had come. Vaults that were stuck like that open now.",
    "If a vault can't open, its card says why, and <b>Request exit</b> works from there too.",
  ]},
  {id: 7, when: "December 2026", items: [
    "<b>Indicators on the price chart</b>: switch on moving averages, Bollinger bands and RSI above the chart. Each one says what it shows.",
    "<b>Trades that get interrupted finish by themselves</b>: if the exchange's answer gets lost, or a program stops half way, your wallet asks again until the trade is done, and tells you. Until then it says so next to the buttons.",
  ]},
  {id: 6, when: "December 2026", items: [
    "<b>Your vault is on the Trade page now</b>: a small card above Buy and sell, with Settle, Request exit and the exit clock when you need it.",
    "The rest of it (states you've signed, scripts, what's exposed, your watchtower) is folded under <b>Vault details</b> at the bottom of Trade, next to <b>Activity and transactions</b>.",
  ]},
  {id: 5, when: "December 2026", items: [
    "<b>Castlekeep is in pages now</b>, instead of one long page: Home, Trade, Wallet, History and Account. The menu is at the top on a computer and at the bottom on a phone.",
    "Your coins and cash, Markets and All your orders are on <b>Home</b>. Passwords, two-step sign-in, backups and Proof of reserves are on <b>Account</b>.",
    "In the browser wallet, <b>Sign out</b> is at the top of every page now, also for a wallet without an account (that one stays in this browser, under No account).",
  ]},
  {id: 4, when: "December 2026", items: [
    "<b>Send coins out</b>: on the Wallet page, send coins to a friend, back to a faucet or to another wallet. <b>Check</b> shows the network fee before anything is sent.",
    "<b>Two-step sign-in</b> for accounts: on the Account page, link an authenticator app on your phone, so signing in on another device needs a 6-digit code as well as your password.",
  ]},
  {id: 3, when: "December 2026", items: [
    "<b>All your orders</b> in one list, under Markets: the open and waiting orders on every coin, with Edit and Cancel.",
    "<b>Favourites</b> in Markets: ☆ keeps a coin at the top (it comes with your account to another device). Click a column's name, such as <i>24 hours</i>, to sort by it.",
    "When Castlekeep is updated, a bar at the top says so: <b>Reload now</b> gets the new version.",
  ]},
  {id: 2, when: "December 2026", items: [
    "<b>Markets</b>: every coin's last 24 hours in one list, and each coin's 24-hour change on the Home page.",
    "<b>Orders that expire</b>: in the limit order form, pick how long an order stays (an hour, a day, a week or until a time you pick), or <i>Fill now, cancel the rest</i>.",
    "<b>Edit an order</b>: change the price or amount of a waiting order from Your orders, in one step.",
    "<b>Depth chart</b> under the price chart: how much is waiting to buy and to sell at each price.",
    "<b>Price alerts</b> are kept in your wallet now, so they come with your account to another device.",
    "<b>Light or dark</b>: pick it with the ◐ button at the top, beside Test tools (until you do, it follows your computer).",
    "Have a wallet from before accounts? <b>Make this wallet an account</b> on the Account page gives it a username, a password and Sign out.",
  ]},
];
function renderNews() {
  let seen = 0, before = false;
  try {
    seen = +localStorage.getItem("ck-news-seen") || 0;
    // Used this page before (anything of ours kept here)? Else it's all new anyway.
    for (let i = 0; i < localStorage.length; i++) { const k = localStorage.key(i); if (/^(ck-|castlekeep:)/.test(k) && k !== "ck-news-seen") before = true; }
  } catch (e) { return; }
  const news = NEWS.filter(n => !n.web || window.castlekeepBrowser), latest = news[0].id;
  if (!seen && !before) { try { localStorage.setItem("ck-news-seen", latest); } catch (e) {} return; }
  const fresh = news.filter(n => n.id > seen).slice(0, 2);
  if (!fresh.length) return;
  const el = $("news");
  const list = fresh.map(n => `<ul>${n.items.map(i => `<li>${i}</li>`).join("")}</ul>`).join(""), ok = `<button class="btn mini" type="button" id="newsOk">Got it</button>`;
  el.classList.toggle("brief", !tools);
  el.innerHTML = tools ? `<h2 id="news-h">What's new<span class="when">${esc(fresh[0].when)}</span></h2>${list}${ok}`
    : `<details><summary id="news-h">What's new<span class="when">${esc(fresh[0].when)}</span></summary>${list}${ok}</details>`;
  if (window.castlekeepExtension) for (const a of el.querySelectorAll('a[href="rob"]')) a.href = window.castlekeepExtension.server + "/rob";
  el.hidden = false;
  $("newsOk").onclick = () => { try { localStorage.setItem("ck-news-seen", latest); } catch (e) {} el.hidden = true; };
}
