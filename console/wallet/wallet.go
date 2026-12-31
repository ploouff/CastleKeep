package wallet

// The user's wallet as a separate program (Bitcoin and Litecoin). It holds
// only the user's keys and revocation secrets, reads the chain itself, and
// checks everything the exchange sends before signing or broadcasting.
//
// Test networks only. Not audited.

import (
	"encoding/hex"
	"sync"
	"sync/atomic"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/store"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/wire"
)

// wChain is a coin at one exchange: the vault there, and the wallet's own coins.
type wChain struct {
	*nodes.Purse
	Vault *WVault
	Old   []*WVault // closed before it, with something still to collect or to wait for (wallet/btc_earlier.go); saved
	Seek            // the file may be from before a vault was opened (wallet/catchup.go)
}

type WVault struct {
	heldBase
	ID     string
	Key    *btcec.PrivateKey
	Def    *rules.VaultDef
	Gens   []*rules.Vgen
	States []*rules.Pstate
	Fund   *wire.MsgTx // the deposit, broadcast only after the exchange signed everything

	SpliceTx       *wire.MsgTx
	SpliceFinished bool

	// unfinished steps (wallet/finish.go)
	Next    []byte     // the secret for the next state: the exchange gets its hash with each request; saved
	Wait    *TradeNote // the newest state's commit is sent, but its answer isn't in; what to write down then; saved
	WaitWhy string     // why not

	towerOffer bool       // the separate watchtower may hold the state offered for next
	towerHigh  bool       // and that one pays the user more than their deposit, so it could publish it
	towerTry   bool       // the newest state is only an offer, being sent to the watchtower (towerBefore)
	towerOver  bool       // the next update to it replaces that state with the real newest one (dropUTXO)
	Splices    []*wSplice // splices signed and sent without an answer; saved

	ExitSent    bool
	exitSeen    bool // an exit request for it is on the chain, or waiting
	SettleTx    *wire.MsgTx
	CloseTx     *wire.MsgTx // whatever closed the vault (settlement, pay-back or a published state)
	Published   *rules.Pstate
	PublishedBy string
	SweepKind   string
	sweepSure   bool // the penalty sweep is in a block
}

// Wallet is one user's wallet program, at one exchange. For each further
// exchange it has another Wallet with the same coins (wallet/exchanges.go).
type Wallet struct {
	Mu       *sync.Mutex // one for all the exchanges
	Base     string      // the exchange's address
	Account  string
	Name     string            // shown on the page; the account id starts with it
	WT       bool              // the user's watchtower
	AcctKey  *btcec.PrivateKey // signs every request to the exchange (exchange/shared.go); saved
	Chains   map[string]*wChain
	EVM      map[string]*WEth // EVM chains by ID
	Placed   map[int]*wOrder
	SwapOpen *wSwap   // a swap that isn't finished (wallet/finish.go); saved
	Asked    []wAsked // orders asked for without hearing back (wallet/finish.go); saved

	// messages for the page (wallet/notices.go); not saved
	NoticeList []wNotice
	noticeSeq  int
	noticeRun  string
	placing    bool                 // PlaceStop is signing what matched straight away
	fillAt     map[string]time.Time // when Tick last asked for fills, per coin

	// saving (exchange/save.go)
	File, SaveErr string
	LastSaved     []byte
	Seal          *store.SealKey // password for the file (store/save_password.go); nil: plain text
	kept          WSave          // saved chains this run doesn't use, written back unchanged

	// a separate watchtower program (watchtower/watchtower.go); tower and towerToken are saved
	Tower, TowerToken string
	towerSent         string // towerPrint of the last update it accepted
	TowerErr          string
	TowerAt           time.Time
	TowerStat         *talk.TowerStatus
	lateFill          map[int]bool       // orders it has told about a fill that came too late (mayFill, exchange/book.go)
	TowerKnew         []talk.TowerNewest // what it had before this wallet's first update (wallet/catchup.go)
	TowerAsked        bool               // towerKnew has been asked for, or isn't needed
	More              []*wMore           // other watchtowers beside it (wallet/watchers.go); saved

	// answers to the exchange's read-only calls, reused for a moment (door/limits.go)
	Reads readCache

	Server string // a shared server it uses (-server, wallet/server.go); saved

	KeptCopy *wBackup // an encrypted backup kept by the watchtower (wallet/backup.go); saved

	Res     *wReserves        // its checks of the exchange's proof of reserves (exchange/reserves.go); not saved
	Hist    []HEntry          // its history (wallet/history.go); saved
	histOld map[string]hTotal // trades too old for hist, in short; saved
	Values  []hValue          // the account's value over time; saved

	alerts     []WAlert            // price alerts (wallet/alerts.go); saved
	alertsDone []wAlertDone        // the last few that went off; saved
	Favs       []string            // favourite coins, kept at the top of Markets (wallet/chart_markets.go); saved
	buyMu      sync.Mutex          // held while a one-step buy does a step (taken before mu)
	Buys       map[string]*WBuy    // one-step buys by chain (wallet/buy.go); saved
	Regular    []*WRegular         // and the ones it starts by itself (wallet/regular.go); saved
	IntoVault  map[string]int64    // cents from limit orders on their way to the dollar vault (moveInTick, wallet/dollars.go); saved
	IntoNext   time.Time           // when it's tried again
	Paid       wPaid               // being paid by username (wallet/friends.go); whether it's on is saved
	friends    map[string]*wFriend // who this wallet paid by username; saved
	TwoStepNew []byte              // two-step sign-in key being set up, until it is turned on (watchtower/twostep.go); not saved

	// several exchanges (wallet/exchanges.go)
	main     *Wallet                        // the wallet at the first exchange; nil: this is it
	others   []*Wallet                      // the first one's: the wallets at the other exchanges; saved
	Key      string                         // names this exchange on the page: "main", "x1", "x2"...; saved
	at       string                         // where the list of exchanges says it is: a web address, or a path on the server; saved
	Picked   string                         // the first one's: the exchange the page shows; saved
	AutoBest bool                           // the first one's: pick the best price; saved
	cashSeen *int64                         // the cash there, the last time it answered
	exch     atomic.Pointer[talk.AboutResp] // what the exchange calls itself; saved
	moved    atomic.Pointer[string]         // its address, if it isn't base
	Quiet    atomic.Pointer[exchQuiet]      // it isn't answering
	many     atomic.Bool                    // there's more than one
	ShowNow  atomic.Bool                    // this one was put back from an older copy and asks what the wallet has (exchange/put_back.go)
	List     exchangeList

	// on the practice chain (app_rob.go) the exchange and the watchtower run in this program
	ExchHere, TowerHere door.Asker
}

func NewWallet(exchangeURL string, cfgs map[string]nodes.UTXOConfig, rpc map[string]string) (*Wallet, error) {
	k, _ := btcec.NewPrivateKey()
	ak, _ := btcec.NewPrivateKey()
	w := &Wallet{Mu: &sync.Mutex{}, Key: MainKey, Base: exchangeURL, Account: hex.EncodeToString(basics.Xonly(k))[:16], WT: true, Chains: map[string]*wChain{}, AcctKey: ak}
	for id, cfg := range cfgs {
		c, err := nodes.DialChain(rpc[id])
		if err != nil {
			return nil, err
		}
		if cfg.Network == "signet" {
			c.RPC.Kept = &nodes.BTCKept{} // nodes/btc_keep.go
		}
		wk, _ := btcec.NewPrivateKey()
		hd, err := nodes.NewHDWallet(nil, 0, -1, nil)
		if err != nil {
			return nil, err
		}
		w.Chains[id] = &wChain{Purse: &nodes.Purse{ID: id, Cfg: cfg, C: c, Key: wk, Pay: rules.WalletScript(wk), HD: hd}}
	}
	w.Reads.more = w.forgetNodes
	return w, nil
}

// forgetNodes: what the wallet did may have changed what's on the chains.
func (w *Wallet) forgetNodes() {
	for _, wc := range w.Chains {
		wc.C.RPC.Forget()
	}
}

func (v *WVault) Gen() *rules.Vgen      { return v.Gens[len(v.Gens)-1] }
func (v *WVault) Latest() *rules.Pstate { return v.States[len(v.States)-1] }

// WalletScript is the wallet's address for receiving coins: a new one each
// time coins have arrived at the last (nodes/addresses.go).
func (w *Wallet) WalletScript(chain string) []byte {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	return w.Chains[chain].HD.Receive()
}

// AddCoins records a coin paid to the wallet (usually to WalletScript).
func (w *Wallet) AddCoins(chain string, op wire.OutPoint, amt int64) {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	wc := w.Chains[chain]
	script := wc.HD.Receive()
	if r, err := wc.C.RPC.GetTxOut(&op.Hash, op.Index, true); err == nil && r != nil {
		if s, err := hex.DecodeString(r.ScriptPubKey.Hex); err == nil && wc.Ours(s) {
			script = s
		}
	}
	wc.AddCoin(op, amt, script)
}

// Balance is the wallet's unspent coins on a chain (mempool included).
func (w *Wallet) Balance(chain string) int64 {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	wc := w.Chains[chain]
	var sum int64
	for _, u := range wc.Coins {
		if wc.Live(u) {
			sum += u.Amt
		}
	}
	return sum
}

// pick chooses unspent coins worth at least need, oldest first (confirmed
// only if confirmed is set, none of those in skip), plus any other coins at
// the same addresses, so no coin stays behind at an address whose key the
// spend shows.
func (wc *wChain) pick(need int64, confirmed bool, skip map[wire.OutPoint]*wire.TxOut) ([]nodes.UTXO, int64) {
	var out []nodes.UTXO
	var in int64
	taken := map[wire.OutPoint]bool{}
	usable := func(u nodes.UTXO) bool {
		if _, ok := skip[u.Op]; ok || taken[u.Op] || !wc.Live(u) {
			return false
		}
		if confirmed {
			if n, ok := wc.C.Seen(u.Op.Hash); !ok || n < 1 {
				return false
			}
		}
		return true
	}
	for _, u := range wc.Coins {
		if in >= need {
			break
		}
		if !usable(u) {
			continue
		}
		taken[u.Op] = true
		out = append(out, u)
		in += u.Amt
		for _, o := range wc.Coins {
			if string(wc.ScriptOf(o)) == string(wc.ScriptOf(u)) && string(wc.ScriptOf(u)) != string(wc.Pay) && usable(o) {
				taken[o.Op] = true
				out = append(out, o)
				in += o.Amt
			}
		}
	}
	return out, in
}

func (w *Wallet) chain(id string) (*wChain, error) {
	wc, ok := w.Chains[id]
	if !ok {
		return nil, basics.UserErr("Unknown chain.")
	}
	return wc, nil
}

func (w *Wallet) openVault(id string) (*wChain, *WVault, error) {
	wc, err := w.chain(id)
	if err != nil {
		return nil, nil, err
	}
	if wc.Vault == nil || wc.Vault.Closed != "" {
		return nil, nil, basics.UserErr("Open a vault first.")
	}
	return wc, wc.Vault, nil
}

// ------------------------------------------------------------------ opening

// Open locks sats into a new vault. The deposit is built and signed first,
// but only broadcast once the exchange's signatures on the exit request, the
// pay-back and state #0 have all been checked.
func (w *Wallet) Open(chain string, sats int64) error { return w.OpenAs(chain, sats, false) }

// OpenHidden locks sats into a hidden-key vault (rules/vault_btc_hidden.go): only hashes of
// its scripts are on the chain until coins move, with new keys for every step.
func (w *Wallet) OpenHidden(chain string, sats int64) error { return w.OpenAs(chain, sats, true) }

func (w *Wallet) OpenAs(chain string, sats int64, hidden bool) error {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	wc, err := w.chain(chain)
	if err != nil {
		return err
	}
	if wc.Vault != nil && wc.Vault.Closed == "" {
		return basics.UserErr("You already have an open vault.")
	}
	if err := w.findVaults(wc); err != nil { // the file may be from before one was opened
		return err
	}
	if wc.Vault != nil && wc.Vault.Closed == "" {
		return basics.UserErr("You already have an open vault: your wallet has just found it again at the exchange.")
	}
	vk := wc.HD.VaultKey(wc.HD.Next) // the number of UserPay
	req := talk.OpenKeysReq{Account: w.Account, Chain: chain, UserPay: wc.HD.Fresh()}
	if hidden {
		// vk only seeds this vault's key chain; the payouts get new addresses.
		c, err := rules.PrivateChain(vk)
		if err != nil {
			return err
		}
		req.Hidden, req.UserChain, req.UserAnchor, req.UserSweep = true, c.Public(), wc.HD.Fresh(), wc.HD.Fresh()
	} else {
		req.UserPub = basics.Xonly(vk)
	}
	var keys talk.OpenKeysResp
	req.NoDust = true
	if err := w.Call("/v1/open/keys", req, &keys); err != nil {
		return err
	}
	if err := rules.TakeTerms(keys, hidden, wc.Cfg.ExitDelay, wc.Cfg.PenaltyDelay); err != nil {
		return err
	}
	var def *rules.VaultDef
	if hidden {
		if def, err = rules.NewHiddenDef(req.UserChain, keys.ExchChain, req.UserPay, req.UserAnchor, req.UserSweep, keys.ExchPay, wc.Cfg.ExitDelay, wc.Cfg.PenaltyDelay); err != nil {
			return basics.UserErr("The exchange sent a bad key chain: %v", err)
		}
	} else {
		if def, err = rules.NewVaultDef(basics.Xonly(vk), keys.ExchPub, req.UserPay, keys.ExchPay, wc.Cfg.ExitDelay, wc.Cfg.PenaltyDelay); err != nil {
			return basics.UserErr("The exchange sent a bad key: %v", err)
		}
		def.Anchors = true
		if err := def.SetMuSig2(keys.MuSig2); err != nil {
			return basics.UserErr("The exchange sent keys that can't be combined: %v", err)
		}
	}
	def.NoDust = keys.NoDust
	fund, err := wc.BuildDeposit(def.VaultScript(0), sats)
	if err != nil {
		return err
	}
	out := wire.OutPoint{Hash: fund.TxHash(), Index: 0}
	us := new(secrets).secret(vk, 0) // (wallet/catchup.go)
	uh := basics.Hash32(us)
	var st talk.OpenStartResp
	if err := w.Call("/v1/open/start", talk.OpenStartReq{VaultID: keys.VaultID, Amt: sats, FundOut: out, UHash: uh}, &st); err != nil {
		return err
	}
	g := def.BuildGen(0, out, sats, sats, 0)
	s0, err := def.BuildState(g, 0, 0, "Opening balance", sats, 0, st.RHash, uh)
	if err != nil {
		return err
	}
	if !def.TakeGen(rules.TheExchange, g, s0, st.ExitSig, st.RefundSig, st.ExchSigU) {
		return basics.UserErr("A signature from the exchange doesn't check out, so the deposit was not sent.")
	}
	s0.USecret = us
	g.ExitSigU, g.RefundSigU = def.SignGen(g, vk)
	s0.UserSigE = def.SignState(rules.TheUser, g, s0, vk)
	if err := w.Call("/v1/open/finish", talk.OpenFinishReq{VaultID: keys.VaultID, ExitSig: g.ExitSigU, RefundSig: g.RefundSigU, UserSigE: s0.UserSigE}, nil); err != nil {
		return err
	}
	before := wc.Vault
	wc.Vault = &WVault{heldBase: heldBase{Looks: Looks{Sure: true}}, ID: keys.VaultID, Key: vk, Def: def, Gens: []*rules.Vgen{g}, States: []*rules.Pstate{s0}, Fund: fund}
	kind := "a new vault"
	if hidden {
		kind = "a new hidden-key vault"
	}
	wc.Vault.log("Locked %s into %s; the exchange signed the exit request and pay-back first", basics.FmtCoin(sats, wc.Cfg.Info.Ticker), kind)
	return w.sendDeposit(wc, before) // wallet/finish.go
}

// BuildDeposit signs (but doesn't send) a payment of sats to script. Change
// goes to a new address. The fee is the current rate for its size, at least
// TxFee (nodes/btc_fees.go): it's signed, measured and built again if it needs more.
func (wc *wChain) BuildDeposit(script []byte, sats int64) (*wire.MsgTx, error) {
	var change []byte
	fee := int64(nodes.TxFee)
	for try := 0; ; try++ {
		tx := wire.NewMsgTx(2)
		prevs := map[wire.OutPoint]*wire.TxOut{}
		coins, in := wc.pick(sats+fee, false, nil)
		if in < sats+fee {
			t := wc.Cfg.Info.Ticker
			if in >= sats {
				return nil, basics.UserErr("Your wallet holds %s, and locking %s also needs a network fee of about %s. Lock a little less.", basics.FmtCoin(in, t), basics.FmtCoin(sats, t), basics.FmtCoin(fee, t))
			}
			return nil, basics.UserErr("Your wallet holds %s.", basics.FmtCoin(in, t))
		}
		for _, u := range coins {
			op := u.Op
			tx.AddTxIn(wire.NewTxIn(&op, nil, nil))
			prevs[op] = wire.NewTxOut(u.Amt, wc.ScriptOf(u))
		}
		tx.AddTxOut(wire.NewTxOut(sats, script))
		if ch := in - sats - fee; ch > 546 {
			if change == nil {
				change = wc.HD.Fresh()
			}
			tx.AddTxOut(wire.NewTxOut(ch, change))
		}
		if err := wc.SignInputs(tx, prevs); err != nil {
			return nil, err
		}
		if want := wc.C.FeeFor(nodes.Vsize(tx)); want > fee && try < 3 {
			fee = want
			continue
		}
		return tx, nil
	}
}

// Leaving: the chain, or the node's list of waiting transactions, has an exit
// request for one of the vault's outputs.
func (v *WVault) Leaving(c *nodes.ChainConn) bool {
	for _, g := range v.Gens {
		if c.IsSeen(g.ExitTx) {
			return true
		}
	}
	return false
}

// sendExit asks for an exit from the vault's newest output. If what should
// have paid into it never got to the chain (the exchange said that it's adding
// buying capacity, but the node doesn't know the transaction), then from the
// one before, whose newest state still counts.
func (v *WVault) sendExit(wc *wChain) error {
	var why error
	for i := len(v.Gens) - 1; i >= 0; i-- {
		g := v.Gens[i]
		err := wc.C.Send(v.Def.SignedExit(g))
		if err == nil || err == nodes.ErrQuiet {
			if v.ExitSent = true; g != v.Gen() {
				v.log("The exchange's deposit of buying capacity isn't on the chain, so your exit is from the vault as it was before")
			}
			return nil
		}
		if why == nil {
			why = err
		}
		if !wc.C.UnknownID(g.VaultOut.Hash) {
			break
		}
	}
	return why
}

// Cheat publishes the user's copy of whichever state paid the user most
// (a demo of a cheating user; the exchange holds the secret to punish it).
func (w *Wallet) Cheat(chain string) error {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	wc, v, err := w.openVault(chain)
	if err != nil {
		return err
	}
	g := v.Gen()
	if !wc.C.IsSeen(g.ExitTx) { // the state spends the exit request
		return basics.UserErr("Request an exit first.")
	}
	var pick *rules.Pstate
	for _, s := range v.States {
		if s.Gen == len(v.Gens)-1 && s.ExchSigU != nil && (pick == nil || s.UserSats > pick.UserSats) {
			pick = s
		}
	}
	if pick == nil {
		return basics.UserErr("This copy of your wallet has no state it could publish.")
	}
	tx := v.Def.SignedState(rules.TheUser, g, pick, v.Key)
	return w.post(wc, tx, func() func() {
		v.Published, v.PublishedBy, v.CloseTx, v.Closed = pick, "user", tx, "published"
		return v.Reopen
	})
}

// ------------------------------------------------------------------ capacity (splice)

// finishSplice swaps the secrets for the last pre-splice state, once the
// splice is confirmed.
func (w *Wallet) finishSplice(wc *wChain, v *WVault) {
	if v.SpliceTx == nil || v.SpliceFinished || v.ExchFault != "" || wc.C.Confs(v.SpliceTx) == 0 {
		return
	}
	prev := rules.LastOfGen(v.States, len(v.Gens)-2)
	if prev == nil {
		return
	}
	if prev.USecret == nil { // (wallet/catchup.go: an older vault's secrets can't be made again)
		if !v.Blocked {
			v.Blocked = true
			w.notify(wc.ID, "This copy of your wallet was from before you got buying capacity here. "+settleOnly)
		}
		return
	}
	var cr talk.CommitResp
	if err := w.Call("/v1/capacity/finish", talk.CapacityFinishReq{VaultID: v.ID, USecretPrev: prev.USecret}, &cr); err != nil {
		return
	}
	v.SpliceFinished = true
	v.gotSecret(prev, cr.RSecretPrev)
}

// coinAt asks the wallet's own node about a coin (takeSplice).
func (wc *wChain) coinAt(op wire.OutPoint) (rules.NewCoin, error) {
	r, err := wc.C.RPC.GetTxOut(&op.Hash, op.Index, true)
	if wc.C.Heard(err) != nil || r == nil {
		return rules.NewCoin{}, laterErr{basics.UserErr("Your wallet can't find the coins that the exchange wants to add. Nothing was signed; try again in a moment.")}
	}
	script, _ := hex.DecodeString(r.ScriptPubKey.Hex)
	amt, _ := btcutil.NewAmount(r.Value)
	return rules.NewCoin{Amt: int64(amt), Script: script}, nil
}

// ------------------------------------------------------------------ watchtower

// Tick is the user's watchtower and wallet upkeep. It runs after every block.
func (w *Wallet) Tick() {
	go w.lookForExchanges() // wallet/exchanges.go
	w.cardTick()            // wallet/friends.go
	w.inboxTick()           // wallet/requests.go
	for _, e := range w.Everywhere() {
		go e.Knock(false)
		e.evmWarm()
		e.TickOne()
		e.BuyTick() // wallet/buy.go
		e.RegularTick(time.Now())
		e.moveInTick() // wallet/dollars.go
	}
}

func (w *Wallet) TickOne() {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	w.showTick(time.Now()) // exchange/put_back.go
	for _, wc := range w.Chains {
		w.resendDeposit(wc)
		if w.main == nil { // the coins are the same at every exchange
			for _, tx := range wc.C.SendAgain() {
				wc.Unlearn(tx)
			}
			w.Scan(wc, false)
			wc.PruneSpent()
		}
		if v := wc.Vault; v != nil {
			w.SureOf(BTCHeld{w, wc, v}, false)
			w.finishSplice(wc, v)
			w.watch(wc, v)
			if v.Closed != "" {
				w.closedUnfinished(wc.ID, v)
			}
			w.vaultNews(wc, v) // wallet/lookout.go
		}
		w.watchOld(wc)   // wallet/btc_earlier.go
		w.findVaults(wc) // wallet/catchup.go
		w.autoBump(wc)
	}
	w.ethTick()
	w.CheckAsked(time.Now()) // wallet/finish.go
	ids := []string{"btc", "ltc"}
	for _, c := range nodes.EVMAll() {
		ids = append(ids, c.ID)
	}
	for _, n := range basics.USDNets {
		ids = append(ids, n.ID)
	}
	for _, c := range ids {
		if _, err := w.VaultID(c); err != nil {
			continue
		}
		if time.Since(w.fillAt[c]) < w.Reads.slow() { // a crowd (exchange/page.go)
			w.finishFirst(c)
			continue
		}
		if w.fillAt == nil {
			w.fillAt = map[string]time.Time{}
		}
		w.fillAt[c] = time.Now()
		w.SignFills(c) // finishes what's unfinished first
	}
	if s := w.SwapOpen; s != nil { // with neither vault open any more, nothing above looks at it
		_, err1 := w.VaultID(s.From)
		if _, err2 := w.VaultID(s.To); err1 != nil && err2 != nil {
			w.swapFinish()
		}
	}
	w.dropLeft(time.Now()) // wallet/finish.go
	w.orderNews()          // wallet/notices.go
	w.TowerSend(false)
	w.moreTick(time.Now()) // wallet/watchers.go
	w.reservesTick(time.Now())
	w.Keep()
}

// ownSweep collects the user's delayed share of a state the user published.
func (v *WVault) ownSweep(s *rules.Pstate) *wire.MsgTx {
	return s.U.OwnPath(v.Def, s.UAmt).SweepTx(s.UOut(), v.Def.D2, v.Key, v.Def.UserPay)
}

func (v *WVault) Reopen() {
	v.SettleTx, v.CloseTx, v.CloseSure, v.Closed = nil, nil, false, ""
	v.Published, v.PublishedBy, v.exitSeen = nil, "", false
}

// closedGen is the generation it was closed from (-1: none is known).
func (v *WVault) closedGen() int {
	switch {
	case v.Closed == "published" && v.Published != nil:
		return v.Published.Gen
	case v.Closed == "claimed" && v.CloseTx != nil:
		for i, g := range v.Gens {
			if g.RefundTx.TxHash() == v.CloseTx.TxHash() {
				return i
			}
		}
	case v.Closed == "settled":
		return len(v.Gens) - 1
	}
	return -1
}

func (w *Wallet) watch(wc *wChain, v *WVault) {
	c := wc.C
	if v.Closed != "" && !v.CloseSure {
		if c.Confs(v.CloseTx) > 0 {
			v.CloseSure = true
		} else if v.SweepKind == "" && rules.Undone(c, v.CloseTx, v.Gens, v.closedGen()) {
			v.log("What closed your vault didn't make it into a block")
			v.Reopen()
		}
	}
	if v.Closed == "" && len(v.States) > 0 && time.Since(v.ended) >= LookAgain {
		w.settledSince(wc, v)
	}
	if v.Closed == "" {
		for gi, g := range v.Gens {
			if !c.IsSeen(g.ExitTx) {
				continue
			}
			v.exitSeen = true
			if g.RefundSigU != nil && g.RefundSigX != nil && c.IsSeen(g.RefundTx) {
				v.CloseTx, v.Closed = v.Def.SignedRefund(g), "claimed"
				wc.Learn(v.CloseTx)
				return
			}
			for _, s := range v.States {
				if s.Gen != gi {
					continue
				}
				if c.IsSeen(s.Etx) {
					v.Published, v.PublishedBy, v.Closed = s, "exchange", "published"
					v.CloseTx = s.Etx
					wc.Learn(s.Etx)
					v.log("The exchange published state #%d", s.Index)
				}
				if c.IsSeen(s.Utx) {
					if v.CloseTx == nil && w.Tower != "" {
						// Only our own copy, signed by us: this wallet didn't send it, so the watchtower did.
						v.log("Your separate watchtower published your latest state #%d", s.Index)
					}
					v.Published, v.PublishedBy, v.Closed = s, "user", "published"
					v.CloseTx = s.Utx
				}
			}
			if v.Closed != "" || !w.WT || c.Confs(g.ExitTx) == 0 {
				break
			}
			// Nobody has published. If our latest state in this generation
			// pays us more than our deposit, publish it: the pay-back after
			// the window would only return deposits.
			var l *rules.Pstate
			for _, s := range v.States {
				if s.Gen == gi {
					l = s
				}
			}
			if l != nil && l.UserSats > g.UserDep && w.MayPublish(wc, v, g, l) {
				tx := v.UserCopy(g, l)
				if c.Send(tx) == nil {
					v.Published, v.PublishedBy, v.Closed = l, "user", "published"
					v.CloseTx = tx
					v.log("Your watchtower published your latest state #%d", l.Index)
				}
			}
			break
		}
		if v.Closed == "" {
			if v.ExitSent && len(v.Gens) > 1 && c.Unknown(v.Gen().ExitTx) && c.UnknownID(v.Gen().VaultOut.Hash) && !v.Leaving(c) {
				v.sendExit(wc)
			}
			return
		}
		// Just found a published state: look at what followed it straight
		// away (a wallet coming back may find the penalty sweep already done).
	}
	if v.Closed == "published" && v.SweepKind == "penalty" && !v.sweepSure {
		v.sweepSure = c.Confs(v.PenaltySweep(v.Published)) > 0
	}
	if v.Closed != "published" || v.SweepKind != "" {
		return
	}
	s := v.Published
	// The penalty sweep may already be on the chain, sent by a separate
	// watchtower while this wallet was closed (same txid as our own).
	if v.PublishedBy == "exchange" && s.Revoked && s.RSecret != nil && s.RIdx >= 0 {
		if sw := v.PenaltySweep(s); c.IsSeen(sw) {
			wc.Learn(sw)
			v.SweepKind = "penalty"
			v.log("Penalty sweep: the exchange's share of old state #%d is yours (sent by your separate watchtower)", s.Index)
			return
		}
	}
	// Notice when the exchange took a delayed share (ours with our secret,
	// or its own after D2), so the page can say what happened.
	// (Only on a clear answer from the node: this is never looked at again.)
	if v.PublishedBy == "user" && s.UIdx >= 0 && c.Confs(s.Utx) > 0 {
		own := v.ownSweep(s)
		if c.IsSeen(own) { // the program stopped right after sending it
			wc.Learn(own)
			v.SweepKind = "user"
			v.log("Collected your share of state #%d", s.Index)
			return
		}
		if c.Spent(s.UOut()) && c.Unknown(own) {
			v.SweepKind = "exchange-penalty"
			v.log("The exchange used your revocation secret #%d to take your share of old state #%d", s.Index, s.Index)
			return
		}
	}
	if v.PublishedBy == "exchange" && s.RIdx >= 0 && c.Confs(s.Etx) > 0 && !(w.WT && s.Revoked) {
		if c.Spent(s.ROut()) && (!s.Revoked || s.RSecret == nil || c.Unknown(v.PenaltySweep(s))) {
			v.SweepKind = "exchange"
			v.log("The exchange collected its share of state #%d", s.Index)
			return
		}
	}
	if v.PublishedBy == "exchange" && w.WT && s.Revoked && s.RIdx >= 0 && c.Confs(s.Etx) > 0 {
		if _, ok := c.Unspent(s.ROut()); ok {
			tx := v.PenaltySweep(s)
			if c.Send(tx) == nil {
				wc.Learn(tx)
				v.SweepKind = "penalty"
				v.log("Penalty sweep: took the exchange's share of old state #%d", s.Index)
			}
		}
	}
	if v.PublishedBy == "user" && s.UIdx >= 0 && c.Confs(s.Utx) >= v.Def.D2 {
		if _, ok := c.Unspent(s.UOut()); ok {
			tx := v.ownSweep(s)
			if c.Send(tx) == nil {
				wc.Learn(tx)
				v.SweepKind = "user"
				v.log("Collected your share of state #%d", s.Index)
			}
		}
	}
}

// VaultView is a summary for tests and the page.
func (w *Wallet) Vault(chain string) (userSats, exchSats int64, states int, closed, sweep string) {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	v := w.Chains[chain].Vault
	if v == nil {
		return
	}
	l := v.Latest()
	return l.UserSats, l.ExchSats, len(v.States), v.Closed, v.SweepKind
}

// AddCash asks the exchange for $10,000 of test cash.
func (w *Wallet) AddCash() (int64, error) {
	var r talk.CashResp
	err := w.Call("/v1/cash", talk.CashReq{Account: w.Account}, &r)
	if err == nil {
		if r.Added == 0 {
			r.Added = 1_000_000 // an older exchange always added $10,000
		}
		w.NoteEvent("cash", "", 0, r.Added) // wallet/history.go
	}
	return r.CashCents, err
}

// Admin changes the exchange's behaviour or price (test networks only).
func (w *Wallet) Admin(chain, mode string, price int64) error {
	return w.Call("/v1/admin", talk.AdminReq{Chain: chain, Mode: mode, Price: price}, nil)
}
