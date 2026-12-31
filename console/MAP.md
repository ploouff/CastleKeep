# Where everything is

Castlekeep's programs are made of parts, each in a folder of its own. A part can only use
what another one shows it, and only the parts below may use each other. A shortcut past
that doesn't build, or fails a test (`walls_test.go`, which also reads this page: a file
that's missing here, or a rule here that the code breaks, fails it too).

Test networks only, and nobody independent has checked this code.

## The parts

From the bottom up. A part may use the ones in the last column, and no others.

| Part | What it is | Uses |
| --- | --- | --- |
| `basics` | Prices, amounts, texts, keys, and everything about secrets (`basics/secret.go`) | nethttp |
| `talk` | What the programs say to each other: every request and answer, and nothing that acts on them | basics |
| `store` | Saved files: whole, only the changes, daily copies, with a password or a PIN | basics |
| `door` | The way in: which web pages may ask, signed requests, the operator's token, limits, what was refused | basics nethttp talk |
| `nodes` | The networks: asking the nodes, sending, fees, the contracts, a program's own coins | basics contract door nethttp store talk |
| `rules` | **What's safe to sign or to take from the other side**, and how vaults are built | basics nodes talk |
| `health` | How the computer and the networks are doing, and telling the operator | basics nodes |
| `demo` | The all-in-one console: both sides in one program | basics nodes rules store talk |
| `web` | The pages, put together from their pieces | nothing |
| `watchtower` | The watchtower, and the accounts and copies it keeps | basics door health nethttp nodes rules store talk |
| `exchange` | The exchange | basics door health nethttp nodes rules store talk |
| `wallet` | Your wallet | basics door nethttp nodes rules store talk |
| `.` | This folder: starting the programs and showing the pages. The only one that knows all of them | basics demo door exchange health nethttp nodes store talk wallet watchtower web |

The exchange, the wallet and the watchtower can't use each other: what one knows of another
is what came over the line, and the rules decide whether to believe it.

`doors.txt` lists every name that the rules, the exchange, the wallet and the watchtower show
the other parts. If a change opens a new one, a test says so. Look at whether it should be
open, and then write the list again (Command Prompt, from this folder):

```
set CASTLEKEEP_DOORS=write
go test -run TestDoors .
set CASTLEKEEP_DOORS=
```

## To change something about safety

| What | Go to | Then run (`go test`...) |
| --- | --- | --- |
| Who has to have signed what, before a side signs, gives up a secret or lets go of coins | `rules/btc.go` (Bitcoin, Litecoin), `rules/evm.go` (the contracts, Solana) | `-run "TestBitcoinHammer\|TestSplit\|TestAttack" .` |
| How a trade changes who owns what; the worst price an order takes | `rules/rules.go` | `./rules`, `-run "TestBook\|TestSwap" .` |
| The fee's sums, and what the wallet accepts as a fee | `rules/fees.go`, `skimMost` in `rules/rules.go` | `./rules`, `-run TestFee .` |
| What a watchtower takes from a wallet, and a wallet from it | `rules/tower.go` | `-run TestTower .` |
| The Bitcoin vault's scripts and payments | `rules/vault_btc.go`, `rules/vault_btc_hidden.go`, `rules/vault_btc_musig.go` | `-run "TestBitcoinHammer\|TestHidden\|TestMuSig" .` |
| One-time signatures (quantum-resistant vaults) | `rules/quantum_keys.go` | `./rules`, `-run Quantum .` |
| The contracts | `contract/` (a new version beside the old one, never a change to one that's in use) and `nodes/evm_versions.go` | `-run "TestHammer\|TestContractVersions" .` |
| What happens when an answer is lost, or a program stops half way | `wallet/finish.go`, `exchange/finish.go` | `-run "TestFinish\|TestHunt" .` |
| Cash: every cent in or out of an account | `cashMove` in `exchange/reserves.go` | `-run "TestReserves\|TestHuntBook" .` |
| Coins the exchange pays from its own wallet | `exchange/pay.go` | `-run "TestStarter\|TestFirst\|TestPay" .` |
| Who may ask the exchange for what | `Authorize` in `exchange/shared.go` | `-run "TestShared\|TestAttack" .` |
| Signed requests, the operator's token | `door/signed.go` | `-run "TestShared\|TestLaunch" .` |
| How often, how much, how many | `door/limits.go` | `./door`, `-run TestSharedLimits .` |
| Which web pages may use the programs, and what a page may do | `door/pages.go` | `-run "TestAttackOtherWebsite\|TestPagePolicy" .` |
| Random secrets, passwords, locking data, comparing secrets | `basics/secret.go` | `./basics ./store`, `-run "TestBackup\|TestAccounts" .` |
| Password files, the PIN | `store/save_password.go`, `wallet/pin.go` | `./store`, `-run "TestPin\|TestPassword" .` |
| Accounts, sessions, two-step sign-in | `watchtower/accounts.go`, `watchtower/twostep.go`; the wallet's side: `wallet/accounts.go` | `-run "TestAccounts\|TestTwoStep" .` |
| What leaves the browser extension, and what it may do | `app_extension.go`, `web/extension*.js` | `-run TestExtension .` |

## To change something on the pages

Every page is put together from pieces (`web/web.go`): a line like `<!--part page/home.html-->`
or `/*part page/home.js*/` in a page is that file. A new piece needs such a line, and a row
here. `go test ./web` checks that every piece is used, that nothing is written twice, and that
every script can be read. `go test -run ForEveryone .` opens the pages in a real browser and
checks colours, names, the keyboard and narrow screens.

The wallet's page (`web/index.html` is only its frame):

| What | Go to |
| --- | --- |
| The bar at the top, the menu, the coins' tabs, the red and green bars | `web/page/top.html`, `web/page/frame.css`, `web/page/pages.js`, `web/page/address.js` |
| Settings, the money menu, the PIN's row | `web/page/settings.html`, `web/page/settings.js` |
| Asking the wallet for what's new, drawing it, messages, "Castlekeep was updated" | `web/page/live.js`, `web/page/start.js` |
| Buttons, panels, boxes, tables; names and amounts of coins | `web/page/base.css`, `web/page/base.js` |
| Home: getting started, your coins and cash | `web/page/home.html`, `web/page/home.js`, `web/page/home.css` |
| Home: Markets, all your orders | `web/page/markets.js` |
| Home: What's new | `web/page/news.js` |
| Trade: buying and selling now | `web/page/trade.html`, `web/page/trade.js`, `web/page/trade.css` |
| Trade: which exchange | `web/page/exchanges.js` |
| Trade: swapping, buying regularly | `web/page/swap.html`, `web/page/swap.js`, `web/page/regular.html`, `web/page/regular.js`, `web/page/regular.css` |
| Trade: the vault's card, Vault details | `web/page/vault.html`, `web/page/vault.js`, `web/page/vault.css` |
| Trade: the order book and limit orders | `web/page/book.html`, `web/page/book.js` |
| Trade: the chart, the depth picture, price alerts | `web/page/chart.html`, `web/page/chart.js`, `web/page/depth.js`, `web/page/alerts.js`, `web/page/chart.css` |
| Trade: activity and transactions | `web/page/activity.html`, `web/page/activity.js`, `web/page/activity.css` |
| Trade: the test tools | `web/page/tools.html`, `web/page/tools.js`, `web/page/tools.css` |
| Wallet: receiving and sending | `web/page/wallet.html`, `web/page/wallet.js`, `web/page/wallet.css` |
| Wallet: friends, payment links | `web/page/friends.js` |
| History | `web/page/history.html`, `web/page/history.js`, `web/page/history.css` |
| Account: password, two-step sign-in, backups | `web/page/account.html`, `web/page/account.js`, `web/page/account.css` |
| Account: checking the exchange, watchtowers | `web/page/checks.html`, `web/page/checks.js` |
| Phones and fingers | `web/page/phone.css` |

The browser wallet's start (`web/boot.js` is only its frame):

| What | Go to |
| --- | --- |
| Loading the wallet's program, and what this browser remembers | `web/start/program.js` |
| The sign-in screen | `web/start/screen.js` |
| The website's front page | `web/front.html`, `web/start/front.js` |
| One tab per wallet | `web/start/tabs.js` |
| Signing in, a new account, the recovery code | `web/start/accounts.js` |
| The PIN | `web/start/pin.js`, `web/start/box.js` |
| Opening a wallet without an account, putting a backup in | `web/start/open.js` |
| Signing out, and what happens when the page opens | `web/start/page.js` |

The extension's small window (`web/extension-small.html`, `web/extension-small.js`):

| What | Go to |
| --- | --- |
| What's known, and asking the wallet | `web/small/wallet.js`, `web/small/reach.js`, `web/small/fresh.js` |
| Its pages | `web/small/views.js`, `web/small/frame.js`, `web/small/clicks.js` |
| Buying, selling, sending | `web/small/trade.js` |
| Charts and numbers | `web/small/charts.js`, `web/small/numbers.js` |

What several pages have:

| What | Go to |
| --- | --- |
| Writing text so that it can't become part of the page's code (`esc`) | `web/shared/base.js` |
| Colours and fonts, light and dark | `web/shared/colours.css`, `web/shared/theme.js` |
| The coins' logos | `web/shared/logos.js`, `web/shared/logos.html` |
| Prices and dollars as text | `web/shared/money.js` |
| Reading a payment link | `web/shared/paylink.js` |
| The exchange's and the watchtower's pages (`web/exchange.html`, `web/tower.html`) | `web/shared/operator.html`, `web/shared/operator.js`, `web/shared/operator.css`, `web/shared/operator-phone.css` |
| Their headers, panels and tables, also on `web/reserves.html` | `web/shared/sheet.css`, `web/shared/sheet-phone.css` |

## Only in one place

Some things are only done in the files named here. `TestMap` looks for them everywhere else.

| What | Only in |
| --- | --- |
| Checking a signature | `rules/evm.go`, `rules/rules.go`, `rules/vault_btc.go`, `rules/vault_btc_hidden.go`, `rules/vault_btc_musig.go`; the practice networks check like real ones do: `nodes/sol_sim.go`, `nodes/btc_practice.go` |
| Signing with a vault's key | `rules/vault_btc.go`, `rules/vault_btc_hidden.go`, `rules/vault_btc_musig.go`; the all-in-one console: `demo/btc_vault.go` |
| Signing with an account's key | `basics/keys.go` |
| Signing a payment out of a program's own coins | `nodes/purse.go`, `nodes/evm_client.go`, `nodes/sol.go`, `nodes/sol_engine.go`, `exchange/exchange.go` (its part when it adds coins to a vault); the all-in-one console: `demo/btc.go`, `demo/btc_vault.go` |
| Random secrets, locking, comparing secrets | `basics/secret.go`; the codes of authenticator apps have their own recipe: `watchtower/twostep.go` |
| Moving cash | `exchange/reserves.go` (`cashMove`), asked by `exchange/exchange.go`, `exchange/first.go`, `exchange/pay.go`, `exchange/trade.go` |
| Listening for requests | `app_run.go`, `app_web.go`, `main.go`, `door/limits.go`, `nodes/evm_keep.go`, `nodes/sol_local.go`; only trying whether a port is free: `basics/computer.go`, `app_start.go` |
| Writing files | `store/save.go`, `store/save_password.go`; the nodes' own: `nodes/evm.go`, `nodes/evm_keep.go`, `demo/save.go`; building the wallet and the extension: `app_web.go`, `app_extension.go`; moving a file to its network's folder: `app_save.go` |
| Starting other programs | `main.go`, `app_start.go`, `app_web.go`, `demo/btc.go`, `nodes/evm.go`, `nodes/evm_client.go` |
| Saying what a page may do | `door/pages.go` |
| Reaching into Go's or the system's insides | `nodes/btc_points_js.go`, `health/health_windows.go` |

## Every file

A file ending in _test.go holds tests. The ones in a part's folder test that part alone;
the ones in this folder start real programs and let them talk to each other.

### This folder: starting the programs and showing the pages

| File | What it does |
| --- | --- |
| `main.go` | Where every program starts: picks the command (`chains`, `exchange`, `wallet`...) or runs the all-in-one console |
| `app_run.go`, `app_programs.go` | The `chains`, `exchange`, `watchtower` and `wallet` commands, and what each serves |
| `app_start.go` | `go run . start`: everything in one window (`app_start_windows.go`, `app_start_other.go`, `app_start_js.go`: what differs per system) |
| `app_server.go` | The wallet's `-server` option: one address for a shared server |
| `app_save.go` | Which file belongs to which network |
| `app_page.go` | The wallet's page and what it can ask for, in every program that shows it |
| `app_version.go` | The "Castlekeep was updated" bar |
| `app_web.go` | `go run . web`: builds the browser wallet and serves its page |
| `app_browser_js.go` | The wallet as it runs inside the browser (`app_browser_none_js.go`: what isn't there) |
| `app_extension.go` | Making the browser extension |
| `app_front.go` | The website's front page for new visitors |
| `app_papers.go` | The privacy, terms and licences pages |
| `app_rob.go`, `app_rob_page.go` | "Rob this vault" (`/rob`): a visitor plays the exchange and tries to steal, with the real programs in their browser |

### `basics`

| File | What it does |
| --- | --- |
| `basics/price.go` | Prices and amounts: units, rounding, how they're written |
| `basics/coins.go` | The coins' names and which are dollars |
| `basics/types.go` | Amounts as text, the activity list, errors that are shown to people |
| `basics/errors.go` | Refusals because of a limit, and a program that can't be reached |
| `basics/keys.go` | Keys in saved files, signing with an account's key, names |
| `basics/secret.go` | Random secrets, passwords, locking data, comparing secrets |
| `basics/text.go` | Small checks on text |
| `basics/run.go` | Carrying on after a mistake in one part, warnings, asking several at once |
| `basics/computer.go` | Free ports and `.exe` (`basics/computer_js.go`: in the browser) |

### `talk`

| File | What it does |
| --- | --- |
| `talk/types.go` | The page's requests, and a vault as the page sees it |
| `talk/account.go` | The coins and cash at the top of the page |
| `talk/btc.go`, `talk/eth.go`, `talk/trade.go` | Vaults and trades between wallet and exchange |
| `talk/book.go` | Orders |
| `talk/reads.go` | What a page only reads: prices, candles, markets, messages |
| `talk/catchup.go` | A wallet from an older copy asking what it missed |
| `talk/accounts.go` | Accounts, backups, two-step sign-in, paying a friend |
| `talk/watchtower.go` | What a wallet gives its watchtower |
| `talk/programs.go` | The programs' own: test coins, blocks, who is running |
| `talk/records.go` | A vault in a saved file, the same for both sides |

### `store`

| File | What it does |
| --- | --- |
| `store/save.go` | Writing and reading a file (the browser wallet: its browser's own storage) |
| `store/save_changes.go` | Saving only what changed, in a second file beside the first |
| `store/save_daily.go` | Daily copies |
| `store/save_password.go`, `store/pin.go` | Files protected with a password or a PIN |
| `store/term_other.go` | Typing a password without showing it (`store/term_js.go`: not in the browser) |

### `door`

| File | What it does |
| --- | --- |
| `door/pages.go` | Which web pages may use the programs on this computer, and what those pages may do |
| `door/signed.go` | Signed requests, and the operator's token |
| `door/limits.go` | Limits on a shared server |
| `door/odd.go` | The list of refused requests on the operator's pages |
| `door/call.go` | Asking another program, and answering one |

### `nodes`

| File | What it does |
| --- | --- |
| `nodes/btc.go`, `nodes/btc_ask.go`, `nodes/btc_keep.go` | Talking to a Bitcoin or Litecoin node, and keeping a public one's answers for a while |
| `nodes/btc_config.go` | Settings per coin: exit window, fees, wording |
| `nodes/btc_fees.go` | Network fees and Speed up |
| `nodes/btc_again.go` | Sending transactions again when a node forgot them |
| `nodes/btc_signet.go` | Bitcoin's public test network |
| `nodes/btc_practice.go` | A practice Bitcoin chain in memory, for "Rob this vault". It checks payments with btcd's own code |
| `nodes/btc_points.go` | Keeps a big table of the signing library out of the browser wallet, which works it out itself (`nodes/btc_points_js.go`) |
| `nodes/purse.go`, `nodes/addresses.go` | A program's own Bitcoin and Litecoin, and a new address for every payment |
| `nodes/evm.go` | The EVM networks: names, chain IDs, colours, starting Hardhat |
| `nodes/evm_client.go` | Talking to an EVM node, and calling the vault contracts |
| `nodes/evm_sign.go` | Signing EVM transactions, and their fees |
| `nodes/evm_again.go` | Sending again, and coins already promised to a payment that's on its way |
| `nodes/evm_keep.go` | Keeping the EVM test chains between runs |
| `nodes/evm_public.go` | The public EVM test networks, and what to do when their nodes are slow or silent |
| `nodes/evm_quantum.go`, `nodes/evm_dollars.go`, `nodes/evm_versions.go` | The contracts for quantum-resistant and dollar vaults, and the older versions |
| `nodes/sol.go`, `nodes/sol_engine.go`, `nodes/sol_dollars.go` | Solana: the vault program's steps, and dollars there |
| `nodes/sol_public.go` | Putting the programs on Solana's public test network |
| `nodes/sol_sim.go`, `nodes/sol_sim_dollars.go`, `nodes/sol_local.go` | The stand-in for a Solana chain on this computer |
| `nodes/look_ahead.go` | Looking at the chains without holding up the wallets |
| `nodes/shared.go` | Reaching a server's nodes, and which questions it passes on |
| `nodes/programs.go`, `nodes/save.go` | What the chains program says about each chain, and saved coins and transactions |

### `rules`

| File | What it does |
| --- | --- |
| `rules/rules.go` | How a trade changes who owns what, what an order allows, an account's signatures |
| `rules/btc.go` | Bitcoin and Litecoin: who has to have signed what |
| `rules/evm.go` | The same for vaults in a contract, and Solana |
| `rules/tower.go` | Between a wallet and its watchtower |
| `rules/fees.go` | The trading fee's sums |
| `rules/vault_btc.go`, `rules/vault_btc_scripts.go` | How a Bitcoin vault is built |
| `rules/vault_btc_hidden.go`, `rules/vault_btc_musig.go` | Hidden-key vaults, and settling with one combined signature |
| `rules/vault_evm.go`, `rules/quantum_keys.go` | A balance on an EVM network, and one-time signatures |
| `rules/records.go` | Vaults in saved files |
| `rules/reserves.go` | Proof of reserves: the sums, and checking them |

### `health`

| File | What it does |
| --- | --- |
| `health/health.go` | Disk, memory and the networks (`health/health_unix.go`, `health/health_windows.go`, `health/health_other.go`: per system) |
| `health/tell.go`, `health/tell_send.go` | Messages to the operator's phone when something is wrong (`health/tell_js.go`: not in the browser) |

### `demo`

| File | What it does |
| --- | --- |
| `demo/btc.go`, `demo/btc_vault.go`, `demo/btc_signet.go` | Bitcoin and Litecoin, and starting their nodes |
| `demo/eth.go` | The EVM networks |
| `demo/account.go`, `demo/both.go` | The shared cash, swaps, an order |
| `demo/save.go` | Keeping the test chains' blocks between runs |

### `watchtower`

| File | What it does |
| --- | --- |
| `watchtower/watchtower.go` | The program: what wallets give it, and what it does when an old balance is published |
| `watchtower/evm_dollars.go`, `watchtower/look_ahead.go` | Dollar vaults, and looking at the chains ahead of time |
| `watchtower/accounts.go`, `watchtower/twostep.go` | Accounts: username and password, and two-step sign-in |
| `watchtower/backup.go` | The wallets' locked copies |
| `watchtower/friends.go`, `watchtower/requests.go` | Finding a friend's addresses, and notes about payments |
| `watchtower/shared.go`, `watchtower/limits.go`, `watchtower/odd.go` | On a server: the operator's link, and limits |
| `watchtower/health.go`, `watchtower/tell.go` | What it tells the operator |

### `exchange`

| File | What it does |
| --- | --- |
| `exchange/exchange.go` | The exchange: its keys, coins and cash, Bitcoin and Litecoin vaults, and its own watchtower |
| `exchange/eth.go`, `exchange/eth_quantum.go` | Vaults in a contract, and quantum-resistant ones |
| `exchange/evm_public.go`, `exchange/evm_dollars.go` | Putting the contracts and test dollars on a public network |
| `exchange/sol_public.go`, `exchange/sol_dollars.go`, `exchange/btc_signet.go` | The same on Solana, and coins sent to it on signet |
| `exchange/vaults.go`, `exchange/trade.go` | What's the same on every network: finding a vault, a trade from offer to done |
| `exchange/finish.go` | Trades that happen completely or not at all |
| `exchange/swap.go` | Swaps between two vaults |
| `exchange/book.go`, `exchange/book_pairs.go` | The order book, and who signs a match first |
| `exchange/maker.go` | The exchange's own quotes in the book |
| `exchange/chart_prices.go`, `exchange/chart_markets.go` | Real-world prices, candles, the Markets list |
| `exchange/fee.go` | The trading fee's setting |
| `exchange/pay.go`, `exchange/starter.go`, `exchange/first.go` | What it pays out of its own wallet: starter coins and first coins |
| `exchange/reserves.go` | Cash, and proof of reserves |
| `exchange/catchup.go`, `exchange/put_back.go` | A wallet, or the exchange itself, starting from an older copy |
| `exchange/save.go` | Its file |
| `exchange/shared.go`, `exchange/limits.go`, `exchange/odd.go` | On a server: who may ask what, and limits |
| `exchange/page.go`, `exchange/announce.go`, `exchange/list.go` | What an open page asks, the operator's message, several exchanges |
| `exchange/programs.go`, `exchange/programs_eth.go`, `exchange/health.go`, `exchange/tell.go` | The admin page's numbers, and what it tells the operator |
| `exchange/look_ahead.go` | Looking at the chains ahead of time |

### `wallet`

| File | What it does |
| --- | --- |
| `wallet/wallet.go` | Your wallet: its keys, Bitcoin and Litecoin vaults, its own watchtower |
| `wallet/eth.go`, `wallet/eth_quantum.go` | Vaults in a contract, and quantum-resistant ones |
| `wallet/both.go`, `wallet/vaults.go`, `wallet/vaults_btc.go`, `wallet/vaults_evm.go` | What's the same on every network, and the few steps that aren't |
| `wallet/trade.go`, `wallet/finish.go` | A trade from start to done, completely or not at all |
| `wallet/swap.go`, `wallet/dollars.go`, `wallet/evm_dollars.go`, `wallet/sol_dollars.go` | Swaps, and dollars in a vault |
| `wallet/buy.go`, `wallet/first.go`, `wallet/starter.go`, `wallet/regular.go` | Buying in one step, first coins, starter coins, buying regularly |
| `wallet/book.go`, `wallet/orders.go`, `wallet/notices.go` | Your orders, and messages when they fill |
| `wallet/send.go` | Sending coins out |
| `wallet/friends.go`, `wallet/requests.go` | Paying a friend by username, payment links, and who paid you |
| `wallet/fee.go`, `wallet/reserves.go` | Checking the exchange's fee and its proof of reserves |
| `wallet/history.go`, `wallet/alerts.go`, `wallet/chart_prices.go`, `wallet/chart_markets.go`, `wallet/announce.go` | History, price alerts, charts, the Markets list, the operator's message |
| `wallet/catchup.go`, `wallet/put_back.go`, `wallet/btc_earlier.go` | Starting from an older copy, an exchange that did, and vaults with something left to collect |
| `wallet/watchtower.go`, `wallet/watchers.go`, `wallet/lookout.go`, `wallet/rest.go` | What it gives its watchtowers, and what the extension watches while the wallet is closed |
| `wallet/accounts.go`, `wallet/backup.go`, `wallet/twostep.go`, `wallet/twostep_qr.go` | Accounts, locked copies, two-step sign-in and its QR code |
| `wallet/pin.go`, `wallet/save.go` | The PIN lock, and its file |
| `wallet/exchanges.go`, `wallet/server.go`, `wallet/shared.go`, `wallet/limits.go` | Several exchanges, finding a server, asking not too often |
| `wallet/btc_signet.go`, `wallet/btc_fees.go`, `wallet/btc_again.go` | Bitcoin: coins sent to it, Speed up, sending again |
| `wallet/evm_public.go`, `wallet/evm_versions.go`, `wallet/sol_engine.go` | Finding the contracts, and the older ones |
| `wallet/page.go`, `wallet/page_engine.go`, `wallet/programs.go`, `wallet/programs_eth.go` | What the page shows and can ask |

### `web`

| File | What it does |
| --- | --- |
| `web/web.go` | Puts the pages together (`web/none_js.go`: in the browser there's nothing to do) |
| `web/index.html` and the rest | See [the pages](#to-change-something-on-the-pages) |

### Other folders

| Folder | What's in it |
| --- | --- |
| `contract` | The vault contracts and Solana programs, and their compiled code (`contract/contract.go`) |
| `nethttp` | Go's web client and server in one name, so the browser wallet can leave most of it out (`nethttp/other.go`, `nethttp/js.go`) |
| `bot` | An example trading robot that uses a wallet ([BOTS.md](../BOTS.md)) |

### Tests that look for trouble

| File | What it does |
| --- | --- |
| `walls_test.go` | This page: the parts, the doors, and what's done in one place only |
| `hunt_test.go` | A robot that uses Castlekeep at random, loses requests and answers, and stops programs half way (TESTING.md, AY); `hunt_checks_test.go`: no coin and no cent appeared or vanished |
| `hunt_found_test.go` | A test for each bug it found |
| `hunt_book_test.go`, `hunt_console_test.go`, `hunt_solana_test.go` | The same for the order book, the all-in-one console and Solana |
| `hunt_hostile_test.go` | Robots that send the exchange and the watchtower nonsense, and that answer the wallet with lies |
| `hunt_reorg_test.go`, `hunt_damaged_test.go` | Replacing the newest blocks while a wallet trades, and save files with something changed |
| `vault_btc_hammer_test.go`, `vault_btc_hammer_honest_test.go` | The Bitcoin vault's rules a second time with random payments, and games between an honest and a crooked side |
| `vault_btc_hammer_catch_test.go`, `vault_hammer_test.go` | Planting mistakes, which the hammers must notice; and the same for the contracts |
| `attack_test.go`, `attack_review_test.go` | A test for each hole the attack reviews found |
| `launch_check_test.go` | The tricks people try on any new site ([TESTING.md, BX](../TESTING.md#bx-the-launch-checklists)) |
| `app_update_test.go` | `update.sh`, on a stand-in for a server |
