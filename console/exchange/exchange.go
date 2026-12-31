package exchange

// The exchange as a separate program (Bitcoin and Litecoin). It holds only
// the exchange's keys, its wallet, prices and the cash ledger. It never sees
// the user's private keys: it checks every signature the wallet sends, and
// reads the chain itself to react to exits.
//
// Test networks only. Not audited.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	"castlekeep-console/health"
	http "castlekeep-console/nethttp"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/store"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
)

type XChain struct {
	*nodes.Purse // the exchange's own coins
	XCoin

	// the round of looking at the vaults (nodes/look_ahead.go)
	looked int64           // the block at which every vault was last looked at
	due    map[string]bool // the vaults looked at this round (nil: the node didn't answer)
	Down   bool            // it didn't answer the last round
	turn   nodes.Turns
}

type XVault struct {
	id string
	VaultBase
	Key            *btcec.PrivateKey // this vault's signing key
	Def            *rules.VaultDef
	Gens           []*rules.Vgen
	States         []*rules.Pstate
	Opened         bool // the wallet sent its signatures; the deposit may follow
	Pend           *XPending
	SpliceTx       *wire.MsgTx // the latest splice, if any
	spliceFinished bool
	settleTx       *wire.MsgTx

	// after an exit
	Published   *rules.Pstate
	PublishedBy string
	Closed      string // "settled", "claimed", "published"
	CloseSure   bool   // and what closed it is in a block
	Regained    bool   // what it paid the exchange is among its coins again (regain); saved
	SweepKind   string

	// offers the wallet gave up on (wallet/finish.go): the exchange had signed
	// the user's copy, so the wallet handed over its secret for each. Kept
	// with the secret in case one is published after all.
	Dropped []*rules.Pstate

	// its record in the file (exchange/save.go)
	rec  *xVaultRec
	mark vaultMark
}

type XPending struct {
	Deal
	St  *rules.Pstate
	Gen *rules.Vgen // a splice's
	rules.SpliceHalf
}

// Exchange is the exchange server's state.
type Exchange struct {
	Mu        sync.Mutex
	ID, name  string // what it calls itself (exchange/list.go); saved
	Chains    map[string]*XChain
	Vaults    map[string]*XVault
	CashOf    map[string]int64 // account -> cents
	Tamper    bool             // tests only: corrupt the next signature sent to the wallet
	EVM       map[string]*XEth // EVM chains by ID (eth, pol, base, bnb, avax)
	Books     map[string]*book
	OrderSeq  int
	PutBackAt int64     // it was started from a daily copy made then (exchange/put_back.go)
	firing    bool      // fireTriggers is running (exchange/book.go)
	Tidied    time.Time // when finished orders were last cleared out (tidyBooks)

	// saving (exchange/save.go)
	rounds        sync.Mutex // Tick: one at a time
	File, SaveErr string
	saved         *xParts            // what's in the file and its changes (exchange/save.go)
	Log           store.ChangeLog    // store/save_changes.go
	notice        *talk.Announcement // the operator's message to the wallets (exchange/announce.go); saved
	contact       string             // who runs the server, and how to reach them (exchange/announce.go); saved
	Seal          *store.SealKey     // password for the file (store/save_password.go); nil: plain text
	kept          XSave              // saved chains this run doesn't use, written back unchanged

	// shared mode (exchange/shared.go): other people's wallets over the internet
	IsShared   bool
	AdminToken string            // saved
	AcctKeys   map[string]string // account -> its key (x-only, hex), from its first signed request; saved
	seen       map[string]int64  // signatures already used -> when
	guard      *door.Guard       // limits (door/limits.go)
	Odd        door.OddLog       // what it refused lately (door/odd.go)
	Tell       health.Teller     // messages to the operator (health/tell.go); the address saved
	Beat       atomic.Int64      // when Tick last finished (Unix seconds)

	Starter starterCfg // starter coins for new wallets (exchange/starter.go); saved
	Firsts  []firstPay // first coins sold lately (exchange/first.go); saved
	Fees    FeeCfg     // what it takes on a trade (exchange/fee.go); saved
	Maker   makerCfg   // the exchange's own quotes and moving prices (exchange/maker.go); saved

	CashSeq       map[string]int64     // account -> how many times its cash changed (exchange/reserves.go); saved
	Snaps         reservesCfg          // proof of reserves snapshots (exchange/reserves.go); saved
	Daily         store.DailyCopies    // daily copies of its file (store/save_daily.go)
	stats         map[string]*dayStats // trades and active wallets per UTC day (exchange/health.go); saved
	Health        healthState          // the admin page's health panel (exchange/health.go)
	Feed          feedCfg              // real-world prices (exchange/chart_prices.go); the setting saved
	TamperSwapBuy bool                 // tests: a bad signature from swapBuy, once
	SwapHook      func()               // tests: runs at the start of each swap (x.mu held)

	CountHook func()               // tests: runs whenever a trade is counted (x.mu held)
	Candles   map[string]CandleSet // price history per coin (exchange/chart_prices.go); saved in candles.json
	pace      pace                 // how many wallets are open (exchange/page.go)
	saveAsked atomic.Uint64        // saveSoon: how many have asked for a save,
	saveDone  uint64               // and how many of those are in the file
	HistFrom  map[string]int64     // per coin: the price source has no history before this (saved with the candles)
}

// NewExchange connects to each chain's node. rpc maps chain id to the
// node's RPC address.
func NewExchange(cfgs map[string]nodes.UTXOConfig, rpc map[string]string) (*Exchange, error) {
	x := &Exchange{ID: basics.NewID() + basics.NewID(), name: FirstExchange, Chains: map[string]*XChain{}, Vaults: map[string]*XVault{}, CashOf: map[string]int64{},
		AcctKeys: map[string]string{}, seen: map[string]int64{}}
	for id, cfg := range cfgs {
		c, err := nodes.DialChain(rpc[id])
		if err != nil {
			return nil, err
		}
		k, _ := btcec.NewPrivateKey()
		x.Chains[id] = &XChain{Purse: &nodes.Purse{ID: id, Cfg: cfg, C: c, Key: k, Pay: rules.WalletScript(k)}, XCoin: XCoin{Ticker: cfg.Info.Ticker, Price: cfg.DefaultPrice, Mode: "honest"}}
	}
	return x, nil
}

// WalletScript is where test coins for the exchange's own wallet go.
func (x *Exchange) WalletScript(chain string) []byte { return x.Chains[chain].Pay }

// AddCoins records a coin paid to the exchange's wallet.
func (x *Exchange) AddCoins(chain string, op wire.OutPoint, amt int64) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	x.Chains[chain].Coins = append(x.Chains[chain].Coins, nodes.UTXO{Op: op, Amt: amt, Script: x.Chains[chain].Pay})
}

func (x *Exchange) Handler() http.Handler {
	m := http.NewServeMux()
	m.Handle("/v1/open/keys", authed(x, x.OpenKeys))
	m.Handle("/v1/open/start", authed(x, x.OpenStart))
	m.Handle("/v1/open/finish", authed(x, x.OpenFinish))
	m.Handle("/v1/order", authed(x, x.Order))
	m.Handle("/v1/order/commit", authed(x, x.Commit))
	m.Handle("/v1/order/drop", authed(x, x.Drop)) // wallet/finish.go
	m.Handle("/v1/settle", authed(x, x.settle))
	m.Handle("/v1/vault/look", authed(x, x.LookVault)) // wallet/catchup.go
	m.Handle("/v1/vault/show", authed(x, x.show))      // exchange/put_back.go
	m.Handle("/v1/capacity", authed(x, x.capacity))
	m.Handle("/v1/capacity/commit", authed(x, x.CapacityCommit))
	m.Handle("/v1/capacity/finish", authed(x, x.capacityFinish))
	m.Handle("/v1/cash", authed(x, x.addCash))
	m.Handle("/v1/cashbalance", authed(x, x.cashBalance))
	m.Handle(talk.PagePath, authed(x, x.page)) // several of the page's reads at once (exchange/page.go)
	m.Handle("/v1/admin", door.AdminOnly(x.adminOK, door.Handle(x.Admin)))
	m.Handle("/v1/eth/info", authed(x, x.EthInfo))
	m.Handle("/v1/eth/open", authed(x, x.EthOpen))
	m.Handle("/v1/eth/order", authed(x, x.EthOrder))
	m.Handle("/v1/eth/commit", authed(x, x.ethCommit))
	m.Handle("/v1/eth/capacity", authed(x, x.EthCapacity))
	m.Handle("/v1/eth/capacity/offer", authed(x, x.ethCapacityOffer))
	m.Handle("/v1/eth/settle", authed(x, x.ethSettle))
	m.Handle("/v1/eth/pq/book", authed(x, x.ethBook))
	m.Handle("/v1/eth/pq/pages", authed(x, x.ethPages))
	m.Handle("/v1/swap", authed(x, x.swap))
	m.Handle("/v1/swap/buy", authed(x, x.swapBuy))
	m.Handle("/v1/book/place", authed(x, x.Place))
	m.Handle("/v1/book/cancel", authed(x, x.cancel))
	m.Handle("/v1/book", authed(x, x.BookView))
	m.Handle("/v1/fills/next", authed(x, x.nextFill))
	m.Handle("/v1/info", authed(x, x.Info))
	m.Handle("/v1/starter/info", authed(x, x.StarterInfo))
	m.Handle("/v1/starter", x.starterHandler())
	m.Handle("/v1/first/info", authed(x, x.FirstInfo))
	m.Handle("/v1/first", authed(x, x.First))
	m.Handle("/v1/admin/starter", door.AdminOnly(x.adminOK, door.Handle(x.StarterSet)))
	m.Handle("/v1/admin/fees", door.AdminOnly(x.adminOK, door.Handle(x.SetFees)))
	m.Handle("/v1/admin/maker", door.AdminOnly(x.adminOK, door.Handle(x.makerSet)))
	m.Handle("/v1/admin/reserves", door.AdminOnly(x.adminOK, door.Handle(x.ReservesSet)))
	m.Handle("/v1/admin/prices", door.AdminOnly(x.adminOK, door.Handle(x.pricesSet)))
	m.Handle("/v1/admin/health", door.AdminOnly(x.adminOK, door.Handle(x.healthView))) // exchange/health.go
	m.Handle("/v1/admin/newlink", door.AdminOnly(x.adminOK, door.Handle(x.newLink)))   // door/odd.go
	m.Handle("/v1/admin/tell", door.AdminOnly(x.adminOK, door.Handle(x.tellSet)))      // health/tell.go
	// Public and unsigned, like the reserves: the price history is the same for everyone.
	m.Handle(talk.AboutPath, door.Handle(func(talk.Empty) (talk.AboutResp, error) { return x.About(), nil })) // exchange/list.go
	m.Handle(talk.CandlesPath, door.Handle(x.CandlesView))
	m.Handle(talk.MarketsPath, door.Handle(x.markets))
	m.Handle(talk.AnnouncePath, door.Handle(x.announced)) // exchange/announce.go
	m.Handle("/v1/admin/announce", door.AdminOnly(x.adminOK, door.Handle(x.AnnounceSet)))
	m.Handle("/v1/admin/contact", door.AdminOnly(x.adminOK, door.Handle(x.ContactSet)))
	m.HandleFunc(talk.ReservesPath, func(w http.ResponseWriter, r *http.Request) { door.WriteJSON(w, x.Reserves()) }) // public: anyone may look
	m.Handle(talk.ReservesProof, authed(x, x.ReservesProofFor))
	m.Handle("/v1/state", door.AdminOnly(x.adminOK, door.Handle(x.State)))
	m.Handle("/v1/tick", door.AdminOnly(x.adminOK, door.Handle(func(talk.Empty) (talk.Empty, error) { x.Tick(); return talk.Empty{}, nil })))
	// Save after every request (only writes when something changed).
	return door.WatchOdd(&x.Odd, door.PerAddress(x.limits, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	x.Mu.Lock()
	defer x.Mu.Unlock()
	if x.saveDone < n {
		x.Save()
	}
}

func (x *Exchange) cashBalance(r talk.CashReq) (talk.CashResp, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	return talk.CashResp{CashCents: x.CashOf[r.Account], Seq: x.CashSeq[r.Account], Hold: x.cashReserved(r.Account) + x.CashHeld(r.Account, "", false)}, nil
}

func (v *XVault) Gen() *rules.Vgen      { return v.Gens[len(v.Gens)-1] }
func (v *XVault) Latest() *rules.Pstate { return v.States[len(v.States)-1] }

func (x *Exchange) vault(id string) (*XVault, *XChain, error) {
	v, ok := x.Vaults[id]
	if !ok {
		return nil, nil, basics.UserErr("Unknown vault.")
	}
	xc := x.Chains[v.Chain]
	if xc.Down {
		return nil, nil, basics.DownErr(fmt.Sprintf("The exchange can't reach its %s node right now. It tries again every few seconds.", xc.Cfg.Info.Name))
	}
	v.touched = true
	return v, xc, nil
}

// ------------------------------------------------------------------ opening

func (x *Exchange) OpenKeys(r talk.OpenKeysReq) (talk.OpenKeysResp, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	xc, ok := x.Chains[r.Chain]
	if !ok {
		return talk.OpenKeysResp{}, basics.UserErr("Unknown chain.")
	}
	if xc.Mode == "offline" {
		return talk.OpenKeysResp{}, basics.UserErr("The exchange is offline.")
	}
	if err := x.VaultRoom(r.Account); err != nil {
		return talk.OpenKeysResp{}, err
	}
	if !rules.Payable(r.UserPay) {
		return talk.OpenKeysResp{}, basics.UserErr("Your payout address isn't one the vault can pay (SegWit or Taproot).")
	}
	k, _ := btcec.NewPrivateKey()
	var def *rules.VaultDef
	var err error
	resp := talk.OpenKeysResp{ExchPay: xc.Pay}
	if r.Hidden {
		// Hidden keys (rules/vault_btc_hidden.go): k only seeds this vault's key chain.
		c, err := rules.PrivateChain(k)
		if err != nil {
			return talk.OpenKeysResp{}, err
		}
		if def, err = rules.NewHiddenDef(r.UserChain, c.Public(), r.UserPay, r.UserAnchor, r.UserSweep, xc.Pay, xc.Cfg.ExitDelay, xc.Cfg.PenaltyDelay); err != nil {
			return talk.OpenKeysResp{}, basics.UserErr("%v", err)
		}
		resp.Hidden, resp.ExchChain = true, c.Public()
	} else {
		if def, err = rules.NewVaultDef(r.UserPub, basics.Xonly(k), r.UserPay, xc.Pay, xc.Cfg.ExitDelay, xc.Cfg.PenaltyDelay); err != nil {
			return talk.OpenKeysResp{}, basics.UserErr("%v", err)
		}
		def.Anchors = true
		if err := def.SetMuSig2(rules.NewVaultsMuSig2); err != nil {
			return talk.OpenKeysResp{}, err
		}
		resp.ExchPub, resp.MuSig2 = basics.Xonly(k), def.Musig
	}
	def.NoDust, resp.NoDust = r.NoDust, r.NoDust
	v := &XVault{id: basics.NewID(), VaultBase: VaultBase{Account: r.Account, Chain: r.Chain}, Key: k, Def: def}
	x.Vaults[v.id] = v
	resp.VaultID, resp.Delay, resp.D2, resp.Anchors = v.id, def.Delay, def.D2, def.Anchors
	return resp, nil
}

func (x *Exchange) OpenStart(r talk.OpenStartReq) (talk.OpenStartResp, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	v, xc, err := x.vault(r.VaultID)
	if err != nil {
		return talk.OpenStartResp{}, err
	}
	if xc.Mode == "offline" {
		return talk.OpenStartResp{}, basics.UserErr("The exchange is offline.")
	}
	if len(v.Gens) > 0 {
		return talk.OpenStartResp{}, basics.UserErr("This vault is already set up.")
	}
	if r.Amt < 100_000 {
		return talk.OpenStartResp{}, basics.UserErr("Lock at least 0.001.")
	}
	g := v.Def.BuildGen(0, r.FundOut, r.Amt, r.Amt, 0)
	rs, rh := rules.NewSecret()
	st, err := v.Def.BuildState(g, 0, 0, "Opening balance", r.Amt, 0, rh, r.UHash)
	if err != nil {
		return talk.OpenStartResp{}, basics.UserErr("%v", err)
	}
	st.RSecret = rs
	g.ExitSigX, g.RefundSigX = v.Def.SignGen(g, v.Key)
	st.ExchSigU = v.Def.SignState(rules.TheExchange, g, st, v.Key)
	v.Gens, v.States = []*rules.Vgen{g}, []*rules.Pstate{st}
	return talk.OpenStartResp{ExitSig: g.ExitSigX, RefundSig: g.RefundSigX, RHash: rh, ExchSigU: x.maybeTamper(st.ExchSigU)}, nil
}

func (x *Exchange) OpenFinish(r talk.OpenFinishReq) (talk.Empty, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	v, xc, err := x.vault(r.VaultID)
	if err != nil || len(v.Gens) == 0 {
		return talk.Empty{}, basics.UserErr("Unknown vault.")
	}
	g := v.Gen()
	if !v.Def.TakeGen(rules.TheUser, g, v.Latest(), r.ExitSig, r.RefundSig, r.UserSigE) {
		return talk.Empty{}, basics.UserErr("A signature from the wallet doesn't check out.")
	}
	v.Opened = true
	kind := "Vault"
	if v.Def.Hidden {
		kind = "Hidden-key vault"
	}
	v.log("%s opened with %s, waiting for the deposit", kind, basics.FmtCoin(g.VaultAmt, xc.Cfg.Info.Ticker))
	return talk.Empty{}, nil
}

// ------------------------------------------------------------------ trading (exchange/trade.go)

func (v *XVault) vid() string { return v.id }
func (v *XVault) begun() bool { return v.Opened }
func (v *XVault) over() bool  { return v.Closed != "" }
func (v *XVault) open() bool  { return len(v.States) > 0 && v.Closed == "" }
func (v *XVault) idle() bool  { return v.Pend == nil }

func (v *XVault) now() rules.Split {
	if len(v.States) == 0 {
		return rules.Split{Index: -1}
	}
	return v.Latest().Split()
}

func (v *XVault) pending() (*Deal, rules.Split) {
	if v.Pend == nil {
		return nil, rules.Split{}
	}
	return &v.Pend.Deal, v.Pend.St.Split()
}

// there: the vault's current output is confirmed, no exit has started and
// every state but the latest is revoked.
func (v *XVault) there(x *Exchange) error {
	xc, g := x.Chains[v.Chain], v.Gen()
	if n, _ := xc.C.Seen(g.VaultOut.Hash); n == 0 {
		return basics.UserErr("The latest deposit into this vault hasn't confirmed yet: it needs a block first.")
	}
	// The wallet says where its deposit is and how much it holds, so look. (A
	// transaction's number covers its outputs: once is enough.)
	if !g.There && !xc.C.Pays(g.VaultOut, g.VaultAmt, v.Def.VaultScript(g.Num)) {
		return basics.UserErr("The exchange can't find this vault's deposit: %s paid to the vault's address.", basics.FmtCoin(g.VaultAmt, xc.Ticker))
	}
	g.There = true
	for _, gg := range v.Gens {
		if xc.C.IsSeen(gg.ExitTx) {
			return basics.UserErr("Trading is frozen while an exit request is in progress.")
		}
	}
	for _, s := range v.States[:len(v.States)-1] {
		if !s.Revoked {
			return basics.UserErr("An older state hasn't been revoked yet.")
		}
	}
	return nil
}

func (v *XVault) propose(x *Exchange, next rules.Split, uHash []byte, label string, d Deal) (talk.SwapOfferLeg, func(bool), error) {
	g := v.Gen()
	rs, rh := rules.NewSecret()
	st, err := v.Def.BuildState(g, next.Index, g.Num, label, next.User, next.Exch, rh, uHash)
	if err != nil {
		return talk.SwapOfferLeg{}, nil, basics.UserErr("%v", err)
	}
	st.RSecret = rs
	st.ExchSigU = v.Def.SignState(rules.TheExchange, g, st, v.Key)
	sig := st.ExchSigU
	if d.after != "" {
		sig = nil // the sale that pays for it comes first (swapBuy)
	} else if talk.PaysSide(d.Side) || d.Side == "sell" {
		sig = x.maybeTamper(sig)
	}
	off := talk.SwapOfferLeg{UTXO: &talk.StateOffer{Index: st.Index, Label: label, UserSats: next.User, ExchSats: next.Exch, RHash: rh, ExchSigU: sig}}
	return off, func(on bool) {
		if v.Pend = nil; on {
			v.Pend = &XPending{Deal: d, St: st}
		}
	}, nil
}

func (v *XVault) answered(index int, sig, secret []byte) bool {
	n := len(v.States)
	if n < 2 || index != n-1 || v.States[n-2].Gen != v.States[n-1].Gen || !v.States[n-2].End(rules.TheUser, secret) {
		return false
	}
	if last := v.Latest(); last.UserSigE == nil && v.Def.StateSigned(rules.TheUser, v.Gens[last.Gen], last, sig) {
		last.UserSigE = sig // (the wallet had published it before it answered: watchOffers)
	}
	return true
}

func (v *XVault) stillThere(x *Exchange) error {
	if x.Watch(v, x.Chains[v.Chain]); v.Closed != "" { // (it looks at the chain now)
		return basics.UserErr("The vault closed before the trade was finished, so the trade didn't happen.")
	}
	return nil
}

func (v *XVault) take(_ *Exchange, sig, secret []byte) error {
	st, prev := v.Pend.St, v.Latest()
	if err := v.Def.TakeCommit(v.Gen(), st, prev, sig, secret); err != nil {
		return err
	}
	st.UserSigE = sig
	prev.End(rules.TheUser, secret)
	return nil
}

func (v *XVault) advance() string {
	st := v.Pend.St
	v.States, v.Pend = append(v.States, st), nil
	return st.Label
}

func (x *Exchange) settle(r talk.SettleReq) (talk.SettleResp, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	v, _, err := x.vault(r.VaultID)
	if err != nil {
		return talk.SettleResp{}, err
	}
	if err := x.maySettle(v); err != nil {
		return talk.SettleResp{}, err
	}
	tx, out, err := v.Def.SignSettle(v.Gen(), v.Latest(), v.Key, r.UserNonce)
	if err != nil {
		return talk.SettleResp{}, err
	}
	v.settleTx, v.Settling = tx, true
	x.endOrders()
	if len(out.ExchPartial) > 0 {
		out.ExchPartial = x.maybeTamper(out.ExchPartial)
	}
	return out, nil
}

func (x *Exchange) addCash(r talk.CashReq) (talk.CashResp, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	add, err := x.CashToAdd(r.Account)
	if err != nil {
		return talk.CashResp{}, err
	}
	x.cashMove(r.Account, add)
	return talk.CashResp{CashCents: x.CashOf[r.Account], Seq: x.CashSeq[r.Account], Added: add}, nil
}

func (x *Exchange) Admin(r talk.AdminReq) (talk.Empty, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	if r.Price != 0 {
		if err := x.priceSettable(r.Chain, r.Price); err != nil {
			return talk.Empty{}, err
		}
	}
	c := x.coin(r.Chain)
	if c == nil {
		return talk.Empty{}, basics.UserErr("Unknown chain.")
	}
	switch r.Mode {
	case "":
	case "honest", "offline", "malicious":
		c.Mode = r.Mode
	default:
		return talk.Empty{}, basics.UserErr("Unknown mode.")
	}
	if r.Price != 0 {
		x.SetPrice(r.Chain, r.Price)
	}
	x.requote(r.Chain) // the exchange's own quotes follow the new price or mode
	return talk.Empty{}, nil
}

func (x *Exchange) maybeTamper(sig []byte) []byte {
	if !x.Tamper {
		return sig
	}
	x.Tamper = false
	bad := append([]byte(nil), sig...)
	bad[10] ^= 1
	return bad
}

// ------------------------------------------------------------------ capacity (splice)

// SpareEvery is how often the exchange looks up what it can still add to
// vaults on each coin, for the wallets' one-step buy (wallet/buy.go).
var SpareEvery = 15 * time.Second

// spareLook does it for the coins whose turn it is (x.mu held).
func (x *Exchange) spareLook(now time.Time) {
	for _, xc := range x.Chains {
		if xc.due == nil || now.Sub(xc.SpareAt) < SpareEvery {
			continue
		}
		xc.SpareAt = now
		promised, have := x.promisedCoins(nil), int64(-nodes.TxFee)
		for _, u := range xc.Coins {
			if xc.Live(u) && !promised[u.Op] {
				have += u.Amt
			}
		}
		have = max(0, have)
		xc.Spare = &have
	}
	for _, xe := range x.EVM {
		if now.Sub(xe.SpareAt) < SpareEvery {
			continue
		}
		xe.SpareAt = now
		if bal, err := xe.C.CoinsOf(xe.Addr); err == nil {
			have := nodes.FromWei(bal)
			if !basics.IsUSD(xe.ID) { // (their gas is Ethereum's)
				have = max(0, have-starterGasRoom)
			}
			xe.Spare = &have
			if basics.IsUSD(xe.ID) && !xe.Stocked {
				xe.Spare = nil // it's making some (usdStock)
			}
		}
	}
}

func (x *Exchange) capacity(r talk.CapacityReq) (talk.CapacityOffer, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	v, xc, err := x.vault(r.VaultID)
	if err != nil {
		return talk.CapacityOffer{}, err
	}
	if r.Proto < talk.SafeProto {
		return talk.CapacityOffer{}, basics.UserErr(talk.OldWallet)
	}
	fee, err := x.mayAdd(v, r.Sats)
	if err != nil {
		return talk.CapacityOffer{}, err
	}
	g := v.Gen()
	var ins []talk.SpliceIn
	var in int64
	promised := x.promisedCoins(v)
	for _, u := range xc.Coins {
		if in >= r.Sats+nodes.TxFee {
			break
		}
		if xc.Live(u) && !promised[u.Op] {
			ins = append(ins, talk.SpliceIn{Op: u.Op, Amt: u.Amt, Script: xc.Pay})
			in += u.Amt
		}
	}
	tx, fetch, err := v.Def.BuildSplice(g, ins, xc.Pay, r.Sats)
	if err != nil {
		return talk.CapacityOffer{}, basics.UserErr("The exchange's wallet doesn't hold enough right now.")
	}
	tx.LockTime = rules.SpliceNumber()
	hashes := txscript.NewTxSigHashes(tx, fetch)
	for i := 1; i < len(tx.TxIn); i++ {
		w, err := txscript.TaprootWitnessSignature(tx, hashes, i, ins[i-1].Amt, xc.Pay, txscript.SigHashDefault, xc.Key)
		if err != nil {
			return talk.CapacityOffer{}, err
		}
		tx.TxIn[i].Witness = w
	}
	ng := v.Def.BuildGen(g.Num+1, wire.OutPoint{Hash: tx.TxHash(), Index: 0}, g.VaultAmt+r.Sats, g.UserDep, g.ExchDep+r.Sats)
	rs, rh := rules.NewSecret()
	label := fmt.Sprintf("Exchange locked %s (fee %s)", basics.FmtCoin(r.Sats, xc.Cfg.Info.Ticker), basics.FmtCoin(fee, xc.Cfg.Info.Ticker))
	next := v.now().Grown(r.Sats, fee)
	st, err := v.Def.BuildState(ng, next.Index, ng.Num, label, next.User, next.Exch, rh, r.UHash)
	if err != nil {
		return talk.CapacityOffer{}, basics.UserErr("%v", err)
	}
	st.RSecret = rs
	ng.ExitSigX, ng.RefundSigX = v.Def.SignGen(ng, v.Key)
	st.ExchSigU = v.Def.SignState(rules.TheExchange, ng, st, v.Key)
	half, err := v.Def.SignSplice(g, tx, fetch, v.Key, r.UserNonce)
	if err != nil {
		return talk.CapacityOffer{}, err
	}
	// The exchange's signatures that would send the splice stay here until the
	// wallet has signed everything: an offer nobody finishes is worth nothing.
	bare := tx.Copy()
	for _, in := range bare.TxIn {
		in.Witness = nil
	}
	off := talk.CapacityOffer{SpliceTx: nodes.TxHex(bare), ExitSig: ng.ExitSigX, SpliceNonce: half.ExchNonce,
		RefundSig: ng.RefundSigX, RHash: rh, ExchSigU: x.maybeTamper(st.ExchSigU),
		State: talk.StateOffer{Index: st.Index, Label: label, UserSats: st.UserSats, ExchSats: st.ExchSats, RHash: rh, ExchSigU: st.ExchSigU}}
	v.Pend = &XPending{Deal: Deal{Kind: "splice", Sats: r.Sats, at: time.Now()}, St: st, Gen: ng, SpliceHalf: half}
	off.Prevouts = append([]talk.SpliceIn{{Op: g.VaultOut, Amt: g.VaultAmt, Script: v.Def.VaultScript(g.Num)}}, ins...)
	return off, nil
}

func (x *Exchange) CapacityCommit(r talk.CapacityCommitReq) (talk.Empty, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	v, xc, err := x.vault(r.VaultID)
	if err != nil {
		return talk.Empty{}, err
	}
	if v.SpliceTx != nil && len(r.UserSigE) > 0 && bytes.Equal(v.Latest().UserSigE, r.UserSigE) {
		return talk.Empty{}, x.SaveNow() // already sent: the wallet didn't get the answer
	}
	p := v.Pend
	if p == nil || p.Kind != "splice" {
		return talk.Empty{}, basics.UserErr("There's no splice waiting for your signature.")
	}
	ng, st := p.Gen, p.St
	witness := v.Def.TakeSpliceSig(v.Gen(), &p.SpliceHalf, r.SpliceSig, r.SplicePartial)
	if witness == nil || !v.Def.TakeGen(rules.TheUser, ng, st, r.ExitSig, r.RefundSig, r.UserSigE) {
		return talk.Empty{}, basics.UserErr("A signature from the wallet doesn't check out.")
	}
	tx := p.Splice.Copy()
	tx.TxIn[0].Witness = witness
	// On record, and saved, before it's sent: a program that stops right after
	// sending mustn't forget it (Tick sends it again if it isn't on the chain).
	// If it can't be sent, everything is put back.
	err = x.post(xc, tx, func() func() {
		gens, states, was, wasDone := v.Gens, v.States, v.SpliceTx, v.spliceFinished
		v.Gens = append(v.Gens, ng)
		v.States = append(v.States, st)
		v.SpliceTx, v.spliceFinished, v.Pend = tx, false, nil
		return func() {
			v.Gens, v.States, v.SpliceTx, v.spliceFinished, v.Pend = gens, states, was, wasDone, p
		}
	})
	if err != nil {
		return talk.Empty{}, err
	}
	v.log("Splice sent: the exchange added %s", basics.FmtCoin(p.Sats, xc.Cfg.Info.Ticker))
	return talk.Empty{}, nil
}

// capacityFinish swaps the secrets for the last state before the splice,
// once the splice has confirmed.
func (x *Exchange) capacityFinish(r talk.CapacityFinishReq) (talk.CommitResp, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	v, xc, err := x.vault(r.VaultID)
	if err != nil {
		return talk.CommitResp{}, err
	}
	prev := rules.LastOfGen(v.States, len(v.Gens)-2)
	if v.SpliceTx == nil || prev == nil {
		return talk.CommitResp{}, basics.UserErr("There's no splice to finish.")
	}
	if xc.C.Confs(v.SpliceTx) == 0 {
		return talk.CommitResp{}, basics.UserErr("The splice hasn't confirmed yet.")
	}
	if err := rules.TakeSecret(prev, r.USecretPrev); err != nil {
		return talk.CommitResp{}, err
	}
	if !v.spliceFinished { // (else the wallet didn't get the answer: here it is again)
		prev.End(rules.TheUser, r.USecretPrev)
		v.spliceFinished = true
		v.Dropped = nil // they spend the exit of the old vault output, which is gone
	}
	if err := x.SaveNow(); err != nil {
		return talk.CommitResp{}, err
	}
	return talk.CommitResp{RSecretPrev: prev.RSecret, CashCents: x.CashOf[v.Account]}, nil
}

// ------------------------------------------------------------------ watchtower

// Tick is the exchange's watchtower. It runs after every block.
func (x *Exchange) Tick() {
	x.rounds.Lock() // one at a time
	defer x.rounds.Unlock()
	use := x.lookAhead(time.Now())
	x.Mu.Lock()
	defer x.Mu.Unlock()
	use()
	x.StarterTrim(basics.Today())
	x.spareLook(time.Now())
	for _, xc := range x.Chains {
		if xc.due == nil {
			continue // its node isn't answering
		}
		x.scan(xc)
		for _, tx := range xc.C.SendAgain() {
			xc.Unlearn(tx)
			x.unsent(xc.ID, tx.TxHash().String())
		}
		xc.PruneSpent()
	}
	for _, v := range x.Vaults {
		if xc := x.Chains[v.Chain]; xc.due != nil && v.Opened && len(v.Gens) > 0 && (xc.due[v.id] || !v.quiet()) {
			if v.SpliceTx != nil && !v.spliceFinished && v.Closed == "" && !xc.C.IsSeen(v.SpliceTx) {
				xc.C.Send(v.SpliceTx) // the program stopped before sending it, or the node forgot it
			}
			x.Watch(v, xc)
			x.regain(v, xc)
		}
	}
	for _, xc := range x.Chains {
		xc.C.Ahead = nil // from here on it asks the node itself
	}
	x.ethTick()
	x.endOrders() // orders of vaults that can't trade any more (exchange/book.go)
	x.MakerTick(time.Now())
	x.ExpireOrders(time.Now()) // orders whose time is up (exchange/book.go)
	x.TidyBooks(time.Now())
	for chain := range x.Books {
		x.FireTriggers(chain) // stop orders (exchange/book.go); usually already started by the price change itself
	}
	x.reservesTick(time.Now())
	x.pricesTick(time.Now())
	x.Save()
	x.Fold(time.Now())
	x.Daily.CopyDaily(x.File, time.Now(), x.copyData, x.copyOpens)
	x.Beat.Store(time.Now().Unix())
}

// copyData is the exchange's whole file, marked as a copy: an exchange that
// starts from it has to find out what it missed (exchange/put_back.go).
func (x *Exchange) copyData() ([]byte, error) {
	p := x.Parts(true)
	p.Head.Copy = time.Now().Unix()
	return x.FileData(p, "")
}

// copyOpens reads a copy of the exchange's file as Load would, and compares
// what's in it with what the exchange knows now (x.mu held).
func (x *Exchange) copyOpens(path string) error {
	data, err := store.ReadSaved(path, x.Seal)
	if err != nil {
		return err
	}
	var s XSave
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	if s.Copy == 0 || s.Changes != "" || len(s.Cash) != len(x.CashOf) || len(s.Vaults) != len(x.Vaults)+len(x.kept.Vaults) || len(s.Accounts) != len(x.AcctKeys) {
		return fmt.Errorf("it holds %d vaults and %d accounts' cash instead of %d and %d", len(s.Vaults), len(s.Cash), len(x.Vaults)+len(x.kept.Vaults), len(x.CashOf))
	}
	return nil
}

func (x *Exchange) Watch(v *XVault, xc *XChain) {
	c := xc.C
	defer func() {
		// An offer nobody can finish any more: but only once what closed the
		// vault is in a block. Until then the wallet, which has the exchange's
		// signature on it, may still get it into a block instead, and then it
		// counts as traded, cash and all (watchOffers).
		if v.Closed != "" && !v.CloseSure && c.Confs(v.closedBy(c)) > 0 {
			v.CloseSure = true // (it was in a block when it was first seen)
		}
		if v.Closed != "" && v.CloseSure {
			v.Pend = nil
		}
	}()
	if tx := v.closedBy(c); tx != nil && !v.CloseSure {
		if c.Confs(tx) > 0 {
			v.CloseSure = true
		} else if v.SweepKind == "" && rules.Undone(c, tx, v.Gens, v.closedGen(c)) {
			v.Closed, v.Published, v.PublishedBy = "", nil, ""
		}
	}
	if v.Closed == "" {
		if c.IsSeen(v.settleTx) {
			v.Closed = "settled"
			return
		}
		for gi, g := range v.Gens {
			if !c.IsSeen(g.ExitTx) {
				continue
			}
			if c.IsSeen(g.RefundTx) {
				v.Closed = "claimed"
				return
			}
			v.Exiting = true
			x.watchOffers(v, gi, c) // states the exchange signed but the wallet never finished (wallet/finish.go)
			for _, s := range v.States {
				if s.Gen != gi {
					continue
				}
				if c.IsSeen(s.Utx) {
					v.Published, v.PublishedBy, v.Closed = s, "user", "published"
					v.log("The user published state #%d", s.Index)
				}
				if c.IsSeen(s.Etx) {
					v.Published, v.PublishedBy, v.Closed = s, "exchange", "published"
				}
			}
			if v.Closed != "" || xc.Mode == "offline" || c.Confs(g.ExitTx) == 0 {
				break
			}
			if v.PutBack && c.Confs(g.ExitTx) < max(1, v.Def.Delay/2) {
				break // there may be a newer one: the wallet has half the window to say so (exchange/put_back.go)
			}
			// Answer the exit with this generation's latest state (or, when
			// malicious, whichever of its states pays the exchange most).
			var pick *rules.Pstate
			for _, s := range v.States {
				if s.Gen != gi || s.UserSigE == nil {
					continue
				}
				if pick == nil || xc.Mode != "malicious" || s.ExchSats > pick.ExchSats {
					pick = s
				}
			}
			if pick == nil {
				break
			}
			sp := v.Def.StatePath(g)
			tx := sp.Both(pick.Etx, pick.UserSigE, sp.Sign(pick.Etx, v.Key))
			if c.Send(tx) == nil {
				v.Published, v.PublishedBy, v.Closed = pick, "exchange", "published"
				v.log("Published state #%d", pick.Index)
			}
			break
		}
		if v.Closed == "" {
			return
		}
		// Just found a published state: an old one is answered straight away.
	}
	if v.Closed != "published" || v.SweepKind != "" || xc.Mode == "offline" {
		return
	}
	s := v.Published
	if v.PublishedBy == "user" && s.Revoked && s.UIdx >= 0 && c.Confs(s.Utx) > 0 {
		tx := v.penaltySweep(s)
		if _, ok := c.Unspent(s.UOut()); ok || c.IsSeen(tx) { // (seen: the program stopped right after sending it)
			if c.IsSeen(tx) || c.Send(tx) == nil {
				v.SweepKind = "exchange-penalty"
				v.log("Penalty sweep of the user's share of old state #%d", s.Index)
			}
		}
	}
	if v.PublishedBy == "exchange" && s.RIdx >= 0 && c.Confs(s.Etx) >= v.Def.D2 {
		tx := v.OwnSweep(s)
		if _, ok := c.Unspent(s.ROut()); ok || c.IsSeen(tx) {
			if c.IsSeen(tx) || c.Send(tx) == nil {
				v.SweepKind = "exchange"
				v.log("Collected the exchange's share of state #%d", s.Index)
			}
		} else if c.Spent(s.ROut()) {
			v.SweepKind = "penalty"
			v.log("The user took the exchange's share of old state #%d with its revocation secret", s.Index)
		}
	}
}

// closedBy is the transaction that closed the vault (nil: it's open, or the
// node doesn't know the exit request).
func (v *XVault) closedBy(c *nodes.ChainConn) *wire.MsgTx {
	switch {
	case v.Closed == "claimed" && !v.CloseSure:
		if g := v.closedGen(c); g >= 0 {
			return v.Gens[g].RefundTx
		}
	case v.Closed == "settled":
		return v.settleTx
	case v.Closed == "published" && v.Published != nil && v.PublishedBy == "user":
		return v.Published.Utx
	case v.Closed == "published" && v.Published != nil:
		return v.Published.Etx
	}
	return nil
}

// closedGen is the generation it was closed from (-1: the node doesn't know
// its exit request).
func (v *XVault) closedGen(c *nodes.ChainConn) int {
	switch {
	case v.Closed == "published" && v.Published != nil:
		return v.Published.Gen
	case v.Closed == "settled":
		return len(v.Gens) - 1
	case v.Closed == "claimed":
		for i, g := range v.Gens {
			if c.IsSeen(g.ExitTx) {
				return i
			}
		}
	}
	return -1
}

// penaltySweep takes the user's share of an old state the user published.
func (v *XVault) penaltySweep(s *rules.Pstate) *wire.MsgTx {
	return s.U.RevPath(v.Def, s.UAmt).SweepTx(s.UOut(), 0, v.Key, v.Def.ExchPay, s.USecret)
}

// OwnSweep collects the exchange's delayed share of a state it published.
func (v *XVault) OwnSweep(s *rules.Pstate) *wire.MsgTx {
	return s.R.OwnPath(v.Def, s.RAmt).SweepTx(s.ROut(), v.Def.D2, v.Key, v.Def.ExchPay)
}

// regain puts what a closed vault paid the exchange back among its wallet's
// coins, once it's in a block. (On signet scan finds them too.)
func (x *Exchange) regain(v *XVault, xc *XChain) {
	if v.Closed == "" || v.Regained {
		return
	}
	var txs []*wire.MsgTx
	last := true // nothing more will come
	switch s := v.Published; {
	case v.Closed == "settled":
		txs = append(txs, v.settleTx)
	case v.Closed == "claimed":
		for _, g := range v.Gens {
			if xc.C.IsSeen(g.RefundTx) {
				txs = append(txs, g.RefundTx)
			}
		}
		last = len(txs) > 0
	case s != nil && v.PublishedBy == "user":
		txs = append(txs, s.Utx)
		if s.Revoked && s.UIdx >= 0 {
			if v.SweepKind == "exchange-penalty" {
				txs = append(txs, v.penaltySweep(s))
			}
			last = v.SweepKind != ""
		}
	case s != nil && s.RIdx >= 0:
		if v.SweepKind == "exchange" {
			txs = append(txs, v.OwnSweep(s))
		}
		last = v.SweepKind != ""
	}
	for _, tx := range txs {
		if xc.C.Confs(tx) == 0 {
			last = false
			continue
		}
		for i, o := range tx.TxOut {
			op := wire.OutPoint{Hash: tx.TxHash(), Index: uint32(i)}
			if o.Value > rules.SendDust && bytes.Equal(o.PkScript, xc.Pay) && !xc.C.Spent(op) {
				xc.Coins, _ = nodes.AddNew(xc.Coins, []nodes.UTXO{{Op: op, Amt: o.Value, Script: xc.Pay}})
			}
		}
	}
	v.Regained = last
}

// Cash reports an account's cash balance.
func (x *Exchange) Cash(account string) int64 {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	return x.CashOf[account]
}

// SetTamper makes the next signature sent to a wallet invalid (tests only).
func (x *Exchange) SetTamper() { x.Mu.Lock(); x.Tamper = true; x.Mu.Unlock() }
