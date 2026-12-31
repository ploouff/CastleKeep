# Running Castlekeep on a server, so friends can try it

**Test networks only** (Bitcoin signet, the public EVM test networks and Solana devnet). The coins have no
value. The code has not been audited: don't put anything of value near it.

This puts the chains program, the exchange, the watchtower and the wallet's web page on a
small rented server. Your friends open your server's address in their browser and type a
name: their **wallet** runs inside that page, and its keys are made and kept in their
browser, never sent to the server. (Or they run the wallet program on their own computer
instead, step 8.) Everything they send the exchange is signed by their wallet.

```
 friend's browser                   your server (Caddy in front, HTTPS)
 ┌────────────────┐   https   ┌──────────────────────────────────────────────┐
 │ wallet page,   │ ────────▶ │ /         → web (the page)    127.0.0.1:9500 │
 │ keys kept in   │ ────────▶ │ /exchange → exchange          127.0.0.1:9200 │
 │ the browser    │ ────────▶ │ /chains   → chains + gateway  127.0.0.1:9100 │
 │                │ ────────▶ │ /tower    → watchtower        127.0.0.1:9400 │
 └────────────────┘           │ signet node; public EVM and Solana networks  │
                              └──────────────────────────────────────────────┘
```

## Contents

- **Setting one up for the first time:** [What you need](#what-you-need), then steps
  [1. Log in to the server](#1-log-in-to-the-server), [2. Install the tools](#2-install-the-tools), [3. Get Castlekeep and the Bitcoin node](#3-get-castlekeep-and-the-bitcoin-node),
  [4. Run the four programs as services](#4-run-the-four-programs-as-services), [5. HTTPS in front (Caddy)](#5-https-in-front-caddy), [6. Your admin page](#6-your-admin-page),
  [7. Give the exchange and watchtower test coins](#7-give-the-exchange-and-watchtower-test-coins), [8. What your friends do](#8-what-your-friends-do)
- **Already running:** [Updating](#updating), [Going back to the version before](#going-back-to-the-version-before), [Daily copies and putting one back](#daily-copies-of-the-exchanges-and-watchtowers-files), [A second exchange](#a-second-exchange-on-the-same-server-optional)
- **Keeping strangers out:** [Log in with a key](#log-in-with-a-key-instead-of-a-password), [the server's own updates and a newer Go](#the-servers-own-updates-and-a-newer-go),
  [when something looks wrong](#when-something-looks-wrong-messages-and-the-refused-list), [a leaked admin link](#if-an-admin-link-got-out)
- **Good to know:** [What shared mode does, and what it doesn't](#what-shared-mode-does-and-what-it-doesnt)

## What you need

- **A small rented server** (a "VPS") running **Ubuntu 24.04**: 2 GB of memory and 40 GB of
  disk or more (the signet chain is a few GB). Many companies rent these, usually for about
  $5 to $10 a month. You'll get an IP address and a password or a key to log in.
- **A web address for it**, so HTTPS works: either a domain you own (about $10 a year), or
  a free name from a dynamic-DNS service. Point it at the server's IP address (an "A
  record"). Below, `castlekeep.example.com` stands for your address.
- **About an hour**, plus a few hours for the signet download the first time.

## 1. Log in to the server

In Command Prompt on your PC (Windows has `ssh` built in):

```
ssh root@YOUR.SERVER.IP
```

Everything until step 8 is typed on the server.

## 2. Install the tools

```
apt update
apt install -y git golang-go caddy
```

If `apt` can't find `caddy`, follow the install steps for Debian/Ubuntu on caddyserver.com,
then carry on.

Make a separate user for Castlekeep (it doesn't need to run as root):

```
adduser --disabled-password --gecos "" castlekeep
```

## 3. Get Castlekeep and the Bitcoin node

```
su - castlekeep
git clone https://github.com/ploouff/CastleKeep.git
cd CastleKeep/console
go install github.com/btcsuite/btcd@v0.24.2
go build -o castlekeep .
exit
```

(`btcd` ends up in `/home/castlekeep/go/bin`, where Castlekeep looks for it. Litecoin isn't
used on the public test networks, so there's no `ltcd`.)

## 4. Run the four programs as services

Services start by themselves when the server starts, and restart if they stop. Create four
files. The quickest way is to paste each block below into the terminal: `cat` writes
everything up to the line `EOF` into the file.

```
cat > /etc/systemd/system/castlekeep-chains.service <<'EOF'
[Unit]
Description=Castlekeep test chains (shared)
After=network-online.target
Wants=network-online.target

[Service]
User=castlekeep
WorkingDirectory=/home/castlekeep/CastleKeep/console
ExecStart=/home/castlekeep/CastleKeep/console/castlekeep chains -network testnets -exit-window 1h -shared
Restart=on-failure

[Install]
WantedBy=multi-user.target
EOF
```

```
cat > /etc/systemd/system/castlekeep-exchange.service <<'EOF'
[Unit]
Description=Castlekeep exchange (shared)
After=castlekeep-chains.service

[Service]
User=castlekeep
WorkingDirectory=/home/castlekeep/CastleKeep/console
ExecStart=/home/castlekeep/CastleKeep/console/castlekeep exchange -shared -no-browser
Restart=on-failure

[Install]
WantedBy=multi-user.target
EOF
```

```
cat > /etc/systemd/system/castlekeep-watchtower.service <<'EOF'
[Unit]
Description=Castlekeep watchtower (shared)
After=castlekeep-chains.service

[Service]
User=castlekeep
WorkingDirectory=/home/castlekeep/CastleKeep/console
ExecStart=/home/castlekeep/CastleKeep/console/castlekeep watchtower -shared -no-browser
Restart=on-failure

[Install]
WantedBy=multi-user.target
EOF
```

```
cat > /etc/systemd/system/castlekeep-web.service <<'EOF'
[Unit]
Description=Castlekeep wallet page (shared)
After=network-online.target

[Service]
User=castlekeep
WorkingDirectory=/home/castlekeep/CastleKeep/console
ExecStart=/home/castlekeep/CastleKeep/console/castlekeep web -shared
Restart=on-failure

[Install]
WantedBy=multi-user.target
EOF
```

Start them:

```
systemctl daemon-reload
systemctl enable --now castlekeep-chains castlekeep-exchange castlekeep-watchtower castlekeep-web
```

The web program builds the wallet for the browser when it starts (a minute or two the first
time, and after each update); until then the page says so and reloads by itself. The
exchange and watchtower wait until the chains are ready. Watch the signet download with
`journalctl -u castlekeep-chains -f` (Ctrl+C stops watching, not the program).

`-exit-window 1h` makes the exit window on the EVM networks one hour, so your friends can try
an exit in an afternoon. Leave it out for the full 24 hours. On signet the window is always
144 blocks (about a day).

The exchange takes at most 1,000 accounts and the watchtower at most 1,000 wallets (see
"Limits" below). For another number, add `-max-accounts 200` to the exchange's `ExecStart`
line and `-max-wallets 200` to the watchtower's.

## 5. HTTPS in front (Caddy)

The four programs only listen on the server itself. Caddy answers on the internet with
HTTPS (it gets the certificate by itself) and passes requests on. Replace the file
`/etc/caddy/Caddyfile` (use your own address in the first line):

```
cat > /etc/caddy/Caddyfile <<'EOF'
castlekeep.example.com {
	redir /exchange /exchange/
	handle_path /exchange/* {
		reverse_proxy 127.0.0.1:9200
	}
	redir /tower /tower/
	handle_path /tower/* {
		reverse_proxy 127.0.0.1:9400
	}
	handle_path /chains/* {
		reverse_proxy 127.0.0.1:9100
	}
	handle {
		reverse_proxy 127.0.0.1:9500
	}
}
EOF
systemctl reload caddy
```

Open `https://castlekeep.example.com` in a browser: it should ask for a wallet's name (or
say the wallet is still being prepared, the first few minutes).

Optional, a firewall that only lets in SSH and the web:

```
ufw allow OpenSSH
ufw allow 80
ufw allow 443
ufw enable
```

## 6. Your admin page

The exchange prints the admin page's address with a secret token when it starts:

```
journalctl -u castlekeep-exchange | grep token
```

If there are several lines, the last one counts: each new link replaces the one before it.

Open it as `https://castlekeep.example.com/exchange/?token=...` (the part after `?token=`
from that line). Keep the token to yourself: with it, anyone can switch the exchange to
offline or malicious and change prices. The watchtower's page works the same way
(`journalctl -u castlekeep-watchtower | grep token`, then `/tower/?token=...`).

Both have a menu: the admin page has **Overview**, **Funds**, **Prices**, **Vaults** and
**Orders**, the watchtower's page **Overview**, **Accounts** and **Wallets**. (A bookmark with
the token still works, and can point at one page: `/exchange/?token=...#/funds`.)

**Server health** on the admin page's **Overview** lists anything that looks wrong in red: the
disk nearly full, memory low, a node not answering, a public network with no new block for a
while (an hour on signet, 15 minutes on the EVM test networks), no daily copy for two days,
or real-world prices not coming. A red dot in the menu and a line under it say so on the other
pages too. Below the list: how long the exchange has run, its version, disk
and memory free, and each network's newest block. **Activity** shows how many wallets used
the exchange in the last 7 days, the trades per day and how much was traded. The
watchtower's **Accounts** page lists them (username, last copy, which device is signed in):
**Unlock** one that's waiting after too many wrong passwords, or **Delete** one for good.
The **Two-step** column says which accounts use two-step sign-in; **Turn off** there is for a
friend who lost both their phone and their recovery code (make sure it's really them).

**Who runs this server.** The site has a **Privacy** page and **Terms** (links at the bottom of the front page, under **New account**, and in the
settings). They speak for you, so read them once: `https://castlekeep.example.com/privacy` and `/terms`. On the **Overview**, in the
**Announcement** box, type a name and a way to reach you, and press **Save**: both pages then show it to everyone. Until you do, they say that
nobody left an address. An address made just for this is enough. The pages are plain descriptions of what the programs do, not legal advice. If
you change the programs to keep more about people, change `console/web/privacy.html` too.

**Prices.** The exchange starts with real-world prices: every 10 seconds it asks Coinbase
(Kraken if Coinbase doesn't answer) for each coin's price in US dollars, and its market maker
quotes around it. Only the exchange program contacts those sites, with no account or key and
nothing about your friends; their wallets never do. The coins and cash on the server stay
test-only and worth nothing. To set prices by hand instead, press **Test prices** in the admin
page's **Prices**. The price charts are kept in `candles.json` next to the exchange's
file.

## 7. Give the exchange and watchtower test coins

The exchange needs coins on each network: to put the contract on the EVM networks, and to
lock coins into vaults when someone buys. Its addresses are in its log:

```
journalctl -u castlekeep-exchange | grep -E "address|wallet at"
```

Send faucet coins to each one (search for "signet faucet", "Sepolia faucet", "Amoy faucet"
and so on). Within half a minute of the coins arriving on an EVM network, the exchange
puts the contract there. The watchtower needs only a little (0.01 is plenty) at its fee
address on each EVM network, to pay gas if it ever has to step in:
`journalctl -u castlekeep-watchtower | grep fee`.

**Solana** (devnet) takes a little more: the exchange's address needs about 0.19 test SOL before it can put its
program there, about 0.27 more for its dollar program, plus the SOL it sells. 1 or 2 SOL is a good start. Free test SOL comes from
**faucet.solana.com** (pick devnet; it may ask you to sign in with GitHub). The address is on the admin
page, under **Funds**. The watchtower's Solana address needs about 0.01. A second exchange uses the same programs, so it only needs
SOL to sell.

**Starter coins (optional).** So friends don't have to hunt for a faucet, the exchange can
give each new wallet a little of its own test coins, once on each network. It's off until
you turn it on: on your admin page, under **Funds**, in the **Starter coins** box, type an amount for a
network (for example 0.001 on signet) and press **Save**. 0 turns it off again. Friends then
see a **Get starter coins** button. Limits: once per wallet on each network, at most 3
wallets from one internet connection a day (counted from the exchange's last start), and the number of wallets a day you set in the
same box (10 to begin with). The coins come out of the exchange's wallet, which also pays
when people buy coins, so keep enough in it for both.

**First coins** need nothing from you: when somebody without any of a coin buys it, the exchange sends the little they need to
open a vault and takes the price, with the network's fee, out of their cash. At most 5 times a day for each wallet and network.
These coins come out of the exchange's wallet too.

**The trading fee** is on by itself after an update: 0.5% when friends buy, sell or swap, and 0.1% on limit orders, all in test
dollars. Change it on your admin page: **Prices**, then **Trading fees**. 0 means none, and 2% is the most. Friends see it on its own
line before each trade. Somebody who had the page open during the update has to reload it before the next trade. Each exchange has its own
fees, so a second one can be cheaper.

**Proof of reserves** is on by itself after an update. Once an hour, if anything changed, the
exchange writes down what it owes every wallet and records a digest of it in a transaction
from its Sepolia address to itself, so that address pays a small fee each time (it skips the
record, and says so, while the address holds less than 0.001 ETH). Anyone can see the totals at
`https://castlekeep.example.com/exchange/reserves`, and each friend's wallet checks that it is
counted (on the **Account** page, under **Proof of reserves**). The **Proof of
reserves** box on the admin page, under **Funds**, turns it off, picks the chain the record goes on (or none), and takes a
snapshot now.

## 8. What your friends do

**In their browser (nothing to install):** send them your server's address,
`https://castlekeep.example.com`. The start screen offers **Sign in**, **New account** and
**No account**. With **New account** they pick a username and a password (no email); with
**No account** they type a name for a wallet kept only in that browser and press **Start**.
The wallet loads into the page (a few MB the first time), and the **Start here** box walks
them through it: get coins (starter coins if you turned them on, or from a faucet), lock,
trade, settle. The page works on a phone too.

- **Accounts**: the watchtower keeps the friend's wallet locked with a key made from their
  password, gets a new copy after every change, and lets them **Sign in** on any device with
  the username and password (one device at a time: signing in elsewhere stops the other
  page). At sign-up the page shows a **recovery code** once; with it, **Forgot your
  password?** sets a new password. Nobody can reset a password without that code, you
  included. Five wrong passwords in a row make the account wait (1 minute, then 2, 4…).
  Friends can turn on **two-step sign-in** on the **Account** page: signing in then also needs a
  6-digit code from an authenticator app on their phone (wrong codes count like wrong
  passwords; the recovery code still works without the phone, and turns it off). The
  watchtower keeps the app's key to check codes, so this stops someone who learns a password
  from signing in, not someone who copies the server's files.
  Accounts live in `watchtower.json` with the backups: whoever copies that file can try
  passwords offline, so the same advice applies (a long password, and keep the server's
  files to yourself). New accounts count against the watchtower's limits like new backups.
  A wallet made before accounts existed keeps opening by itself as a "No account" wallet.
  **Sign out**, in the settings (the gear in the top corner), leaves it (it stays in that browser, under **No
  account**) so they can sign in to an account; **Make this wallet an account** on the
  **Account** page turns that same wallet into an account.
- **Paying each other by username**: a friend with an account can turn on **Payments by username** on the **Account** page. Others with
  an account on your server then send to that name instead of an address. The watchtower keeps the addresses (signed by the
  friend's wallet), and everyone signed in can look them up, one name at a time.
- The name is only a label: two friends can both be "sam". Each wallet has its own keys.
- The keys are kept in that browser on that computer. Next time the page opens the same
  wallet by itself. Clearing the browser's data, or another browser or computer, gives a
  different, empty wallet, so the page has a **Download a backup** button (under **Kept in
  this browser**) and the start screen has **Load a backup**. Anyone with the backup file
  can use that wallet.
- Or **Backup on the server** (also under **Kept in this browser**): your watchtower keeps a
  copy locked with a password the friend chooses (at least 12 characters; the server never
  sees it) and gets a new copy after every change. On another device: **Restore from the
  server** on the start screen, with the wallet's name and that password. The copies are in
  `watchtower.json`; whoever has that file can try passwords offline, so tell friends to use a
  long one (four random words), and keep the server's files to yourself.
- One wallet runs in one tab at a time; a second tab with the same wallet says so.
- Orders are signed while the page is open. Your server's watchtower keeps protecting the
  vault while it's closed.

**Or as a browser extension** (Chrome, Edge or Brave on a computer): the same wallet, but its code
is on the friend's computer, so your server can't change what runs. Send them
`https://castlekeep.example.com/extension`: it has the download and the steps. They type your
server's address once and the browser asks whether the extension may talk to it. An account signs in there as
anywhere else. The extension doesn't update by itself: after you update the server it says so, and they
get the new one from the same page and unpack it over the old folder, then press the round arrow on the extension's card
(removing the extension first would remove its wallets). Its button in the toolbar opens a small window with
their money, charts, buy, sell, swap, send and receive. While Castlekeep is closed (and the browser is running) it asks
your server for prices once a minute, only for someone with a price alert, and tells them when it's reached or an
order fills. The page shows the download's fingerprint; it's also in
`journalctl -u castlekeep-web`. Anyone can check it by building the extension from the source
with the same version of Go (`go run . extension` in `console`), which gives the same file byte for byte.

**Or on their own computer** (the wallet program, closer to the real thing; see "What shared mode does, and
what it doesn't" below):

1. Install **Go** (go.dev/dl) and **Git** (git-scm.com). On Windows, the default options
   of both installers are fine.
2. In Command Prompt:
   ```
   git clone https://github.com/ploouff/CastleKeep.git
   cd CastleKeep\console
   go run . wallet -name bob -server https://castlekeep.example.com
   ```
   (Each friend uses their own name instead of `bob`.) Or, without typing commands: download
   the repository (**Code → Download ZIP** on GitHub), unzip it and double-click **Join a
   server.bat**. It asks for their name and your server's address the first time, and after
   that starts the same wallet with one double-click.
3. Their wallet page opens at `http://127.0.0.1:9300`, on their own computer. The
   **Start here** box walks them through it: copy an address, get faucet coins, lock, trade,
   settle. They don't need to download the signet chain: their wallet reads it through your
   server's gateway.

The wallet remembers the server, so next time they only need `go run . wallet -name bob`
(in the `CastleKeep\console` folder). It finds the chains, the exchange and the watchtower on
that address by itself (at `/chains`, `/exchange` and `/tower`).

## Updating

Log in to the server (step 1) and type:

```
sh /home/castlekeep/CastleKeep/update.sh
```

It gets the newest version from GitHub, lists what's new, builds it, restarts the four
programs and waits until the wallet page is back (a few minutes in all), then says `Done`.
If the download or the build fails, it says why and the programs keep running the version
they had. `-again` at the end builds and restarts even when there's nothing new.

### Going back to the version before

If a new version turns out to be bad, this puts the one from before it back, and restarts it (about two minutes):

```
sh /home/castlekeep/CastleKeep/update.sh -back
```

It works once per update, and only for updates made with this version of the script or a newer one. The exchange's and the
watchtower's files stay as they are: nothing is lost, but settings that only the newer version knows are forgotten. The next
`update.sh` goes to the newest version on GitHub again.

The first time, the script isn't on the server yet: do the update by hand once (below), and
the script comes with it. By hand, the same steps are:

```
su - castlekeep
cd CastleKeep && git pull && cd console && go build -o castlekeep .
exit
systemctl restart castlekeep-chains castlekeep-exchange castlekeep-watchtower castlekeep-web
```

Everything is kept between restarts (in `/home/castlekeep/castlekeep-data`; the exchange's and
watchtower's files are in its `testnets` folder, since the server runs the public test
networks). The web program builds the browser wallet again after an update (a minute or
two, in `castlekeep-data/web`); friends' wallets stay in their browsers.

**The update that added real-world prices and charts** also changes how prices are stored
(millionths of a dollar instead of whole dollars). On its first start the exchange converts
its saved file by itself, switches to real-world prices, cancels any friend's open order more
than 5% away from the first real price (the order says why on the friend's page), and fills
in the charts' history from Coinbase (about 100 requests, four a second at most). Friends
using the browser wallet get the new version when they reload the page. A wallet run with
`go run . wallet` from an older copy is refused when it places an order or swaps, with a
message to update (`git pull`).

**The update that added the History panel, stop orders and daily copies** needs nothing done
by hand. Each wallet keeps its own history from now on (earlier trades it had marked on the
chart are carried over). Stop orders only work once the exchange is updated: a newer wallet
won't send one to an older exchange (it says so and places nothing).

**The update that added markets, orders that expire, editing orders and `update.sh`** is the
first one done by hand (above); after it, `update.sh` is there. Nothing else needs doing:
friends' price alerts move from their browser into their wallet the first time the page
opens, and friends who had the page open before see a "What's new" box once. The admin page
gets **Server health** and **Activity** at the top (counted from the update on), and the
watchtower's page an **Accounts** list.

**The update that added All your orders and favourites** also adds the "Castlekeep was
updated" bar: from then on, pages your friends have open notice each later update by
themselves (within five minutes, or when they switch back to the tab) and offer **Reload now**.
Pages opened before this update don't have it yet, so this one time they need reloading by hand.

**The update that made trades finish by themselves** (and added chart indicators and pages on
the admin and watchtower pages) needs nothing done by hand, and everything saved carries over.
Friends using the browser wallet get it with **Reload now**. A wallet run with
`go run . wallet` from an older copy can still exit and settle, but is refused, with a message to
update (`git pull`), when it asks the exchange to lock coins, or buys an EVM coin in a swap or on
the order book.

**The update that added several exchanges** needs nothing done by hand, and everything saved
carries over: your exchange is called North from now on. A second one is
[optional](#a-second-exchange-on-the-same-server-optional). It also has the fixes from a long bug
hunt ([TESTING.md, AY](TESTING.md#ay-the-bug-hunt-separate-programs)). Some of them keep a stranger
from stopping the watchtower or taking coins from the exchange, so don't put this update off.

**The update that added dollars in a vault** (with the PIN lock, messages to every wallet and the
clean look) needs nothing done by hand, and everything saved carries over. On its first start the
exchange puts one more contract on Sepolia, for the dollars, and makes itself test dollars. That takes
a little Sepolia ETH from its address: if there isn't enough, **Funds** on the admin page says so, everything else
works as before, and it tries again by itself once more arrives. Until it's done, friends don't see the
**Dollars** tab. A friend needs a little Sepolia ETH in their own wallet to open a dollar vault, for the gas.
A second exchange now takes [one command](#a-second-exchange-on-the-same-server-optional).

**The update that closed the holes from the attack review** (with the browser extension, limit
orders paid from the dollar vault, and room for many more friends at once) shouldn't be put off: until
it's in, someone who knows how could cheat a friend or the exchange out of test coins, or slow the
programs down ([TESTING.md, BE](TESTING.md#be-the-attack-review-separate-programs)). Everything saved carries over. What's different
afterwards:

- The exchange puts new versions of its two contracts on each EVM test network by itself. That takes a
  little test coin on each: **Funds** on the admin page says where there isn't enough, and it tries again
  once more arrives. Vaults on the old contracts keep working until they're closed; new ones go on the new contracts.
- While it runs, the exchange writes what changed into a second file beside its own,
  `exchange.json.changes` (the watchtower: `watchtower.json.changes`). The two belong together. When the program is
  stopped the usual way (`systemctl stop`), it puts everything back into the one file, so stop it before you
  copy, move or replace that file. An older version of the program refuses the pair, so stop this
  version properly before going back to an older one.
- A friend's wallet that's older than the exchange is asked to update when it swaps. The browser wallet
  gets the new version with **Reload now**.

**The update that added Solana** turns it on by itself: nothing to change on the server. Friends see it once they
reload the page. Until the exchange's Solana address has test SOL (step 7), they can receive and send SOL but not lock or trade
it. Friends with the browser extension download it again to get this update's fixes. To leave Solana out, add
`-coins btc,eth,pol,base,bnb,avax` to the chains program's line in `castlekeep-chains.service` (step 4), then
`systemctl daemon-reload && systemctl restart castlekeep-chains`.

**The update that added swapping in one step, pop-up alerts and the front page** needs nothing done by hand. Someone who
opens your server's address for the first time now sees what Castlekeep is before the sign-in box; friends with a wallet in
that browser go straight in, as before. Friends with the browser extension download it again for the **Swap** button in its
small window and for the alerts.

**The update that added dollars on Base and Solana** (with paying friends by username and a page that opens faster) needs nothing done by
hand, and everything saved carries over. On its first start the exchange puts its dollar contract on Base Sepolia, which takes a little
Base Sepolia ETH, and its dollar program on devnet, which takes about 0.27 test SOL. Where there isn't enough, **Funds** on the admin page
says so, everything else works as before, and it tries again by itself once more arrives. Two things are different afterwards:

- What a buyer pays, and the fee, are rounded up to a whole cent, and what a seller gets is rounded down. Before, a trade worth less than a
  cent cost nothing, and enough of them would have emptied the exchange a crumb at a time.
- Somebody who had the page open during the update has to reload it before the next trade. Friends with the browser extension download it again.

**The update with payment links and room for a crowd** needs nothing done by hand, and everything saved carries over. The exchange and the
watchtower take 1,000 accounts and wallets now instead of 100, unless your service files say another number. Friends who had the page open
reload it when it says so; those with the browser extension download it again. Older wallets keep working: they ask for each thing
separately, as before.

**The update with regular buys, more watchtowers and the second attack review** needs nothing done by hand, and everything saved carries
over, but don't put it off: until it's in, someone who knows how could take test coins from the exchange with a swap, and an exchange could
cheat a friend in a few ways ([TESTING.md, BW](TESTING.md#bw-the-second-attack-review-separate-programs)). Friends reload the page when it
says so. Those with the browser extension download it again: the holes on the wallet's side are only closed in the new one, and it keeps
watch over their vaults while it's closed. What's different afterwards: when the real-world prices haven't come in for five minutes, the
exchange doesn't trade at its own price until they're back. Friends' limit orders go on meanwhile.

**The update after going through the launch checklists** ([TESTING.md, BX](TESTING.md#bx-the-launch-checklists)) needs nothing done by hand,
and everything saved carries over. New on both operator pages: **Refused lately**, **Messages to you** and **This page's link**, all on
**Overview**. Do these yourself once, in this order: [log in with a key](#log-in-with-a-key-instead-of-a-password),
[the server's own updates and a newer Go](#the-servers-own-updates-and-a-newer-go), and
[messages to your phone](#when-something-looks-wrong-messages-and-the-refused-list).

**The update with the privacy page, the terms and the rearranged code** ([TESTING.md, BY](TESTING.md#by-privacy-terms-licences-and-pages-everyone-can-use)
and [BZ](TESTING.md#bz-how-the-code-is-arranged)) carries over everything saved, and older wallets and extensions keep working. Do two things
afterwards. Read `/privacy` and `/terms` on your site: they speak for you. Then open your admin page, **Overview**, and
type who runs the server and how people can reach you, under **Who runs this server**. Everyone can read what you put there.

## Daily copies of the exchange's and watchtower's files

Once a day the exchange and the watchtower each copy their saved file into a `backups` folder
beside it, named after the day, and keep the newest 14:

```
/home/castlekeep/castlekeep-data/testnets/backups/exchange-2026-12-08.json
/home/castlekeep/castlekeep-data/testnets/backups/watchtower-2026-12-08.json
```

The **Overview** of the admin page (and of the watchtower's page) shows the newest copy. A file
with a password stays protected in its copy. The copies are on the same disk as the files, so
they help when a file is damaged or changed by mistake, not when the server itself is lost.
To keep copies somewhere else, run this now and then **on your PC** in Command Prompt (it
copies the whole folder into the folder you're in):

```
scp -r root@YOUR.SERVER.IP:/home/castlekeep/castlekeep-data/testnets/backups castlekeep-backups
```

To go back to a copy (here the exchange's from 8 December), on the server:

```
systemctl stop castlekeep-exchange
cd /home/castlekeep/castlekeep-data/testnets
cp exchange.json exchange-before-restore.json
cp backups/exchange-2026-12-08.json exchange.json
chown castlekeep:castlekeep exchange.json
systemctl start castlekeep-exchange
```

The same with `watchtower` instead of `exchange` for the watchtower.

The program checks each copy when it makes it, by opening it again. If that doesn't work, or no copy was made for two days,
**Server health** says so.

**What happens after going back.** Anything since the copy was made isn't in it. The program notices that it was started from a
copy, and says so on its page:

- **Vaults.** Wallets that traded since then hold newer balances, signed by both sides. Each wallet shows the exchange its newest one
  by itself, as soon as it's open. Until then the exchange doesn't trade in that vault and doesn't send an old balance to the chain (which
  the wallet would take for cheating). Vaults on the EVM networks and Solana then go on trading. A Bitcoin or Litecoin vault that
  traded since the copy can only be settled: the exchange lost a secret it would need to go on. The friend presses **Settle** and opens a new vault.
- **Limit orders** are all cancelled, with the reason on the friend's page.
- **The watchtower** gets everything again from each open wallet within a minute or so.

**What it can't bring back:** changes to the cash balances since the copy, vaults opened after it (their owners get
their share out with **Request exit**), and accounts made after the watchtower's copy. So go back only if the file
can't be used at all, and to the newest copy that works.

(`exchange.json.changes`, beside the file while the program runs, holds the newest changes. It's gone after
`systemctl stop`. If the server lost power instead, it may still be there: leave it. The program works out by itself
whether it belongs to `exchange.json`, and moves it aside if it doesn't. The daily copies are complete without it.)

## Keeping strangers out

The parts of this only you can do, because they need your password or your key.

### Log in with a key instead of a password

A server that lets anyone try passwords gets thousands of tries a day. With a key there's nothing to guess. **On your PC**, in Command Prompt:

```
ssh-keygen -t ed25519 -C castlekeep
```

Press Enter for the place, and pick a passphrase (it protects the key if someone gets at your PC). It makes two files in
`%USERPROFILE%\.ssh`: `id_ed25519` is the secret one, which never leaves your PC, and `id_ed25519.pub` is the lock, which goes on
the server. This puts it there (it asks for the server's password one last time):

```
type "%USERPROFILE%\.ssh\id_ed25519.pub" | ssh root@YOUR.SERVER.IP "mkdir -p .ssh && chmod 700 .ssh && cat >> .ssh/authorized_keys && chmod 600 .ssh/authorized_keys"
```

Now log in from a **new** window (`ssh root@YOUR.SERVER.IP`). It should ask for the key's passphrase, not for the server's password. Only when
that works, turn passwords off. On the server:

```
printf 'PasswordAuthentication no\nKbdInteractiveAuthentication no\nPermitRootLogin prohibit-password\n' > /etc/ssh/sshd_config.d/00-castlekeep.conf
sshd -t && systemctl restart ssh
```

Keep that window open, and check from another one that you still get in. If you ever lock yourself out, your hosting company's web page has a
console for the server; deleting that file there and restarting `ssh` brings passwords back. Keep a copy of the secret file somewhere safe.

### The server's own updates and a newer Go

Ubuntu installs security updates by itself, but some only count after a restart, and the others wait. Every month or so:

```
apt update && apt upgrade
reboot
```

The four programs start again by themselves. Ubuntu 24.04's usual Go is 1.22, which no longer gets fixes from Go's makers, and Castlekeep's web
servers are built with it. Ubuntu also has a newer one, which can sit beside it:

```
apt install golang-1.26-go
sh /home/castlekeep/CastleKeep/update.sh -again
```

`update.sh` uses the newest Go it finds, and says which. (`apt` may have a newer number by the time you read this.) If `update.sh` still says it built with 1.22, nothing is broken: it just didn't find the newer one.

### When something looks wrong: messages, and the Refused list

**Messages to you**, on the **Overview** of the admin page and of the watchtower's page, sends a short message to your phone when something in
**Server health** has been wrong for two minutes, and another when it's over:

1. Install the **ntfy** app (it's free and needs no account), press **+** and subscribe to a name nobody would guess, such as
   `castlekeep-` and a dozen random letters. Anyone who knows the name can read the messages, so treat it like a password.
2. Type `https://ntfy.sh/` and that name into the box, and press **Save and try**. A message should arrive.

A webhook address from Discord or Slack works too. The messages go through that service, so they hold no usernames, amounts, addresses or links. At
most 20 a day.

A program that doesn't run can't tell you so. For that, let something **outside** the server look at it: one of the free "uptime" services, set to
open `https://castlekeep.example.com/version` every five minutes and write to you when it doesn't answer.

**Refused lately**, on the same page, lists since the program's last start what it turned away that could be someone trying something: wrong passwords, wrong admin
links, requests for somebody else's vault, the same request twice. A few are normal (a mistyped password, a tab from yesterday). A long row
from one address isn't: this shuts it out until you undo it with `ufw delete deny from 203.0.113.9`:

```
ufw insert 1 deny from 203.0.113.9
```

### If an admin link got out

Whoever has the address with `?token=` in it can do everything on that page. If it may have been seen (a screenshot, a shared screen, somebody
else's computer), press **Make a new link** under **This page's link** on **Overview**. The old one stops working at once, and the page moves to the new one: bookmark it
again. The exchange and the watchtower each have their own.

### A second exchange on the same server (optional)

Your friends' wallets can use several exchanges and compare their prices, and keep working at one
while the other is down. Without this, nothing changes: a server with one exchange looks as it
always did. Update the server first (above), then as root:

```
sh /home/castlekeep/CastleKeep/add-exchange.sh South
```

It makes a service for the new exchange (`castlekeep-exchange-south`, port 9201), adds
`/x/south/` to `/etc/caddy/Caddyfile` after the block for `/exchange/*` (the old file stays beside it as
`Caddyfile.before-south`), starts it, and prints its admin link, which has a token of its own. The
first exchange isn't restarted. Running it again only does what's missing and prints the link again.

Then it needs test coins of its own: open its admin page, choose **Funds**, and send faucet coins to
the address of each network you want it on (step 7 again, for its own addresses). Signet and Sepolia
are enough to start with. It uses the contracts the first exchange already put on each network.

Wallets find it within a minute. `update.sh` restarts it too. Its file is `exchange-south.json`,
with daily copies named `exchange-south-...`. Each exchange needs about 100 MB of memory: on a 2 GB
server, add the swap file described below if you haven't.

To remove it, settle the vaults at it first (its file holds its keys), then
`systemctl disable --now castlekeep-exchange-south`, delete
`/etc/systemd/system/castlekeep-exchange-south.service`, and take its lines out of the Caddyfile.

### Adding the browser wallet to a server you set up before

If your server has only the three programs (chains, exchange, watchtower):

1. Update as above (the `su`, `git pull` and `go build` lines, then `exit`).
2. Create the `castlekeep-web.service` file from step 4, then:
   ```
   systemctl daemon-reload
   systemctl enable --now castlekeep-web
   systemctl restart castlekeep-chains castlekeep-exchange castlekeep-watchtower
   ```
3. In `/etc/caddy/Caddyfile`, replace the line `respond "Castlekeep test server: test
   networks only." 200` with `reverse_proxy 127.0.0.1:9500`, then `systemctl reload caddy`.
4. Watch it build: `journalctl -u castlekeep-web -f` (Ctrl+C stops watching). When it says
   "The browser wallet is ready", open your server's address.

If it says "Couldn't build the browser wallet" with `signal: killed`, the server ran out of
memory while building (2 GB is tight next to the Bitcoin node). Give it 1 GB of swap (disk
space used as spare memory), then build again:

```
fallocate -l 1G /swapfile
chmod 600 /swapfile
mkswap /swapfile
swapon /swapfile
echo '/swapfile none swap sw 0 0' >> /etc/fstab
systemctl restart castlekeep-web
```

The same goes for a first setup: `journalctl -u castlekeep-web` shows why a build failed.

## What shared mode does, and what it doesn't

`-shared` turns on these checks:

- **Every request to the exchange is signed** by the wallet's own account key (with the
  time and a random value). The exchange keeps the first key each account used, refuses a
  request it has already seen or that is more than 5 minutes old, and only lets a wallet
  touch its own account, cash, orders and vaults.
- **On the EVM networks**, a wallet proves a vault is its own (a signature from the key that
  opened it) before the exchange registers it, so nobody can take its number first.
- **Only you (with the admin token)** can change the exchange's behaviour or prices, see its
  admin page, or see the watchtower's page. In your friends' wallets the test tools for the
  exchange's behaviour say so instead.
- **The chains program's gateway** passes on to the Bitcoin node only the calls the programs
  use: reading blocks, transactions, unspent coins, the waiting list and the fee estimate,
  finding coins sent to an address, and sending a transaction. Its faucet, mining and
  contract endpoints only answer programs on the server itself.
- **Limits**, so one wallet (or a script) can't slow the server down for everyone or fill
  its disk. Going over one gets a plain message saying which limit it was:

  | What | Limit |
  | --- | --- |
  | Requests from one internet address (each program) | 60 a second on average, up to 600 at once |
  | Requests from one exchange account | 30 a second on average, up to 300 at once |
  | Accounts on the exchange, wallets on the watchtower | 1,000 each (`-max-accounts`, `-max-wallets`) |
  | New accounts (or watchtower wallets) from one address | 10 a day |
  | Bitcoin vaults per account that aren't closed | 10 (vaults that were never finished make room by themselves) |
  | Open orders per account | 50 |
  | "Add test funds" | stops at $100,000 of cash |
  | What the watchtower keeps per wallet | 200 vaults, 16 MB of signed transactions |
  | What the watchtower keeps for everyone together | 200 MB of signed transactions and 200 MB of backups; past that, only wallets that are still small get more room |
  | Calls from outside to the Bitcoin node at once | 16 (others wait up to 10 seconds) |
  | Size of one request to the exchange | 256 KB |

  An open page asks the exchange for everything it shows in one request, about once in two seconds. With many pages open
  at once the exchange tells them to ask less often (never slower than every 15 seconds; a trade, a send or a lock always
  asks at once), so a crowd makes prices a little older instead of making everybody wait. Tried with 1,000 made-up people on
  one processor of an ordinary PC: they arrived within 20 seconds and nobody was refused, and with all of them there it was busy
  about a quarter of the time. A small server is slower than that PC, so expect fewer there (TESTING.md, part BN).
  The rates leave room for several wallets on one internet connection. The programs
  read each visitor's address from what Caddy passes on, so keep them on 127.0.0.1 behind
  Caddy as above. Requests from the server itself (the exchange and watchtower reading the
  chains) aren't counted. A connection that sends its request too slowly is cut off after
  a minute.

  Three more keep somebody from using up the exchange's test coins: at most 10 vaults per account that aren't closed on each of the other
  networks, 100 deposits a day by the exchange into an account's vaults on one network, and about $1,000 at a time of
  [first coins](#7-give-the-exchange-and-watchtower-test-coins). Usernames can be looked up about 6 a minute per account.

It does **not**:

- Make the code safe for real money. It has not been audited. Test networks only.
- Stop someone with many internet addresses: the limits count per address (an IPv6
  address counts per block of 2^64, the size one connection usually gets), so more
  addresses means more requests and more new accounts. Fine for a group of friends; not
  for the open internet at large.
- Limit vaults on the EVM networks: each one already costs its owner a deposit and gas
  before the exchange hears of it.
- Hide anything from the exchange: like any exchange, it sees every trade. The watchtower
  sees its users' vault transactions and amounts.
- Protect a wallet's file on a friend's computer: keys are in plain text there unless they
  start the wallet with `-password`. In the browser wallet the keys are in the browser's
  storage for your server's address, in plain text unless they set a PIN (**Settings**): anyone
  using that browser can use the wallet.
- Make the browser wallet independent of your server. Each time a friend opens the page,
  your server sends them the wallet program. A server that sent a changed one (because
  someone broke into it, or its owner wanted to) could read their keys. The wallet program
  on their own computer doesn't have this problem: it is only as trustworthy as the copy
  they downloaded. That's the usual trade-off of a wallet in a web page.
