# Testing Castlekeep

Test networks only. Nothing here uses real coins, and the code has not been audited.

All commands are for PowerShell or Command Prompt on Windows, run from the folders shown.

## Contents

Each part stands on its own: pick what you want to try.

| About | Parts |
| --- | --- |
| **The basics** | [A. The automatic tests](#a-the-automatic-tests)<br>[B. The one-program console](#b-the-one-program-console)<br>[C. The separate programs](#c-the-separate-programs)<br>[E. Saving and restarting](#e-saving-and-restarting)<br>[L. The page itself](#l-the-page-itself) |
| **Trading** | [D. The order book](#d-the-order-book-two-users)<br>[U. Stop orders: stop-loss and take-profit](#u-stop-orders-stop-loss-and-take-profit-separate-programs-and-browser-wallet)<br>[X. Trailing stops and linked orders](#x-trailing-stops-and-linked-orders-separate-programs-and-browser-wallet)<br>[AD. Orders that expire, and "fill now or cancel"](#ad-orders-that-expire-and-fill-now-or-cancel-separate-programs-and-browser-wallet)<br>[AE. Editing an open order](#ae-editing-an-open-order-separate-programs-and-browser-wallet)<br>[AM. All your orders](#am-all-your-orders-separate-programs-and-browser-wallet)<br>[AV. Buying in one step](#av-buying-in-one-step-separate-programs-and-browser-wallet)<br>[Y. Messages when orders fill](#y-messages-when-orders-fill-separate-programs-and-browser-wallet) |
| **Prices and charts** | [S. Price charts and real-world prices](#s-price-charts-and-real-world-prices-separate-programs-and-browser-wallet)<br>[AS. Indicators on the price chart](#as-indicators-on-the-price-chart-wallet-page)<br>[AF. Depth chart](#af-depth-chart-wallet-page)<br>[AC. Markets and the 24-hour change](#ac-markets-and-the-24-hour-change-separate-programs-and-browser-wallet)<br>[AN. Favourites and sorting in Markets](#an-favourites-and-sorting-in-markets-separate-programs-and-browser-wallet)<br>[T. Price alerts](#t-price-alerts-wallet-page) |
| **Your wallet and vaults** | [AO. Sending coins out](#ao-sending-coins-out-separate-programs-and-browser-wallet)<br>[V. History](#v-history-wallet-page)<br>[AA. Network fees](#aa-network-fees-bitcoin-and-litecoin-separate-programs)<br>[P. Hidden-key vaults](#p-hidden-key-vaults-bitcoin-and-litecoin-separate-programs)<br>[N. Quantum-resistant vaults](#n-quantum-resistant-vaults-evm-chains-separate-programs)<br>[I. MuSig2 settlements](#i-musig2-settlements-bitcoin-and-litecoin) |
| **Accounts and backups** | [M. The browser wallet](#m-the-browser-wallet-just-a-link)<br>[Z. Accounts](#z-accounts-browser-wallet)<br>[AP. Two-step sign-in](#ap-two-step-sign-in-browser-wallet-with-an-account)<br>[Q. Encrypted backup on the server](#q-encrypted-backup-on-the-server-browser-wallet) |
| **The page** | [AQ. Pages](#aq-pages-every-version-of-the-wallet)<br>[AB. On a phone](#ab-on-a-phone)<br>[AG. Light or dark colours](#ag-light-or-dark-colours)<br>[AW. Your dollars and Settings](#aw-your-dollars-and-settings-every-version-of-the-wallet)<br>[AH. What's new](#ah-whats-new-wallet-page)<br>[AL. "Castlekeep was updated" bar](#al-castlekeep-was-updated-bar-wallet-page) |
| **Networks** | [G. The other EVM chains](#g-the-other-evm-chains-polygon-base-bnb-chain-avalanche)<br>[F. Bitcoin signet](#f-bitcoin-signet-public-test-network)<br>[H. Public EVM test networks](#h-public-evm-test-networks-sepolia-amoy-base-sepolia-bnb-chain-testnet-fuji)<br>[O. Starter coins](#o-starter-coins-public-test-networks)<br>[BC. Solana](#bc-solana-separate-programs-and-browser-wallet) |
| **When something goes wrong** | [J. The separate watchtower](#j-the-separate-watchtower-while-your-wallet-is-closed)<br>[AR. Trades that get interrupted](#ar-trades-that-get-interrupted-separate-programs-and-browser-wallet)<br>[AU. Deposits, and networks that don't answer](#au-deposits-and-networks-that-dont-answer-separate-programs-and-browser-wallet)<br>[AY. The bug hunt](#ay-the-bug-hunt-separate-programs)<br>[BE. The attack review](#be-the-attack-review-separate-programs) |
| **A server and its admin pages** | [K. Shared mode](#k-shared-mode-a-server-friends-use)<br>[AI. Server health and activity](#ai-server-health-and-activity-admin-page)<br>[AJ. Accounts on the watchtower's page](#aj-accounts-on-the-watchtowers-page)<br>[AT. Pages on the admin and watchtower pages](#at-pages-on-the-admin-and-watchtower-pages)<br>[R. Proof of reserves](#r-proof-of-reserves-separate-programs-and-browser-wallet)<br>[W. Daily copies of the exchange's and watchtower's files](#w-daily-copies-of-the-exchanges-and-watchtowers-files)<br>[AK. Updating a server with one command](#ak-updating-a-server-with-one-command)<br>[BF. Many friends at once](#bf-many-friends-at-once-separate-programs)<br>[BG. The front page](#bg-the-front-page-browser-wallet)<br>[BQ. Rob this vault](#bq-rob-this-vault-browser-wallet)<br>[BX. The launch checklists](#bx-the-launch-checklists)<br>[BY. Privacy, terms, licences, and pages everyone can use](#by-privacy-terms-licences-and-pages-everyone-can-use) |

At the end: [What a failure looks like](#what-a-failure-looks-like).

## A. The automatic tests

1. Hardhat must be installed in `%USERPROFILE%\castlekeep-eth` (see `console\README.md`). The
   tests start their own Hardhat node for each EVM chain (Ethereum, Polygon, Base, BNB Chain,
   Avalanche) and stop them at the end. If a Hardhat node is already running at
   `http://127.0.0.1:8545`, the Ethereum tests use that one instead.
2. In a Command Prompt window:
   ```
   cd console
   go test -v -timeout 90m ./...
   ```
3. It takes a while (allow an hour), because there are hundreds of scenarios on real test nodes. At the
   end there's a line like `ok castlekeep-console/rules` for each part of the code, and none that starts
   with `FAIL`. Every `--- PASS` line is one scenario; a `--- FAIL` line is followed by what was expected
   and what happened. `./...` means every part: without it, only the main folder's tests run.

If you use your own Hardhat node at 8545, stop any console that uses it first (Ctrl+C): both
mine blocks and move its clock. Without Hardhat, the EVM tests are skipped with a message.

`TestBrowserWallet` builds the browser version of the wallet and runs it in Node the way a
browser would (trading on a local Bitcoin test chain, then opening again from what it saved,
and loading backups). It needs Node; without it the test is skipped with a message.

## B. The one-program console

```
cd console
go run .
```

The page opens at `http://127.0.0.1:8080`, with a tab for each coin. Wait for the green dots
on the tabs. (It starts its own Hardhat node for each EVM chain. Add `-chains btc,ltc,eth` to
run fewer chains.)

**First visit.** The **Start here** box walks through a first try in five steps (get coins,
lock, confirm, trade, get your coins back), ticking each off; its buttons do the step or show
where it is. **Hide this guide** puts it away, and the link under the tabs brings it back.

**Test tools.** The recipes below that make the exchange misbehave, change the price or
cheat need **Test tools** switched on (in the settings, the gear in the top right corner; the page remembers). With it off, those
buttons are hidden, and the page says so if the exchange was left offline or malicious.

**Buy new BTC.** On the Bitcoin tab: lock `1`, Mine 1 block. In the vault's "Buy more than
you sell" box click **Ask the exchange to lock BTC**, Mine 1 block. Click the
wallet in the top right corner, then **Add test funds** six times (0.8 BTC costs $52,000). In **Buy and sell** choose **Buy**, enter `0.8`,
**Sign and buy**. **Settle**, Mine 1 block. Your wallet goes up by about
0.798 BTC.

**Cheat as the user.** On Bitcoin: lock 1, mine, sell 0.6. Click **Request exit**, then
straight away **Publish an older state yourself**. Mine 1 block. The vault note says the
exchange's watchtower took your share: you lose the whole vault.

**Swap coins.** Open a vault on Bitcoin and on Ethereum (lock 1, mine, on each). On Ethereum
ask the exchange to lock 1 ETH and mine. On the Bitcoin tab, in "Swap into another coin",
enter `0.04`, pick **into ETH**, **Sign and swap**. The Home page shows 0.04 less BTC and
about 0.867 more ETH; cash and the total are unchanged.

**A malicious exchange.** Lock, mine, sell 0.5, buy 0.5 back. Set the exchange to
**Malicious**, **Request exit**, mine twice (on Ethereum: then **Skip 1 day** and **Pay out
after the window**). You get the whole vault back.

## C. The separate programs

**The quick way, one window:**

```
cd console
go run . start -name alice
```

It starts the chains, then the exchange and the watchtower, then your wallet, labels every
line with the program it came from, opens your wallet's page and prints the other pages'
addresses. Check: Ctrl+C stops everything within a few seconds and says "Everything has
stopped" (no `btcd`, `ltcd` or `node` left in Task Manager). Started twice, the second one
says the ports are in use and stops; `-ports 9600` runs a second set beside the first.

**Or three windows**, in this order. The chains program starts its own Hardhat node for each
EVM chain, so you don't need a Hardhat window:

```
cd console
go run . chains
```
Wait about a minute, until it has mined its first blocks and deployed the contracts.
```
cd console
go run . exchange
```
```
cd console
go run . wallet
```

- Your wallet: `http://127.0.0.1:9300` (the usual page)
- The exchange's admin page: `http://127.0.0.1:9200`

Try any recipe from B on the wallet page; they behave the same, except "Have the exchange
try to steal", which explains why it isn't available there (the exchange's keys aren't in
your wallet).

On the admin page, switch a coin between Honest, Offline and Malicious, then request an exit
from your wallet and mine: the admin page's **Vaults** shows what the exchange did, and
your wallet shows what your watchtower did. Change a price there: the wallet's price and swap
estimate follow it.

Ctrl+C in each window stops it; the chains window also stops its test nodes.

## D. The order book (two users)

Start the chains and the exchange as in C, then two wallets instead of one, each in its own
window:

```
cd console
go run . wallet -name alice
```
```
cd console
go run . wallet -name bob -port 9301
```

- Alice: `http://127.0.0.1:9300` · Bob: `http://127.0.0.1:9301` · admin: `http://127.0.0.1:9200`

1. **Both lock coins.** On each page, Bitcoin tab: lock `1`, Mine 1 block.
2. **Bob gets buying capacity.** On Bob's page, in the vault card, open **Add the exchange's coins
   yourself**: **Ask the exchange to lock BTC**, Mine 1 block
   twice. Click **Add test funds** (in the wallet at the top right) twice.
3. **Alice sells.** On Alice's page, in the Order book panel: **Sell**, price `64000`,
   amount `0.3`, **Place sell order**. Both pages' book now shows 0.3 BTC at $64,000.
4. **Bob buys above her price.** On Bob's page: **Buy**, price `64500`, amount `0.2`,
   **Place buy order**. It matches straight away at Alice's $64,000:
   - Within a couple of seconds both wallets have signed their sides. Alice's share is 0.8 BTC
     and her cash is $12,800 higher.
   - Bob's vault has a new state "Bought 0.2 BTC at $64,000 (order book)", and his cash is
     $12,800 lower.
   - If $64,000 is under the coin's price, Alice's wallet signs first and Bob's follows (above it,
     the other way round), so close Alice's window before step 4 and Bob's order says that it
     waits for her. After 10 minutes without her, the match is undone and his order goes back in
     the book. (`go test -run TestBookNoGiveaway -v` checks why: otherwise someone with two
     accounts could sell to themselves for next to nothing and sign only the side that buys.)
   - The book shows 0.1 BTC left at $64,000, and the price is now $64,000.
5. **Cancel.** On Alice's page, **Cancel** next to her order. The book is empty again.
6. **Refused orders** (red message): selling more than your vault holds, buying with no
   buying capacity, or buying with too little cash.
7. The admin page's **Orders** page lists every open order by account, one coin at a time
   (`alice-…`, `bob-…`) and the recent trades.
8. **The exchange's own orders (market maker).** The exchange program turns this on unless its
   admin page's **Market maker** panel saved something else. Every book also shows orders
   marked **exchange**, about 0.5%, 1% and 2% either side of the price, each worth about
   $1,000.
   - Sell `0.01` at a price at or below the best **exchange** bid: it fills at once at the
     exchange's price, one new state in your vault, like Trade now. The price doesn't change.
   - Place a sell 3% above the price: it waits. On the admin page, set the price 6% higher:
     the exchange's new bids reach your order, which fills at your own price.
   - At the same price, another wallet's order fills before the exchange's.
   - With **Test prices** (admin page, **Prices**), prices move a little by themselves once a
     minute (the panel says when next), and the exchange's orders move with them. Prices
     have up to six decimals, so POL at a few cents moves and gets orders too. With
     **Real-world prices** (section S) the orders follow the real price instead.
   - Untick a coin, or press **On** to turn it **Off**, and its orders disappear.

   Automatic tests: `go test -run Maker -v ./...` (Bitcoin, Litecoin, Ethereum, hidden-key and
   quantum-resistant vaults).

Works the same on Litecoin and on every EVM chain (there, Bob asks the exchange to lock that
chain's coin, for example AVAX).

## E. Saving and restarting

1. Do D up to step 3 (Alice's sell order is waiting in the book).
2. Close all four windows (Ctrl+C, or just close them). Mine a block first if anything is
   waiting for one: on the private chains, unconfirmed transactions are lost on a restart.
3. Start them again, same commands, same order. The exchange and wallet windows say
   `Carrying on from …\castlekeep-data\…`.
4. Both pages show the same vaults, states, cash and Alice's order as before.
5. Carry on with D step 4: Bob's buy matches Alice's saved order.

To start over: add `-fresh` to all four commands. The old files are renamed, not deleted.

**With a password.** Close the wallet window and start it again with `-password` added. Type
a password twice (at least 8 characters; nothing shows as you type). Open
`%USERPROFILE%\castlekeep-data\wallet-alice.json` in Notepad: it now starts with
`"castlekeep": "sealed"` and shows no keys. Restart the wallet: it asks for the password, and
a wrong one three times stops it with nothing changed.

The automatic tests `TestSave…` do the same without windows: they stop the exchange and
both wallets mid-trade, load them from their files, check nothing changed, fill the saved
order, and check the exchange's watchtower still catches an old state using a secret it
saved. `TestKeptChainRestarts` stops and restarts a kept Bitcoin chain.

## F. Bitcoin signet (public test network)

1. In the first window: `go run . chains -network signet`. The first time it downloads the
   signet chain (a few GB; it can take hours). Wait until it stops printing
   "Downloading…" (the page and the other programs wait for it too).
2. `go run . exchange` and `go run . wallet -name alice`, as in C.
3. On Alice's page (Bitcoin signet tab), copy **your signet address**. Get coins from a
   public signet faucet (search the web for "signet faucet"), send them to that address,
   and press **Check for coins sent to your address**.
4. Lock `0.002` and wait for the next block (about 10 minutes). The vault opens.
5. Sell `0.001`, then **Settle**. Your coins come back in the next block.
6. To try buying into the vault, send signet coins to the exchange's address (shown on its
   admin page) first, then ask the exchange to lock some in your vault.

There's no Mine button on signet: blocks come by themselves. The exit window is 144 blocks,
about a day.

## G. The other EVM chains (Polygon, Base, BNB Chain, Avalanche)

They run the same contract as Ethereum, each on its own local test chain, and appear as their
own tabs (one-program console and separate programs alike). Each has its coin's logo.

1. On the Polygon tab: lock `1`, Mine 1 block, sell `0.4`. Your cash goes up by $0.40 (POL's
   test price is $1).
2. On the Avalanche tab: lock `1`, mine, **Ask the exchange to lock AVAX** (`1`), mine twice.
3. On the Bitcoin tab: lock `1`, mine, then swap `0.0004` BTC **into AVAX**. The Avalanche vault
   shows "Swapped 0.0004 BTC for 0.86666666 AVAX".
4. Close all three windows and start them again: the chains window says `Polygon: carried on
   from … saved steps`, and both vaults are as you left them.

Base's coin is ETH too; the swap list calls it "ETH on Base" to tell it apart from Ethereum.

## H. Public EVM test networks (Sepolia, Amoy, Base Sepolia, BNB Chain testnet, Fuji)

The automatic tests `TestPublicEVMNetwork` and `TestPublicEVMRestart` run this on a Hardhat
node that behaves like a public network (it mines by itself and can't send for anyone), and
`TestPublicChainCheck` checks that a main network is refused. By hand:

1. First window: `go run . chains -network testnets -exit-window 1h`. To start with just
   Sepolia and skip the signet download: `-coins eth`. Each network prints "connected".
2. Second window: `go run . exchange`. It prints the exchange's address on each network.
3. Third window: `go run . wallet -name alice`. It prints your addresses; they are also on
   the page, on its **Wallet** page.
4. From a faucet for that network, send test coins to the **exchange's** address. Within
   about half a minute the exchange window says it put the CastleVault contract on the
   network, and the chains window shows its address.
5. Send test coins to **your** address and press **Check for coins sent to your address**.
6. Lock `0.01` and wait a few seconds: the vault opens. Sell `0.005`, then settle.
7. Exit test: lock again, set the exchange to **Offline** (Test tools on, or on its admin page), **Request exit**, wait the hour,
   then press **Pay out after the window**.
8. The link under your address opens your transactions on the network's block explorer.

## I. MuSig2 settlements (Bitcoin and Litecoin)

`go test -run MuSig2 -v ./...` checks that settlements and splices on new vaults are a single
64-byte signature on the chain, that a damaged partial signature from the exchange is refused
(and settling again then works), that a nonce can't sign twice, that nothing about a half-done
signing is saved, and that vaults opened without MuSig2 still use the script. By hand:

1. Open a Bitcoin vault (console or separate programs), trade, then **Settle with the
   exchange** and mine a block.
2. In **Activity**, click **Inspect transaction** under "Cooperative settlement": the
   Transaction inspector says "Key path: one MuSig2 signature…".
3. Under **Show the vault's scripts**, the first entry is the combined key; the scripts below
   it are the hidden backup paths.

## J. The separate watchtower (while your wallet is closed)

`go test -run Tower -v ./...` checks the following on Bitcoin, Litecoin, Ethereum and Base:
- With the wallet closed, the watchtower takes the exchange's share when the exchange
  publishes an old state.
- It publishes your newest state when an exit confirms and nobody else does.
- On the EVM chains, it submits your newest state over an old one the exchange submitted.
- It keeps working after a restart from its file.
- A trade is stopped, with nothing handed over, while the watchtower can't be reached.
- It never goes back to an older state, and it refuses another wallet's token.

By hand:

1. Start the chains and the exchange as in C. In a third window: `go run . watchtower`. Its page
   opens at `http://127.0.0.1:9400`.
2. Fourth window: `go run . wallet -name alice -watchtower http://127.0.0.1:9400`. Under
   **Your watchtower is on**, the wallet page now has a line about the separate watchtower.
3. On the Bitcoin tab: lock `1`, Mine 1 block, sell `0.5`, buy `0.5` back. The watchtower's page
   shows the vault with 1 penalty sweep ready.
4. Switch **Your watchtower is off** (as if your wallet were closed) and set the exchange to
   **Malicious** on the admin page.
5. **Request exit**, then Mine 1 block: the exchange publishes your old state. Wait a few
   seconds and Mine 1 block again: the watchtower's page says it sent the penalty sweep. Mine
   once more: your wallet shows the penalty sweep, and you get the whole vault.
6. Close the watchtower window, then try to sell: the trade is stopped with "Your watchtower
   couldn't be reached", and nothing was handed over. Start the watchtower again to carry on.

## K. Shared mode (a server friends use)

`go test -run Shared -v` checks the following:
- A shared exchange refuses unsigned requests, another wallet's vaults and cash, an account
  name used with a different key, a replayed request, a request more than 5 minutes old, and
  a request changed after signing.
- Modes, prices and the admin data need the admin token, and it and the account keys are kept
  across restarts.
- On Ethereum, nobody else can register your vault's number.
- The gateway passes on only the allowed node calls, and the faucet only answers programs on
  the same computer.
- A wallet that reaches the chain only through the gateway can lock, trade and settle.
- A shared watchtower's page needs the token.
- `go test -run "Limit|AddrOf|GatewayNodeCalls" -v ./...` checks the limits: requests a second
  from one address and one account (429 Too Many Requests), new accounts a day from one
  address and in all, vaults (unfinished ones make room), open orders, the "Add test funds"
  ceiling, request size, what the watchtower keeps per wallet, and calls to the node at once.
  Requests from the server itself aren't counted, and without `-shared` nothing is limited.
  `TestWalletPageReads` checks the wallet reuses the page's reads for 2 seconds and asks
  again straight after anything it does itself.

By hand on your own PC (no server needed), with the public test networks:

1. `go run . chains -network testnets -coins eth -shared`
2. `go run . exchange -shared`: it prints the admin page's address with `?token=...`. Open it
   without the token: the page shows "Only the operator…". With the token it works.
3. `go run . wallet -name alice`. Its page works as usual; with **Test tools** on, switching
   the exchange to Offline is refused ("Only the operator…").

For a real server, follow [SERVER.md](SERVER.md).

`go test -run "ServerAddress|SavedServer|TowerAnswers|StartHelpers|FilesPerNetwork" -v ./...` checks
the wallet's `-server` option (the three addresses on a server, remembered in the wallet's
file, a watchtower only when one really answers there), the helpers of `go run . start`, and
that the public test networks keep their files in `castlekeep-data\testnets`.

## L. The page itself

On the wallet page (any of the ways above):

- On **Home**, your coins and cash are one row on a laptop screen. Pick a coin in it: its
  Wallet page opens. Make the window narrow: only the totals show, with **Show coins**.
- With no vault, the vault card on the **Trade** page has the box to lock coins. Type an amount and press Enter:
  the Lock button shows it's working, then a message in the bottom-right says what happened
  ("Locked 0.5 BTC into a new vault…").
- Before the deposit confirms, **Buy and sell** says why trading is off. Mine a block: it
  turns on.
- Settle and mine: the closed vault shows the box to open the next one.
- Switch on **Test tools**, set the exchange to Offline and press **Settle**:
  the message is red and says why.
- **Max** next to an amount fills in the most you can use: your share to sell or swap, your
  wallet less the network fee to lock. In the order book, pick a price: the limit order form
  switches side and fills in that price.
- Stop the exchange (Ctrl+C in its window) with a wallet page open: a banner says the
  exchange isn't answering and trading waits. Start it again: the banner goes away.
- During an exit (Request exit, then a block), the guide's last step says the exit window is
  running; once it's over, its button takes your coins.
- `go run . start` without `-name` opens the wallet you used last, and says which.
- Start a wallet without the chains program: after ten seconds it says the chains don't
  answer and how to start them.
- Once a vault is closed, its buttons go away and the box to open the next vault shows.
- **Request exit** asks for a second click ("Click again to request the exit"); left alone, it
  goes back after a few seconds and nothing happens.
- Switch Windows to dark mode (Settings, Personalization, Colors): all three pages follow.
- On **Trade**, open **Vault details**, then **What's exposed on the chain** in it. On Bitcoin in the
  separate wallet it says your wallet addresses' keys are hidden (a new address for every
  use), and once a vault is open, the vault's key is visible (Taproot), plus the revocation
  hash locks; a hidden-key vault (section P) says "Hash only". In the one-program console the
  wallet's key is visible (Taproot). On an Ethereum-style tab that hasn't sent anything, your
  key is hidden; lock some coins and within about 15 seconds it says the key is visible.

## M. The browser wallet (just a link)

1. In one window, from `console`: `go run . start`.
2. In a second window, from `console`: `go run . web`. The first time it builds the browser
   version (a minute or two) and prints "The browser wallet is ready". Opening
   `http://127.0.0.1:9500` before that shows a page saying the wallet is being prepared,
   which reloads by itself.
3. Open `http://127.0.0.1:9500`, type a name and press Start. The usual wallet page appears,
   with test coins on every chain. Lock, trade, settle and mine as on the normal page.
4. Reload the page: the same wallet opens by itself, with the same vaults and coins.
5. Open the same address in a second tab: it says the wallet is already open in another tab.
6. On the **Account** page, under **Kept in this browser**: **Download a backup** saves
   `castlekeep-wallet-<name>.json`. **Sign out**, there or in the settings (the gear in the top corner), asks first, then
   goes back to the start screen; the wallet stays in this browser, listed under **No
   account**.
7. On the start screen, **Load a backup** with that file: it asks before replacing a wallet
   with the same name that's different, then opens it.
8. Open the address in a private window (or another browser): it's a new, empty wallet.

## N. Quantum-resistant vaults (EVM chains, separate programs)

These vaults use hash-based one-time keys (our own build, not audited) instead of ECDSA for
the vault's signatures. Only the coins in the vault are covered: wallet addresses, gas and
payouts still use ordinary Ethereum keys.

Automatic tests, from `console`:
```
go test -run "PQ|Quantum" -v ./...
```
They check that the contract accepts good signatures and refuses forged, edited or reused
ones, print the gas each step takes next to an ordinary vault, run a full open, trade,
settle and exit, refuse a one-time key the exchange has already seen, restore an old backup
without reusing a key, and request an exit with the exchange offline.

By hand:

1. From `console`: `go run . start`. When the page opens, pick the **Base** tab (any EVM
   coin works).
2. In the vault card on **Trade**, open **More options**, tick **Quantum-resistant vault**,
   type an amount and lock it. Mine a block. The vault says "Open for trading", and a line in
   **Vault details** says how many one-time keys each side has used (1 each after opening, out of 1,023).
3. Sell a little. Both numbers go up by one.
4. Open **What's exposed on the chain** in **Vault details**: it lists
   "Hash-based keys" for this vault.
5. **Settle**, then mine a block: "Settled with the exchange".
6. Open another quantum-resistant vault and click **Request exit** twice. It uses the key
   kept for exits, so it works even if every other key were used. Finish as for any EVM
   vault.
7. With a watchtower running, its page (`http://127.0.0.1:9400`) lists the vault as
   "quantum-resistant #N".

Settling or exiting a quantum-resistant vault costs roughly 4 to 5 times the gas of an
ordinary one, because each signature is about 2.5 KB.

## O. Starter coins (public test networks)

The exchange can give each new wallet a little test coin once on each network, so friends
don't need a faucet. It only does this on the public test networks, and it's off until the
operator turns it on.

Automatic tests, from `console`: `go test -run Starter -v`. They check that it's off at
first, that only the operator can change it, that the coins arrive, that a second request
is refused, the limit per internet connection and per day, that the exchange keeps enough
for its own gas, and that the record survives a restart.

By hand, on the private test chains (the variable lets the exchange give starter coins
there too, for trying only):

1. From `console`, in Command Prompt:
   ```
   set CASTLEKEEP_STARTER_LOCAL=1
   go run . start
   ```
2. Open the exchange's admin page (`http://127.0.0.1:9200/#/funds`). The **Starter coins** box lists
   every network as Off. Type `0.01` for Bitcoin and press **Save**: it says On.
3. In the wallet, the **Wallet** page (Bitcoin) now has a **Get 0.01 BTC of starter
   coins** button. Press it: the wallet shows 0.01 BTC waiting for a block, and the button
   goes away. Mine a block.
4. Back on the admin page, Bitcoin says "1 of 10" given today.
5. Press Ctrl+C to stop everything, and clear the variable (`set CASTLEKEEP_STARTER_LOCAL=`).

On a public test network the **Start here** box's first step offers the same button.

## P. Hidden-key vaults (Bitcoin and Litecoin, separate programs)

A hidden-key vault follows the same rules as the normal one, written as older SegWit scripts
(P2WSH), so the chain shows only a hash of each script until coins move, and every output
gets new keys. The separate wallet also uses a new address for every coin it receives and for
change. Not audited; test networks only.

Automatic tests, from `console`:
```
go test -run "Hidden|WalletAddresses|KeysHidden" -v ./...
```
They run every Bitcoin and Litecoin scenario (trade and settle, exit and claim alone, the
exchange publishing an old state, the user cheating, buying capacity, speeding up the exit,
bad signatures) with hidden-key vaults, and after each one look through every transaction in
the blocks since the test began: no output of the wallet or the vault is a Taproot output,
and no output still holding coins has a key that appeared anywhere on the chain. They also
check that a deliberate reuse is noticed, that every output's keys differ, that only strict
low-S signatures are accepted, saving and loading, the watchtower and the order book.

By hand:

1. From `console`: `go run . start`. Pick the **Bitcoin** tab and get a test coin.
2. In the vault card on **Trade**, open **More options**, tick **Hidden keys**, type `0.5` and
   press **Lock BTC**. Mine a block. A line in **Vault details** says "Hidden keys", and the
   scripts listed there are the SegWit ones (IF ... CHECKSEQUENCEVERIFY ...).
3. Open **What's exposed on the chain**: your wallet addresses say "Key hidden" and the vault
   says "Hash only".
4. Sell a little. Open **Add the exchange's coins yourself** in the vault card, ask for `0.5` and mine
   a block (the vault output moves to new keys), then buy some.
5. Request an exit (two clicks), mine a block. With the exchange honest it publishes the
   latest state; your share arrives at a new address of your wallet after a block.
6. **Get 1 test coin** twice: the coins arrive at two different addresses (the inspector shows
   each transaction's outputs).

## Q. Encrypted backup on the server (browser wallet)

A browser wallet lives only in that browser. With **Backup on the server** the server's
watchtower keeps a copy, locked with a password the server never sees. Not audited; test
networks only.

Automatic tests, from `console`:
```
go test -run "Backup|BrowserWallet" -v
```
They check the key made from the name and password (the same for "Alice" and "alice", different
for anything else, a wrong password or a changed copy refused), the watchtower's rules (a first
copy only once, never an older copy over a newer one, the token needed to read, replace or
delete, the size limit, the limit on how many it keeps, saving), and a wallet that backs itself
up after a change, is restored, notices a newer copy from another device, changes its password
and turns backups off. The browser wallet test restores the wallet in a second, empty browser
and checks it is the same wallet and still backing up.

By hand (with `go run . start`, then `go run . web` in another window):

1. Open `http://127.0.0.1:9500`, start a wallet called `zed`.
2. On the **Account** page, under **Kept in this browser**, find **Backup on the server**. Type a
   password of at least 12 characters twice and press **Back up**. It says "On, under the name
   "zed". Last copy: ..." and the time moves on a few seconds after each change (lock some
   coins to see it).
3. Open `http://localhost:9500` (another address, so the browser keeps separate storage, like
   another computer). On the start screen, **Restore from the server**, name `zed` (any case)
   and the password. The same wallet opens: same coins, same vaults, and the backup box says On.
4. A wrong password says there is no backup for that name and password.
5. **Change password**, then **Stop backing up** (asks first): the watchtower's page
   (`http://127.0.0.1:9400`) counts the backups it keeps.

## R. Proof of reserves (separate programs and browser wallet)

Once an hour, if anything changed, the exchange writes down what it owes every wallet (its cash
and its side of each open vault) in a sum tree, shows the totals on a public page, and records a
digest in a transaction from its own address to itself on Ethereum's test network (Sepolia on
the public test networks; the local Ethereum chain otherwise). Each wallet checks by itself that
it is counted with the right amounts. Our own design, not audited; test networks only.

Automatic tests, from `console`:
```
go test -run Reserves -v ./...
```
`TestReservesTree` checks the tree by itself: every path leads to the root, a changed entry, a
branch with a negative total and other totals are refused, and the digest changes when any
figure does. Then, on Bitcoin, Litecoin, Ethereum, hidden-key and quantum-resistant vaults, an
exchange takes snapshots and a wallet checks them: everything checks out while the exchange is
honest, and the wallet finds it out when the exchange counts less cash, less in a vault, leaves a
vault, its coins or the whole account out, publishes lower totals than its tree, changes the
page after recording it, or (Ethereum) points at another transaction. A vault opened after a
snapshot, or a state that hasn't reached the wallet yet, is checked again later, not reported.
Also: only the account itself gets its entry on a shared server, the public part needs no
signature, a snapshot only when something changed (the first within a minute of someone having
cash or a vault), and the last 24 are saved.

By hand (with `go run . start`):

1. In a wallet, lock some coins and add some test cash. On the exchange's admin page
   (`http://127.0.0.1:9200/#/funds`), **Proof of reserves**: press **Take a snapshot now**. The line
   below says the snapshot number, the accounts and the cash owed, and "Record: waiting for a
   block".
2. Mine a block on the Ethereum tab. The admin page then says "Record: in a block".
3. **Open the public page** (`http://127.0.0.1:9200/reserves`): the totals per coin against the
   coins in the vaults ("covered"), the record, the root and digest, and the vaults' coins.
4. In the wallet, the **Account** page, **Proof of reserves**: press **Check now**. Every line has a
   tick: your entry, your cash, each vault and its coins, the vault coins overall and the record.
   A line with a dash is checked again later (for example a record still waiting for a block).
5. Trade, take another snapshot, check again: the vault line shows the new state number.

## S. Price charts and real-world prices (separate programs and browser wallet)

Every price is now a whole number of millionths of a dollar, so a coin worth a few cents (POL)
has an exact price ($0.06091). The exchange can follow real-world prices: every 10 seconds it
asks Coinbase for each coin's price in US dollars (Kraken if Coinbase doesn't answer). Only the
exchange asks; wallets never contact those sites. The coins and cash stay test-only and worth
nothing. Each coin page has a price chart (candles of 1 minute, 15 minutes, 1 hour, 1 day,
1 week or 1 month, or everything at once), filled in with the real history when real-world
prices are on.

Automatic tests, from `console` (they use a made-up price source, never the real sites):
```
go test -run "Price|Candles" -v ./...
```
`TestPriceUnits` checks the arithmetic (cost of an order, coins for some cash, rounding,
writing and reading prices). `TestOldPricesConverted`: an exchange file and a wallet file from
before (whole dollars) are converted once on loading. `TestCandles`: candles per interval,
volume, filling in history, the newest kept. `TestCandleWeeksMonths`: weeks start on Monday
(UTC), months on the 1st, "all" picks days, weeks or months so it fits, and days before the
source's history starts aren't asked for again. `TestPricesWhileFilling`: prices keep coming
while a slow history download runs. Then on Bitcoin and Ethereum: the first real price
replaces the test price, an order far from it is cancelled with a note, the price follows the
source and the exchange's orders with it, a trade between two wallets doesn't move a real
price but shows on the chart, a quiet source stops the exchange's orders after 5 minutes,
everything is saved and loaded, switching back to test prices works, and an older wallet's
order is refused with a message to update. `TestSplitSwap` also checks that a swap is retried
when a price moves while it's being prepared.

By hand (with `go run . start`; the exchange needs the internet for real prices):

1. On the exchange's admin page (`http://127.0.0.1:9200`), **Prices**: **Real-world prices** is
   pressed (the exchange starts with them). Within a few seconds each coin's row shows a price
   marked **live** and "Coinbase a second ago" under **Last answer**. Under **Chains** the
   **Set price** box is replaced by "Follows the real market".
2. In your wallet, the **Price chart** on each coin's **Trade** page shows candles. The note above it
   says "Real-world price from Coinbase". Buttons **1m**, **15m**, **1h**, **1d**, **1w**,
   **1mo** change the candle size; drag the chart (or use the arrow keys after clicking it) to
   look back, **Back to now** returns. **All** fits the coin's whole history on one screen
   (in days, weeks or months, whichever fits; the note says which). Hover a candle to see its
   open, high, low, close and volume; day, week and month candles are UTC.
3. Trade (Trade now or a limit order that fills): a triangle marks your trade on the chart,
   and the bars at the bottom show the volume traded on this exchange.
4. On the admin page press **Test prices**. The rows lose **live**, the **Set price** boxes
   come back, and setting a price (for example `0.0612` for POL) moves the chart's newest
   candle. Press **Real-world prices** again to go back.
5. Older wallets (from before this change) are refused when they place an order or swap,
   with a message to update; update them with `git pull`.

## T. Price alerts (wallet page)

Under each coin's price chart: **Price alert: tell me when the price reaches**. Alerts are
kept in the wallet's own file (not at the exchange), so an account wallet has them on every
device it signs in on. Alerts made before this was the case (kept in the browser) move into
the wallet the first time the page opens.

Automatic test: `go test -run TestAlerts -v ./...` (add, remove, at most 20, each goes off once,
the old browser alerts moved in, saved and loaded).

1. Type a price above the current one (for example 1% higher) and press **Add alert**. The
   first time, the browser may ask whether the page can show notifications; either answer
   works. The alert is listed with **Remove**.
2. Make the price reach it: with test prices, set the price on the admin page; with
   real-world prices, wait or pick a price very close to the current one.
3. Within a few seconds a message appears in the corner for 15 seconds ("BTC rose to …"),
   and a system notification too if you allowed them. The alert moves to "Went off" (the last
   five are kept). Each alert goes off once.
4. An alert below the price goes off when the price falls to it. An alert at exactly the
   current price is refused.
5. With two pages open on the same wallet, an alert goes off on one of them only, and it is
   gone from both lists afterwards.

## U. Stop orders: stop-loss and take-profit (separate programs and browser wallet)

A stop order waits outside the book, where nobody sees it, until the coin's price reaches a
level you pick. Then it becomes an ordinary limit order at your price. The coins (or cash) it
needs are set aside while it waits. Your wallet signs the fills as usual, so it must be
running when the order fills (or opened later: the fills wait for it).

Automatic tests, from `console`:
```
go test -run "TestBookStopOrders|TestPricesBitcoin" -v
```
`TestBookStopOrders`: a trigger the price has already passed is refused; a stop-loss waits
with its coins set aside, doesn't start at a price above its trigger, starts at one below it
and fills against another wallet's bid; a take-profit waits for a rise and can be cancelled;
the page's action works; an older exchange (without stop orders) is refused by the wallet.
`TestPricesBitcoin` also checks that a stop order is cancelled, with a note, when switching to
real-world prices jumps past its trigger.

By hand, with two wallets as in D (Alice has coins in her vault; Bob has buying capacity and
test cash) and **Test prices** on the admin page (so you can move the price yourself):

1. On Alice's page, Order book panel: **Sell**, then **Price falls to…** under "When it goes in
   the book". The trigger and limit price are filled in (5% under the price, and 1% under
   that); amount `0.2`. The button says **Place stop-loss**. Press it.
2. Your orders shows it with a **stop-loss** tag and "Waiting outside the book until the price
   falls to …", with **Cancel**. The book itself doesn't show it. On the price chart a dashed
   amber line marks the trigger. The admin page's **Orders** lists it as a stop order.
3. On Bob's page, place a buy a little under Alice's trigger (and over her limit price).
4. On the admin page, set the price just under Alice's trigger. Alice's order starts ("Started
   at … when the price fell to …"), meets Bob's bid at Bob's price, and both wallets sign.
5. **Take-profit**: **Sell** and **Price rises to…**; it waits until the price rises to the
   trigger. **Buy** with **Price falls to…** (buy the dip) and **Price rises to…** (buy stop)
   work the same way for buying.
6. A trigger the price has already passed is refused ("The price is …, so it has already …").

## V. History (wallet page)

The **History** panel (below the order book) lists everything the wallet did on this
exchange, every coin: trades (with what each cost or brought in), test cash added, vaults
locked, settled, exited and claimed, buying capacity and starter coins. It's kept in the
wallet's own file, never at the exchange.

Automatic test: `go test -run "TestHistoryResult|TestPricesBitcoin" -v ./...` (the result per coin,
thinning of the value chart, and the history written by real trades, saved and loaded).

1. Trade a little (Trade now, a limit order, a swap). Each trade appears at the top of the
   list, and **Trades** goes up.
2. **Trading result**: what your trades made compared with keeping the coins you had, at
   today's prices (green if up, red if down). **By coin** shows, for each coin, how much was
   bought and sold, the average prices and its result. Coins from a faucet or starter coins
   don't count as bought.
3. **Account value**: a line chart of the account's value (coins at the prices then, plus
   cash), a point every 5 minutes while a page of the wallet is open. Buttons **Day**,
   **Week**, **Month**, **All** change the range (remembered).
4. **Download as a spreadsheet (CSV)** saves every line; it opens in Excel.
5. Restart the wallet: the history and the value chart are still there.

## W. Daily copies of the exchange's and watchtower's files

Automatic test: `go test -run TestDailyCopies -v ./...` (a copy a day, named after the day, the
newest 14 kept, the time of the newest read back after a restart).

By hand: start the exchange (or `go run . start`). The admin page says under the status
"Newest daily copy: exchange-YYYY-MM-DD.json …, in …\backups". The folder is beside the
exchange's file (`%USERPROFILE%\castlekeep-data\backups`, or `...\testnets\backups` on the
public test networks). The watchtower's page has the same line. SERVER.md says how to go back
to a copy.

## X. Trailing stops and linked orders (separate programs and browser wallet)

A **trailing stop** is a stop order whose trigger follows the price: a trailing sell's
trigger stays a set percentage under the highest price since you placed it (it only moves
up), a trailing buy's stays that far over the lowest (it only moves down). Its limit price
moves with it. **Linked orders** are two orders of the same side where one cancels the other:
for example a stop-loss under the price and a take-profit over it. When one starts, fills or
is cancelled, the other is cancelled, and only the bigger of the two is set aside.

Automatic test: `go test -run "TestBookTrailingLinked|TestBookStopOrders" -v` (refusals,
the trigger following the price and never going back, a linked stop-loss and take-profit,
cancelling one cancels both, the page's action).

By hand, with two wallets as in D and **Test prices** on the admin page:

1. On Alice's page: **Sell**, then **Trailing**, distance `5` %. The trigger and limit fill in
   (5% under the price, and 1% under that). Place it. Your orders shows a **trailing stop**
   tag and "Waiting outside the book until the price falls to … (5% under its highest since
   you placed it …)".
2. On the admin page, raise the price by a few percent. Alice's trigger rises with it (Your
   orders and the dashed line on the chart). Lower the price a little: the trigger stays.
3. Lower the price under the trigger: the order starts and meets Bob's bid, as in U.
4. **Linked**: place a stop-loss (Price falls to…), then a take-profit (Price rises to…) and
   pick the stop-loss under **Linked with**. The button says "… linked with #N". Your orders
   shows "Linked with order #N" under each. Cancel one: both go. Place the pair again and move
   the price to one trigger: that one starts, the other is cancelled with a note.

## Y. Messages when orders fill (separate programs and browser wallet)

The wallet tells you when one of your orders fills (all or part), when a stop order starts,
and when the exchange or a linked order cancels one. Each shows as a message in the corner of
the page and, if you allow notifications (the page asks the first time you place a limit
order), as a browser notification.

Automatic test: `go test -run TestBookStopOrders -v` (it checks Alice's and Bob's messages).

By hand: with two wallets as in D, place a sell on Alice's page and a matching buy on Bob's.
Both pages show "Order #N filled: …". A partly filled order says how much is still to go. A
page opened later shows at most the last 3 messages from the last 10 minutes.

## Z. Accounts (browser wallet)

An account is a username and a password (no email) for a browser wallet: the server's
watchtower keeps the wallet locked with a key made from your password and gets a new copy after
every change, so you can sign in on another computer or phone. One device at a time: signing
in somewhere else stops the other page. The password itself never leaves the page.

Automatic tests: `go test -run "TestAccounts|TestBrowserWallet" -v` (names, sign-up, wrong
passwords and the wait after 5 of them, signing in elsewhere, changing the password, the
recovery code, signing out, the tower's saved file; and the same in the real browser wallet
running in Node).

By hand, with the browser wallet (`go run . web`, see M):

1. Open the page. The start screen has **Sign in**, **New account** and **No account**.
2. **New account**: a username (3 to 24 letters, digits, `-` and `_`) and a password of at
   least 12 characters, twice. **Create account** shows your **recovery code** once: copy it
   or download it, tick "I've kept my recovery code somewhere safe", then **Open my wallet**.
3. The **Account** page says "Your account: …" with **Change password**,
   **New recovery code** and **Sign out**.
4. Open the page in another browser (or a private window) and **Sign in**: the same wallet.
   Within about 20 seconds the first page goes back to the start screen and says the wallet
   was signed in on another device.
5. **Forgot your password?** on the start screen: the username, the recovery code and a new
   password. The old password stops working.
6. **Sign out** (in the settings, the gear in the top corner, or on the **Account** page) asks first; then the newest copy goes to the server, then the
   wallet is removed from this browser. **Sign in** brings it back.
7. Five wrong passwords in a row make the account wait 1 minute, then 2, 4… before the next
   try. The watchtower's page shows how many accounts it keeps.
8. **A wallet you already have** ("No account", for example one made before accounts
   existed): on the **Account** page, under **Kept in this browser**, press **Make this wallet an
   account**, pick a username and password, and keep the recovery code it shows. The same
   wallet (coins, vaults, history) is now the account: the box turns into **Your account: …**
   and **No account** on the start screen no longer lists it. If its backup on the server
   was on, the account's copies replace it.

## AA. Network fees (Bitcoin and Litecoin, separate programs)

The wallet asks its node for a fee estimate; btcd often has none, so it then works one out
from the transactions waiting in the node's mempool, and else uses 2 sat/vB. A lock pays the
rate for its real size (a wallet with many small coins pays more). The lock box says the rate
and where it came from, and **Max** leaves room for the fee.

Automatic test: `go test -run "TestFeeRateFromWaiting|TestDepositFeeBySize" -v ./...`.

By hand: on the Bitcoin tab, the hint under the lock box says "Network fee: N sat/vB (…)".
Press **Max**, then lock: it goes through, with the fee left over (the box won't take more
than Max; if the wallet's coins change meanwhile, the wallet refuses with "also needs a
network fee of about …" and nothing is sent).

## AB. On a phone

Open the wallet page on a phone (or in a desktop browser's phone view, about 375 pixels
wide). Every page is one column, and the menu is a bar at the bottom: **Home**, **Trade**,
**Wallet**, **History** and **Account**. Trade is split into **Buy / sell** (with the vault card),
**Chart** and **Order book** by a switch at its top. Tapping a price in the order book fills
in the order form right under it. Nothing should be wider than the screen (wide tables scroll
sideways inside their panel). Tapping a candle on the price chart shows its prices; dragging
sideways moves the chart. The start screen, the admin page and the watchtower's page fit too.

## AC. Markets and the 24-hour change (separate programs and browser wallet)

Automatic test: `go test -run TestMarkets -v ./...` (the open 24 hours ago from the 15-minute
candles, high and low, volume here, the small chart, a coin with no history).

By hand: **Markets** on the **Home** page lists every coin with its price, the
change over 24 hours (▲ green / ▼ red, with the percent), a small chart of the last day
(dashed line = the price 24 hours ago), the day's high and low, and how much was traded on
this exchange. Click a row to open that coin's chart on the **Trade** page. The row of your
coins above shows the same change beside each coin's price. A coin whose price history is shorter than a day shows the
change since its first price; one with no history shows "–". It updates every minute.

## AD. Orders that expire, and "fill now or cancel" (separate programs and browser wallet)

Automatic test: `go test -run TestBookTrailingLinked/Expiring -v`.

By hand, in the **Limit order** form, **Keep it**:

1. **Until I cancel it** (as before), **1 hour**, **1 day**, **7 days** or **Until a date…**
   (pick a date and time at least a minute and at most a year ahead). **Your orders** shows
   "Good until …". When the time comes, the exchange cancels what's left (also a stop order
   still waiting, and its linked order) and you get a message "Expired at …".
2. **Fill now or cancel the rest**: the order takes what's in the book at your price or
   better straight away and the rest is cancelled at once; it never waits. The message says
   how much matched. Not offered for stop orders or linked orders.
3. With an exchange older than the wallet, the wallet sends neither and says the exchange
   "is older and doesn't take orders that expire".

## AE. Editing an open order (separate programs and browser wallet)

Automatic test: `go test -run TestBookTrailingLinked/Edit -v`.

By hand: in **Your orders**, press **Edit** on an open or waiting order. Change the price,
the amount (and for a stop order, the trigger), then **Save** (Enter works too; Escape or
**Back** closes it). The exchange has no "change order": the wallet cancels the order and
places the new one, which gets a new number and keeps the same "good until" time. If the new
one is refused (for example more than your vault has free), what was left of the old one is
put back as it was, under a new number, and the message says so. Linked orders and trailing
stops have no Edit button: cancel and place them again.

## AF. Depth chart (wallet page)

Under the price chart: **Depth**. The green steps on the left are the buyers waiting (from
the best bid down, added up), the red ones on the right the sellers (from the best ask up),
the dashed line the middle between them; the exchange's own quotes are included. Hover over
it (or tap on a phone): how much waits at that price or better, about what it's worth, and
how far the price would move if someone traded that much at once. The line under it says the
same in words. With an empty book it says nobody is waiting yet.

## AG. Light or dark colours

In the wallet, the settings (the gear in the top corner) have **Colours**: **Auto** (follows the computer's or phone's
setting), **Light** or **Dark**. The admin page and the watchtower's page have a button at the
top that goes round the same three. It is kept in this browser; on a server, where all the pages share one
address, one choice covers them all (and the proof of reserves page). The charts redraw in
the new colours straight away.

## AH. What's new (wallet page)

After an update, a box on the **Home** page lists what changed, with **Got it** to close
it. Someone opening the page for the first time doesn't see it (there's nothing "new" for
them); it shows again only when a later update adds to the list.

## AI. Server health and activity (admin page)

Automatic test: `go test -run TestHealth -v ./...` (the counts per day, wallets this week, saving
them, warnings for an unreachable node, a public network with no new blocks, an old daily
copy).

By hand, on the **Overview** of the exchange's admin page:

- **Server health**: a list of warnings in red, or "Nothing looks wrong". How long the
  exchange has been running and which version (on a server built with `update.sh`), disk and
  memory free on that computer, the newest daily copy, and each network's newest block (on
  public networks, how long ago the last one came; private test chains only get blocks when
  someone mines). It is checked again every 15 seconds while the page is open.
- **Activity**: the last 7 days (different wallets that used the exchange, trades, dollars
  traded), the number of accounts, open vaults and orders now, and one row per day for two
  weeks with the trades per coin.

To see a warning: stop the chains program while the exchange runs; within 15 seconds the
panel says it can't reach the nodes, **Overview** in the menu gets a red dot, and the other
pages say so in a line under the menu.

## AJ. Accounts on the watchtower's page

Automatic test: `go test -run TestAccounts -v` (the list, unlock, delete).

The watchtower's page (`/tower/?token=…` on a server) has **Accounts** in its menu: each
username, when it was made, its newest copy and size, whether it's signed in and on which
device, and wrong passwords in a row. **Unlock** clears the wait after too many wrong
passwords. **Delete** (press twice within 4 seconds) removes the account and its copy for
good, and the name becomes free. The person can't sign in any more; a page they still have
open keeps working until it's reloaded, but nothing more is copied to the server.

## AK. Updating a server with one command

On the server, as root: `sh /home/castlekeep/CastleKeep/update.sh` (see SERVER.md,
"Updating"). It gets the newest version, says what's new since the version running now,
builds it, restarts the four programs only if the build worked, and waits until the page
answers. Run again with nothing new it says so and stops; `-again` rebuilds anyway.

## AL. "Castlekeep was updated" bar (wallet page)

Automatic test: `go test -run TestPageVersion -v` (the page carries its version, `/version`
answers it, the browser wallet's says nothing while it is being built).

By hand, browser wallet: open the page from `go run . web`, then change something small in
`web/page/home.html` and restart the web program (it builds the wallet again). Within five
minutes, or as soon as you switch back to the tab, a green bar at the top says
**Castlekeep was updated** with **Reload now**; reloading opens the same wallet again and the
bar is gone. While the web program is still building, nothing shows yet. The separate wallet
program: change `web/page/home.html`, restart `go run . wallet`; once the page has reconnected
(the red "Lost contact" bar goes away) the green bar shows. An unchanged restart shows none.

## AM. All your orders (separate programs and browser wallet)

Automatic test: `go test -run TestBookBitcoin -v` (subtest `PagePlaceAndCancel`: the order is
listed with its coin, and gone once cancelled).

By hand: place limit orders on two coins (for example a sell far above the price on Bitcoin
and a buy far below on Ethereum) and a stop order on one. **All your orders** under Markets, on **Home**,
lists all of them, by coin, with how much is filled, "Good until" and, for a stop order, the
price it waits for. The rows of the coin you're on are tinted. **Cancel** works from the list
on any coin (a message says what happened). **Edit** goes to that coin on the **Trade** page and opens the
order's edit row in its order book, with the price box ready. Linked orders and trailing
stops have only Cancel. With no open or waiting orders the panel isn't shown; on a phone the
"Good until" column is left out.

## AN. Favourites and sorting in Markets (separate programs and browser wallet)

Automatic test: `go test -run TestFavourites -v ./...` (added once, removed, an unknown coin
refused, saved with the wallet).

By hand: in **Markets**, press ☆ beside a coin: it turns into ★ and the coin moves to the top
(several favourites keep the list's order among themselves, with a line under the last). The
row itself isn't opened by the star. Click **24 hours**: biggest rise first (▼); again: biggest
fall first (▲); a third time: the usual order. The same for **Price** and **Traded here** (in
dollars); **Coin** sorts A to Z first. The sort is remembered in this browser; the favourites
are kept in the wallet, so an account shows them on another device too.

## AO. Sending coins out (separate programs and browser wallet)

Automatic tests: `go test -run "TestSendAddresses|TestSendBitcoin|TestSendEthereum|TestLockKeepsFee" -v ./...`
(which addresses are taken or refused, a payment and Max on Bitcoin, the fee, the history; on
Ethereum, Max with a vault open keeps back enough to leave the vault alone, then exits).

By hand, separate programs: on the **Wallet** page, under **Send coins out**, paste an address (on
signet a `tb1…` address, for example the exchange's from its admin page; on a local test chain
`bcrt1…`; on an EVM chain `0x…`), type an amount and press **Check**: a box shows where it goes,
what arrives, the network fee, what leaves the wallet and what's left. **Send …** sends it
and a message gives the fee; it shows in **History** as "Sent out" (the address in the CSV).
**Max** fills in everything the wallet can send. Refused with a plain message: a main-network
address (`bc1…`, `1…`), an address for another test network, a typo (the checksum), more than
the wallet holds with the fee, your own EVM address or the vault contract's. With a vault
open on an EVM chain, Max keeps a little back for the gas of an exit. Changing the address or
amount hides the quote, so Send always sends what was just checked.

## AP. Two-step sign-in (browser wallet with an account)

Automatic tests: `go test -run "TestTwoStep|TestQR" -v ./...` (RFC 6238's codes, the QR code reads
back, setting up and turning off, a code needed at sign-in, wrong and reused codes counted,
the recovery code turning it off, the operator turning it off).

By hand: sign in to an account (`go run . web`), **Account** page → **Set up two-step sign-in**.
Scan the QR code with an authenticator app on a phone (or type the setup key), type the
6-digit code and your password, **Turn on**. Sign out and sign in again: after the password,
the start screen asks for the code; a wrong one says so (five wrong tries make the account
wait), the same code twice is refused. **Forgot your password?** with the recovery code still
works without the phone, and says two-step sign-in is off now. On the watchtower's page the
account shows "on" under Two-step, with **Turn off** (a second click within 4 seconds).

## AQ. Pages (every version of the wallet)

No automatic test covers the page's layout; check it by hand.

1. The menu beside the name (on a phone, at the bottom) has **Home**, **Trade**, **Wallet**, **History** and
   **Account**, and marks the page you're on. Each page shows only its own parts:
   - Home: What's new, your coins and cash, Start here, Markets, All your orders.
   - Trade: the price chart, beside it a small vault card with Buy and sell (and swap) under
     it, then the order book. At the bottom, two lines that open: **Vault details** (states
     you've signed, scripts, what's exposed, your watchtower) and **Activity and
     transactions**. With **Test tools** on, also **Test the exchange** and the things to try.
   - Wallet: your balance and address, Send coins out.
   - History: results, account value, everything you did.
   - Account: sign-in, backups and Proof of reserves.
2. Reload, and use the browser's back button: you stay on, or return to, the right page. The
   address ends in `#/trade`, `#/wallet` and so on, so a page can be bookmarked. An old
   `#/vault` address opens Trade.
3. The coin buttons show only on Trade and Wallet, and the coin you picked stays
   picked when you change page.
4. Request an exit: **Trade** in the menu gets a dot until the exit is over, the vault card
   shows the exit clock, and Buy and sell says why trading is off.
5. **Vault details** in the card opens that line and goes to it; **Inspect transaction** in the
   Activity list shows the transaction beside it.
6. In the one-program console (`go run .`) there is no History or Account page, and with no
   price chart the vault card and Buy and sell are side by side.

## AR. Trades that get interrupted (separate programs and browser wallet)

A trade now happens completely or not at all. Automatic tests, from `console`:
```
go test -run TestFinish -v
```
They lose requests and answers between the wallet and the exchange at every step, and stop and
reload either program in between, then check that coins, cash and states agree on both sides:
selling and buying (`Trades`), swaps (`Swaps`), order book fills (`Fills`), buying capacity
(`Capacity`), one-time keys (`Quantum`), an exit in the middle of a trade (`Exit`), an offer the
wallet drops (`Dropped`), what the separate watchtower holds then (`Tower`), and a stop right
around a vault's deposit (`Deposit`).

By hand: the moment is too short to hit by clicking. If it does happen, the page says **Not
finished yet**, Buy and sell say why they wait, and a message comes when the wallet has finished
the trade by itself, also after closing and opening it again. You can always exit meanwhile.
What this doesn't change: until the exchange answers, only the exchange knows whether it
recorded the trade, so a dishonest one could stay silent; then you exit.

## AS. Indicators on the price chart (wallet page)

Automatic test: `go test -run TestChartIndicators -v` (averages, bands and RSI against known
answers; it needs Node and is skipped without it).

By hand, on **Trade**, above the chart:

1. **Average 20**, **Average 50**, **Bollinger bands** and **RSI** are off at first. Press each: its
   line (or the RSI strip under the chart) appears, with its value above the chart and a sentence
   on what it shows below it. The page remembers which are on.
2. Move the mouse over the chart or the RSI strip: the values are the ones at that candle. Drag
   either to look back in time. On a phone, tap a candle.
3. With few candles, a line starts only where there are enough of them (20 or 50; 15 for RSI).

## AT. Pages on the admin and watchtower pages

Automatic test: `go test -run TestAdminPages -v` (every panel is on a page of the menu, and no
page is empty). By hand:

1. The admin page's menu: **Overview** (at a glance, Server health, Activity), **Funds** (coins
   and addresses, Starter coins, Proof of reserves), **Prices** (real-world or test prices, each
   coin's price and behaviour, Market maker), **Vaults** (open or closed) and **Orders** (one coin
   at a time). The watchtower's: **Overview**, **Accounts**, **Wallets** (press one to open it).
2. Set a coin to **Offline** under Prices: every page then says so under the menu, with a link back.
3. Type a wrong value in **Market maker** (a distance of 900%) and **Save**: the reason shows under
   the menu for a few seconds.
4. Reload and the Back button keep the page you were on. On a phone the menu is at the bottom.

## AU. Deposits, and networks that don't answer (separate programs and browser wallet)

On a public test network a vault should open within a block or two of locking (about 12 seconds
each on Sepolia). Automatic tests, from `console`:
```
go test -run "TestDeposit|TestLiveSite|TestNodeSilent|TestSentAgain|TestWatchtowersTryAgain|TestEVMFailed" -v
```
They play a node that's a moment behind or doesn't answer, an exchange that's away when the
deposit arrives, transactions that fail or get lost, vaults an older version left stuck, and a
whole vault life on a network that makes its own blocks (`TestLiveSite`).

By hand, on the local test chains, with **Test tools** on:

1. On an EVM coin with no open vault, set the exchange to **Offline**, lock some coins and mine a
   block. The vault card says **Deposit in, opening the vault** and why it's waiting, and
   **Request exit** works from there.
2. Set the exchange back to **Honest**: within a few seconds the vault opens by itself.
3. On a public network whose node doesn't answer, the numbers stay as they last were, with a line
   under the block number saying so, until the node is back.

## AV. Buying in one step (separate programs and browser wallet)

Automatic tests, from `console`:
```
go test -run "TestBuy" -v
```
They buy on Bitcoin, Litecoin and Ethereum, on a network that makes its own blocks, with requests
and answers lost and programs restarted at every step, and check what makes it wait or stop.

By hand, on the local test chains, on a coin where you have no open vault:

1. On **Trade**, **Buy** is chosen. Without cash the box says what it can cost. Press
   **Add test funds**: now it lists three steps with their costs.
2. Type an amount and press **Buy**. A card shows the step it's at. Press its **Mine 1 block** twice:
   the deposit goes in, then the exchange's coins, then it says what you bought and for how much.
3. Buy again: your vault is open, so there are only two steps. **Settle** at the end, and mine.
4. **Price limit:** with Test tools on and test prices (admin page, **Prices**), start a buy, then
   raise the price above your limit and mine. It waits and says so. Lower the price: it buys.
5. **Stop:** start a buy and press **Stop**. Nothing is bought, and your deposit is in your vault.
6. **Restart:** start a buy, close the wallet's window, start it again and mine: it carries on.

**Swapping in one step** (`go test -run "TestConvert" -v`): on **Trade**, on a coin with an open vault, open
**Swap into another coin** and pick a coin you have no vault for. It lists what you get, the least you
accept, the fee and the time. Press the button and mine: the other coin's vault is opened and filled first, and
only then is your coin swapped. **Stop** before that, and your coin wasn't touched.

## AW. Your dollars and Settings (every version of the wallet)

No automatic test covers the page's layout; check it by hand.

1. The bar with the name stays at the top when you scroll. In its right corner are two buttons: a
   wallet with the dollars you have on the exchange, and a gear. Each drops down when you press
   it; a click anywhere else, Esc or another page closes it, and only one is open at a time.
2. The wallet has your money on the exchange and **Add test funds**: it adds $10,000 of test
   dollars and the amounts go up at once (on a shared server it stops at $100,000 of cash).
3. The gear: colours, notifications (off here means messages only show on the page), the
   getting-started guide and **Test tools**. In the browser wallet also a way to the **Account**
   page, and **Sign out**. Everything in it is remembered in this browser.
4. On **Trade**, choosing **Buy** shows your cash above the button, with **Add test funds** beside it.

## AX. Several exchanges (separate programs and browser wallet)

Automatic tests, from `console`:
```
go test -run "TestTwoExchanges|TestExchangeList|TestExchangePass" -v ./...
```
They run two exchanges against one wallet: locking, trading, orders and saving at both, picking
the best price, one of them hanging or gone (with an exit there), each exchange only taking its
own key, and a watchtower that covers both.

By hand (with `go run . start`, which runs the exchanges North and South):

1. **Trade** shows "What ... costs" with a row for each exchange. Add test funds, choose the other
   row: the title of the vault, the chart and the cash in the corner change to that exchange. Add
   test funds there too.
2. Lock coins at both and mine a block. Type an amount to sell: each row says what you'd get, the
   best one is marked, and a row where your vault holds too little says so.
3. Tick **Pick the best price for me** and change the amount: the page moves to the best one.
   Choosing a row yourself unticks it.
4. **Home** says what you have at the other exchange, and **All your orders** and **History** say
   where each order and trade was.
5. **One disappears.** Run `go run . start -exchanges 1`, and in another window
   `go run . exchange -name South`. Lock some coins at South, then close that window. The page says
   South isn't answering and offers North. Trade at North as before. Then choose South, press
   **Request exit**, mine a block, skip the exit window and press **Claim alone**.
6. Start South again: within a few seconds your wallet uses it again.

## AY. The bug hunt (separate programs)

A robot runs two exchanges, three wallets and a watchtower on the local test chains, and presses
the page's buttons at random: locking, trading, orders, swaps, sending, exits. On the way it loses
requests and answers (also the nodes'), stops programs in the middle of a save, fills their disk,
opens a wallet from an older copy of its file, sets its clock wrong, and does several things at
the same moment. Every 60 steps it lets everything come to rest and
checks that no coin and no cent appeared or vanished, that the wallet, the exchange and the chain
agree, and at the end that every vault can be closed and every coin spent.

The usual test run includes one short hunt. A longer one, from `console`:
```
set CASTLEKEEP_HUNT=10m
set CASTLEKEEP_HUNT_LOG=%TEMP%\castlekeep-hunt
go test -run TestHunt$ -timeout 60m
```
If it finds something, that folder has what happened step by step, and the programs' files as they
were. `CASTLEKEEP_HUNT_SEED` starts with a chosen number, so you can try the same steps again.
Close the window afterwards, or clear the settings with `set CASTLEKEEP_HUNT=`. Each hunt uses
about 500 MB of memory.

`TestHuntConsole` does the same with the all-in-one console (`go run .`): random actions with the
exchange honest, offline or cheating, then every vault is left. With your watchtower on you may lose
no more than the fees, and no coin may go missing. For longer: `set CASTLEKEEP_HUNT_CONSOLE=5m`.

`TestHuntBook` is a small robot for the order book: two wallets place and cancel orders at random
prices, and sign their fills or don't. At no moment may the two together be better off than at the
start. For longer: `set CASTLEKEEP_HUNT_BOOK=5m`.

`TestReorg` replaces the newest one to three Bitcoin blocks again and again while a wallet trades,
as happens now and then on a real network: what was confirmed waits again, and in the end coins and
cash must add up.

`TestDamagedFiles` changes something in the three programs' files at random and opens them: a program
says what's wrong with its file or starts with it, and never crashes.

Two more robots send nonsense. `TestHostile` writes down two wallets' requests and sends them to
the exchange and the watchtower again with fields changed at random (negative and huge amounts,
other people's vaults, broken signatures), also as a stranger: nothing may crash, nobody may get
richer, and a stranger may not change or see anything of anybody else's. `TestLies` is the other
way round: an exchange and a watchtower whose answers have fields changed. The wallet may not crash
or sign away more than you asked for, and it has to get your coins out with nobody's help. Both run
for a few seconds in the usual test run; for longer:
```
set CASTLEKEEP_HOSTILE=5m
go test -run "TestHostile|TestLies" -timeout 60m -v
```

The bugs it found each have a test: `go test -run "TestStoppedWhileSending|TestNodeNotAnswered|TestOrdersHoldCoins|TestOrdersEndWithVault" -v`
runs the main ones (nearly all of them are in `hunt_found_test.go`).

By hand, two things that changed because of it:

1. **Coins in an order stay there.** Lock 1 ETH, place a limit order to sell 0.8 ETH well above the
   price, then try to sell 0.5 ETH with **Trade now**: it's refused, and **Max** offers 0.2 ETH.
   Cancel the order and all of it is free again.
2. **Orders end with their vault.** Place a limit order, then press **Settle**: the order is gone
   from **Your orders**, and a message says why.
3. **An earlier vault isn't forgotten** (Bitcoin). Lock 1 BTC, add 1 BTC of buying capacity, mine
   a block and buy 0.5 BTC. On the admin page set Bitcoin to **Offline**. Request an exit and mine a
   block: your wallet publishes your newest state. Set the exchange to **Honest** again and lock 0.2 BTC into
   a new vault straight away. The vault card says what's still to come from the earlier vault. Mine
   7 blocks: a message says it was collected, and your wallet has it.
   (`go test -run TestEarlierVault -v` checks this and two other cases.)
4. **An older copy of your wallet catches up** (browser wallet without an account, Bitcoin). Lock
   1 BTC and mine a block. On the **Account** page press **Download a backup**. Sell 0.2 BTC twice.
   Then press **Sign out** (the gear in the top corner), and on the start screen use
   **Load a backup** with that file; it asks before it replaces the wallet. The vault shows 0.6 BTC as yours and a message says that the copy was from before your
   last trades. Trade and settle as usual. (`go test -run TestOldCopy -v` checks this and
   many other cases: buying capacity, interrupted trades and swaps, the exchange or the watchtower not
   answering, a vault opened after the copy (also one closed since), a second exchange, an exchange that lies.)
5. **The server's copy goes first.** With an account or **Backup on the server** on, your wallet
   sends its copy before each step that can't be undone, so signing in on another device a moment
   after a trade has that trade. Stop the watchtower and try to sell: it's refused, with a message
   that the server's copy couldn't be brought up to date. Start it again and the trade works.
   (`go test -run "TestSafeCopy|TestBackupClocks" -v`; the second one also checks devices whose
   clocks are wrong.)

6. **Buying capacity that doesn't come** (automatic). The exchange says it added coins to your vault,
   but never sends them, or puts coins of a kind in that could change the transaction after you
   signed: your wallet refuses the second, and for the first it doesn't trade until its own node
   sees the deposit in a block, and **Request exit** still works.
   (`go test -run TestCapacity -v`. `TestTowerTalk` does the same with a watchtower that lies
   about what your wallet gave it, and `TestTooManyRequests` with a server that is too busy to answer.)

## AZ. Dollars in a vault (separate programs and browser wallet)

Automatic tests, from `console`:
```
go test -run "TestUSDContract|TestDollar|TestSendDollars|TestAttackDollarFill" -v
```
They try the contract's rules on their own, then moving money in and out, buying and selling with it,
leaving without the exchange, the watchtower against an old state, lost answers and restarts, an
older copy of the wallet, a shared server, the proof of reserves, two exchanges, and a public network's setup.
Also limit orders paid from the vault, with lost answers and restarts at every step, and sending dollars.

By hand (with `go run . start`):

1. **Trade > Dollars**. Press **+ Add test funds**, type 1000 and press **Move $1,000.00 into your vault**.
   Mine a block when the card asks (twice). The vault card shows **Yours $1,000.00**, and your cash is $1,000 less.
2. **Move out** $100: at once, without a block. Your cash is $100 more.
3. Choose **Bitcoin**, then **Buy**, and **Pay with: Dollar vault**. Buy 0.01 BTC and mine when asked.
   The dollars in your vault go down by the price, and your cash stays the same.
4. **Sell** 0.005 BTC with **Get paid in: Dollar vault**: at once, and the dollars go up.
5. **The exchange disappears.** Turn on **Test tools** in Settings. On **Dollars**, set the exchange to
   **Offline**, press **Request exit** twice, mine a block, press **Skip 1 day**, mine, then
   **Pay out after the window** and mine. **Wallet** shows the dollars at your own address. Your cash at the
   exchange had no such way out.
6. Set it back to **Honest**. The vault card offers to lock those dollars in a new vault.
7. **A limit order with dollars.** With dollars in a vault, go to **Bitcoin** and **Place a limit order**: choose **Buy**, a price
   under the market and **Pay with: Dollar vault**. Under **Your orders** it says **dollar vault**, and those dollars
   can't be moved out while it waits. Edit its price to over the market: it fills, and the dollars go down.
   A **Sell** order with **Get paid in: Dollar vault** brings the money into the vault a moment after it fills.
8. **Send dollars.** Settle the dollar vault and mine. On **Wallet > Dollars**, type someone's address (theirs is
   on the same page of their wallet), an amount, **Check**, then **Send**. The network fee comes out of your test ETH.

## BA. PIN lock, deleting an account, messages and the clean look (wallet page)

Automatic tests:
```
go test -run "TestPin|TestDelete|TestAnnouncement|TestBrowserWallet" -v
```

1. **PIN lock** (browser wallet). Settings (the gear) > **PIN lock** > set one. Reload the page: it asks for
   the PIN. After 5 wrong tries it makes you wait a minute, then longer. **Lock now** locks it at once, and you can choose to
   have it lock after a while without use. **Forgot your PIN?** says how to get back in: sign in to the account
   again, or load a backup.
2. **Delete account** (a wallet with an account). Settings > **Delete account**. If the wallet still holds coins it says so
   first. Afterwards the username is free again and signing in with it fails.
3. **Messages.** On the exchange's admin page (**Overview**), write something under **Announcement** and
   press **Post**. Each wallet shows it at the top within a minute, until you close it there. **Take it down** removes it.
4. **The clean look** (`TestExtensionInBrowser` also reads every page for long texts). With **Test tools** off, the page has short labels and no explanations; only the
   **Test network** tag stays. Turn it on: every explanation comes back, with the buttons that make the
   exchange go offline or cheat. Your wallet does the same either way.

## BB. A second exchange on a server

On the server, as root: `sh /home/castlekeep/CastleKeep/add-exchange.sh South` (see SERVER.md). It prints the
new exchange's admin link. Its **Funds** page lists the addresses that need test coins. Once they arrive,
**Trade** on the server's page shows a row for each exchange. Running the command again changes nothing and
prints the link again.

## BC. Solana (separate programs and browser wallet)

Automatic tests:
```
go test -run "TestSolana|Solana$" -v -timeout 20m ./...
```
`TestSolanaSame`, `TestSolanaVault` and `TestSolanaPublic` need Solana's own tools in WSL (`solana/README.md`) and are
skipped without them. The rest runs anywhere. With `CASTLEKEEP_SOLANA_LIKE=devnet` set, those three run on a private chain
with the features devnet has now (it asks devnet which). `TestSolanaWrongNetwork` checks that a node on Solana's main
network is asked for nothing but its name.

1. Start the separate programs (part C, or `Start Castlekeep.bat`) and open the **Solana** tab.
2. On **Wallet**, get 1 test SOL, and mine a block (**Test tools** on).
3. On **Trade**, lock `1`, mine, sell `0.6`, and buy a little back. It works like Ethereum.
4. Turn the exchange offline, press **Request exit**, mine, then **Skip 1 day** and take your coins.
5. Mine a few more blocks after another **Skip 1 day**: the 0.002 SOL the vault took on the chain comes back to your wallet.
6. **Vault details** shows the vault's own address: on Solana each vault has one.

The chain behind it is a stand-in for Solana (`console/README.md`, "About the private Solana chain here").

**On Solana's public test network** (devnet; the coins have no value):

1. `go run . chains -network testnets -coins sol -exit-window 1h` in one window; it prints "connected".
2. `go run . exchange` in a second window. It prints the exchange's Solana address.
3. On faucet.solana.com, send that address 1 or 2 test SOL. The exchange says it's putting the program there (about a
   minute; it takes about 0.19 SOL).
4. `go run . wallet -name alice` in a third window. Send test SOL to the address on its **Wallet** page too.
5. Lock `0.1`, sell `0.05`, buy a little back, then settle.

## BD. The browser extension (browser wallet)

Automatic tests (some open Edge or Chrome, hidden, with an empty profile of their own):
```
go test -run "TestExtension|TestWalletBusy|TestQRAddress" -v ./...
```

1. Build it, in the `console` folder: `go run . extension`. It prints a folder and a fingerprint.
2. In Chrome or Edge type `chrome://extensions` (`edge://extensions`) in the address bar, turn on **Developer mode**,
   press **Load unpacked** and pick that folder. Castlekeep opens in a tab.
3. Start the programs (part C) and the page program (`go run . web`) in other windows. Type `127.0.0.1:9500` as the
   server and allow it.
4. Make an account, lock, trade, and reload the tab: it opens the same wallet again.
5. Change something small in the source, for example a word in `web/page/home.html`, and restart `go run . web`. The extension
   says its server runs another version, and stays as it was. Undo the change afterwards.
6. Build it twice: the fingerprint is the same.

**The small window.** Press the puzzle piece in the browser's toolbar and pin Castlekeep, then press its button:

1. It shows your total, a chart of it, and your coins. Press a coin for its price chart. The arrow at the top right opens the big page.
2. **Buy** a little of a coin with a vault open, and close the window at once. Open it again a moment later: the buy went on.
3. With no big page open, buy a coin you have no vault for and close everything. Mine two or three blocks on another
   wallet's page, and open the window again: it says what was bought.
4. Open the big page while the small window is there: both show the same wallet, and only one of them runs it.
5. Set a PIN (**Settings**), close the big page and open the small window: it asks for the PIN, and shows no amounts
   until then. The padlock locks both.
6. **Receive** shows the address as text and as a QR code; **Send** shows the whole address again before it sends.
7. Set a PIN of more than 12 letters and digits: it opens the small window too. Type `0,5` as an amount: it's read as 0.5.
8. Stop the watchtower (or the page program) and open the window: your wallet still opens, or says the server isn't
   answering and goes on by itself once it's back. You stay signed in.
9. **Swap:** press a coin with an open vault, then **Swap**. Pick the coin you want: it says what you get, at least
   how much, and the fee. Mine a block or two: **Activity** and the coin's page say what was swapped.

**Pop-up alerts.** These need the test prices (admin page, **Prices**), so you can change them by hand:

1. In the small window press Bitcoin, then **Price alert**. Type a price above today's and press **Add alert**.
2. Close the small window and every Castlekeep tab, but leave the browser running. On the admin page set Bitcoin's price
   above your alert. Within a minute or so the browser shows it, once. Press it: the big page opens.
3. Place a limit order on the big page (**Set your own price**) and close everything. Move the price past it: the
   browser says the order was filled. The extension opened your wallet out of sight for that.
4. Set a PIN and do the same: it can't open a locked wallet, so it says once that your orders wait until you unlock it.
5. Switch **Notifications** off in **Settings**: nothing pops up any more.

## BE. The attack review (separate programs)

A round of trying to cheat Castlekeep on purpose, on private test chains: as a user, as the exchange, as a stranger on
the network, as another website and as another wallet. What was found is fixed, and each fix has a test that tries
the attack again:
```
go test -run "TestAttack" -v -timeout 20m ./...
```
That doesn't make Castlekeep safe for real money: it's a prototype, and nobody independent has checked it.

## BF. Many friends at once (separate programs)

Automatic tests:
```
go test -run "TestManyWallets|TestNodeDown|TestTurns|TestTowerAsks|TestTidyBooks|TestChanges" -v ./...
```
To see how long things take with 300 wallets that trade without a break for 20 seconds (it needs about a minute;
Command Prompt):
```
set CASTLEKEEP_LOAD=300
set CASTLEKEEP_LOAD_SECS=20
go test -run TestManyWallets -v
set CASTLEKEEP_LOAD=
set CASTLEKEEP_LOAD_SECS=
```
The table shows how long a trade, an order and a page took: half of them, 95% of them, and the longest. On the PC it was
written on, a trade took about 11 seconds before this and 0.3 to 0.5 seconds after it. With 100 wallets it's a few
hundredths of a second.

By hand:

1. Start the separate programs and trade a little. Beside `exchange.json` there's now an `exchange.json.changes`.
2. Stop them with Ctrl+C: it's gone, and everything is in `exchange.json`.
3. Start them again, trade, and end the exchange's program in the Task Manager (**End task**) instead. Both files stay;
   start it again, and nothing is missing.

## BG. The front page (browser wallet)

Automatic tests (the second opens Edge or Chrome, hidden, with an empty profile of its own):
```
go test -run "TestFrontPage" -v
```

1. Start the programs (part C) and `go run . web`, and open `http://127.0.0.1:9500` in a private (InPrivate or
   Incognito) window, which knows nothing of your wallets. The front page is there, with prices from your exchange.
2. Press the three lines beside the drawing of the vault: it shows who signs, and how you get out without the exchange.
3. **Sign in**, **New account** and **Try it without an account** open the start screen at the right place. **What is
   Castlekeep?** at its bottom leads back.
4. Start a wallet and reload: it opens straight away, without the front page. Sign out: the sign-in box, without it too.
5. Make the window as narrow as a phone, and switch your computer to dark mode: the pictures change along.

Its pictures (`console/web/front-*.webp`) are of the real pages, each in light and dark. When those pages change a lot, take new ones
under the same names: 2560 by 1600 for the Trade page, 720 by 1200 for the small window.

## BH. First coins (separate programs and browser wallet)

Automatic tests:
```
go test -run "TestFirstCoins" -v -timeout 10m
```

A private test chain gives a new wallet 2 coins, so empty it first to see this:

1. Start the programs (part C) and open a new wallet. On **Wallet**, send all its SOL (or another coin) to an address that isn't
   yours, and mine a block.
2. Press the wallet in the top corner and **Add test funds**.
3. On **Trade**, choose **Buy** and type `0.1`. The list has a line **To open your vault**, with a price, and **Total** includes it.
4. Press **Buy** and mine a block for each step. The card starts with **Get ... SOL to start with**; at the end your cash went
   down by the total, and **History** shows both purchases.
5. Try again with another empty coin and press **Stop** after the first step: the coins you paid for stay in your wallet.
6. The same works for **Swap**, and for moving dollars into a vault without any ETH. Both take it out of your cash.

## BI. The trading fee (separate programs and browser wallet)

Automatic tests:
```
go test -run "TestFeeMaths|TestFeeTrades|TestFeeOrders|TestFeeDollars|TestFeeBuy|TestFeeAgreed|TestFeeSetting" -v -timeout 10m ./...
```

1. Start the programs (part C), open a wallet and press **Add test funds**.
2. On **Trade**, choose **Buy** and type `0.6` on Solana. The list has **Fee (0.5%)** in dollars, and **Total** is the price of the
   coins plus the fee. Buy it: your cash goes down by exactly what the card says at the end.
3. Choose **Sell**: **You get** is the price less the fee. **Swap** shows the fee too.
4. Under **Order book**, type a price and an amount: the line there says **Fee (0.1%)**.
5. **History** shows the fee of each trade, and so does the downloaded spreadsheet.
6. On the exchange's admin page, open **Prices**. Under **Trading fees** type `0.75` in the first box and press **Save**. The wallet's page
   shows 0.75% a few seconds later. If you press **Buy** before it does, nothing is bought, and a message says what the fee is now.
7. Put it back to `0.5`. **Taken today** shows what the trades above brought in.

## BJ. Dollars on Base and Solana (separate programs and browser wallet)

Automatic tests:
```
go test -run "TestDollars.*(Base|Solana)|TestDollarsTwoNetworks|TestSolanaSameDollars" -v -timeout 30m
```

1. Start the programs (part C), open a wallet and press **Add test funds**.
2. On **Trade**, open the **Dollars** tab. Under **Network** pick **Base**, move in $2,000 and mine a block. Do the same with **Solana**.
   If it says the exchange is still making its test dollars, mine a block and try again.
3. Open another coin's tab and choose **Buy**. **Pay with** lists your cash and each dollar vault that has something in it. Buy a little with each.
4. Under **Order book**, choose **Sell** and pick one of them under **Get paid in**. When the order fills, the dollars are in that vault.
5. Back on **Dollars**, move some out again: they're on the exchange at once, without a block.

## BK. Paying a friend by username (browser wallet)

Automatic tests:
```
go test -run "TestFriendCard|TestPayFriendBitcoin|TestPayFriendEthereum|TestFriendsLimit" -v -timeout 10m ./...
```

1. Start the programs (part C) and the browser wallet. Make two accounts, for example `sam1` in one browser window and `ann1` in a private one.
2. As sam1, open **Account** and press **Turn on** under **Payments by username**. It shows sam1's check code.
3. As ann1, get a test coin, open **Wallet**, type `sam1` under **To** and an amount, and press **Check**. It shows sam1's address and the same check code.
4. Press **Send** and mine a block. sam1's wallet has the coins a few seconds later, and **History** of ann1 says **to sam1**.
5. As ann1, type a name nobody has, and your own: each gets a plain message, and nothing is sent.
6. As sam1, delete the account (in the settings), then make a new wallet with the same username and turn it on. As ann1, press **Check** again: a red
   box says it's another wallet than last time, and **Send** stays off until you tick that sam1 told you the new code.
7. As sam1, press **Turn off**: ann1's next **Check** says so.

## BL. A page that opens faster (browser wallet)

Automatic tests:
```
go test -run "TestPointTable|TestTextChecks|TestPageSentOnce|TestNodeAskedAgain" -v -timeout 5m ./...
```

1. Start the browser wallet (`go run . web`) and open it with the browser's developer tools (F12) on **Network**.
2. The first time, `castlekeep.wasm` is a bit over 3 MB (it was 6.6).
3. Load the page again: `castlekeep.wasm` and `wasm_exec.js` come from the browser's own store, and the page itself is answered with 304.

## BM. Payment links, and who paid you (browser wallet)

Automatic tests:
```
go test -run "TestWhoPaid|TestPayLinkRead|TestShortText|TestQRAddress" -v -timeout 10m ./...
```

1. Start the programs (part C) and the browser wallet, and make two accounts, for example `sam1` in one browser window and `ann1` in a private
   one. In both, turn on **Payments by username** (**Account**).
2. As sam1, open **Wallet** and, under **Request a payment**, type an amount and what it's for. It shows a link and a QR code. (On a private chain
   an Ethereum or Solana wallet has no address to receive on, so try it with Bitcoin or Litecoin.)
3. Open the link in ann1's window: **Wallet** opens with the coin, sam1, the amount and the reason filled in. Nothing is sent until you press **Check**
   and **Send**.
4. Leave **Tell sam1 it's from ann1** ticked and send. sam1 gets a message, and sam1's **History** says who paid and what for, once the coins are there.
5. Send again without the tick: sam1's history says only that coins came in.
6. Change a letter of the check code in the link and open it: it says that the link was made by another wallet, and nothing is sent.

## BN. A crowd (separate programs)

Automatic tests: one made-up crowd of 30 people, and the parts that make it bearable.
```
go test -run "TestCrowd|TestPage|TestPace|TestSaveSoon|TestTowerNearlyFull|TestSameRecords|TestNodeKept|TestGateway" -v -timeout 10m ./...
```

With 1,000 people (about a minute). The exchange, the watchtower and the chains program's gateway run in a program of their own that may use one
processor; the test says how busy it was, how long people waited and whether anybody was refused:
```
set CASTLEKEEP_CROWD=1000
set CASTLEKEEP_CROWD_SECS=15
go test -run "TestCrowd$" -v -timeout 10m
set CASTLEKEEP_CROWD=
```

Don't try this on a server that friends are using.

## BO. Hammering the vault contracts

Random moves at the contracts by anyone, with every signature that exists, at any time. The rules are written down a second time in the test, and
after every move the contract has to agree with them about what was allowed and where every coin is. It looks for mistakes; it can't prove there are none.

Automatic tests (a few seconds each):
```
go test -run TestHammer -v -timeout 10m
```

- `TestHammerRules`: anything goes, also addresses that refuse coins or call the vault back while it pays them. At the end every vault can still be emptied.
- `TestHammerHonest`: one side does what the programs do, everybody else does anything. The honest side always gets its newest state's share.
- `TestHammerCatches`: the same contracts with a mistake put in on purpose, one at a time. Each has to be found.
- `TestHammerMachine`: these tests run the contracts' real code on a small Ethereum machine of our own, because Hardhat is far too slow for millions of moves. This
  one makes the same moves on both and compares.

For millions of moves, set how long each part runs (this uses nearly every processor):
```
set CASTLEKEEP_HAMMER=60s
go test -run "TestHammerRules|TestHammerHonest" -v -timeout 60m
set CASTLEKEEP_HAMMER=
```

Solana's two programs have the same: `programs/hammer.rs` in the `solana` folder, see its README.

## BP. A fee nobody asked for (separate programs)

An exchange can put its own coins into any Ethereum-type or Solana vault. Your wallet pays the 0.2% fee for them only if you asked: it remembers what it
asked for, and signs every request, so that also an older copy of it can tell. If nobody asked, it pays nothing, says so, and stops trading on that vault.
You still get your whole share out alone with an exit.

Automatic tests (a few seconds each):
```
go test -run TestUnaskedCapacity -v -timeout 10m
```

They try coins nobody asked for, another amount than the one asked for, the same request used twice, and a request the exchange said no to and then added after all.

## BQ. Rob this vault (browser wallet)

A page where you play the exchange and try to steal from a vault. It runs the real exchange, wallet and watchtower in your browser, on a practice
Bitcoin chain in the page's memory. No account, and nothing is sent anywhere.

Automatic tests (about 15 seconds; the last ones need btcd, and Node with Edge or Chrome):
```
go test -run "TestRob|TestPracticeChain" -v -timeout 10m
```

- `TestRob`, `TestRobAgain`: every way in, what comes of it to a hundredth of a coin, and that a failed one leaves the vault as it was.
- `TestRobOnBitcoin`: the same on a real Bitcoin node (btcd's private test chain).
- `TestPracticeChainSame`: about 35 good and bad payments sent to btcd and to the practice chain. Both must take the same ones, and refuse the rest for the same reason.
- `TestRobPage`, `TestRobInBrowser`: the page, with every button pressed in a hidden browser.

By hand:

1. `go run . web`, then open `http://127.0.0.1:9500/rob`, or press **Try to rob a vault** on the front page.
2. Try each way in. **Just take it**, **Change what she signed** and **Guess her key** get nothing, and so does **Cheat on a trade**: Ann's wallet refuses it.
3. **Bring back an old balance** when **she's online** or **she's asleep**: you're caught, and lose your 0.10 too. **She's asleep, with no watchtower**: you get away with 0.30. That's how it really is, and why wallets use a watchtower.
4. **Vanish**: 144 blocks later Ann has all of it back without you.
5. **Look at the payments** under a try shows them whole, and what the network said about a refused one.

## BR. Hammering the Bitcoin vault

The rules of the Bitcoin and Litecoin vault are written down a second time in the tests, and random attacks are checked against them: who may move which
output, when, and with what. The practice chain checks every payment with btcd's own code, so what it says is what Bitcoin would say.

Automatic tests (about two minutes; the last one builds the console with 39 mistakes in it that can be switched on, and tries them one at a time):
```
go test -run "TestBitcoinHammer" -v -timeout 20m
```

- `TestBitcoinHammerRules`: any payment anyone could try from any vault output, both kinds of vault, with right and wrong signatures, secrets and waiting times. What the chain takes must be what the rules allow, and the other way round.
- `TestBitcoinHammerHonest`: whole games between the real exchange and the real wallet. One of them is crooked: it loses messages, lies, publishes old balances. The honest one must end up with its share, also when payments vanish before a block has them.
- `TestBitcoinHammerCatches`: 39 planted mistakes, each of which the tests must notice.

For longer (this uses nearly every processor):
```
set CASTLEKEEP_HAMMER=10m
go test -run "TestBitcoinHammerRules|TestBitcoinHammerHonest" -v -timeout 60m
set CASTLEKEEP_HAMMER=
```

The bugs it found have tests of their own: `TestUnfinishedTradeGetsIn`, `TestWaitingExitThrownOut`, `TestSaleThatOnlyWaited`, `TestOldBalanceOnlyShown`,
`TestExitThatVanished`, `TestSettlementThatOnlyWaited` and `TestTowerSettlementDropped`.

## BS. Several watchtowers (separate programs and browser wallet)

A wallet has one main watchtower and can have up to four more, anyone's. Trades never wait for those.

Automatic tests (about 20 seconds):
```
go test -run "TestSecondWatchtower|TestWatchtowerThatIsOff|TestChangingTheMainWatchtower|TestAddWatcherAddress" -v -timeout 10m
```

By hand:

1. `go run . start` in one window. In another, a second watchtower: `go run . watchtower -port 9401 -data %USERPROFILE%\castlekeep-data\second`.
2. On your wallet's **Account** page, under **Watchtowers**, type `http://127.0.0.1:9401` and press **Add**. After a moment the list says what it's doing.
3. Open a Bitcoin vault, sell, and buy a little. Close the wallet and the first watchtower, set the exchange to cheat on its page, and mine: the second one takes the exchange's share.
4. **Remove** makes it forget your vaults.

## BT. The extension keeps watch (browser extension)

While no page of your wallet is open, the extension asks the chains every ten minutes whether somebody has begun to close one of your vaults. If so, it starts
the wallet out of sight, which answers as always, and tells you. With a PIN it asks you to unlock it, and can already punish an old Bitcoin or Litecoin balance by itself.

Automatic tests (about a minute; the last one needs Edge or Chrome):
```
go test -run "TestLookout|TestExtensionGuards" -v -timeout 10m
```

By hand: open a vault in the extension, close every Castlekeep page, set the exchange to cheat on its admin page and mine a block. Within ten minutes there's a message. (The browser has to be running.)

## BU. Buying regularly (separate programs and browser wallet)

Automatic tests (about 15 seconds):
```
go test -run "TestRegular" -v -timeout 10m ./...
```

- `TestRegularDates`: every day, week, two weeks and month, also from the 31st, and after months with the wallet closed.
- `TestRegularBuys`: buys on time, once and never twice, also when the wallet stops half way; waits for too little cash or a price above the limit; stops when the fee went up or the vault is closed.

By hand:

1. On the **Trade** page of a coin with a vault, open **Buy regularly**. Type 50, pick **every week**, and press **Buy now and every week**. It buys once now and lists the next date.
2. **Pause** and **Remove** do what they say. With a price limit below the price it waits, and says why.

## BV. Trading bots (separate programs)

[`BOTS.md`](BOTS.md) explains it, and `console/bot` is an example. Automatic tests (about 15 seconds):
```
go test ./bot
go test -run TestBotExample -v -timeout 5m
```

- The first tests what the bot decides, its limits, and that it only talks to a wallet on your own computer.
- The second starts the exchange, a wallet and the bot, moves the price, and looks at what was traded.

## BW. The second attack review (separate programs)

Every file was read once more as an attacker would, after the parts above were added. Each hole has a test that failed before the fix.

Automatic tests (about a minute):
```
go test -run "TestAttack|TestOldBookFoundAgain|TestBookNumbers|TestHistoryFile|TestWorstPrice" -v -timeout 10m ./...
```

| Who cheats | What went wrong before | Test |
| --- | --- | --- |
| A wallet | Swapping with a much smaller sale than agreed gave it the other coin for almost nothing | `TestAttackSmallerSale` |
| A wallet | "Trade now", swaps and first coins went on at an old price when the real-world prices stopped coming | `TestAttackOldPrice` |
| An exchange | It could fill a limit order long after you had cancelled it | `TestAttackCancelledOrder` |
| An exchange | It could leave itself a share too small to send on, and then your newest Bitcoin balance couldn't be published | `TestAttackTinyShare` |
| An exchange | Giving two quantum-resistant vaults the same keys made the wallet use its one-time keys twice | `TestAttackSameBook` |
| An exchange | A wallet opened from an older copy believed what it said about who had put in what | `TestAttackMadeUpDeposit` |
| An exchange | A wallet could forget a signed deposit of the exchange's that a block took later | `TestAttackForgottenSplice` |
| An exchange | A sale went through at whatever the price was when it answered. Now the page's price counts, less a little | `TestWorstPrice` |
| Anyone | The watchtower told anyone who asked on which device an account was signed in | `TestAttackWhereSignedIn` |
| A friend | A note that starts with `=` was a formula in the downloaded history | `TestHistoryFile` |

## BX. The launch checklists

Four checklists for people who put a new website online went round: what to check first, tricks to try on your own site, and habits that keep it
running. This part says where Castlekeep stands on each point. It is not an audit, and a checklist can't show that nothing else is wrong.

Automatic tests (about two minutes):
```
go test -run "TestLaunch|TestNoSecretsInSources|TestNodeAddress|TestOddLog|TestRefused|TestNewLink|TestTell|TestDailyCopyFails|TestPutBack|TestUpdateScript|TestOnePlace|TestNoCopiedCode|TestPagePolicy" -v -timeout 10m ./...
```

**Tricks to try on your own site**

| Trick | What happens here | Test |
| --- | --- | --- |
| Open the admin page by its address | The page comes without anything in it; every request needs the secret link | `TestLaunchExchange` |
| Change an id to somebody else's | Refused: each request is signed by the wallet it's about | `TestLaunchExchange` |
| Look for keys in the page | There are none, and a server refuses a network node's address with a key in it, since every wallet gets that | `TestLaunchFiles`, `TestNodeAddressWithKey` |
| Send your own price | The exchange uses its own | `TestLaunchExchange` |
| Order a negative, huge or odd amount | Refused | `TestLaunchExchange` |
| Fake a payment | A deposit counts when the chain has it, not when somebody says so | the vault tests |
| Send the same request 100 times at once | It counts once | `TestLaunchExchange` |
| Make yourself admin when signing up | There is no such setting; extra fields are ignored | `TestLaunchAccounts` |
| Guess the sign-in code or password | After five wrong ones the account waits, longer each time | `TestLaunchAccounts` |
| A script as a name | Refused as a username, plain text everywhere else | `TestLaunchAccounts` |
| Upload something else than asked for | Only a wallet's backup can be uploaded, at most 2 MB; the server can't open it and never runs it | `TestLaunchAccounts` |
| Open `.env`, `.git`, backups | Not there | `TestLaunchFiles` |
| Keys in the published sources | None found, and the test looks each time | `TestNoSecretsInSources` |

**Changed because of the lists**

| Point | Before | Now |
| --- | --- | --- |
| Write down suspicious things | Refused requests left no trace | **Refused lately** on both operator pages, and a warning when there are many |
| Know first when something breaks | Only the page said so | Short messages to your phone ([SERVER.md](SERVER.md#when-something-looks-wrong-messages-and-the-refused-list)) |
| Replace a leaked key | The admin link could only be changed by editing a file | **Make a new link** |
| Try out going back to a copy | A restored exchange could send an old balance to the chain, which wallets take for cheating | It waits for each wallet to show its newest balance, and each copy is opened once to check it |
| Undo a bad update | By hand | `update.sh -back` |
| Codes for a lost password work once | A recovery code worked again and again | Using it gives you a new one |
| Page headers | Some were missing | A page can't use the camera, microphone, place or payments, other sites' windows can't reach it, and browsers come back over HTTPS only |
| Unused packages | Two | Removed |
| Copied code | The same lines in several places | In one place, and a test that looks for copies |
| Long lists | Drew everything at once | 50 rows at a time, with a **Find** box |

**Doesn't apply:** database queries (there's no database), cookies and forged requests that ride on them (there are no cookies: wallets sign their requests), an AI to talk into
things, uploading photos.

**Still open, on purpose:** `golang.org/x/crypto` is the old version that the Bitcoin packages ask for. Its known holes are in parts Castlekeep doesn't use (mostly SSH).
More servers only make sense once one is too small.

By hand, on a server:

1. Open `/exchange/?token=wrong`. The page stays empty. On your own admin page, **Refused lately** has a new line.
2. Type a wrong password for your account five times: it says how long to wait. The watchtower's page lists it under **Refused lately**.
3. **Make a new link** on the admin page: the old address stops working in every other tab.
4. **Forgot your password?** with your recovery code: a new code comes up, and the old one is refused from then on.

## BY. Privacy, terms, licences, and pages everyone can use

A list of things that get websites into legal trouble went round: privacy page, terms, cookies, claims, licences, pages that some people can't use.
This part says what came of it. It is not legal advice, and it doesn't make Castlekeep fit for real money.

Automatic tests (about three minutes; the ones with "ForEveryone" need Node, and Edge or Chrome):
```
go test -run "TestPapers|TestPrivacyPage|TestLicences|TestContact|ForEveryone" -v -timeout 10m ./...
```

| Point | Now |
| --- | --- |
| Privacy page | `/privacy`, in plain words. `TestPrivacyPageIsTrue` fails when a program starts to keep something the page doesn't know about |
| Terms, and agreeing to them | `/terms`, with a link under **New account** and **No account** |
| Refunds | Nobody pays anything, and the terms say so |
| Who runs the server | Typed on the admin page, shown on both pages |
| Cookies, tracking, outside files | There are none, and a test looks for them |
| Only what's needed | The exchange no longer saves anything about the internet addresses that got starter coins, and the log shows them without their last part |
| Other people's code | `/licences`, and `LICENCES.txt` in the extension. A test compares it with what is built in |
| Pages everyone can use | Every page is opened in a real browser, light and dark, wide and at 320 pixels, and walked through with the Tab key |

That last test found, and these are fixed: boxes to type in with an edge too faint to see; prices in the order book that only a mouse could press; the page behind
the sign-in box reachable with the Tab key; the keyboard's place lost when a part of the page was drawn again; things hidden behind the phone's bottom
menu; market and order buttons too small for a finger; parts without a name for screen readers.

**What it can't tell:** whether the names and the order make sense to someone who listens to the page. Nobody has tried it with a screen reader yet.

By hand:

1. Put the mouse away. On **Trade**, press Tab: **Skip the menu** comes first, then everything in order, each with a clear ring. Enter on a price in the order
   book fills in the order form.
2. On your admin page, **Overview**: type something under **Who runs this server** and press **Save**. It's on `/privacy` and `/terms` after a reload.
3. **New account** has a line with the terms. They open in a new tab, so nothing you typed is lost.

## BZ. How the code is arranged

Castlekeep's code is in parts with walls between them, and the pages are put together from pieces.
[`console/MAP.md`](console/MAP.md) says what each part and file is for, and where to go to change something. Some tests
keep it that way: they fail when a part uses one it shouldn't, when something that belongs in one place is done in
another, or when the map doesn't have a file.

```
go test -run "TestWalls|TestMap|TestDoors|TestRulesOnly|TestNoCopiedCode|TestPieces|TestOnePlace|TestScripts" -v ./...
```

To see one work: write `crypto/rand` into the imports of any file outside `basics`, use it there, and run `go test -run TestMap .`
It names the file and the line, and says where secrets are made. Undo it afterwards.

What the wallet's page looks like didn't change, and neither did the contracts, the saved files or what the programs say to
each other. The version before this one and this one were run on the same files, and against each other, with ordinary,
hidden-key, quantum-resistant and Solana vaults, open orders and cash. Nothing was lost in either direction.

Four older bugs came to light on the way. Each has a test:

| What went wrong | Test |
| --- | --- |
| The exchange stopped right after sending somebody's first coins or starter coins, before it had saved that: it forgot the payment | `TestPaymentsWrittenDown`, `TestPaymentNeverMade` |
| After an order was filled and saved, another waiting fill could be saved under the wrong place in the list | `TestSavedFillPlace` |
| A quantum-resistant vault with nearly all of its one-time keys used couldn't be settled any more, only left alone | `TestQuantumLastPages` |
| An exchange that went back to an older file never got an Ethereum vault's newest balance if the wallet had been restarted meanwhile | `TestPutBackBehind/EVMRestarted` |

## What a failure looks like

- Automatic tests: a `--- FAIL` line with the expected and actual values.
- Pages: a red message in the bottom-right corner and a red "Refused" entry in the Activity
  log. Some refusals are expected, for example **Claim alone** before the exit window ends.
