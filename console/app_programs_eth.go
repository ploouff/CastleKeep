package main

// Ethereum in the three separate programs: node check, the exchange's admin
// view, and the adapter that lets the usual page drive the wallet's ETH.

import (
	"bytes"
	http "castlekeep-console/nethttp"
	"encoding/json"
	"fmt"
	"sort"
	"time"
)

// ethNodeUp reports whether an Ethereum node answers at url.
func ethNodeUp(url string) bool {
	c := http.Client{Timeout: 3 * time.Second}
	r, err := c.Post(url, "application/json", bytes.NewReader([]byte(`{"jsonrpc":"2.0","id":1,"method":"eth_chainId","params":[]}`)))
	if err != nil {
		return false
	}
	defer r.Body.Close()
	var out struct{ Result string }
	return json.NewDecoder(r.Body).Decode(&out) == nil && out.Result != ""
}

// ethAdminView adds the EVM chains to the admin page's data (x.mu held).
func (x *Exchange) ethAdminView(out *XStateResp) {
	for _, xe := range x.evm {
		x.evmAdminView(xe, out)
	}
	sort.Slice(out.Vaults, func(i, j int) bool { return out.Vaults[i].ID < out.Vaults[j].ID })
}

func (x *Exchange) evmAdminView(xe *xEth, out *XStateResp) {
	cv := XChainView{ID: xe.id, Ticker: xe.ticker, Mode: xe.mode, Price: xe.price, Wallet: xe.c.coins(xe.addr),
		Name: evmName(xe.id), Color: evmColor(xe.id), Badge: evmBadge(xe.id), Note: xe.setupNote}
	if xe.c.public {
		c, _ := evmByID(xe.id)
		cv.Name, cv.Address, cv.Explorer, cv.Faucet = c.netName(), xe.addr, c.Explorer, faucetFor[xe.id]
	}
	out.Chains = append(out.Chains, cv)
	for id, v := range xe.vaults {
		if len(v.states) == 0 {
			continue
		}
		st := "open"
		if v.closed {
			st = "closed"
		} else if v.exiting {
			st = "exiting"
		} else if v.settling {
			st = "settling"
		}
		l := v.latest()
		out.Vaults = append(out.Vaults, XVaultView{xe.id + "-" + vaultLabel(xe.id, id), v.account, xe.id, st, l.UserSats, l.ExchSats, len(v.states), lastOf(v.events, 3)})
	}
}

// evmPage is the page's view of an EVM chain, Solana or a network's dollars
// (app_page_engine.go).
type evmPage struct {
	*walletEngine
	lastNote string // public test networks: the last setup note shown
}

func (e *evmPage) height() int64 { return e.w.evm[e.id].c.height() }
func (e *evmPage) public() bool  { return e.info.Public }

func (e *evmPage) soon() string {
	return map[bool]string{true: "It confirms in the next block, in a few seconds", false: "Mine a block to confirm it"}[e.info.Public]
}

func (e *evmPage) starters() string { return e.soon() }

func (e *evmPage) faucet() (string, error) {
	if isUSD(e.id) {
		return "", userErr("Dollars come from your money on the exchange: move some in.")
	}
	if !e.info.Public {
		return "Received 1 test " + e.info.Ticker, call(e.chains, "/faucet", FaucetReq{Chain: e.id, Addr: e.w.evm[e.id].addr, Sats: unit}, nil)
	}
	bal := e.w.EthBalance(e.id)
	if bal <= 0 {
		return "", userErr("Nothing has arrived at %s yet. Coins from a faucet show up in a block or two (a few seconds).", e.w.EthAddress(e.id))
	}
	return "Your address holds " + e.coins(bal), nil
}

func (e *evmPage) mine(r ActionReq) (string, error) {
	return "Moved the " + e.info.Name + " test chain forward", call(e.chains, "/mine", MineReq{Chain: netOf(e.id), N: r.N, Secs: r.Secs}, nil)
}

func (e *evmPage) lock(r ActionReq) (string, error) {
	into := map[bool]string{true: " into a quantum-resistant vault"}[r.PQ]
	return "Locked " + e.coins(r.Sats) + into + ". " + e.soon() + "; your wallet then agrees state #0 with the exchange", e.w.EthOpen(e.id, r.Sats, r.PQ)
}

func (e *evmPage) own(ActionReq) (string, error, bool) { return "", nil, false }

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

// warm asks a public node what Snapshot is about to need, all at once and
// without holding the wallet's lock, so a slow node doesn't hold up anything
// else. Snapshot then finds the answers in the cache.
func (e *evmPage) warm() {
	we := e.w.evm[e.id]
	if !we.c.public {
		return
	}
	reads := []func(){
		func() { we.c.chainTime() },
		func() { we.c.coinsOf(we.addr) },
		func() { we.c.keyShown(we.addr) },
	}
	e.w.mu.Lock()
	if v := we.vault; v != nil {
		reads = append(reads, we.cv(v).vaultLook(v.id))
	}
	e.w.mu.Unlock()
	allAtOnce(reads)
}

func (e *evmPage) look() (out Snapshot) {
	e.warm()
	s := e.w.bothSnapshot(e.id, e.info, e.info.Public) // wallet_both.go
	e.w.mu.Lock()
	defer e.w.mu.Unlock()
	e.w.bothLocked(&s, e.id)
	we := e.w.evm[e.id]
	c := we.c
	for _, n := range []*EthEngine{we.c, we.q} {
		n := n
		n.reads().forPage(true)
		defer func() {
			if at := n.reads().forPage(false); !at.IsZero() && out.NodeDown == "" {
				out.NodeDown = nodeDown(e.info.Name, time.Since(at))
			}
		}()
	}
	s.Height = c.height()
	now := c.chainTime()
	s.ChainTime = time.Unix(now, 0).UTC().Format("2 Jan 15:04 UTC")
	s.WalletSats = c.coins(we.addr)
	shown := c.keyShown(we.addr)
	s.KeyShown = &shown
	s.PQReady = we.pqReady()
	s.Mempool = we.ownWaiting("")
	if e.info.Public || isUSD(e.id) {
		s.ReceiveAddr = we.addr
	}
	if e.info.Public {
		if we.setupNote != "" && we.setupNote != e.lastNote {
			e.add(s.Height, "info", "Setting up "+e.info.Name, we.setupNote, "")
		}
		e.lastNote = we.setupNote
	}
	v := we.vault
	if v == nil {
		s.Events = e.shown()
		return s
	}
	e.news(s.Height, v.held())
	s.Events = e.shown()
	c = we.cv(v)
	cv, _ := c.readVaultID(v.id)
	vv := &VaultView{Locked: cv.amount, BestState: -1, PublishedState: -1, ClockTotal: we.delay, States: []StateView{},
		UserDeposit: cv.userDep, ExchDeposit: cv.exchDep, FundPending: v.capPending, ExitSent: cv.exitStart != 0,
		Address: c.contract + " (vault #" + v.id.String() + ")", CloseKind: v.closed, CloseTxid: v.closeTx,
		Scripts: []Labelled{
			{"Settle now: both sign a separate settle message for the latest state", "settle(id, nonce, userAmount, userSig, exchangeSig)\nsignatures are on settleHash(...), not on a trade state\n" + ruleSig},
			{"During the " + durText(we.delay) + " exit window", "submitState(...)\nrequire(nonce > bestNonce)   // only a newer state wins"},
			{"After the window", "finalize(id)\npays the newest submitted state, or refunds each side its own deposit if nobody submitted one"},
		}}
	if c.sol != nil {
		at, _ := solVaultOf(v.id)
		if len(v.states) == 0 { // not in a block yet: the address may still change
			vv.Address = c.contract + " (the program; the vault gets its own address here once it is in a block)"
		} else {
			vv.Address = at.String() + " (program " + c.contract + ")"
		}
		rule := "a signature check from each side right before this step\n(Solana's own Ed25519 program), on this vault, this number and this split"
		vv.Scripts = []Labelled{
			{"Settle now: both sign a separate settle message for the latest state", "settle(vault, nonce, userAmount)\n" + rule},
			{"During the " + durText(we.delay) + " exit window", "submitState(vault, nonce, userAmount)\n" + rule + "\nrequire(nonce > bestNonce)   // only a newer state wins"},
			{"After the window", "finalize(vault)\npays the newest submitted state, or refunds each side its own deposit if nobody submitted one"},
		}
	}
	if p := v.pq; p != nil {
		vv.Address = c.contract + " (quantum-resistant vault #" + v.id.String() + ")"
		vv.PQ = &PQView{Used: p.book.next, TheirUsed: p.theirMax + 1, Total: pqExitPage}
		pqRule := "each signature is a one-time hash-based signature (WOTS+ in a Merkle tree, keccak256),\nchecked against the 32-byte key of each side's book of 1,024 one-time keys"
		vv.Scripts = []Labelled{
			{"Settle now: both sign a separate settle message for the latest state", "settle(id, nonce, userAmount, userSig, exchangeSig)\n" + pqRule},
			{"Start the exit window", "requestExit(id, byExchange, sig)\nsig: a one-time signature on exitHash(id) from your book (or the exchange's)"},
			{"During the " + durText(we.delay) + " exit window", "submitState(id, nonce, userAmount, userSig, exchangeSig)\nrequire(nonce > bestNonce)   // only a newer state wins"},
			{"After the window", "finalize(id)\npays the newest submitted state, or refunds each side its own deposit if nobody submitted one\npayouts go to the ordinary addresses that opened and funded the vault"},
		}
	}
	if len(v.states) > 0 {
		l := v.latest()
		vv.UserSats, vv.ExchSats = l.UserSats, l.ExchSats
	} else {
		vv.UserSats = cv.amount
	}
	for _, st := range v.states {
		vv.States = append(vv.States, StateView{Index: st.Index, Label: st.Label, UserSats: st.UserSats, ExchSats: st.ExchSats})
	}
	if cv.exitStart != 0 {
		vv.ClockStarted = true
		done := now - cv.exitStart
		if done > we.delay {
			done = we.delay
		}
		vv.ClockDone, vv.ClockReady = done, done >= we.delay
		if cv.hasBest {
			vv.BestState = int(cv.bestNonce)
		}
	}
	switch {
	case cv.closed || (v.closeTx != "" && c.receipt(v.closeTx) == 1):
		vv.Status = "closed"
		if vv.CloseKind == "" {
			vv.CloseKind = "finalized"
		}
	case v.closeTx != "":
		vv.Status = "closing"
	case v.openTx != "found" && c.receipt(v.openTx) != 1 && !we.holds(v):
		vv.Status = "funding"
	case v.exitTx != "" && cv.exitStart == 0:
		vv.Status = "exit_pending"
	case cv.exitStart != 0 && vv.ClockReady:
		vv.Status = "ready"
	case cv.exitStart != 0:
		vv.Status = "exit_window"
	case len(v.states) == 0:
		v.mined = true
		vv.Status, vv.Waiting = "agreeing", v.opening()
	case v.capPending:
		vv.Status = "funding"
	default:
		vv.Status = "open"
	}
	switch {
	case vv.Status == "funding" && len(v.states) == 0:
		s.Mempool = we.ownWaiting(v.openTx)
	case vv.Status == "exit_pending":
		s.Mempool = we.ownWaiting(v.exitTx)
	case vv.Status == "closing":
		s.Mempool = we.ownWaiting(v.closeTx)
	}
	s.Vault = vv
	return s
}

// opening says why a vault whose deposit is in a block can't be used yet.
func (v *wEthVault) opening() string {
	switch {
	case v.exchFault != "":
		return "Not trading: " + dot(v.exchFault) + " Request an exit to get your deposit back."
	case v.wait != nil && v.wait.why != "":
		return "The exchange hasn't signed the opening balance yet: " + dot(v.wait.why) + " Your wallet keeps asking."
	case v.openWhy != "":
		return v.openWhy
	}
	if v.mined {
		return "Your deposit is in a block. Your wallet and the exchange are signing the opening balance."
	}
	return "Your deposit hasn't confirmed yet: it needs a block first."
}

// confirms says how a transaction just sent gets into a block here.
func (e *EthEngine) confirms() string {
	if e.public {
		return "It confirms in the next block"
	}
	return "Mine a block to confirm it"
}

// ownWaiting counts the wallet's own transactions on this chain that aren't
// in a block yet: those sent since the program started, and the one the vault
// is waiting for (w.mu held).
func (we *wEth) ownWaiting(vaultTx string) int {
	seen := map[string]bool{}
	if vaultTx != "" {
		seen[vaultTx] = true
	}
	for _, c := range []*EthEngine{we.c, we.q} {
		for hash, t := range c.txs {
			if t.Status == "mempool" && c.receipt(hash) == 0 {
				c.lost(hash) // sent again if the network dropped it
				seen[hash] = true
			}
		}
	}
	return len(seen)
}
