package main

// The three separate programs (Bitcoin and Litecoin for now):
//
//	go run . chains     starts the local test nodes, with a faucet and a mine button
//	go run . exchange   the exchange server: only the exchange's keys
//	go run . wallet     your wallet with the usual page: only your keys
//
// Start them in that order, each in its own Command Prompt window.
// Test networks only. Not audited.

import (
	http "castlekeep-console/nethttp"
	"encoding/hex"
	"fmt"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/btcsuite/btcd/wire"
)

// splitConfigs are the chains the separate programs support so far.
func splitConfigs() map[string]UTXOConfig {
	return map[string]UTXOConfig{"btc": btcConfig(goBin("btcd")), "ltc": ltcConfig(goBin("ltcd"))}
}

// ------------------------------------------------------------------ chains

type ChainStatus struct {
	ID, RPC, Progress string
	Ready             bool
	Network           string       // "" (private regtest) or "signet"
	Eth               *EthEndpoint // Ethereum only: node, contract and exit window
	Gateway           string       `json:",omitempty"` // Bitcoin/Litecoin: the node through the chains program (app_shared.go), e.g. /rpc/btc
	Shared            bool         `json:",omitempty"` // the chains program is on a shared server: use the gateway
	Index             bool         `json:",omitempty"` // the node has an address index, so a wallet finds coins sent to it
}
type FaucetReq struct {
	Chain  string
	Script []byte
	Addr   string // Ethereum address
	Sats   int64
}
type FaucetResp struct {
	Op  wire.OutPoint
	Amt int64
}
type MineReq struct {
	Chain string
	N     int
	Secs  int64 // Ethereum: skip the clock ahead instead
}

// waitChains waits until the chains service reports every chain ready. It
// returns the Bitcoin and Litecoin settings and RPC addresses, and each EVM
// chain's endpoint (eth, pol, base, bnb, avax) that the chains service runs.
func waitChains(url string) (map[string]UTXOConfig, map[string]string, map[string]*EthEndpoint) {
	fmt.Println("Waiting for the test chains at", url, "…")
	started, hinted := time.Now(), false
	for {
		cfgs, rpc, eps, waiting, err := readChains(url)
		if err != nil && !hinted && time.Since(started) > 10*time.Second {
			hinted = true
			fmt.Println(waitHint(url))
		}
		if err == nil && waiting == "" {
			return cfgs, rpc, eps
		}
		time.Sleep(2 * time.Second)
	}
}

// readChains asks the chains service once what waitChains waits for.
// waiting is "" once every chain is ready; until then it says which chain
// isn't, and how far it got.
func readChains(url string) (cfgs map[string]UTXOConfig, rpc map[string]string, eps map[string]*EthEndpoint, waiting string, err error) {
	var st []ChainStatus
	if err = call(url, "/chains", empty{}, &st); err != nil {
		return nil, nil, nil, "", err
	}
	if len(st) == 0 {
		return nil, nil, nil, "The chains service has no chains yet.", nil
	}
	rpc, cfgs, eps = map[string]string{}, map[string]UTXOConfig{}, map[string]*EthEndpoint{}
	for _, c := range st {
		if strings.HasPrefix(c.Progress, "Failed") {
			continue // a chain that couldn't start is left out
		}
		if isEVM(c.ID) {
			if c.Eth != nil { // (the chains program checks its node; this is in case it isn't ours)
				if id, err := strconv.ParseInt(c.Eth.ChainID, 10, 64); err == nil && mainNets[id] != "" {
					return nil, nil, nil, "", fmt.Errorf("%s is on %s's MAIN network, where coins are real. Castlekeep only runs on test networks", url, mainNets[id])
				}
			}
			eps[c.ID] = c.Eth
		} else {
			rpc[c.ID] = gatewayURL(url, c)
			cfgs[c.ID] = splitConfigs()[c.ID]
			if c.Network == "signet" {
				cfgs[c.ID] = signetConfig(goBin("btcd"))
			} else if c.Index {
				cfg := cfgs[c.ID]
				cfg.AddrIndex = true
				cfgs[c.ID] = cfg
			}
		}
		if !c.Ready && waiting == "" {
			waiting = c.ID + ": " + c.Progress
		}
	}
	return cfgs, rpc, eps, waiting, nil
}

// ------------------------------------------------------------------ exchange

type InfoReq struct{ Chain string }
type InfoResp struct {
	Price int64
	Mode  string
	Live  bool   `json:",omitempty"` // the price follows the real market (chart_prices.go)
	Note  string `json:",omitempty"` // what the price is
	Spare *int64 `json:",omitempty"` // how much of the coin it can still lock in vaults (nil: it doesn't say)
	// The fee on trades at this price, and on orders in the order book, in
	// hundredths of a percent (exchange_fee.go).
	Fee, FeeBook int64 `json:",omitempty"`
}

type XVaultView struct {
	ID, Account, Chain, Status string
	UserSats, ExchSats         int64
	States                     int
	Events                     []string
}
type XChainView struct {
	ID, Ticker, Mode string
	Price, Wallet    int64
	Address          string // public test networks: where to send coins to the exchange's wallet
	Name, Color      string // for the admin page's coin icons
	Badge            string
	Note             string // public test networks: setting up the contract
	Explorer         string // public test networks: the block explorer, for a link to Address
	Faucet           string // public test networks: a faucet to get more (faucetFor), if there is one
}

// faucetFor is a faucet for each public test network that, when checked on
// 2026-12-07, could pay the exchange's address without the address holding
// any real coins. Base's needs a free Coinbase sign-in (not checked past
// that), and Avalanche's a free Builder Hub sign-in; it pays the console's
// own wallet, so the coins then have to be sent on. Every Amoy and BNB Chain
// testnet faucet tried wanted a balance on the real network, so those have
// none. Faucets change: the admin page only links to them.
var faucetFor = map[string]string{
	"btc":  "https://bitcoinsignetfaucet.com/",
	"eth":  "https://sepolia-faucet.pk910.de/",
	"base": "https://portal.cdp.coinbase.com/products/faucet",
	"avax": "https://build.avax.network/console/primary-network/faucet",
	"sol":  "https://faucet.solana.com/",
}

// signetExplorer is a block explorer for Bitcoin's public signet.
const signetExplorer = "https://mempool.space/signet"

type XStateResp struct {
	Name     string // the exchange's own (exchange_list.go)
	Chains   []XChainView
	Vaults   []XVaultView
	Books    []XBookView
	Starter  *XStarterView  `json:",omitempty"` // public test networks: starter coins (exchange_starter.go)
	Maker    *XMakerView    `json:",omitempty"` // the exchange's own quotes and moving prices (exchange_maker.go)
	Fees     *XFeesView     // what it takes on a trade (exchange_fee.go)
	Reserves *XReservesView `json:",omitempty"` // proof of reserves (exchange_reserves.go)
	Prices   *XPricesView   `json:",omitempty"` // real-world or test prices (chart_prices.go)
	Daily    string         `json:",omitempty"` // its daily copies (app_save_daily.go)
	Announce *Announcement  `json:",omitempty"` // its message to the wallets (exchange_announce.go)
}

func (x *Exchange) info(r InfoReq) (InfoResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	note := x.priceNote(r.Chain, time.Now())
	if xe := x.evm[r.Chain]; xe != nil {
		xe.wanted = true
		return InfoResp{xe.price, xe.mode, x.feedLive(r.Chain), note, xe.spare, x.feeOn(r.Chain, false), x.feeOn(r.Chain, true)}, nil
	}
	xc, ok := x.chains[r.Chain]
	if !ok {
		return InfoResp{}, userErr("Unknown chain.")
	}
	return InfoResp{xc.price, xc.mode, x.feedLive(r.Chain), note, xc.spare, x.feeOn(r.Chain, false), x.feeOn(r.Chain, true)}, nil
}

func (x *Exchange) state(empty) (XStateResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	out := XStateResp{Name: x.name}
	for id, xc := range x.chains {
		var bal int64
		for _, u := range xc.coins {
			if a, ok := xc.c.unspent(u.op); ok {
				bal += a
			}
		}
		cv := XChainView{ID: id, Ticker: xc.cfg.Info.Ticker, Mode: xc.mode, Price: xc.price, Wallet: bal,
			Name: xc.cfg.Info.Name, Color: xc.cfg.Info.Color, Badge: xc.cfg.Info.Badge}
		if xc.cfg.Network == "signet" {
			cv.Address, cv.Explorer, cv.Faucet = address(xc.pay, &xc.cfg.Params), signetExplorer, faucetFor[id]
		}
		out.Chains = append(out.Chains, cv)
	}
	sort.Slice(out.Chains, func(i, j int) bool { return out.Chains[i].ID < out.Chains[j].ID })
	for _, v := range x.vaults {
		if len(v.states) == 0 {
			continue
		}
		st := "open"
		if v.closed != "" {
			st = v.closed
		} else if v.exiting {
			st = "exiting"
		}
		l := v.latest()
		out.Vaults = append(out.Vaults, XVaultView{v.id, v.account, v.chain, st, l.UserSats, l.ExchSats, len(v.states), v.events})
	}
	x.ethAdminView(&out)
	sort.SliceStable(out.Chains, func(i, j int) bool { return chainOrder(out.Chains[i].ID) < chainOrder(out.Chains[j].ID) })
	x.bookAdminView(&out)
	x.starterAdminView(&out)
	out.Maker = x.makerView()
	out.Fees = x.feesView(time.Now())
	rv := x.reservesAdmin()
	out.Reserves = &rv
	out.Prices = x.pricesView(time.Now())
	out.Daily = x.daily.view(x.file)
	out.Announce = x.notice
	sort.Slice(out.Vaults, func(i, j int) bool { return out.Vaults[i].ID < out.Vaults[j].ID })
	return out, nil
}

// ------------------------------------------------------------------ watchtower

// carryOn runs one regular look (f). If the program trips over something in
// it, that look ends there, it's printed once, and the next one comes as
// usual: a mistake at one vault mustn't stop the program that guards them all.
func carryOn(what string, f func()) {
	defer func() {
		p := recover()
		if p == nil {
			return
		}
		if _, ours := p.(runtime.Error); !ours {
			panic(p)
		}
		tripped.Lock()
		defer tripped.Unlock()
		if text := fmt.Sprint(p); tripped.last[what] != text {
			tripped.last[what] = text
			fmt.Printf("A mistake in the program (%s): %v. It carries on.\n%s\n", what, p, debug.Stack())
		}
	}()
	f()
}

var tripped = struct {
	sync.Mutex
	last map[string]string
}{last: map[string]string{}}

// ------------------------------------------------------------------ wallet

// walletEngines makes the page's engines for each chain the wallet uses. On
// a private test chain a new wallet first gets test coins from the faucet;
// on a public test network say passes on where to send faucet coins.
func walletEngines(w *Wallet, cfgs map[string]UTXOConfig, eps map[string]*EthEndpoint, chains string, loaded bool, say func(string)) []Engine {
	var engines []Engine
	for _, id := range []string{"btc", "ltc"} {
		if _, ok := cfgs[id]; !ok {
			continue
		}
		we := &walletEngine{w: w, id: id, info: cfgs[id].Info, chains: chains}
		we.info.Model = "Separate programs: your wallet holds only your keys and checks every signature from the exchange server. " + we.info.Model
		we.info.DualFund, we.info.TestCash = true, true
		if cfgs[id].Network == "signet" {
			say(fmt.Sprintf("Signet: send coins to your wallet at %s (from a public signet faucet). Once coins arrive the page shows a new address; this one keeps working.", w.Address(id)))
		} else if loaded {
			// its coins are in the saved file
		} else if err := we.Do(ActionReq{Action: "faucet"}); err == nil {
			we.Do(ActionReq{Action: "faucet"})
			we.Do(ActionReq{Action: "mine", N: 1})
		}
		engines = append(engines, we)
	}
	for _, c := range evmAll() {
		if eps[c.ID] == nil {
			continue
		}
		ee := &walletEthEngine{w: w, id: c.ID, info: evmConfig(c, "", "", "").Info, chains: chains}
		if eps[c.ID].Public {
			ee.info = publicInfo(c, eps[c.ID].ExitDelay)
		}
		ee.info.Model = "Separate programs: your wallet holds only your " + c.Name + " key and checks the exchange's signature on every state. " + ee.info.Model
		if ee.info.Public {
			say(fmt.Sprintf("%s: send test %s to your wallet at %s (from a faucet for %s).", ee.info.Name, c.Ticker, w.EthAddress(c.ID), c.Network))
		} else if loaded && w.EthBalance(c.ID) >= unit {
			// funded on an earlier run
		} else if ee.Do(ActionReq{Action: "faucet"}) == nil {
			ee.Do(ActionReq{Action: "faucet"})
		}
		engines = append(engines, ee)
	}
	for _, e := range engines {
		if ee, ok := e.(*walletEthEngine); ok && w.evm[usdOn(ee.id)] != nil {
			engines = append(engines, &walletEthEngine{w: w, id: usdOn(ee.id), info: usdInfo(ee.info), chains: chains}) // vault_dollars.go
		}
	}
	return engines
}

// walletHandler is the wallet's page and the API behind it, for these
// engines. It also starts the wallet's clock: its watchtower, order fills
// and the separate watchtower's updates run on every tick.
func walletHandler(w *Wallet, engines []Engine) http.Handler {
	go func() {
		for range time.Tick(2 * time.Second) {
			carryOn("the wallet", w.Tick)
		}
	}()
	return &exchangePages{w: w, engines: engines, pages: map[string]http.Handler{}} // wallet_exchanges.go
}

// pageMux is the page and its API for one exchange. What isn't about one
// exchange (the backup, history, alerts...) is the first one's.
func pageMux(w *Wallet, engines []Engine) http.Handler {
	f := w.first()
	account := func() AccountView {
		v := w.accountAt(engines)
		f.noteValue(v) // the value chart (wallet_history.go); not without a price or while an amount isn't known
		return v
	}
	swapFn := func(from, to Engine, sats int64) error {
		if to == nil {
			return userErr("Unknown chain.")
		}
		return w.Swap(from.Info().ID, to.Info().ID, sats)
	}
	mux := consoleMux(engines, account, swapFn)
	mux.HandleFunc("/api/exchanges", exchangesAPI(w))      // wallet_exchanges.go
	mux.HandleFunc("/api/backup", backupAPI(f))            // watchtower_backup.go
	mux.HandleFunc("/api/reserves", reservesAPI(w))        // exchange_reserves.go
	mux.HandleFunc("/api/candles", candlesAPI(w))          // chart_prices.go
	mux.HandleFunc("/api/markets", marketsAPI(w))          // chart_markets.go
	mux.HandleFunc("/api/alerts", alertsAPI(f))            // wallet_alerts.go
	mux.HandleFunc("/api/history", historyAPI(f, account)) // wallet_history.go
	mux.HandleFunc("/api/notices", noticesAPI(f))          // wallet_notices.go
	mux.HandleFunc("/api/orders", myOrdersAPI(w))          // wallet_orders.go
	mux.HandleFunc("/api/favourites", favouritesAPI(f))    // chart_markets.go
	mux.HandleFunc("/api/user", userAPI(f))                // watchtower_accounts.go
	mux.HandleFunc("/api/send", sendAPI(w))                // wallet_send.go
	mux.HandleFunc("/api/friends", friendsAPI(f))          // wallet_friends.go
	mux.HandleFunc("/api/watchers", watchersAPI(f))        // wallet_watchers.go
	mux.HandleFunc("/api/lookout", func(rw http.ResponseWriter, _ *http.Request) { writeJSON(rw, f.Lookout()) })
	mux.HandleFunc("/api/buy", buyAPI(w))           // wallet_buy.go
	mux.HandleFunc("/api/regular", regularAPI(w))   // wallet_regular.go
	mux.HandleFunc("/api/announce", announceAPI(w)) // exchange_announce.go
	mux.HandleFunc("/api/qr", qrAPI)                // watchtower_twostep_qr.go
	return mux
}

// walletEngine lets the usual page drive the separate wallet program.
type walletEngine struct {
	w      *Wallet
	id     string
	info   ChainInfo
	chains string
	eventLog
	copied   int     // vault events already copied into the log
	copiedOf *wVault // whose Events they are

	good   Snapshot // the last one the node answered everything for
	goodAt time.Time
}

func (e *walletEngine) Info() ChainInfo     { return e.info }
func (e *walletEngine) Start()              {}
func (e *walletEngine) Stop()               {}
func (e *walletEngine) UseAccount(*Account) {}

func (e *walletEngine) Do(r ActionReq) error {
	defer e.w.Save()
	w := e.w
	var err error
	ok := ""
	var before, got int64 // for the history (wallet_history.go)
	if r.Action == "settle" || r.Action == "exit" || r.Action == "claim" {
		before, _, _, _, _ = w.Vault(e.id)
	}
	if err := w.feeShown(e.id, r); err != nil { // exchange_fee.go
		e.add(e.height(), "bad", "Refused", err.Error(), "")
		return err
	}
	switch r.Action {
	case "speedup":
		ok, err = w.SpeedUp(e.id)
	case "send":
		var q SendQuote
		if q, err = w.Send(SendReq{Chain: e.id, Address: r.Address, Sats: r.Sats, All: r.All, Pays: r.Pays, Trust: r.Trust, Text: r.Text, Tell: r.Tell, Code: r.Code}, true); err == nil {
			ok = sendText(q, e.info.Ticker, map[bool]string{true: "It confirms in the next block (about 10 minutes).", false: "Mine a block to confirm it."}[e.info.Signet])
		}
	case "starter":
		if got, err = w.Starter(e.id); err == nil {
			ok = "Received " + fmtCoin(got, e.info.Ticker) + " of starter coins from the server. They can be locked once they're in a block"
			if e.info.Signet {
				ok += " (about 10 minutes)"
			}
		}
	case "faucet":
		if e.info.Signet {
			var got int64
			if got, err = w.CheckCoins(e.id); err == nil && got == 0 {
				err = userErr("Nothing new has arrived at %s yet. Coins from a faucet show up within a few seconds; they confirm in the next block (about 10 minutes).", w.Address(e.id))
			} else if err == nil {
				ok = "Found " + fmtCoin(got, e.info.Ticker) + " sent to your address"
			}
			break
		}
		var f FaucetResp
		if err = call(e.chains, "/faucet", FaucetReq{Chain: e.id, Script: w.WalletScript(e.id), Sats: unit}, &f); err == nil {
			w.AddCoins(e.id, f.Op, f.Amt)
			ok = "Received 1 test " + e.info.Ticker
		}
	case "mine":
		if err = call(e.chains, "/mine", MineReq{Chain: e.id, N: r.N}, nil); err == nil {
			w.tickExchanges() // let the exchange's watchtower look now
			w.Tick()
			ok = fmt.Sprintf("Mined %d block(s)", r.N)
		}
	case "lock":
		if r.Hidden {
			if err = w.OpenHidden(e.id, r.Sats); err == nil {
				ok = "Locked " + fmtCoin(r.Sats, e.info.Ticker) + " into a hidden-key vault. The exchange signed the exit request and pay-back before the deposit was sent"
			}
		} else if err = w.Open(e.id, r.Sats); err == nil {
			ok = "Locked " + fmtCoin(r.Sats, e.info.Ticker) + ". The exchange signed the exit request and pay-back before the deposit was sent"
		}
	case "order":
		if r.Side == "sell" && isUSD(r.To) {
			ok, err = w.SellToDollars(e.id, r.To, r.Sats, r.Price)
		} else if err = w.OrderAt(e.id, r.Side, r.Sats, r.Price); err == nil {
			ok = "Order filled: " + r.Side + " " + fmtCoin(r.Sats, e.info.Ticker) + ". Signatures and secrets checked"
		}
	case "settle":
		if err = w.Settle(e.id); err == nil {
			ok = "Settled: your share is on its way to your wallet"
		}
	case "exit":
		if err = w.Exit(e.id); err == nil {
			ok = "You broadcast the exit request"
		}
	case "claim":
		if err = w.Claim(e.id); err == nil {
			ok = "You claimed alone: deposits paid back"
		}
	case "capacity":
		if err = w.Capacity(e.id, r.Sats); err == nil {
			ok = "The exchange is adding " + fmtCoin(r.Sats, e.info.Ticker) + ". " + map[bool]string{true: "It confirms in the next block (about 10 minutes)", false: "Mine a block to confirm it"}[e.info.Signet]
		}
	case "cheat":
		if err = w.Cheat(e.id); err == nil {
			ok = "You published an older state"
		}
	case "cash":
		if _, err = w.AddCash(); err == nil {
			ok = "Added $10,000 of test cash on the exchange"
		}
	case "mode":
		if err = w.Admin(e.id, r.Mode, 0); err == nil {
			ok = "Exchange is now " + r.Mode
		}
	case "price":
		err = w.Admin(e.id, "", r.Price)
	case "watchtower":
		w.watchtowerOn(r.On)
		ok = map[bool]string{true: "Your watchtower is on", false: "Your watchtower is off"}[r.On]
	case "steal":
		err = userErr("In the separate programs the exchange's keys live in the exchange server, so the wallet can't make it try. The one-program console has this demo.")
	default:
		var handled bool
		if ok, err, handled = w.buyAction(e.id, e.info.Ticker, r); !handled {
			err = userErr("Unknown action.")
		}
	}
	h := e.height()
	if err != nil {
		e.add(h, "bad", map[bool]string{true: "Not finished yet", false: "Refused"}[isUnfinished(err)], err.Error(), "")
		return err
	}
	if ok != "" {
		e.add(h, "ok", ok, "", "")
	}
	switch r.Action {
	case "lock", "capacity":
		w.NoteEvent(r.Action, e.id, r.Sats, 0)
	case "settle", "exit", "claim":
		w.NoteEvent(r.Action, e.id, before, 0)
		w.buyOver(e.id, r.Action)
	case "starter":
		w.NoteEvent("starter", e.id, got, 0)
	}
	return nil
}

func (e *walletEngine) height() int64 {
	e.w.mu.Lock()
	defer e.w.mu.Unlock()
	return e.w.chains[e.id].c.height()
}

func (e *walletEngine) Snapshot() Snapshot {
	s := Snapshot{Chain: e.info, Available: true, Ready: true, Progress: "Ready", Watchtower: e.w.WT, HasUserWT: true, Txs: []*TxInfo{}, Exchange: e.w.url()}
	var info InfoResp
	if err := e.w.look("/v1/info", InfoReq{e.id}, &info); err == nil {
		s.Price, s.Mode, s.PriceLive, s.PriceNote = info.Price, info.Mode, info.Live, info.Note
		if s.Fee, s.FeeBook = info.Fee, info.FeeBook; isUSD(e.id) {
			s.Fee, s.FeeBook = 0, 0
		}
	} else {
		s.ExchDown = e.w.downText(err)
	}
	var cr CashResp
	if e.w.look("/v1/cashbalance", CashReq{e.w.Account}, &cr) == nil {
		s.CashCents = cr.CashCents
	}
	s.Who, s.Book = e.w.Name, e.w.bookSnapshot(e.id)
	s.Starter = e.w.starterView(e.id, e.info.Signet)
	s.HiddenReady, s.CanSend = true, true
	if e.info.Signet || e.w.findsCoins(e.id) {
		s.ReceiveAddr = e.w.Address(e.id)
	}
	e.w.mu.Lock()
	defer e.w.mu.Unlock()
	s.Tower, s.Unfinished = e.w.towerNote(e.id), e.w.unfinishedNote(e.id)
	s.CanBuy, s.Buy = true, e.w.buyView(e.id)
	wc := e.w.chains[e.id]
	s.Height = wc.c.height()
	s.Bumpable, s.FeeNote = len(wc.bumpable()), wc.c.feeNote()
	lockVB := int64(childOverheadB + childOutputVB)
	silent := s.Height == 0 // the node didn't answer
	if mp, err := wc.c.rpc.GetRawMempool(); err == nil {
		s.Mempool = len(mp)
	}
	for _, u := range wc.coins {
		if wc.spent[u.op] {
			continue // spent by a transaction still waiting for a block
		}
		r, err := wc.c.rpc.GetTxOut(&u.op.Hash, u.op.Index, true)
		silent = silent || err != nil
		if err != nil || r == nil {
			continue
		}
		if r.Confirmations > 0 {
			s.WalletSats += u.amt
			lockVB += inputVB(wc.scriptOf(u))
		} else {
			s.WalletPend += u.amt
		}
		if string(wc.scriptOf(u)) == string(wc.pay) {
			s.TaprootSats += u.amt
		}
	}
	// The most one deposit can lock: every confirmed coin, less the fee for
	// spending them all (chain_btc_fees.go). The page's Max button uses it.
	if s.WalletSats > 0 {
		s.MaxLock = max(0, s.WalletSats-wc.c.feeFor(lockVB))
	}
	s.Earlier = e.w.oldNote(wc)
	if v := wc.vault; v != nil {
		if e.copiedOf != v { // a new vault: its steps start at the beginning
			e.copied, e.copiedOf = 0, v
		}
		for ; e.copied < len(v.Events); e.copied++ {
			e.add(s.Height, "sign", v.Events[e.copied], "", "")
		}
		s.Vault = e.vaultView(wc, v, s.Height)
	}
	s.Events = e.shown()
	if silent { // keep showing your coins as they were, not as zero
		g := e.good
		if g.Height > 0 {
			s.Height, s.Mempool, s.WalletSats, s.WalletPend, s.TaprootSats, s.MaxLock = g.Height, g.Mempool, g.WalletSats, g.WalletPend, g.TaprootSats, g.MaxLock
			if s.Vault != nil && g.Vault != nil {
				s.Vault = g.Vault
			}
		}
		if e.goodAt.IsZero() {
			e.goodAt = time.Now()
		}
		s.NodeDown = nodeDown(e.info.Name, time.Since(e.goodAt))
		return s
	}
	e.good, e.goodAt = s, time.Now()
	return s
}

func (e *walletEngine) vaultView(wc *wChain, v *wVault, height int64) *VaultView {
	c, g, l := wc.c, v.gen(), v.latest()
	var exitG *vgen // which vault output an exit was requested from
	for i, gg := range v.gens {
		if c.isSeen(gg.exitTx) {
			exitG = gg
			if s := lastOfGen(v.states, i); s != nil {
				g, l = gg, s // (an earlier one, if the last buying capacity never got to the chain: sendExit)
			}
		}
	}
	vv := &VaultView{Locked: g.vaultAmt, UserSats: l.UserSats, ExchSats: l.ExchSats, BestState: -1,
		ClockTotal: v.def.delay, Revocation: true, PenaltyDelay: v.def.d2, PublishedState: -1,
		PublishedBy: v.publishedBy, SweepKind: v.sweepKind, CloseKind: v.closed,
		UserDeposit: g.userDep, ExchDeposit: g.exchDep, ExitSent: v.exitSent,
		FundPending: v.spliceTx != nil && g == v.gen() && c.confs(v.spliceTx) == 0,
		Scripts:     v.def.scriptsView(g), Hidden: v.def.hidden}
	if v.published != nil {
		vv.PublishedState = v.published.Index
	}
	vv.Address = address(v.def.vaultScript(g.num), &wc.cfg.Params)
	for _, st := range v.states {
		sv := StateView{Index: st.Index, Label: st.Label, UserSats: st.UserSats, ExchSats: st.ExchSats, RevHash: hex.EncodeToString(st.rHash)}
		if st.revoked && st.rSecret != nil {
			sv.Secret = hex.EncodeToString(st.rSecret)
		}
		vv.States = append(vv.States, sv)
	}
	// Status, from the chain as this wallet sees it.
	exitConfs := int64(0)
	if exitG != nil {
		vv.ExitSent = true
		if exitConfs = c.confs(exitG.exitTx); exitConfs > 0 {
			left := v.def.delay - exitConfs
			if left < 0 {
				left = 0
			}
			vv.ClockStarted, vv.ClockDone, vv.ClockReady = true, v.def.delay-left, left == 0
		}
	}
	if v.closeTx != nil {
		vv.CloseTxid = v.closeTx.TxHash().String()
	}
	fundConfs, _ := c.seen(g.vaultOut.Hash)
	switch {
	case v.closed != "" && v.closeTx != nil && c.confs(v.closeTx) > 0:
		vv.Status = "closed"
	case v.closed != "":
		vv.Status = "closing"
	case fundConfs == 0 || vv.FundPending:
		vv.Status = "funding"
	case exitG != nil && exitConfs == 0:
		vv.Status = "exit_pending"
	case exitG != nil && vv.ClockReady:
		vv.Status = "ready"
	case exitG != nil:
		vv.Status = "exit_window"
	default:
		vv.Status = "open"
	}
	return vv
}

// rememberContract saves the contract address once the engine is ready, so
// the next run uses the same contract.
func rememberContract(ee *EthEngine, file string) {
	for !ee.Snapshot().Ready {
		if ee.Snapshot().InitErr != "" {
			return
		}
		time.Sleep(time.Second)
	}
	ep := ee.Endpoint()
	if err := saveContract(file, evmContracts{ep.Contract, ep.PQContract, ep.USDContract, ep.OldContract, ep.OldPQ}); err != nil {
		fmt.Println("Couldn't save the contract address:", err)
	}
}
