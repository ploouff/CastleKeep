package main

// The exchange as a separate program (Bitcoin and Litecoin). It holds only
// the exchange's keys, its wallet, prices and the cash ledger. It never sees
// the user's private keys: it checks every signature the wallet sends, and
// reads the chain itself to react to exits.
//
// Test networks only. Not audited.

import (
	"bytes"
	http "castlekeep-console/nethttp"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr/musig2"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
)

type xChain struct {
	id       string
	cfg      UTXOConfig
	c        *chainConn
	key      *btcec.PrivateKey // the exchange's wallet key
	pay      []byte
	coins    []utxo
	price    int64
	mode     string                 // honest, offline, malicious
	lastScan time.Time              // signet: last look for coins sent to the exchange
	spent    map[wire.OutPoint]bool // coins this exchange spent in transactions that may still be waiting for a block
	spare    *int64                 // what it can still add to vaults, as last looked up (spareLook)
	spareAt  time.Time

	// the round of looking at the vaults (app_look_ahead.go)
	looked int64           // the block at which every vault was last looked at
	due    map[string]bool // the vaults looked at this round (nil: the node didn't answer)
	down   bool            // it didn't answer the last round
	turn   turns
}

// spendable: the coin is unspent and not already spent by one of the
// exchange's own transactions that is still waiting for a block (the node's
// gettxout only sees spends once they're in a block).
func (xc *xChain) spendable(op wire.OutPoint) bool {
	if xc.spent[op] {
		return false
	}
	return xc.c.stillThere(op)
}

// markSpent remembers the coins tx spends (see spendable).
func (xc *xChain) markSpent(tx *wire.MsgTx) {
	if xc.spent == nil {
		xc.spent = map[wire.OutPoint]bool{}
	}
	for _, in := range tx.TxIn {
		xc.spent[in.PreviousOutPoint] = true
	}
}

// pruneSpent forgets marked coins the node itself now shows as spent.
func (xc *xChain) pruneSpent() {
	for op := range xc.spent {
		if xc.c.spent(op) {
			delete(xc.spent, op)
		}
	}
}

type xVault struct {
	id, account, chain string
	key                *btcec.PrivateKey // this vault's signing key
	def                *vaultDef
	gens               []*vgen
	states             []*pstate
	opened             bool // the wallet sent its signatures; the deposit may follow
	pend               *xPending
	spliceTx           *wire.MsgTx // the latest splice, if any
	spliceFinished     bool
	settleTx           *wire.MsgTx
	settling           bool // a settlement was signed: no more trades, or the old split could be settled later

	// after an exit
	published   *pstate
	publishedBy string
	closed      string // "settled", "claimed", "published"
	closeSure   bool   // and what closed it is in a block
	exiting     bool   // an exit request was seen (for the admin page)
	regained    bool   // what it paid the exchange is among its coins again (regain); saved
	sweepKind   string
	events      []string

	// offers the wallet gave up on (vault_finish.go): the exchange had signed
	// the user's copy, so the wallet handed over its secret for each. Kept
	// with the secret in case one is published after all.
	dropped []*pstate

	// its record in the file (app_save.go)
	rec     *xVaultRec
	mark    vaultMark
	touched bool // asked for since the record was made

	putBack bool // the exchange's file was an older copy, and the wallet hasn't shown what it has yet (app_put_back.go); saved
}

type xPending struct {
	leg       *fillLeg // the order book fill it's for, if any: done once the trade is recorded
	kind      string   // "order" or "splice"
	side      string
	sats      int64
	cost      int64 // the cash it moves, with the fee in it
	fee       int64
	after     string // it comes after this sale, which pays for it (newSale, vault_swap.go); "" once that's signed
	sale      string // it is that sale
	at        time.Time
	st        *pstate
	gen       *vgen
	splice    *wire.MsgTx
	fetch     txscript.PrevOutputFetcher
	spliceSig []byte
	// MuSig2 vaults: the splice's key-path signing (no secret nonce is kept)
	ks                   *keySpend
	xPartial             *musig2.PartialSignature
	userNonce, exchNonce []byte
}

// Exchange is the exchange server's state.
type Exchange struct {
	mu        sync.Mutex
	id, name  string // what it calls itself (exchange_list.go); saved
	chains    map[string]*xChain
	vaults    map[string]*xVault
	cash      map[string]int64 // account -> cents
	tamper    bool             // tests only: corrupt the next signature sent to the wallet
	evm       map[string]*xEth // EVM chains by ID (eth, pol, base, bnb, avax)
	books     map[string]*book
	orderSeq  int
	putBackAt int64     // it was started from a daily copy made then (app_put_back.go)
	firing    bool      // fireTriggers is running (exchange_book.go)
	tidied    time.Time // when finished orders were last cleared out (tidyBooks)

	// saving (app_save.go)
	rounds        sync.Mutex // Tick: one at a time
	file, saveErr string
	saved         *xParts       // what's in the file and its changes (app_save.go)
	log           changeLog     // app_save_changes.go
	notice        *Announcement // the operator's message to the wallets (exchange_announce.go); saved
	contact       string        // who runs the server, and how to reach them (exchange_announce.go); saved
	seal          *sealKey      // password for the file (app_save_password.go); nil: plain text
	kept          xSave         // saved chains this run doesn't use, written back unchanged

	// shared mode (app_shared.go): other people's wallets over the internet
	shared     bool
	adminToken string            // saved
	acctKeys   map[string]string // account -> its key (x-only, hex), from its first signed request; saved
	seen       map[string]int64  // signatures already used -> when
	guard      *guard            // limits (app_limits.go)
	odd        oddLog            // what it refused lately (app_odd.go)
	tell       teller            // messages to the operator (app_tell.go); the address saved
	beat       atomic.Int64      // when Tick last finished (Unix seconds)

	starter starterCfg // starter coins for new wallets (exchange_starter.go); saved
	firsts  []firstPay // first coins sold lately (exchange_first.go); saved
	fees    feeCfg     // what it takes on a trade (exchange_fee.go); saved
	maker   makerCfg   // the exchange's own quotes and moving prices (exchange_maker.go); saved

	cashSeq       map[string]int64     // account -> how many times its cash changed (exchange_reserves.go); saved
	reserves      reservesCfg          // proof of reserves snapshots (exchange_reserves.go); saved
	daily         dailyCopies          // daily copies of its file (app_save_daily.go)
	stats         map[string]*dayStats // trades and active wallets per UTC day (exchange_health.go); saved
	health        healthState          // the admin page's health panel (exchange_health.go)
	feed          feedCfg              // real-world prices (chart_prices.go); the setting saved
	tamperSwapBuy bool                 // tests: a bad signature from swapBuy, once
	swapHook      func()               // tests: runs at the start of each swap (x.mu held)

	countHook func()               // tests: runs whenever a trade is counted (x.mu held)
	candles   map[string]candleSet // price history per coin (chart_prices.go); saved in candles.json
	pace      pace                 // how many wallets are open (exchange_page.go)
	saveAsked atomic.Uint64        // saveSoon: how many have asked for a save,
	saveDone  uint64               // and how many of those are in the file
	histFrom  map[string]int64     // per coin: the price source has no history before this (saved with the candles)
}

// NewExchange connects to each chain's node. rpc maps chain id to the
// node's RPC address.
func NewExchange(cfgs map[string]UTXOConfig, rpc map[string]string) (*Exchange, error) {
	x := &Exchange{id: newID() + newID(), name: firstExchange, chains: map[string]*xChain{}, vaults: map[string]*xVault{}, cash: map[string]int64{},
		acctKeys: map[string]string{}, seen: map[string]int64{}}
	for id, cfg := range cfgs {
		c, err := dialChain(rpc[id])
		if err != nil {
			return nil, err
		}
		k, _ := btcec.NewPrivateKey()
		x.chains[id] = &xChain{id: id, cfg: cfg, c: c, key: k, pay: walletScript(k), price: cfg.DefaultPrice, mode: "honest"}
	}
	return x, nil
}

// WalletScript is where test coins for the exchange's own wallet go.
func (x *Exchange) WalletScript(chain string) []byte { return x.chains[chain].pay }

// AddCoins records a coin paid to the exchange's wallet.
func (x *Exchange) AddCoins(chain string, op wire.OutPoint, amt int64) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.chains[chain].coins = append(x.chains[chain].coins, utxo{op, amt, x.chains[chain].pay})
}

func (x *Exchange) Handler() http.Handler {
	m := http.NewServeMux()
	m.Handle("/v1/open/keys", authed(x, x.openKeys))
	m.Handle("/v1/open/start", authed(x, x.openStart))
	m.Handle("/v1/open/finish", authed(x, x.openFinish))
	m.Handle("/v1/order", authed(x, x.order))
	m.Handle("/v1/order/commit", authed(x, x.commit))
	m.Handle("/v1/order/drop", authed(x, x.drop)) // vault_finish.go
	m.Handle("/v1/settle", authed(x, x.settle))
	m.Handle("/v1/vault/look", authed(x, x.lookVault)) // wallet_catchup.go
	m.Handle("/v1/vault/show", authed(x, x.show))      // app_put_back.go
	m.Handle("/v1/capacity", authed(x, x.capacity))
	m.Handle("/v1/capacity/commit", authed(x, x.capacityCommit))
	m.Handle("/v1/capacity/finish", authed(x, x.capacityFinish))
	m.Handle("/v1/cash", authed(x, x.addCash))
	m.Handle("/v1/cashbalance", authed(x, x.cashBalance))
	m.Handle(pagePath, authed(x, x.page)) // several of the page's reads at once (exchange_page.go)
	m.Handle("/v1/admin", adminOnly(x.adminOK, handle(x.admin)))
	m.Handle("/v1/eth/info", authed(x, x.ethInfo))
	m.Handle("/v1/eth/open", authed(x, x.ethOpen))
	m.Handle("/v1/eth/order", authed(x, x.ethOrder))
	m.Handle("/v1/eth/commit", authed(x, x.ethCommit))
	m.Handle("/v1/eth/capacity", authed(x, x.ethCapacity))
	m.Handle("/v1/eth/capacity/offer", authed(x, x.ethCapacityOffer))
	m.Handle("/v1/eth/settle", authed(x, x.ethSettle))
	m.Handle("/v1/eth/pq/book", authed(x, x.ethBook))
	m.Handle("/v1/eth/pq/pages", authed(x, x.ethPages))
	m.Handle("/v1/swap", authed(x, x.swap))
	m.Handle("/v1/swap/buy", authed(x, x.swapBuy))
	m.Handle("/v1/book/place", authed(x, x.place))
	m.Handle("/v1/book/cancel", authed(x, x.cancel))
	m.Handle("/v1/book", authed(x, x.bookView))
	m.Handle("/v1/fills/next", authed(x, x.nextFill))
	m.Handle("/v1/info", authed(x, x.info))
	m.Handle("/v1/starter/info", authed(x, x.starterInfo))
	m.Handle("/v1/starter", x.starterHandler())
	m.Handle("/v1/first/info", authed(x, x.firstInfo))
	m.Handle("/v1/first", authed(x, x.first))
	m.Handle("/v1/admin/starter", adminOnly(x.adminOK, handle(x.starterSet)))
	m.Handle("/v1/admin/fees", adminOnly(x.adminOK, handle(x.setFees)))
	m.Handle("/v1/admin/maker", adminOnly(x.adminOK, handle(x.makerSet)))
	m.Handle("/v1/admin/reserves", adminOnly(x.adminOK, handle(x.reservesSet)))
	m.Handle("/v1/admin/prices", adminOnly(x.adminOK, handle(x.pricesSet)))
	m.Handle("/v1/admin/health", adminOnly(x.adminOK, handle(x.healthView))) // exchange_health.go
	m.Handle("/v1/admin/newlink", adminOnly(x.adminOK, handle(x.newLink)))   // app_odd.go
	m.Handle("/v1/admin/tell", adminOnly(x.adminOK, handle(x.tellSet)))      // app_tell.go
	// Public and unsigned, like the reserves: the price history is the same for everyone.
	m.Handle(aboutPath, handle(func(empty) (AboutResp, error) { return x.About(), nil })) // exchange_list.go
	m.Handle(candlesPath, handle(x.candlesView))
	m.Handle(marketsPath, handle(x.markets))
	m.Handle(announcePath, handle(x.announced)) // exchange_announce.go
	m.Handle("/v1/admin/announce", adminOnly(x.adminOK, handle(x.announceSet)))
	m.Handle("/v1/admin/contact", adminOnly(x.adminOK, handle(x.contactSet)))
	m.HandleFunc(reservesPath, func(w http.ResponseWriter, r *http.Request) { writeJSON(w, x.Reserves()) }) // public: anyone may look
	m.Handle(reservesProof, authed(x, x.reservesProofFor))
	m.Handle("/v1/state", adminOnly(x.adminOK, handle(x.state)))
	m.Handle("/v1/tick", adminOnly(x.adminOK, handle(func(empty) (empty, error) { x.Tick(); return empty{}, nil })))
	// Save after every request (only writes when something changed).
	return watchOdd(&x.odd, perAddress(x.limits, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.ServeHTTP(w, r)
		if noSave(r.URL.Path) {
			return
		}
		x.saveSoon()
	})))
}

// saveSoon returns once what's known now is in the file. Requests that end
// while another one is being saved share the next save, instead of each
// writing its own.
func (x *Exchange) saveSoon() {
	n := x.saveAsked.Add(1)
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.saveDone < n {
		x.save()
	}
}

func (x *Exchange) cashBalance(r CashReq) (CashResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	return CashResp{CashCents: x.cash[r.Account], Seq: x.cashSeq[r.Account], Hold: x.cashReserved(r.Account) + x.cashHeld(r.Account, "", false)}, nil
}

func (v *xVault) log(f string, a ...any) { v.events = append(v.events, fmt.Sprintf(f, a...)) }
func (v *xVault) gen() *vgen             { return v.gens[len(v.gens)-1] }
func (v *xVault) latest() *pstate        { return v.states[len(v.states)-1] }

func (x *Exchange) vault(id string) (*xVault, *xChain, error) {
	v, ok := x.vaults[id]
	if !ok {
		return nil, nil, userErr("Unknown vault.")
	}
	xc := x.chains[v.chain]
	if xc.down {
		return nil, nil, downErr(fmt.Sprintf("The exchange can't reach its %s node right now. It tries again every few seconds.", xc.cfg.Info.Name))
	}
	v.touched = true
	return v, xc, nil
}

func newID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// ------------------------------------------------------------------ opening

func (x *Exchange) openKeys(r OpenKeysReq) (OpenKeysResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	xc, ok := x.chains[r.Chain]
	if !ok {
		return OpenKeysResp{}, userErr("Unknown chain.")
	}
	if xc.mode == "offline" {
		return OpenKeysResp{}, userErr("The exchange is offline.")
	}
	if err := x.vaultRoom(r.Account); err != nil {
		return OpenKeysResp{}, err
	}
	if !payable(r.UserPay) {
		return OpenKeysResp{}, userErr("Your payout address isn't one the vault can pay (SegWit or Taproot).")
	}
	k, _ := btcec.NewPrivateKey()
	var def *vaultDef
	var err error
	resp := OpenKeysResp{ExchPay: xc.pay}
	if r.Hidden {
		// Hidden keys (vault_btc_hidden.go): k only seeds this vault's key chain.
		c, err := privateChain(k)
		if err != nil {
			return OpenKeysResp{}, err
		}
		if def, err = newHiddenDef(r.UserChain, c.public(), r.UserPay, r.UserAnchor, r.UserSweep, xc.pay, xc.cfg.ExitDelay, xc.cfg.PenaltyDelay); err != nil {
			return OpenKeysResp{}, userErr("%v", err)
		}
		resp.Hidden, resp.ExchChain = true, c.public()
	} else {
		if def, err = newVaultDef(r.UserPub, xonly(k), r.UserPay, xc.pay, xc.cfg.ExitDelay, xc.cfg.PenaltyDelay); err != nil {
			return OpenKeysResp{}, userErr("%v", err)
		}
		def.anchors = true
		if err := def.setMuSig2(newVaultsMuSig2); err != nil {
			return OpenKeysResp{}, err
		}
		resp.ExchPub, resp.MuSig2 = xonly(k), def.musig
	}
	def.noDust, resp.NoDust = r.NoDust, r.NoDust
	v := &xVault{id: newID(), account: r.Account, chain: r.Chain, key: k, def: def}
	x.vaults[v.id] = v
	resp.VaultID, resp.Delay, resp.D2, resp.Anchors = v.id, def.delay, def.d2, def.anchors
	return resp, nil
}

func (x *Exchange) openStart(r OpenStartReq) (OpenStartResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	v, xc, err := x.vault(r.VaultID)
	if err != nil {
		return OpenStartResp{}, err
	}
	if xc.mode == "offline" {
		return OpenStartResp{}, userErr("The exchange is offline.")
	}
	if len(v.gens) > 0 {
		return OpenStartResp{}, userErr("This vault is already set up.")
	}
	if r.Amt < 100_000 {
		return OpenStartResp{}, userErr("Lock at least 0.001.")
	}
	g := v.def.buildGen(0, r.FundOut, r.Amt, r.Amt, 0)
	rs, rh := newSecret()
	st, err := v.def.buildState(g, 0, 0, "Opening balance", r.Amt, 0, rh, r.UHash)
	if err != nil {
		return OpenStartResp{}, userErr("%v", err)
	}
	st.rSecret = rs
	g.exitSigX = v.def.vaultPath(g).sign(g.exitTx, v.key)
	g.refundSigX = v.def.refundPath(g).sign(g.refundTx, v.key)
	st.exchSigU = v.def.statePath(g).sign(st.utx, v.key)
	v.gens, v.states = []*vgen{g}, []*pstate{st}
	return OpenStartResp{ExitSig: g.exitSigX, RefundSig: g.refundSigX, RHash: rh, ExchSigU: x.maybeTamper(st.exchSigU)}, nil
}

func (x *Exchange) openFinish(r OpenFinishReq) (empty, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	v, xc, err := x.vault(r.VaultID)
	if err != nil || len(v.gens) == 0 {
		return empty{}, userErr("Unknown vault.")
	}
	g, st := v.gen(), v.latest()
	if !v.def.vaultPath(g).userOK(g.exitTx, r.ExitSig) ||
		!v.def.refundPath(g).userOK(g.refundTx, r.RefundSig) ||
		!v.def.statePath(g).userOK(st.etx, r.UserSigE) {
		return empty{}, userErr("A signature from the wallet doesn't check out.")
	}
	g.exitSigU, g.refundSigU, st.userSigE = r.ExitSig, r.RefundSig, r.UserSigE
	v.opened = true
	kind := "Vault"
	if v.def.hidden {
		kind = "Hidden-key vault"
	}
	v.log("%s opened with %s, waiting for the deposit", kind, fmtCoin(g.vaultAmt, xc.cfg.Info.Ticker))
	return empty{}, nil
}

// ------------------------------------------------------------------ trading

// tradable: the vault's current output is confirmed, no exit has started,
// nothing is pending and every state but the latest is revoked.
func (x *Exchange) tradable(v *xVault, xc *xChain) error {
	if !v.opened || v.closed != "" {
		return userErr("This vault isn't open.")
	}
	if xc.mode == "offline" {
		return userErr("The exchange is offline and isn't accepting orders.")
	}
	if v.putBack {
		return userErr(askShow)
	}
	g := v.gen()
	if n, _ := xc.c.seen(g.vaultOut.Hash); n == 0 {
		return userErr("The latest deposit into this vault hasn't confirmed yet: it needs a block first.")
	}
	// The wallet says where its deposit is and how much it holds, so look. (A
	// transaction's number covers its outputs: once is enough.)
	if !g.there && !xc.c.pays(g.vaultOut, g.vaultAmt, v.def.vaultScript(g.num)) {
		return userErr("The exchange can't find this vault's deposit: %s paid to the vault's address.", fmtCoin(g.vaultAmt, xc.cfg.Info.Ticker))
	}
	g.there = true
	for _, gg := range v.gens {
		if xc.c.isSeen(gg.exitTx) {
			return userErr("Trading is frozen while an exit request is in progress.")
		}
	}
	for _, s := range v.states[:len(v.states)-1] {
		if !s.revoked {
			return userErr("An older state hasn't been revoked yet.")
		}
	}
	return nil
}

func (x *Exchange) order(r OrderReq) (StateOffer, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	v, xc, err := x.vault(r.VaultID)
	if err != nil {
		return StateOffer{}, err
	}
	if v.settling {
		return StateOffer{}, userErr("A settlement was signed for this vault, so it can't trade any more.")
	}
	if err := x.tradable(v, xc); err != nil {
		return StateOffer{}, err
	}
	if err := v.freeToOffer(); err != nil {
		return StateOffer{}, err
	}
	l := v.latest()
	if r.Sats <= 0 {
		return StateOffer{}, userErr("Enter an amount above zero.")
	}
	if err := x.priceFresh(v.chain, xc.cfg.Info.Ticker); err != nil {
		return StateOffer{}, err
	}
	rate := x.feeOn(v.chain, false)
	if err := feeAgreed(r.Fee, rate); err != nil {
		return StateOffer{}, err
	}
	buy := r.Side == "buy"
	cost := tradeCost(buy, r.Sats, xc.price)
	fee := feeOf(cost, rate)
	cost = withFee(buy, cost, rate)
	user, exch := l.UserSats-r.Sats, l.ExchSats+r.Sats
	label := fmt.Sprintf("Sold %s at %s", fmtCoin(r.Sats, xc.cfg.Info.Ticker), fmtPrice(xc.price))
	switch r.Side {
	case "sell":
		if r.Sats > l.UserSats {
			return StateOffer{}, userErr("You only have %s in the vault to sell.", fmtCoin(l.UserSats, xc.cfg.Info.Ticker))
		}
		if err := x.freeToTrade(v.chain, v.id, "sell", r.Sats, l.UserSats, xc.cfg.Info.Ticker); err != nil {
			return StateOffer{}, err
		}
	case "buy":
		if r.Sats > l.ExchSats {
			return StateOffer{}, userErr("The exchange's side of the vault holds %s, so that's the most you can buy. Ask for more buying capacity to buy more.", fmtCoin(l.ExchSats, xc.cfg.Info.Ticker))
		}
		if err := x.freeToTrade(v.chain, v.id, "buy", r.Sats, l.ExchSats, xc.cfg.Info.Ticker); err != nil {
			return StateOffer{}, err
		}
		if err := x.canPay(v.account, vaultKey(v.chain, v.id), cost, false); err != nil {
			return StateOffer{}, err
		}
		user, exch = l.UserSats+r.Sats, l.ExchSats-r.Sats
		label = fmt.Sprintf("Bought %s at %s", fmtCoin(r.Sats, xc.cfg.Info.Ticker), fmtPrice(xc.price))
	default:
		return StateOffer{}, userErr("Unknown order side.")
	}
	g := v.gen()
	rs, rh := newSecret()
	st, err := v.def.buildState(g, len(v.states), len(v.gens)-1, label, user, exch, rh, r.UHash)
	if err != nil {
		return StateOffer{}, userErr("%v", err)
	}
	st.rSecret = rs
	st.exchSigU = v.def.statePath(g).sign(st.utx, v.key)
	v.pend = &xPending{kind: "order", side: r.Side, sats: r.Sats, cost: cost, fee: fee, at: time.Now(), st: st}
	if err := x.saveNow(); err != nil { // the exchange's signature only leaves once it's on record
		v.pend = nil
		return StateOffer{}, err
	}
	return StateOffer{Index: st.Index, Label: label, UserSats: user, ExchSats: exch, RHash: rh, ExchSigU: x.maybeTamper(st.exchSigU), Price: xc.price}, nil
}

// commit finishes a trade: the wallet's signature on the exchange's copy and
// its secret for the old state arrive, and the exchange answers with its own.
// Everything that can be refused is checked first; then the coins and the
// cash change together, and the file is saved before the answer leaves. A
// wallet that didn't get the answer sends the same commit again and gets the
// same answer (vault_finish.go).
func (x *Exchange) commit(r CommitReq) (CommitResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	v, xc, err := x.vault(r.VaultID)
	if err != nil {
		return CommitResp{}, err
	}
	if n := len(v.states); n >= 2 && r.Index == n-1 && v.states[n-2].Gen == v.states[n-1].Gen && secretMatches(r.USecretPrev, v.states[n-2].uHash) {
		return x.committed(v, v.states[n-2], r) // already recorded: the answer again
	}
	p := v.pend
	if p == nil || p.kind != "order" || p.st.Index != r.Index {
		return CommitResp{}, userErr("There's no matching order waiting for your signature.")
	}
	if p.after != "" {
		return CommitResp{}, userErr(saleFirst)
	}
	g, prev := v.gen(), v.latest()
	if !v.def.statePath(g).userOK(p.st.etx, r.UserSigE) {
		return CommitResp{}, userErr("Your signature on the new state doesn't check out.")
	}
	if !secretMatches(r.USecretPrev, prev.uHash) {
		return CommitResp{}, userErr("That isn't your secret for state #%d.", prev.Index)
	}
	// The coins must still be able to follow: not on a vault that was settled
	// or has closed since the offer (watch looks at the chain now).
	if v.settling {
		return CommitResp{}, userErr("A settlement was signed for this vault before the trade was finished, so the trade didn't happen.")
	}
	if x.watch(v, xc); v.closed != "" {
		return CommitResp{}, userErr("The vault closed before the trade was finished, so the trade didn't happen.")
	}
	// (The cash was set aside when the offer was made: canPay.)
	x.recordTrade(v, p)
	return x.committed(v, prev, r)
}

func (x *Exchange) settle(r SettleReq) (SettleResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	v, xc, err := x.vault(r.VaultID)
	if err != nil {
		return SettleResp{}, err
	}
	switch xc.mode {
	case "offline":
		return SettleResp{}, userErr("The exchange is offline. Request an exit instead.")
	case "malicious":
		return SettleResp{}, userErr("The exchange won't co-sign a settlement. Request an exit instead.")
	}
	if err := x.tradable(v, xc); err != nil {
		return SettleResp{}, err
	}
	g := v.gen()
	tx := v.def.settleTx(g, v.latest())
	vp := v.def.vaultPath(g)
	if v.def.musig {
		fetch := vp.fetch()
		// Key path: a fresh nonce, our partial signature, and the nonce's
		// secret half is gone once it has signed (vault_btc_musig.go).
		ks, err := v.def.vaultSpend(tx, 0, fetch)
		if err != nil {
			return SettleResp{}, err
		}
		n, err := newMusigNonce(v.key)
		if err != nil {
			return SettleResp{}, err
		}
		ps, err := ks.sign(v.key, n, r.UserNonce)
		if err != nil {
			return SettleResp{}, userErr("Couldn't make the MuSig2 signature: %v", err)
		}
		v.settleTx, v.settling = tx, true
		x.endOrders()
		return SettleResp{ExchNonce: n.pub(), ExchPartial: x.maybeTamper(encodePartial(ps))}, nil
	}
	v.settleTx, v.settling = tx, true
	x.endOrders()
	return SettleResp{ExchSig: vp.sign(tx, v.key)}, nil
}

func (x *Exchange) addCash(r CashReq) (CashResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	add, err := x.cashToAdd(r.Account)
	if err != nil {
		return CashResp{}, err
	}
	x.cashMove(r.Account, add)
	return CashResp{CashCents: x.cash[r.Account], Seq: x.cashSeq[r.Account], Added: add}, nil
}

func (x *Exchange) admin(r AdminReq) (empty, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if r.Price != 0 {
		if err := x.priceSettable(r.Chain, r.Price); err != nil {
			return empty{}, err
		}
	}
	if xe := x.evm[r.Chain]; xe != nil {
		switch r.Mode {
		case "":
		case "honest", "offline", "malicious":
			xe.mode = r.Mode
		default:
			return empty{}, userErr("Unknown mode.")
		}
		if r.Price != 0 {
			x.setPrice(r.Chain, r.Price)
		}
		x.requote(r.Chain) // the exchange's own quotes follow the new price or mode
		return empty{}, nil
	}
	xc, ok := x.chains[r.Chain]
	if !ok {
		return empty{}, userErr("Unknown chain.")
	}
	switch r.Mode {
	case "":
	case "honest", "offline", "malicious":
		xc.mode = r.Mode
	default:
		return empty{}, userErr("Unknown mode.")
	}
	if r.Price != 0 {
		x.setPrice(r.Chain, r.Price)
	}
	x.requote(r.Chain)
	return empty{}, nil
}

func (x *Exchange) maybeTamper(sig []byte) []byte {
	if !x.tamper {
		return sig
	}
	x.tamper = false
	bad := append([]byte(nil), sig...)
	bad[10] ^= 1
	return bad
}

// ------------------------------------------------------------------ capacity (splice)

// spareEvery is how often the exchange looks up what it can still add to
// vaults on each coin, for the wallets' one-step buy (wallet_buy.go).
var spareEvery = 15 * time.Second

// spareLook does it for the coins whose turn it is (x.mu held).
func (x *Exchange) spareLook(now time.Time) {
	for _, xc := range x.chains {
		if xc.due == nil || now.Sub(xc.spareAt) < spareEvery {
			continue
		}
		xc.spareAt = now
		promised, have := x.promisedCoins(nil), int64(-txFee)
		for _, u := range xc.coins {
			if xc.spendable(u.op) && !promised[u.op] {
				have += u.amt
			}
		}
		have = max(0, have)
		xc.spare = &have
	}
	for _, xe := range x.evm {
		if now.Sub(xe.spareAt) < spareEvery {
			continue
		}
		xe.spareAt = now
		if bal, err := xe.c.coinsOf(xe.addr); err == nil {
			have := fromWei(bal)
			if !isUSD(xe.id) { // (their gas is Ethereum's)
				have = max(0, have-starterGasRoom)
			}
			xe.spare = &have
			if isUSD(xe.id) && !xe.stocked {
				xe.spare = nil // it's making some (usdStock)
			}
		}
	}
}

func (x *Exchange) capacity(r CapacityReq) (CapacityOffer, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	v, xc, err := x.vault(r.VaultID)
	if err != nil {
		return CapacityOffer{}, err
	}
	if r.Proto < safeProto {
		return CapacityOffer{}, userErr(oldWallet)
	}
	if v.settling {
		return CapacityOffer{}, userErr("A settlement was signed for this vault, so it can't trade any more.")
	}
	if err := x.tradable(v, xc); err != nil {
		return CapacityOffer{}, err
	}
	if err := v.freeToOffer(); err != nil {
		return CapacityOffer{}, err
	}
	if r.Sats < 100_000 || r.Sats > 5*unit {
		return CapacityOffer{}, userErr("Ask for between 0.001 and 5.")
	}
	fee := capacityFee(r.Sats)
	l, g := v.latest(), v.gen()
	if fee > l.UserSats {
		return CapacityOffer{}, userErr("The fee is more than your share of the vault.")
	}
	if x.freeToTrade(v.chain, v.id, "sell", fee, l.UserSats, "") != nil {
		return CapacityOffer{}, userErr(feeHeld)
	}
	if err := x.addRoom(v.account, v.chain); err != nil {
		return CapacityOffer{}, err
	}
	var ins []spliceIn
	var in int64
	promised := x.promisedCoins(v)
	for _, u := range xc.coins {
		if in >= r.Sats+txFee {
			break
		}
		if xc.spendable(u.op) && !promised[u.op] {
			ins = append(ins, spliceIn{u.op, u.amt, xc.pay})
			in += u.amt
		}
	}
	tx, fetch, err := v.def.buildSplice(g, ins, xc.pay, r.Sats)
	if err != nil {
		return CapacityOffer{}, userErr("The exchange's wallet doesn't hold enough right now.")
	}
	tx.LockTime = spliceNumber()
	hashes := txscript.NewTxSigHashes(tx, fetch)
	for i := 1; i < len(tx.TxIn); i++ {
		w, err := txscript.TaprootWitnessSignature(tx, hashes, i, ins[i-1].Amt, xc.pay, txscript.SigHashDefault, xc.key)
		if err != nil {
			return CapacityOffer{}, err
		}
		tx.TxIn[i].Witness = w
	}
	ng := v.def.buildGen(len(v.gens), wire.OutPoint{Hash: tx.TxHash(), Index: 0}, g.vaultAmt+r.Sats, g.userDep, g.exchDep+r.Sats)
	rs, rh := newSecret()
	label := fmt.Sprintf("Exchange locked %s (fee %s)", fmtCoin(r.Sats, xc.cfg.Info.Ticker), fmtCoin(fee, xc.cfg.Info.Ticker))
	st, err := v.def.buildState(ng, len(v.states), len(v.gens), label, l.UserSats-fee, l.ExchSats+r.Sats+fee, rh, r.UHash)
	if err != nil {
		return CapacityOffer{}, userErr("%v", err)
	}
	st.rSecret = rs
	ng.exitSigX = v.def.vaultPath(ng).sign(ng.exitTx, v.key)
	ng.refundSigX = v.def.refundPath(ng).sign(ng.refundTx, v.key)
	st.exchSigU = v.def.statePath(ng).sign(st.utx, v.key)
	p := &xPending{kind: "splice", sats: r.Sats, at: time.Now(), st: st, gen: ng, splice: tx, fetch: fetch}
	// The exchange's signatures that would send the splice stay here until the
	// wallet has signed everything: an offer nobody finishes is worth nothing.
	bare := tx.Copy()
	for _, in := range bare.TxIn {
		in.Witness = nil
	}
	off := CapacityOffer{SpliceTx: txHex(bare), ExitSig: ng.exitSigX,
		RefundSig: ng.refundSigX, RHash: rh, ExchSigU: x.maybeTamper(st.exchSigU),
		State: StateOffer{Index: st.Index, Label: label, UserSats: st.UserSats, ExchSats: st.ExchSats, RHash: rh, ExchSigU: st.exchSigU}}
	if v.def.musig {
		// Key path: a fresh nonce signs our partial signature once and its
		// secret half is gone (vault_btc_musig.go). We keep only the public parts.
		ks, err := v.def.vaultSpend(tx, 0, fetch)
		if err != nil {
			return CapacityOffer{}, err
		}
		n, err := newMusigNonce(v.key)
		if err != nil {
			return CapacityOffer{}, err
		}
		ps, err := ks.sign(v.key, n, r.UserNonce)
		if err != nil {
			return CapacityOffer{}, userErr("Couldn't make the MuSig2 signature: %v", err)
		}
		p.ks, p.xPartial, p.userNonce, p.exchNonce = ks, ps, r.UserNonce, n.pub()
		off.SpliceNonce = n.pub()
	} else {
		p.spliceSig = v.def.vaultPath(g).signIn(tx, 0, fetch, v.key)
	}
	v.pend = p
	off.Prevouts = append([]spliceIn{{g.vaultOut, g.vaultAmt, v.def.vaultScript(g.num)}}, ins...)
	return off, nil
}

func (x *Exchange) capacityCommit(r CapacityCommitReq) (empty, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	v, xc, err := x.vault(r.VaultID)
	if err != nil {
		return empty{}, err
	}
	if v.spliceTx != nil && len(r.UserSigE) > 0 && bytes.Equal(v.latest().userSigE, r.UserSigE) {
		return empty{}, x.saveNow() // already sent: the wallet didn't get the answer
	}
	p := v.pend
	if p == nil || p.kind != "splice" {
		return empty{}, userErr("There's no splice waiting for your signature.")
	}
	ng, st := p.gen, p.st
	vp := v.def.vaultPath(v.gen()) // the generation the splice spends
	var witness wire.TxWitness
	spliceOK := false
	if p.ks != nil {
		// Key path: check the wallet's partial signature and combine.
		if theirs, ok := p.ks.verifyPartial(r.SplicePartial, v.def.user, p.userNonce, p.exchNonce); ok {
			if sig, err := p.ks.combine(p.xPartial, theirs); err == nil {
				witness, spliceOK = wire.TxWitness{sig}, true
			}
		}
	} else if vp.okIn(p.splice, 0, p.fetch, vp.user, r.SpliceSig) {
		witness, spliceOK = vp.bothWitness(r.SpliceSig, p.spliceSig), true
	}
	if !spliceOK ||
		!v.def.vaultPath(ng).userOK(ng.exitTx, r.ExitSig) ||
		!v.def.refundPath(ng).userOK(ng.refundTx, r.RefundSig) ||
		!v.def.statePath(ng).userOK(st.etx, r.UserSigE) {
		return empty{}, userErr("A signature from the wallet doesn't check out.")
	}
	tx := p.splice.Copy()
	tx.TxIn[0].Witness = witness
	// On record, and saved, before it's sent: a program that stops right after
	// sending mustn't forget it (Tick sends it again if it isn't on the chain).
	// If it can't be sent, everything is put back.
	gens, states, was, wasDone, coins := v.gens, v.states, v.spliceTx, v.spliceFinished, xc.coins
	ng.exitSigU, ng.refundSigU, st.userSigE = r.ExitSig, r.RefundSig, r.UserSigE
	v.gens = append(v.gens, ng)
	v.states = append(v.states, st)
	v.spliceTx, v.spliceFinished, v.pend = tx, false, nil
	if len(tx.TxOut) > 1 {
		xc.coins = append(xc.coins, utxo{wire.OutPoint{Hash: tx.TxHash(), Index: 1}, tx.TxOut[1].Value, xc.pay})
	}
	err = x.saveNow()
	if err == nil {
		if err = xc.c.send(tx); err == errQuiet {
			err = nil // it may be on its way: taking it back would forget where the vault's coins are
		}
	}
	if err != nil {
		v.gens, v.states, v.spliceTx, v.spliceFinished, xc.coins, v.pend = gens, states, was, wasDone, coins, p
		x.save()
		return empty{}, err
	}
	xc.markSpent(tx)
	v.log("Splice sent: the exchange added %s", fmtCoin(p.sats, xc.cfg.Info.Ticker))
	return empty{}, nil
}

// capacityFinish swaps the secrets for the last state before the splice,
// once the splice has confirmed.
func (x *Exchange) capacityFinish(r CapacityFinishReq) (CommitResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	v, xc, err := x.vault(r.VaultID)
	if err != nil {
		return CommitResp{}, err
	}
	prev := lastOfGen(v.states, len(v.gens)-2)
	if v.spliceTx == nil || prev == nil {
		return CommitResp{}, userErr("There's no splice to finish.")
	}
	if xc.c.confs(v.spliceTx) == 0 {
		return CommitResp{}, userErr("The splice hasn't confirmed yet.")
	}
	if !secretMatches(r.USecretPrev, prev.uHash) {
		return CommitResp{}, userErr("That isn't your secret for state #%d.", prev.Index)
	}
	if !v.spliceFinished { // (else the wallet didn't get the answer: here it is again)
		prev.uSecret, prev.revoked = r.USecretPrev, true
		v.spliceFinished = true
		v.dropped = nil // they spend the exit of the old vault output, which is gone
	}
	if err := x.saveNow(); err != nil {
		return CommitResp{}, err
	}
	return CommitResp{RSecretPrev: prev.rSecret, CashCents: x.cash[v.account]}, nil
}

// ------------------------------------------------------------------ watchtower

// Tick is the exchange's watchtower. It runs after every block.
func (x *Exchange) Tick() {
	x.rounds.Lock() // one at a time
	defer x.rounds.Unlock()
	use := x.lookAhead(time.Now())
	x.mu.Lock()
	defer x.mu.Unlock()
	use()
	x.starterTrim(today())
	x.spareLook(time.Now())
	for _, xc := range x.chains {
		if xc.due == nil {
			continue // its node isn't answering
		}
		x.scan(xc)
		for _, tx := range xc.c.sendAgain() {
			for _, in := range tx.TxIn {
				delete(xc.spent, in.PreviousOutPoint)
			}
		}
		xc.pruneSpent()
	}
	for _, v := range x.vaults {
		if xc := x.chains[v.chain]; xc.due != nil && v.opened && len(v.gens) > 0 && (xc.due[v.id] || !v.quiet()) {
			if v.spliceTx != nil && !v.spliceFinished && v.closed == "" && !xc.c.isSeen(v.spliceTx) {
				xc.c.send(v.spliceTx) // the program stopped before sending it, or the node forgot it
			}
			x.watch(v, xc)
			x.regain(v, xc)
		}
	}
	for _, xc := range x.chains {
		xc.c.ahead = nil // from here on it asks the node itself
	}
	x.ethTick()
	x.endOrders() // orders of vaults that can't trade any more (exchange_book.go)
	x.makerTick(time.Now())
	x.expireOrders(time.Now()) // orders whose time is up (exchange_book.go)
	x.tidyBooks(time.Now())
	for chain := range x.books {
		x.fireTriggers(chain) // stop orders (exchange_book.go); usually already started by the price change itself
	}
	x.reservesTick(time.Now())
	x.pricesTick(time.Now())
	x.save()
	x.fold(time.Now())
	x.daily.copyDaily(x.file, time.Now(), x.copyData, x.copyOpens)
	x.beat.Store(time.Now().Unix())
}

// copyData is the exchange's whole file, marked as a copy: an exchange that
// starts from it has to find out what it missed (app_put_back.go).
func (x *Exchange) copyData() ([]byte, error) {
	p := x.parts(true)
	p.Head.Copy = time.Now().Unix()
	return x.fileData(p, "")
}

// copyOpens reads a copy of the exchange's file as Load would, and compares
// what's in it with what the exchange knows now (x.mu held).
func (x *Exchange) copyOpens(path string) error {
	data, err := readSaved(path, x.seal)
	if err != nil {
		return err
	}
	var s xSave
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	if s.Copy == 0 || s.Changes != "" || len(s.Cash) != len(x.cash) || len(s.Vaults) != len(x.vaults)+len(x.kept.Vaults) || len(s.Accounts) != len(x.acctKeys) {
		return fmt.Errorf("it holds %d vaults and %d accounts' cash instead of %d and %d", len(s.Vaults), len(s.Cash), len(x.vaults)+len(x.kept.Vaults), len(x.cash))
	}
	return nil
}

func (x *Exchange) watch(v *xVault, xc *xChain) {
	c := xc.c
	defer func() {
		// An offer nobody can finish any more: but only once what closed the
		// vault is in a block. Until then the wallet, which has the exchange's
		// signature on it, may still get it into a block instead, and then it
		// counts as traded, cash and all (watchOffers).
		if v.closed != "" && !v.closeSure && c.confs(v.closedBy(c)) > 0 {
			v.closeSure = true // (it was in a block when it was first seen)
		}
		if v.closed != "" && v.closeSure {
			v.pend = nil
		}
	}()
	if tx := v.closedBy(c); tx != nil && !v.closeSure {
		if c.confs(tx) > 0 {
			v.closeSure = true
		} else if v.sweepKind == "" && c.undone(tx, v.gens, v.closedGen(c)) {
			v.closed, v.published, v.publishedBy = "", nil, ""
		}
	}
	if v.closed == "" {
		if c.isSeen(v.settleTx) {
			v.closed = "settled"
			return
		}
		for gi, g := range v.gens {
			if !c.isSeen(g.exitTx) {
				continue
			}
			if c.isSeen(g.refundTx) {
				v.closed = "claimed"
				return
			}
			v.exiting = true
			x.watchOffers(v, gi, c) // states the exchange signed but the wallet never finished (vault_finish.go)
			for _, s := range v.states {
				if s.Gen != gi {
					continue
				}
				if c.isSeen(s.utx) {
					v.published, v.publishedBy, v.closed = s, "user", "published"
					v.log("The user published state #%d", s.Index)
				}
				if c.isSeen(s.etx) {
					v.published, v.publishedBy, v.closed = s, "exchange", "published"
				}
			}
			if v.closed != "" || xc.mode == "offline" || c.confs(g.exitTx) == 0 {
				break
			}
			if v.putBack && c.confs(g.exitTx) < max(1, v.def.delay/2) {
				break // there may be a newer one: the wallet has half the window to say so (app_put_back.go)
			}
			// Answer the exit with this generation's latest state (or, when
			// malicious, whichever of its states pays the exchange most).
			var pick *pstate
			for _, s := range v.states {
				if s.Gen != gi || s.userSigE == nil {
					continue
				}
				if pick == nil || xc.mode != "malicious" || s.ExchSats > pick.ExchSats {
					pick = s
				}
			}
			if pick == nil {
				break
			}
			sp := v.def.statePath(g)
			tx := sp.both(pick.etx, pick.userSigE, sp.sign(pick.etx, v.key))
			if c.send(tx) == nil {
				v.published, v.publishedBy, v.closed = pick, "exchange", "published"
				v.log("Published state #%d", pick.Index)
			}
			break
		}
		if v.closed == "" {
			return
		}
		// Just found a published state: an old one is answered straight away.
	}
	if v.closed != "published" || v.sweepKind != "" || xc.mode == "offline" {
		return
	}
	s := v.published
	if v.publishedBy == "user" && s.revoked && s.uIdx >= 0 && c.confs(s.utx) > 0 {
		tx := v.penaltySweep(s)
		if _, ok := c.unspent(s.uOut()); ok || c.isSeen(tx) { // (seen: the program stopped right after sending it)
			if c.isSeen(tx) || c.send(tx) == nil {
				v.sweepKind = "exchange-penalty"
				v.log("Penalty sweep of the user's share of old state #%d", s.Index)
			}
		}
	}
	if v.publishedBy == "exchange" && s.rIdx >= 0 && c.confs(s.etx) >= v.def.d2 {
		tx := v.ownSweep(s)
		if _, ok := c.unspent(s.rOut()); ok || c.isSeen(tx) {
			if c.isSeen(tx) || c.send(tx) == nil {
				v.sweepKind = "exchange"
				v.log("Collected the exchange's share of state #%d", s.Index)
			}
		} else if c.spent(s.rOut()) {
			v.sweepKind = "penalty"
			v.log("The user took the exchange's share of old state #%d with its revocation secret", s.Index)
		}
	}
}

// closedBy is the transaction that closed the vault (nil: it's open, or the
// node doesn't know the exit request).
func (v *xVault) closedBy(c *chainConn) *wire.MsgTx {
	switch {
	case v.closed == "claimed" && !v.closeSure:
		if g := v.closedGen(c); g >= 0 {
			return v.gens[g].refundTx
		}
	case v.closed == "settled":
		return v.settleTx
	case v.closed == "published" && v.published != nil && v.publishedBy == "user":
		return v.published.utx
	case v.closed == "published" && v.published != nil:
		return v.published.etx
	}
	return nil
}

// closedGen is the generation it was closed from (-1: the node doesn't know
// its exit request).
func (v *xVault) closedGen(c *chainConn) int {
	switch {
	case v.closed == "published" && v.published != nil:
		return v.published.Gen
	case v.closed == "settled":
		return len(v.gens) - 1
	case v.closed == "claimed":
		for i, g := range v.gens {
			if c.isSeen(g.exitTx) {
				return i
			}
		}
	}
	return -1
}

// penaltySweep takes the user's share of an old state the user published.
func (v *xVault) penaltySweep(s *pstate) *wire.MsgTx {
	return s.U.revPath(v.def, s.uAmt).sweepTx(s.uOut(), 0, v.key, v.def.exchPay, s.uSecret)
}

// ownSweep collects the exchange's delayed share of a state it published.
func (v *xVault) ownSweep(s *pstate) *wire.MsgTx {
	return s.R.ownPath(v.def, s.rAmt).sweepTx(s.rOut(), v.def.d2, v.key, v.def.exchPay)
}

// regain puts what a closed vault paid the exchange back among its wallet's
// coins, once it's in a block. (On signet scan finds them too.)
func (x *Exchange) regain(v *xVault, xc *xChain) {
	if v.closed == "" || v.regained {
		return
	}
	var txs []*wire.MsgTx
	last := true // nothing more will come
	switch s := v.published; {
	case v.closed == "settled":
		txs = append(txs, v.settleTx)
	case v.closed == "claimed":
		for _, g := range v.gens {
			if xc.c.isSeen(g.refundTx) {
				txs = append(txs, g.refundTx)
			}
		}
		last = len(txs) > 0
	case s != nil && v.publishedBy == "user":
		txs = append(txs, s.utx)
		if s.revoked && s.uIdx >= 0 {
			if v.sweepKind == "exchange-penalty" {
				txs = append(txs, v.penaltySweep(s))
			}
			last = v.sweepKind != ""
		}
	case s != nil && s.rIdx >= 0:
		if v.sweepKind == "exchange" {
			txs = append(txs, v.ownSweep(s))
		}
		last = v.sweepKind != ""
	}
	for _, tx := range txs {
		if xc.c.confs(tx) == 0 {
			last = false
			continue
		}
		for i, o := range tx.TxOut {
			op := wire.OutPoint{Hash: tx.TxHash(), Index: uint32(i)}
			if o.Value > sendDust && bytes.Equal(o.PkScript, xc.pay) && !xc.c.spent(op) {
				xc.coins, _ = addNew(xc.coins, []utxo{{op, o.Value, xc.pay}})
			}
		}
	}
	v.regained = last
}

// Cash reports an account's cash balance.
func (x *Exchange) Cash(account string) int64 {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.cash[account]
}

// SetTamper makes the next signature sent to a wallet invalid (tests only).
func (x *Exchange) SetTamper() { x.mu.Lock(); x.tamper = true; x.mu.Unlock() }
