# Castlekeep

**An exchange that can't run off with your coins.** They stay in a vault that needs your signature, and
if the exchange disappears or turns hostile, you get them back on your own.

**[Try it in your browser](https://castlekeep.duckdns.org)**: no download, no email, and only play money.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="console/web/front-trade-dark.webp">
  <img alt="Castlekeep's Trade page: a price chart, an open Bitcoin vault, and buying and selling" src="console/web/front-trade-light.webp">
</picture>

> **Test networks only.** The coins have no value: they are on Bitcoin's signet, Sepolia and similar public
> test networks, or on private test chains on your own computer. Main networks are refused. This is a
> prototype, and nobody has audited it. Never use it with real coins.

**What you can do with it**

- Lock Bitcoin, Ethereum, Solana, Polygon, Base, BNB Chain or Avalanche test coins in a vault, trade against it, and get out again.
- Buy, sell and swap in one step, or place limit, stop and trailing orders in an order book with other people.
- [Try to rob a vault](https://castlekeep.duckdns.org/rob): you run a crooked exchange, somebody's practice bitcoin is inside, and the real programs run in your browser. One way in works if nobody is watching.
- Send coins to a friend by username, or ask for some with a link, on a page that works on a phone or with a browser extension.
- Read how it works, look for holes in the design, and [tell us what you find](https://github.com/ploouff/CastleKeep/issues).

## Why

When you deposit coins on a normal exchange, the exchange takes custody of them. If it
fails, is hacked or misuses customer funds, as FTX did in 2022, your coins can be lost or
frozen for years. Big institutions avoid this with "off-exchange settlement" through
third-party custodians, but nothing like that exists for ordinary users.

Castlekeep explores a version where the user is their own custodian, and Bitcoin's own
rules, not a company's promise, stop the exchange from taking the coins. Instead of depositing
BTC into an exchange's wallet, you lock it into a vault that needs **both your key and the
exchange's key** to move, and trade against that locked balance as normal. If the exchange stops
answering, you can always get your coins back alone after a wait of 144 blocks (about 24 hours).
On Ethereum and Solana a contract and a program do the same job.

## How it works

```
Vault output   (Taproot, no key-path spend)
  └─ <your key> CHECKSIGVERIFY <exchange key> CHECKSIG            both must sign

Exit output    (reached by an exit request both sides pre-sign when the vault opens)
  ├─ <your key> CHECKSIGVERIFY <exchange key> CHECKSIG            either side publishes a state both signed
  └─ 144 CHECKSEQUENCEVERIFY DROP <your key> CHECKSIGVERIFY <exchange key> CHECKSIG
                                                                  pay-back of deposits, pre-signed by both,
                                                                  so you can use it alone 144 blocks later
```

1. **Lock.** You move BTC into the 2-of-2 vault. You and the exchange both pre-sign an
   exit request, so you can always start the exit clock without the exchange.
2. **Trade.** Each order creates a new split of the vault. You sign that split *before* the
   order is sent, so a filled trade can't be undone.
3. **Settle.** When you're done, both sides sign and your share returns straight away.
4. **Exit.** If the exchange won't cooperate, you broadcast the exit request. The exchange
   has 144 blocks to publish your latest signed split. After that, you can claim alone.
   Claiming alone pays back what each side deposited (today, only you deposit, so you get
   the whole vault).

| What someone tries | What stops it |
| --- | --- |
| The exchange takes the coins | The vault script needs your signature |
| The exchange vanishes | Exit request, then claim alone after 144 blocks |
| You sell, the price rises, you try to exit with the coins | The exchange publishes the sale you already signed |
| Either side publishes an older split | The other side holds that split's revocation secret and takes the cheater's share |

## What's in this repository

**Which guide do you need?**

| You want to | Read |
| --- | --- |
| Try it on your own computer | [Quick start](#quick-start), then [`console/README.md`](console/README.md) |
| Put it on a server for friends, or update that server | [`SERVER.md`](SERVER.md) |
| Check that something works | [`TESTING.md`](TESTING.md) |
| Let a small program trade for you | [`BOTS.md`](BOTS.md) |
| Find your way in the code | [The file list](console/README.md#files): the first word of a file's name says what it belongs to |

**The folders and files:**

| Folder | What it is |
| --- | --- |
| [`console/`](console/) | A clickable web app for **Bitcoin, Litecoin, Ethereum, Polygon, Base, BNB Chain and Avalanche**. Lock, trade, settle, exit, move the chain forward and switch the exchange between honest, offline and malicious. **Start here.** |
| `Start Castlekeep.bat` | Windows: double-click to run the test chains, two exchanges, a watchtower and your wallet in one window (`go run . start`). |
| `Join a server.bat` | Windows: double-click to run your wallet against a friend's server. Asks for your name and the server's address the first time. |
| Browser wallet | `go run . web` serves a page where the wallet itself runs inside the browser (Go built for WebAssembly), so on a server friends only need a link. Someone new first sees a front page that says what Castlekeep is. See [SERVER.md](SERVER.md). |
| Browser extension | `go run . extension` packs the same browser wallet as an extension for Chrome, Edge or Brave, so its code is on your own computer instead of being sent by the server at every visit. Its toolbar button opens a small window: your money, charts, buy, sell, swap, send and receive. It also tells you when an order fills, a price alert goes off or somebody starts closing your vault while Castlekeep is closed (the browser has to be running). |
| [`console/contract/`](console/contract/) | `CastleVault.sol`, the Ethereum smart contract, and its versions for quantum-resistant and dollar vaults, and the Solana program. |
| [`prototype/`](prototype/) | The original Bitcoin command-line version that runs four scenarios and checks every result. |
| [`solana/`](solana/) | The Solana vault program and its tests, plus notes on other coins. |

Every accept or reject comes from a real test node (btcd, ltcd, or an Ethereum dev node
running the contract), not from the app's own logic.

## Chains

| Chain | Vault | Old-state attack |
| --- | --- | --- |
| Bitcoin | Taproot 2-of-2 script with a 144-block timelock, plus exchange coins added by a splice so you can buy new BTC. Settling and splices use one MuSig2 key (looks like a normal payment) | Two-way revocation secrets: whoever publishes an old state loses their share of it |
| Litecoin | The same Taproot scripts, 576-block timelock | Same revocation design as Bitcoin |
| Bitcoin, Litecoin: hidden keys | The same rules as older SegWit scripts (P2WSH), new keys for every output, so only hashes are on the chain until coins move (separate programs and browser wallet; tick "Hidden keys" when locking) | Same revocation design as Bitcoin |
| Ethereum | Smart contract where only a newer signed state can replace an older one, plus exchange-funded buying | **Closed** |
| Polygon, Base, BNB Chain, Avalanche | The same contract as Ethereum, each on its own local test chain, or on its public test network | **Closed** |
| Solana | A vault program with the Ethereum contract's rules (separate programs and browser wallet; a private test chain, or its public test network) | **Closed** |

All chains share **one test account**: the Home page of the console shows every coin
(wallet plus vault share), one cash balance and the total value. You can also
**swap** one coin for another in a single order: two vault states on two chains, one signed
after the other. If your cash on the exchange covers the coin you buy, that side goes first and the cash is set
aside meanwhile. If it doesn't, your sale goes first, because it pays for the rest. It is not one
transaction (and not a hash-locked "atomic swap"): if it stops between the two, your wallet finishes it
later, or you have the sale's money as cash. In the separate programs and the browser wallet you don't need a vault
of the coin you want: one button opens it, gets the exchange's coins into it, and then swaps.

Everything runs on local test chains by default. The separate programs can also run on
public test networks, where coins come from faucets and have no value: Bitcoin's signet,
Sepolia, Polygon Amoy, Base Sepolia, BNB Chain testnet, Avalanche Fuji and Solana devnet
(`go run . chains -network testnets`; see [`console/README.md`](console/README.md)). Main
networks with real coins are refused.

## Quick start

You need [Go](https://go.dev/dl/) 1.21 or newer, plus a test node for each chain you
want (see [`console/README.md`](console/README.md)). For Bitcoin:

```
go install github.com/btcsuite/btcd@v0.24.2
```

Then download this repository (**Code → Download ZIP** on GitHub), unzip it, and run:

```
cd console
go mod tidy
go run .
```

Your browser opens the console. See [`console/README.md`](console/README.md) for a full guide.

The console runs both sides in one program. To run the exchange and your wallet as separate
programs that never share keys (closer to the real thing), start them all in one window:

```
go run . start
```

On Windows you can also double-click **Start Castlekeep.bat** in the main folder.

To try the wallet that runs inside a browser page, start `go run . web` in a second window
while `go run . start` is running, and open `http://127.0.0.1:9500`. The first start builds
the browser version of the wallet, which takes a minute or two. On a server set up with
[SERVER.md](SERVER.md), friends just open the server's address and type a name.

## Prior art

Castlekeep is a modern take on Arwen-style non-custodial exchange settlement. Arwen ran
a similar design on KuCoin in 2019 before shutting down in 2020; see
[the Arwen paper](https://eprint.iacr.org/2020/024).

## Status and known limits

This is a proof of concept, not a product.

- **Bitcoin and Litecoin revocation depends on watching.** If either side publishes an
  *older* state, the other side's watchtower can take the cheater's share with that state's
  revocation secret, but only within 6 blocks (Bitcoin) or 24 blocks (Litecoin). If nobody is
  watching, the old state stands. The Ethereum version uses state numbers instead.
- **Spot trading only.** There's no leverage, because losses must never exceed what's locked.
- **Cash at the exchange is held by the exchange, as normal.** Coins in a vault aren't, and neither are
  the test dollars you move into a dollar vault (separate programs and browser wallet).
- **Network fees are simple.** The one-program console uses a flat fee. The separate programs
  ask the node for an estimate, else work one out from what's waiting in the node's mempool,
  else use 2 sat/vB, and charge a lock by its real size; a waiting transaction can be sped up
  (child pays for parent). The order book between users exists only in the separate programs.
- **The trading fee is in test dollars.** In the separate programs the exchange takes 0.5% when you buy, sell or swap at its
  price and 0.1% on orders in the order book, unless its operator picks something else (at most 2%). Your wallet shows the fee
  before a trade and doesn't sign one with a higher fee. What a buyer pays, and the fee, are rounded up to a whole cent, and what a
  seller gets is rounded down, so a trade can cost up to a cent more than the exact sum. The one-program console has no fee.
- **Paying by username trusts the server the first time.** The watchtower keeps each friend's addresses on a card their wallet signed.
  Your wallet refuses a card that isn't signed for that name, and remembers the friend's key from the first payment on. For the first
  payment only the check code helps: ask your friend to read you theirs. Whoever turns this on shows everyone signed in on the server their
  addresses, and what's on them. It's off until they do. The server sees whose name you look up.
- **Saved data is plain text unless you ask for a password.** The separate programs save keys
  and revocation secrets in `castlekeep-data`. With `-password` the exchange's and each
  wallet's file is encrypted (scrypt and AES-256-GCM). That keeps test keys out of plain sight
  on disk; it is not a substitute for a real wallet's key storage.
- **Quantum-resistant vaults cover only the vault.** On the EVM chains you can tick
  "Quantum-resistant vault": the contract then checks hash-based one-time signatures
  (an XMSS-like scheme we wrote ourselves, not a certified implementation) instead of ECDSA
  for trades, settling and the exit request. Your wallet address, gas and the payouts after a
  vault closes still use ordinary Ethereum keys, and settling or exiting costs about 4 to 5
  times the gas. Bitcoin and Litecoin have no quantum-resistant signatures to use instead.
- **Hidden-key vaults hide keys; they don't replace them.** On Bitcoin and Litecoin you can
  tick "Hidden keys": the vault's scripts are the older SegWit kind, so the chain shows only
  their hashes until coins move, and every output gets new keys. A key still shows while a
  transaction spending its output waits for a block, the exchange knows your vault's public
  keys, and someone who had a side's key-chain records and broke one of its keys could work out
  the rest of that side's keys for that vault. There's no combined MuSig2 key, so settling
  costs a little more. The separate wallet now uses a new SegWit address for every coin it
  receives or gets back as change; coins at its first (Taproot) address still spend.
- **The browser wallet keeps its keys in the browser's storage, in plain text unless you set a PIN**, and trusts
  the server to send the real wallet program every time the page opens. The browser extension
  (`go run . extension`) doesn't: its code only changes when you change it, though it has to come from
  somewhere you trust once. Clearing the browser's data, or removing the extension, loses the wallet
  unless you downloaded a backup or use an account.
- **An account is only as strong as its password.** With an account (a username and a
  password, no email) the server keeps a copy of the wallet locked with a key made from the
  password, and a check value to sign in with. Anyone who copies the server's data can try
  passwords on their own computer with no limit on tries, so a short or common password gives
  away the wallet's keys. A forgotten password can be replaced only with the recovery code
  shown at sign-up; the server can't reset it. One device at a time: signing in somewhere
  else stops the other page.

## Roadmap

Next:

- Lightning-channel version for near-instant deposits and withdrawals

<details>
<summary><b>Built so far (58 things)</b></summary>

- Litecoin and Ethereum support
- Old-state protection on Ethereum
- Buy new coins with exchange-locked capacity (Ethereum)
- Buy new coins in one step: the wallet locks, asks for the coins and buys by itself
- Revocation penalties on Bitcoin and Litecoin (test chains)
- One test account across all chains, and coin-to-coin swaps
- Two-way revocation and exchange-funded buying on Bitcoin and Litecoin
- Separate exchange and wallet programs
- Order book between several users (separate programs)
- Encrypted backup on the server for browser wallets: locked with a password the server never sees, restored on any device with the wallet's name and password
- A market maker: the exchange keeps its own buy and sell orders on every book, so there is always someone to trade with, and prices move a little by themselves
- Proof of reserves: an hourly snapshot of what the exchange owes everyone, a public page, a digest recorded on Sepolia, and a check in every wallet that it is counted correctly
- Price charts for every coin (1-minute to 1-month candles and an all-time view, with your own trades marked) and real-world prices from Coinbase or Kraken as a reference (the coins stay test-only), with prices down to a millionth of a dollar
- Price alerts (kept in the wallet, so they follow an account) and stop orders: stop-loss, take-profit, buy-the-dip and buy-stop orders that wait outside the book until the price reaches your level
- A History panel: every trade and deposit, a trading result per coin, a chart of the account's value, and a CSV download (kept in the wallet's own file)
- Daily copies of the exchange's and watchtower's files (the newest 14 kept)
- Accounts for the browser wallet: a username and password (no email) to open the same wallet on any device, a recovery code for a forgotten password, one device at a time
- Trailing stops (the trigger follows the price at a distance you pick) and linked orders (one cancels the other, e.g. a stop-loss with a take-profit)
- Messages when an order fills, partly fills, starts or is cancelled, on the page and as a browser notification
- A phone layout: one column, trading near the top, a bar at the bottom to jump between parts, bigger buttons
- A markets list with each coin's 24-hour change, high, low and a small chart; a depth chart under the price chart
- Orders that expire (after an hour, a day, a week or at a time you pick), "fill now or cancel the rest", and editing an open order
- A light/dark button, and a "What's new" box after an update
- All your orders on every coin in one list, favourite coins and sorting in the markets list, and a "Reload" bar when the server or program has been updated
- Sending coins out of the wallet (with the fee shown first), and two-step sign-in for accounts with an authenticator app
- Separate pages instead of one long one: Home, Trade (with a small vault card), Wallet, History and Account, with a menu at the top (at the bottom on a phone)
- Trades that happen completely or not at all: if an answer gets lost or a program stops half way, the wallet and the exchange finish the trade (or drop it) by themselves
- Indicators on the price chart: moving averages, Bollinger bands and RSI, each with a line saying what it shows
- For the server's operator: one command to update (`update.sh`), server health and activity on the admin page, and the accounts on the watchtower's page (unlock, delete), both split into pages with a menu
- Several exchanges with one wallet: it compares their prices (fees included), can pick the best by itself, and carries on with the others when one stops answering; one command adds another to a server (`add-exchange.sh`)
- Dollars in a vault: a test dollar on the test networks of Ethereum, Base and Solana with its own vault contract, to buy and sell coins with, to pay for limit orders and to send to someone else, which the exchange can't move alone
- A PIN lock for the browser wallet, deleting an account, and messages from the operator to every wallet
- Paying a friend by username: signed address cards on the watchtower, and a wallet that notices when a name leads to another wallet
- Two looks: short and tidy with Test tools off, everything explained with it on
- Save the exchange, wallets and test chains between runs
- The Solana vault program, tested on a private Solana chain
- Solana in the wallet, the exchange and the watchtower
- Solana's public test network, devnet (the exchange puts the program there itself; tried on private Solana chains, new on devnet)
- Polygon, Base, BNB Chain and Avalanche (the Ethereum contract on local test chains)
- Public EVM test networks: Sepolia, Amoy, Base Sepolia, BNB Chain testnet, Fuji (separate programs; the exchange deploys the contract)
- Run on signet, Bitcoin's public test network (separate programs, Bitcoin only)
- MuSig2 key-path settlements and splices on Bitcoin and Litecoin (new vaults; cheaper and more private)
- Fee bumping (child pays for parent, anchor outputs on the exit request; separate programs)
- A separate watchtower program that protects you while your wallet is closed (no keys to your coins)
- A page a newcomer can follow: a five-step first try, plain-language word list, and test-only buttons behind a "Test tools" switch
- Shared mode for a server friends can use (signed requests, an operator token, a gateway to the Bitcoin node, limits on requests, accounts, vaults and orders) and a step-by-step guide: [SERVER.md](SERVER.md)
- One command for the separate programs (`go run . start`), one address for a friend's server (`-server`), and a tidier page: one-row account bar, lock box in the vault, a message after every action
- A wallet that runs in the browser, so friends of a server only need a link (`go run . web`), with a front page for new visitors
- The same wallet as a browser extension, so the server can't change its code (`go run . extension`), with a small window behind its toolbar button, and pop-up alerts for orders and prices also while it's closed
- Payment links and QR codes: ask a friend for an amount, and see who paid you and what for (browser wallet)
- Room for a crowd: an open page asks for everything at once, and pages refresh less often when many are open (tried with 1,000 made-up people at once)
- The vault contracts hammered: millions of random moves at the Ethereum and Solana contracts, checked against the rules written down a second time
- The Bitcoin vault hammered the same way: random payments and whole games with a crooked side, on a practice chain with Bitcoin's own checks
- Several watchtowers for one wallet, a friend's for example, and a browser extension that keeps watch while the wallet is closed
- Buying regularly: a fixed amount every day, week or month, with a price limit
- A guide and an example for trading bots: [BOTS.md](BOTS.md)
- A trading fee the operator sets, shown on its own line before every trade and checked by the wallet (test dollars)
- First coins: a wallet with only cash can buy; the exchange sends the little it needs to open a vault and takes the price out of the cash
- Starter coins: the server can give each new wallet a little test coin, so friends don't need a faucet (off until the operator turns it on)
- Quantum-resistant vaults on the EVM chains: hash-based one-time keys checked by a second contract (separate programs and browser wallet; our own build)
- Hidden-key vaults on Bitcoin and Litecoin: older SegWit scripts with new keys for every step, and a new wallet address for every use, so keys stay off the chain until coins move (separate programs and browser wallet)
- Fee estimation (the node's estimate, else from what's waiting in its mempool; locks pay for their real size)

</details>

## Feedback

If you can see an attack or a flaw in the design, please open an issue. That's the most
useful thing anyone can contribute right now.
