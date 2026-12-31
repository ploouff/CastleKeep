package main

// The user's wallet as a separate program (Bitcoin and Litecoin). It holds
// only the user's keys and revocation secrets, reads the chain itself, and
// checks everything the exchange sends before signing or broadcasting.
//
// Test networks only. Not audited.

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/chaincfg/chainhash"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
)

// wChain is a coin at one exchange: the vault there, and the wallet's own coins.
type wChain struct {
	*purse
	vault *wVault
	old   []*wVault // closed before it, with something still to collect or to wait for (vault_btc_earlier.go); saved
	seek            // the file may be from before a vault was opened (wallet_catchup.go)
}

// purse is the wallet's own coins on one chain, with their keys. A wallet that
// uses several exchanges (wallet_exchanges.go) has one, shared by all of them.
type purse struct {
	id        string
	cfg       UTXOConfig
	c         *chainConn
	key       *btcec.PrivateKey // the wallet's first key: a Taproot address (wallets made before wallet_addresses.go received here)
	pay       []byte
	hd        *hdWallet // new addresses, one per use (wallet_addresses.go)
	coins     []utxo
	spent     map[wire.OutPoint]bool   // coins spent by transactions that may still be waiting for a block
	lastScan  time.Time                // signet: last look for coins sent to the wallet
	scans     int                      // signet: looks so far (chain_btc_signet.go)
	oldAt     uint32                   // signet: the older address to look at next (scan)
	firstSeen map[chainhash.Hash]int64 // when each waiting transaction was first seen (chain_btc_fees.go)
}

type wVault struct {
	looks  // is the newest state in the file the newest there is? (wallet_catchup.go)
	id     string
	key    *btcec.PrivateKey
	def    *vaultDef
	gens   []*vgen
	states []*pstate
	fund   *wire.MsgTx // the deposit, broadcast only after the exchange signed everything

	spliceTx       *wire.MsgTx
	spliceFinished bool
	exchFault      string // set when the exchange broke the protocol

	// unfinished steps (vault_finish.go)
	next    []byte     // the secret for the next state: the exchange gets its hash with each request; saved
	offered bool       // the exchange may hold an offer made with next, to drop before the next request
	wait    *tradeNote // the newest state's commit is sent, but its answer isn't in; what to write down then; saved
	waitWhy string     // why not

	towerOffer bool       // the separate watchtower may hold the state offered for next
	towerHigh  bool       // and that one pays the user more than their deposit, so it could publish it
	towerTry   bool       // the newest state is only an offer, being sent to the watchtower (towerBefore)
	towerOver  bool       // the next update to it replaces that state with the real newest one (dropUTXO)
	splices    []*wSplice // splices signed and sent without an answer; saved

	exitSent    bool
	exitSeen    bool   // an exit request for it is on the chain, or waiting
	told        string // what vaultNews said last (wallet_lookout.go); saved
	settling    bool   // both sides signed to settle it (errSettling); saved
	settleTx    *wire.MsgTx
	closeTx     *wire.MsgTx // whatever closed the vault (settlement, pay-back or a published state)
	closeSure   bool        // and that's in a block
	published   *pstate
	publishedBy string
	closed      string
	sweepKind   string
	sweepSure   bool // the penalty sweep is in a block
	Events      []string
}

// Wallet is one user's wallet program, at one exchange. For each further
// exchange it has another Wallet with the same coins (wallet_exchanges.go).
type Wallet struct {
	mu      *sync.Mutex // one for all the exchanges
	base    string      // the exchange's address
	Account string
	Name    string            // shown on the page; the account id starts with it
	WT      bool              // the user's watchtower
	acctKey *btcec.PrivateKey // signs every request to the exchange (app_shared.go); saved
	chains  map[string]*wChain
	evm     map[string]*wEth // EVM chains by ID
	orders  map[int]*wOrder
	swap    *wSwap   // a swap that isn't finished (vault_finish.go); saved
	asked   []wAsked // orders asked for without hearing back (vault_finish.go); saved

	// messages for the page (wallet_notices.go); not saved
	notices   []wNotice
	noticeSeq int
	noticeRun string
	placing   bool                 // PlaceStop is signing what matched straight away
	fillAt    map[string]time.Time // when Tick last asked for fills, per coin

	// saving (app_save.go)
	file, saveErr string
	lastSaved     []byte
	seal          *sealKey // password for the file (app_save_password.go); nil: plain text
	kept          wSave    // saved chains this run doesn't use, written back unchanged

	// a separate watchtower program (watchtower.go); tower and towerToken are saved
	tower, towerToken string
	towerSent         string // towerPrint of the last update it accepted
	towerErr          string
	towerAt           time.Time
	towerStat         *TowerStatus
	lateFill          map[int]bool  // orders it has told about a fill that came too late (mayFill, exchange_book.go)
	towerKnew         []TowerNewest // what it had before this wallet's first update (wallet_catchup.go)
	towerAsked        bool          // towerKnew has been asked for, or isn't needed
	more              []*wMore      // other watchtowers beside it (wallet_watchers.go); saved

	// answers to the exchange's read-only calls, reused for a moment (app_limits.go)
	reads readCache

	server string // a shared server it uses (-server, app_server.go); saved

	backup *wBackup // an encrypted backup kept by the watchtower (watchtower_backup.go); saved

	res     *wReserves        // its checks of the exchange's proof of reserves (exchange_reserves.go); not saved
	hist    []hEntry          // its history (wallet_history.go); saved
	histOld map[string]hTotal // trades too old for hist, in short; saved
	values  []hValue          // the account's value over time; saved

	alerts     []wAlert            // price alerts (wallet_alerts.go); saved
	alertsDone []wAlertDone        // the last few that went off; saved
	favs       []string            // favourite coins, kept at the top of Markets (chart_markets.go); saved
	buyMu      sync.Mutex          // held while a one-step buy does a step (taken before mu)
	buys       map[string]*wBuy    // one-step buys by chain (wallet_buy.go); saved
	regular    []*wRegular         // and the ones it starts by itself (wallet_regular.go); saved
	intoVault  map[string]int64    // cents from limit orders on their way to the dollar vault (moveInTick, vault_dollars.go); saved
	intoNext   time.Time           // when it's tried again
	paid       wPaid               // being paid by username (wallet_friends.go); whether it's on is saved
	friends    map[string]*wFriend // who this wallet paid by username; saved
	twoStepNew []byte              // two-step sign-in key being set up, until it is turned on (watchtower_twostep.go); not saved

	// several exchanges (wallet_exchanges.go)
	main     *Wallet                   // the wallet at the first exchange; nil: this is it
	others   []*Wallet                 // the first one's: the wallets at the other exchanges; saved
	key      string                    // names this exchange on the page: "main", "x1", "x2"...; saved
	at       string                    // where the list of exchanges says it is: a web address, or a path on the server; saved
	picked   string                    // the first one's: the exchange the page shows; saved
	autoBest bool                      // the first one's: pick the best price; saved
	cashSeen *int64                    // the cash there, the last time it answered
	exch     atomic.Pointer[AboutResp] // what the exchange calls itself; saved
	moved    atomic.Pointer[string]    // its address, if it isn't base
	quiet    atomic.Pointer[exchQuiet] // it isn't answering
	many     atomic.Bool               // there's more than one
	showNow  atomic.Bool               // this one was put back from an older copy and asks what the wallet has (app_put_back.go)
	list     exchangeList

	// on the practice chain (app_rob.go) the exchange and the watchtower run in this program
	exchHere, towerHere asker
}

func NewWallet(exchangeURL string, cfgs map[string]UTXOConfig, rpc map[string]string) (*Wallet, error) {
	k, _ := btcec.NewPrivateKey()
	ak, _ := btcec.NewPrivateKey()
	w := &Wallet{mu: &sync.Mutex{}, key: mainKey, base: exchangeURL, Account: hex.EncodeToString(xonly(k))[:16], WT: true, chains: map[string]*wChain{}, acctKey: ak}
	for id, cfg := range cfgs {
		c, err := dialChain(rpc[id])
		if err != nil {
			return nil, err
		}
		if cfg.Network == "signet" {
			c.rpc.kept = &btcKept{} // chain_btc_keep.go
		}
		wk, _ := btcec.NewPrivateKey()
		hd, err := newHDWallet(nil, 0, -1, nil)
		if err != nil {
			return nil, err
		}
		w.chains[id] = &wChain{purse: &purse{id: id, cfg: cfg, c: c, key: wk, pay: walletScript(wk), hd: hd}}
	}
	w.reads.more = w.forgetNodes
	return w, nil
}

// forgetNodes: what the wallet did may have changed what's on the chains.
func (w *Wallet) forgetNodes() {
	for _, wc := range w.chains {
		wc.c.rpc.forget()
	}
}

func (v *wVault) log(f string, a ...any) { v.Events = append(v.Events, fmt.Sprintf(f, a...)) }
func (v *wVault) gen() *vgen             { return v.gens[len(v.gens)-1] }
func (v *wVault) latest() *pstate        { return v.states[len(v.states)-1] }

// WalletScript is the wallet's address for receiving coins: a new one each
// time coins have arrived at the last (wallet_addresses.go).
func (w *Wallet) WalletScript(chain string) []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.chains[chain].hd.receive()
}

// AddCoins records a coin paid to the wallet (usually to WalletScript).
func (w *Wallet) AddCoins(chain string, op wire.OutPoint, amt int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	wc := w.chains[chain]
	script := wc.hd.receive()
	if r, err := wc.c.rpc.GetTxOut(&op.Hash, op.Index, true); err == nil && r != nil {
		if s, err := hex.DecodeString(r.ScriptPubKey.Hex); err == nil && wc.ours(s) {
			script = s
		}
	}
	wc.addCoin(op, amt, script)
}

// live: the coin is unspent, and not spent by one of the wallet's own
// transactions still waiting for a block (the node's gettxout only sees
// spends once they're in a block).
func (wc *wChain) live(u utxo) bool {
	if wc.spent[u.op] {
		return false
	}
	return wc.c.stillThere(u.op)
}

// pruneSpent forgets marked coins the node itself now shows as spent.
func (wc *wChain) pruneSpent() {
	for op := range wc.spent {
		if wc.c.spent(op) {
			delete(wc.spent, op)
		}
	}
}

// markSpent remembers the coins tx spends (see live).
func (wc *wChain) markSpent(tx *wire.MsgTx) {
	if wc.spent == nil {
		wc.spent = map[wire.OutPoint]bool{}
	}
	for _, in := range tx.TxIn {
		wc.spent[in.PreviousOutPoint] = true
	}
}

// Balance is the wallet's unspent coins on a chain (mempool included).
func (w *Wallet) Balance(chain string) int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	wc := w.chains[chain]
	var sum int64
	for _, u := range wc.coins {
		if wc.live(u) {
			sum += u.amt
		}
	}
	return sum
}

// learn adds any output of tx that pays the wallet, and marks the wallet's
// coins tx spends as spent (tx was sent, or seen on the chain).
func (wc *wChain) learn(tx *wire.MsgTx) {
	for i, o := range tx.TxOut {
		if wc.ours(o.PkScript) {
			wc.addCoin(wire.OutPoint{Hash: tx.TxHash(), Index: uint32(i)}, o.Value, o.PkScript)
		}
	}
	for _, in := range tx.TxIn {
		for _, u := range wc.coins {
			if u.op == in.PreviousOutPoint {
				if wc.spent == nil {
					wc.spent = map[wire.OutPoint]bool{}
				}
				wc.spent[u.op] = true
			}
		}
	}
}

// pick chooses unspent coins worth at least need, oldest first (confirmed
// only if confirmed is set, none of those in skip), plus any other coins at
// the same addresses, so no coin stays behind at an address whose key the
// spend shows.
func (wc *wChain) pick(need int64, confirmed bool, skip map[wire.OutPoint]*wire.TxOut) ([]utxo, int64) {
	var out []utxo
	var in int64
	taken := map[wire.OutPoint]bool{}
	usable := func(u utxo) bool {
		if _, ok := skip[u.op]; ok || taken[u.op] || !wc.live(u) {
			return false
		}
		if confirmed {
			if n, ok := wc.c.seen(u.op.Hash); !ok || n < 1 {
				return false
			}
		}
		return true
	}
	for _, u := range wc.coins {
		if in >= need {
			break
		}
		if !usable(u) {
			continue
		}
		taken[u.op] = true
		out = append(out, u)
		in += u.amt
		for _, o := range wc.coins {
			if string(wc.scriptOf(o)) == string(wc.scriptOf(u)) && string(wc.scriptOf(u)) != string(wc.pay) && usable(o) {
				taken[o.op] = true
				out = append(out, o)
				in += o.amt
			}
		}
	}
	return out, in
}

func (w *Wallet) chain(id string) (*wChain, error) {
	wc, ok := w.chains[id]
	if !ok {
		return nil, userErr("Unknown chain.")
	}
	return wc, nil
}

func (w *Wallet) openVault(id string) (*wChain, *wVault, error) {
	wc, err := w.chain(id)
	if err != nil {
		return nil, nil, err
	}
	if wc.vault == nil || wc.vault.closed != "" {
		return nil, nil, userErr("Open a vault first.")
	}
	return wc, wc.vault, nil
}

// ------------------------------------------------------------------ opening

// Open locks sats into a new vault. The deposit is built and signed first,
// but only broadcast once the exchange's signatures on the exit request, the
// pay-back and state #0 have all been checked.
func (w *Wallet) Open(chain string, sats int64) error { return w.open(chain, sats, false) }

// OpenHidden locks sats into a hidden-key vault (vault_btc_hidden.go): only hashes of
// its scripts are on the chain until coins move, with new keys for every step.
func (w *Wallet) OpenHidden(chain string, sats int64) error { return w.open(chain, sats, true) }

func (w *Wallet) open(chain string, sats int64, hidden bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	wc, err := w.chain(chain)
	if err != nil {
		return err
	}
	if wc.vault != nil && wc.vault.closed == "" {
		return userErr("You already have an open vault.")
	}
	if err := w.findVaults(wc); err != nil { // the file may be from before one was opened
		return err
	}
	if wc.vault != nil && wc.vault.closed == "" {
		return userErr("You already have an open vault: your wallet has just found it again at the exchange.")
	}
	vk := wc.hd.vaultKey(wc.hd.next) // the number of UserPay
	req := OpenKeysReq{Account: w.Account, Chain: chain, UserPay: wc.hd.fresh()}
	if hidden {
		// vk only seeds this vault's key chain; the payouts get new addresses.
		c, err := privateChain(vk)
		if err != nil {
			return err
		}
		req.Hidden, req.UserChain, req.UserAnchor, req.UserSweep = true, c.public(), wc.hd.fresh(), wc.hd.fresh()
	} else {
		req.UserPub = xonly(vk)
	}
	var keys OpenKeysResp
	req.NoDust = true
	if err := w.call("/v1/open/keys", req, &keys); err != nil {
		return err
	}
	// Our own rules, not the exchange's: the delays must be the ones we expect.
	if keys.Delay != wc.cfg.ExitDelay || keys.D2 != wc.cfg.PenaltyDelay {
		return userErr("The exchange asked for different exit delays (%d/%d). Refusing.", keys.Delay, keys.D2)
	}
	// Its payout address must be a standard one, or our copy of a state couldn't be relayed.
	if !payable(keys.ExchPay) {
		return userErr("The exchange's payout address isn't a standard one. Refusing.")
	}
	if keys.Hidden != hidden {
		return userErr("The exchange opened a different kind of vault than asked for. Refusing.")
	}
	var def *vaultDef
	if hidden {
		if def, err = newHiddenDef(req.UserChain, keys.ExchChain, req.UserPay, req.UserAnchor, req.UserSweep, keys.ExchPay, wc.cfg.ExitDelay, wc.cfg.PenaltyDelay); err != nil {
			return userErr("The exchange sent a bad key chain: %v", err)
		}
	} else {
		if def, err = newVaultDef(xonly(vk), keys.ExchPub, req.UserPay, keys.ExchPay, wc.cfg.ExitDelay, wc.cfg.PenaltyDelay); err != nil {
			return userErr("The exchange sent a bad key: %v", err)
		}
		if def.anchors = keys.Anchors; !def.anchors {
			return userErr("The exchange left out the small outputs that speed an exit up, so yours couldn't be sped up when fees go up. Refusing.")
		}
		if err := def.setMuSig2(keys.MuSig2); err != nil {
			return userErr("The exchange sent keys that can't be combined: %v", err)
		}
	}
	def.noDust = keys.NoDust
	fund, err := wc.buildDeposit(def.vaultScript(0), sats)
	if err != nil {
		return err
	}
	out := wire.OutPoint{Hash: fund.TxHash(), Index: 0}
	us := new(secrets).secret(vk, 0) // (wallet_catchup.go)
	uh := hash32(us)
	var st OpenStartResp
	if err := w.call("/v1/open/start", OpenStartReq{keys.VaultID, sats, out, uh}, &st); err != nil {
		return err
	}
	g := def.buildGen(0, out, sats, sats, 0)
	s0, err := def.buildState(g, 0, 0, "Opening balance", sats, 0, st.RHash, uh)
	if err != nil {
		return err
	}
	vp, rp, sp := def.vaultPath(g), def.refundPath(g), def.statePath(g)
	if !vp.exchOK(g.exitTx, st.ExitSig) || !rp.exchOK(g.refundTx, st.RefundSig) || !sp.exchOK(s0.utx, st.ExchSigU) {
		return userErr("A signature from the exchange doesn't check out, so the deposit was not sent.")
	}
	g.exitSigX, g.refundSigX, s0.exchSigU, s0.uSecret = st.ExitSig, st.RefundSig, st.ExchSigU, us
	g.exitSigU = vp.sign(g.exitTx, vk)
	g.refundSigU = rp.sign(g.refundTx, vk)
	s0.userSigE = sp.sign(s0.etx, vk)
	if err := w.call("/v1/open/finish", OpenFinishReq{keys.VaultID, g.exitSigU, g.refundSigU, s0.userSigE}, nil); err != nil {
		return err
	}
	before := wc.vault
	wc.vault = &wVault{looks: looks{sure: true}, id: keys.VaultID, key: vk, def: def, gens: []*vgen{g}, states: []*pstate{s0}, fund: fund}
	kind := "a new vault"
	if hidden {
		kind = "a new hidden-key vault"
	}
	wc.vault.log("Locked %s into %s; the exchange signed the exit request and pay-back first", fmtCoin(sats, wc.cfg.Info.Ticker), kind)
	return w.sendDeposit(wc, before) // vault_finish.go
}

// buildDeposit signs (but doesn't send) a payment of sats to script. Change
// goes to a new address. The fee is the current rate for its size, at least
// txFee (chain_btc_fees.go): it's signed, measured and built again if it needs more.
func (wc *wChain) buildDeposit(script []byte, sats int64) (*wire.MsgTx, error) {
	var change []byte
	fee := int64(txFee)
	for try := 0; ; try++ {
		tx := wire.NewMsgTx(2)
		prevs := map[wire.OutPoint]*wire.TxOut{}
		coins, in := wc.pick(sats+fee, false, nil)
		if in < sats+fee {
			t := wc.cfg.Info.Ticker
			if in >= sats {
				return nil, userErr("Your wallet holds %s, and locking %s also needs a network fee of about %s. Lock a little less.", fmtCoin(in, t), fmtCoin(sats, t), fmtCoin(fee, t))
			}
			return nil, userErr("Your wallet holds %s.", fmtCoin(in, t))
		}
		for _, u := range coins {
			op := u.op
			tx.AddTxIn(wire.NewTxIn(&op, nil, nil))
			prevs[op] = wire.NewTxOut(u.amt, wc.scriptOf(u))
		}
		tx.AddTxOut(wire.NewTxOut(sats, script))
		if ch := in - sats - fee; ch > 546 {
			if change == nil {
				change = wc.hd.fresh()
			}
			tx.AddTxOut(wire.NewTxOut(ch, change))
		}
		if err := wc.signInputs(tx, prevs); err != nil {
			return nil, err
		}
		if want := wc.c.feeFor(vsize(tx)); want > fee && try < 3 {
			fee = want
			continue
		}
		return tx, nil
	}
}

// ------------------------------------------------------------------ trading

// Order places a buy or sell. The wallet checks that the exchange's offer is
// exactly the trade asked for, and that its signature on our copy of the new
// state is valid, before signing anything. It then hands over its secret for
// the old state and checks the exchange's secret in return.
func (w *Wallet) Order(chain, side string, sats int64) error {
	return w.OrderAt(chain, side, sats, 0)
}

// OrderAt is Order with the worst price to trade at, if worst isn't 0: an offer
// above it (a buy) or below it (a sale) is turned down. The page and bots send
// it, since the price can move after it was shown.
func (w *Wallet) OrderAt(chain, side string, sats, worst int64) error {
	if isEVM(chain) {
		return w.ethOrderAt(chain, side, sats, worst, anyFee, false)
	}
	return w.orderAt(chain, side, sats, worst, anyFee, false)
}

// worsePrice turns down an offer at price if that's worse than worst (0: any
// will do). step: it's the trade of a one-step buy (wallet_buy.go).
func worsePrice(side string, price, worst int64, step bool) error {
	switch {
	case worst <= 0 || side == "buy" && price <= worst || side == "sell" && price >= worst:
		return nil
	case step:
		return overPrice{price, worst}
	}
	return userErr("The price is %s now, and this was for %s or better. Nothing happened: look at the new price and try again.", fmtPrice(price), fmtPrice(worst))
}

// orderAt is OrderAt for Bitcoin and Litecoin. agreed is the most the fee's rate
// may be (feeNow); step: it's the trade of a one-step buy (wallet_buy.go).
func (w *Wallet) orderAt(chain, side string, sats, worst, agreed int64, step bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, v, err := w.openVault(chain)
	if err != nil {
		return err
	}
	if v.exchFault != "" {
		return userErr("Not trading: %s", v.exchFault)
	}
	if err := w.finishFirst(chain); err != nil {
		return err
	}
	rate, err := w.feeNow(chain, false, agreed)
	if err != nil {
		return err
	}
	uh, err := w.nextHash(chain, v)
	if err != nil {
		return err
	}
	var off StateOffer
	if err := w.ask(&v.offered, "/v1/order", OrderReq{v.id, side, sats, uh, rate}, &off); err != nil {
		return err
	}
	want := v.latest().UserSats - sats
	if side == "buy" {
		want = v.latest().UserSats + sats
	}
	if err := worsePrice(side, off.Price, worst, step); err != nil {
		w.dropNow(chain)
		return err
	}
	err = w.utxoAgree(chain, v, off, want, tradeNote{Kind: "now", Side: side, Price: off.Price, Sats: sats, Fee: feeOf(tradeCost(side == "buy", sats, off.Price), rate), Buy: step})
	if err != nil {
		w.dropNow(chain) // (only an offer that wasn't signed)
	}
	return err
}

// utxoAgree finishes a Bitcoin/Litecoin state the exchange offered: check
// the split is exactly want for us and the exchange's signature on our copy
// is valid, sign its copy, hand over our old secret, and check its old
// secret in return. The offer was made with the hash of v.next. An error from
// before anything was handed over leaves everything as it was; after that the
// trade is unfinished until the answer is in (vault_finish.go), and note is
// what to write down then. (w.mu held.)
func (w *Wallet) utxoAgree(chain string, v *wVault, off StateOffer, want int64, note tradeNote) error {
	if v.settling {
		return errSettling
	}
	g := v.gen()
	if v.next == nil || off.Index != len(v.states) || off.UserSats != want || off.UserSats+off.ExchSats != g.vaultAmt {
		return userErr("The exchange offered a different split than agreed. Refusing.")
	}
	st, err := v.def.buildState(g, off.Index, len(v.gens)-1, off.Label, off.UserSats, off.ExchSats, off.RHash, hash32(v.next))
	if err != nil {
		return err
	}
	if err := tooSmall(st.utx); err != nil {
		return err
	}
	sp := v.def.statePath(g)
	if !sp.exchOK(st.utx, off.ExchSigU) {
		return userErr("The exchange's signature on the new state doesn't check out. Nothing was signed.")
	}
	st.exchSigU, st.uSecret = off.ExchSigU, v.next
	st.userSigE = sp.sign(st.etx, v.key)
	// A separate watchtower must hold the new state before we hand over our
	// secret for the old one. Otherwise, after an exit, it could still publish
	// the old state for us, and the exchange would take our share with that
	// secret. If it can't be reached, stop here: nothing has been given up.
	if err := w.towerBefore(v, st); err != nil {
		return userErr("Your watchtower couldn't be reached, so the trade was stopped before anything was handed over. Start it again and retry. (%v)", err)
	}
	// The new state goes into the file first: once the exchange may have our
	// old secret, publishing the old state would cost us our share.
	v.states = append(v.states, st)
	v.next, v.offered, v.towerOffer, v.wait = nil, false, false, &note
	if err := w.saveSafe(); err != nil { // wallet_catchup.go
		v.states = v.states[:len(v.states)-1]
		v.next, v.offered, v.towerOffer, v.wait, v.copied = st.uSecret, true, true, nil, true
		return laterErr{err}
	}
	err = askTwice(func() error { return w.utxoFinish(chain, v) })
	if isUnfinished(err) {
		v.wait.Late = true
	}
	return err
}

// Settle asks the exchange to co-sign the latest split, checks its
// signature on a transaction the wallet built itself, then broadcasts.
func (w *Wallet) Settle(chain string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	wc, v, err := w.openVault(chain)
	if err != nil {
		return err
	}
	if err := w.spliceStuck(chain, v); err != nil {
		return err
	}
	g := v.gen()
	tx := v.def.settleTx(g, v.latest())
	vp := v.def.vaultPath(g)
	fetch := vp.fetch()
	req := SettleReq{VaultID: v.id}
	var nonce *musigNonce
	if v.def.musig {
		// A fresh nonce for this settlement only; it is never saved.
		if nonce, err = newMusigNonce(v.key); err != nil {
			return err
		}
		req.UserNonce = nonce.pub()
	}
	var sr SettleResp
	if err := w.call("/v1/settle", req, &sr); err != nil {
		return err
	}
	var full *wire.MsgTx
	if v.def.musig {
		// Key path: check the exchange's partial signature on the
		// settlement we built ourselves, add ours, check the result.
		ks, err := v.def.vaultSpend(tx, 0, fetch)
		if err != nil {
			return err
		}
		theirs, ok := ks.verifyPartial(sr.ExchPartial, v.def.exch, sr.ExchNonce, req.UserNonce)
		if !ok {
			return userErr("The exchange's MuSig2 signature for the settlement doesn't check out.")
		}
		mine, err := ks.sign(v.key, nonce, sr.ExchNonce)
		if err != nil {
			return err
		}
		sig, err := ks.combine(mine, theirs)
		if err != nil {
			return userErr("The settlement signature doesn't check out: %v", err)
		}
		full = withKeySig(tx, sig)
	} else {
		if !vp.exchOK(tx, sr.ExchSig) {
			return userErr("The exchange's settlement signature doesn't check out.")
		}
		full = vp.both(tx, vp.sign(tx, v.key), sr.ExchSig)
	}
	return w.post(wc, full, func() func() {
		v.settleTx, v.closeTx, v.closed, v.settling = full, full, "settled", true
		return v.reopen
	})
}

// Exit broadcasts the pre-signed exit request.
func (w *Wallet) Exit(chain string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	wc, v, err := w.openVault(chain)
	if err != nil {
		return err
	}
	w.spliceSeen(wc, v) // which vault output there is to exit from
	err = v.sendExit(wc)
	if n := len(v.gens); err != nil && !v.sure && w.sureOf(wc, v, true) == nil && len(v.gens) > n {
		err = v.sendExit(wc) // the file didn't have the newest deposit
	}
	return err
}

// leaving: the chain, or the node's list of waiting transactions, has an exit
// request for one of the vault's outputs.
func (v *wVault) leaving(c *chainConn) bool {
	for _, g := range v.gens {
		if c.isSeen(g.exitTx) {
			return true
		}
	}
	return false
}

// sendExit asks for an exit from the vault's newest output. If what should
// have paid into it never got to the chain (the exchange said that it's adding
// buying capacity, but the node doesn't know the transaction), then from the
// one before, whose newest state still counts.
func (v *wVault) sendExit(wc *wChain) error {
	var why error
	for i := len(v.gens) - 1; i >= 0; i-- {
		g := v.gens[i]
		err := wc.c.send(v.def.signedExit(g))
		if err == nil || err == errQuiet {
			if v.exitSent = true; g != v.gen() {
				v.log("The exchange's deposit of buying capacity isn't on the chain, so your exit is from the vault as it was before")
			}
			return nil
		}
		if why == nil {
			why = err
		}
		if !wc.c.unknownID(g.vaultOut.Hash) {
			break
		}
	}
	return why
}

// Claim broadcasts the pre-signed pay-back of deposits (after the delay).
func (w *Wallet) Claim(chain string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	wc, v, err := w.openVault(chain)
	if err != nil {
		return err
	}
	for _, g := range v.gens {
		if wc.c.isSeen(g.exitTx) {
			tx := v.def.signedRefund(g)
			return w.post(wc, tx, func() func() {
				v.closeTx, v.closed = tx, "claimed"
				return v.reopen
			})
		}
	}
	return userErr("Request an exit first.")
}

// Cheat publishes the user's copy of whichever state paid the user most
// (a demo of a cheating user; the exchange holds the secret to punish it).
func (w *Wallet) Cheat(chain string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	wc, v, err := w.openVault(chain)
	if err != nil {
		return err
	}
	g := v.gen()
	if !wc.c.isSeen(g.exitTx) { // the state spends the exit request
		return userErr("Request an exit first.")
	}
	var pick *pstate
	for _, s := range v.states {
		if s.Gen == len(v.gens)-1 && s.exchSigU != nil && (pick == nil || s.UserSats > pick.UserSats) {
			pick = s
		}
	}
	if pick == nil {
		return userErr("This copy of your wallet has no state it could publish.")
	}
	sp := v.def.statePath(g)
	tx := sp.both(pick.utx, sp.sign(pick.utx, v.key), pick.exchSigU)
	return w.post(wc, tx, func() func() {
		v.published, v.publishedBy, v.closeTx, v.closed = pick, "user", tx, "published"
		return v.reopen
	})
}

// ------------------------------------------------------------------ capacity (splice)

// Capacity asks the exchange to add its own coins. The wallet checks the
// splice (same vault script, exactly sats more, spends our vault once) and
// every exchange signature before signing. Our secret for the last state
// before the splice is only handed over once the splice confirms.
func (w *Wallet) Capacity(chain string, sats int64) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	wc, v, err := w.openVault(chain)
	if err != nil {
		return err
	}
	if v.settling {
		return errSettling
	}
	if err := w.spliceStuck(chain, v); err != nil {
		return err
	}
	// The secrets the last splice still has to swap come first (Tick usually
	// did it already): afterwards nobody asks for them any more.
	if w.finishSplice(wc, v); v.spliceTx != nil && !v.spliceFinished && v.exchFault == "" && wc.c.confs(v.spliceTx) > 0 {
		return userErr("Your wallet is still finishing the last buying capacity with the exchange. Try again in a moment.")
	}
	uh, err := w.nextHash(chain, v)
	if err != nil {
		return err
	}
	req := CapacityReq{VaultID: v.id, Sats: sats, UHash: uh, Proto: safeProto}
	var nonce *musigNonce
	if v.def.musig {
		// A fresh nonce for this splice only; it is never saved.
		if nonce, err = newMusigNonce(v.key); err != nil {
			return err
		}
		req.UserNonce = nonce.pub()
	}
	var off CapacityOffer
	if err := w.ask(&v.offered, "/v1/capacity", req, &off); err != nil {
		return err
	}
	v.offered = false // the exchange's signatures here are worth nothing until it sends the splice
	g, l := v.gen(), v.latest()
	tx, err := parseTxHex(off.SpliceTx)
	if err != nil {
		return userErr("The exchange sent a splice that can't be read.")
	}
	if err := v.def.checkSplice(g, tx, sats); err != nil {
		return userErr("Refusing the splice: %v", err)
	}
	for _, c := range v.splices { // (spliceNumber, vault_btc.go)
		if c.tx.TxHash() == tx.TxHash() {
			return userErr("The exchange offered the same transaction as for your earlier request. With both signed, one of the two splits could never be given up. Nothing was signed; ask again in a moment.")
		}
	}
	if len(off.Prevouts) != len(tx.TxIn) || off.Prevouts[0].Op != g.vaultOut || off.Prevouts[0].Amt != g.vaultAmt {
		return userErr("The splice's inputs don't match what the exchange described.")
	}
	prevs := map[wire.OutPoint]*wire.TxOut{}
	for i, p := range off.Prevouts {
		if tx.TxIn[i].PreviousOutPoint != p.Op {
			return userErr("The splice's inputs don't match what the exchange described.")
		}
		prevs[p.Op] = wire.NewTxOut(p.Amt, p.Script)
	}
	if err := wc.checkTheirs(tx, off.Prevouts); err != nil {
		return err
	}
	prevs[g.vaultOut] = wire.NewTxOut(g.vaultAmt, v.def.vaultScript(g.num))
	fetch := txscript.NewMultiPrevOutFetcher(prevs)
	fee := capacityFee(sats)
	if off.State.UserSats != l.UserSats-fee || off.State.ExchSats != l.ExchSats+sats+fee || off.State.Index != len(v.states) {
		return userErr("The exchange's new split isn't the one agreed (0.2%% fee from your share). Refusing.")
	}
	ng := v.def.buildGen(len(v.gens), wire.OutPoint{Hash: tx.TxHash(), Index: 0}, g.vaultAmt+sats, g.userDep, g.exchDep+sats)
	st, err := v.def.buildState(ng, off.State.Index, len(v.gens), off.State.Label, off.State.UserSats, off.State.ExchSats, off.RHash, uh)
	if err != nil {
		return err
	}
	if err := tooSmall(st.utx); err != nil {
		return err
	}
	// Everything that can follow the splice must be signed by the exchange
	// before we sign anything.
	if !v.def.vaultPath(ng).exchOK(ng.exitTx, off.ExitSig) ||
		!v.def.refundPath(ng).exchOK(ng.refundTx, off.RefundSig) ||
		!v.def.statePath(ng).exchOK(st.utx, off.ExchSigU) {
		return userErr("A signature from the exchange doesn't check out. Nothing was signed.")
	}
	ng.exitSigX, ng.refundSigX, st.exchSigU, st.uSecret = off.ExitSig, off.RefundSig, off.ExchSigU, v.next
	// The splice spends the vault: through the key path on a MuSig2 vault (our
	// partial signature), otherwise through the 2-of-2 script. The exchange
	// adds its own half and sends it.
	c := &wSplice{gen: ng, st: st, tx: tx, sats: sats}
	if v.def.musig {
		ks, err := v.def.vaultSpend(tx, 0, fetch)
		if err != nil {
			return err
		}
		mine, err := ks.sign(v.key, nonce, off.SpliceNonce)
		if err != nil {
			return userErr("The exchange's MuSig2 nonce doesn't work: %v", err)
		}
		c.partial = encodePartial(mine)
	} else {
		c.sig = v.def.vaultPath(g).signIn(tx, 0, fetch, v.key)
	}
	ng.exitSigU = v.def.vaultPath(ng).sign(ng.exitTx, v.key)
	ng.refundSigU = v.def.refundPath(ng).sign(ng.refundTx, v.key)
	st.userSigE = v.def.statePath(ng).sign(st.etx, v.key)
	// Saved before it's sent: once the exchange has it, the coins may move to
	// the new vault output, and only these signatures get them out of there.
	v.splices, v.next = append(v.splices, c), nil
	if err := w.saveSafe(); err != nil {
		v.splices, v.next = v.splices[:len(v.splices)-1], st.uSecret
		w.save()
		return err
	}
	err = askTwice(func() error { return w.spliceFinish(wc, v) })
	c.late = isUnfinished(err)
	return err
}

// finishSplice swaps the secrets for the last pre-splice state, once the
// splice is confirmed.
func (w *Wallet) finishSplice(wc *wChain, v *wVault) {
	if v.spliceTx == nil || v.spliceFinished || v.exchFault != "" || wc.c.confs(v.spliceTx) == 0 {
		return
	}
	prev := lastOfGen(v.states, len(v.gens)-2)
	if prev == nil {
		return
	}
	if prev.uSecret == nil { // (wallet_catchup.go: an older vault's secrets can't be made again)
		if !v.blocked {
			v.blocked = true
			w.notify(wc.id, "This copy of your wallet was from before you got buying capacity here. "+settleOnly)
		}
		return
	}
	var cr CommitResp
	if err := w.call("/v1/capacity/finish", CapacityFinishReq{v.id, prev.uSecret}, &cr); err != nil {
		return
	}
	v.spliceFinished = true
	if !secretMatches(cr.RSecretPrev, prev.rHash) {
		v.exchFault = fmt.Sprintf("the exchange didn't hand over its secret for state #%d", prev.Index)
		v.log("Problem: %s. Request an exit.", v.exchFault)
		return
	}
	prev.rSecret, prev.revoked = cr.RSecretPrev, true
}

// checkTheirs looks up the coins the exchange wants to add to the vault with
// the wallet's own node. They must be of the kind (SegWit) that's signed
// outside the transaction's id. With older kinds the exchange could sign after
// the wallet did and so change the id: the coins would be in a vault output
// that the signed exit request isn't for, and nobody could leave alone.
func (wc *wChain) checkTheirs(tx *wire.MsgTx, all []spliceIn) error {
	for i, p := range all {
		if len(tx.TxIn[i].SignatureScript) > 0 {
			return userErr("The exchange's transaction could still be changed after you sign it. Nothing was signed.")
		}
		if i == 0 {
			continue // the vault
		}
		r, err := wc.c.rpc.GetTxOut(&p.Op.Hash, p.Op.Index, true)
		if wc.c.heard(err) != nil || r == nil {
			return laterErr{userErr("Your wallet can't find the coins that the exchange wants to add. Nothing was signed; try again in a moment.")}
		}
		script, _ := hex.DecodeString(r.ScriptPubKey.Hex)
		if amt, _ := btcutil.NewAmount(r.Value); int64(amt) != p.Amt || !bytes.Equal(script, p.Script) {
			return userErr("The coins that the exchange wants to add aren't what it said they are. Nothing was signed.")
		}
		if !txscript.IsWitnessProgram(script) {
			return userErr("The exchange's transaction could still be changed after you sign it. Nothing was signed.")
		}
	}
	return nil
}

// ------------------------------------------------------------------ watchtower

// Tick is the user's watchtower and wallet upkeep. It runs after every block.
func (w *Wallet) Tick() {
	go w.lookForExchanges() // wallet_exchanges.go
	w.cardTick()            // wallet_friends.go
	w.inboxTick()           // wallet_requests.go
	for _, e := range w.everywhere() {
		go e.knock(false)
		e.evmWarm()
		e.tick()
		e.buyTick() // wallet_buy.go
		e.regularTick(time.Now())
		e.moveInTick() // vault_dollars.go
	}
}

func (w *Wallet) tick() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.showTick(time.Now()) // app_put_back.go
	for _, wc := range w.chains {
		w.resendDeposit(wc)
		if w.main == nil { // the coins are the same at every exchange
			for _, tx := range wc.c.sendAgain() {
				wc.unlearn(tx)
			}
			w.scan(wc, false)
			wc.pruneSpent()
		}
		if v := wc.vault; v != nil {
			w.sureOf(wc, v, false) // wallet_catchup.go
			w.finishSplice(wc, v)
			w.watch(wc, v)
			if v.closed != "" {
				w.closedUnfinished(wc.id, v)
			}
			w.vaultNews(wc, v) // wallet_lookout.go
		}
		w.watchOld(wc)   // vault_btc_earlier.go
		w.findVaults(wc) // wallet_catchup.go
		w.autoBump(wc)
	}
	w.ethTick()
	w.checkAsked(time.Now()) // vault_finish.go
	ids := []string{"btc", "ltc"}
	for _, c := range evmAll() {
		ids = append(ids, c.ID)
	}
	for _, n := range usdNets {
		ids = append(ids, n.ID)
	}
	for _, c := range ids {
		if _, err := w.vaultID(c); err != nil {
			continue
		}
		if time.Since(w.fillAt[c]) < w.reads.slow() { // a crowd (exchange_page.go)
			w.finishFirst(c)
			continue
		}
		if w.fillAt == nil {
			w.fillAt = map[string]time.Time{}
		}
		w.fillAt[c] = time.Now()
		w.signFills(c) // finishes what's unfinished first
	}
	if s := w.swap; s != nil { // with neither vault open any more, nothing above looks at it
		_, err1 := w.vaultID(s.From)
		if _, err2 := w.vaultID(s.To); err1 != nil && err2 != nil {
			w.swapFinish()
		}
	}
	w.dropLeft(time.Now()) // vault_finish.go
	w.orderNews()          // wallet_notices.go
	w.towerSend(false)
	w.moreTick(time.Now()) // wallet_watchers.go
	w.reservesTick(time.Now())
	w.save()
}

// ownSweep collects the user's delayed share of a state the user published.
func (v *wVault) ownSweep(s *pstate) *wire.MsgTx {
	return s.U.ownPath(v.def, s.uAmt).sweepTx(s.uOut(), v.def.d2, v.key, v.def.userPay)
}

func (v *wVault) reopen() {
	v.settleTx, v.closeTx, v.closeSure, v.closed = nil, nil, false, ""
	v.published, v.publishedBy, v.exitSeen = nil, "", false
}

// closedGen is the generation it was closed from (-1: none is known).
func (v *wVault) closedGen() int {
	switch {
	case v.closed == "published" && v.published != nil:
		return v.published.Gen
	case v.closed == "claimed" && v.closeTx != nil:
		for i, g := range v.gens {
			if g.refundTx.TxHash() == v.closeTx.TxHash() {
				return i
			}
		}
	case v.closed == "settled":
		return len(v.gens) - 1
	}
	return -1
}

func (w *Wallet) watch(wc *wChain, v *wVault) {
	c := wc.c
	if v.closed != "" && !v.closeSure {
		if c.confs(v.closeTx) > 0 {
			v.closeSure = true
		} else if v.sweepKind == "" && c.undone(v.closeTx, v.gens, v.closedGen()) {
			v.log("What closed your vault didn't make it into a block")
			v.reopen()
		}
	}
	if v.closed == "" && len(v.states) > 0 && time.Since(v.ended) >= lookAgain {
		w.settledSince(wc, v)
	}
	if v.closed == "" {
		for gi, g := range v.gens {
			if !c.isSeen(g.exitTx) {
				continue
			}
			v.exitSeen = true
			if g.refundSigU != nil && g.refundSigX != nil && c.isSeen(g.refundTx) {
				v.closeTx, v.closed = v.def.signedRefund(g), "claimed"
				wc.learn(v.closeTx)
				return
			}
			for _, s := range v.states {
				if s.Gen != gi {
					continue
				}
				if c.isSeen(s.etx) {
					v.published, v.publishedBy, v.closed = s, "exchange", "published"
					v.closeTx = s.etx
					wc.learn(s.etx)
					v.log("The exchange published state #%d", s.Index)
				}
				if c.isSeen(s.utx) {
					if v.closeTx == nil && w.tower != "" {
						// Only our own copy, signed by us: this wallet didn't send it, so the watchtower did.
						v.log("Your separate watchtower published your latest state #%d", s.Index)
					}
					v.published, v.publishedBy, v.closed = s, "user", "published"
					v.closeTx = s.utx
				}
			}
			if v.closed != "" || !w.WT || c.confs(g.exitTx) == 0 {
				break
			}
			// Nobody has published. If our latest state in this generation
			// pays us more than our deposit, publish it: the pay-back after
			// the window would only return deposits.
			var l *pstate
			for _, s := range v.states {
				if s.Gen == gi {
					l = s
				}
			}
			if l != nil && l.UserSats > g.userDep && w.mayPublish(wc, v, g, l) {
				tx := v.userCopy(g, l)
				if c.send(tx) == nil {
					v.published, v.publishedBy, v.closed = l, "user", "published"
					v.closeTx = tx
					v.log("Your watchtower published your latest state #%d", l.Index)
				}
			}
			break
		}
		if v.closed == "" {
			if v.exitSent && len(v.gens) > 1 && c.unknown(v.gen().exitTx) && c.unknownID(v.gen().vaultOut.Hash) && !v.leaving(c) {
				v.sendExit(wc)
			}
			return
		}
		// Just found a published state: look at what followed it straight
		// away (a wallet coming back may find the penalty sweep already done).
	}
	if v.closed == "published" && v.sweepKind == "penalty" && !v.sweepSure {
		v.sweepSure = c.confs(v.penaltySweep(v.published)) > 0
	}
	if v.closed != "published" || v.sweepKind != "" {
		return
	}
	s := v.published
	// The penalty sweep may already be on the chain, sent by a separate
	// watchtower while this wallet was closed (same txid as our own).
	if v.publishedBy == "exchange" && s.revoked && s.rSecret != nil && s.rIdx >= 0 {
		if sw := v.penaltySweep(s); c.isSeen(sw) {
			wc.learn(sw)
			v.sweepKind = "penalty"
			v.log("Penalty sweep: the exchange's share of old state #%d is yours (sent by your separate watchtower)", s.Index)
			return
		}
	}
	// Notice when the exchange took a delayed share (ours with our secret,
	// or its own after D2), so the page can say what happened.
	// (Only on a clear answer from the node: this is never looked at again.)
	if v.publishedBy == "user" && s.uIdx >= 0 && c.confs(s.utx) > 0 {
		own := v.ownSweep(s)
		if c.isSeen(own) { // the program stopped right after sending it
			wc.learn(own)
			v.sweepKind = "user"
			v.log("Collected your share of state #%d", s.Index)
			return
		}
		if c.spent(s.uOut()) && c.unknown(own) {
			v.sweepKind = "exchange-penalty"
			v.log("The exchange used your revocation secret #%d to take your share of old state #%d", s.Index, s.Index)
			return
		}
	}
	if v.publishedBy == "exchange" && s.rIdx >= 0 && c.confs(s.etx) > 0 && !(w.WT && s.revoked) {
		if c.spent(s.rOut()) && (!s.revoked || s.rSecret == nil || c.unknown(v.penaltySweep(s))) {
			v.sweepKind = "exchange"
			v.log("The exchange collected its share of state #%d", s.Index)
			return
		}
	}
	if v.publishedBy == "exchange" && w.WT && s.revoked && s.rIdx >= 0 && c.confs(s.etx) > 0 {
		if _, ok := c.unspent(s.rOut()); ok {
			tx := v.penaltySweep(s)
			if c.send(tx) == nil {
				wc.learn(tx)
				v.sweepKind = "penalty"
				v.log("Penalty sweep: took the exchange's share of old state #%d", s.Index)
			}
		}
	}
	if v.publishedBy == "user" && s.uIdx >= 0 && c.confs(s.utx) >= v.def.d2 {
		if _, ok := c.unspent(s.uOut()); ok {
			tx := v.ownSweep(s)
			if c.send(tx) == nil {
				wc.learn(tx)
				v.sweepKind = "user"
				v.log("Collected your share of state #%d", s.Index)
			}
		}
	}
}

// VaultView is a summary for tests and the page.
func (w *Wallet) Vault(chain string) (userSats, exchSats int64, states int, closed, sweep string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	v := w.chains[chain].vault
	if v == nil {
		return
	}
	l := v.latest()
	return l.UserSats, l.ExchSats, len(v.states), v.closed, v.sweepKind
}

// AddCash asks the exchange for $10,000 of test cash.
func (w *Wallet) AddCash() (int64, error) {
	var r CashResp
	err := w.call("/v1/cash", CashReq{w.Account}, &r)
	if err == nil {
		if r.Added == 0 {
			r.Added = 1_000_000 // an older exchange always added $10,000
		}
		w.NoteEvent("cash", "", 0, r.Added) // wallet_history.go
	}
	return r.CashCents, err
}

// Admin changes the exchange's behaviour or price (test networks only).
func (w *Wallet) Admin(chain, mode string, price int64) error {
	return w.call("/v1/admin", AdminReq{chain, mode, price}, nil)
}
