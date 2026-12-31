package main

// Ethereum in the separate exchange and wallet programs. Each side has its
// own key and checks the other's signatures with ecrecover, as the contract
// does. Message order for a new state (a trade, the opening state, or the
// state after the exchange adds buying capacity):
//
//  1. the exchange proposes the split (nonce, user's share);
//  2. the wallet checks it is exactly what was asked for, signs it, sends it;
//  3. the exchange checks that signature, then sends its own.
//
// No revocation is needed: during an exit the contract only accepts a newer
// state. Settling needs a separate settle signature from both, which the
// exchange only gives for the latest state, and after which it stops trading
// on that vault.
//
// Test networks only. Not audited.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
)

// ------------------------------------------------------------------ messages

type EthInfoResp struct {
	ExchAddr  string
	ExitDelay int64
	PQ        string `json:",omitempty"` // the exchange's quantum-resistant contract (vault_eth_quantum.go)
	Contract  string `json:",omitempty"` // the exchange's ordinary contract
}
type EthChainReq struct{ Chain string } // empty: Ethereum
type EthOpenReq struct {
	Account, VaultID string
	Chain            string
	Claim            []byte `json:",omitempty"` // the vault owner's EVM signature on claimDigest (app_shared.go)
}
type EthStateOffer struct {
	VaultID            string
	Nonce              int
	Label              string
	UserSats, ExchSats int64
	Price              int64  `json:",omitempty"` // "Trade now": the price used (only for the wallet's chart)
	Ask                string `json:",omitempty"` // buying capacity: the wallet's own signature (hex) from when it asked for it
}
type EthCommitReq struct {
	VaultID string
	Nonce   int
	UserSig []byte
	Chain   string
}
type EthCommitResp struct {
	ExchSig   []byte
	CashCents int64
}
type EthOrderReq struct {
	VaultID, Side string
	Sats          int64
	Chain         string
	Fee           int64 `json:",omitempty"` // the rate the wallet agreed to (exchange_fee.go)
}
type EthCapacityReq struct {
	VaultID string
	Sats    int64
	Chain   string
	Ask     []byte `json:",omitempty"` // the wallet's signature on what it asks for (capAsk)
}
type EthSettleReq struct {
	VaultID string
	UserSig []byte `json:",omitempty"` // from older wallets: on the settle message for the latest state
	Chain   string
}
type EthSettleResp struct{ ExchSig []byte }

// ------------------------------------------------------------------ exchange side

type xEth struct {
	id, ticker string
	vaults     map[string]*xEthVault
	c          *EthEngine // RPC and contract helpers only
	key        *btcec.PrivateKey
	addr       string
	delay      int64
	price      int64
	mode       string
	spare      *int64 // what it can still add to vaults, as last looked up (spareLook)
	spareAt    time.Time

	q         *EthEngine           // the quantum-resistant contract (vault_eth_quantum.go)
	pqPending map[string][]*pqBook // by account: books made for vaults not opened yet
	owners    map[string]string    // whose the vaults in the contracts are, as far as looked (scanOwners)
	ownersAt  map[string]int64     // the next vault number to look at, by contract
	scanned   time.Time            // when it last looked
	goBack    bool                 // just loaded: look at the last few again (ownersBack)

	// public test networks (chain_evm_public.go)
	announce  func(evmContracts) error // tells the chains program where the contracts are
	lookup    func() evmContracts      // asks it: another exchange may have put them there already
	announced evmContracts             // what it last told it
	deployTx  string
	lastTry   time.Time
	setupNote string
	stocked   bool // dollars: it has some, and the contract may take them (usdStock)
	wanted    bool // dollars: a wallet asked about them

	// the round of looking at the vaults (app_look_ahead.go)
	looked int64                    // the block at which every vault was last looked at
	ahead  map[string]ethChainVault // what the contract said just now, for the vaults whose turn it was
	turn   turns
}

type xEthVault struct {
	id       *big.Int
	pq       *pqSide // nil: a vault on CastleVault
	account  string
	user     string
	states   []*ethState
	pend     *xEthPend
	fundTx   string
	fundAmt  int64
	fundAsk  []byte // the wallet's signature on that request, to show it to a copy that doesn't remember
	settling bool
	exchLast int
	exchPend string
	closed   bool
	exiting  bool // an exit is under way, as the last tick saw it (for the admin page)
	seen     bool // a tick has looked at it
	events   []string

	// its record in the file (app_save.go)
	rec     *xEthVaultRec
	mark    ethVaultMark
	touched bool // asked for since the record was made

	putBack bool // as xVault.putBack
}

type xEthPend struct {
	leg  *fillLeg // the order book fill it's for, if any: done once the trade is recorded
	kind string   // "open", "order", "fund" (the exchange's deposit is on its way), "capacity"
	side string
	cost int64 // the cash it moves, with the fee in it
	fee  int64
	st   *ethState
	// It comes after this sale, which pays for it (newSale, vault_swap.go); "" once that's signed.
	after string
	sale  string // it is that sale
}

func (v *xEthVault) latest() *ethState { return v.states[len(v.states)-1] }
func (v *xEthVault) log(f string, a ...any) {
	v.events = append(v.events, fmt.Sprintf(f, a...))
}

// AttachEth connects the exchange to the Ethereum node and contract.
func (x *Exchange) AttachEth(ep EthEndpoint, price int64) string {
	return x.AttachEVM("eth", ep, price)
}

// AttachEVM connects the exchange to one EVM chain's node and contract.
func (x *Exchange) AttachEVM(chain string, ep EthEndpoint, price int64) string {
	x.mu.Lock()
	defer x.mu.Unlock()
	k, _ := btcec.NewPrivateKey()
	ticker := "ETH"
	if c, ok := evmByID(chain); ok {
		ticker = c.Ticker
	}
	if x.evm == nil {
		x.evm = map[string]*xEth{}
	}
	c := lightFor(chain, ep)
	xe := &xEth{id: chain, ticker: ticker, c: c, key: k, addr: c.addrOf(k), delay: ep.ExitDelay, price: price, mode: "honest",
		vaults: map[string]*xEthVault{}}
	xe.c.signer = func(a string) *btcec.PrivateKey {
		if strings.EqualFold(a, xe.addr) {
			return xe.key
		}
		return nil
	}
	xe.c.sender = xe.addr
	withOlder(xe.c, ep.OldContract, castleVaultOldBin) // chain_evm_versions.go
	xe.q = pqLight(xe.c)
	x.evm[chain] = xe
	x.attachUSD(xe, ep) // chain_evm_dollars.go
	return xe.addr
}

// evmID is the chain a message is for. Empty means Ethereum, as before
// there were other EVM chains.
func evmID(chain string) string {
	if chain == "" {
		return "eth"
	}
	return chain
}

// evmc returns the exchange's side of an EVM chain (x.mu held).
func (x *Exchange) evmc(chain string) (*xEth, error) {
	xe := x.evm[evmID(chain)]
	if xe == nil {
		name := evmID(chain)
		if c, ok := evmByID(name); ok {
			name = c.Name
		}
		return nil, userErr("This exchange has no %s.", name)
	}
	return xe, nil
}

func (x *Exchange) ethVault(chain, id string) (*xEth, *xEthVault, error) {
	xe, err := x.evmc(chain)
	if err != nil {
		return nil, nil, err
	}
	v, ok := xe.vaults[id]
	if !ok {
		return nil, nil, userErr("Unknown vault.")
	}
	v.touched = true
	return xe, v, nil
}

func (x *Exchange) ethInfo(r EthChainReq) (EthInfoResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	xe, err := x.evmc(r.Chain)
	if err != nil {
		return EthInfoResp{}, err
	}
	return EthInfoResp{xe.addr, xe.delay, xe.q.contract, xe.c.contract}, nil
}

// ethOpen: the user has already locked ETH with open(); the deposit is safe
// without the exchange (finalize refunds it). The exchange checks the vault
// on the chain and proposes state #0.
func (x *Exchange) ethOpen(r EthOpenReq) (EthStateOffer, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	xe, err := x.evmc(r.Chain)
	if err != nil {
		return EthStateOffer{}, err
	}
	if xe.mode == "offline" {
		return EthStateOffer{}, userErr("The exchange is offline.")
	}
	known := xe.vaults[r.VaultID]
	if known != nil {
		if known.account != r.Account || len(known.states) > 0 || known.closed {
			return EthStateOffer{}, userErr(alreadyOpen)
		}
		if known.pend != nil {
			return known.pend.offer(r.VaultID), nil // the wallet didn't get the answer
		}
		// Registered, but the offer is gone (older versions didn't save it):
		// it's made again below.
	}
	pq, id, ok := parseEthVault(xe.id, r.VaultID)
	if !ok {
		return EthStateOffer{}, userErr("Bad vault number.")
	}
	if known == nil {
		if err := x.evmRoom(xe, r.Account); err != nil {
			return EthStateOffer{}, err
		}
	}
	c := xe.c
	if pq {
		if c = xe.q; c.contract == "" {
			return EthStateOffer{}, userErr("The exchange has no quantum-resistant contract on %s yet.", evmName(xe.id))
		}
	}
	c = c.at(id)
	if !c.numbered(id) {
		return EthStateOffer{}, userErr("Bad vault number.")
	}
	cv, err := c.readVaultID(id)
	if err != nil || cv.amount < 0 || cv.amount == 0 && !(c.dollars && cv.there()) { // (a dollar vault can start empty)
		return EthStateOffer{}, userErr("That vault isn't on the chain yet.")
	}
	if !strings.EqualFold(cv.exchange, xe.addr) || cv.exitDelay != xe.delay || cv.closed || cv.exitStart != 0 {
		return EthStateOffer{}, userErr("That vault isn't set up with this exchange's address and exit delay.")
	}
	// The vault's owner must sign for this account, so nobody else can register
	// the vault's number first (required on a shared exchange).
	if x.shared || len(r.Claim) > 0 {
		if !c.claimedBy(cv.user, id, r.Account, r.Claim) {
			return EthStateOffer{}, userErr("That vault isn't yours: its owner's signature for your account is missing.")
		}
	}
	st := &ethState{Index: 0, Label: "Opening balance", UserSats: cv.amount}
	if known != nil {
		known.pend = &xEthPend{kind: "open", st: st}
		return known.pend.offer(r.VaultID), x.saveNow()
	}
	v := &xEthVault{id: id, account: r.Account, user: cv.user, exchLast: -1}
	if pq {
		// The vault must record one of this exchange's own books, made for
		// this account; the user's book key is the one the contract checks.
		uk, ek, err := c.readKeys(id)
		if err != nil {
			return EthStateOffer{}, err
		}
		b := xe.pqTake(r.Account, ek)
		if b == nil {
			return EthStateOffer{}, userErr("That vault doesn't use a book of one-time keys this exchange made for your account.")
		}
		v.pq = &pqSide{book: b, theirKey: uk, theirMax: -1}
		v.log("Quantum-resistant vault: both sides sign with one-time hash-based keys")
	}
	v.pend = &xEthPend{kind: "open", st: st}
	xe.vaults[r.VaultID] = v
	return v.pend.offer(r.VaultID), x.saveNow()
}

func (x *Exchange) ethTradable(xe *xEth, v *xEthVault) error {
	if len(v.states) == 0 || v.closed {
		return userErr("This vault isn't open.")
	}
	if xe.mode == "offline" {
		return userErr("The exchange is offline and isn't accepting orders.")
	}
	if v.settling {
		return userErr("A settlement was signed for this vault, so it can't trade any more.")
	}
	if v.putBack {
		return userErr(askShow)
	}
	if v.pend != nil && v.pend.kind == "fund" {
		return userErr("The exchange's deposit is waiting for a block.")
	}
	if v.pend != nil && v.pend.kind == "capacity" {
		return userErr("The buying capacity the exchange added is waiting for your wallet's signature. It signs by itself in a moment.")
	}
	if v.pq != nil && (v.pq.book.left() <= 2 || v.pq.theirMax >= pqExitPage-2) {
		return userErr("This vault's one-time keys are nearly all used. Settle it and open a new one.")
	}
	cv, err := xe.cv(v).readVaultID(v.id)
	if err != nil {
		return err
	}
	if cv.exitStart != 0 || cv.closed {
		return userErr("Trading is frozen while an exit is in progress.")
	}
	if l := v.latest(); !strings.EqualFold(cv.user, v.user) || cv.amount < l.UserSats+l.ExchSats {
		// A network can replace its newest blocks, and then what was in them
		// waits again (or, for a vault, comes back under another number).
		return userErr("The coins of this vault aren't on the chain right now: the block they were in was replaced by another. Trading goes on once they're in a block again.")
	}
	return nil
}

func (x *Exchange) ethOrder(r EthOrderReq) (EthStateOffer, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	xe, v, err := x.ethVault(r.Chain, r.VaultID)
	if err != nil {
		return EthStateOffer{}, err
	}
	if err := x.ethTradable(xe, v); err != nil {
		return EthStateOffer{}, err
	}
	if r.Sats <= 0 {
		return EthStateOffer{}, userErr("Enter an amount above zero.")
	}
	l := v.latest()
	if err := wholeCents(xe.id, r.Sats); err != nil {
		return EthStateOffer{}, err
	}
	if err := x.priceFresh(xe.id, xe.ticker); err != nil {
		return EthStateOffer{}, err
	}
	rate := x.feeOn(xe.id, false)
	if err := feeAgreed(r.Fee, rate); err != nil {
		return EthStateOffer{}, err
	}
	buy := r.Side == "buy"
	cost := tradeCost(buy, r.Sats, xe.price)
	fee := feeOf(cost, rate)
	cost = withFee(buy, cost, rate)
	user, exch := l.UserSats-r.Sats, l.ExchSats+r.Sats
	label := fmt.Sprintf("Sold %s at %s", fmtCoin(r.Sats, xe.ticker), fmtPrice(xe.price))
	if isUSD(xe.id) {
		label = "Moved " + fmtCoin(r.Sats, xe.ticker) + " to the exchange"
	}
	switch r.Side {
	case "sell":
		if r.Sats > l.UserSats {
			return EthStateOffer{}, userErr("You only have %s in the vault to sell.", fmtCoin(l.UserSats, xe.ticker))
		}
		if err := x.freeToTrade(xe.id, r.VaultID, "sell", r.Sats, l.UserSats, xe.ticker); err != nil {
			return EthStateOffer{}, err
		}
	case "buy":
		if r.Sats > l.ExchSats {
			return EthStateOffer{}, userErr("The exchange's side of the vault holds %s, so that's the most you can buy. Ask for more buying capacity to buy more.", fmtCoin(l.ExchSats, xe.ticker))
		}
		if err := x.freeToTrade(xe.id, r.VaultID, "buy", r.Sats, l.ExchSats, xe.ticker); err != nil {
			return EthStateOffer{}, err
		}
		if err := x.canPay(v.account, vaultKey(xe.id, r.VaultID), cost, false); err != nil {
			return EthStateOffer{}, err
		}
		user, exch = l.UserSats+r.Sats, l.ExchSats-r.Sats
		label = fmt.Sprintf("Bought %s at %s", fmtCoin(r.Sats, xe.ticker), fmtPrice(xe.price))
		if isUSD(xe.id) {
			label = "Moved " + fmtCoin(r.Sats, xe.ticker) + " into the vault"
		}
	default:
		return EthStateOffer{}, userErr("Unknown order side.")
	}
	st := &ethState{Index: len(v.states), Label: label, UserSats: user, ExchSats: exch}
	v.pend = &xEthPend{kind: "order", side: r.Side, cost: cost, fee: fee, st: st}
	return EthStateOffer{r.VaultID, st.Index, label, user, exch, xe.price, ""}, nil
}

// ethCommit: the wallet's signature on the proposed state arrives; the
// exchange checks it, signs, records the coins and the cash together, saves,
// and answers with its own signature. The same request again (the wallet
// didn't get the answer) gets the same answer (vault_finish.go).
func (x *Exchange) ethCommit(r EthCommitReq) (EthCommitResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	xe, v, err := x.ethVault(r.Chain, r.VaultID)
	if err != nil {
		return EthCommitResp{}, err
	}
	if n := len(v.states); n > 0 && r.Nonce == n-1 && len(r.UserSig) > 0 && bytes.Equal(r.UserSig, v.states[n-1].userSig) {
		return x.ethCommitted(v) // already recorded: the answer again
	}
	p := v.pend
	if p == nil || p.kind == "fund" || p.st.Index != r.Nonce {
		return EthCommitResp{}, userErr("There's no matching state waiting for your signature.")
	}
	if p.after != "" {
		return EthCommitResp{}, userErr(saleFirst)
	}
	if p.kind == "order" { // the coins must still be able to follow
		if v.settling {
			return EthCommitResp{}, userErr("A settlement was signed for this vault before the trade was finished, so the trade didn't happen.")
		}
		cv, err := xe.cv(v).readVaultID(v.id)
		if err != nil {
			return EthCommitResp{}, err
		}
		if v.closed || cv.closed || cv.exitStart != 0 {
			return EthCommitResp{}, userErr("An exit started before the trade was finished, so the trade didn't happen.")
		}
	}
	// (Kept with the offer: if the next step fails, the wallet sends the same
	// signature again, and a one-time key is only accepted once.)
	if !bytes.Equal(p.st.userSig, r.UserSig) {
		if !xe.userSigOK(v, "castlekeep-state", p.st.Index, p.st.UserSats, r.UserSig) {
			return EthCommitResp{}, userErr("Your signature on the new state doesn't check out.")
		}
		p.st.userSig = r.UserSig
	}
	if p.kind == "order" && paysSide(p.side) && x.cash[v.account] < p.cost { // (it was set aside: this never happens)
		return EthCommitResp{}, userErr("The cash for this isn't there.")
	}
	sig, err := x.ethSign(xe, v, "castlekeep-state", p.st.Index, p.st.UserSats)
	if err != nil {
		return EthCommitResp{}, err
	}
	p.st.exchSig = sig
	x.ethRecord(xe, r.VaultID, v, p)
	return x.ethCommitted(v)
}

// ethCapacity: the exchange locks its own ETH with fund(). The new state is
// proposed once that deposit has confirmed (ethCapacityOffer). Until then,
// if an exit happened, the exchange would just get its deposit back.
func (x *Exchange) ethCapacity(r EthCapacityReq) (empty, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	xe, v, err := x.ethVault(r.Chain, r.VaultID)
	if err != nil {
		return empty{}, err
	}
	if err := x.ethTradable(xe, v); err != nil {
		return empty{}, err
	}
	if least, most := addRange(xe.id); r.Sats < least || r.Sats > most {
		return empty{}, userErr("Ask for between %s and %s.", fmtCoin(least, xe.ticker), fmtCoin(most, xe.ticker))
	}
	fee := addFee(xe.id, r.Sats)
	if fee > v.latest().UserSats {
		return empty{}, userErr("The fee is more than your share of the vault.")
	}
	if x.freeToTrade(xe.id, r.VaultID, "sell", fee, v.latest().UserSats, "") != nil {
		return empty{}, userErr(feeHeld)
	}
	if isUSD(xe.id) && !xe.stocked {
		return empty{}, userErr("The exchange is getting its test dollars ready. That takes a block or two.")
	}
	if err := x.addRoom(v.account, xe.id); err != nil {
		return empty{}, err
	}
	value, data := xe.cv(v).fundCall(xe.addr, v.id, r.Sats)
	info := &TxInfo{Label: "Exchange locks buying capacity"}
	ask := r.Ask
	if len(ask) != schnorr.SignatureSize {
		ask = nil // (an older wallet)
	}
	tx, amt, asked, pend := v.fundTx, v.fundAmt, v.fundAsk, v.pend
	info.before = func(hash string) error {
		v.fundTx, v.fundAmt, v.fundAsk, v.pend = hash, r.Sats, ask, &xEthPend{kind: "fund"}
		return x.saveNow()
	}
	if _, err := xe.cv(v).send(xe.addr, value, data, info, "fund sent", "fund refused"); err != nil {
		v.fundTx, v.fundAmt, v.fundAsk, v.pend = tx, amt, asked, pend
		x.save()
		return empty{}, userErr("The %s refused the exchange's deposit: %s", contractWord(xe.id), revertReason(err))
	}
	v.log("Sent %s of buying capacity", fmtCoin(r.Sats, xe.ticker))
	x.save()
	return empty{}, nil
}

func (x *Exchange) ethCapacityOffer(r EthOpenReq) (EthStateOffer, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	xe, v, err := x.ethVault(r.Chain, r.VaultID)
	if err != nil {
		return EthStateOffer{}, err
	}
	if v.pend == nil || v.pend.kind != "fund" && v.pend.kind != "capacity" {
		return EthStateOffer{}, userErr(noCapacity)
	}
	c := xe.cv(v)
	if c.failed(v.fundTx) {
		v.pend = nil
		return EthStateOffer{}, userErr(capacityFailed)
	}
	if v.pend.kind == "capacity" {
		off := v.pend.offer(r.VaultID) // the wallet didn't get the answer
		off.Ask = hex.EncodeToString(v.fundAsk)
		return off, nil
	}
	if c.receipt(v.fundTx) != 1 { // (it can have failed since the question above)
		return EthStateOffer{}, userErr(capacityWaits)
	}
	l := v.latest()
	fee := addFee(xe.id, v.fundAmt)
	label := fmt.Sprintf("Exchange locked %s (fee %s)", fmtCoin(v.fundAmt, xe.ticker), fmtCoin(fee, xe.ticker))
	if fee == 0 {
		label = "Exchange locked " + fmtCoin(v.fundAmt, xe.ticker)
	}
	st := &ethState{Index: len(v.states), Label: label, UserSats: l.UserSats - fee, ExchSats: l.ExchSats + v.fundAmt + fee}
	v.pend = &xEthPend{kind: "capacity", st: st}
	return EthStateOffer{r.VaultID, st.Index, label, st.UserSats, st.ExchSats, 0, hex.EncodeToString(v.fundAsk)}, nil
}

func (x *Exchange) ethSettle(r EthSettleReq) (EthSettleResp, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	xe, v, err := x.ethVault(r.Chain, r.VaultID)
	if err != nil {
		return EthSettleResp{}, err
	}
	switch xe.mode {
	case "offline":
		return EthSettleResp{}, userErr("The exchange is offline. Request an exit instead.")
	case "malicious":
		return EthSettleResp{}, userErr("The exchange won't co-sign a settlement. Request an exit instead.")
	}
	if !v.settling {
		if err := x.ethTradable(xe, v); err != nil {
			return EthSettleResp{}, err
		}
	}
	l := v.latest()
	if len(r.UserSig) > 0 && !xe.userSigOK(v, "castlekeep-settle", l.Index, l.UserSats, r.UserSig) {
		return EthSettleResp{}, userErr("Your settle signature doesn't check out (it must be for the latest state).")
	}
	sig, err := x.ethSign(xe, v, "castlekeep-settle", l.Index, l.UserSats)
	if err != nil {
		return EthSettleResp{}, err
	}
	v.settling = true
	x.endOrders()
	return EthSettleResp{sig}, nil
}

// ethTick is the exchange's Ethereum watchtower: during an exit it submits
// its latest state (or, when malicious, the one that pays it most).
var ownersEvery = time.Minute // how often the exchange looks for vaults that nobody registered

func (x *Exchange) ethTick() {
	for _, xe := range x.evm {
		x.evmTick(xe)
	}
}

func (x *Exchange) evmTick(xe *xEth) {
	if isUSD(xe.id) {
		x.usdStock(xe)
	} else {
		x.evmSetup(xe)
		x.unsentEVM(xe) // (before sendAgain, which clears out what's done)
		xe.c.sendAgain()
	}
	if xe.c.sol == nil && xe.c.contract != "" && time.Since(xe.scanned) > ownersEvery {
		xe.scanOwners()
	}
	now := int64(-1)
	for key, v := range xe.vaults {
		if v.closed || len(v.states) == 0 {
			continue
		}
		c := xe.cv(v)
		cv, ok := xe.ahead[key]
		if !ok {
			continue // another one's turn, or the node didn't answer
		}
		v.seen = true
		if cv.closed {
			v.closed, v.pend = true, nil
			v.log("Vault closed on the chain")
			continue
		}
		v.exiting = cv.exitStart != 0
		if cv.exitStart == 0 || xe.mode == "offline" {
			continue
		}
		if now < 0 {
			now = xe.c.chainTime()
		}
		if now >= cv.exitStart+cv.exitDelay {
			continue
		}
		pick := v.latest()
		if xe.mode == "malicious" {
			for _, s := range v.states {
				if s.ExchSats > pick.ExchSats {
					pick = s
				}
			}
		}
		if v.exchPend != "" && c.failed(v.exchPend) {
			v.exchLast, v.exchPend = -1, "" // it didn't happen: submit again
		}
		busy := v.exchPend != "" && c.receipt(v.exchPend) == 0
		if busy || v.exchLast == pick.Index || (cv.hasBest && int64(pick.Index) <= cv.bestNonce) {
			continue
		}
		hash, err := c.send(xe.addr, nil, c.submitFor(v.pq != nil, v.id, pick),
			&TxInfo{Label: "Exchange submits a state"}, "submitted", "refused")
		if err == nil {
			v.exchLast, v.exchPend = pick.Index, hash
			v.log("Submitted state #%d during the exit window", pick.Index)
		}
	}
}

// ------------------------------------------------------------------ wallet side

// wEth is an EVM coin at one exchange: the vault there, and the wallet's account.
type wEth struct {
	*evmPurse
	exchAddr string
	vault    *wEthVault
	books    int64 // the last quantum-resistant vault's number (bookNumber, wallet_catchup.go)
	seek           // the file may be from before a vault was opened (wallet_catchup.go)
}

// evmPurse is the wallet's own account on one EVM chain, the same one at
// every exchange (wallet_exchanges.go).
type evmPurse struct {
	id, ticker string
	c          *EthEngine
	key        *btcec.PrivateKey
	addr       string
	delay      int64

	q *EthEngine // the quantum-resistant contract (vault_eth_quantum.go)

	// public test networks (chain_evm_public.go)
	lookup    func() evmContracts // asks the chains program for the contract addresses
	checked   bool                // the contract's code is this version's CastleVault
	qChecked  bool                // and the quantum-resistant one's is CastleVaultPQ
	lastLook  time.Time
	setupNote string
}

// closing: the last vault's payout isn't in a block yet. (A public node may
// not keep old receipts: the vault says it too.)
func (we *wEth) closing(v *wEthVault) bool {
	if v == nil || v.closed == "" || v.closeTx == "" || we.cv(v).receipt(v.closeTx) == 1 {
		return false
	}
	cv, err := we.cv(v).readVaultID(v.id)
	return err != nil || !cv.closed
}

type wEthVault struct {
	looks           // is the newest state in the file the newest there is? (wallet_catchup.go)
	id              *big.Int
	pq              *pqSide // nil: a vault on CastleVault
	states          []*ethState
	openTx, exitTx  string
	closeTx, closed string
	closeSure       bool // a block has what closed it (until then something else may)
	capPending      bool
	capSats         int64
	capFor          int // the state it was asked for with; -1: only the exchange says that it was
	userLast        int
	userPend        string
	exchFault       string
	Events          []string

	// unfinished steps (vault_finish.go)
	mined     bool     // the deposit is in a block (until state #0 is agreed)
	openWhy   string   // why state #0 isn't agreed yet, for the page
	offered   bool     // the exchange may hold an offer the wallet won't finish
	wait      *ethWait // a state signed and sent, but not answered; saved
	capUnsure bool     // no answer yet on whether the exchange is adding buying capacity; saved
	unproven  bool     // some of its older states came from the exchange, unchecked (least); saved
	settling  bool     // both sides signed to settle it: it can't trade any more, even if that didn't go through; saved
	told      string   // what ethVaultNews said last (wallet_lookout.go); saved
}

// errSettling: the settlement both sides signed pays the split of that moment,
// and whoever has seen it can still send it. A newer split could be undone.
var errSettling = userErr("You started settling this vault, so it can't trade any more. Press Settle again, or request an exit.")

func (v *wEthVault) latest() *ethState { return v.states[len(v.states)-1] }
func (v *wEthVault) log(f string, a ...any) {
	v.Events = append(v.Events, fmt.Sprintf(f, a...))
}

// AttachEth gives the wallet its own Ethereum key on the node.
func (w *Wallet) AttachEth(ep EthEndpoint) string { return w.AttachEVM("eth", ep) }

// AttachEVM gives the wallet its own key on one EVM chain.
func (w *Wallet) AttachEVM(chain string, ep EthEndpoint) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	k, _ := btcec.NewPrivateKey()
	ticker := "ETH"
	if c, ok := evmByID(chain); ok {
		ticker = c.Ticker
	}
	if w.evm == nil {
		w.evm = map[string]*wEth{}
	}
	c := lightFor(chain, ep)
	we := &wEth{evmPurse: &evmPurse{id: chain, ticker: ticker, c: c, key: k, addr: c.addrOf(k), delay: ep.ExitDelay}}
	we.c.signer = func(a string) *btcec.PrivateKey {
		if strings.EqualFold(a, we.addr) {
			return we.key
		}
		return nil
	}
	we.c.sender = we.addr
	withOlder(we.c, ep.OldContract, castleVaultOldBin) // chain_evm_versions.go
	we.q = pqLight(we.c)
	w.evm[chain] = we
	w.attachUSD(we, ep) // chain_evm_dollars.go
	return we.addr
}

// evmw returns the wallet's side of an EVM chain (w.mu held).
func (w *Wallet) evmw(chain string) (*wEth, error) {
	we := w.evm[evmID(chain)]
	if we == nil {
		name := evmID(chain)
		if c, ok := evmByID(name); ok {
			name = c.Name
		}
		return nil, userErr("This wallet has no %s.", name)
	}
	return we, nil
}

func (w *Wallet) ethVault(chain string) (*wEth, *wEthVault, error) {
	we, err := w.evmw(chain)
	if err != nil {
		return nil, nil, err
	}
	if we.vault == nil || we.vault.closed != "" {
		return nil, nil, userErr("Open a vault first.")
	}
	return we, we.vault, nil
}

// EthOpen locks ETH with the contract's open(). This is safe to do before
// the exchange signs anything: if nobody ever submits a state, finalize pays
// the deposit back after the exit window. With pq it opens a quantum-resistant
// vault on CastleVaultPQ (vault_eth_quantum.go).
func (w *Wallet) EthOpen(chain string, sats int64, pq bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	we, err := w.evmw(chain)
	if err != nil {
		return err
	}
	if we.vault != nil && we.vault.closed == "" {
		return userErr("You already have an open vault.")
	}
	if we.closing(we.vault) {
		return userErr("Your last vault is still closing: its payout needs a block first.")
	}
	if we.c.public && !we.checked {
		we.lastLook = time.Time{}
		w.evmSetup(we)
		if !we.checked {
			return userErr("Not ready to lock yet: %s", we.setupNote)
		}
	}
	var info EthInfoResp
	if err := w.call("/v1/eth/info", EthChainReq{we.id}, &info); err != nil {
		return err
	}
	if info.ExitDelay != we.delay {
		return userErr("The exchange asked for a different exit window (%d seconds). Refusing.", info.ExitDelay)
	}
	if !we.c.addrOK(info.ExchAddr) {
		return userErr("The exchange's address on %s doesn't look right. Refusing.", evmName(we.id))
	}
	we.exchAddr = info.ExchAddr
	if err := w.ethFind(we); err != nil { // the file may be from before one was opened
		return err
	}
	if we.vault != nil && we.vault.closed == "" {
		return userErr("You already have an open vault: your wallet has just found it again at the exchange.")
	}
	if err := w.roomToLeave(we, sats, pq); err != nil {
		return err
	}
	if pq {
		return w.pqOpen(we, sats, info)
	}
	if info.Contract != "" && !strings.EqualFold(info.Contract, we.c.contract) {
		return userErr("The exchange uses a different contract (%s) than the chains program reports (%s). Refusing.", info.Contract, we.c.contract)
	}
	id, value, data, err := we.c.openVault(we.key, info.ExchAddr, we.delay, sats)
	if errors.Is(err, errUser) {
		return err
	}
	if err != nil {
		return userErr("Couldn't read the %s.", contractWord(we.id))
	}
	before := we.vault
	v := &wEthVault{looks: looks{sure: true}, id: id, userLast: -1}
	_, err = we.c.send(we.addr, value, data,
		&TxInfo{Label: "Lock " + we.ticker, before: w.openSaved(we, v)}, "sent", "refused")
	if err != nil {
		we.vault = before
		w.save()
		if errors.Is(err, errUser) {
			return err // it wasn't sent
		}
		return userErr("The %s refused the deposit: %s", contractWord(we.id), revertReason(err))
	}
	if sats > 0 {
		we.vault.log("Locked %s into vault #%s. %s", fmtCoin(sats, we.ticker), vaultName(id), we.c.confirms())
	} else {
		we.vault.log("Opened vault #%s. %s", vaultName(id), we.c.confirms())
	}
	w.save()
	return nil
}

// openSaved puts a new vault in the wallet's file before its deposit is sent:
// nothing else would find the coins again.
func (w *Wallet) openSaved(we *wEth, v *wEthVault) func(string) error {
	return func(hash string) error {
		v.openTx, we.vault = hash, v
		return w.saveSafe() // wallet_catchup.go
	}
}

// closeSaved puts how a vault is being closed in the file before that's sent.
// If it then can't be sent, reopen takes it back.
func (w *Wallet) closeSaved(v *wEthVault, how string) (before func(string) error, reopen func()) {
	return func(hash string) error {
			v.closeTx, v.closed = hash, how
			return w.saveNow()
		}, func() {
			v.closeTx, v.closed = "", ""
			w.save()
		}
}

// pqOpen opens a quantum-resistant vault: our own book of one-time keys, a
// fresh one from the exchange, both keys recorded by open(). The book is
// saved before the deposit is sent, so its keys can't be lost. (w.mu held.)
func (w *Wallet) pqOpen(we *wEth, sats int64, info EthInfoResp) error {
	if !we.pqReady() {
		if we.c.public {
			we.lastLook = time.Time{}
			w.evmSetup(we)
		}
		if !we.pqReady() {
			return userErr("There's no quantum-resistant contract on %s yet.", evmName(we.id))
		}
	}
	if !strings.EqualFold(info.PQ, we.q.contract) {
		return userErr("The exchange uses a different quantum-resistant contract (%s) than the chains program reports (%s). Refusing.", info.PQ, we.q.contract)
	}
	var br EthBookResp
	if err := w.call("/v1/eth/pq/book", EthBookReq{w.Account, we.id}, &br); err != nil {
		return err
	}
	if len(br.Key) != 32 || !strings.EqualFold(br.Contract, we.q.contract) {
		return userErr("The exchange's one-time key book doesn't look right. Refusing.")
	}
	b, err := we.q.ethCall(calldata("nextId()"))
	if err != nil || len(b) < 32 {
		return userErr("Couldn't read the contract.")
	}
	id := new(big.Int).SetBytes(b[:32])
	number, err := we.bookNumber(id)
	if err != nil {
		return err
	}
	book := pqBookFrom(w.bookSeed(we, we.q.contract, number, br.Key), 0) // (wallet_catchup.go)
	mine := book.Key()
	before := we.vault
	v := &wEthVault{looks: looks{sure: true}, id: id, userLast: -1, pq: &pqSide{book: book, theirKey: br.Key, theirMax: -1, synced: true}}
	save := w.openSaved(we, v)
	_, err = we.q.send(we.addr, toWei(sats), pqOpenCall(we.exchAddr, we.delay, mine, br.Key),
		&TxInfo{Label: "Lock " + we.ticker + " (quantum-resistant)", before: func(hash string) error {
			we.books = number // never again, whether this deposit gets there or not
			return save(hash)
		}}, "sent", "refused")
	if err != nil {
		we.vault = before
		w.save()
		if errors.Is(err, errUser) {
			return err // it wasn't sent
		}
		return userErr("The contract refused the deposit: %s", revertReason(err))
	}
	v.log("Locked %s into quantum-resistant vault #%s. %s", fmtCoin(sats, we.ticker), vaultName(v.id), we.c.confirms())
	return nil
}

// ethAgree runs steps 2 and 3 for a state the exchange proposed: check the
// split is what we expect, sign, send, and check the exchange's signature.
// Once our signature is sent the state is unfinished until the exchange's is
// in (vault_finish.go): the same signature is sent again, never another one
// for the same number. note is what to write down then.
func (w *Wallet) ethAgree(we *wEth, v *wEthVault, off EthStateOffer, wantUser, total int64, note tradeNote) error {
	if v.settling {
		return errSettling
	}
	if off.Nonce != len(v.states) || off.UserSats != wantUser || off.UserSats+off.ExchSats != total {
		return userErr("The exchange proposed a different split than agreed. Refusing.")
	}
	sig, err := w.ethSign(we, v, "castlekeep-state", off.Nonce, off.UserSats)
	if err != nil {
		return err
	}
	v.wait, v.offered = &ethWait{Off: off, Sig: sig, Note: note}, false
	if err := w.saveSafe(); err != nil { // wallet_catchup.go
		v.wait, v.offered, v.copied = nil, true, true
		return laterErr{err}
	}
	err = askTwice(func() error { return w.ethFinish(we, v) })
	if isUnfinished(err) {
		v.wait.Note.Late = true
	}
	return err
}

// openFaults are what older versions wrote down, for good, when they looked at
// the vault on the chain too early. It only ever means "look again".
var openFaults = map[string]bool{
	"the vault on the chain isn't ours":                            true,
	"the vault on the chain doesn't record our one-time key books": true,
}

// ethRegister: once the deposit confirms, agree state #0 with the exchange.
// Until that works it's tried again on every tick: a node can be a block
// behind the one that had the receipt, and the exchange can be away. openWhy
// says what it's waiting for. The deposit is safe meanwhile: an exit pays it
// back whole.
func (w *Wallet) ethRegister(we *wEth, v *wEthVault) {
	c := we.cv(v)
	if len(v.states) > 0 || v.closed != "" {
		return
	}
	if openFaults[v.exchFault] {
		v.exchFault = ""
	}
	if v.exchFault != "" {
		return
	}
	if v.wait != nil {
		if err := w.ethFinish(we, v); !refused(err) {
			return
		}
		// The exchange doesn't know the offer any more: ask for it again, and
		// send the same signature below.
	}
	if v.pq != nil && v.openTx == "" {
		// The program stopped while sending the deposit: look for it by its keys.
		if id := we.pqFind(v); id != nil {
			v.id, v.openTx = id, "found"
			v.log("Found your vault #%s on the chain", vaultName(id))
		}
		return
	}
	const behind = "Your deposit is in a block, but the node your wallet asks hasn't caught up with it yet. Your wallet keeps looking."
	if v.openTx != "found" {
		mined := c.receipt(v.openTx)
		switch {
		case mined == 0 && !we.holds(v) && (!c.lost(v.openTx) || c.out.get(v.openTx) == nil):
			return
		case mined == -1, mined == 0 && !we.holds(v):
			we.vault = nil
			w.notify(we.id, "Your deposit into the vault didn't go through, so nothing was locked. The coins are still in your wallet, less the gas. You can lock again.")
			w.save()
			return
		}
		// The vault number guessed before sending can be taken by someone else's
		// deposit in the same block; the Opened event says which one is ours.
		id := c.openedID(v.openTx, v.id)
		if id == nil && mined == 1 {
			v.openWhy = behind
			return
		}
		if id != nil && id.Cmp(v.id) != 0 {
			if c.sol == nil {
				v.log("Your vault is #%s", id)
			}
			v.id = id
		}
	}
	if !c.numbered(v.id) {
		v.openWhy = behind
		return
	}
	cv, err := c.readVaultID(v.id)
	if err == nil && cv.gone {
		v.closed = "finalized"
		return
	}
	if err != nil || !we.ours(cv) {
		v.openWhy = behind
		return
	}
	if cv.closed {
		v.closed = "finalized"
		return
	}
	if v.pq != nil {
		uk, ek, err := c.readKeys(v.id)
		if err != nil || !bytes.Equal(uk, v.pq.book.Key()) || !bytes.Equal(ek, v.pq.theirKey) {
			v.openWhy = behind
			return
		}
	}
	v.mined = true
	if !v.sure { // the number is certain now, and this file may be from before the vault was registered
		if err := w.ethSureOf(we, v, true); err != nil {
			v.openWhy = "Your deposit is in a block. Your wallet is asking the exchange about it: " + dot(strings.TrimPrefix(err.Error(), "The exchange said: "))
			return
		}
		if len(v.states) > 0 {
			v.openWhy = ""
			return
		}
	}
	if cv.exitStart != 0 {
		v.openWhy = ""
		return // on its way out, without a state: the deposit comes back after the window
	}
	var off EthStateOffer
	claim := c.signClaim(we.key, v.id, w.Account)
	if err := w.call("/v1/eth/open", EthOpenReq{w.Account, v.key(), we.id, claim}, &off); err != nil {
		if refused(err) && strings.Contains(err.Error(), alreadyOpen) {
			v.sure = false // it has states this file doesn't: they're asked for at the next look
		}
		v.openWhy = "Your deposit is in a block. The exchange hasn't registered the vault yet: " + dot(strings.TrimPrefix(err.Error(), "The exchange said: ")) + " Your wallet keeps asking."
		return
	}
	if v.wait != nil {
		if off == v.wait.Off {
			err = w.ethFinish(we, v)
		}
	} else {
		err = w.ethAgree(we, v, off, cv.amount, cv.amount, tradeNote{Kind: "open"})
	}
	if err != nil {
		v.openWhy = err.Error()
	}
}

// holds says whether the chain shows an open vault of ours under this number:
// the deposit is in a block, also when the node doesn't keep receipts that
// old. (The number is a guess until the receipt is read, so a closed vault
// could be an earlier one of ours.)
func (we *wEth) holds(v *wEthVault) bool {
	cv, err := we.cv(v).readVaultID(v.id)
	return err == nil && we.ours(cv) && !cv.closed
}

// ours: a vault on the chain is this wallet's, with this exchange. (With
// several exchanges another one of its vaults can have the number it guessed.)
func (we *wEth) ours(cv ethChainVault) bool {
	return strings.EqualFold(cv.user, we.addr) && (we.exchAddr == "" || strings.EqualFold(cv.exchange, we.exchAddr))
}

// evmMissed looks at the exit request and the closing transaction: one that
// failed didn't happen, so the wallet carries on from before it.
func (w *Wallet) evmMissed(we *wEth, v *wEthVault) {
	if v.exitTx == "" && v.closeTx == "" {
		return
	}
	c := we.cv(v)
	if c.receipt(v.closeTx) == 1 {
		v.closeSure = true
		return
	}
	cv, err := c.readVaultID(v.id)
	if err != nil {
		return
	}
	if v.exitTx != "" && cv.exitStart == 0 && !cv.closed && c.failed(v.exitTx) {
		v.exitTx = ""
		w.notify(we.id, "Your exit request didn't make it into a block, so the exit window hasn't started. Request the exit again.")
	}
	if v.closeTx == "" || !c.failed(v.closeTx) {
		return
	}
	v.closeTx = ""
	if cv.closed {
		v.closed = "finalized" // something else closed it in the same moment
		return
	}
	v.closed = ""
	w.notify(we.id, "Closing your vault failed, so it's still open and your coins are still in it. Look at the vault on the Trade page and try again.")
	w.save()
}

// lockedNow is what the newest split divides: the coins in the vault.
func (v *wEthVault) lockedNow() int64 {
	l := v.latest()
	return l.UserSats + l.ExchSats
}

func (w *Wallet) EthOrder(chain, side string, sats int64) error {
	return w.ethOrderAt(chain, side, sats, 0, anyFee, false)
}

// ethOrderAt is orderAt for an EVM chain.
func (w *Wallet) ethOrderAt(chain, side string, sats, worst, agreed int64, step bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	we, v, err := w.ethVault(chain)
	if err != nil {
		return err
	}
	if len(v.states) == 0 {
		return userErr("Not yet. %s", v.opening())
	}
	if v.exchFault != "" {
		return userErr("Not trading: %s", v.exchFault)
	}
	if err := w.finishFirst(we.id); err != nil {
		return err
	}
	rate, err := w.feeNow(we.id, false, agreed)
	if err != nil {
		return err
	}
	var off EthStateOffer
	if err := w.ask(&v.offered, "/v1/eth/order", EthOrderReq{v.key(), side, sats, we.id, rate}, &off); err != nil {
		return err
	}
	want := v.latest().UserSats - sats
	if side == "buy" {
		want = v.latest().UserSats + sats
	}
	if err := worsePrice(side, off.Price, worst, step); err != nil {
		w.dropNow(we.id)
		return err
	}
	err = w.ethAgree(we, v, off, want, v.lockedNow(), tradeNote{Kind: "now", Side: side, Price: off.Price, Sats: sats, Fee: feeOf(tradeCost(side == "buy", sats, off.Price), rate), Buy: step})
	if err != nil {
		w.dropNow(we.id) // (only an offer that wasn't signed)
	}
	return err
}

func (w *Wallet) EthCapacity(chain string, sats int64) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	we, v, err := w.ethVault(chain)
	if err != nil {
		return err
	}
	if v.settling {
		return errSettling
	}
	if v.capPending {
		return userErr("The exchange's last deposit is still waiting for a block. Once it's in, you can ask for more.")
	}
	if err := w.finishFirst(we.id); err != nil {
		return err
	}
	// Written down first: without an answer the wallet asks later whether the
	// exchange's deposit is on its way (ethCapacityAgree).
	v.capPending, v.capUnsure, v.capSats, v.capFor = true, true, sats, len(v.states)
	if err := w.saveNow(); err != nil {
		v.capPending, v.capUnsure = false, false
		return err
	}
	if err := w.call("/v1/eth/capacity", EthCapacityReq{v.key(), sats, we.id, w.capAsk(we, v, len(v.states), sats)}, nil); refused(err) {
		v.capPending, v.capUnsure = false, false
		return err
	} else if err != nil {
		return unfinishedErr{fmt.Sprintf("The exchange's answer didn't arrive, so it isn't clear yet whether it's adding the buying capacity. Your wallet finds out by itself and tells you. (%v)", err), err}
	}
	v.capUnsure = false
	v.log("The exchange is locking %s. %s", fmtCoin(sats, we.ticker), we.c.confirms())
	return nil
}

// capDigest is what a wallet signs when it asks for buying capacity: this much
// for this vault, together with its state number index and no other.
func capDigest(we *wEth, v *wEthVault, index int, sats int64) []byte {
	h := sha256.Sum256([]byte(fmt.Sprintf("castlekeep-capacity-v1\n%s\n%s\n%s\n%d\n%d", we.id, strings.ToLower(we.cv(v).contract), v.key(), index, sats)))
	return h[:]
}

func (w *Wallet) capAsk(we *wEth, v *wEthVault, index int, sats int64) []byte {
	sig, err := schnorr.Sign(w.acctKey, capDigest(we, v, index, sats))
	if err != nil {
		return nil
	}
	return sig.Serialize()
}

// didAsk: the exchange can show that this wallet asked for the buying capacity
// it added, which this copy of it doesn't remember. Without that, anyone who
// runs an exchange could put coins into a vault and take the fee for it.
func (w *Wallet) didAsk(we *wEth, v *wEthVault, off EthStateOffer) bool {
	b, _ := hex.DecodeString(off.Ask)
	sig, err := schnorr.ParseSignature(b)
	return err == nil && sig.Verify(capDigest(we, v, off.Nonce, v.capSats), w.acctKey.PubKey())
}

// ethCapacityAgree: after the exchange's deposit confirms, agree the new
// split (its ETH added, 0.2% fee from our share), checked against the chain.
func (w *Wallet) ethCapacityAgree(we *wEth, v *wEthVault) {
	if !v.capPending || len(v.states) == 0 || v.wait != nil || v.exchFault != "" || v.closed != "" {
		return
	}
	var off EthStateOffer
	err := w.call("/v1/eth/capacity/offer", EthOpenReq{Account: w.Account, VaultID: v.key(), Chain: we.id}, &off)
	says := func(what string) bool { return refused(err) && strings.Contains(err.Error(), what) }
	unsure := v.capUnsure && (err == nil || says(capacityFailed) || says(noCapacity) || says(capacityWaits))
	if unsure {
		v.capUnsure = false // (any other no, such as "offline", doesn't tell)
	}
	switch {
	case says(capacityFailed):
		v.capPending = false
		w.notify(we.id, "The exchange's deposit of buying capacity failed, so nothing was added and there's no fee. You can ask again.")
		return
	case says(noCapacity):
		v.capPending = false
		if unsure {
			w.notify(we.id, "The buying capacity you asked for isn't being added: the request never reached the exchange. Ask again if you still want it.")
		}
		return
	case unsure:
		w.addHist(hEntry{Kind: "capacity", Chain: we.id, Sats: v.capSats})
		w.notify(we.id, fmt.Sprintf("The exchange is locking %s of buying capacity after all. It's yours to use once a block has confirmed it.", fmtCoin(v.capSats, we.ticker)))
	}
	if err != nil {
		return
	}
	cv, err := we.cv(v).readVaultID(v.id)
	l := v.latest()
	if err != nil || cv.amount != l.UserSats+l.ExchSats+v.capSats {
		return
	}
	if fee := addFee(we.id, v.capSats); fee > 0 && v.capFor != off.Nonce && !w.didAsk(we, v, off) {
		v.capPending = false
		v.exchFault = fmt.Sprintf("the exchange added %s you never asked for and wants a fee of %s", fmtCoin(v.capSats, we.ticker), fmtCoin(fee, we.ticker))
		v.log("Problem: %s. Your wallet didn't agree. Request an exit.", v.exchFault)
		w.notify(we.id, fmt.Sprintf("Your wallet refused a fee: %s. Request an exit to take your share out.", v.exchFault))
		w.save()
		return
	}
	w.ethAgree(we, v, off, l.UserSats-addFee(we.id, v.capSats), cv.amount, tradeNote{Kind: "capacity"}) // (then capPending is off: tradeDone)
}

// EthSettle signs the settle message for the latest state, gets the
// exchange's, checks it, and sends settle().
func (w *Wallet) EthSettle(chain string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	we, v, err := w.ethVault(chain)
	if err != nil {
		return err
	}
	if len(v.states) == 0 {
		return userErr("Not yet. %s", v.opening())
	}
	if err := w.finishFirst(we.id); err != nil {
		return err
	}
	// The exchange signs first. It used to get our signature with the request:
	// it could have said no, kept it, and closed the vault with it at this
	// split later, after we had bought more.
	l := v.latest()
	var sr EthSettleResp
	if err := w.call("/v1/eth/settle", EthSettleReq{VaultID: v.key(), Chain: we.id}, &sr); err != nil {
		if refused(err) && strings.Contains(err.Error(), "Your settle signature doesn't check out") {
			return userErr("This exchange is older and wants your signature before it gives its own, which isn't safe for you. Ask whoever runs it to update it, or request an exit instead.")
		}
		return err
	}
	if !we.exchSigOK(v, "castlekeep-settle", l.Index, l.UserSats, sr.ExchSig) {
		return userErr("The exchange's settle signature doesn't check out.")
	}
	v.settling = true // both signatures exist from here on: this must stay the last split
	us, err := w.ethSign(we, v, "castlekeep-settle", l.Index, l.UserSats)
	if err != nil {
		return err
	}
	data := we.cv(v).settleCall(v.id, int64(l.Index), l.UserSats, us, sr.ExchSig)
	if v.pq != nil {
		data = pqSettleCall(v.id, int64(l.Index), l.UserSats, us, sr.ExchSig)
	}
	before, reopen := w.closeSaved(v, "settled")
	if _, err := we.cv(v).send(we.addr, nil, data, &TxInfo{Label: "Settle", before: before}, "sent", "refused"); err != nil {
		reopen()
		return userErr("The %s refused the settlement: %s", contractWord(we.id), revertReason(err))
	}
	return nil
}

func (w *Wallet) EthExit(chain string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	we, v, err := w.ethVault(chain)
	if err != nil {
		return err
	}
	if len(v.states) == 0 && w.many.Load() && !we.holds(v) {
		return userErr("Not yet. %s", v.opening()) // its number isn't certain before the deposit is in a block
	}
	data := we.cv(v).exitCall(we.addr, v.id)
	if v.pq != nil {
		if len(v.states) == 0 && v.openTx == "" {
			return userErr("Your deposit hasn't been found on the chain yet.")
		}
		data = we.pqExit(v) // signed with the book's last page
	}
	was := v.exitTx
	before := func(hash string) error { v.exitTx = hash; return w.saveNow() }
	if _, err := we.cv(v).send(we.addr, nil, data, &TxInfo{Label: "Exit request", before: before}, "sent", "refused"); err != nil {
		v.exitTx = was
		w.save()
		return userErr("The %s refused the exit request: %s", contractWord(we.id), revertReason(err))
	}
	return nil
}

func (w *Wallet) EthClaim(chain string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	we, v, err := w.ethVault(chain)
	if err != nil {
		return err
	}
	before, reopen := w.closeSaved(v, "finalized")
	if _, err := we.cv(v).send(we.addr, nil, we.cv(v).finalizeCall(v.id), &TxInfo{Label: "Pay out", before: before}, "sent", "refused"); err != nil {
		reopen()
		return userErr("The %s refused the payout: %s", contractWord(we.id), revertReason(err))
	}
	return nil
}

// ethTick is the wallet's Ethereum upkeep and watchtower.
func (w *Wallet) ethTick() {
	for _, we := range w.evm {
		w.evmTick(we)
	}
}

func (w *Wallet) evmTick(we *wEth) {
	w.evmSetup(we)
	if w.main == nil && !isUSD(we.id) { // the address is the same at every exchange, and for dollars
		we.c.sendAgain()
	}
	if w.main == nil && we.c.sol != nil {
		we.c.solTidy(we.addr) // chain_sol_engine.go
	}
	w.ethFind(we) // wallet_catchup.go
	if we.vault == nil {
		return
	}
	v := we.vault
	w.evmMissed(we, v)
	w.ethSureOf(we, v, false)
	w.ethRegister(we, v)
	w.ethCapacityAgree(we, v)
	if v.closed != "" {
		w.ethClosedUnfinished(we, v)
	}
	if len(v.states) == 0 || v.closeSure {
		return
	}
	// (Also while what closes it waits for a block: the exchange could use that
	// time for an exit with an old state.)
	c := we.cv(v)
	cv, err := c.readVaultID(v.id)
	if err != nil {
		return
	}
	w.ethVaultNews(we, v, cv) // wallet_lookout.go
	if cv.closed {
		if v.closeSure = true; v.closed == "" {
			v.closed = "finalized"
		}
		return
	}
	if cv.exitStart == 0 {
		v.moreCoins(cv.amount)
	}
	if !w.WT || cv.exitStart == 0 || we.c.chainTime() >= cv.exitStart+cv.exitDelay {
		return
	}
	l := v.latest()
	if v.userPend != "" && c.failed(v.userPend) {
		v.userLast, v.userPend = -1, "" // it didn't happen: submit again
	}
	busy := v.userPend != "" && c.receipt(v.userPend) == 0
	if busy || !cv.needs(l.Index, l.UserSats, v.least()) || v.userLast == l.Index {
		return
	}
	hash, err := c.send(we.addr, nil, c.submitFor(v.pq != nil, v.id, l),
		&TxInfo{Label: "Your watchtower submits"}, "submitted", "refused")
	if err == nil {
		v.userLast, v.userPend = l.Index, hash
		v.log("Your watchtower submitted your latest state #%d", l.Index)
	}
}

// needs: during an exit the user's side should send in the newest state (its
// number, and what the user gets in it) now. least is the least any state so
// far gives the user: with an older one that pays less, the exchange could wait
// and send it in at the last moment, too late to be answered.
func (cv ethChainVault) needs(index int, user, least int64) bool {
	if cv.hasBest {
		return cv.bestNonce < int64(index)
	}
	return user > cv.userDep || index > 0 && least < user
}

// least is leastFor this vault. The exchange may have told us what an older
// state says (ethTakeOver), and then it could be anything.
func (v *wEthVault) least() int64 {
	if v.unproven {
		return 0
	}
	return leastFor(v.states)
}

func leastFor(states []*ethState) int64 {
	least := states[0].UserSats
	for _, s := range states {
		least = min(least, s.UserSats)
	}
	return least
}

// EthVault is a summary for tests.
func (w *Wallet) EthVault(chain string) (userSats, exchSats int64, states int, closed string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	we := w.evm[evmID(chain)]
	if we == nil || we.vault == nil || len(we.vault.states) == 0 {
		return
	}
	v := we.vault
	l := v.latest()
	return l.UserSats, l.ExchSats, len(v.states), v.closed
}

// EthBalance is the wallet's ETH balance on the node.
func (w *Wallet) EthBalance(chain string) int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	we := w.evm[evmID(chain)]
	if we == nil {
		return 0
	}
	return we.c.coins(we.addr)
}

// EthAddress is the wallet's address on an EVM chain (where to send it coins).
func (w *Wallet) EthAddress(chain string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if we := w.evm[evmID(chain)]; we != nil {
		return we.addr
	}
	return ""
}
