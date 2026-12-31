package main

// Starter coins (separate programs, public test networks): a new wallet can
// ask the exchange once per network for a small amount of test coins, paid
// from the exchange's own wallet, instead of hunting for a faucet. The
// operator sets the amount for each network on the exchange's admin page; it
// starts off (0).
//
// Limits, so one person can't empty the exchange's wallet:
//   - once per wallet (account) on each network;
//   - at most starterPerAddress wallets from one internet connection a day;
//   - at most the operator's number of wallets a day on each network.
//
// What was given is saved in the exchange's file, so a restart doesn't reset
// the limits. Only a hash of each connection's address is kept. Test
// networks only. Not audited.

import (
	http "castlekeep-console/nethttp"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"math/big"
	"os"
	"strings"
	"time"

	"github.com/btcsuite/btcd/btcutil"
	"github.com/btcsuite/btcd/txscript"
	"github.com/btcsuite/btcd/wire"
)

const (
	starterPerAddress = 3       // wallets one internet connection can get starter coins for in a day
	starterPerDayDef  = 10      // wallets a day on each network, until the operator changes it
	starterMost       = unit    // the most the operator can set per wallet (1 coin)
	starterGasRoom    = 100_000 // EVM: kept back for the exchange's own gas (0.001)
	starterDayMost    = 1000    // the most wallets a day the operator can set
)

// starterSalt scrambles internet addresses (addrHash). It's made anew each time
// the program starts and never saved.
var starterSalt = func() string {
	b := make([]byte, 16)
	rand.Read(b)
	return string(b)
}()

// starterLocal lets tests, or a try by hand with CASTLEKEEP_STARTER_LOCAL=1,
// use starter coins on private test chains (which have their own faucet, so
// the exchange refuses there otherwise).
var starterLocal = os.Getenv("CASTLEKEEP_STARTER_LOCAL") == "1"

// starterCfg is the exchange's starter-coins setting and what it gave.
type starterCfg struct {
	sats   map[string]int64 // per chain; 0 or missing: off
	perDay int              // wallets a day on each network
	given  []starterGift
	day    string // starterTrim's last
}

// starterTrim forgets the addresses of the days before (x.mu held).
func (x *Exchange) starterTrim(day string) {
	if x.starter.day == day {
		return
	}
	x.starter.day = day
	for i := range x.starter.given {
		if x.starter.given[i].Day != day {
			x.starter.given[i].Addr = ""
		}
	}
}

// starterGift is one payment. Addr is a hash of the connection's address
// ("" for a program on the same computer): it's needed until the day is over,
// so it isn't saved, and goes then (starterTrim).
type starterGift struct {
	Chain, Account, Day, Tx string
	Addr                    string `json:"-"`
	Sats                    int64
}

// Messages.
type StarterInfoReq struct{ Account, Chain string }
type StarterInfoResp struct {
	Sats int64  // what a new wallet gets here; 0: none on offer
	Got  bool   // this wallet already had its starter coins here
	Note string // why it can't have them right now, if not
}
type StarterReq struct {
	Account, Chain string
	Script         []byte `json:",omitempty"` // Bitcoin: where to pay
	Addr           string `json:",omitempty"` // EVM: where to pay
}
type StarterResp struct {
	Sats int64
	Tx   string        // the payment's txid (Bitcoin) or hash (EVM)
	Op   wire.OutPoint // Bitcoin: the coin paid to the wallet
}

// StarterSetReq changes the setting (admin page). A nil field is left as it is.
type StarterSetReq struct {
	Chain  string
	Sats   *int64 `json:",omitempty"`
	PerDay *int   `json:",omitempty"`
}

// The admin page's view.
type XStarterView struct {
	PerDay, PerAddress int
	Chains             []XStarterChain
}
type XStarterChain struct {
	ID, Name, Ticker string
	Sats             int64
	Today, Total     int
}

func today() string { return time.Now().UTC().Format("2006-01-02") }

func addrHash(addr string) string {
	if addr == "" {
		return ""
	}
	h := sha256.Sum256([]byte(starterSalt + addr))
	return hex.EncodeToString(h[:8])
}

// starterChain says whether chain can have starter coins, and its name and
// ticker (x.mu held).
func (x *Exchange) starterChain(chain string) (name, ticker string, ok bool) {
	if isUSD(chain) {
		return "", "", false
	}
	if xe := x.evm[chain]; xe != nil {
		c, _ := evmByID(chain)
		if xe.c.public {
			return c.netName(), xe.ticker, true
		}
		return evmName(chain), xe.ticker, starterLocal
	}
	if xc := x.chains[chain]; xc != nil {
		return xc.cfg.Info.Name, xc.cfg.Info.Ticker, xc.cfg.Network == "signet" || starterLocal
	}
	return "", "", false
}

func (x *Exchange) starterPerDay() int {
	if x.starter.perDay <= 0 {
		return starterPerDayDef
	}
	return x.starter.perDay
}

// starterGot: the account already had its starter coins on chain.
func (x *Exchange) starterGot(acct, chain string) bool {
	for _, g := range x.starter.given {
		if g.Chain == chain && g.Account == acct {
			return true
		}
	}
	return false
}

// starterToday counts the wallets given starter coins on chain today.
func (x *Exchange) starterToday(chain string) int {
	n, d := 0, today()
	for _, g := range x.starter.given {
		if g.Chain == chain && g.Day == d {
			n++
		}
	}
	return n
}

// starterInfo tells a wallet whether starter coins are on offer for it.
func (x *Exchange) starterInfo(r StarterInfoReq) (StarterInfoResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	name, _, ok := x.starterChain(r.Chain)
	sats := x.starter.sats[r.Chain]
	if !ok || sats <= 0 {
		return StarterInfoResp{}, nil
	}
	if x.starterGot(r.Account, r.Chain) {
		return StarterInfoResp{Sats: sats, Got: true}, nil
	}
	resp := StarterInfoResp{Sats: sats}
	if x.starterToday(r.Chain) >= x.starterPerDay() {
		resp.Note = fmt.Sprintf("Today's starter coins on %s have all been given out. Try again tomorrow, or use a faucet.", name)
	}
	return resp, nil
}

// starterGive pays a wallet its starter coins. addr is the request's
// internet address (addrOf).
func (x *Exchange) starterGive(r StarterReq, addr string) (StarterResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	name, ticker, ok := x.starterChain(r.Chain)
	if !ok {
		if name == "" {
			return StarterResp{}, userErr("Unknown chain.")
		}
		return StarterResp{}, userErr("Starter coins are only for public test networks. On this private test chain, use \"Get 1 test %s\".", ticker)
	}
	sats := x.starter.sats[r.Chain]
	if sats <= 0 {
		return StarterResp{}, userErr("This server doesn't give starter coins on %s. Get some from a faucet instead.", name)
	}
	if x.starterGot(r.Account, r.Chain) {
		return StarterResp{}, userErr("Your wallet already had its starter coins on %s. Each wallet gets them once on each network.", name)
	}
	if x.starterToday(r.Chain) >= x.starterPerDay() {
		return StarterResp{}, userErr("Today's starter coins on %s have all been given out. Try again tomorrow, or use a faucet.", name)
	}
	h, d := addrHash(addr), today()
	x.starterTrim(d)
	if h != "" {
		wallets := map[string]bool{}
		for _, g := range x.starter.given {
			if g.Addr == h && g.Day == d {
				wallets[g.Account] = true
			}
		}
		if !wallets[r.Account] && len(wallets) >= starterPerAddress {
			return StarterResp{}, limitErr(fmt.Sprintf("Starter coins have already gone to %d wallets from your internet connection today. Try again tomorrow, or use a faucet.", starterPerAddress))
		}
	}
	var resp StarterResp
	var err error
	if xe := x.evm[r.Chain]; xe != nil {
		resp, err = x.starterEVM(xe, r.Addr, sats, "starter coins")
	} else {
		resp, err = x.starterUTXO(x.chains[r.Chain], r.Script, sats, "starter coins")
	}
	if err != nil {
		return StarterResp{}, err
	}
	x.starter.given = append(x.starter.given, starterGift{Chain: r.Chain, Account: r.Account, Addr: h, Day: d, Tx: resp.Tx, Sats: sats})
	x.save()
	return resp, nil
}

// starterUTXO pays sats to script from the exchange's wallet, as starter coins
// or first coins (exchange_first.go): what says which (x.mu held).
func (x *Exchange) starterUTXO(xc *xChain, script []byte, sats int64, what string) (StarterResp, error) {
	if !txscript.IsPayToTaproot(script) && !txscript.IsPayToWitnessPubKeyHash(script) && !txscript.IsPayToWitnessScriptHash(script) {
		return StarterResp{}, userErr("That isn't an address the exchange can pay to.")
	}
	tx := wire.NewMsgTx(2)
	prevs := map[wire.OutPoint]*wire.TxOut{}
	var in int64
	// The fee is the current rate for its size (chain_btc_fees.go): Taproot key-path
	// inputs, the payment and change.
	fee := func() int64 { return xc.c.feeFor(int64(childOverheadB + 2*childOutputVB + 58*len(tx.TxIn))) }
	promised := x.promisedCoins(nil)
	for _, u := range xc.coins {
		if in >= sats+fee() {
			break
		}
		if !xc.spendable(u.op) || promised[u.op] {
			continue
		}
		op := u.op
		tx.AddTxIn(wire.NewTxIn(&op, nil, nil))
		prevs[op] = wire.NewTxOut(u.amt, xc.pay)
		in += u.amt
	}
	if in < sats+fee() {
		return StarterResp{}, userErr("The exchange's wallet doesn't hold enough %s for %s right now. Tell the server's operator, or use a faucet.", xc.cfg.Info.Ticker, what)
	}
	tx.AddTxOut(wire.NewTxOut(sats, script))
	if ch := in - sats - fee(); ch > 546 {
		tx.AddTxOut(wire.NewTxOut(ch, xc.pay))
	}
	hashes := txscript.NewTxSigHashes(tx, txscript.NewMultiPrevOutFetcher(prevs))
	for i, ti := range tx.TxIn {
		p := prevs[ti.PreviousOutPoint]
		wit, err := txscript.TaprootWitnessSignature(tx, hashes, i, p.Value, p.PkScript, txscript.SigHashDefault, xc.key)
		if err != nil {
			return StarterResp{}, err
		}
		tx.TxIn[i].Witness = wit
	}
	if err := xc.c.send(tx); err != nil && err != errQuiet {
		return StarterResp{}, err
	}
	xc.markSpent(tx)
	if len(tx.TxOut) > 1 {
		xc.coins = append(xc.coins, utxo{wire.OutPoint{Hash: tx.TxHash(), Index: 1}, tx.TxOut[1].Value, xc.pay})
	}
	fmt.Printf("Sent %s to a new wallet as %s (%s).\n", fmtCoin(sats, xc.cfg.Info.Ticker), what, tx.TxHash())
	return StarterResp{Sats: sats, Tx: tx.TxHash().String(), Op: wire.OutPoint{Hash: tx.TxHash(), Index: 0}}, nil
}

// starterEVM sends sats to addr from the exchange's address (x.mu held).
func (x *Exchange) starterEVM(xe *xEth, addr string, sats int64, what string) (StarterResp, error) {
	if !xe.c.addrOK(addr) {
		return StarterResp{}, userErr("That isn't an address the exchange can pay to.")
	}
	if xe.c.sol == nil {
		// A new wallet's address has no code. Paying one that does would run
		// that code with the exchange's gas.
		if code, err := xe.c.callStr("eth_getCode", addr, "latest"); err != nil {
			return StarterResp{}, userErr("Couldn't look at your address on the network. Try again in a moment.")
		} else if len(code) > 2 {
			return StarterResp{}, userErr("The exchange only sends %s to a wallet's own address, not to a contract's.", what)
		}
	}
	need := new(big.Int).Add(toWei(sats), toWei(starterGasRoom))
	if xe.c.balance(xe.addr).Cmp(need) < 0 {
		return StarterResp{}, userErr("The exchange's wallet doesn't hold enough %s for %s right now. Tell the server's operator, or use a faucet.", xe.ticker, what)
	}
	tx := map[string]string{"from": xe.addr, "to": addr, "value": "0x" + toWei(sats).Text(16)}
	label := strings.ToUpper(what[:1]) + what[1:]
	hash, err := xe.c.sendRaw(tx, &TxInfo{Label: label}, label+" sent", label+" refused")
	if err != nil {
		return StarterResp{}, userErr("Couldn't send the %s: %s", what, revertReason(err))
	}
	fmt.Printf("Sent %s to a new wallet as %s (%s).\n", fmtCoin(sats, xe.ticker), what, hash)
	return StarterResp{Sats: sats, Tx: hash}, nil
}

// starterSet changes the setting (admin page).
func (x *Exchange) starterSet(r StarterSetReq) (empty, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if r.Sats != nil {
		name, ticker, ok := x.starterChain(r.Chain)
		if !ok {
			if name == "" {
				return empty{}, userErr("Unknown chain.")
			}
			return empty{}, userErr("Starter coins are only for public test networks.")
		}
		if *r.Sats < 0 || *r.Sats > starterMost {
			return empty{}, userErr("Set between 0 (off) and %s.", fmtCoin(starterMost, ticker))
		}
		if x.starter.sats == nil {
			x.starter.sats = map[string]int64{}
		}
		x.starter.sats[r.Chain] = *r.Sats
	}
	if r.PerDay != nil {
		if *r.PerDay < 1 || *r.PerDay > starterDayMost {
			return empty{}, userErr("Set between 1 and %d wallets a day.", starterDayMost)
		}
		x.starter.perDay = *r.PerDay
	}
	x.save()
	return empty{}, nil
}

// starterAdminView adds the setting to the admin page's data (x.mu held).
func (x *Exchange) starterAdminView(out *XStateResp) {
	v := &XStarterView{PerDay: x.starterPerDay(), PerAddress: starterPerAddress}
	for _, c := range out.Chains {
		name, ticker, ok := x.starterChain(c.ID)
		if !ok {
			continue
		}
		sc := XStarterChain{ID: c.ID, Name: name, Ticker: ticker, Sats: x.starter.sats[c.ID], Today: x.starterToday(c.ID)}
		for _, g := range x.starter.given {
			if g.Chain == c.ID {
				sc.Total++
			}
		}
		v.Chains = append(v.Chains, sc)
	}
	if len(v.Chains) > 0 {
		out.Starter = v
	}
}

// ------------------------------------------------------------------ saving

type starterRec struct {
	Sats   map[string]int64 `json:",omitempty"`
	PerDay int              `json:",omitempty"`
	Given  []starterGift    `json:",omitempty"`
}

func (x *Exchange) starterRecord() *starterRec {
	if len(x.starter.sats) == 0 && x.starter.perDay == 0 && len(x.starter.given) == 0 {
		return nil
	}
	return &starterRec{Sats: maps.Clone(x.starter.sats), PerDay: x.starter.perDay, Given: x.starter.given}
}

func (x *Exchange) starterLoad(r *starterRec) {
	if r == nil {
		return
	}
	x.starter = starterCfg{sats: r.Sats, perDay: r.PerDay, given: r.Given}
}

// ------------------------------------------------------------------ the wallet

// starterHandler is /v1/starter: it needs the request's address for the
// per-connection limit, so it isn't a plain handle().
func (x *Exchange) starterHandler() http.Handler {
	return authedH[StarterReq](x, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handle(func(q StarterReq) (StarterResp, error) { return x.starterGive(q, addrOf(r)) })(w, r)
	}))
}

// Starter asks the exchange for this wallet's starter coins on chain.
func (w *Wallet) Starter(chain string) (int64, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	req := StarterReq{Account: w.Account, Chain: chain}
	var wc *wChain
	if we := w.evm[chain]; we != nil {
		req.Addr = we.addr
	} else {
		var err error
		if wc, err = w.chain(chain); err != nil {
			return 0, err
		}
		req.Script = wc.hd.receive()
	}
	var resp StarterResp
	if err := w.call("/v1/starter", req, &resp); err != nil {
		return 0, err
	}
	if wc != nil {
		// Only count a coin the node shows paying this wallet.
		r, err := wc.c.rpc.GetTxOut(&resp.Op.Hash, resp.Op.Index, true)
		if err != nil || r == nil {
			return 0, userErr("The exchange says it sent the starter coins, but the node doesn't show them yet. Press \"Check for coins\" in a moment.")
		}
		script, _ := hex.DecodeString(r.ScriptPubKey.Hex)
		if string(script) != string(req.Script) {
			return 0, userErr("The exchange's payment doesn't go to this wallet's address.")
		}
		amt, _ := btcutil.NewAmount(r.Value)
		resp.Sats = int64(amt)
		wc.addCoin(resp.Op, resp.Sats, script)
	}
	return resp.Sats, nil
}

// starterView is what the page shows about starter coins (nil: none here).
func (w *Wallet) starterView(chain string, public bool) *StarterView {
	if !public && !starterLocal {
		return nil
	}
	var r StarterInfoResp
	if w.look("/v1/starter/info", StarterInfoReq{w.Account, chain}, &r) != nil || r.Sats <= 0 {
		return nil
	}
	return &StarterView{Sats: r.Sats, Got: r.Got, Note: r.Note}
}
