package demo

// EthDemo is Ethereum in the one-program console: the user and the exchange
// both live in here, against a real contract on a local test chain. The
// separate programs have their own (wallet/eth.go).

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/btcec/v2"
)

type ethVault struct {
	ID          *big.Int
	amount      int64 // units, total locked
	userDeposit int64
	exchDeposit int64
	fundTx      string
	fundAmt     int64
	fundDone    bool
	States      []*rules.EthState
	OpenTx      string
	exitTx      string
	closeTx     string
	closeKind   string
	exchPend    string // latest state submission by the exchange
	userPend    string // latest state submission by your watchtower
	exchLast    int    // state index the exchange last submitted
	userLast    int
}

func (v *ethVault) latest() *rules.EthState { return v.States[len(v.States)-1] }

type EthDemo struct {
	*nodes.EthEngine
	userKey, exchKey   *btcec.PrivateKey
	UserAddr, exchAddr string
	exchStart          *big.Int
	exchReceived       int64

	talk.TradeBook
	UserWT bool
	Vault  *ethVault
}

func NewEthDemo(cfg nodes.EthConfig) *EthDemo {
	uk, _ := btcec.NewPrivateKey()
	ek, _ := btcec.NewPrivateKey()
	e := &EthDemo{
		EthEngine: nodes.NewEthEngine(cfg),
		userKey:   uk, exchKey: ek, UserAddr: nodes.EthAddress(uk), exchAddr: nodes.EthAddress(ek),
		TradeBook: talk.TradeBook{Acct: talk.NewAccount(), Price: cfg.DefaultPrice, Mode: "honest"},
		UserWT:    true,
	}
	e.Begin = e.fundBoth
	return e
}

func (e *EthDemo) fundBoth() error {
	// Fund and unlock the two parties.
	for _, a := range []struct {
		addr string
		wei  *big.Int
	}{{e.UserAddr, nodes.ToWei(2 * basics.Unit)}, {e.exchAddr, nodes.ToWei(10 * basics.Unit)}} {
		if _, err := e.Call(e.Client+"_setBalance", a.addr, "0x"+a.wei.Text(16)); err != nil {
			return fmt.Errorf("couldn't fund test account: %v", err)
		}
		if _, err := e.Call(e.Client+"_impersonateAccount", a.addr); err != nil {
			return fmt.Errorf("couldn't unlock test account: %v", err)
		}
	}
	e.Call("evm_mine")
	e.exchStart = e.Balance(e.exchAddr)
	e.Log("info", "Test chain ready", fmt.Sprintf("CastleVault contract at %s on a local %s node.", e.Contract, map[string]string{"anvil": "Anvil", "hardhat": "Hardhat"}[e.Client]), "")
	e.Log("info", "Your wallet has 2 test "+e.Cfg.Info.Ticker, "Lock some into a vault to start trading. Gas fees come out of your wallet, as on the real network.", "")
	return nil
}

// ------------------------------------------------------------------ on-chain vault

func (e *EthDemo) readVault() (nodes.EthChainVault, error) { return e.ReadVaultID(e.Vault.ID) }

func (e *EthDemo) vaultStatus() string {
	v := e.Vault
	if v == nil {
		return "none"
	}
	if v.closeTx != "" {
		switch e.Receipt(v.closeTx) {
		case 1:
			return "closed"
		case -1:
			v.closeTx, v.closeKind = "", ""
		default:
			return "closing"
		}
	}
	if v.exitTx != "" && e.Receipt(v.exitTx) == -1 {
		v.exitTx = ""
	}
	if e.Receipt(v.OpenTx) != 1 {
		return "funding"
	}
	if v.exitTx != "" {
		if e.Receipt(v.exitTx) != 1 {
			return "exit_pending"
		}
		cv, _ := e.readVault()
		if e.ChainTime() >= cv.ExitStart+e.Cfg.ExitDelay {
			return "ready"
		}
		return "exit_window"
	}
	return "open"
}

func (e *EthDemo) newState(label string, user, exch int64) *rules.EthState {
	v := e.Vault
	s := &rules.EthState{Index: len(v.States), Label: label, UserSats: user, ExchSats: exch, Height: e.Height()}
	d := e.StateDigest(v.ID, int64(s.Index), user)
	s.UserSig = nodes.SignDigest(e.userKey, d)
	s.ExchSig = nodes.SignDigest(e.exchKey, d)
	v.States = append(v.States, s)
	return s
}

func (e *EthDemo) StateCall(fn string, s *rules.EthState, userSig []byte) string {
	return nodes.Calldata(fn+"(uint256,uint64,uint256,(uint8,bytes32,bytes32),(uint8,bytes32,bytes32))",
		nodes.WordInt(e.Vault.ID), nodes.WordU(int64(s.Index)), nodes.WordInt(nodes.ToWei(s.UserSats)), nodes.SigWords(userSig), nodes.SigWords(s.ExchSig))
}

// ------------------------------------------------------------------ actions

func (e *EthDemo) Do(r talk.ActionReq) error {
	e.Mu.Lock()
	defer e.Mu.Unlock()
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
		return demoOrder(e, &e.TradeBook, r.Side, r.Sats) // wallet/both.go
	case "settle":
		return e.settle()
	case "exit":
		return e.requestExit(r.By)
	case "claim":
		return e.finalize()
	case "capacity":
		return e.addCapacity(r.Sats)
	case "cash":
		e.AddTestCash(e.Log)
		return nil
	case "steal":
		return e.steal()
	case "mode":
		return e.setMode(r.Mode)
	case "price":
		if err := basics.PriceOK(r.Price); err != nil {
			return err
		}
		e.Price = r.Price
		return nil
	case "watchtower":
		e.UserWT = r.On
		if r.On {
			e.Log("info", "Your watchtower is on", "It submits your newest signed state if an older one shows up during an exit.", "")
		} else {
			e.Log("warn", "Your watchtower is off", "Nobody will defend you if the exchange submits an old state during an exit.", "")
		}
		e.watchtower()
		return nil
	}
	return basics.UserErr("Unknown action.")
}

func (e *EthDemo) mine(n int, secs int64) error {
	if secs > 0 {
		// The time that's skipped has many blocks in it. What either side is
		// sending in during an exit gets into one of them, and so does the
		// answer to it: with one block for a whole day it would come too late.
		for i := 0; i < 4 && e.answering(); i++ {
			if _, err := e.Call("evm_mine"); err != nil {
				return err
			}
			e.watchtower()
		}
	}
	if err := e.EthEngine.Mine(n, secs); err != nil {
		return err
	}
	e.applyFunding()
	e.watchtower()
	return nil
}

func (e *EthDemo) faucet() error {
	info := &talk.TxInfo{Label: "Test faucet: 1 " + e.Cfg.Info.Ticker + " to your wallet", Path: "Ordinary " + e.Cfg.Info.Ticker + " transfer from a test account",
		Inputs: []talk.IO{{Label: "Test faucet account", Sats: basics.Unit, Ref: e.FaucetAddr}}, Outputs: []talk.IO{{Label: "Your wallet", Sats: basics.Unit, Ref: e.UserAddr}}}
	e.SendRaw(map[string]string{"from": e.FaucetAddr, "to": e.UserAddr, "value": "0x" + nodes.ToWei(basics.Unit).Text(16)},
		info, "Received 1 test "+e.Cfg.Info.Ticker, "Faucet payment refused")
	return nil
}

// addCapacity asks the exchange to lock its own ETH in the vault.
func (e *EthDemo) addCapacity(sats int64) error {
	v := e.Vault
	switch st := e.vaultStatus(); st {
	case "open":
	case "funding":
		return basics.UserErr("Your deposit hasn't confirmed yet. Mine a block first.")
	default:
		return basics.UserErr("Open a vault first, then ask for buying capacity.")
	}
	if e.Mode == "offline" {
		return basics.UserErr("The exchange is offline and can't lock anything.")
	}
	if v.fundTx != "" && !v.fundDone && e.Receipt(v.fundTx) == 0 {
		return basics.UserErr("The exchange's last deposit is still waiting for a block. Mine one, then ask for more.")
	}
	if sats < 100_000 || sats > 5*basics.Unit {
		return basics.UserErr("Ask for between 0.001 and 5 %s.", e.Cfg.Info.Ticker)
	}
	fee := rules.CapacityFee(sats)
	if fee > v.latest().UserSats {
		return basics.UserErr("The fee (%s) is more than your share of the vault.", e.Fmt(fee))
	}
	info := &talk.TxInfo{Label: "Exchange locks " + e.Fmt(sats) + " of buying capacity", Path: "fund(id): payable, exchange only, can be repeated",
		Script:  "fund(id)\nrequire(msg.sender == exchange)\nrequire(no exit in progress)\nexchangeDeposit += msg.value\namount += msg.value",
		Inputs:  []talk.IO{{Label: "Exchange wallet", Sats: sats, Ref: e.exchAddr}},
		Outputs: []talk.IO{{Label: "Vault #" + v.ID.String() + " (exchange's side)", Sats: sats, Ref: e.Contract}}}
	hash, err := e.Send(e.exchAddr, nodes.ToWei(sats), nodes.Calldata("fund(uint256)", nodes.WordInt(v.ID)), info,
		"The exchange is locking "+e.Fmt(sats)+" in your vault", "The exchange's deposit was refused")
	if err != nil {
		return nil
	}
	v.fundTx, v.fundAmt, v.fundDone = hash, sats, false
	e.Log("info", "Mine a block to confirm the exchange's deposit",
		fmt.Sprintf("Once it confirms, you'll both sign a new state that adds the capacity and charges the %s fee (0.2%%) from your share.", e.Fmt(fee)), "")
	return nil
}

// applyFunding signs the new state once the exchange's deposit confirms.
func (e *EthDemo) applyFunding() {
	v := e.Vault
	if v == nil || v.fundTx == "" || v.fundDone {
		return
	}
	switch e.Receipt(v.fundTx) {
	case 1:
		v.fundDone = true
		v.exchDeposit += v.fundAmt
		v.amount += v.fundAmt
		fee := rules.CapacityFee(v.fundAmt)
		l := v.latest()
		s := e.newState(fmt.Sprintf("Exchange locked %s (fee %s)", e.Fmt(v.fundAmt), e.Fmt(fee)), l.UserSats-fee, l.ExchSats+v.fundAmt+fee)
		e.Log("sign", fmt.Sprintf("You both signed state #%d: the exchange's %s is in the vault", s.Index, e.Fmt(v.fundAmt)),
			fmt.Sprintf("You can now buy up to %s from the exchange. The %s fee came out of your share.", e.Fmt(s.ExchSats), e.Fmt(fee)), "")
	case -1:
		v.fundTx = ""
	}
}

func (e *EthDemo) lock(sats int64) error {
	if e.Vault != nil && e.Vault.closeTx == "" {
		return basics.UserErr("You already have an open vault. Settle or exit it first.")
	}
	if sats < 100_000 {
		return basics.UserErr("Lock at least 0.001 %s.", e.Cfg.Info.Ticker)
	}
	bal := nodes.FromWei(e.Balance(e.UserAddr))
	if sats+100_000 > bal {
		return basics.UserErr("Your wallet holds %s, and you need a little extra for gas.", e.Fmt(bal))
	}
	b, err := e.EthCall(nodes.Calldata("nextId()"))
	if err != nil || len(b) < 32 {
		return errors.New("couldn't read the next vault number")
	}
	id := new(big.Int).SetBytes(b[:32])
	info := &talk.TxInfo{Label: "Lock " + e.Fmt(sats) + " into vault #" + id.String(),
		Path:   "open(exchange, exitDelay): payable",
		Script: fmt.Sprintf("open(exchange = %s, exitDelay = %d seconds)\nrequire(msg.value > 0)", e.exchAddr, e.Cfg.ExitDelay),
		Inputs: []talk.IO{{Label: "Your wallet", Sats: sats, Ref: e.UserAddr}}, Outputs: []talk.IO{{Label: "Vault #" + id.String() + " in the CastleVault contract", Sats: sats, Ref: e.Contract}}}
	hash, err := e.Send(e.UserAddr, nodes.ToWei(sats), nodes.Calldata("open(address,uint64)", nodes.WordAddr(e.exchAddr), nodes.WordU(e.Cfg.ExitDelay)),
		info, "Locked "+e.Fmt(sats)+" into vault #"+id.String(), "Vault deposit refused")
	if err != nil {
		return nil
	}
	e.Vault = &ethVault{ID: id, amount: sats, userDeposit: sats, OpenTx: hash, exchLast: -1, userLast: -1}
	e.newState("Opening balance", sats, 0)
	e.Log("sign", "You and the exchange signed state #0: you own the whole vault",
		"On "+e.Cfg.Info.Name+" both sides sign every state, and the contract always prefers the newest one.", "")
	return nil
}

func (e *EthDemo) lockTrade()   { e.Mu.Lock() }
func (e *EthDemo) unlockTrade() { e.Mu.Unlock() }

func (e *EthDemo) tradeReady() error {
	if !e.Ready {
		return basics.UserErr("The %s test chain is still starting up.", e.Cfg.Info.Name)
	}
	return nil
}

// canTrade checks that an order of this size can go into the vault now. It
// doesn't look at cash: orders pay with cash, swaps pay with another coin.
func (e *EthDemo) canTrade(side string, sats int64) error {
	v := e.Vault
	switch st := e.vaultStatus(); st {
	case "open":
	case "funding":
		return basics.UserErr("Your %s deposit hasn't confirmed yet. Mine a block first.", e.Cfg.Info.Ticker)
	case "none", "closed", "closing":
		return basics.UserErr("Lock %s into a vault before trading.", e.Cfg.Info.Ticker)
	default:
		return basics.UserErr("%s trading is frozen while an exit is in progress.", e.Cfg.Info.Ticker)
	}
	if e.Mode == "offline" {
		return basics.UserErr("The exchange is offline and isn't accepting %s orders.", e.Cfg.Info.Ticker)
	}
	if sats <= 0 {
		return basics.UserErr("Enter an amount above zero.")
	}
	l := v.latest()
	switch side {
	case "sell":
		if sats > l.UserSats {
			return basics.UserErr("You only have %s in the vault to sell.", e.Fmt(l.UserSats))
		}
	case "buy":
		if sats > l.ExchSats {
			if v.exchDeposit == 0 {
				return basics.UserErr("You can only buy back %s sold from this vault (%s). Ask the exchange to lock buying capacity to buy more.", e.Cfg.Info.Ticker, e.Fmt(l.ExchSats))
			}
			return basics.UserErr("The exchange's side of the vault holds %s, so that's the most you can buy. Ask for more buying capacity to buy more.", e.Fmt(l.ExchSats))
		}
	default:
		return basics.UserErr("Unknown order side.")
	}
	return nil
}

// recordTrade signs the new state for an order canTrade accepted.
func (e *EthDemo) recordTrade(side string, sats int64, label string) {
	l := e.Vault.latest()
	user, exch := l.UserSats-sats, l.ExchSats+sats
	if side == "buy" {
		user, exch = l.UserSats+sats, l.ExchSats-sats
	}
	s := e.newState(label, user, exch)
	e.Log("sign", fmt.Sprintf("You signed state #%d with the order; the exchange signed it on the fill", s.Index),
		fmt.Sprintf("Yours: %s, owed to buyers: %s. State #%d now replaces every earlier state.", e.Fmt(user), e.Fmt(exch), s.Index), "")
}

func (e *EthDemo) payoutIO(user, exch int64) []talk.IO {
	var out []talk.IO
	if user > 0 {
		out = append(out, talk.IO{Label: "Your wallet", Sats: user, Ref: e.UserAddr})
	}
	if exch > 0 {
		out = append(out, talk.IO{Label: "Exchange wallet", Sats: exch, Ref: e.exchAddr})
	}
	return out
}

func (e *EthDemo) settle() error {
	v := e.Vault
	if st := e.vaultStatus(); st != "open" {
		if st == "funding" {
			return basics.UserErr("Your deposit hasn't confirmed yet. Mine a block first.")
		}
		return basics.UserErr("There's no open vault to settle.")
	}
	switch e.Mode {
	case "offline":
		e.Log("warn", "Settlement request got no answer", "The exchange is offline. Use Request exit to get your coins back without it.", "")
		return nil
	case "malicious":
		e.Log("warn", "The exchange refused to settle", "Your route now is Request exit, which starts the 24-hour window.", "")
		return nil
	}
	l := v.latest()
	info := &talk.TxInfo{Label: fmt.Sprintf("Cooperative settlement of state #%d", l.Index), Path: "settle(): both signatures on the latest state",
		Script: "settle(id, nonce, userAmount, userSig, exchangeSig)\nrequire(no exit in progress)\n" + nodes.RuleSig,
		Inputs: []talk.IO{{Label: "Vault #" + v.ID.String(), Sats: v.amount, Ref: e.Contract}}, Outputs: e.payoutIO(l.UserSats, l.ExchSats)}
	// Both sign the separate settle message now, for the latest state only.
	d := e.SettleDigest(v.ID, int64(l.Index), l.UserSats)
	settle := &rules.EthState{Index: l.Index, UserSats: l.UserSats, ExchSig: nodes.SignDigest(e.exchKey, d)}
	if hash, err := e.Send(e.UserAddr, nil, e.StateCall("settle", settle, nodes.SignDigest(e.userKey, d)), info,
		"Settled: your share is on its way back", "Settlement refused"); err == nil {
		v.closeTx, v.closeKind = hash, "settled"
	}
	return nil
}

func (e *EthDemo) requestExit(by string) error {
	v := e.Vault
	st := e.vaultStatus()
	if st == "funding" {
		return basics.UserErr("Your deposit hasn't confirmed yet. Mine a block first.")
	}
	if st != "open" {
		return basics.UserErr("There's no open vault to exit.")
	}
	from, who := e.UserAddr, "You"
	if by == "exchange" {
		from, who = e.exchAddr, "The exchange"
	}
	info := &talk.TxInfo{Label: "Exit request (" + strings.ToLower(who) + ")", Path: "requestExit(): starts the 24-hour window",
		Script: "requestExit(id)\nrequire(msg.sender == user || msg.sender == exchange)\nexitStart = block.timestamp",
		Inputs: []talk.IO{{Label: "Vault #" + v.ID.String(), Sats: v.amount, Ref: e.Contract}}}
	if hash, err := e.Send(from, nil, nodes.Calldata("requestExit(uint256)", nodes.WordInt(v.ID)), info,
		who+" requested an exit", "Exit request refused"); err == nil {
		v.exitTx = hash
		e.Log("info", "The 24-hour window starts once this confirms",
			"During it, anyone can submit a state both sides signed, and only a newer state can replace an older one. After it, anyone can pay the vault out.", "")
	}
	return nil
}

func (e *EthDemo) finalize() error {
	v := e.Vault
	if v == nil || v.exitTx == "" {
		return basics.UserErr("Request an exit first. The payout only works after the exit window.")
	}
	if v.closeTx != "" {
		return basics.UserErr("This vault is already closed.")
	}
	cv, _ := e.readVault()
	user := v.userDeposit
	if cv.HasBest {
		user = cv.BestUser
	}
	info := &talk.TxInfo{Label: "Pay out after the exit window", Path: "finalize(): newest submitted state, or everything to you if none",
		Script: "finalize(id)\nrequire(block.timestamp >= exitStart + exitDelay)  // else \"the exit window is still running\"\nuserAmount = hasBest ? bestUser : userDeposit   // no state: each side gets its deposit back",
		Inputs: []talk.IO{{Label: "Vault #" + v.ID.String(), Sats: v.amount, Ref: e.Contract}}, Outputs: e.payoutIO(user, v.amount-user)}
	if hash, err := e.Send(e.UserAddr, nil, nodes.Calldata("finalize(uint256)", nodes.WordInt(v.ID)), info,
		"The vault paid out after the window", "Payout refused"); err == nil {
		v.closeTx, v.closeKind = hash, "finalized"
		if !cv.HasBest {
			switch l := v.latest(); {
			case l.UserSats < v.userDeposit:
				e.Log("warn", "Nobody submitted a state, so you kept "+e.Cfg.Info.Ticker+" you had sold",
					"The exchange missed its window. This is why a real exchange must watch for exits around the clock.", "")
			case l.UserSats > v.userDeposit:
				e.Log("warn", "Nobody submitted a state, so the "+e.Cfg.Info.Ticker+" you bought went back to the exchange",
					"With no state submitted, each side gets its own deposit back. Your watchtower would have submitted your latest state.", "")
			}
		}
	}
	return nil
}

func (e *EthDemo) steal() error {
	v := e.Vault
	if v == nil || v.closeTx != "" {
		return basics.UserErr("Open a vault first so the exchange has something to try to take.")
	}
	fake := &rules.EthState{Index: len(v.States), UserSats: 0, ExchSats: v.amount}
	fake.ExchSig = nodes.SignDigest(e.exchKey, e.StateDigest(v.ID, int64(fake.Index), 0))
	fn := "settle"
	if v.exitTx != "" {
		fn = "submitState"
	}
	info := &talk.TxInfo{Label: "Exchange tries to take the vault", Path: fn + "(): a state paying the exchange everything, signed only by the exchange",
		Script: nodes.RuleSig, Inputs: []talk.IO{{Label: "Vault #" + v.ID.String(), Sats: v.amount, Ref: e.Contract}}}
	e.Send(e.exchAddr, nil, e.StateCall(fn, fake, fake.ExchSig), info, "The exchange took the vault", "The exchange tried to take your coins alone")
	return nil
}

func (e *EthDemo) setMode(m string) error {
	switch m {
	case "honest":
		e.Log("info", "Exchange is online and honest", "", "")
	case "offline":
		e.Log("warn", "Exchange went offline", "It won't sign settlements or answer exits.", "")
	case "malicious":
		e.Log("warn", "Exchange turned malicious", "It refuses to settle, and during an exit it submits whichever signed state pays it most.", "")
	default:
		return basics.UserErr("Unknown exchange mode.")
	}
	e.Mode = m
	e.watchtower()
	return nil
}

func (e *EthDemo) submit(by string, s *rules.EthState) string {
	v := e.Vault
	from, who := e.exchAddr, "Exchange"
	if by == "user" {
		from, who = e.UserAddr, "Your watchtower"
	}
	info := &talk.TxInfo{Label: fmt.Sprintf("%s submits state #%d", who, s.Index),
		Path:   "submitState(): only a newer state can replace an older one",
		Script: "submitState(id, nonce, userAmount, userSig, exchangeSig)\nrequire(inside the exit window)\nrequire(nonce > bestNonce)  // else \"a newer state was already submitted\"\n" + nodes.RuleSig,
		Inputs: []talk.IO{{Label: "Vault #" + v.ID.String(), Sats: v.amount, Ref: e.Contract}}}
	title := fmt.Sprintf("%s submitted state #%d", who, s.Index)
	if by == "exchange" && s != v.latest() {
		title = fmt.Sprintf("Malicious exchange submitted an OLD state (#%d, not #%d)", s.Index, v.latest().Index)
	}
	hash, _ := e.Send(from, nil, e.StateCall("submitState", s, s.UserSig), info, title, who+"'s state was refused")
	return hash
}

// answering says whether a state is on its way into a vault that's being left.
func (e *EthDemo) answering() bool {
	v := e.Vault
	if v == nil || v.exitTx == "" || v.closeTx != "" {
		return false
	}
	return v.exchPend != "" && e.Receipt(v.exchPend) == 0 || v.userPend != "" && e.Receipt(v.userPend) == 0
}

// watchtower: both sides react to an exit in progress.
func (e *EthDemo) watchtower() {
	v := e.Vault
	if v == nil || v.exitTx == "" || v.closeTx != "" || e.Receipt(v.exitTx) != 1 {
		return
	}
	cv, err := e.readVault()
	if err != nil || cv.Closed || e.ChainTime() >= cv.ExitStart+e.Cfg.ExitDelay {
		return
	}
	latest := v.latest()
	if e.Mode != "offline" {
		pick := latest
		if e.Mode == "malicious" {
			for _, st := range v.States {
				if st.ExchSats > pick.ExchSats {
					pick = st
				}
			}
		}
		busy := v.exchPend != "" && e.Receipt(v.exchPend) == 0
		if !busy && v.exchLast != pick.Index && (!cv.HasBest || int64(pick.Index) > cv.BestNonce) {
			v.exchLast = pick.Index
			v.exchPend = e.submit("exchange", pick)
		}
	}
	busy := v.userPend != "" && e.Receipt(v.userPend) == 0
	exchCovering := v.exchPend != "" && e.Receipt(v.exchPend) == 0 && v.exchLast >= latest.Index
	if e.UserWT && !busy && !exchCovering && v.userLast != latest.Index {
		switch {
		case cv.HasBest && cv.BestNonce < int64(latest.Index):
			e.Log("warn", fmt.Sprintf("Your watchtower spotted an old state (#%d) in the window", cv.BestNonce),
				fmt.Sprintf("It's submitting state #%d, which both sides signed later. The contract will replace the old one.", latest.Index), "")
			v.userLast = latest.Index
			v.userPend = e.submit("user", latest)
		case !cv.HasBest && latest.UserSats <= v.userDeposit && v.exchPend != "" && e.Receipt(v.exchPend) == 0:
			// The exchange's submission is in the next block: answered then.
		case rules.Needs(cv, latest.Index, latest.UserSats, rules.LeastFor(v.States)):
			why := "Without it, the exchange could send in an older one that pays you less at the last moment, too late for an answer."
			if latest.UserSats > v.userDeposit {
				why = fmt.Sprintf("Without it, each side would just get its deposit back and you'd lose the %s you bought.", e.Fmt(latest.UserSats-v.userDeposit))
			}
			e.Log("info", "Your watchtower is submitting your latest state", why, "")
			v.userLast = latest.Index
			v.userPend = e.submit("user", latest)
		}
	}
}

// ------------------------------------------------------------------ snapshot

func (e *EthDemo) Snapshot() talk.Snapshot {
	e.Mu.Lock()
	defer e.Mu.Unlock()
	s := talk.Snapshot{Chain: e.Cfg.Info, Available: e.Available, Unavailable: e.Unavailable,
		Ready: e.Ready, Progress: e.Progress, InitErr: e.InitErr, Price: e.Price, Mode: e.Mode,
		CashCents: e.Acct.Cash(), Events: e.Shown(), Watchtower: e.UserWT, HasUserWT: true}
	if !e.Ready {
		return s
	}
	s.Height = e.Height()
	now := e.ChainTime()
	s.ChainTime = time.Unix(now, 0).UTC().Format("2 Jan 15:04 UTC")
	if r, err := e.Call("eth_getBlockByNumber", "pending", false); err == nil {
		var b struct {
			Transactions []string `json:"transactions"`
		}
		json.Unmarshal(r, &b)
		s.Mempool = len(b.Transactions)
	}
	s.WalletSats = nodes.FromWei(e.Balance(e.UserAddr))
	shown := e.KeyShown(e.UserAddr)
	s.KeyShown = &shown
	s.ExchSats = nodes.FromWei(new(big.Int).Sub(e.Balance(e.exchAddr), e.exchStart))
	for _, t := range e.Txs {
		if t.Status == "mempool" {
			e.Receipt(t.Txid)
		}
		s.Txs = append(s.Txs, t)
	}
	sort.Slice(s.Txs, func(i, j int) bool { return s.Txs[i].Seq > s.Txs[j].Seq })

	if v := e.Vault; v != nil {
		vv := &talk.VaultView{Status: e.vaultStatus(), Locked: v.amount, ExitSent: v.exitTx != "", BestState: -1, PublishedState: -1,
			CloseTxid: v.closeTx, CloseKind: v.closeKind, ClockTotal: e.Cfg.ExitDelay, Address: e.Contract + " (vault #" + v.ID.String() + ")",
			Scripts: []talk.Labelled{
				{Label: "Settle now: both signatures on the same state", Text: "settle(id, nonce, userAmount, userSig, exchangeSig)\n" + nodes.RuleSig},
				{Label: "During the 24-hour exit window", Text: "submitState(...)\nrequire(nonce > bestNonce)   // only a newer state wins"},
				{Label: "After the window", Text: "finalize(id)\npays the newest submitted state, or refunds each side its own deposit if nobody submitted one"},
				{Label: "Buying capacity", Text: "fund(id)   // exchange only, once\nlocks the exchange's coins in the vault so you can buy from it"},
			}}
		l := v.latest()
		vv.UserSats, vv.ExchSats = l.UserSats, l.ExchSats
		vv.UserDeposit, vv.ExchDeposit = v.userDeposit, v.exchDeposit
		vv.FundPending = v.fundTx != "" && !v.fundDone
		vv.Locked = v.amount
		for _, st := range v.States {
			vv.States = append(vv.States, talk.StateView{Index: st.Index, Label: st.Label, UserSats: st.UserSats, ExchSats: st.ExchSats, Height: st.Height})
		}
		if v.exitTx != "" && e.Receipt(v.exitTx) == 1 {
			if cv, err := e.readVault(); err == nil && cv.ExitStart > 0 {
				vv.ClockStarted = true
				done := now - cv.ExitStart
				if done > e.Cfg.ExitDelay {
					done = e.Cfg.ExitDelay
				}
				vv.ClockDone = done
				vv.ClockReady = done >= e.Cfg.ExitDelay
				if cv.HasBest {
					vv.BestState = int(cv.BestNonce)
				}
			}
		}
		s.Vault = vv
	}
	return s
}
