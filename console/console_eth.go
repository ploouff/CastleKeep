package main

// ethDemo is Ethereum in the one-program console: the user and the exchange
// both live in here, against a real contract on a local test chain. The
// separate programs have their own (vault_eth.go).

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
)

type ethState struct {
	Index    int
	Label    string
	UserSats int64
	ExchSats int64
	Height   int64
	userSig  []byte // 65 bytes r||s||v
	exchSig  []byte
}

type ethVault struct {
	id          *big.Int
	amount      int64 // units, total locked
	userDeposit int64
	exchDeposit int64
	fundTx      string
	fundAmt     int64
	fundDone    bool
	states      []*ethState
	openTx      string
	exitTx      string
	closeTx     string
	closeKind   string
	exchPend    string // latest state submission by the exchange
	userPend    string // latest state submission by your watchtower
	exchLast    int    // state index the exchange last submitted
	userLast    int
}

func (v *ethVault) latest() *ethState { return v.states[len(v.states)-1] }

type ethDemo struct {
	*EthEngine
	userKey, exchKey   *btcec.PrivateKey
	userAddr, exchAddr string
	exchStart          *big.Int
	exchReceived       int64

	tradeBook
	userWT bool
	vault  *ethVault
}

func newEthDemo(cfg EthConfig) *ethDemo {
	uk, _ := btcec.NewPrivateKey()
	ek, _ := btcec.NewPrivateKey()
	e := &ethDemo{
		EthEngine: NewEthEngine(cfg),
		userKey:   uk, exchKey: ek, userAddr: ethAddress(uk), exchAddr: ethAddress(ek),
		tradeBook: tradeBook{acct: NewAccount(), price: cfg.DefaultPrice, mode: "honest"},
		userWT:    true,
	}
	e.begin = e.fundBoth
	return e
}

func (e *ethDemo) fundBoth() error {
	// Fund and unlock the two parties.
	for _, a := range []struct {
		addr string
		wei  *big.Int
	}{{e.userAddr, toWei(2 * unit)}, {e.exchAddr, toWei(10 * unit)}} {
		if _, err := e.call(e.client+"_setBalance", a.addr, "0x"+a.wei.Text(16)); err != nil {
			return fmt.Errorf("couldn't fund test account: %v", err)
		}
		if _, err := e.call(e.client+"_impersonateAccount", a.addr); err != nil {
			return fmt.Errorf("couldn't unlock test account: %v", err)
		}
	}
	e.call("evm_mine")
	e.exchStart = e.balance(e.exchAddr)
	e.log("info", "Test chain ready", fmt.Sprintf("CastleVault contract at %s on a local %s node.", e.contract, map[string]string{"anvil": "Anvil", "hardhat": "Hardhat"}[e.client]), "")
	e.log("info", "Your wallet has 2 test "+e.cfg.Info.Ticker, "Lock some into a vault to start trading. Gas fees come out of your wallet, as on the real network.", "")
	return nil
}

// ------------------------------------------------------------------ on-chain vault

func (e *ethDemo) readVault() (ethChainVault, error) { return e.readVaultID(e.vault.id) }

func (e *ethDemo) vaultStatus() string {
	v := e.vault
	if v == nil {
		return "none"
	}
	if v.closeTx != "" {
		switch e.receipt(v.closeTx) {
		case 1:
			return "closed"
		case -1:
			v.closeTx, v.closeKind = "", ""
		default:
			return "closing"
		}
	}
	if v.exitTx != "" && e.receipt(v.exitTx) == -1 {
		v.exitTx = ""
	}
	if e.receipt(v.openTx) != 1 {
		return "funding"
	}
	if v.exitTx != "" {
		if e.receipt(v.exitTx) != 1 {
			return "exit_pending"
		}
		cv, _ := e.readVault()
		if e.chainTime() >= cv.exitStart+e.cfg.ExitDelay {
			return "ready"
		}
		return "exit_window"
	}
	return "open"
}

func (e *ethDemo) newState(label string, user, exch int64) *ethState {
	v := e.vault
	s := &ethState{Index: len(v.states), Label: label, UserSats: user, ExchSats: exch, Height: e.height()}
	d := e.stateDigest(v.id, int64(s.Index), user)
	s.userSig = signDigest(e.userKey, d)
	s.exchSig = signDigest(e.exchKey, d)
	v.states = append(v.states, s)
	return s
}

func (e *ethDemo) stateCall(fn string, s *ethState, userSig []byte) string {
	return calldata(fn+"(uint256,uint64,uint256,(uint8,bytes32,bytes32),(uint8,bytes32,bytes32))",
		wordInt(e.vault.id), wordU(int64(s.Index)), wordInt(toWei(s.UserSats)), sigWords(userSig), sigWords(s.exchSig))
}

const ruleSig = `ecrecover(state, userSig)     == user      // else "missing a valid user signature"
ecrecover(state, exchangeSig) == exchange  // else "missing a valid exchange signature"`

// ------------------------------------------------------------------ actions

func (e *ethDemo) Do(r ActionReq) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.tradeReady(); err != nil {
		return err
	}
	switch r.Action {
	case "faucet":
		return e.faucet()
	case "mine":
		return e.mine(r.N, r.Secs)
	case "lock":
		return e.lock(r.Sats)
	case "order":
		return demoOrder(e, &e.tradeBook, r.Side, r.Sats) // wallet_both.go
	case "settle":
		return e.settle()
	case "exit":
		return e.requestExit(r.By)
	case "claim":
		return e.finalize()
	case "capacity":
		return e.addCapacity(r.Sats)
	case "cash":
		e.addTestCash(e.log)
		return nil
	case "steal":
		return e.steal()
	case "mode":
		return e.setMode(r.Mode)
	case "price":
		if err := priceOK(r.Price); err != nil {
			return err
		}
		e.price = r.Price
		return nil
	case "watchtower":
		e.userWT = r.On
		if r.On {
			e.log("info", "Your watchtower is on", "It submits your newest signed state if an older one shows up during an exit.", "")
		} else {
			e.log("warn", "Your watchtower is off", "Nobody will defend you if the exchange submits an old state during an exit.", "")
		}
		e.watchtower()
		return nil
	}
	return userErr("Unknown action.")
}

func (e *ethDemo) mine(n int, secs int64) error {
	if secs > 0 {
		// The time that's skipped has many blocks in it. What either side is
		// sending in during an exit gets into one of them, and so does the
		// answer to it: with one block for a whole day it would come too late.
		for i := 0; i < 4 && e.answering(); i++ {
			if _, err := e.call("evm_mine"); err != nil {
				return err
			}
			e.watchtower()
		}
	}
	if err := e.EthEngine.mine(n, secs); err != nil {
		return err
	}
	e.applyFunding()
	e.watchtower()
	return nil
}

func (e *ethDemo) faucet() error {
	info := &TxInfo{Label: "Test faucet: 1 " + e.cfg.Info.Ticker + " to your wallet", Path: "Ordinary " + e.cfg.Info.Ticker + " transfer from a test account",
		Inputs: []IO{{Label: "Test faucet account", Sats: unit, Ref: e.faucetAddr}}, Outputs: []IO{{Label: "Your wallet", Sats: unit, Ref: e.userAddr}}}
	e.sendRaw(map[string]string{"from": e.faucetAddr, "to": e.userAddr, "value": "0x" + toWei(unit).Text(16)},
		info, "Received 1 test "+e.cfg.Info.Ticker, "Faucet payment refused")
	return nil
}

const capacityFeeBps = 20 // 0.2% of the locked amount

func capacityFee(sats int64) int64 { return sats * capacityFeeBps / 10_000 }

// addCapacity asks the exchange to lock its own ETH in the vault.
func (e *ethDemo) addCapacity(sats int64) error {
	v := e.vault
	switch st := e.vaultStatus(); st {
	case "open":
	case "funding":
		return userErr("Your deposit hasn't confirmed yet. Mine a block first.")
	default:
		return userErr("Open a vault first, then ask for buying capacity.")
	}
	if e.mode == "offline" {
		return userErr("The exchange is offline and can't lock anything.")
	}
	if v.fundTx != "" && !v.fundDone && e.receipt(v.fundTx) == 0 {
		return userErr("The exchange's last deposit is still waiting for a block. Mine one, then ask for more.")
	}
	if sats < 100_000 || sats > 5*unit {
		return userErr("Ask for between 0.001 and 5 %s.", e.cfg.Info.Ticker)
	}
	fee := capacityFee(sats)
	if fee > v.latest().UserSats {
		return userErr("The fee (%s) is more than your share of the vault.", e.fmt(fee))
	}
	info := &TxInfo{Label: "Exchange locks " + e.fmt(sats) + " of buying capacity", Path: "fund(id): payable, exchange only, can be repeated",
		Script:  "fund(id)\nrequire(msg.sender == exchange)\nrequire(no exit in progress)\nexchangeDeposit += msg.value\namount += msg.value",
		Inputs:  []IO{{Label: "Exchange wallet", Sats: sats, Ref: e.exchAddr}},
		Outputs: []IO{{Label: "Vault #" + v.id.String() + " (exchange's side)", Sats: sats, Ref: e.contract}}}
	hash, err := e.send(e.exchAddr, toWei(sats), calldata("fund(uint256)", wordInt(v.id)), info,
		"The exchange is locking "+e.fmt(sats)+" in your vault", "The exchange's deposit was refused")
	if err != nil {
		return nil
	}
	v.fundTx, v.fundAmt, v.fundDone = hash, sats, false
	e.log("info", "Mine a block to confirm the exchange's deposit",
		fmt.Sprintf("Once it confirms, you'll both sign a new state that adds the capacity and charges the %s fee (0.2%%) from your share.", e.fmt(fee)), "")
	return nil
}

// applyFunding signs the new state once the exchange's deposit confirms.
func (e *ethDemo) applyFunding() {
	v := e.vault
	if v == nil || v.fundTx == "" || v.fundDone {
		return
	}
	switch e.receipt(v.fundTx) {
	case 1:
		v.fundDone = true
		v.exchDeposit += v.fundAmt
		v.amount += v.fundAmt
		fee := capacityFee(v.fundAmt)
		l := v.latest()
		s := e.newState(fmt.Sprintf("Exchange locked %s (fee %s)", e.fmt(v.fundAmt), e.fmt(fee)), l.UserSats-fee, l.ExchSats+v.fundAmt+fee)
		e.log("sign", fmt.Sprintf("You both signed state #%d: the exchange's %s is in the vault", s.Index, e.fmt(v.fundAmt)),
			fmt.Sprintf("You can now buy up to %s from the exchange. The %s fee came out of your share.", e.fmt(s.ExchSats), e.fmt(fee)), "")
	case -1:
		v.fundTx = ""
	}
}

func (e *ethDemo) lock(sats int64) error {
	if e.vault != nil && e.vault.closeTx == "" {
		return userErr("You already have an open vault. Settle or exit it first.")
	}
	if sats < 100_000 {
		return userErr("Lock at least 0.001 %s.", e.cfg.Info.Ticker)
	}
	bal := fromWei(e.balance(e.userAddr))
	if sats+100_000 > bal {
		return userErr("Your wallet holds %s, and you need a little extra for gas.", e.fmt(bal))
	}
	b, err := e.ethCall(calldata("nextId()"))
	if err != nil || len(b) < 32 {
		return errors.New("couldn't read the next vault number")
	}
	id := new(big.Int).SetBytes(b[:32])
	info := &TxInfo{Label: "Lock " + e.fmt(sats) + " into vault #" + id.String(),
		Path:   "open(exchange, exitDelay): payable",
		Script: fmt.Sprintf("open(exchange = %s, exitDelay = %d seconds)\nrequire(msg.value > 0)", e.exchAddr, e.cfg.ExitDelay),
		Inputs: []IO{{Label: "Your wallet", Sats: sats, Ref: e.userAddr}}, Outputs: []IO{{Label: "Vault #" + id.String() + " in the CastleVault contract", Sats: sats, Ref: e.contract}}}
	hash, err := e.send(e.userAddr, toWei(sats), calldata("open(address,uint64)", wordAddr(e.exchAddr), wordU(e.cfg.ExitDelay)),
		info, "Locked "+e.fmt(sats)+" into vault #"+id.String(), "Vault deposit refused")
	if err != nil {
		return nil
	}
	e.vault = &ethVault{id: id, amount: sats, userDeposit: sats, openTx: hash, exchLast: -1, userLast: -1}
	e.newState("Opening balance", sats, 0)
	e.log("sign", "You and the exchange signed state #0: you own the whole vault",
		"On "+e.cfg.Info.Name+" both sides sign every state, and the contract always prefers the newest one.", "")
	return nil
}

func (e *ethDemo) lockTrade()   { e.mu.Lock() }
func (e *ethDemo) unlockTrade() { e.mu.Unlock() }

func (e *ethDemo) tradeReady() error {
	if !e.ready {
		return userErr("The %s test chain is still starting up.", e.cfg.Info.Name)
	}
	return nil
}

// canTrade checks that an order of this size can go into the vault now. It
// doesn't look at cash: orders pay with cash, swaps pay with another coin.
func (e *ethDemo) canTrade(side string, sats int64) error {
	v := e.vault
	switch st := e.vaultStatus(); st {
	case "open":
	case "funding":
		return userErr("Your %s deposit hasn't confirmed yet. Mine a block first.", e.cfg.Info.Ticker)
	case "none", "closed", "closing":
		return userErr("Lock %s into a vault before trading.", e.cfg.Info.Ticker)
	default:
		return userErr("%s trading is frozen while an exit is in progress.", e.cfg.Info.Ticker)
	}
	if e.mode == "offline" {
		return userErr("The exchange is offline and isn't accepting %s orders.", e.cfg.Info.Ticker)
	}
	if sats <= 0 {
		return userErr("Enter an amount above zero.")
	}
	l := v.latest()
	switch side {
	case "sell":
		if sats > l.UserSats {
			return userErr("You only have %s in the vault to sell.", e.fmt(l.UserSats))
		}
	case "buy":
		if sats > l.ExchSats {
			if v.exchDeposit == 0 {
				return userErr("You can only buy back %s sold from this vault (%s). Ask the exchange to lock buying capacity to buy more.", e.cfg.Info.Ticker, e.fmt(l.ExchSats))
			}
			return userErr("The exchange's side of the vault holds %s, so that's the most you can buy. Ask for more buying capacity to buy more.", e.fmt(l.ExchSats))
		}
	default:
		return userErr("Unknown order side.")
	}
	return nil
}

// recordTrade signs the new state for an order canTrade accepted.
func (e *ethDemo) recordTrade(side string, sats int64, label string) {
	l := e.vault.latest()
	user, exch := l.UserSats-sats, l.ExchSats+sats
	if side == "buy" {
		user, exch = l.UserSats+sats, l.ExchSats-sats
	}
	s := e.newState(label, user, exch)
	e.log("sign", fmt.Sprintf("You signed state #%d with the order; the exchange signed it on the fill", s.Index),
		fmt.Sprintf("Yours: %s, owed to buyers: %s. State #%d now replaces every earlier state.", e.fmt(user), e.fmt(exch), s.Index), "")
}

func (e *ethDemo) payoutIO(user, exch int64) []IO {
	var out []IO
	if user > 0 {
		out = append(out, IO{Label: "Your wallet", Sats: user, Ref: e.userAddr})
	}
	if exch > 0 {
		out = append(out, IO{Label: "Exchange wallet", Sats: exch, Ref: e.exchAddr})
	}
	return out
}

func (e *ethDemo) settle() error {
	v := e.vault
	if st := e.vaultStatus(); st != "open" {
		if st == "funding" {
			return userErr("Your deposit hasn't confirmed yet. Mine a block first.")
		}
		return userErr("There's no open vault to settle.")
	}
	switch e.mode {
	case "offline":
		e.log("warn", "Settlement request got no answer", "The exchange is offline. Use Request exit to get your coins back without it.", "")
		return nil
	case "malicious":
		e.log("warn", "The exchange refused to settle", "Your route now is Request exit, which starts the 24-hour window.", "")
		return nil
	}
	l := v.latest()
	info := &TxInfo{Label: fmt.Sprintf("Cooperative settlement of state #%d", l.Index), Path: "settle(): both signatures on the latest state",
		Script: "settle(id, nonce, userAmount, userSig, exchangeSig)\nrequire(no exit in progress)\n" + ruleSig,
		Inputs: []IO{{Label: "Vault #" + v.id.String(), Sats: v.amount, Ref: e.contract}}, Outputs: e.payoutIO(l.UserSats, l.ExchSats)}
	// Both sign the separate settle message now, for the latest state only.
	d := e.settleDigest(v.id, int64(l.Index), l.UserSats)
	settle := &ethState{Index: l.Index, UserSats: l.UserSats, exchSig: signDigest(e.exchKey, d)}
	if hash, err := e.send(e.userAddr, nil, e.stateCall("settle", settle, signDigest(e.userKey, d)), info,
		"Settled: your share is on its way back", "Settlement refused"); err == nil {
		v.closeTx, v.closeKind = hash, "settled"
	}
	return nil
}

func (e *ethDemo) requestExit(by string) error {
	v := e.vault
	st := e.vaultStatus()
	if st == "funding" {
		return userErr("Your deposit hasn't confirmed yet. Mine a block first.")
	}
	if st != "open" {
		return userErr("There's no open vault to exit.")
	}
	from, who := e.userAddr, "You"
	if by == "exchange" {
		from, who = e.exchAddr, "The exchange"
	}
	info := &TxInfo{Label: "Exit request (" + strings.ToLower(who) + ")", Path: "requestExit(): starts the 24-hour window",
		Script: "requestExit(id)\nrequire(msg.sender == user || msg.sender == exchange)\nexitStart = block.timestamp",
		Inputs: []IO{{Label: "Vault #" + v.id.String(), Sats: v.amount, Ref: e.contract}}}
	if hash, err := e.send(from, nil, calldata("requestExit(uint256)", wordInt(v.id)), info,
		who+" requested an exit", "Exit request refused"); err == nil {
		v.exitTx = hash
		e.log("info", "The 24-hour window starts once this confirms",
			"During it, anyone can submit a state both sides signed, and only a newer state can replace an older one. After it, anyone can pay the vault out.", "")
	}
	return nil
}

func (e *ethDemo) finalize() error {
	v := e.vault
	if v == nil || v.exitTx == "" {
		return userErr("Request an exit first. The payout only works after the exit window.")
	}
	if v.closeTx != "" {
		return userErr("This vault is already closed.")
	}
	cv, _ := e.readVault()
	user := v.userDeposit
	if cv.hasBest {
		user = cv.bestUser
	}
	info := &TxInfo{Label: "Pay out after the exit window", Path: "finalize(): newest submitted state, or everything to you if none",
		Script: "finalize(id)\nrequire(block.timestamp >= exitStart + exitDelay)  // else \"the exit window is still running\"\nuserAmount = hasBest ? bestUser : userDeposit   // no state: each side gets its deposit back",
		Inputs: []IO{{Label: "Vault #" + v.id.String(), Sats: v.amount, Ref: e.contract}}, Outputs: e.payoutIO(user, v.amount-user)}
	if hash, err := e.send(e.userAddr, nil, calldata("finalize(uint256)", wordInt(v.id)), info,
		"The vault paid out after the window", "Payout refused"); err == nil {
		v.closeTx, v.closeKind = hash, "finalized"
		if !cv.hasBest {
			switch l := v.latest(); {
			case l.UserSats < v.userDeposit:
				e.log("warn", "Nobody submitted a state, so you kept "+e.cfg.Info.Ticker+" you had sold",
					"The exchange missed its window. This is why a real exchange must watch for exits around the clock.", "")
			case l.UserSats > v.userDeposit:
				e.log("warn", "Nobody submitted a state, so the "+e.cfg.Info.Ticker+" you bought went back to the exchange",
					"With no state submitted, each side gets its own deposit back. Your watchtower would have submitted your latest state.", "")
			}
		}
	}
	return nil
}

func (e *ethDemo) steal() error {
	v := e.vault
	if v == nil || v.closeTx != "" {
		return userErr("Open a vault first so the exchange has something to try to take.")
	}
	fake := &ethState{Index: len(v.states), UserSats: 0, ExchSats: v.amount}
	fake.exchSig = signDigest(e.exchKey, e.stateDigest(v.id, int64(fake.Index), 0))
	fn := "settle"
	if v.exitTx != "" {
		fn = "submitState"
	}
	info := &TxInfo{Label: "Exchange tries to take the vault", Path: fn + "(): a state paying the exchange everything, signed only by the exchange",
		Script: ruleSig, Inputs: []IO{{Label: "Vault #" + v.id.String(), Sats: v.amount, Ref: e.contract}}}
	e.send(e.exchAddr, nil, e.stateCall(fn, fake, fake.exchSig), info, "The exchange took the vault", "The exchange tried to take your coins alone")
	return nil
}

func (e *ethDemo) setMode(m string) error {
	switch m {
	case "honest":
		e.log("info", "Exchange is online and honest", "", "")
	case "offline":
		e.log("warn", "Exchange went offline", "It won't sign settlements or answer exits.", "")
	case "malicious":
		e.log("warn", "Exchange turned malicious", "It refuses to settle, and during an exit it submits whichever signed state pays it most.", "")
	default:
		return userErr("Unknown exchange mode.")
	}
	e.mode = m
	e.watchtower()
	return nil
}

func (e *ethDemo) submit(by string, s *ethState) string {
	v := e.vault
	from, who := e.exchAddr, "Exchange"
	if by == "user" {
		from, who = e.userAddr, "Your watchtower"
	}
	info := &TxInfo{Label: fmt.Sprintf("%s submits state #%d", who, s.Index),
		Path:   "submitState(): only a newer state can replace an older one",
		Script: "submitState(id, nonce, userAmount, userSig, exchangeSig)\nrequire(inside the exit window)\nrequire(nonce > bestNonce)  // else \"a newer state was already submitted\"\n" + ruleSig,
		Inputs: []IO{{Label: "Vault #" + v.id.String(), Sats: v.amount, Ref: e.contract}}}
	title := fmt.Sprintf("%s submitted state #%d", who, s.Index)
	if by == "exchange" && s != v.latest() {
		title = fmt.Sprintf("Malicious exchange submitted an OLD state (#%d, not #%d)", s.Index, v.latest().Index)
	}
	hash, _ := e.send(from, nil, e.stateCall("submitState", s, s.userSig), info, title, who+"'s state was refused")
	return hash
}

// answering says whether a state is on its way into a vault that's being left.
func (e *ethDemo) answering() bool {
	v := e.vault
	if v == nil || v.exitTx == "" || v.closeTx != "" {
		return false
	}
	return v.exchPend != "" && e.receipt(v.exchPend) == 0 || v.userPend != "" && e.receipt(v.userPend) == 0
}

// watchtower: both sides react to an exit in progress.
func (e *ethDemo) watchtower() {
	v := e.vault
	if v == nil || v.exitTx == "" || v.closeTx != "" || e.receipt(v.exitTx) != 1 {
		return
	}
	cv, err := e.readVault()
	if err != nil || cv.closed || e.chainTime() >= cv.exitStart+e.cfg.ExitDelay {
		return
	}
	latest := v.latest()
	if e.mode != "offline" {
		pick := latest
		if e.mode == "malicious" {
			for _, st := range v.states {
				if st.ExchSats > pick.ExchSats {
					pick = st
				}
			}
		}
		busy := v.exchPend != "" && e.receipt(v.exchPend) == 0
		if !busy && v.exchLast != pick.Index && (!cv.hasBest || int64(pick.Index) > cv.bestNonce) {
			v.exchLast = pick.Index
			v.exchPend = e.submit("exchange", pick)
		}
	}
	busy := v.userPend != "" && e.receipt(v.userPend) == 0
	exchCovering := v.exchPend != "" && e.receipt(v.exchPend) == 0 && v.exchLast >= latest.Index
	if e.userWT && !busy && !exchCovering && v.userLast != latest.Index {
		switch {
		case cv.hasBest && cv.bestNonce < int64(latest.Index):
			e.log("warn", fmt.Sprintf("Your watchtower spotted an old state (#%d) in the window", cv.bestNonce),
				fmt.Sprintf("It's submitting state #%d, which both sides signed later. The contract will replace the old one.", latest.Index), "")
			v.userLast = latest.Index
			v.userPend = e.submit("user", latest)
		case !cv.hasBest && latest.UserSats <= v.userDeposit && v.exchPend != "" && e.receipt(v.exchPend) == 0:
			// The exchange's submission is in the next block: answered then.
		case needs(cv, latest.Index, latest.UserSats, leastFor(v.states)):
			why := "Without it, the exchange could send in an older one that pays you less at the last moment, too late for an answer."
			if latest.UserSats > v.userDeposit {
				why = fmt.Sprintf("Without it, each side would just get its deposit back and you'd lose the %s you bought.", e.fmt(latest.UserSats-v.userDeposit))
			}
			e.log("info", "Your watchtower is submitting your latest state", why, "")
			v.userLast = latest.Index
			v.userPend = e.submit("user", latest)
		}
	}
}

// ------------------------------------------------------------------ snapshot

func (e *ethDemo) Snapshot() Snapshot {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := Snapshot{Chain: e.cfg.Info, Available: e.available, Unavailable: e.unavailable,
		Ready: e.ready, Progress: e.progress, InitErr: e.initErr, Price: e.price, Mode: e.mode,
		CashCents: e.acct.Cash(), Events: e.shown(), Watchtower: e.userWT, HasUserWT: true}
	if !e.ready {
		return s
	}
	s.Height = e.height()
	now := e.chainTime()
	s.ChainTime = time.Unix(now, 0).UTC().Format("2 Jan 15:04 UTC")
	if r, err := e.call("eth_getBlockByNumber", "pending", false); err == nil {
		var b struct {
			Transactions []string `json:"transactions"`
		}
		json.Unmarshal(r, &b)
		s.Mempool = len(b.Transactions)
	}
	s.WalletSats = fromWei(e.balance(e.userAddr))
	shown := e.keyShown(e.userAddr)
	s.KeyShown = &shown
	s.ExchSats = fromWei(new(big.Int).Sub(e.balance(e.exchAddr), e.exchStart))
	for _, t := range e.txs {
		if t.Status == "mempool" {
			e.receipt(t.Txid)
		}
		s.Txs = append(s.Txs, t)
	}
	sort.Slice(s.Txs, func(i, j int) bool { return s.Txs[i].Seq > s.Txs[j].Seq })

	if v := e.vault; v != nil {
		vv := &VaultView{Status: e.vaultStatus(), Locked: v.amount, ExitSent: v.exitTx != "", BestState: -1, PublishedState: -1,
			CloseTxid: v.closeTx, CloseKind: v.closeKind, ClockTotal: e.cfg.ExitDelay, Address: e.contract + " (vault #" + v.id.String() + ")",
			Scripts: []Labelled{
				{"Settle now: both signatures on the same state", "settle(id, nonce, userAmount, userSig, exchangeSig)\n" + ruleSig},
				{"During the 24-hour exit window", "submitState(...)\nrequire(nonce > bestNonce)   // only a newer state wins"},
				{"After the window", "finalize(id)\npays the newest submitted state, or refunds each side its own deposit if nobody submitted one"},
				{"Buying capacity", "fund(id)   // exchange only, once\nlocks the exchange's coins in the vault so you can buy from it"},
			}}
		l := v.latest()
		vv.UserSats, vv.ExchSats = l.UserSats, l.ExchSats
		vv.UserDeposit, vv.ExchDeposit = v.userDeposit, v.exchDeposit
		vv.FundPending = v.fundTx != "" && !v.fundDone
		vv.Locked = v.amount
		for _, st := range v.states {
			vv.States = append(vv.States, StateView{Index: st.Index, Label: st.Label, UserSats: st.UserSats, ExchSats: st.ExchSats, Height: st.Height})
		}
		if v.exitTx != "" && e.receipt(v.exitTx) == 1 {
			if cv, err := e.readVault(); err == nil && cv.exitStart > 0 {
				vv.ClockStarted = true
				done := now - cv.exitStart
				if done > e.cfg.ExitDelay {
					done = e.cfg.ExitDelay
				}
				vv.ClockDone = done
				vv.ClockReady = done >= e.cfg.ExitDelay
				if cv.hasBest {
					vv.BestState = int(cv.bestNonce)
				}
			}
		}
		s.Vault = vv
	}
	return s
}
