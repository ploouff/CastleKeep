# Castlekeep console

A clickable version of Castlekeep for **Bitcoin, Litecoin, Ethereum, Polygon, Base, BNB Chain
and Avalanche**. It starts a
private test chain for each coin on your computer and opens a web page where you can lock
coins into a vault, trade, settle, request an exit, move the chain forward, and switch the
exchange between honest, offline and malicious.

Every button creates real transactions, and the chain itself (a Bitcoin node, a Litecoin
node, or the CastleVault smart contract on an EVM test node) decides whether each one is accepted or refused.

![Castlekeep's Trade page](web/front-trade-light.webp)

> **Test networks only.** The coins have no value, nothing leaves your computer, and the
> code hasn't been audited. Never use it with real coins.

## Contents

- **Start:** [Set up (Windows, Command Prompt)](#set-up-windows-command-prompt), [Run it](#run-it), [Separate exchange and wallet programs (preview)](#separate-exchange-and-wallet-programs-preview)
- **Use it:** [The screen](#the-screen), [Things to try](#things-to-try), [Several exchanges](#several-exchanges), [Order book (several wallets)](#order-book-several-wallets)
- **Other ways to run it:** [In the browser (friends only need a link)](#in-the-browser-friends-only-need-a-link), [On a server, for friends (shared mode)](#on-a-server-for-friends-shared-mode), [Bitcoin signet (public test network)](#bitcoin-signet-public-test-network), [Public EVM test networks (Sepolia, Amoy, Base Sepolia, BNB Chain testnet, Fuji)](#public-evm-test-networks-sepolia-amoy-base-sepolia-bnb-chain-testnet-fuji)
- **How it works:** [How each chain works](#how-each-chain-works), [Saved between runs](#saved-between-runs), [A separate watchtower (keeps watching while your wallet is closed)](#a-separate-watchtower-keeps-watching-while-your-wallet-is-closed)
- **The code:** [Files](#files), [Known limits](#known-limits)

## How each chain works

| Chain | How the vault is built | Exit window | Old-state attack |
| --- | --- | --- | --- |
| **Bitcoin** | Taproot 2-of-2 script, pre-signed exit request, `CHECKSEQUENCEVERIFY` timelock | 144 blocks (about 24 hours) | **Penalty, both ways:** whoever publishes a state gets their own share locked for 6 blocks. Once a state is replaced, each side holds the other's revocation secret for it, so publishing an old state lets the other side take the cheater's share |
| **Litecoin** | The same Taproot scripts as Bitcoin | 576 blocks (blocks are 2.5 minutes, so also about 24 hours) | Same as Bitcoin, with a 24-block lock on the exchange's share |
| **Ethereum** | `CastleVault` smart contract (`contract/CastleVault.sol`). Both sides sign every state. The exchange can lock its own ETH so you can buy from it. | 24 hours on the chain's clock | **Closed:** during an exit only a state with a higher number can replace an older one, and your watchtower submits the newest |
| **Polygon, Base, BNB Chain, Avalanche** | The same `CastleVault` contract and code as Ethereum, each on its own local test node with the chain ID of that network's public test network (Amoy 80002, Base Sepolia 84532, BNB testnet 97, Fuji 43113). Coins: POL, ETH (on Base), BNB, AVAX | 24 hours on the chain's clock | Closed, as on Ethereum |
| **Solana** (separate programs and browser wallet) | The CastleVault program (`../solana`), with the contract's rules, on a private chain or on Solana's public test network (devnet). Both sides sign every state (Ed25519). The exchange can add its own SOL | 24 hours on the chain's clock | Closed, as on Ethereum |

**About the private Solana chain here.** Solana's own test chain needs Linux and can't skip time, so on private chains the
separate programs use a small stand-in (`chain_sol_sim.go`): accounts, signatures, fees and the vault program's rules, written out in Go. A
test gives the stand-in and the real program on a real private Solana chain the same few hundred steps and compares
every answer and every balance (`TestSolanaSame`). What's different from Ethereum for you: a vault takes about 0.002 SOL of
room on the chain, which comes back one exit window after it's closed; an address holds at least 0.00089088 SOL or
nothing; there are no quantum-resistant vaults, because every Solana address shows its public key.

### MuSig2: settling looks like a normal payment (Bitcoin and Litecoin)

New Bitcoin and Litecoin vaults combine your key and the exchange's into one key with
MuSig2 (BIP 327), used as the vault output's Taproot internal key. Settling with the exchange
and adding buying capacity (a splice) then use that key: one 64-byte signature that only
both of you together can make. On the chain it looks like an ordinary single-key payment, so
it is smaller (cheaper) and doesn't show that it was a vault or that two parties signed.

- Nothing else changes: the exit request, the pay-back after the exit window and the
  revocation penalties still use the scripts, which stay hidden unless they are needed.
- Signing takes the same messages as before: your wallet sends a fresh public nonce, the
  exchange answers with its nonce and its partial signature, and your wallet checks it, adds
  its own and checks the final signature before broadcasting.
- A nonce signs once: its secret half is wiped as soon as it has been used, and nonces are
  never saved. If a program stops halfway, that attempt is dropped and started again.
- Vaults opened before this (and vaults from an exchange that doesn't offer MuSig2) keep the
  old 2-of-2 script path and work as before.
- The transaction inspector says "Key path" for these spends, and the vault's scripts list
  starts with the combined key.

### One account, and swapping coins

All the chains belong to **one test account**. The bar on the **Home** page shows
every coin (wallet plus your share of each vault), and the total in test
dollars. Your cash on the exchange is on the wallet button in the top right corner of every
page, one balance for every coin: cash from selling one can be spent on another. Press it for
**Add test funds**, which adds $10,000 of test dollars.

The **Swap into another coin** box sells some of this tab's coin and buys another coin with
the money, in one order and at the prices shown. No cash is used. Behind the scenes it is
two signed vault states, one on each chain:

1. The exchange signs the new state for the coin you buy.
2. Only then do you sign the sale of the coin you sell.

So you never give up one coin without already holding the other. It is not one blockchain
transaction (the chains can't see each other), and it is not a hash-locked "atomic swap".
Each vault is protected by its own chain's rules, exactly as for a normal trade.

What you can swap into follows the buying rules below: any coin you sold from that vault,
plus whatever buying capacity the exchange has locked there.

### Dollars in a vault

Cash at the exchange is a number in its books: if it disappears, so does the cash. In the separate
programs and the browser wallet you can keep dollars in a vault instead. **Trade > Dollars**:

- **Move in** takes cash and puts the same amount of dollars in your vault. The exchange puts its own
  dollars in first, then you both sign them over to you and the cash is taken in the same step.
- **Move out** turns them into cash at the exchange again, at once.
- On any coin, **Pay with** or **Get paid in: Dollar vault** buys from it or sells into it. That's one
  new split in each of the two vaults, like a swap, and none of your cash is touched.
- **Settle** or **Request exit** brings them to your own wallet, as with any coin.

The dollars are a test token (`TestDollar`) on Ethereum's network: on a server that's the Sepolia test
network. Its vault has its own contract, `contract/CastleVaultUSD.sol`, with the same rules as the
Ethereum one. The existing contracts and vaults haven't changed. Anyone can make more of the token, so
it's worth nothing. Moving dollars has no fee besides Ethereum's gas, amounts are whole cents, at most
$100,000 at a time, and limit orders use your cash, not the vault's dollars. You can't send them to
another address from the wallet yet.

### The trading fee (separate programs and browser wallet)

An exchange can keep a little of each trade, in test dollars:

- **Buy**, **Sell** and **Swap** at the exchange's price: 0.5%.
- Orders in the order book: 0.1%, for both sides of a match. An order keeps the fee it was placed with.

The page has a line for it (**Fee (0.5%)**), and **Total** or **You get** includes it. A buyer pays it on top, a seller gets that
much less. A swap pays it once: out of the dollars the sale brings, or, when you pay from your dollar vault, on top. It's
rounded down to a whole cent, so a trade under $2, or an order under $10, has none. Moving dollars in or out of a vault is free, **first coins** (below)
are at cost, and the networks' own fees don't go to the exchange. The 0.2% for coins the exchange adds to your vault is
separate: the page calls it **Vault fee**.

Your wallet sends the fee it showed you along with the trade and checks the amounts before it signs. If the exchange has
changed its fee since, nothing happens, and the page shows the new one. The wallet never agrees to more than 2%.

The operator sets both on the admin page (**Prices**, then **Trading fees**), where 0 means none. It also shows what they brought in today
and in the last 7 days.

### Buying new coins (all chains)

Without help you can only buy back what you sold, because the vault only holds your coins.
On every chain you can ask the exchange to **lock its own coins in your vault** ("buying
capacity"), for a 0.2% fee taken from your share. You can then buy up to that amount with
your cash, or with a swap from another coin, and the coins you buy are in the vault from
the start.

- **Ethereum and the other EVM chains:** the exchange sends coins to the contract (`fund`), as often as needed.
- **Bitcoin and Litecoin:** you and the exchange both sign one transaction (a "splice")
  that spends the vault plus some of the exchange's coins into a bigger vault with the same
  scripts. The exit request and the pay-back are signed again, so the old ones (and every
  older state) stop working. The exchange can add more later with another splice. Its test
  wallet starts with 20 coins.

**In one step.** In the separate programs and the browser wallet you don't have to do any of
that by hand. On **Trade** choose **Buy** and type how much. If the vault doesn't hold enough of
the exchange's coins, or you have no vault, the page lists what your wallet will do and what it
costs, and one button does it:

1. Lock a small deposit in a new vault (only if you have none open): the exchange's 0.2% fee plus
   0.001 of the coin. It stays yours. If your wallet has too little for that and the network's fees, the exchange sends it
   first and takes its price, with the fee of sending it, out of your cash ("To open your vault").
2. Ask the exchange for the coins that are missing, and wait for the block.
3. Buy, once everything is in place.

You set the most you'll pay per coin (at first 1% above the price now): above it, the wallet
waits. A card shows the step it's at, with a **Stop** button. The wallet keeps the buy in its
file, so it carries on after a restart, for at most a day. An exit, a settlement or a problem
with the vault ends it. The exchange still has to be there and willing: it can refuse at any step,
and then nothing is bought. Your deposit stays in your vault, and you get it back as usual.
(Quantum-resistant and hidden-key vaults: lock one yourself first, and Buy uses it.)

If an exit happens and nobody publishes a state, each side simply gets back what it put
in. Your watchtower publishes your latest state during the exit window, so the coins you
bought still count. With the watchtower off, they go back to the exchange.

## Set up (Windows, Command Prompt)

You need [Go](https://go.dev/dl/) 1.21 or newer. Each chain needs its own test node; any
chain you skip shows setup instructions in its tab, and the others still work.

**Bitcoin**
```
go install github.com/btcsuite/btcd@v0.24.2
```

**Litecoin**
```
go install github.com/ltcsuite/ltcd@v0.23.6
```

**Ethereum, Polygon, Base, BNB Chain and Avalanche: option A, Hardhat (tested)**

Install [Node.js](https://nodejs.org) (the LTS version). Then make the folder
`%USERPROFILE%\castlekeep-eth` and, in it:
```
npm init -y
npm install hardhat@2
```
Castlekeep starts its own Hardhat node for each EVM chain from that folder (one node per
chain, each with its own chain ID). You don't need to keep a Hardhat window open any more.
Use `-hardhat <folder>` if you installed it somewhere else.

**Ethereum: option B, Anvil**

Anvil is part of Foundry. Download the Windows release from Foundry's GitHub releases
page, unzip it, and put `anvil.exe` in `%USERPROFILE%\.foundry\bin`. Castlekeep starts it
automatically for every EVM chain (with `--chain-id`). This path uses the same calls as
Hardhat but hasn't been tested yet.

## Run it

Download the repository (**Code → Download ZIP**), unzip it, and open Command Prompt in the
`console` folder:

```
go mod tidy
go run .
```

To use a Hardhat node you started yourself for Ethereum (the other EVM chains still get
their own):

```
go run . -eth-rpc http://127.0.0.1:8545
```

Your browser opens at `http://127.0.0.1:8080`. Each chain mines its first blocks or
deploys its contract while its tab shows a progress screen; this takes about a minute.
Keep Command Prompt open while you use the console, and press **Ctrl+C** to stop. Each run
starts fresh.

**Options**

| Flag | Use |
| --- | --- |
| `-eth-rpc URL` | Use an Ethereum dev node that's already running (Hardhat or Anvil) |
| `-chains btc,eth,pol` | Run only some chains (default: all seven) |
| `-hardhat <folder>` | Where Hardhat is installed (default `%USERPROFILE%\castlekeep-eth`) |
| `-btcd`, `-ltcd`, `-anvil` | Point to a node program that isn't in its default folder |
| `-port 9000` | Use a different port if 8080 is taken |
| `-no-browser` | Don't open the browser automatically |

## Separate exchange and wallet programs (preview)

The console above runs both sides in one program. You can also run the exchange and your
wallet as **separate programs** that never share private keys: they only send each other
signatures over the network, and each reads the chain itself.

**All of them in one window:**

```
go run . start
```

(On Windows: double-click **Start Castlekeep.bat** in the main folder.)

It starts the test chains, two exchanges ([North and South](#several-exchanges)), a watchtower and your wallet in order, labels each
line with the program it came from, opens your wallet's page and prints the addresses of the
other pages. Ctrl+C stops everything, test nodes included. Options: `-name alice` (your
wallet's name; without it, the wallet you used last), `-network testnets` (the public test networks), `-no-watchtower`,
`-exchanges 1` (only one exchange; up to 4), `-fresh`, `-ports 9600` (a second set beside the first). With a password-protected file, start the
programs one by one instead, so each can ask for it.

**Or one window each**, in the `console` folder, in this order:

1. `go run . chains` starts the Bitcoin and Litecoin test nodes and a Hardhat node for each
   EVM chain (Ethereum, Polygon, Base, BNB Chain, Avalanche). Wait until it has mined its
   first blocks and deployed the contracts (about a minute). Add `-eth-rpc
   http://127.0.0.1:8545` to use a Hardhat node you started yourself for Ethereum.
2. `go run . exchange` is the exchange server. It holds only the exchange's keys, its wallet
   (20 test coins per chain), prices and cash. Its admin page opens at
   `http://127.0.0.1:9200`, where you set prices and switch it between honest, offline and
   malicious, and see every vault as the exchange sees it.
3. `go run . wallet` is your wallet. It holds only your keys and revocation secrets and
   opens the usual page at `http://127.0.0.1:9300`.

Your wallet checks every signature and amount the exchange sends before signing anything:

- When you lock coins, the deposit is only sent after the exchange has signed the exit
  request, the pay-back and the opening state.
- For each trade, the exchange signs your copy of the new state first. You then sign
  its copy and hand over your secret for the old state, and the exchange hands over its own.
- When the exchange adds coins (a splice), the secrets for the state before it are only
  swapped once the splice has confirmed.
- On Ethereum, the exchange proposes each new split, your wallet checks and signs it, and
  then the exchange signs. Settling needs a separate settle signature from both, only for
  the latest state.
- Once the exchange has signed a settlement, it stops trading on that vault, so an old
  settlement can't be used after later trades.

Swaps work across all three coins in the separate programs too. The exchange prepares both
sides at once and signs the side you buy first; your wallet checks both splits and the
prices before signing anything, completes the buying side, then signs the selling side.
The price of what you buy comes out of your cash as soon as the exchange signs it (your
balance can dip below zero for that moment), and the money from the sale goes back in once
your wallet signs the selling side, so a completed swap leaves your cash unchanged.

You don't need a vault of the coin you want, or enough of the exchange's coins in it: as with buying
[in one step](#one-account-and-swapping-coins), the page lists what's missing and what it costs, and one button does it all. The
coin you give is only touched at the very end, and only if you still get the least you agreed to (at
first 1% less than the price now). **Stop** it before that and nothing was swapped.

### Several exchanges

One wallet can use several exchanges at once. Each exchange is its own program with its own
name, keys, prices, cash and file, and your wallet finds them by itself (the chains program
keeps the list). `go run . start` runs two: **North** (the one that was always there) and
**South**. To start another one yourself, in its own window:

```
go run . exchange -name South
```

It uses port 9201 and saves in `exchange-south.json`; for a third one add a port, for example
`-name East -port 9202`. A named exchange takes real-world prices from Kraken first instead of
Coinbase (`-prices coinbase` or `-prices kraken` to choose), so the two aren't always the same.

- **Your coins stay in one wallet.** At each exchange you have a separate vault for each coin,
  separate cash and separate orders, signed with a separate account key. The top-right corner
  shows your cash at the exchange you're looking at; Home lists what you have at the others.
- **Trade** shows what the amount you typed costs or brings in at each exchange, fees included,
  and marks the best one. Choose one there, or tick **Pick the best price for me** and the page
  chooses by itself while you type.
- **When one stops answering**, the others carry on. The page says which one is gone and offers
  another, and you can still request an exit at the one that's gone and take your coins back after
  the exit window. If you close one of the exchanges `go run . start` runs, the rest keeps running
  and it prints how to start that one again.
- Selling happens at one exchange at a time: a trade isn't split over several vaults.
- With a separate watchtower, each exchange's vaults are kept there as a wallet of their own.
- Your wallet's file holds everything at every exchange. Opened with a Castlekeep from before
  this, the file loses the other exchanges' part once that older version saves it.

### Order book (several wallets)

Run more than one wallet against the same exchange, each with a name and its own port,
each in its own window:

```
go run . wallet -name alice
go run . wallet -name bob -port 9301
```

Each wallet page then has an **Order book** panel under the Exchange panel: the open sell
orders (asks) and buy orders (bids) from every wallet, your own orders with a Cancel
button, recent trades, and a form for a limit order (side, price per coin, amount). Pick a
price in the book to fill in an order against it (buy from a seller, or sell to a buyer, at
that price); **Max** fills in the most you can still promise.

- Orders match best price first, then oldest first. The trade happens at the price of the
  order that was already waiting, and that price becomes the coin's price.
- The exchange sits in the middle of every trade. When Alice sells to Bob, Alice's vault
  gets a new state that moves the coins to the exchange's side (her cash goes up), and
  Bob's vault gets one that moves the same amount from the exchange's side to his (his
  cash goes down). So to buy, your vault needs buying capacity from the exchange.
- While an order is open, the coins, buying capacity and cash it would use are set aside:
  **Trade now**, swaps and the fee for more buying capacity can't use them. Cancel the order
  to free them.
- When a vault closes, or you request an exit, its open orders end too, with a message.
- Each wallet signs its own side of a fill, and only if it matches an order it placed:
  same coin and side, no more than is left, at its price or better. A resting order is
  signed by the wallet's background check within a couple of seconds.

The admin page shows every open order, by account, and the recent trades.

Not in the separate programs: the "Have the exchange try to steal" demo (the exchange's keys aren't in your wallet to try it with). Ctrl+C in the chains window
stops the test nodes.

### Saved between runs

The three programs keep everything in `%USERPROFILE%\castlekeep-data`, so you can close
them and carry on later:

- `chains\` keeps the Bitcoin and Litecoin test chains. (btcd and ltcd wipe a private test
  chain every time they start, so the chains program saves each block it mines and feeds
  them back in when it starts again. The node checks every block again.)
- `chains\evm-pol.jsonl` (one per EVM chain) keeps that chain. Hardhat forgets its chain when
  it stops, so the chains program records every change (transactions, balances, mined blocks
  and their times) and plays the record back into a new Hardhat node on the next start. The
  blocks, contract and vaults come back exactly; the chain's clock stands still while the
  programs are closed.
- `exchange.json` holds the exchange's keys, its coins, every vault with its signed
  states and secrets, cash balances, prices and the order books.
- `wallet-alice.json` (one per wallet name) holds your keys, revocation secrets, vaults
  and orders.
- `testnets\` holds the same files for the public test networks (chains started with
  `-network signet` or `testnets`), so switching between them and the private test chains
  doesn't mix them up. A file made on the public test networks that is still in
  `castlekeep-data` itself (from before this folder existed) is moved into `testnets\` the
  first time a program needs it, and says so.

These files hold private keys in plain text. That's fine for test coins only.

**Protecting them with a password.** Start the exchange or a wallet with `-password`:

```
go run . wallet -name alice -password
```

It asks for a new password twice (not shown as you type) and from then on saves the file
encrypted: the password is stretched with scrypt and the file sealed with AES-256-GCM. An
existing plain file is copied to `wallet-alice.json.unprotected-<date>` first, so nothing is
lost; delete that copy yourself once the password works. Every later start asks for the
password (with or without `-password`); after three wrong tries the program stops without
changing anything. `-remove-password` saves the file in plain text again. There is no way to
get the keys back without the password. For scripts, `CASTLEKEEP_PASSWORD` can hold the
password instead of typing it. The chains' own files hold no user keys and stay plain.

Anything half-done when a program stopped (for example an order waiting for the second
signature) is dropped, and the other side just asks again. On the private test chains,
transactions still waiting for a block when the chains window closes are lost too, so mine
a block before closing it. With `-eth-rpc`, Ethereum lives in your own Hardhat window
instead: if that was restarted, its vaults are gone with it, and the programs say so.

If the chains program runs fewer networks than last time (for example
`chains -network testnets -coins eth` after using signet), the exchange and wallets say
which ones aren't running and keep their saved keys, coins and vaults in the file
unchanged, ready for when those networks run again.

To start over, add `-fresh` (for example `go run . chains -fresh`). The old data is
renamed (`… .old-<date>`), never deleted. If you start the chains fresh, start the exchange
and the wallets with `-fresh` too: they refuse a file made on different chains. Use
`-data <folder>` to keep the files somewhere else.

### Speeding up a waiting transaction (Bitcoin and Litecoin)

Most vault transactions are signed by both sides long before they are sent (the exit request,
the pay-back, each state), so their fee is fixed when they are signed. If fees rise, one of
them could wait a long time for a block. The separate programs handle this with "child pays
for parent": your wallet spends its own output of the waiting transaction in a new one with a
higher fee, and miners take both together.

- Vaults opened from now on have a small extra output for each side (330 base units) on the
  exit request, so either side can speed up an exit. Older saved vaults keep their old exit
  request (its signatures stay valid) and can still speed up the transactions that pay you
  directly: a published state, the pay-back, a settlement and your deposit.
- When one of your transactions is waiting, the wallet page shows **Speed up your waiting
  transaction**. It aims for the node's fee estimate, or 2 sat/vB when btcd has none (new
  private chains, a freshly synced signet node; the page says which), and at least twice the
  rate the waiting transaction pays.
- During an exit, your watchtower does this by itself once a transaction of yours has waited 2
  blocks.
- A pair that has been sped up can't be sped up again.

The one-program console still uses a flat fee: there you mine the blocks yourself.

### On a server, for friends (shared mode)

To let other people try it from their own computers, the chains program, the exchange and
the watchtower run on a small rented server with `-shared`, behind a web server that adds
HTTPS, and each person runs only their wallet with the server's addresses:

```
go run . wallet -name bob -server https://YOUR.SERVER
```

`-server` finds the chains, the exchange and the watchtower on that address (at `/chains`,
`/exchange` and `/tower`) and is remembered, so the next time `go run . wallet -name bob` is
enough. `-server local` goes back to the programs on your own computer.

With `-shared`, every request a wallet sends is signed with its own account key and may only
touch its own account and vaults; changing modes or prices and the admin pages need the
operator's token; wallets read the Bitcoin chain through a gateway that passes on only
the few calls they use; and limits on requests a second, accounts, vaults, orders and test
cash keep one wallet from slowing the server down for everyone (listed in SERVER.md). It works with the public test networks (`-network testnets`), not the
private chains. Step by step, from renting the server to what friends type: [SERVER.md](../SERVER.md).

### In the browser (friends only need a link)

`go run . web` serves the usual page with the wallet itself running inside the browser: the
same Go code, built for WebAssembly (about 5 MB to download, once per update). A friend opens
the server's address, types a name, and the page makes their keys and keeps them in the
browser's storage. Nothing is installed. On a server it runs as a fourth service behind the
same web server (see [SERVER.md](../SERVER.md)); the page and the programs are then at one
address.

To try it on your own computer, with `go run . start` running in another window:

```
go run . web
```

and open `http://127.0.0.1:9500`. It reaches the chains, the exchange and the watchtower on
their usual ports (`-chains`, `-exchange`, `-watchtower` to change them). The first start
builds the browser version (a minute or two; the page says so meanwhile). After that it is
rebuilt only when the code changes.

- **The name is only a label.** Accounts are keyed by the wallet's own key, so two people can
  pick the same name without seeing each other's coins.
- **One tab per wallet.** A second tab with the same wallet is refused; reload a tab to switch
  wallets ("Switch wallet" in Your wallet).
- **Keep a backup.** "Download a backup" in Your wallet saves the wallet's file. Opening the
  page in another browser, or after clearing the browser's data, gives a new, empty wallet;
  "Load a backup" on the start screen brings the old one back. Anyone with the file can use
  the wallet.
- **An older backup catches up.** Opened from a copy from before your last trades, the wallet
  asks the exchange what it missed, checks every signature on it, and carries on from there. It
  also finds a vault you opened after the copy was made, or a share that's still to come from
  one you have left since, and it finishes a swap that was half done. Three things don't come back: the
  History of those trades, limit orders you placed since (your wallet cancels them and tells
  you), and a trade that was interrupted half-way. If the wallet can't make sure it has the
  newest state, it says that the vault can only be settled. While the exchange doesn't answer,
  a wallet that may be out of date waits before it publishes anything in an exit: publishing an
  old state would cost you the vault. An exchange that lies about which state is the newest could
  still harm a wallet opened from an older copy; a separate watchtower guards against that.
- **The browser's storage is plain text** (no password option), and the page trusts the
  server to send the real wallet program each time it opens.

### A separate watchtower (keeps watching while your wallet is closed)

Your wallet's own watchtower only works while the wallet program runs. On Bitcoin, if the
exchange publishes an old state while it's closed, you have 6 blocks (about an hour on
signet) to take the exchange's share before the exchange can keep it. The watchtower program
keeps watching for you:

```
go run . watchtower
go run . wallet -name alice -watchtower http://127.0.0.1:9400
```

The wallet remembers the watchtower (it's saved in the wallet's file); `-watchtower off` stops
using it and tells the watchtower to forget everything it holds for you.

- **You can have more than one.** Add up to four others on the **Account** page, a friend's for example.
  Those get only what can't hurt you when it's late: the penalty sweeps, and on the EVM chains and Solana
  your newest balance. Trades don't wait for them.
- **It holds no keys to your coins.** After every trade your wallet hands it transactions
  signed in advance that can only pay you: for each state the exchange has revoked, the
  penalty sweep that takes the exchange's share; for each generation, your copy of the newest
  state, signed by both, when it pays you more than your deposit. On the EVM chains it holds
  your newest state with both signatures, which anyone may submit during an exit. Its only key
  is a fee wallet for the gas on the EVM chains (the chains program funds it on the local
  chains; on a public network, send it a little test coin).
- **What it does:** if the exchange publishes an old Bitcoin or Litecoin state, it sends the
  penalty sweep. If an exit request confirms and nobody publishes a state, it publishes your
  newest one. On the EVM chains, during an exit, it submits your newest state if the contract
  holds an older one (or none, when yours pays you more than your deposit).
- **Your wallet updates it before giving anything up.** On Bitcoin and Litecoin the wallet
  hands the watchtower each new state *before* it gives the exchange its secret for the old
  one, so the watchtower never holds a state the exchange could punish. If the watchtower
  can't be reached, the trade (or swap) is stopped before anything is handed over, and the
  page says so. Updates only go forward: the watchtower never swaps a newer state for an older
  one, and it only takes updates from the wallet that signed up with it (a random token).
- **Its page** (`http://127.0.0.1:9400`) lists each wallet's vaults, what it holds and what it
  did. The wallet page shows a line about it under **Your watchtower is on**.
- **Limits:** it sees your vault transactions and amounts (a real one would get them encrypted
  until needed), and the transactions signed in advance have the flat test fee, so it can't
  speed them up. To keep it running all the time it needs a computer that stays on.

### Bitcoin signet (public test network)

Signet is Bitcoin's public test network: real blocks about every 10 minutes, made by the
network, and coins with no value. Bitcoin only (Litecoin has no signet).

```
go run . chains -network signet
go run . exchange
go run . wallet -name alice
```

- The first `chains -network signet` downloads the signet chain into
  `castlekeep-data\chains-signet` (a few GB; it can take hours). The window shows how far
  it has got. Later starts only catch up.
- There's no Mine button and no built-in faucet. Each wallet page shows **your signet
  address**: get free coins from a public signet faucet (search the web for "signet
  faucet") and send them there, then press **Check for coins sent to your address**.
  The wallet also looks by itself every 15 seconds.
- The exchange's admin page shows the exchange's signet address. Send it coins too if you
  want to buy into a vault (buying capacity comes from its wallet).
- Everything waits for real blocks: a lock confirms in about 10 minutes, the cheat window
  is 6 blocks (about an hour), and the exit window is 144 blocks (about a day). The
  watchtowers keep running while the programs are open, and everything is saved if you
  close them.
- Anything you send on signet is public, like on the real network.

### Public EVM test networks (Sepolia, Amoy, Base Sepolia, BNB Chain testnet, Fuji)

```
go run . chains -network testnets -exit-window 1h
go run . exchange
go run . wallet -name alice
```

`-network testnets` is Bitcoin signet (as above), the public test networks of the five
EVM chains, and Solana's (devnet, below). Their coins have no value and come from public faucets.

| Coin | Public test network | Chain ID | Free public node used |
| --- | --- | --- | --- |
| Ethereum | Sepolia | 11155111 | ethereum-sepolia-rpc.publicnode.com |
| Polygon | Amoy | 80002 | polygon-amoy-bor-rpc.publicnode.com |
| Base | Base Sepolia | 84532 | sepolia.base.org |
| BNB Chain | BNB Chain testnet | 97 | bsc-testnet-rpc.publicnode.com |
| Avalanche | Fuji | 43113 | api.avax-test.network |

- **Safety check:** before using a node, the chains program asks it which chain it is on.
  A main network (real coins) is always refused, and so is any chain that isn't the
  expected test network. That chain is then left out.
- **Choosing networks:** `-coins eth,pol` uses only those, and leaving out `btc` skips signet
  (no signet download). `-rpc eth=https://...,pol=https://...` uses other nodes, for
  example your own from a node provider. Not on a shared server: such an address has your key in it, and every
  visitor's wallet gets it. With `-shared`, the program refuses one.
- **Exit window:** `-exit-window` sets it for new EVM vaults, from `1m` to `24h` (default
  `24h`). With `1h` you can try "the exchange disappears" in an afternoon. Bitcoin's exit
  window is counted in blocks and stays 144 (about a day on signet).
- **Coins:** there's no Mine button and no faucet button. Each wallet page shows **your
  address** on that network, with a link to the network's block explorer; send it test coins
  from a faucet. The exchange's addresses are on its admin page and in its window.
- **The contract:** the exchange puts the CastleVault contract on each network by itself once
  its address there has test coins, and tells the chains program the address (kept in
  `castlekeep-data\chains-signet\evm-public-<coin>.json`). Your wallet only uses a contract
  whose code is exactly the CastleVault code built into the program, and refuses to lock
  until then.
- **Each program signs its own transactions** (EIP-1559). Nobody else can send for them.
- **How much to send** (rough, fees change): the exchange needs enough to put the contract
  up plus what it will lock for buyers. Sepolia, Base Sepolia, BNB Chain testnet and Fuji
  fees are tiny now; Amoy's are higher, so send the exchange about 0.5 POL there. The page
  starts with 0.01 to lock and 0.005 to trade.
- Reads from the public nodes are kept for 4 seconds, so the pages and watchtowers don't
  flood them. A node that is busy or down only slows things down; the watchtowers try again.
- Everything you do on these networks is public.

**Solana devnet** works the same way, with these differences (`-coins sol` for only that one):

- **Safety check:** every program asks the node for the hash of its first block before anything
  else, and only goes on if it's devnet's. Solana's main network is refused.
- **The program:** the exchange puts the CastleVault program on devnet by itself, once its address
  has about 0.19 test SOL (most of it is what the program's room on the chain costs). Your wallet
  only uses a program with exactly the code built into it, that nobody can change any more.
- **Coins:** from faucet.solana.com. The exchange also needs the SOL it sells, and the
  watchtower about 0.01. Opening a vault takes about 0.002 SOL, which comes back after it's closed.
- The free public node (api.devnet.solana.com) limits how much one internet connection may ask.
  `-rpc sol=https://...` uses another.
- So far the program has been put up and traded with on private Solana chains, one of them with
  devnet's settings. On devnet itself, Castlekeep has connected and shown addresses, balances and
  prices; the first exchange there with test SOL is the first real try of the rest.

## The screen

| Area | What it does |
| --- | --- |
| **Start here** | A first try in five steps, ticked off as you go: get test coins, lock them, wait for the deposit to confirm, make a trade, get your coins back. The steps sit in one row; under them, the current one says what to do and has one button that does it or shows you where. During an exit the last step follows it (the window running, then the button to take your coins). Once all five are done it folds to one line. Below it, **What the words mean** explains vault, state, settle, exit window, watchtower and the rest. **Hide this guide** puts it away (the page remembers). |
| **Wallet and gear** (top right corner, every page) | The wallet shows the dollars you have on the exchange; press it for **Add test funds** ($10,000 of test dollars, with no value). The gear drops down the settings: colours, notifications, the getting-started guide, **Test tools**, and in the browser wallet Sign out. |
| **Test tools** (a switch in the settings) | Off at first. It shows the tools for trying the safety features: how the exchange behaves (honest, offline, malicious), setting the price, **Have the exchange try to steal**, **Publish an older state yourself**, the exchange's wallet change, and the **Things to try with the test tools** recipes. With it off, the page still says when the exchange has been set to offline or malicious. |
| **Pages** | **Home** (your coins, first steps, markets, all your orders), **Trade** (chart, vault, buy and sell, order book), **Wallet** (receive and send), **History** and **Account**. On a phone the menu is at the bottom. |
| **Your coins and cash** (Home) | Every coin you hold and the total value, cash included. Pick a coin to go to its wallet. On a narrow window only the total shows, with **Show coins**. |
| **Chain tabs** | Switch between the coins. Each has its coin's logo. A green dot means ready. Under them, **How the … vault works, in detail** opens the technical description. |
| **Buttons at the top** | Move the chain forward. On Bitcoin and Litecoin these mine blocks; on the EVM chains they mine one block or skip the clock ahead an hour or a day. (None on the public test networks: blocks come by themselves.) |
| **Your wallet** | Test coins only you control, and the faucet. On the EVM chains, gas fees come out of this. Under **Your protection**: your watchtower's switch and, with a separate watchtower, what it holds for you. |
| **Vault** (on Trade) | With no vault, the box to lock coins into one. While one opens, what it's waiting for. Then: who owns what now (the latest split you both signed), the exit clock, and the Settle, Request exit and Claim (or Pay out) buttons. On Ethereum it also shows the newest state submitted during an exit. Once closed, the box to open the next one. |
| **Buy and sell** | **Trade now, at the exchange's price** (sell or buy), and swap into another coin. With [several exchanges](#several-exchanges), what the amount comes to at each, the best one marked. When trading is off, it says why. **Max** fills in the most you can trade or swap. |
| **Messages** | Each button shows it's working while you wait, and the result appears in the bottom-right corner (red if something was refused). Enter in an amount box presses its button. If the exchange can't be reached at all, a banner says so (and that your coins stay in your vault). The pages follow your computer's dark or light setting. **Request exit** and **Publish an older state yourself** can't be undone, so they ask for a second click. A separate wallet's header says which exchange it uses. |
| **Activity and Transaction inspector** | Everything that happened, and the exact rule that accepted or refused each transaction. |

## Things to try

Switch on **Test tools** in the settings (the gear in the top corner) first. Each tab's "Things to try with the test tools" box
then has the steps for that chain. The best comparison:

1. **Bitcoin tab:** sell 0.5, buy 0.5 back, set the exchange to malicious, request an exit,
   mine twice. The exchange publishes your *older* state, and your watchtower uses that
   state's revocation secret to take the exchange's share (a "penalty sweep"). Mine once
   more: you get the whole vault back. With the watchtower off, the exchange keeps its share.
2. **Ethereum tab:** do the same, then mine twice. The exchange submits the old state, your
   watchtower submits the newer one, and after **Skip 1 day** and **Pay out after the
   window** you get the whole vault back.
3. **Ethereum tab again with the watchtower switched off:** the old state stands. That's
   why someone must watch on your behalf during an exit.

**Swapping:** open a vault on Bitcoin (lock 1 BTC, mine a block). On the Ethereum tab, lock
1 ETH, mine a block, ask the exchange to lock 1 ETH and mine again. Back on the Bitcoin tab,
swap 0.04 BTC into ETH. Both vaults get a new state, and the account bar shows about
0.87 more ETH and 0.04 less BTC.

**Buying new ETH:** on the Ethereum tab, lock 1 ETH and mine a block. In the vault, ask
the exchange to lock 1 ETH and mine a block. Click **Add test funds** (in the wallet in the top corner), choose
**Buy**, buy 0.8 ETH, then settle and mine. Your wallet gets about 1.8 ETH back.

## Files

The first word of a file's name says what it belongs to, so each part sits together in the
folder. A file ending in `_test.go` holds the tests for the file it's named after.

### Start here

| File | What it does |
| --- | --- |
| `main.go` | Where every program starts: picks the command (`chains`, `exchange`, `wallet`...) or runs the one-program console |
| `base_types.go` | Types everything shares: the page's requests, a vault as the page sees it, the activity list |
| `base_price.go` | Prices and amounts: units, rounding, how they're written |
| `base_text.go` | Small checks on text |

### `console_`: the one-program console (`go run .`): both sides in one program

| File | What it does |
| --- | --- |
| `console_account.go` | The shared test account (one cash balance) and coin-to-coin swaps |
| `console_btc.go` | Bitcoin and Litecoin |
| `console_btc_vault.go` | Their vault's scripts and transactions |
| `console_eth.go` | The EVM chains: talking to a node, signatures, contract calls (the separate programs use this too) |

### `app_`: starting, saving and serving the separate programs

| File | What it does |
| --- | --- |
| `app_programs.go` | The `chains`, `exchange`, `watchtower` and `wallet` commands |
| `app_programs_eth.go` | What they show for the EVM chains |
| `app_start.go` | `go run . start`: everything in one window (`_windows`, `_other`, `_js`: the small parts that differ per system) |
| `app_server.go` | The wallet's `-server` option: one address for a shared server |
| `app_shared.go` | Shared mode for a server: signed requests, who may do what, the admin token |
| `app_limits.go` | Limits on a shared server: requests, accounts, vaults, orders |
| `app_page.go` | The wallet's page and what it can ask for, in every program that shows it |
| `app_own_pages.go` | Which web pages may use the programs on this computer, and what those pages may do |
| `app_look_ahead.go` | Looking at the chains without holding up the wallets |
| `app_save.go` | Saving and loading everybody's files |
| `app_save_daily.go` | Daily copies of the exchange's and watchtower's files |
| `app_save_changes.go` | Saving only what changed, in a second file beside the first |
| `app_save_password.go` | Files protected with a password |
| `app_put_back.go` | What the exchange and the watchtower do after starting from an older copy |
| `app_odd.go` | The list of refused requests on the operator's pages, and a new admin link |
| `app_tell.go`, `app_tell_send.go` | Messages to the operator's phone when something is wrong (`app_tell_js.go`: not in the browser) |
| `app_run.go` | What each program serves |
| `app_web.go` | `go run . web`: builds the browser wallet and serves its page |
| `app_front.go`, `web/front.html`, `web/front-*.webp` | The website's front page for new visitors, and its pictures |
| `app_rob.go`, `app_rob_page.go`, `web/rob.html`, `web/rob.js` | "Rob this vault" (`/rob`): a visitor plays the exchange and tries to steal, with the real programs in their browser |
| `app_browser_js.go` | The wallet as it runs inside the browser (`app_browser_other.go`: nothing, for the normal build) |
| `app_term_other.go` | Typing a password without showing it (`app_term_js.go`: not in the browser) |
| `app_version.go` | The "Castlekeep was updated" bar |
| `app_extension.go` | Making the browser extension |

### `exchange`: the exchange

| File | What it does |
| --- | --- |
| `exchange.go` | The exchange's server: its keys, coins and cash, and its own watchtower |
| `exchange_book.go` | The order book: limit, stop, trailing and linked orders |
| `exchange_book_pairs.go` | Which of two matched wallets signs first, and undoing a match that one of them doesn't sign |
| `exchange_maker.go` | The exchange's own quotes in the book |
| `exchange_announce.go` | The operator's message at the top of every wallet's page |
| `exchange_list.go` | Several exchanges: an exchange's name and file, and the chains program's list of who is running |
| `exchange_starter.go` | Starter coins for new wallets on the public test networks |
| `exchange_fee.go` | The fee on trades: the sums, the operator's setting, and the wallet's check of it |
| `exchange_first.go` | First coins: what a new vault takes from the wallet, sent by the exchange and paid from the cash |
| `exchange_reserves.go` | Proof of reserves |
| `exchange_health.go` | Server health and activity on the admin page (`_unix`, `_windows`, `_other`: disk and memory per system) |
| `exchange_page.go` | Everything an open page asks for, in one request |

### `chart_`: prices and charts

| File | What it does |
| --- | --- |
| `chart_prices.go` | Real-world prices and the candles |
| `chart_markets.go` | The Markets list |

### `wallet`: your wallet

| File | What it does |
| --- | --- |
| `wallet.go` | Your wallet: your keys, checking everything the exchange sends, its own watchtower |
| `wallet_addresses.go` | A new address for every payment |
| `wallet_both.go` | What the wallet does the same way on every network |
| `wallet_pin.go` | The browser wallet's PIN lock |
| `wallet_buy.go` | Buying in one step: lock, ask for the exchange's coins and buy, whatever is missing |
| `wallet_exchanges.go` | One wallet at several exchanges: finding them, comparing their prices, carrying on when one is gone |
| `wallet_send.go` | Sending coins out |
| `wallet_orders.go` | The list of all your orders |
| `wallet_history.go` | History, results per coin and the value chart |
| `wallet_alerts.go` | Price alerts |
| `wallet_catchup.go` | Opening a wallet from an older copy: how it catches up with what it missed |
| `wallet_notices.go` | Messages when orders fill |
| `wallet_regular.go` | Buying regularly |
| `wallet_watchers.go` | More watchtowers beside the main one |
| `wallet_lookout.go` | What the browser extension watches while the wallet is closed |
| `wallet_friends.go`, `wallet_requests.go` | Paying a friend by username, payment links, and who paid you |
| `wallet_rest.go` | Whether the wallet still has something to do (the extension closes its hidden page when not) |

### `watchtower`: the separate watchtower

| File | What it does |
| --- | --- |
| `watchtower.go` | The program, and the wallet's side of it |
| `watchtower_accounts.go` | Accounts: username and password |
| `watchtower_backup.go` | Encrypted wallet backups |
| `watchtower_twostep.go` | Two-step sign-in |
| `watchtower_twostep_qr.go` | Its QR code |

### `vault_`: vaults: what the wallet and the exchange sign together

| File | What it does |
| --- | --- |
| `vault_btc.go` | Bitcoin and Litecoin vaults |
| `vault_btc_musig.go` | MuSig2: settling with one combined signature |
| `vault_btc_earlier.go` | Earlier vaults that still have something to collect when a new one is opened |
| `vault_btc_hidden.go` | Hidden-key vaults |
| `vault_eth.go` | Vaults on the EVM chains |
| `vault_eth_quantum.go` | Quantum-resistant vaults |
| `vault_eth_quantum_keys.go` | Their one-time signatures |
| `vault_swap.go` | Swaps between two vaults |
| `vault_dollars.go` | Dollars in a vault: moving them in and out, buying and selling with them |
| `vault_finish.go` | Trades that happen completely or not at all |

### `chain_`: the networks

| File | What it does |
| --- | --- |
| `chain_btc.go` | Talking to a Bitcoin or Litecoin node |
| `chain_btc_ask.go`, `chain_btc_keep.go` | Asking the node, and keeping the answers of a public one for a while |
| `chain_btc_points.go` | Keeps a big table of the signing library out of the browser wallet, which works it out itself (`_js`) |
| `chain_btc_config.go` | Settings per coin: exit window, fees, wording |
| `chain_btc_fees.go` | Network fees and Speed up |
| `chain_btc_signet.go` | Bitcoin's public test network |
| `chain_btc_practice.go` | A practice Bitcoin chain in memory, for "Rob this vault". It checks payments with btcd's own code |
| `chain_btc_again.go` | Sending transactions again when a node forgot them |
| `chain_evm_again.go` | The same for the EVM chains, and coins already promised to a payment that's on its way |
| `chain_evm.go` | The EVM chains: names, chain IDs, colours, starting Hardhat |
| `chain_evm_keep.go` | Keeping the EVM test chains between runs |
| `chain_evm_public.go` | The public EVM test networks, and what to do when their nodes are slow or silent |
| `chain_evm_sign.go` | Signing EVM transactions, and their fees |
| `chain_evm_quantum.go` | The contract for quantum-resistant vaults |
| `chain_sol.go` | Solana: addresses, transactions, and the vault program's steps |
| `chain_sol_engine.go` | Solana for the wallet, the exchange and the watchtower |
| `chain_sol_sim.go`, `chain_sol_local.go` | The stand-in for a Solana chain on this computer, and keeping it between runs |
| `chain_sol_public.go` | Putting the program on Solana's public test network |
| `chain_sol_dollars.go` | Dollar vaults on Solana (`chain_sol_sim_dollars.go`: on the stand-in chain) |
| `chain_evm_dollars.go` | The contract for dollar vaults, and the exchange's test dollars |
| `chain_evm_versions.go` | The two versions of the vault contracts |

### `hunt_`: the bug hunt

| File | What it does |
| --- | --- |
| `hunt_test.go` | A robot that uses Castlekeep at random, loses requests and answers, and stops programs half way (TESTING.md, AY) |
| `hunt_checks_test.go` | What it checks: no coin and no cent appeared or vanished, and both sides agree |
| `hunt_found_test.go` | A test for each bug it found |
| `hunt_book_test.go` | A robot for the order book alone: two wallets that sign their fills, or don't |
| `hunt_console_test.go` | The same kind of robot for the all-in-one console |
| `hunt_hostile_test.go` | Robots that send the exchange and the watchtower nonsense, and that answer the wallet with lies |
| `hunt_reorg_test.go` | Replaces the newest blocks while a wallet trades |
| `hunt_damaged_test.go` | Opens save files with something in them changed |

### Hammers and attacks (tests)

| File | What it does |
| --- | --- |
| `vault_btc_hammer_test.go` | The Bitcoin vault's rules a second time, and random payments checked against them |
| `vault_btc_hammer_honest_test.go` | Whole games between an honest and a crooked side, and a test for each bug they found |
| `vault_btc_hammer_catch_test.go` | Plants mistakes in the vault, which the two above must notice |
| `attack_test.go`, `attack_review_test.go` | A test for each hole the attack reviews found |
| `launch_check_test.go` | The tricks people try on any new site ([TESTING.md, BX](../TESTING.md#bx-the-launch-checklists)) |
| `app_update_test.go` | `update.sh`, on a stand-in for a server |

### Folders

| File | What it does |
| --- | --- |
| `web/index.html` | The wallet's page |
| `web/boot.js` | The browser wallet's start screen |
| `web/exchange.html` | The exchange's admin page |
| `web/tower.html` | The watchtower's page |
| `web/extension*.js`, `web/extension-small.html` | The browser extension: its small window, its toolbar button, and the hidden page that runs the wallet |
| `bot/` | An example of a trading bot ([BOTS.md](../BOTS.md)) |
| `web/reserves.html` | The proof of reserves page |
| `contract/` | The smart contracts: `CastleVault.sol`, `CastleVaultPQ.sol` (quantum-resistant), `CastleVaultUSD.sol` (dollars, with the test token), and their compiled code; `CastleVaultSOL.so` is the Solana program (source in `../solana`) |

## Known limits

- **Claim alone on Bitcoin and Litecoin pays back deposits.** Without buying capacity only
  you deposit, so you get the whole vault. With it, the exchange gets its deposit back too,
  and your watchtower publishes your latest state if it pays you more.
- **Revocation on Bitcoin and Litecoin only works if someone is watching.** Your watchtower
  must sweep an old state within 6 blocks (BTC) or 24 blocks (LTC). Ethereum uses state numbers.
  In the separate programs, the watchtower program does this while your wallet is closed, as
  long as it keeps running.
- **Buying capacity waits for a block each time.** You can ask for more as often as you like
  (up to 5 coins per request), but only one request waits for a block at a time. On signet
  that is about 10 minutes per request.
- **Changing the contract leaves old EVM vaults behind.** When the contract's code changes, the
  chains program puts the new code on its kept local chains at the next start, and the
  exchange and wallets drop vaults saved on the old contract (test coins only). Settle EVM
  vaults before updating. On the public test networks the exchange puts the new code up itself.
- **The cash side is custodial**, as on any exchange. One cash balance is shared by all coins. Dollars
  you move into a vault aren't: the exchange can't move them alone.
- **The browser wallet trusts the server's code.** Its keys are in the browser's storage in
  plain text unless you set a PIN (a short PIN can be guessed by someone who copies that storage),
  and it runs whatever wallet program the server sends when the page opens.
- **Swaps are two signed states, not one transaction.** They are only as safe as the two
  vaults they touch, and there is no hash-locked atomic swap. The buying side is signed first, so
  you never give up a coin before you hold the other. If your cash doesn't cover it, the sale goes first,
  so that an altered wallet can't take the coins and not pay.
- **The exchange stands in between two friends' orders** and carries what the price does until
  both wallets have signed. The same goes for an altered wallet that sits on a price it was
  offered. With **Test prices**, friends' trades set the coin's price, so two of them together can
  set it to anything: use **Real-world prices** on a server that others can reach (it's the default).
- **The one-program console is the simple version:** flat fees on Bitcoin and Litecoin, no fee
  bumping, no trading fee, and nothing is saved (restarting starts new chains). The separate programs do all four.
- **An older copy of a wallet needs the exchange to catch up.** It gets back its vaults, coins and
  cash, but not its History since then, and limit orders placed since are cancelled. A copy from the
  middle of a trade can sometimes only close that vault. If the exchange lies about what it missed,
  only a separate watchtower can tell (on Bitcoin and Litecoin). With a quantum-resistant vault, an exchange
  that lies then can get the wallet to use a one-time key twice, which weakens that key: settle such a
  vault instead of trading on if you had to go back to an old copy of the file.
- **While the wallet is closed, nobody signs your fills.** An order that matches waits for your wallet for a while and
  is then taken back. A regular buy is made once the wallet is open again.
- **A regular buy without a price limit takes the exchange's price**, whatever it is at that moment.
- **Solana is new**, and only in the separate programs and the browser wallet. Putting the program on a public network
  has worked on real private Solana chains; on devnet it's untried until an exchange there has test SOL.
