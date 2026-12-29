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
		out.Vaults = append(out.Vaults, XVaultView{xe.id + "-" + vaultLabel(xe.id, id), v.account, xe.id, st, l.UserSats, l.ExchSats, len(v.states), v.events})
	}
}

// walletEthEngine lets the usual page drive the wallet's Ethereum.
type walletEthEngine struct {
	w      *Wallet
	id     string // eth, pol, base, bnb or avax
	info   ChainInfo
	chains string
	eventLog
	copied   int
	copiedOf *wEthVault // whose Events they are
	lastNote string     // public test networks: the last setup note shown
}

func (e *walletEthEngine) Info() ChainInfo     { return e.info }
func (e *walletEthEngine) Start()              {}
func (e *walletEthEngine) Stop()               {}
func (e *walletEthEngine) UseAccount(*Account) {}

func (e *walletEthEngine) Do(r ActionReq) error {
	defer e.w.Save()
	w := e.w
	var err error
	ok := ""
	var before, got int64 // for the history (wallet_history.go)
	if r.Action == "settle" || r.Action == "exit" || r.Action == "claim" {
		if v := e.Snapshot().Vault; v != nil {
			before = v.UserSats // (also before the opening balance is signed)
		}
	}
	if err := w.feeShown(e.id, r); err != nil { // exchange_fee.go
		e.add(w.evm[e.id].c.height(), "bad", "Refused", err.Error(), "")
		return err
	}
	switch r.Action {
	case "starter":
		if got, err = w.Starter(e.id); err == nil {
			ok = "Received " + fmtCoin(got, e.info.Ticker) + " of starter coins from the server. " + e.nextBlock()
		}
	case "send":
		var q SendQuote
		if q, err = w.Send(SendReq{Chain: e.id, Address: r.Address, Sats: r.Sats, All: r.All, Pays: r.Pays, Trust: r.Trust, Text: r.Text, Tell: r.Tell, Code: r.Code}, true); err == nil {
			ok = sendText(q, e.info.Ticker, map[bool]string{true: "It confirms in a few seconds.", false: "Mine a block to confirm it."}[e.info.Public])
		}
	case "faucet":
		if isUSD(e.id) {
			err = userErr("Dollars come from your money on the exchange: move some in.")
			break
		}
		if e.info.Public {
			if bal := w.EthBalance(e.id); bal > 0 {
				ok = "Your address holds " + fmtCoin(bal, e.info.Ticker)
			} else {
				err = userErr("Nothing has arrived at %s yet. Coins from a faucet show up in a block or two (a few seconds).", w.EthAddress(e.id))
			}
			break
		}
		if err = call(e.chains, "/faucet", FaucetReq{Chain: e.id, Addr: w.evm[e.id].addr, Sats: unit}, nil); err == nil {
			ok = "Received 1 test " + e.info.Ticker
		}
	case "mine":
		if e.info.Public {
			err = userErr("Blocks come by themselves on this network; there's nothing to mine.")
			break
		}
		if err = call(e.chains, "/mine", MineReq{Chain: netOf(e.id), N: r.N, Secs: r.Secs}, nil); err == nil {
			w.tickExchanges()
			w.Tick()
			ok = "Moved the " + e.info.Name + " test chain forward"
		}
	case "lock":
		if err = w.EthOpen(e.id, r.Sats, r.PQ); err == nil {
			kind := ""
			if r.PQ {
				kind = " into a quantum-resistant vault"
			}
			ok = "Locked " + fmtCoin(r.Sats, e.info.Ticker) + kind + ". " + e.nextBlock() + "; your wallet then agrees state #0 with the exchange"
		}
	case "order":
		if r.Side == "sell" && isUSD(r.To) {
			ok, err = w.SellToDollars(e.id, r.To, r.Sats, r.Price)
		} else if isUSD(e.id) {
			if err = w.EthOrder(e.id, r.Side, r.Sats); err == nil {
				ok = map[string]string{"buy": "Moved " + fmtCoin(r.Sats, "USD") + " into your vault", "sell": "Moved " + fmtCoin(r.Sats, "USD") + " to the exchange"}[r.Side]
			}
		} else if err = w.OrderAt(e.id, r.Side, r.Sats, r.Price); err == nil {
			ok = "Order filled: " + r.Side + " " + fmtCoin(r.Sats, e.info.Ticker) + ". Both signatures checked"
		}
	case "settle":
		if err = w.EthSettle(e.id); err == nil {
			ok = "Settled: both signed the settle message for the latest state"
		}
	case "exit":
		if err = w.EthExit(e.id); err == nil {
			ok = "You requested an exit"
		}
	case "claim":
		if err = w.EthClaim(e.id); err == nil {
			ok = "Paid out after the window"
		}
	case "capacity":
		if err = w.EthCapacity(e.id, r.Sats); err == nil {
			ok = "The exchange is locking " + fmtCoin(r.Sats, e.info.Ticker) + ". " + map[bool]string{true: "It confirms in the next block, in a few seconds", false: "Mine a block to confirm it"}[e.info.Public]
		}
	case "cash":
		if _, err = w.AddCash(); err == nil {
			ok = "Added $10,000 of test cash on the exchange"
		}
	case "mode":
		if err = w.Admin(e.id, r.Mode, 0); err == nil {
			ok = "Exchange is now " + r.Mode
		}
	case "price":
		err = w.Admin(e.id, "", r.Price)
	case "watchtower":
		w.watchtowerOn(r.On)
		ok = map[bool]string{true: "Your watchtower is on", false: "Your watchtower is off"}[r.On]
	case "steal":
		err = userErr("In the separate programs the exchange's keys live in the exchange server, so the wallet can't make it try. The one-program console has this demo.")
	default:
		var handled bool
		if ok, err, handled = w.buyAction(e.id, e.info.Ticker, r); !handled {
			err = userErr("Unknown action.")
		}
	}
	h := e.w.evm[e.id].c.height()
	if err != nil {
		e.add(h, "bad", map[bool]string{true: "Not finished yet", false: "Refused"}[isUnfinished(err)], err.Error(), "")
		return err
	}
	if ok != "" {
		e.add(h, "ok", ok, "", "")
	}
	switch r.Action {
	case "lock", "capacity":
		w.NoteEvent(r.Action, e.id, r.Sats, 0)
	case "settle", "exit", "claim":
		w.NoteEvent(r.Action, e.id, before, 0)
		w.buyOver(e.id, r.Action)
	case "starter":
		w.NoteEvent("starter", e.id, got, 0)
	}
	return nil
}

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
func (e *walletEthEngine) warm() {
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

func (e *walletEthEngine) Snapshot() (out Snapshot) {
	e.warm()
	s := Snapshot{Chain: e.info, Available: true, Ready: true, Progress: "Ready", Watchtower: e.w.WT, HasUserWT: true, Txs: []*TxInfo{}, Exchange: e.w.url()}
	var info InfoResp
	if err := e.w.look("/v1/info", InfoReq{e.id}, &info); err == nil {
		s.Price, s.Mode, s.PriceLive, s.PriceNote = info.Price, info.Mode, info.Live, info.Note
		if s.Fee, s.FeeBook = info.Fee, info.FeeBook; isUSD(e.id) {
			s.Fee, s.FeeBook = 0, 0
		}
	} else {
		s.ExchDown = e.w.downText(err)
	}
	var cr CashResp
	if e.w.look("/v1/cashbalance", CashReq{e.w.Account}, &cr) == nil {
		s.CashCents = cr.CashCents
	}
	s.Who, s.Book = e.w.Name, e.w.bookSnapshot(e.id)
	if !isUSD(e.id) {
		s.Starter = e.w.starterView(e.id, e.info.Public)
	}
	s.CanSend = true
	e.w.mu.Lock()
	defer e.w.mu.Unlock()
	s.Tower, s.Unfinished = e.w.towerNote(e.id), e.w.unfinishedNote(e.id)
	s.CanBuy, s.Buy = true, e.w.buyView(e.id)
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
	if e.copiedOf != v { // a new vault: its steps start at the beginning
		e.copied, e.copiedOf = 0, v
	}
	for ; e.copied < len(v.Events); e.copied++ {
		e.add(s.Height, "sign", v.Events[e.copied], "", "")
	}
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

// nextBlock says how the next block comes: by itself on a public test
// network, or with the mine button on a local one.
func (e *walletEthEngine) nextBlock() string {
	if e.info.Public {
		return "It confirms in the next block, in a few seconds"
	}
	return "Mine a block"
}
