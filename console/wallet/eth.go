package wallet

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
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/btcec/v2"
)

// ------------------------------------------------------------------ wallet side

// WEth is an EVM coin at one exchange: the vault there, and the wallet's account.
type WEth struct {
	*evmPurse
	exchAddr string
	Vault    *WEthVault
	books    int64 // the last quantum-resistant vault's number (bookNumber, wallet/catchup.go)
	Seek           // the file may be from before a vault was opened (wallet/catchup.go)
}

// evmPurse is the wallet's own account on one EVM chain, the same one at
// every exchange (wallet/exchanges.go).
type evmPurse struct {
	id, ticker string
	C          *nodes.EthEngine
	Key        *btcec.PrivateKey
	Addr       string
	Delay      int64

	Q *nodes.EthEngine // the quantum-resistant contract (wallet/eth_quantum.go)

	// public test networks (nodes/evm_public.go)
	Lookup    func() nodes.EVMContracts // asks the chains program for the contract addresses
	Checked   bool                      // the contract's code is this version's CastleVault
	QChecked  bool                      // and the quantum-resistant one's is CastleVaultPQ
	lastLook  time.Time
	SetupNote string
}

// closing: the last vault's payout isn't in a block yet. (A public node may
// not keep old receipts: the vault says it too.)
func (we *WEth) closing(v *WEthVault) bool {
	if v == nil || v.Closed == "" || v.CloseTx == "" || we.Cv(v).Receipt(v.CloseTx) == 1 {
		return false
	}
	cv, err := we.Cv(v).ReadVaultID(v.ID)
	return err != nil || !cv.Closed
}

type WEthVault struct {
	heldBase
	ID             *big.Int
	PQ             *rules.PQSide // nil: a vault on CastleVault
	States         []*rules.EthState
	OpenTx, ExitTx string
	CloseTx        string
	CapPending     bool
	CapSats        int64
	CapFor         int // the state it was asked for with; -1: only the exchange says that it was
	UserLast       int
	UserPend       string

	// unfinished steps (wallet/finish.go)
	mined     bool     // the deposit is in a block (until state #0 is agreed)
	OpenWhy   string   // why state #0 isn't agreed yet, for the page
	Wait      *EthWait // a state signed and sent, but not answered; saved
	CapUnsure bool     // no answer yet on whether the exchange is adding buying capacity; saved
	unproven  bool     // some of its older states came from the exchange, unchecked (least); saved
}

// errSettling: the settlement both sides signed pays the split of that moment,
// and whoever has seen it can still send it. A newer split could be undone.
var errSettling = basics.UserErr("You started settling this vault, so it can't trade any more. Press Settle again, or request an exit.")

func (v *WEthVault) Latest() *rules.EthState { return v.States[len(v.States)-1] }

// AttachEth gives the wallet its own Ethereum key on the node.
func (w *Wallet) AttachEth(ep nodes.EthEndpoint) string { return w.AttachEVM("eth", ep) }

// AttachEVM gives the wallet its own key on one EVM chain.
func (w *Wallet) AttachEVM(chain string, ep nodes.EthEndpoint) string {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	k, _ := btcec.NewPrivateKey()
	ticker := "ETH"
	if c, ok := nodes.EVMByID(chain); ok {
		ticker = c.Ticker
	}
	if w.EVM == nil {
		w.EVM = map[string]*WEth{}
	}
	c := nodes.LightFor(chain, ep)
	we := &WEth{evmPurse: &evmPurse{id: chain, ticker: ticker, C: c, Key: k, Addr: c.AddrOf(k), Delay: ep.ExitDelay}}
	we.C.Signer = func(a string) *btcec.PrivateKey {
		if strings.EqualFold(a, we.Addr) {
			return we.Key
		}
		return nil
	}
	we.C.Sender = we.Addr
	nodes.WithOlder(we.C, ep.OldContract, nodes.CastleVaultOldBin) // nodes/evm_versions.go
	we.Q = nodes.PQLight(we.C)
	w.EVM[chain] = we
	w.attachUSD(we, ep) // nodes/evm_dollars.go
	return we.Addr
}

// evmw returns the wallet's side of an EVM chain (w.mu held).
func (w *Wallet) evmw(chain string) (*WEth, error) {
	we := w.EVM[nodes.EVMID(chain)]
	if we == nil {
		name := nodes.EVMID(chain)
		if c, ok := nodes.EVMByID(name); ok {
			name = c.Name
		}
		return nil, basics.UserErr("This wallet has no %s.", name)
	}
	return we, nil
}

func (w *Wallet) ethVault(chain string) (*WEth, *WEthVault, error) {
	we, err := w.evmw(chain)
	if err != nil {
		return nil, nil, err
	}
	if we.Vault == nil || we.Vault.Closed != "" {
		return nil, nil, basics.UserErr("Open a vault first.")
	}
	return we, we.Vault, nil
}

// EthOpen locks ETH with the contract's open(). This is safe to do before
// the exchange signs anything: if nobody ever submits a state, finalize pays
// the deposit back after the exit window. With pq it opens a quantum-resistant
// vault on CastleVaultPQ (wallet/eth_quantum.go).
func (w *Wallet) EthOpen(chain string, sats int64, pq bool) error {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	we, err := w.evmw(chain)
	if err != nil {
		return err
	}
	if we.Vault != nil && we.Vault.Closed == "" {
		return basics.UserErr("You already have an open vault.")
	}
	if we.closing(we.Vault) {
		return basics.UserErr("Your last vault is still closing: its payout needs a block first.")
	}
	if we.C.Public && !we.Checked {
		we.lastLook = time.Time{}
		w.evmSetup(we)
		if !we.Checked {
			return basics.UserErr("Not ready to lock yet: %s", we.SetupNote)
		}
	}
	var info talk.EthInfoResp
	if err := w.Call("/v1/eth/info", talk.EthChainReq{Chain: we.id}, &info); err != nil {
		return err
	}
	if info.ExitDelay != we.Delay {
		return basics.UserErr("The exchange asked for a different exit window (%d seconds). Refusing.", info.ExitDelay)
	}
	if !we.C.AddrOK(info.ExchAddr) {
		return basics.UserErr("The exchange's address on %s doesn't look right. Refusing.", nodes.EVMName(we.id))
	}
	we.exchAddr = info.ExchAddr
	if err := w.EthFind(we); err != nil { // the file may be from before one was opened
		return err
	}
	if we.Vault != nil && we.Vault.Closed == "" {
		return basics.UserErr("You already have an open vault: your wallet has just found it again at the exchange.")
	}
	if err := w.roomToLeave(we, sats, pq); err != nil {
		return err
	}
	if pq {
		return w.pqOpen(we, sats, info)
	}
	if info.Contract != "" && !strings.EqualFold(info.Contract, we.C.Contract) {
		return basics.UserErr("The exchange uses a different contract (%s) than the chains program reports (%s). Refusing.", info.Contract, we.C.Contract)
	}
	id, value, data, err := we.C.OpenVault(we.Key, info.ExchAddr, we.Delay, sats)
	if errors.Is(err, basics.ErrUser) {
		return err
	}
	if err != nil {
		return basics.UserErr("Couldn't read the %s.", nodes.ContractWord(we.id))
	}
	before := we.Vault
	v := &WEthVault{heldBase: heldBase{Looks: Looks{Sure: true}}, ID: id, UserLast: -1}
	_, err = we.C.Send(we.Addr, value, data,
		&talk.TxInfo{Label: "Lock " + we.ticker, Before: w.openSaved(we, v)}, "sent", "refused")
	if err != nil {
		we.Vault = before
		w.Keep()
		if errors.Is(err, basics.ErrUser) {
			return err // it wasn't sent
		}
		return basics.UserErr("The %s refused the deposit: %s", nodes.ContractWord(we.id), nodes.RevertReason(err))
	}
	if sats > 0 {
		we.Vault.log("Locked %s into vault #%s. %s", basics.FmtCoin(sats, we.ticker), nodes.VaultName(id), we.C.Confirms())
	} else {
		we.Vault.log("Opened vault #%s. %s", nodes.VaultName(id), we.C.Confirms())
	}
	w.Keep()
	return nil
}

// openSaved puts a new vault in the wallet's file before its deposit is sent:
// nothing else would find the coins again.
func (w *Wallet) openSaved(we *WEth, v *WEthVault) func(string) error {
	return func(hash string) error {
		v.OpenTx, we.Vault = hash, v
		return w.SaveSafe() // wallet/catchup.go
	}
}

// closeSaved puts how a vault is being closed in the file before that's sent.
// If it then can't be sent, reopen takes it back.
func (w *Wallet) closeSaved(v *WEthVault, how string) (before func(string) error, reopen func()) {
	return func(hash string) error {
			v.CloseTx, v.Closed = hash, how
			return w.SaveNow()
		}, func() {
			v.CloseTx, v.Closed = "", ""
			w.Keep()
		}
}

// pqOpen opens a quantum-resistant vault: our own book of one-time keys, a
// fresh one from the exchange, both keys recorded by open(). The book is
// saved before the deposit is sent, so its keys can't be lost. (w.mu held.)
func (w *Wallet) pqOpen(we *WEth, sats int64, info talk.EthInfoResp) error {
	if !we.pqReady() {
		if we.C.Public {
			we.lastLook = time.Time{}
			w.evmSetup(we)
		}
		if !we.pqReady() {
			return basics.UserErr("There's no quantum-resistant contract on %s yet.", nodes.EVMName(we.id))
		}
	}
	if !strings.EqualFold(info.PQ, we.Q.Contract) {
		return basics.UserErr("The exchange uses a different quantum-resistant contract (%s) than the chains program reports (%s). Refusing.", info.PQ, we.Q.Contract)
	}
	var br talk.EthBookResp
	if err := w.Call("/v1/eth/pq/book", talk.EthBookReq{Account: w.Account, Chain: we.id}, &br); err != nil {
		return err
	}
	if len(br.Key) != 32 || !strings.EqualFold(br.Contract, we.Q.Contract) {
		return basics.UserErr("The exchange's one-time key book doesn't look right. Refusing.")
	}
	b, err := we.Q.EthCall(nodes.Calldata("nextId()"))
	if err != nil || len(b) < 32 {
		return basics.UserErr("Couldn't read the contract.")
	}
	id := new(big.Int).SetBytes(b[:32])
	number, err := we.bookNumber(id)
	if err != nil {
		return err
	}
	book := rules.PQBookFrom(w.bookSeed(we, we.Q.Contract, number, br.Key), 0) // (wallet/catchup.go)
	mine := book.Key()
	before := we.Vault
	v := &WEthVault{heldBase: heldBase{Looks: Looks{Sure: true}}, ID: id, UserLast: -1, PQ: &rules.PQSide{Book: book, TheirKey: br.Key, TheirMax: -1, Synced: true}}
	save := w.openSaved(we, v)
	_, err = we.Q.Send(we.Addr, nodes.ToWei(sats), nodes.PQOpenCall(we.exchAddr, we.Delay, mine, br.Key),
		&talk.TxInfo{Label: "Lock " + we.ticker + " (quantum-resistant)", Before: func(hash string) error {
			we.books = number // never again, whether this deposit gets there or not
			return save(hash)
		}}, "sent", "refused")
	if err != nil {
		we.Vault = before
		w.Keep()
		if errors.Is(err, basics.ErrUser) {
			return err // it wasn't sent
		}
		return basics.UserErr("The contract refused the deposit: %s", nodes.RevertReason(err))
	}
	v.log("Locked %s into quantum-resistant vault #%s. %s", basics.FmtCoin(sats, we.ticker), nodes.VaultName(v.ID), we.C.Confirms())
	return nil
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
func (w *Wallet) ethRegister(we *WEth, v *WEthVault) {
	c := we.Cv(v)
	if len(v.States) > 0 || v.Closed != "" {
		return
	}
	if openFaults[v.ExchFault] {
		v.ExchFault = ""
	}
	if v.ExchFault != "" {
		return
	}
	mine := EVMHeld{w, we, v}
	if v.Wait != nil {
		if err := mine.commit(); !basics.Refused(err) {
			return
		}
		// The exchange doesn't know the offer any more: ask for it again, and
		// send the same signature below.
	}
	if v.PQ != nil && v.OpenTx == "" {
		// The program stopped while sending the deposit: look for it by its keys.
		if id := we.pqFind(v); id != nil {
			v.ID, v.OpenTx = id, "found"
			v.log("Found your vault #%s on the chain", nodes.VaultName(id))
		}
		return
	}
	const behind = "Your deposit is in a block, but the node your wallet asks hasn't caught up with it yet. Your wallet keeps looking."
	if v.OpenTx != "found" {
		mined := c.Receipt(v.OpenTx)
		switch {
		case mined == 0 && !we.holds(v) && (!c.Lost(v.OpenTx) || c.Out.Get(v.OpenTx) == nil):
			return
		case mined == -1, mined == 0 && !we.holds(v):
			we.Vault = nil
			w.notify(we.id, "Your deposit into the vault didn't go through, so nothing was locked. The coins are still in your wallet, less the gas. You can lock again.")
			w.Keep()
			return
		}
		// The vault number guessed before sending can be taken by someone else's
		// deposit in the same block; the Opened event says which one is ours.
		id := c.OpenedID(v.OpenTx, v.ID)
		if id == nil && mined == 1 {
			v.OpenWhy = behind
			return
		}
		if id != nil && id.Cmp(v.ID) != 0 {
			if c.Sol == nil {
				v.log("Your vault is #%s", id)
			}
			v.ID = id
		}
	}
	if !c.Numbered(v.ID) {
		v.OpenWhy = behind
		return
	}
	cv, err := c.ReadVaultID(v.ID)
	if err == nil && cv.Gone {
		v.Closed = "finalized"
		return
	}
	if err != nil || !rules.Between(cv, we.Addr, we.exchAddr) {
		v.OpenWhy = behind
		return
	}
	if cv.Closed {
		v.Closed = "finalized"
		return
	}
	if v.PQ != nil {
		uk, ek, err := c.ReadKeys(v.ID)
		if err != nil || !v.PQ.SameKeys(uk, ek) {
			v.OpenWhy = behind
			return
		}
	}
	v.mined = true
	if !v.Sure { // the number is certain now, and this file may be from before the vault was registered
		if err := w.SureOf(mine, true); err != nil {
			v.OpenWhy = "Your deposit is in a block. Your wallet is asking the exchange about it: " + basics.Dot(strings.TrimPrefix(err.Error(), "The exchange said: "))
			return
		}
		if len(v.States) > 0 {
			v.OpenWhy = ""
			return
		}
	}
	if cv.ExitStart != 0 {
		v.OpenWhy = ""
		return // on its way out, without a state: the deposit comes back after the window
	}
	var off talk.EthStateOffer
	claim := c.SignClaim(we.Key, v.ID, w.Account)
	if err := w.Call("/v1/eth/open", talk.EthOpenReq{Account: w.Account, VaultID: v.Key(), Chain: we.id, Claim: claim}, &off); err != nil {
		if basics.Refused(err) && strings.Contains(err.Error(), talk.AlreadyOpen) {
			v.Sure = false // it has states this file doesn't: they're asked for at the next look
		}
		v.OpenWhy = "Your deposit is in a block. The exchange hasn't registered the vault yet: " + basics.Dot(strings.TrimPrefix(err.Error(), "The exchange said: ")) + " Your wallet keeps asking."
		return
	}
	if v.Wait != nil {
		if off == v.Wait.Off {
			err = mine.commit()
		}
	} else {
		err = w.agree(mine, talk.SwapOfferLeg{Eth: &off}, rules.Split{User: cv.Amount}, TradeNote{Kind: "open"})
	}
	if err != nil {
		v.OpenWhy = err.Error()
	}
}

// holds says whether the chain shows an open vault of ours under this number:
// the deposit is in a block, also when the node doesn't keep receipts that
// old. (The number is a guess until the receipt is read, so a closed vault
// could be an earlier one of ours.)
func (we *WEth) holds(v *WEthVault) bool {
	cv, err := we.Cv(v).ReadVaultID(v.ID)
	return err == nil && rules.Between(cv, we.Addr, we.exchAddr) && !cv.Closed
}

// evmMissed looks at the exit request and the closing transaction: one that
// failed didn't happen, so the wallet carries on from before it.
func (w *Wallet) evmMissed(we *WEth, v *WEthVault) {
	if v.ExitTx == "" && v.CloseTx == "" {
		return
	}
	c := we.Cv(v)
	if c.Receipt(v.CloseTx) == 1 {
		v.CloseSure = true
		return
	}
	cv, err := c.ReadVaultID(v.ID)
	if err != nil {
		return
	}
	if v.ExitTx != "" && cv.ExitStart == 0 && !cv.Closed && c.Failed(v.ExitTx) {
		v.ExitTx = ""
		w.notify(we.id, "Your exit request didn't make it into a block, so the exit window hasn't started. Request the exit again.")
	}
	if v.CloseTx == "" || !c.Failed(v.CloseTx) {
		return
	}
	v.CloseTx = ""
	if cv.Closed {
		v.Closed = "finalized" // something else closed it in the same moment
		return
	}
	v.Closed = ""
	w.notify(we.id, "Closing your vault failed, so it's still open and your coins are still in it. Look at the vault on the Trade page and try again.")
	w.Keep()
}

// lockedNow is what the newest split divides: the coins in the vault.
func (v *WEthVault) lockedNow() int64 {
	l := v.Latest()
	return l.UserSats + l.ExchSats
}

func (we *WEth) capDigest(v *WEthVault, index int, sats int64) []byte {
	return rules.CapDigest(we.id, we.Cv(v).Contract, v.Key(), index, sats)
}

func (w *Wallet) CapAsk(we *WEth, v *WEthVault, index int, sats int64) []byte {
	return basics.KeySign(w.AcctKey, we.capDigest(v, index, sats))
}

// ethCapacityAgree: after the exchange's deposit confirms, agree the new
// split (its ETH added, 0.2% fee from our share), checked against the chain.
func (w *Wallet) ethCapacityAgree(we *WEth, v *WEthVault) {
	if !v.CapPending || len(v.States) == 0 || v.Wait != nil || v.ExchFault != "" || v.Closed != "" {
		return
	}
	var off talk.EthStateOffer
	err := w.Call("/v1/eth/capacity/offer", talk.EthOpenReq{Account: w.Account, VaultID: v.Key(), Chain: we.id}, &off)
	says := func(what string) bool { return basics.Refused(err) && strings.Contains(err.Error(), what) }
	unsure := v.CapUnsure && (err == nil || says(talk.CapacityFailed) || says(talk.NoCapacity) || says(talk.CapacityWaits))
	if unsure {
		v.CapUnsure = false // (any other no, such as "offline", doesn't tell)
	}
	switch {
	case says(talk.CapacityFailed):
		v.CapPending = false
		w.notify(we.id, "The exchange's deposit of buying capacity failed, so nothing was added and there's no fee. You can ask again.")
		return
	case says(talk.NoCapacity):
		v.CapPending = false
		if unsure {
			w.notify(we.id, "The buying capacity you asked for isn't being added: the request never reached the exchange. Ask again if you still want it.")
		}
		return
	case unsure:
		w.addHist(HEntry{Kind: "capacity", Chain: we.id, Sats: v.CapSats})
		w.notify(we.id, fmt.Sprintf("The exchange is locking %s of buying capacity after all. It's yours to use once a block has confirmed it.", basics.FmtCoin(v.CapSats, we.ticker)))
	}
	if err != nil {
		return
	}
	cv, err := we.Cv(v).ReadVaultID(v.ID)
	l := v.Latest()
	if err != nil || cv.Amount != l.UserSats+l.ExchSats+v.CapSats {
		return
	}
	ask, _ := hex.DecodeString(off.Ask)
	if fee := rules.AddFee(we.id, v.CapSats); fee > 0 && v.CapFor != off.Nonce && !rules.DidAsk(w.AcctKey, we.capDigest(v, off.Nonce, v.CapSats), ask) {
		v.CapPending = false
		v.ExchFault = fmt.Sprintf("the exchange added %s you never asked for and wants a fee of %s", basics.FmtCoin(v.CapSats, we.ticker), basics.FmtCoin(fee, we.ticker))
		v.log("Problem: %s. Your wallet didn't agree. Request an exit.", v.ExchFault)
		w.notify(we.id, fmt.Sprintf("Your wallet refused a fee: %s. Request an exit to take your share out.", v.ExchFault))
		w.Keep()
		return
	}
	w.agree(EVMHeld{w, we, v}, talk.SwapOfferLeg{Eth: &off}, l.Split().Grown(v.CapSats, rules.AddFee(we.id, v.CapSats)), TradeNote{Kind: "capacity"}) // (then capPending is off: tradeDone)
}

// ethTick is the wallet's Ethereum upkeep and watchtower.
func (w *Wallet) ethTick() {
	for _, we := range w.EVM {
		w.evmTick(we)
	}
}

func (w *Wallet) evmTick(we *WEth) {
	w.evmSetup(we)
	if w.main == nil && !basics.IsUSD(we.id) { // the address is the same at every exchange, and for dollars
		we.C.SendAgain()
	}
	if w.main == nil && we.C.Sol != nil {
		we.C.SolTidy(we.Addr) // nodes/sol_engine.go
	}
	w.EthFind(we) // wallet/catchup.go
	if we.Vault == nil {
		return
	}
	v := we.Vault
	w.evmMissed(we, v)
	w.SureOf(EVMHeld{w, we, v}, false)
	w.ethRegister(we, v)
	w.ethCapacityAgree(we, v)
	if v.Closed != "" {
		w.ethClosedUnfinished(we, v)
	}
	if len(v.States) == 0 || v.CloseSure {
		return
	}
	// (Also while what closes it waits for a block: the exchange could use that
	// time for an exit with an old state.)
	c := we.Cv(v)
	cv, err := c.ReadVaultID(v.ID)
	if err != nil {
		return
	}
	w.ethVaultNews(we, v, cv) // wallet/lookout.go
	if cv.Closed {
		if v.CloseSure = true; v.Closed == "" {
			v.Closed = "finalized"
		}
		return
	}
	if cv.ExitStart == 0 {
		v.moreCoins(cv.Amount)
	}
	if !w.WT || cv.ExitStart == 0 || we.C.ChainTime() >= cv.ExitStart+cv.ExitDelay {
		return
	}
	l := v.Latest()
	if v.UserPend != "" && c.Failed(v.UserPend) {
		v.UserLast, v.UserPend = -1, "" // it didn't happen: submit again
	}
	busy := v.UserPend != "" && c.Receipt(v.UserPend) == 0
	if busy || !rules.Needs(cv, l.Index, l.UserSats, v.least()) || v.UserLast == l.Index {
		return
	}
	hash, err := c.Send(we.Addr, nil, l.SubmitCall(c, v.ID, v.PQ != nil),
		&talk.TxInfo{Label: "Your watchtower submits"}, "submitted", "refused")
	if err == nil {
		v.UserLast, v.UserPend = l.Index, hash
		v.log("Your watchtower submitted your latest state #%d", l.Index)
	}
}

// least is LeastFor this vault. The exchange may have told us what an older
// state says (ethTakeOver), and then it could be anything.
func (v *WEthVault) least() int64 {
	if v.unproven {
		return 0
	}
	return rules.LeastFor(v.States)
}

// EthVault is a summary for tests.
func (w *Wallet) EthVault(chain string) (userSats, exchSats int64, states int, closed string) {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	we := w.EVM[nodes.EVMID(chain)]
	if we == nil || we.Vault == nil || len(we.Vault.States) == 0 {
		return
	}
	v := we.Vault
	l := v.Latest()
	return l.UserSats, l.ExchSats, len(v.States), v.Closed
}

// EthBalance is the wallet's ETH balance on the node.
func (w *Wallet) EthBalance(chain string) int64 {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	we := w.EVM[nodes.EVMID(chain)]
	if we == nil {
		return 0
	}
	return we.C.Coins(we.Addr)
}

// EthAddress is the wallet's address on an EVM chain (where to send it coins).
func (w *Wallet) EthAddress(chain string) string {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if we := w.EVM[nodes.EVMID(chain)]; we != nil {
		return we.Addr
	}
	return ""
}
