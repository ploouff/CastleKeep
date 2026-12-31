package exchange

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"math/big"
	"strings"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
)

type XEth struct {
	ID string
	XCoin
	Vaults map[string]*XEthVault
	C      *nodes.EthEngine // RPC and contract helpers only
	key    *btcec.PrivateKey
	Addr   string
	delay  int64

	Q         *nodes.EthEngine           // the quantum-resistant contract (wallet/eth_quantum.go)
	PQPending map[string][]*rules.PQBook // by account: books made for vaults not opened yet
	Owners    map[string]string          // whose the vaults in the contracts are, as far as looked (scanOwners)
	OwnersAt  map[string]int64           // the next vault number to look at, by contract
	Scanned   time.Time                  // when it last looked
	goBack    bool                       // just loaded: look at the last few again (OwnersBack)

	// public test networks (nodes/evm_public.go)
	Announce  func(nodes.EVMContracts) error // tells the chains program where the contracts are
	Lookup    func() nodes.EVMContracts      // asks it: another exchange may have put them there already
	announced nodes.EVMContracts             // what it last told it
	deployTx  string
	lastTry   time.Time
	SetupNote string
	Stocked   bool // dollars: it has some, and the contract may take them (usdStock)
	wanted    bool // dollars: a wallet asked about them

	// the round of looking at the vaults (nodes/look_ahead.go)
	looked int64                          // the block at which every vault was last looked at
	ahead  map[string]nodes.EthChainVault // what the contract said just now, for the vaults whose turn it was
	turn   nodes.Turns
}

type XEthVault struct {
	ID *big.Int
	VaultBase
	PQ       *rules.PQSide // nil: a vault on CastleVault
	User     string
	States   []*rules.EthState
	Pend     *xEthPend
	FundTx   string
	fundAmt  int64
	FundAsk  []byte // the wallet's signature on that request, to show it to a copy that doesn't remember
	ExchLast int
	ExchPend string
	Closed   bool
	seen     bool // a tick has looked at it

	// its record in the file (exchange/save.go)
	rec  *xEthVaultRec
	mark ethVaultMark
}

type xEthPend struct {
	Deal
	st *rules.EthState // nil while the exchange's deposit is on its way ("fund")
}

func (v *XEthVault) Latest() *rules.EthState { return v.States[len(v.States)-1] }

// AttachEth connects the exchange to the Ethereum node and contract.
func (x *Exchange) AttachEth(ep nodes.EthEndpoint, price int64) string {
	return x.AttachEVM("eth", ep, price)
}

// AttachEVM connects the exchange to one EVM chain's node and contract.
func (x *Exchange) AttachEVM(chain string, ep nodes.EthEndpoint, price int64) string {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	k, _ := btcec.NewPrivateKey()
	ticker := "ETH"
	if c, ok := nodes.EVMByID(chain); ok {
		ticker = c.Ticker
	}
	if x.EVM == nil {
		x.EVM = map[string]*XEth{}
	}
	c := nodes.LightFor(chain, ep)
	xe := &XEth{ID: chain, XCoin: XCoin{Ticker: ticker, Price: price, Mode: "honest"}, C: c, key: k, Addr: c.AddrOf(k), delay: ep.ExitDelay,
		Vaults: map[string]*XEthVault{}}
	xe.C.Signer = func(a string) *btcec.PrivateKey {
		if strings.EqualFold(a, xe.Addr) {
			return xe.key
		}
		return nil
	}
	xe.C.Sender = xe.Addr
	nodes.WithOlder(xe.C, ep.OldContract, nodes.CastleVaultOldBin) // nodes/evm_versions.go
	xe.Q = nodes.PQLight(xe.C)
	x.EVM[chain] = xe
	x.attachUSD(xe, ep) // nodes/evm_dollars.go
	return xe.Addr
}

// evmc returns the exchange's side of an EVM chain (x.mu held).
func (x *Exchange) evmc(chain string) (*XEth, error) {
	xe := x.EVM[nodes.EVMID(chain)]
	if xe == nil {
		return nil, noCoin(nodes.EVMID(chain))
	}
	return xe, nil
}

func (x *Exchange) ethVault(chain, id string) (*XEth, *XEthVault, error) {
	xe, err := x.evmc(chain)
	if err != nil {
		return nil, nil, err
	}
	v, ok := xe.Vaults[id]
	if !ok {
		return nil, nil, basics.UserErr("Unknown vault.")
	}
	v.touched = true
	return xe, v, nil
}

func (x *Exchange) EthInfo(r talk.EthChainReq) (talk.EthInfoResp, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	xe, err := x.evmc(r.Chain)
	if err != nil {
		return talk.EthInfoResp{}, err
	}
	return talk.EthInfoResp{ExchAddr: xe.Addr, ExitDelay: xe.delay, PQ: xe.Q.Contract, Contract: xe.C.Contract}, nil
}

// EthOpen: the user has already locked ETH with open(); the deposit is safe
// without the exchange (finalize refunds it). The exchange checks the vault
// on the chain and proposes state #0.
func (x *Exchange) EthOpen(r talk.EthOpenReq) (talk.EthStateOffer, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	xe, err := x.evmc(r.Chain)
	if err != nil {
		return talk.EthStateOffer{}, err
	}
	if xe.Mode == "offline" {
		return talk.EthStateOffer{}, basics.UserErr("The exchange is offline.")
	}
	known := xe.Vaults[r.VaultID]
	if known != nil {
		if known.Account != r.Account || len(known.States) > 0 || known.Closed {
			return talk.EthStateOffer{}, basics.UserErr(talk.AlreadyOpen)
		}
		if known.Pend != nil {
			return known.Pend.offer(r.VaultID), nil // the wallet didn't get the answer
		}
		// Registered, but the offer is gone (older versions didn't save it):
		// it's made again below.
	}
	pq, id, ok := rules.ParseEthVault(xe.ID, r.VaultID)
	if !ok {
		return talk.EthStateOffer{}, basics.UserErr("Bad vault number.")
	}
	if known == nil {
		if err := x.evmRoom(xe, r.Account); err != nil {
			return talk.EthStateOffer{}, err
		}
	}
	c := xe.C
	if pq {
		if c = xe.Q; c.Contract == "" {
			return talk.EthStateOffer{}, basics.UserErr("The exchange has no quantum-resistant contract on %s yet.", nodes.EVMName(xe.ID))
		}
	}
	c = c.At(id)
	if !c.Numbered(id) {
		return talk.EthStateOffer{}, basics.UserErr("Bad vault number.")
	}
	cv, err := c.ReadVaultID(id)
	if err != nil || cv.Amount < 0 || cv.Amount == 0 && !(c.Dollars && cv.There()) { // (a dollar vault can start empty)
		return talk.EthStateOffer{}, basics.UserErr("That vault isn't on the chain yet.")
	}
	if !rules.OurKind(cv, xe.Addr, xe.delay) {
		return talk.EthStateOffer{}, basics.UserErr("That vault isn't set up with this exchange's address and exit delay.")
	}
	// The vault's owner must sign for this account, so nobody else can register
	// the vault's number first (required on a shared exchange).
	if x.IsShared || len(r.Claim) > 0 {
		if !rules.ClaimedBy(c, cv.User, id, r.Account, r.Claim) {
			return talk.EthStateOffer{}, basics.UserErr("That vault isn't yours: its owner's signature for your account is missing.")
		}
	}
	st := &rules.EthState{Index: 0, Label: "Opening balance", UserSats: cv.Amount}
	if known != nil {
		known.Pend = &xEthPend{Deal: Deal{Kind: "open"}, st: st}
		return known.Pend.offer(r.VaultID), x.SaveNow()
	}
	v := &XEthVault{ID: id, VaultBase: VaultBase{Account: r.Account, Chain: xe.ID}, User: cv.User, ExchLast: -1}
	if pq {
		// The vault must record one of this exchange's own books, made for
		// this account; the user's book key is the one the contract checks.
		uk, ek, err := c.ReadKeys(id)
		if err != nil {
			return talk.EthStateOffer{}, err
		}
		b := xe.pqTake(r.Account, ek)
		if b == nil {
			return talk.EthStateOffer{}, basics.UserErr("That vault doesn't use a book of one-time keys this exchange made for your account.")
		}
		v.PQ = &rules.PQSide{Book: b, TheirKey: uk, TheirMax: -1}
		v.log("Quantum-resistant vault: both sides sign with one-time hash-based keys")
	}
	v.Pend = &xEthPend{Deal: Deal{Kind: "open"}, st: st}
	xe.Vaults[r.VaultID] = v
	return v.Pend.offer(r.VaultID), x.SaveNow()
}

func (v *XEthVault) vid() string { return rules.EthVaultKey(v.PQ != nil, v.ID) }
func (v *XEthVault) begun() bool { return len(v.States) > 0 }
func (v *XEthVault) over() bool  { return v.Closed }
func (v *XEthVault) open() bool  { return len(v.States) > 0 && !v.Closed }
func (v *XEthVault) idle() bool  { return v.Pend == nil }

func (v *XEthVault) now() rules.Split {
	if len(v.States) == 0 {
		return rules.Split{Index: -1}
	}
	return v.Latest().Split()
}

func (v *XEthVault) pending() (*Deal, rules.Split) {
	if v.Pend == nil || v.Pend.st == nil {
		return nil, rules.Split{}
	}
	return &v.Pend.Deal, v.Pend.st.Split()
}

func (v *XEthVault) room() error {
	if v.PQ != nil && (v.PQ.Book.Left() <= 2 || v.PQ.TheirMax >= rules.PQExitPage-2) {
		return basics.UserErr("This vault's one-time keys are nearly all used. Settle it and open a new one.")
	}
	return nil
}

func (v *XEthVault) propose(_ *Exchange, next rules.Split, _ []byte, label string, d Deal) (talk.SwapOfferLeg, func(bool), error) {
	st := &rules.EthState{Index: next.Index, Label: label, UserSats: next.User, ExchSats: next.Exch}
	return talk.SwapOfferLeg{Eth: &talk.EthStateOffer{VaultID: v.vid(), Nonce: st.Index, Label: label, UserSats: next.User, ExchSats: next.Exch, Price: 0, Ask: ""}}, func(on bool) {
		if v.Pend = nil; on {
			v.Pend = &xEthPend{Deal: d, st: st}
		}
	}, nil
}

func (v *XEthVault) answered(index int, sig, _ []byte) bool {
	return len(v.States) > 0 && index == len(v.States)-1 && len(sig) > 0 && bytes.Equal(sig, v.Latest().UserSig)
}

func (v *XEthVault) stillThere(x *Exchange) error {
	cv, err := x.EVM[v.Chain].Cv(v).ReadVaultID(v.ID)
	if err == nil && (v.Closed || cv.Closed || cv.ExitStart != 0) {
		return basics.UserErr("An exit started before the trade was finished, so the trade didn't happen.")
	}
	return err
}

func (v *XEthVault) take(x *Exchange, sig, _ []byte) (err error) {
	xe, st := x.EVM[v.Chain], v.Pend.st
	// (Kept with the offer: if the next step fails, the wallet sends the same
	// signature again, and a one-time key is only accepted once.)
	if !bytes.Equal(st.UserSig, sig) {
		if !xe.signs(v).Signed(nodes.ForState, st.Split(), sig) {
			return basics.UserErr("Your signature on the new state doesn't check out.")
		}
		st.UserSig = sig
	}
	st.ExchSig, err = x.ethSign(xe, v, nodes.ForState, st.Split())
	return err
}

func (v *XEthVault) advance() string {
	st := v.Pend.st
	v.States, v.Pend = append(v.States, st), nil
	return st.Label
}

func (v *XEthVault) forget([]byte) { v.Pend = nil } // (the exchange hadn't signed it)

func (v *XEthVault) there(x *Exchange) error {
	if v.Pend != nil && v.Pend.Kind == "fund" {
		return basics.UserErr("The exchange's deposit is waiting for a block.")
	}
	if v.Pend != nil && v.Pend.Kind == "capacity" {
		return basics.UserErr("The buying capacity the exchange added is waiting for your wallet's signature. It signs by itself in a moment.")
	}
	cv, err := x.EVM[v.Chain].Cv(v).ReadVaultID(v.ID)
	if err != nil {
		return err
	}
	if cv.ExitStart != 0 || cv.Closed {
		return basics.UserErr("Trading is frozen while an exit is in progress.")
	}
	if l := v.Latest(); !strings.EqualFold(cv.User, v.User) || cv.Amount < l.UserSats+l.ExchSats {
		// A network can replace its newest blocks, and then what was in them
		// waits again (or, for a vault, comes back under another number).
		return basics.UserErr("The coins of this vault aren't on the chain right now: the block they were in was replaced by another. Trading goes on once they're in a block again.")
	}
	return nil
}

// EthCapacity: the exchange locks its own ETH with fund(). The new state is
// proposed once that deposit has confirmed (ethCapacityOffer). Until then,
// if an exit happened, the exchange would just get its deposit back.
func (x *Exchange) EthCapacity(r talk.EthCapacityReq) (talk.Empty, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	xe, v, err := x.ethVault(r.Chain, r.VaultID)
	if err != nil {
		return talk.Empty{}, err
	}
	if basics.IsUSD(xe.ID) && !xe.Stocked {
		return talk.Empty{}, basics.UserErr("The exchange is getting its test dollars ready. That takes a block or two.")
	}
	if _, err := x.mayAdd(v, r.Sats); err != nil {
		return talk.Empty{}, err
	}
	value, data := xe.Cv(v).FundCall(xe.Addr, v.ID, r.Sats)
	info := &talk.TxInfo{Label: "Exchange locks buying capacity"}
	ask := r.Ask
	if len(ask) != schnorr.SignatureSize {
		ask = nil // (an older wallet)
	}
	tx, amt, asked, pend := v.FundTx, v.fundAmt, v.FundAsk, v.Pend
	info.Before = func(hash string) error {
		v.FundTx, v.fundAmt, v.FundAsk, v.Pend = hash, r.Sats, ask, &xEthPend{Deal: Deal{Kind: "fund"}}
		return x.SaveNow()
	}
	if _, err := xe.Cv(v).Send(xe.Addr, value, data, info, "fund sent", "fund refused"); err != nil {
		v.FundTx, v.fundAmt, v.FundAsk, v.Pend = tx, amt, asked, pend
		x.Save()
		return talk.Empty{}, basics.UserErr("The %s refused the exchange's deposit: %s", nodes.ContractWord(xe.ID), nodes.RevertReason(err))
	}
	v.log("Sent %s of buying capacity", basics.FmtCoin(r.Sats, xe.Ticker))
	x.Save()
	return talk.Empty{}, nil
}

func (x *Exchange) ethCapacityOffer(r talk.EthOpenReq) (talk.EthStateOffer, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	xe, v, err := x.ethVault(r.Chain, r.VaultID)
	if err != nil {
		return talk.EthStateOffer{}, err
	}
	if v.Pend == nil || v.Pend.Kind != "fund" && v.Pend.Kind != "capacity" {
		return talk.EthStateOffer{}, basics.UserErr(talk.NoCapacity)
	}
	c := xe.Cv(v)
	if c.Failed(v.FundTx) {
		v.Pend = nil
		return talk.EthStateOffer{}, basics.UserErr(talk.CapacityFailed)
	}
	if v.Pend.Kind == "capacity" {
		off := v.Pend.offer(r.VaultID) // the wallet didn't get the answer
		off.Ask = hex.EncodeToString(v.FundAsk)
		return off, nil
	}
	if c.Receipt(v.FundTx) != 1 { // (it can have failed since the question above)
		return talk.EthStateOffer{}, basics.UserErr(talk.CapacityWaits)
	}
	l := v.Latest()
	fee := rules.AddFee(xe.ID, v.fundAmt)
	label := fmt.Sprintf("Exchange locked %s (fee %s)", basics.FmtCoin(v.fundAmt, xe.Ticker), basics.FmtCoin(fee, xe.Ticker))
	if fee == 0 {
		label = "Exchange locked " + basics.FmtCoin(v.fundAmt, xe.Ticker)
	}
	next := l.Split().Grown(v.fundAmt, fee)
	st := &rules.EthState{Index: next.Index, Label: label, UserSats: next.User, ExchSats: next.Exch}
	v.Pend = &xEthPend{Deal: Deal{Kind: "capacity"}, st: st}
	return talk.EthStateOffer{VaultID: r.VaultID, Nonce: st.Index, Label: label, UserSats: st.UserSats, ExchSats: st.ExchSats, Price: 0, Ask: hex.EncodeToString(v.FundAsk)}, nil
}

func (x *Exchange) ethSettle(r talk.EthSettleReq) (talk.EthSettleResp, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	xe, v, err := x.ethVault(r.Chain, r.VaultID)
	if err != nil {
		return talk.EthSettleResp{}, err
	}
	if err := x.maySettle(v); err != nil {
		return talk.EthSettleResp{}, err
	}
	l := v.Latest()
	if len(r.UserSig) > 0 && !xe.signs(v).Signed(nodes.ForSettle, l.Split(), r.UserSig) {
		return talk.EthSettleResp{}, basics.UserErr("Your settle signature doesn't check out (it must be for the latest state).")
	}
	sig, err := x.ethSign(xe, v, nodes.ForSettle, l.Split())
	if err != nil {
		return talk.EthSettleResp{}, err
	}
	v.Settling = true
	x.endOrders()
	return talk.EthSettleResp{ExchSig: sig}, nil
}

// ethTick is the exchange's Ethereum watchtower: during an exit it submits
// its latest state (or, when malicious, the one that pays it most).
var ownersEvery = time.Minute // how often the exchange looks for vaults that nobody registered

func (x *Exchange) ethTick() {
	for _, xe := range x.EVM {
		x.evmTick(xe)
	}
}

func (x *Exchange) evmTick(xe *XEth) {
	if basics.IsUSD(xe.ID) {
		x.usdStock(xe)
	} else {
		x.evmSetup(xe)
		x.unsentEVM(xe) // (before sendAgain, which clears out what's done)
		xe.C.SendAgain()
	}
	if xe.C.Sol == nil && xe.C.Contract != "" && time.Since(xe.Scanned) > ownersEvery {
		xe.scanOwners()
	}
	now := int64(-1)
	for key, v := range xe.Vaults {
		if v.Closed || len(v.States) == 0 {
			continue
		}
		c := xe.Cv(v)
		cv, ok := xe.ahead[key]
		if !ok {
			continue // another one's turn, or the node didn't answer
		}
		v.seen = true
		if cv.Closed {
			v.Closed, v.Pend = true, nil
			v.log("Vault closed on the chain")
			continue
		}
		v.Exiting = cv.ExitStart != 0
		if cv.ExitStart == 0 || xe.Mode == "offline" {
			continue
		}
		if now < 0 {
			now = xe.C.ChainTime()
		}
		if now >= cv.ExitStart+cv.ExitDelay {
			continue
		}
		pick := v.Latest()
		if xe.Mode == "malicious" {
			for _, s := range v.States {
				if s.ExchSats > pick.ExchSats {
					pick = s
				}
			}
		}
		if v.ExchPend != "" && c.Failed(v.ExchPend) {
			v.ExchLast, v.ExchPend = -1, "" // it didn't happen: submit again
		}
		busy := v.ExchPend != "" && c.Receipt(v.ExchPend) == 0
		if busy || v.ExchLast == pick.Index || (cv.HasBest && int64(pick.Index) <= cv.BestNonce) {
			continue
		}
		hash, err := c.Send(xe.Addr, nil, pick.SubmitCall(c, v.ID, v.PQ != nil),
			&talk.TxInfo{Label: "Exchange submits a state"}, "submitted", "refused")
		if err == nil {
			v.ExchLast, v.ExchPend = pick.Index, hash
			v.log("Submitted state #%d during the exit window", pick.Index)
		}
	}
}
