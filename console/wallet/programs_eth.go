package wallet

// Ethereum in the three separate programs: node check, the exchange's admin
// view, and the adapter that lets the usual page drive the wallet's ETH.

import (
	"fmt"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
)

// evmPage is the page's view of an EVM chain, Solana or a network's dollars
// (wallet/page_engine.go).
type evmPage struct {
	*WalletEngine
	lastNote string // public test networks: the last setup note shown
}

func (e *evmPage) height() int64 { return e.w.EVM[e.ID].C.Height() }
func (e *evmPage) public() bool  { return e.Coin.Public }

func (e *evmPage) soon() string {
	return map[bool]string{true: "It confirms in the next block, in a few seconds", false: "Mine a block to confirm it"}[e.Coin.Public]
}

func (e *evmPage) starters() string { return e.soon() }

func (e *evmPage) faucet() (string, error) {
	if basics.IsUSD(e.ID) {
		return "", basics.UserErr("Dollars come from your money on the exchange: move some in.")
	}
	if !e.Coin.Public {
		return "Received 1 test " + e.Coin.Ticker, door.Call(e.Chains, "/faucet", talk.FaucetReq{Chain: e.ID, Addr: e.w.EVM[e.ID].Addr, Sats: basics.Unit}, nil)
	}
	bal := e.w.EthBalance(e.ID)
	if bal <= 0 {
		return "", basics.UserErr("Nothing has arrived at %s yet. Coins from a faucet show up in a block or two (a few seconds).", e.w.EthAddress(e.ID))
	}
	return "Your address holds " + e.coins(bal), nil
}

func (e *evmPage) mine(r talk.ActionReq) (string, error) {
	return "Moved the " + e.Coin.Name + " test chain forward", door.Call(e.Chains, "/mine", talk.MineReq{Chain: basics.NetOf(e.ID), N: r.N, Secs: r.Secs}, nil)
}

func (e *evmPage) lock(r talk.ActionReq) (string, error) {
	into := map[bool]string{true: " into a quantum-resistant vault"}[r.PQ]
	return "Locked " + e.coins(r.Sats) + into + ". " + e.soon() + "; your wallet then agrees state #0 with the exchange", e.w.EthOpen(e.ID, r.Sats, r.PQ)
}

func (e *evmPage) own(talk.ActionReq) (string, error, bool) { return "", nil, false }

// nodeDown is the page's note while a network's node doesn't answer.
func nodeDown(name string, old time.Duration) string {
	ago := "a moment ago"
	if m := int(old.Minutes()); m == 1 {
		ago = "a minute ago"
	} else if m > 1 {
		ago = fmt.Sprintf("%d minutes ago", m)
	}
	return name + "'s node isn't answering. This is how things were " + ago + "; your wallet keeps trying"
}

// Warm asks a public node what Snapshot is about to need, all at once and
// without holding the wallet's lock, so a slow node doesn't hold up anything
// else. Snapshot then finds the answers in the cache.
func (e *evmPage) Warm() {
	we := e.w.EVM[e.ID]
	if !we.C.Public {
		return
	}
	reads := []func(){
		func() { we.C.ChainTime() },
		func() { we.C.CoinsOf(we.Addr) },
		func() { we.C.KeyShown(we.Addr) },
	}
	e.w.Mu.Lock()
	if v := we.Vault; v != nil {
		reads = append(reads, we.Cv(v).VaultLook(v.ID))
	}
	e.w.Mu.Unlock()
	basics.AllAtOnce(reads)
}

func (e *evmPage) look() (out talk.Snapshot) {
	e.Warm()
	s := e.w.bothSnapshot(e.ID, e.Coin, e.Coin.Public) // wallet/both.go
	e.w.Mu.Lock()
	defer e.w.Mu.Unlock()
	e.w.bothLocked(&s, e.ID)
	we := e.w.EVM[e.ID]
	c := we.C
	for _, n := range []*nodes.EthEngine{we.C, we.Q} {
		n := n
		n.Reads().ForPage(true)
		defer func() {
			if at := n.Reads().ForPage(false); !at.IsZero() && out.NodeDown == "" {
				out.NodeDown = nodeDown(e.Coin.Name, time.Since(at))
			}
		}()
	}
	s.Height = c.Height()
	now := c.ChainTime()
	s.ChainTime = time.Unix(now, 0).UTC().Format("2 Jan 15:04 UTC")
	s.WalletSats = c.Coins(we.Addr)
	shown := c.KeyShown(we.Addr)
	s.KeyShown = &shown
	s.PQReady = we.pqReady()
	s.Mempool = we.ownWaiting("")
	if e.Coin.Public || basics.IsUSD(e.ID) {
		s.ReceiveAddr = we.Addr
	}
	if e.Coin.Public {
		if we.SetupNote != "" && we.SetupNote != e.lastNote {
			e.Add(s.Height, "info", "Setting up "+e.Coin.Name, we.SetupNote, "")
		}
		e.lastNote = we.SetupNote
	}
	v := we.Vault
	if v == nil {
		s.Events = e.Shown()
		return s
	}
	e.news(s.Height, v.held())
	s.Events = e.Shown()
	c = we.Cv(v)
	cv, _ := c.ReadVaultID(v.ID)
	vv := &talk.VaultView{Locked: cv.Amount, BestState: -1, PublishedState: -1, ClockTotal: we.Delay, States: []talk.StateView{},
		UserDeposit: cv.UserDep, ExchDeposit: cv.ExchDep, FundPending: v.CapPending, ExitSent: cv.ExitStart != 0,
		Address: c.Contract + " (vault #" + v.ID.String() + ")", CloseKind: v.Closed, CloseTxid: v.CloseTx,
		Scripts: []talk.Labelled{
			{Label: "Settle now: both sign a separate settle message for the latest state", Text: "settle(id, nonce, userAmount, userSig, exchangeSig)\nsignatures are on settleHash(...), not on a trade state\n" + nodes.RuleSig},
			{Label: "During the " + nodes.DurText(we.Delay) + " exit window", Text: "submitState(...)\nrequire(nonce > bestNonce)   // only a newer state wins"},
			{Label: "After the window", Text: "finalize(id)\npays the newest submitted state, or refunds each side its own deposit if nobody submitted one"},
		}}
	if c.Sol != nil {
		at, _ := nodes.SolVaultOf(v.ID)
		if len(v.States) == 0 { // not in a block yet: the address may still change
			vv.Address = c.Contract + " (the program; the vault gets its own address here once it is in a block)"
		} else {
			vv.Address = at.String() + " (program " + c.Contract + ")"
		}
		rule := "a signature check from each side right before this step\n(Solana's own Ed25519 program), on this vault, this number and this split"
		vv.Scripts = []talk.Labelled{
			{Label: "Settle now: both sign a separate settle message for the latest state", Text: "settle(vault, nonce, userAmount)\n" + rule},
			{Label: "During the " + nodes.DurText(we.Delay) + " exit window", Text: "submitState(vault, nonce, userAmount)\n" + rule + "\nrequire(nonce > bestNonce)   // only a newer state wins"},
			{Label: "After the window", Text: "finalize(vault)\npays the newest submitted state, or refunds each side its own deposit if nobody submitted one"},
		}
	}
	if p := v.PQ; p != nil {
		vv.Address = c.Contract + " (quantum-resistant vault #" + v.ID.String() + ")"
		vv.PQ = &talk.PQView{Used: p.Book.Next, TheirUsed: p.TheirMax + 1, Total: rules.PQExitPage}
		pqRule := "each signature is a one-time hash-based signature (WOTS+ in a Merkle tree, keccak256),\nchecked against the 32-byte key of each side's book of 1,024 one-time keys"
		vv.Scripts = []talk.Labelled{
			{Label: "Settle now: both sign a separate settle message for the latest state", Text: "settle(id, nonce, userAmount, userSig, exchangeSig)\n" + pqRule},
			{Label: "Start the exit window", Text: "requestExit(id, byExchange, sig)\nsig: a one-time signature on exitHash(id) from your book (or the exchange's)"},
			{Label: "During the " + nodes.DurText(we.Delay) + " exit window", Text: "submitState(id, nonce, userAmount, userSig, exchangeSig)\nrequire(nonce > bestNonce)   // only a newer state wins"},
			{Label: "After the window", Text: "finalize(id)\npays the newest submitted state, or refunds each side its own deposit if nobody submitted one\npayouts go to the ordinary addresses that opened and funded the vault"},
		}
	}
	if len(v.States) > 0 {
		l := v.Latest()
		vv.UserSats, vv.ExchSats = l.UserSats, l.ExchSats
	} else {
		vv.UserSats = cv.Amount
	}
	for _, st := range v.States {
		vv.States = append(vv.States, talk.StateView{Index: st.Index, Label: st.Label, UserSats: st.UserSats, ExchSats: st.ExchSats})
	}
	if cv.ExitStart != 0 {
		vv.ClockStarted = true
		done := now - cv.ExitStart
		if done > we.Delay {
			done = we.Delay
		}
		vv.ClockDone, vv.ClockReady = done, done >= we.Delay
		if cv.HasBest {
			vv.BestState = int(cv.BestNonce)
		}
	}
	switch {
	case cv.Closed || (v.CloseTx != "" && c.Receipt(v.CloseTx) == 1):
		vv.Status = "closed"
		if vv.CloseKind == "" {
			vv.CloseKind = "finalized"
		}
	case v.CloseTx != "":
		vv.Status = "closing"
	case v.OpenTx != "found" && c.Receipt(v.OpenTx) != 1 && !we.holds(v):
		vv.Status = "funding"
	case v.ExitTx != "" && cv.ExitStart == 0:
		vv.Status = "exit_pending"
	case cv.ExitStart != 0 && vv.ClockReady:
		vv.Status = "ready"
	case cv.ExitStart != 0:
		vv.Status = "exit_window"
	case len(v.States) == 0:
		v.mined = true
		vv.Status, vv.Waiting = "agreeing", v.opening()
	case v.CapPending:
		vv.Status = "funding"
	default:
		vv.Status = "open"
	}
	switch {
	case vv.Status == "funding" && len(v.States) == 0:
		s.Mempool = we.ownWaiting(v.OpenTx)
	case vv.Status == "exit_pending":
		s.Mempool = we.ownWaiting(v.ExitTx)
	case vv.Status == "closing":
		s.Mempool = we.ownWaiting(v.CloseTx)
	}
	s.Vault = vv
	return s
}

// opening says why a vault whose deposit is in a block can't be used yet.
func (v *WEthVault) opening() string {
	switch {
	case v.ExchFault != "":
		return "Not trading: " + basics.Dot(v.ExchFault) + " Request an exit to get your deposit back."
	case v.Wait != nil && v.Wait.Why != "":
		return "The exchange hasn't signed the opening balance yet: " + basics.Dot(v.Wait.Why) + " Your wallet keeps asking."
	case v.OpenWhy != "":
		return v.OpenWhy
	}
	if v.mined {
		return "Your deposit is in a block. Your wallet and the exchange are signing the opening balance."
	}
	return "Your deposit hasn't confirmed yet: it needs a block first."
}

// ownWaiting counts the wallet's own transactions on this chain that aren't
// in a block yet: those sent since the program started, and the one the vault
// is waiting for (w.mu held).
func (we *WEth) ownWaiting(vaultTx string) int {
	seen := map[string]bool{}
	if vaultTx != "" {
		seen[vaultTx] = true
	}
	for _, c := range []*nodes.EthEngine{we.C, we.Q} {
		for hash, t := range c.Txs {
			if t.Status == "mempool" && c.Receipt(hash) == 0 {
				c.Lost(hash) // sent again if the network dropped it
				seen[hash] = true
			}
		}
	}
	return len(seen)
}
