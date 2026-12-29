# Trading bots

A bot is a small program that trades for you while you do something else.
Castlekeep comes with one to try, and this guide shows how to write your own.

Everything here is on test networks, with coins and dollars that have no value.
The example is there to learn from. It isn't advice, and it isn't made to earn
anything.

**Do you need a bot?** If you only want to buy a bit every day, week or month,
you don't: use **Buy regularly** on the Trade page.

## How it fits together

```
your bot  --->  your wallet program  --->  the exchange
          (on your computer)
```

The bot never sees a key. It asks your wallet to trade, the same way the
wallet's page does, and your wallet checks and signs every step as always. So a
bot can make a bad trade, but it can't get around your vault: the exchange still
needs your wallet's signature, and you can still request an exit.

It does mean that **a bot can do whatever the wallet's page can do**, sending
your coins to somebody included. Only run a bot that you wrote or read yourself,
and don't put it (or the wallet program) on a computer that others use.

## Try the example

You need the **wallet program**. The wallet in the browser and in the browser
extension can't be reached by a bot.

1. Start everything on your own computer: double-click `Start Castlekeep.bat`.
   (Or use the wallet program with a friend's server: `Join a server.bat`.)
2. On the wallet's page, open a vault for a coin and add some test funds.
3. Open another Command Prompt window in the `console` folder and type:

   ```
   go run ./bot
   ```

   It looks at your vault every 30 seconds and says what it *would* do. Nothing
   is traded yet.
4. If you like what it says, stop it with Ctrl+C and let it trade:

   ```
   go run ./bot -trade
   ```

The example keeps half of your money in the coin and half in cash. When the coin
goes up, it sells a little; when the coin goes down, it buys a little.

| Setting | What it does | Usually |
| --- | --- | --- |
| `-coin eth` | which coin: btc, ltc, eth, pol, base, bnb, avax or sol | btc |
| `-share 30` | how much of your money should be in the coin, in percent | 50 |
| `-band 5` | how far off that may be before it trades, in percent | 2 |
| `-most 50` | the most dollars in one trade | 200 |
| `-day 300` | the most dollars traded in 24 hours (counted from when it started) | 1000 |
| `-slip 0.5` | how much worse than the price it saw a trade may be, in percent | 1 |
| `-jump 5` | stop if the price moves more than this between two looks, in percent | 10 |
| `-every 5m` | how often it looks | 30s |
| `-wallet http://127.0.0.1:9301` | your wallet program's address, if it isn't the usual one | port 9300 |

Every trade costs the exchange's fee (0.5% on the server, none on your own
computer), and getting the exchange to add coins to your vault costs 0.2% of
them. A bot that trades all the time mostly pays fees, which is why the example
waits until it's 2% off.

## Make it your own

Open [`console/bot/main.go`](console/bot/main.go). The first part, `decide`, is
the idea; the rest is the limits and talking to the wallet. `decide` gets the
price, your coins and your cash, and answers with what to buy or sell:

```go
func decide(s Seen, o Options) Trade {
	if s.Price < 40000 && s.Cash > 100 {
		return Trade{"buy", 100, "it's cheap"}
	}
	return Trade{}
}
```

The limits (`-most`, `-day`, `-jump`) hold whatever `decide` comes up with.

## In another language

Any language that can open a web address will do. This is a whole bot in
JavaScript. Save it as `dip.js` and run it with `node dip.js`. It buys $20 of
Bitcoin whenever the price is 1% under its average of the last day, and looks
once an hour:

```js
const wallet = "http://127.0.0.1:9300";
const get = async path => (await fetch(wallet + path)).json();

async function look() {
  const s = await get("/api/state?chain=btc");
  if (s.exchangeDown || s.unfinished || !s.vault || s.vault.status !== "open" || s.buy && !s.buy.end) return;
  const c = await get("/api/candles?chain=btc&interval=15m");
  const day = c.Candles.slice(-96), average = day.reduce((sum, k) => sum + k[4], 0) / day.length;
  if (!(s.price < average * 0.99)) return;
  const sats = Math.floor(20 / (s.price / 1e6) * 1e8);
  const r = await fetch(wallet + "/api/action", {method: "POST", body: JSON.stringify(
    {chain: "btc", action: "buy", sats, price: Math.round(s.price * 1.005), fee: s.fee || 0})});
  console.log(new Date().toLocaleString(), (await r.json()).error || `Buying ${sats / 1e8} BTC`);
}

setInterval(() => look().catch(e => console.log(e.message)), 60 * 60 * 1000);
look();
```

## What you can ask the wallet

**The units**, which are the same everywhere:

| What | Counted in | So |
| --- | --- | --- |
| coins (`sats`) | 0.00000001 of a coin, on every chain | 1 coin = 100000000 |
| prices | millionths of a dollar for a whole coin | $47,589.02 = 47589020000 |
| cash | cents | $12.50 = 1250 |
| fees | hundredths of a percent | 0.5% = 50 |
| times | seconds since 1970 | |

**Looking** (open these in your browser to see what comes back):

| Address | What it answers |
| --- | --- |
| `/api/chains` | the coins there are, with their short names (`id`) |
| `/api/state?chain=btc` | everything about one coin: `price`, `fee`, `feeBook` (for limit orders), `cashCents`, `walletSats`, `vault` (`status`, `userSats` = yours, `exchSats` = the most you can buy at once), `book` (`Bids`, `Asks`, `Mine` = your orders) |
| `/api/account` | your cash, and what you hold in every coin |
| `/api/candles?chain=btc&interval=1h` | past prices: 1m, 15m, 1h, 1d, 1w, 1mo or all. Each one is `[time, open, high, low, close, traded here]` |
| `/api/markets` | each coin's last 24 hours |
| `/api/orders` | your open orders on every coin |
| `/api/history` | your trades so far |

**Trading.** POST to `/api/action` with one of these, as JSON:

| What | Send |
| --- | --- |
| Buy | `{"chain":"btc","action":"buy","sats":100000,"price":48000000000,"fee":50}` `price` is the most you pay. If your vault doesn't hold enough of the exchange's coins, your wallet asks for more first, and that takes a block. |
| Sell | `{"chain":"btc","action":"order","side":"sell","sats":100000,"price":47000000000,"fee":50}` `price` is the least you take. |
| Limit order | `{"chain":"btc","action":"place","side":"buy","sats":100000,"price":45000000000,"fee":10}` It waits in the order book. Add `"until":` a time to have it expire, or `"fillNow":true` to fill what it can at once and cancel the rest. |
| Cancel one | `{"chain":"btc","action":"cancel","id":12}` |

`fee` is the highest fee you agree to: send the one you saw in `/api/state`, and
the trade is refused if it went up since. The answer has an `error` if it didn't
work, in plain words, and `state` with how things are now.

With several exchanges, add `ex=` and the exchange's key (`Key` in
`/api/exchanges`) to the address: `/api/state?chain=btc&ex=x1`. Without it you
get the first one.

## Rules worth keeping

- **Always send `price`.** Prices move between looking and trading. With it, your
  wallet turns down anything worse.
- **Wait your turn.** Don't trade while `unfinished` or `exchangeDown` has text in
  it, while the vault's `status` isn't `open`, or while `buy` has no `end` yet.
  Your wallet finishes what it started by itself.
- **Set a limit for a day**, not only for one trade. Most bad bots do one small
  wrong thing again and again.
- **Stop when something looks odd**: a price that jumps, or five refusals in a
  row. Let a person look.
- **Don't ask more than about once a second.** The exchange limits how often each
  wallet may ask.
- **Start with watching only**, like the example does without `-trade`.
- Your wallet has to stay open. If you close it, limit orders wait to be signed
  and the bot says that the wallet doesn't answer.
