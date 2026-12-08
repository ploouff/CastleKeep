# Castlekeep: notes for Claude

Castlekeep is a prototype of self-custodial exchange settlement: the user locks coins in a
vault that needs both the user's and the exchange's signatures, trades against it, and can
always get out alone after an exit window. **Test networks only: local test chains, Bitcoin's public signet, or the public EVM test
networks** Sepolia, Polygon Amoy, Base Sepolia, BNB Chain testnet and Avalanche Fuji (coins
with no value; the user approved signet on 2026-11-23 and the EVM test networks on 2026-11-25).
Never use real coins, mainnet, or real money, and never describe the code as secure or
audited (it isn't).

The user runs Windows with Command Prompt and prefers plain, step-by-step explanations.

## Layout

| Path | What it is |
| --- | --- |
| `console/` | Go web app (module `castlekeep-console`) for Bitcoin, Litecoin and the EVM chains (Ethereum, Polygon, Base, BNB Chain, Avalanche). Main work happens here. |
| `console/engine.go` | Shared types (`Engine`, `ActionReq`, `Snapshot`, `VaultView`, event log). Amounts are always in 1e-8 coin units ("sats"; on ETH 1 unit = 1e10 wei). Prices are millionths of a dollar per coin (`price.go`); cash is cents. |
| `console/price.go` | Price unit: `perDollar` = 1e6 (`dollars(d)`), `orderCost(sats, price)` (cents, rounded down) and `coinsFor(cents, price)` via `mulDiv64` (128-bit, no overflow), `priceTick` (~5 significant digits, between 1e-6 and 1 cent), `roundPrice`, `fmtPrice` ("$47,589.02", "$0.06091"), `parsePrice`, `priceOK` ($0.000001..$10,000,000). Saved files carry `PriceUnit`; 0 = old whole dollars, converted on `Load` (`xSave.oldPrices`, wallet `Orders`). Old wallets are refused: `PlaceReq.PriceUnit` must be `perDollar`, `SwapReq.PriceFrom/PriceTo` required (exchange answers `swapMoved` if a price moved; the wallet retries 3 times). `evmChains[].Price` stays whole dollars (`dollars(c.Price)`). |
| `console/split_prices.go`, `split_prices_test.go` | Real-world prices and price charts (separate programs + browser wallet). Feed: `priceSource` (`coinbase`, then `kraken`; `realSources()`, UA `feedSourceUA`; only the exchange asks), `StartPrices` loop every `feedEvery` 10 s: `feedPrices` (never holds x.mu while asking) then `fillHistory`/`backfill` in a second goroutine (one at a time; tests call `feedOnce` = both). `feedCfg` (`x.feed`: `On`, `live` per coin, `coins` last answer, `filled`); `DefaultPrices` (on unless saved), `SetPrices`, admin `/v1/admin/prices` (`PricesSetReq{On}`), `XStateResp.Prices` (`XPricesView`). First answer per coin = `feedSwitched` (old candles dropped, `setPrice`, friends' orders more than `feedCancel` 5% away cancelled with `bookOrder.note`, requote). `feedStale` 5 min = no house quotes. While live, friends' trades and `admin()` don't set the price (`priceSettable`), the maker's walk skips the coin, `priceNote`/`InfoResp.Live/Note`/`Snapshot.PriceLive/PriceNote` say so. Candles: `candleSet` per chain (`x.candles`), intervals `candleIvs` 1m/15m/1h/1d (keep 1440/1344/1440/730), JSON `[T,O,H,L,C,V]`, `sample` on every `setPrice` and `Tick`, `traded` (V = volume here: at match for book fills, at commit for Trade now and swaps), `fill`/`missing` from the source, saved in `candles.json` (`candleSaveEvery`). `/v1/candles` public and unsigned (`CandlesReq/Resp`, a page read); wallet adds `Mine` (`wTrade`, `noteTrade`, last `wTradesKeep`, saved as `wSave.Trades`), page via `/api/candles` (`candlesAPI`). Tests use `fakeSource` (never the real sites); `TestPricesWhileFilling` checks prices keep coming during a slow history download. |
| `console/account.go` | `Account` (one cash balance shared by every engine via `UseAccount`), `accountView` for `/api/account`, and `swap`. |
| `console/utxo.go` | `UTXOEngine`: runs btcd/ltcd in regtest, handles actions, the exchange's and user's watchtowers, snapshots. |
| `console/utxo_vault.go` | Taproot scripts and transaction building for the BTC/LTC vault, states and revocation outputs. |
| `console/eth.go` | `EthEngine`: JSON-RPC to Hardhat/Anvil, deploys `contract/CastleVault.bin`, signs states. |
| `console/contract/` | `CastleVault.sol` plus compiled `.bin`/`.abi.json` (the `.bin` is embedded with `go:embed`); the same for `CastleVaultPQ.sol` (quantum-resistant vaults). `compile.js <solc> <dir> [name]`. |
| `console/web/index.html` | Single-page UI (embedded). Talks to `/api/chains`, `/api/state?chain=`, `/api/account`, `/api/action`. For newcomers: a "Start here" panel (`startSteps`/`renderStart`: five steps ticked off from the snapshot, buttons via `data-step`), a glossary (`glossary(c)`), and a **Test tools** switch (`body.tools`; anything with class `tt` is hidden until it's on: exchange modes, price setting, steal, cheat, recipes). Remembered in localStorage (`ck-tools`, `ck-start-hidden`). Mine buttons stay visible. Layout: account bar one row (`renderAccount`; a coin goes to its tab via `goChain`; under 900px totals + Show coins); lock box inside the vault panel (`lockForm`/`bindLock`, empty or closed vault; there is no lock box in Your wallet any more); watchtower under "Your protection" in Your wallet; `tradeWhy()` says why trading is off; `act()` marks the pressed button `.working` and toasts the newest bad/ok event; Enter in amount boxes (`enterFor`); speed-up box only on public networks or with Test tools. Round two: `data-max` buttons (Max; `lockable()` leaves the fee), order-book rows `data-bookprice`/`data-bookside` fill the limit form, `S.exchangeDown` (Snapshot.ExchDown from `exchDown()` in the wallet engines, replaces the old Mode "offline" when the exchange can't be reached) shows the `#exchDown` banner and turns trading off; account values say "no price yet" without prices; dark mode via `prefers-color-scheme` and named colours (`--card`, `--sel-bg`, `--toast-bg`...; no `#fff` backgrounds left; same in exchange.html and tower.html). Round three: Start here = row of steps + `#stepNow` box for the current one; `exitStep()` makes step 5 follow an exit (`data-step` claim); `?chain=` in the URL picks the tab; `(v.states || [])` (EVM vaults have none until registered). Round six: `confirmFirst` + `data-confirm` (exit, cheat: second click within 4 s); `S.exchange` (Snapshot.Exchange) named in the header via `exchangeName`. "What's exposed on the chain" (`exposure(c, v)`, folded `<details id="exposeBox">` at the bottom of the vault panel, open state kept in `exposeOpen`): which public keys are visible now (BTC/LTC: one-program console = Taproot wallet and vault addresses always show a key; separate wallet (`S.hiddenReady`) = wallet addresses hidden, `S.taprootSats` at its first Taproot address shown, Taproot vault shown, hidden-key vault (`v.hidden`) "Hash only"; EVM: `S.keyShown` = Snapshot.KeyShown from `EthEngine.keyShown`, nonce > 0, a yes kept, a no re-asked after 15 s) and what forged signatures would allow. `#lockHidden` "Hidden keys" in `lockForm` (BTC/LTC when `S.hiddenReady`; `lockHidden`, `ActionReq.Hidden`). Prices: `PD` = 1e6, `money(p)`, `priceIn`, `priceFrom(id)`; actions send `price` (`ActionReq.Price`), `#priceNote` shows `S.priceNote`, `#priceTools` hides hand-set prices while `S.priceLive`. Price chart (`#chartPanel`, before the order book; only when the snapshot has `book`): `chart` state, `pollChart` every 2.5 s from the newest candle's T (`mergeCandles`), `drawChart` on a canvas (candles, volume bars, ▲▼ the wallet's own trades from `Mine`, dashed price line, hover tooltip `#chartTip`, drag/arrow keys to pan, `#chartLatest` Back to now), interval buttons `data-iv` (remembered as `ck-chart-iv`); 1d candles are UTC days. exchange.html: `#pricesPanel` (Real-world / Test prices buttons `data-feed`, per-coin rows from `state.Prices`), Set price hidden for live coins, `money()`. |
| `console/scenario_test.go` | Scenario tests that drive each engine through `Do(ActionReq)`. |
| `console/swap_test.go` | Swap and shared-account tests (need all three chains). |
| `console/split_core.go`, `split_net.go` | Two-party BTC/LTC vault built from public keys only, chain access, and the messages between the separate programs. Every signature goes through `spendPath` (`d.vaultPath(g)`, `statePath`, `refundPath`, `R/U.ownPath/revPath`; `sign`/`signIn`, `userOK`/`exchOK`/`okIn`, `both`/`bothWitness`, `sweepTx`), which is a Taproot leaf or a hidden-key SegWit v0 script. `vgen.num` = generation number (`buildGen(num, ...)`); `d.vaultScript(num)`/`exitOutScript(num)`. `d.userAnchor`/`d.userSweep` = userPay on Taproot vaults. |
| `console/hidden.go`, `hidden_test.go` | Hidden-key vaults (BTC/LTC, separate programs + browser wallet; see "Design in one screen"). `keyChain` (btcutil/hdkeychain, non-hardened; private one from the vault key's 32 bytes via `privateChain`, so `xVault.key`/`wVault.key` stay the saved secret; `publicChain` reads 65 bytes = key + chain code), branches `kcVault`/`kcExit` by generation, `kcR`/`kcU` by state. Scripts `twoOfTwo`, `exitScript`, `revScript`, `p2wsh`; `newHiddenDef` (three different `payable` user addresses), `hgen(num)` cached, `ecdsaSig`/`ecdsaOK` (strict DER, low S, SIGHASH_ALL), `scriptsView` for the page. Messages: `OpenKeysReq.Hidden/UserChain/UserAnchor/UserSweep`, `OpenKeysResp.Hidden/ExchChain`; saved in `defRec` (Hidden, UserChain, ExchChain, UserAnchor, UserSweep). Wallet `OpenHidden`. Tests: `runSplit(t, chain, true)` (every scenario; `keysHidden` reads every block since `s.from`: no Taproot output of the wallet/vault, no unspent one with a key seen in any witness), `TestKeysHiddenNoticesReuse`, `TestHiddenKeysAllDifferent`, `TestHiddenSignatureChecks`, `TestHiddenVaultSavedAndLoaded`, `TestWalletAddressesUsedOnce`, `TestTower*Hidden`, `TestBookBitcoinHidden` (`bookHidden`). |
| `console/wallet_hd.go` | The separate wallet's addresses: `hdWallet` per coin (`wChain.hd`: seed, `next`, `recv` = address shown for receiving, `shown`, scripts known up to next+`hdLookahead`), P2WPKH, one per use: `receive()` (WalletScript, Address, starter coins; replaced once coins arrive via `used`), `fresh()` (change, bump output, each vault's payouts). `wc.key`/`wc.pay` (Taproot) kept for older wallets' coins. `utxo.script`/`utxoRec.Script` (none = wc.pay, `scriptOf`), `ours`, `keyFor`, `addCoin`, `signInputs` (Taproot or P2WPKH per input), `scriptAddr`. Saved in `wChainRec` (Seed, Next, Recv, Shown). In split_wallet.go: `wc.spent`/`live`/`pruneSpent` (like the exchange's), `learn` marks the wallet's inputs spent, `pick` takes every coin at an address together. Signet `scan` looks at the receive address each time and every shown one every 8th time or on "Check for coins". |
| `console/split_exchange.go` | Exchange server (`Exchange`, HTTP `/v1/...`): exchange keys, wallet, prices, cash, its own watchtower (`Tick`). |
| `console/split_wallet.go` | Wallet client (`Wallet`): user keys and secrets, checks every exchange signature and amount, its own watchtower (`Tick`). |
| `console/split_test.go` | Tests running the exchange as a real HTTP server against the wallet on the same test node. |
| `console/split_apps.go` | The `chains`, `exchange`, `wallet` subcommands; `walletEngine` adapts the wallet to the page's `Engine` API. |
| `console/split_eth.go`, `split_apps_eth.go`, `split_eth_test.go` | Ethereum in the separate programs, and its tests. |
| `console/split_swap.go`, `split_swap_test.go` | Swaps across the three chains in the separate programs. |
| `console/split_tower.go`, `split_tower_test.go`, `web/tower.html` | Separate watchtower: `go run . watchtower` (:9400, page `web/tower.html`), wallet `-watchtower URL` (saved as `wSave.Tower`; `off` calls `/v1/tower/forget`). Holds no user keys: the wallet sends `TowerUpdate` (BTC/LTC `TowerBreach` = signed penalty sweep per revoked state, `TowerGen` = signed user copy of each generation's newest state if it pays more than the deposit; EVM newest state + both sigs) and the tower's only key is an EVM fee key. Rules: `utxoAgree` calls `towerBefore` (tower gets state n+1 before u_n is revealed; unreachable = trade refused; `Swap` checks first), updates only move forward (`mergeTowerUTXO`), token per wallet (sha256 stored). `Tower.Tick` checks BTC/LTC once per new block. Wallet `watch` recognises the tower's sweep by txid (`penaltySweep`). |
| `console/split_shared.go`, `split_shared_test.go`, `SERVER.md` | Shared mode (`-shared` on chains, exchange, watchtower) for a server friends' wallets reach over HTTPS (Caddy in front; programs stay on 127.0.0.1; pages use relative paths so they work under `/exchange/`, `/tower/`). Exchange: every endpoint goes through `authed` (wallet signs with `Wallet.acctKey` via `w.call`/`signedHeaders`: account, key, time, nonce, schnorr sig over `requestDigest`; first key per account kept in `x.acctKeys`; replays (`x.seen`) and requests >5 min off refused; `authorize` type-switches every request type to check the account/vault is the signer's, unknown types refused). `/v1/admin`, `/v1/state`, `/v1/tick` and the tower's `/v1/tower/view` need `X-Castlekeep-Admin` = admin token (`adminOnly`; saved in the files; page passes `?token=`). EVM: `EthOpenReq.Claim` = owner's EVM sig on `claimDigest`, required when shared. Chains: `/rpc/<id>` gateway (`rpcGateway`, allow-list `gatewayMethods`), `ChainStatus.Gateway`/`Shared` make other programs use it (`gatewayURL`, `dialChain` accepts http(s) URLs); `/faucet`, `/mine`, `/contract` are `localOnly` (loopback and no X-Forwarded-For). `-shared` refuses regtest. Without `-shared` nothing changes. |
| `console/split_limits.go`, `split_limits_test.go` | Limits with `-shared` (`DefaultLimits`, `guard`, `SetLimits` on `Exchange`/`Tower`; tests lower them): token buckets (`limiter`) per address (`perAddress` wraps all three programs; `addrOf` = last X-Forwarded-For entry when the peer is loopback, else the peer; IPv6 per /64; "" = a program on the server, not counted) and per account (in `checkSigned`, after the signature); new accounts/tower wallets in all and per address per day (`newAddress`); BTC/LTC vaults not closed per account (`vaultRoom`, drops never-opened ones first; EVM not limited); open orders (`orderRoom`); "Add test cash" ceiling (`cashToAdd`); tower vaults and bytes per wallet (`towerRoom`, `towerGrowth`); gateway calls in flight (`enterNode`, `nodeWait`); exchange body size (413). `limitErr` -> 429. `serveHTTP` adds server time limits. Flags `-max-accounts`, `-max-wallets`. Wallet side: `Wallet.look` (page reads: `/v1/info`, `cashbalance`, `book`, `eth/info`) reuses answers for `readCacheFor` (2 s); `Wallet.call` always sends and any call except those and `/v1/fills/next` clears them (`readCache.sent`, `gen` stops a stale answer being stored). Measured: ~7 req/s per wallet with 7 chains, any number of tabs (was ~12 per tab). |
| `console/split_start.go`, `split_start_windows.go`, `split_start_other.go` | `go run . start`: chains, exchange, watchtower and a wallet in one window, each its own process (this same executable with a subcommand), output labelled `name      | line`. Order: chains until `/chains` all ready, then exchange + watchtower until their ports listen, then the wallet. Children get `CASTLEKEEP_START=1` (`underStart()` hides the "in another window" hints) and their own process group (Windows `CREATE_NEW_PROCESS_GROUP`, stopped with Ctrl+Break via `GenerateConsoleCtrlEvent`; elsewhere `Setpgid` + SIGINT), stopped wallet first, chains last, 60 s each before Kill. Refuses if a port is taken (`portFree`) or a file has a password (no prompt possible). `-ports` = chains port (exchange +100, wallet +200, tower +300). Without `-name` it uses the newest `wallet*.json` in the network's folder (`lastWallet`). `UTXOEngine.Stop` sends the node's `stop` RPC without waiting on it (the client retries ~20 s against a node Ctrl+C already stopped). |
| `console/split_server.go` | Wallet `-server URL`: chains/exchange/tower at URL+`/chains`, `/exchange`, `/tower` (`serverURLs`, `cleanServer` adds https://), saved as `wSave.Server` (`SetServer`), read back before connecting by `savedServer` (plain files only; testnets folder first). `-server local` forgets it; explicit `-chains`/`-exchange` win and don't clear it. The tower is used only if the wallet has none and `towerAnswers` (a JSON 400 refusal for an unknown wallet; a web server's 200 catch-all isn't one). Also `exchDown` (the page's banner text) and `waitHint` (printed once by `waitChains` after 10 s without an answer). |
| `console/split_web.go`, `browser_js.go`, `web/boot.js`, `split_web_test.go` | Browser wallet: `go run . web` (:9500) builds the wallet with GOOS=js GOARCH=wasm (`webBuild` into `<data>/web`: `castlekeep.wasm` + Go's own `wasm_exec.js` (`findLoader`: `lib/wasm` or `misc/wasm`), gzipped, rebuilt only when `sourceStamp` (Go files, go.mod/sum, web/, contract/, Go version) changes) and serves index.html with `<script src="boot.js">` injected (503 page while building). Without `-shared` it proxies `/chains`, `/exchange`, `/tower` to 9100/9200/9400 and serves `/evm/<id>` (`evmPass`, POST to the chains' local EVM nodes, which have no CORS); with `-shared` Caddy routes those and `/` goes to :9500. `boot.js`: patches `fetch` so `/api/...` goes to `castlekeepWallet.api` (the same `consoleMux` in wasm), start screen (name, wallets in this browser, Load a backup), one tab per wallet (`navigator.locks`), remembers the last wallet (`ck-wallet`), `#browserBox` in Your wallet (Download a backup, Switch wallet). `browser_js.go` (`//go:build js`): `start(name, server, onProgress)` (`readChains`, rpc via `/chains/rpc/<id>`, non-public EVM via `/evm/<id>`, `walletEngines` + `walletHandler` shared with `runWallet`), `api`, `backup`, `restore(text, replace)` ("exists" error unless replace), `wallets`; files in localStorage as `castlekeep:<path>` through `readStored`/`writeStored` (split_save.go). `browserMain()` (false outside wasm, `browser_other.go`) runs first in `main`. `term_other.go`/`term_js.go` and `split_start_js.go` let the wasm build compile. Test: `TestBrowserWallet` runs the wasm in Node (stand-in `process` without "node" argv0, because Go's wasm HTTP client skips fetch in Node; file-backed localStorage); skipped without Node. Account = wallet key, so names are only labels. |
| `console/split_book.go`, `split_book_test.go` | Order book (separate programs): limit orders, matching (best price, then oldest), reservations, fills each wallet checks against its own order before signing. Page: the "Order book" panel in `index.html` (only shown when the snapshot has `book`), actions `place`/`cancel` via `bookAction`; several wallets with `go run . wallet -name bob -port 9301`. |
| `console/split_backup.go`, `split_backup_test.go` | Encrypted wallet backups kept by the watchtower (separate programs; the browser wallet's page offers it). `newBackupKey(name, password)`: scrypt (seal.go's N/r/p, salt `castlekeep-backup-1:`+lowercase name, password >= `backupMinPassword` 12) then HMAC-SHA256 labels: `enc` (AES-256-GCM, never leaves the wallet), `ID` and `Token` (hex; the tower keeps `tokenHash`). `backupPayload` (wallet file JSON) via `lock`/`unlock`. Tower: `t.backups` (`backupRec`: newest + previous copy, saved in `towerSave.Backups`), `/v1/backup/put` (`New` = first copy, refused if the id exists; `Seq` = UnixMilli, refused unless newer; `backupMax` 512 KB; shared: `guard.newAddress` with `Accounts` as the cap), `/get` (needs the token), `/delete`; `TowerView.Backups` on tower.html. Wallet: `w.backup` (`wBackup`, saved as `wSave.Backup` = `wBackupRec` incl. the key), `BackupOn`/`BackupChange`/`BackupOff`/`BackupResume`/`BackupAt` (browser start points it at the page's own `/tower`), `backupFirst` (first copy already holds the setting), `save()` -> `backupSaved` -> `backupSend` goroutine (`backupWait` 3 s, `backupEvery` 10 s, `backupRetry` 30 s; vars for tests; pauses on "newer copy"/"no backup under"). `FetchBackup(towerURL, name, password)` (falls back to the previous copy). Page: `/api/backup` (`backupAPI`, added in `walletHandler`), `#bkBox` in `#browserBox` (`pollBackup`, `renderBackup`, `bkMode` on/change); start screen **Restore from the server** (`#bwRestore`, boot.js `restoreServer` -> `castlekeepWallet.restoreServer(name, password, origin, replace)` in browser_js.go). Tests: `TestBackupKey`, `TestBackupTower`, `TestBackupWallet`, and the "server" phase of `TestBrowserWallet` (a fresh browser restores and the wallet carries on backing up). |
| `console/split_maker.go`, `split_maker_test.go` | Market maker (separate programs): the exchange's own quotes (`bookOrder.house`: no account, vault or id, never saved, never a `fillLeg`; the user's leg is the whole trade, like "Trade now"). `makerCfg` (`x.maker`): `On`, `Levels` (hundredths of a percent, default 50/100/200), `USD` per quote (1000), `Step` (most a price moves per minute, 20 = 0.2%), `Off` per coin. `makerTick` (from `Tick`, once a `makerEvery`): `walkPrice` (random step, rounded to the price's `priceTick` in proportion; skipped if rounding goes past `makerFar` = 5%; coins with real-world prices skipped) then `requoteAll`/`requote` (drop old quotes, `quotePrice` per level and side: at least one tick away, none if too far, duplicates dropped; size `coinsFor(USD*100, p)`; none while `feedStale`; then `match` each new quote against waiting orders at their own price). `match`: same price = friends before house, then oldest; house fills don't `setPrice`. `admin()` requotes. `BookLevel.House`, `BookResp.Maker` (`makerNote`) for the page (`exchange` tag, `#bookMaker`); admin `/v1/admin/maker` (`MakerSetReq`), `XStateResp.Maker` (`XMakerView`), `#makerPanel` in exchange.html. Saved as `xSave.Maker`; `NewExchange` leaves it off (tests), `runExchange` calls `DefaultMaker()` unless saved. |
| `console/split_reserves.go`, `split_reserves_test.go`, `web/reserves.html` | Proof of reserves (separate programs + browser wallet). Merkle sum tree: `ReserveLeaf` (32-byte `Salt`, `Account`, `CashSeq`, `Cash` cents, `Vaults` = `ReserveVault{Chain, Vault, State, User}`), `resLeaf` (sums = cash, then users' side per chain column), `resJoin` (hash covers both children's hashes and sums; negative refused), `resTree` (padded with `resEmpty` to a power of two), `resPathOf`, `resVerify`. Columns = "cash" + chains in `chainOrder`. `ReservesSnap` (public: N, Time, Columns, Root, Sums, Accounts, `Assets` = each open vault's coins: BTC/LTC `Tx:Vout` of the newest unspent gen (`reserveOut`), EVM `Contract`+`ID` from `readVaultID`; `digest()` over all of it; `Anchor`). A vault counts from its deposit until an exit/settlement spends it (EVM: `exitStart == 0`). Exchange: `x.reserves` (`reservesCfg`: `On`, `Chain` to record on, `snaps` = `resSnap{Pub, Leaves, Print}`, last `reservesKeep` 24; `cheat` hook for tests), `reservesTick` (from `Tick`: after `reservesEvery` 1 h, only if `Print` changed; skipped with no accounts), `reservesSnap`, `reserveRecord` (tx from the exchange's EVM address to itself, data = `anchorData` = `reservesTag` + digest; needs `reservesGasRoom` 0.001 coin), `reserveLook` (receipts). `x.cashMove` counts every cash change in `x.cashSeq` (saved), `CashResp.Seq`. Endpoints: `/v1/reserves` (public, unsigned; `Reserves()`), `/v1/reserves/proof` (authed, `ReservesProofReq` is `mine`), `/v1/admin/reserves` (`ReservesSetReq{On, Chain, Now}`), page `/reserves` (`reservesPage`; `exchangeFS`). Saved as `xSave.Reserves`/`CashSeq`; `runExchange` calls `DefaultReserves()` (on, first EVM chain) unless saved; `NewExchange` leaves it off. Wallet: `w.res` (`wReserves`, not saved), `reservesTick` (every `reservesLook` 1 min; rechecks a snapshot with skipped items), `checkReserves`: digest, path, cash (`CashSeq` vs a fresh `cashbalance`, or the value seen at the previous check if that was before the snapshot), each own open vault (`reservesOwn`: state user side from the wallet's own states; missing = bad only if `seenOpen` before the snapshot), its coins in `Assets`, assets cover sums, the record via the wallet's own node (`eth_getTransactionByHash`: from/to = exchange's address, input = `anchorData`). Items ok/bad/skip; bad ones printed. `/api/reserves` (`reservesAPI`), `#resBox` in Your wallet; admin `#resPanel`; reserves paths don't clear `readCache`. |
| `console/split_save.go`, `split_save_test.go` | Saving: the exchange (`exchange.json`) and each wallet (`wallet-<name>.json`) save only inputs (keys, amounts, signatures, secrets, some tx hex) after every request/tick and rebuild scripts and txs on `Load`. Half-done steps (`pend`) are dropped. Chains not running this time stay in the file unchanged (`x.kept`/`w.kept`, `notRunning`). Files are refused if made on another chain (`chainConn.tag` = hash of block 1). Kept chains: `keepChain`, `keepBlocks`/`replayBlocks`, `miner.json`, `eth.json` (kept contract). Flags `-data`, `-fresh` (renames old data, never deletes). Default folder `%USERPROFILE%\castlekeep-data`. Public test networks: `netFile` puts the exchange's, wallets' and watchtower's files in `castlekeep-data\testnets` when `onPublic(cfgs, eps)` (signet or a public EVM endpoint), and moves a signet-made file (`madeOnPublic`: btc tag = `signetBlock1`) out of the main folder into it (never over an existing one; sealed files stay); `sameChain` says which network a mismatched file is from (`split_netfile_test.go`). |
| `console/split_signet.go` | Bitcoin signet: `go run . chains -network signet` (Bitcoin only; btcd with `--signet --addrindex`, data in `castlekeep-data\chains-signet`). No mining or faucet; exchange and wallets find coins sent to their addresses with `searchrawtransactions` (`coinsTo`, every 15 s, or the page's "Check for coins" button). |
| `console/evm_sign.go` | Local EIP-1559 (type 2) signing with RLP (`sendSigned`), used by `sendRaw` when `EthEngine.signLocal` is on (`EthEndpoint.SignLocally`) and `signer` has the key (set in `AttachEVM` for exchange and wallet). `TestSplitSignedLocally` runs the separate programs on Hardhat with impersonation off. Used on the public EVM test networks (`evm_public.go`); also signs contract creation (empty `to`), tip = max(node tip, gas price - base fee, 1 gwei if 0). |
| `console/evm_public.go` | Public EVM test networks: `go run . chains -network testnets` (signet + Sepolia, Amoy, Base Sepolia, BNB Chain testnet, Fuji; `-coins`, `-rpc id=url`, `-exit-window 1m..24h`, which also applies to local EVM chains). `checkTestChain` asks `eth_chainId` and refuses main networks (`mainNets`, `evmChain.MainID`) and wrong chains. `publicEVM` in the chains program runs no node; `/contract` keeps the address the exchange reports after `codeOK` (on-chain code is part of `CastleVault.bin`), saved in `castlekeep-data/chains-signet/evm-public-<id>.json`. Exchange `evmSetup` deploys once its address has coins, then `announce`s; wallet `evmSetup` looks the address up and checks the code (`we.checked`) before `EthOpen`. `rpcCache` keeps reads 4 s (`cacheFor`; tests set `cacheFor`, `setupEvery`, `lookEvery` to 0) and final receipts. `rpcClient` has a 30 s timeout. Public node URLs and explorers are in `evmChains` (`RPC`, `Explorer`). Page: `ChainInfo.Public`/`Explorer`, `isPublic(c)` in `index.html`. Admin page (`web/exchange.html`): "Funds" table at the top (`#funds`: wallet balance, its side of open vaults, starter coins left, setup note or Ready, address with Copy/Explorer/faucet link) from `XChainView.Address/Explorer/Faucet/Note` (`faucetFor` and `signetExplorer` in `split_apps.go`; faucets checked 2026-12-07, none listed for Amoy and BNB testnet). Tests: `evm_public_test.go` (Hardhat with the Sepolia chain ID, no impersonation). |
| `console/musig.go`, `musig_test.go` | MuSig2 key path for BTC/LTC vaults (settle and splice): combined key, `musigNonce` (single use), `keySpend` (`sign`, `verifyPartial`, `combine`), `keyPathNote` for the page. Uses `btcec/v2/schnorr/musig2` from the pinned btcec v2.3.4 (no new dependency). See "Design in one screen". |
| `console/seal.go` | Password-protected save files: `-password` / `-remove-password` on exchange and wallet (`startSealed`, `passwordFor`), scrypt N=32768 + AES-256-GCM, sealed JSON `{"castlekeep":"sealed",...}`; `x.seal`/`w.seal` used by `save()` and `Load` (`readSaved`). A plain file is copied to `.unprotected-<time>` before sealing. `CASTLEKEEP_PASSWORD` for scripts/tests. Password prompt uses `golang.org/x/crypto/ssh/terminal` (already pinned). |
| `console/fees.go` | Separate programs, BTC/LTC: fee estimate (`feeRate`: btcd `estimatefee`, else 2 sat/vB), "Speed up" (`SpeedUp`, `bump`: child pays for parent from the wallet's output of a waiting tx, plus confirmed coins if needed), `bumpable` (skips a tx that already has a mempool child), watchtower `autoBump` after 2 blocks during an exit. New vaults have `vaultDef.anchors`: the exit request gets a 330-unit output for each side (`OpenKeysResp.Anchors`, saved as `defRec.Anchors`; old vaults rebuild without). |
| `console/evm.go` | The EVM chains (`evmChains`: eth, pol, base, bnb, avax) with chain IDs of their public TEST networks, test prices, icon colour/badge; `evmConfig`, `startHardhat` (writes a temp config with `chainId`, `allowBlocksWithSameTimestamp`, optional `initialDate`), `chainOrder`. All EVM chains use `EthEngine` / `xEth` / `wEth` keyed by chain ID (`x.evm`, `w.evm`; empty `Chain` in a message means eth). |
| `console/evm_keep.go` | Kept EVM chains for the separate programs: a recorder in front of each Hardhat node writes state-changing RPCs to `chains/evm-<id>.jsonl` (first line: genesis time) and replays them on start with the same block timestamps, so hashes match (`TestKeptEVMChainRestarts`). Recorders on ports chains+10.. (9110 eth, 9111 pol, 9112 base, 9113 bnb, 9114 avax). |
| `console/pqsig.go`, `pqsig_test.go` | One-time signatures for quantum-resistant vaults (see "Design in one screen"). Tweaked hash keccak256(pub seed, `pqAdrs` word = kind<<248, page<<64, chain<<32, step; kinds secret/chain/leaf/node/root), `pqDigits` (64 nibbles + 3 checksum digits). `pqBook` (seed + `next`; `build` makes the tree, ~0.2 s native, ~2 s in wasm, yielding every 32 leaves there; `Key`, `left`, `signPage`), `pqVerify`, `pqPage`. Signature = pub seed, page word, 67 chain values, 10 path nodes = 2,528 bytes (`pqSigLen`). |
| `console/evm_pq.go` | `CastleVaultPQ.bin` embed, calldata (`calldataArgs`, `pqOpenCall`, `pqSettleCall`, `pqSubmitCall`, `pqExitCall`), `pqLight` (an `EthEngine` pointed at the PQ contract, same signer), `exitMessage`, `readKeys`, `verifyOnChain`, `codeIs`/`pqCodeOK`, `deployPQ` (local chains when `EthConfig.PQ`; the chains program and tests set it, the one-program console doesn't). The contract's `vaults(id)` has CastleVault's layout, so `readVaultID` works on both; keys are in `keys(id)`; state/settle messages are CastleVault's packing without the Ethereum prefix; `requestExit(id, byExchange, sig)` needs a one-time signature on `exitHash` and anyone may send it. Gas measured (`TestPQContract`, ordinary vault in brackets): open 211k (166k), settle 312k (73k), submitState 340k (90k), requestExit 159k (33k). |
| `console/split_pq.go`, `split_pq_test.go` | Quantum-resistant vaults in the separate programs. Vaults are named "q"+id in messages, maps and saves (`ethVaultKey`/`parseEthVault`, `v.key()`) since the two contracts number vaults separately; `cv(v)` picks the contract's engine; `pqSide` (own `book`, `theirKey`, `theirMax`, `synced`); `ethSign`/`userSigOK`/`exchSigOK` choose ECDSA or a one-time signature. Opening (`Wallet.pqOpen` in `split_eth.go`): `/v1/eth/pq/book` gives a fresh exchange book (last 3 per account kept in `pqPending`, saved; `pqTake` picks the one whose key the contract recorded), the wallet saves its own seed before sending `open`, and `pqFind` finds the vault by its keys if the wallet stopped mid-send (`openTx` "found"). `/v1/eth/pq/pages` (`ethPages`) tells a loaded wallet the highest page of its seen. Public networks: exchange `evmSetup` deploys both contracts and `announce`s both, chains program checks `pqCodeOK` and keeps `PQ` in `evm-public-<id>.json`. Tower: `TowerEVMVault.PQ`, longer signatures allowed, `towerEVMRecSize`. Page: `#lockPQ` in `lockForm` (`lockPQ`, only when `S.pqReady` = Snapshot.PQReady), `ActionReq.PQ`, `VaultView.PQ` (`PQView`: Used, TheirUsed, Total) for the note in the vault panel and the `exposure` item. Tests: `TestPQContract`, `TestSplitQuantumPages` (used page refused, old backup restored skips pages, exit with the exchange offline), `TestSplit{Ethereum,Avalanche}Quantum`, `TestBookEthereumQuantum`, `TestSaveEthereumQuantum`, `TestTowerEthereumQuantum`. |
| `console/split_starter.go`, `split_starter_test.go` | Starter coins (public test networks only; `starterLocal` / `CASTLEKEEP_STARTER_LOCAL=1` for tests and tries on private chains): the exchange pays a new wallet `x.starter.sats[chain]` from its own wallet (signet: `starterUTXO`, Taproot payment like `buildDeposit`; EVM: `starterEVM`, plain transfer, keeps `starterGasRoom`). Off by default (0). Limits: once per account per chain, `starterPerAddress` (3) wallets per connection per day (`addrHash`: only a salted hash of `addrOf` is saved; "" = same computer, not counted), operator's `perDay` per chain (default 10). Endpoints: `/v1/starter/info` (page read, cached), `/v1/starter` (`starterHandler` via `authedH`, which passes the request on for its address), `/v1/admin/starter` (`StarterSetReq`, operator only). Saved as `xSave.Starter`. Page: `Snapshot.Starter` (`StarterView`: Sats, Got, Note), `#starter` button in Your wallet and Start here step 1 on public networks (`data-step` "starter"); admin page `#starterPanel`. Also: `xChain.spendable`/`markSpent` (btcd's gettxout doesn't see mempool spends, so the exchange remembers coins it spent; used by starter coins and splices). |
| `TESTING.md` | How to run the tests and try each feature by hand. |
| `Start Castlekeep.bat`, `Join a server.bat` | Windows double-click launchers (CRLF, kept by `.gitattributes`): `go run . start %*`; and the wallet with `-name`/`-server` asked once (name saved in `castlekeep-data\join-name.txt`, reused only if `testnets\wallet-<name>.json` exists; also takes name and server as arguments). `set /p` from a pipe swallows all lines at once, so test them with arguments, not piped answers. |
| `prototype/` | Original Bitcoin CLI demo (separate Go module). |
| `solana/` | Untested Anchor design. Not compiled. |

## Design in one screen

**Bitcoin / Litecoin (`utxo_vault.go`)**

```
Vault V  (Taproot, NUMS internal key, so no key path)
  └─ <user> CHECKSIGVERIFY <exch> CHECKSIG
Exit E   (reached by the exit request V -> E, pre-signed by both when the vault opens)
  ├─ <user> CHECKSIGVERIFY <exch> CHECKSIG                    either side publishes a state payout
  └─ <delay> CSV DROP <user> CHECKSIGVERIFY <exch> CHECKSIG   pre-signed pay-back of deposits after
                                                               144 (BTC) / 576 (LTC) blocks
State n has two payouts from E, both signed by both sides:
  exchange's copy: user share -> user wallet;   exchange share -> R_n
  user's copy:     exchange share -> exchange;  user share     -> U_n
R_n  ├─ <D2> CSV DROP <exch> CHECKSIG                 exchange claims after 6 (BTC) / 24 (LTC) blocks
     └─ SHA256 <H(r_n)> EQUALVERIFY <user> CHECKSIG   user sweeps with the exchange's secret r_n
U_n  ├─ <D2> CSV DROP <user> CHECKSIG                 user claims after D2
     └─ SHA256 <H(u_n)> EQUALVERIFY <exch> CHECKSIG   exchange sweeps with the user's secret u_n
```

- The user signs the exchange's copy **at order placement**, so a trade can't be undone.
  The exchange signs the user's copy on the fill.
- Each side picks a random secret per state and gives the other its hash. When state n+1
  is signed, both hand over their secret for state n (it is now "revoked"; `revealed`).
- If the exchange publishes a revoked state, the user's watchtower sweeps R_n with r_n
  ("penalty sweep", `sweepKind` "penalty"). If the user publishes one (the "cheat"
  action), the exchange's watchtower sweeps U_n with u_n ("exchange-penalty").
- Claim alone = the pre-signed pay-back of deposits (`refundTx`). With no exchange deposit
  that is the whole vault to the user, as before. The user's watchtower publishes the
  latest state during the window if it pays the user more than their deposit.
- Buying capacity ("capacity" action, `addCapacity` + `spliceTx`): one tx signed by both
  spends V plus exchange wallet coins into a bigger V (same scripts), re-signs exit and
  pay-back (`applySplice`), bumps `v.gen` (states from older gens can't be published) and
  signs a new state (fee 0.2% from the user's share). The exchange wallet starts with 20
  coins (`exchangeStock`); the snapshot reports the change from that.
- Cooperative settlement spends V directly with both signatures (no revocation needed).
- MuSig2 (`musig.go`): new vaults have V's internal key = MuSig2(user, exch) (sorted, x-only
  keys as even-y points; `evenKey` negates a private key whose point is odd) instead of the
  NUMS key. Settle and splice spend V through the key path (one 64-byte sig); exit request,
  pay-back and state payouts stay on the scripts, and E keeps the NUMS key. `vaultDef.musig` /
  `setMuSig2`, `OpenKeysResp.MuSig2`, `defRec.MuSig2`; old vaults rebuild without it.
  Messages: `SettleReq.UserNonce` -> `SettleResp.ExchNonce/ExchPartial`;
  `CapacityReq.UserNonce` -> `CapacityOffer.SpliceNonce/SplicePartial` ->
  `CapacityCommitReq.SplicePartial`. `musigNonce` wipes its secret after one `sign`; secret
  nonces are never saved (pending splices are dropped on load). `newVaultsMuSig2` (tests)
  makes old-style vaults. The one-program console signs with both keys (`musigBoth`).
- Hidden keys (`hidden.go`, separate programs + browser wallet, chosen when locking): the same
  rules as P2WSH scripts, so only hashes are on the chain until an output is spent, and new
  keys for every output from each side's key chain (sent once in `/v1/open/keys`):
  `V_g = <u 0/g> CHECKSIGVERIFY <x 0/g> CHECKSIG`;
  `E_g = IF <delay> CSV DROP ENDIF <u 1/g> CHECKSIGVERIFY <x 1/g> CHECKSIG` (1 = pay-back, empty = state);
  `R_n = IF <D2> CSV DROP <x 2/n> CHECKSIG ELSE SHA256 <H(r_n)> EQUALVERIFY <u 2/n> CHECKSIG ENDIF`, U_n mirrored with 3/n.
  ECDSA SIGHASH_ALL (checked strict DER + low S). No MuSig2. The user's payouts go to three new
  wallet addresses (pay, anchor, sweep: each gets at most one coin). The exchange's payouts stay
  at its Taproot wallet address. Splices pay V_{g+1}, which has new keys.

**Separate programs (work in progress)**: `split_*.go`. Message order: opening
gets the exchange's signatures on exit, pay-back and state #0 before the deposit is sent;
an order gets the exchange's signature on the user's copy first, then the user signs and
reveals u_{n-1}, then the exchange reveals r_{n-1}; a splice only swaps the old state's
secrets after it confirms (`/v1/capacity/finish`). Run as `go run . chains` (nodes, faucet,
mine on :9100), `go run . exchange` (:9200, admin page `web/exchange.html`) and
`go run . wallet` (:9300, the usual page via `walletEngine` in `split_apps.go`), plus optionally `go run . watchtower` (:9400, `split_tower.go`). ETH is in `split_eth.go` (exchange proposes a
split, wallet signs, exchange signs; settle signature only for the latest state, after
which the exchange stops trading on that vault; same rule on BTC/LTC). Swaps: `split_swap.go` (`/v1/swap` prepares
both sides, signs the buying side first and takes its price from cash; the wallet checks
prices and both splits, completes the buying side, then the selling side, which credits
the sale). No steal demo there. All three programs keep their data between runs (see
`split_save.go`); BTC/LTC RPC is on fixed ports (chains port + 1, + 2) so the others can
reconnect after the chains restart. Bitcoin signet: `split_signet.go`.

**Ethereum (`eth.go`, `CastleVault.sol`)**: both sides sign every state (nonce = state
index). Settling (`settle`) needs both signatures on a separate `settleHash`
message, signed only at settlement time for the latest state, so old trade signatures
can't close the vault early. After changing the `.sol`, recompile with the solc that
came with Hardhat (no download needed), from the `console` folder:
`node contract\compile.js %USERPROFILE%\castlekeep-eth\node_modules\solc contract`
(solc 0.8.26, optimizer 200 runs, evm cancun; writes `CastleVault.bin` and `.abi.json`).
For the quantum-resistant contract add its name:
`node contract\compile.js %USERPROFILE%\castlekeep-eth\node_modules\solc contract CastleVaultPQ`.
During the 24 h exit window `submitState` only accepts a higher nonce; `finalize`
pays the best submitted state, or refunds each side's deposit if none was submitted. The
exchange can `fund` "buying capacity" (fee 0.2% from the user's share). The user's
watchtower submits the latest state when an older one shows up, or when the user bought
more than they deposited.

**Quantum-resistant EVM vaults (`pqsig.go`, `CastleVaultPQ.sol`, `split_pq.go`)**: separate
programs and browser wallet only. Our own XMSS-like build, not a certified implementation:
WOTS+ (w=16, 67 chains of 15 keccak256 steps) one-time keys ("pages") under a Merkle tree of
height 10, so a "book" of 1,024 pages per side per vault; the contract stores each book's
32-byte key at `open` and checks every signature (state, settle, exit request) with `verify`.
Page rules: each signature takes the next page, which is saved (`saveNow`) before the
signature leaves; page 1023 (`pqExitPage`) is kept for the exit request (always the same
message); trading stops with 2 pages left; the exchange refuses a user page it has already
seen; after loading, the wallet asks `/v1/eth/pq/pages` (`pqSync`) and skips past the highest
page the exchange saw (an old backup can't reuse one). Only the coins in the vault are
covered: wallet addresses, gas and the payouts stay ECDSA.

**One account, swaps (`account.go`)**: all engines share one `*Account` for cash (tests use
`testAcct`). `/api/action` with `action: "swap"`, `chain` = coin sold, `to` = coin bought,
`sats` = amount sold, calls `swap()`. It locks both engines (sorted by chain ID), checks
both legs with `canTrade`, then calls `recordTrade` on the buying leg first and the selling
leg second. Orders use the same `canTrade`/`recordTrade` plus cash. A swap is two vault
states, not one transaction and not an atomic swap.

The UTXO engine and the ETH engine each run both parties' logic in-process: "watchtower"
functions react after each `mine` action, and the exchange `mode` is honest / offline /
malicious.

## Running on Windows (Command Prompt)

- Go is installed. `btcd.exe` and `ltcd.exe` are in `%USERPROFILE%\go\bin` (the default
  path the console looks in).
- **Do not rebuild ltcd.** `go install` for ltcd needs cgo and a C compiler, which isn't
  installed; the existing `ltcd.exe` was prebuilt.
- Hardhat is installed in `%USERPROFILE%\castlekeep-eth`. The console, the chains program and
  the tests start their own Hardhat node per EVM chain from there (`-hardhat` to change;
  `node ...\hardhat\internal\cli\bootstrap.js node --config <temp>`). A Hardhat window at 8545
  is only used with `-eth-rpc`, or by the Ethereum tests when one is already running.
- Start the console:
  ```
  cd console
  go run .
  ```
  It opens `http://127.0.0.1:8080` with all seven chains (`-chains btc,ltc,eth` for fewer).
  Each chain mines ~500 blocks / deploys the contract first (about a minute). Ctrl+C stops it
  and its nodes. Flags: `-port`, `-no-browser`, `-eth-rpc`, `-hardhat`, `-chains`.
- Run the scenario tests (the EVM ones start their own Hardhat nodes; skipped with a message
  if Hardhat isn't installed):
  ```
  cd console
  go test -v -timeout 30m
  ```
  The swap tests (`TestSwap`) need btcd, ltcd and the Ethereum node together.
  Set `CASTLEKEEP_ETH_RPC` to use another Ethereum node URL. Don't run the console and the
  tests against the same Hardhat node at the same time: both mine blocks and move its clock.

## Shell gotchas (from PowerShell)

- PowerShell's execution policy is Restricted, so `.ps1` shims fail. Use `npm.cmd` /
  `npx.cmd`. Don't change the execution policy.
- npm is v11, which blocks package install scripts unless allowed with `--allow-scripts`.
- Node v26 is installed.

## Code gotchas

- **Dependency versions matter.** `btcec/v2 v2.3.4`'s `ecdsa.SignCompact` returns a single
  value, which broke the build once. `eth.go` therefore signs with
  `github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa`. Check signatures of library calls
  against the versions pinned in `go.mod` before using them.
- btcd regtest needs ~500 blocks for Taproot; `CheckForks` is only on for btcd (ltcd can't
  report soft-fork status).
- LTC uses `chaincfg.RegressionNetParams` with HRP `rltc` for addresses only.
- The ETH engine turns automining off on the node (`evm_setAutomine false`), so nothing
  confirms until something calls `evm_mine`. Clock skips (`evm_increaseTime`) are permanent
  on that node.
- Fees are flat (`txFee = 1000` base units) on BTC/LTC.
- **btcd and ltcd delete a regtest chain every time they start** (`removeRegressionDB`).
  Kept chains therefore stay on regtest and replay `blocks.txt` with `submitblock` on start.
  Don't switch them to simnet: ltcd's simnet stops mining at block 100 with no error.
- btcd's `getblock` wants verbosity `0` (a number) for raw hex; `keepBlocks` falls back to `false`.
- rpcclient retries for ~20 s against a node that's gone; `UTXOEngine.Stop` sets `e.node = nil`
  so a second Stop doesn't hang.
- Windows Defender has flagged a `go build` copy of the console (`ck.exe`) as "potentially unwanted"
  and stopped it mid-run (the signet node kept running on its own). Use `go run .`, and stop a
  leftover node with its `stop` RPC. Don't change Defender settings.
- `Do` errors wrapped with `userErr` are shown to the user; refused transactions are
  *not* Go errors: they appear as `TxInfo.Status == "rejected"` plus a "bad" event.
- **The whole package must also build for the browser** (GOOS=js GOARCH=wasm; `go run . web`
  builds it). Terminal, process-group or other OS-only calls go behind build tags (see
  `term_*.go`, `split_start_*.go`). The wallet's and exchange's save files (`Load`, `save`)
  go through `readStored`/`writeFile`, not `os.ReadFile`/`os.WriteFile`, so the browser keeps
  them. Check with
  `$env:GOOS="js"; $env:GOARCH="wasm"; go vet .` (then clear both) from `console`. In the
  browser `js.FuncOf` callbacks must not block: `browser_js.go` answers with a Promise
  that runs a goroutine.

## Rules for changes

- Keep every scenario test passing on all three chains; run `go test` before and after.
- Explain the plan before large changes. Don't push to GitHub or delete files without asking.
- Keep comments and UI text plain and accurate. Don't claim anything is secure or audited.
