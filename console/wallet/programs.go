package wallet

// The three separate programs (Bitcoin and Litecoin for now):
//
//	go run . chains     starts the local test nodes, with a faucet and a mine button
//	go run . exchange   the exchange server: only the exchange's keys
//	go run . wallet     your wallet with the usual page: only your keys
//
// Start them in that order, each in its own Command Prompt window.
// Test networks only. Not audited.

import (
	"encoding/hex"
	"fmt"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
)

// ------------------------------------------------------------------ wallet

// WalletEngines makes the page's engines for each chain the wallet uses. On
// a private test chain a new wallet first gets test coins from the faucet;
// on a public test network say passes on where to send faucet coins.
func WalletEngines(w *Wallet, cfgs map[string]nodes.UTXOConfig, eps map[string]*nodes.EthEndpoint, chains string, loaded bool, say func(string)) []talk.Engine {
	var engines []talk.Engine
	for _, id := range []string{"btc", "ltc"} {
		if _, ok := cfgs[id]; !ok {
			continue
		}
		we := NewWalletEngine(w, id, cfgs[id].Info, chains)
		we.Coin.Model = "Separate programs: your wallet holds only your keys and checks every signature from the exchange server. " + we.Coin.Model
		we.Coin.DualFund, we.Coin.TestCash = true, true
		if cfgs[id].Network == "signet" {
			say(fmt.Sprintf("Signet: send coins to your wallet at %s (from a public signet faucet). Once coins arrive the page shows a new address; this one keeps working.", w.Address(id)))
		} else if loaded {
			// its coins are in the saved file
		} else if err := we.Do(talk.ActionReq{Action: "faucet"}); err == nil {
			we.Do(talk.ActionReq{Action: "faucet"})
			we.Do(talk.ActionReq{Action: "mine", N: 1})
		}
		engines = append(engines, we)
	}
	for _, c := range nodes.EVMAll() {
		if eps[c.ID] == nil {
			continue
		}
		ee := NewWalletEngine(w, c.ID, nodes.EVMConfig(c, "", "", "").Info, chains)
		if eps[c.ID].Public {
			ee.Coin = nodes.PublicInfo(c, eps[c.ID].ExitDelay)
		}
		ee.Coin.Model = "Separate programs: your wallet holds only your " + c.Name + " key and checks the exchange's signature on every state. " + ee.Coin.Model
		if ee.Coin.Public {
			say(fmt.Sprintf("%s: send test %s to your wallet at %s (from a faucet for %s).", ee.Coin.Name, c.Ticker, w.EthAddress(c.ID), c.Network))
		} else if loaded && w.EthBalance(c.ID) >= basics.Unit {
			// funded on an earlier run
		} else if ee.Do(talk.ActionReq{Action: "faucet"}) == nil {
			ee.Do(talk.ActionReq{Action: "faucet"})
		}
		engines = append(engines, ee)
	}
	for _, e := range engines {
		if usd := nodes.USDOn(e.Info().ID); w.EVM[usd] != nil {
			engines = append(engines, NewWalletEngine(w, usd, USDInfo(e.Info()), chains)) // wallet/dollars.go
		}
	}
	return engines
}

// BTCPage is the page's view of Bitcoin and Litecoin (wallet/page_engine.go).
type BTCPage struct {
	*WalletEngine
	good   talk.Snapshot // the last one the node answered everything for
	goodAt time.Time
}

func (e *BTCPage) public() bool { return e.Coin.Signet }

func (e *BTCPage) soon() string {
	return map[bool]string{true: "It confirms in the next block (about 10 minutes)", false: "Mine a block to confirm it"}[e.Coin.Signet]
}

func (e *BTCPage) starters() string {
	return "They can be locked once they're in a block" + map[bool]string{true: " (about 10 minutes)"}[e.Coin.Signet]
}

func (e *BTCPage) faucet() (string, error) {
	if e.Coin.Signet {
		got, err := e.w.CheckCoins(e.ID)
		if err == nil && got == 0 {
			err = basics.UserErr("Nothing new has arrived at %s yet. Coins from a faucet show up within a few seconds; they confirm in the next block (about 10 minutes).", e.w.Address(e.ID))
		}
		return "Found " + e.coins(got) + " sent to your address", err
	}
	var f talk.FaucetResp
	err := door.Call(e.Chains, "/faucet", talk.FaucetReq{Chain: e.ID, Script: e.w.WalletScript(e.ID), Sats: basics.Unit}, &f)
	if err == nil {
		e.w.AddCoins(e.ID, f.Op, f.Amt)
	}
	return "Received 1 test " + e.Coin.Ticker, err
}

func (e *BTCPage) mine(r talk.ActionReq) (string, error) {
	return fmt.Sprintf("Mined %d block(s)", r.N), door.Call(e.Chains, "/mine", talk.MineReq{Chain: e.ID, N: r.N}, nil)
}

func (e *BTCPage) lock(r talk.ActionReq) (string, error) {
	into, open := "", e.w.Open
	if r.Hidden {
		into, open = " into a hidden-key vault", e.w.OpenHidden
	}
	return "Locked " + e.coins(r.Sats) + into + ". The exchange signed the exit request and pay-back before the deposit was sent", open(e.ID, r.Sats)
}

func (e *BTCPage) own(r talk.ActionReq) (string, error, bool) {
	switch r.Action {
	case "speedup":
		ok, err := e.w.SpeedUp(e.ID)
		return ok, err, true
	case "cheat":
		return "You published an older state", e.w.Cheat(e.ID), true
	}
	return "", nil, false
}

func (e *BTCPage) height() int64 {
	e.w.Mu.Lock()
	defer e.w.Mu.Unlock()
	return e.w.Chains[e.ID].C.Height()
}

func (e *BTCPage) look() talk.Snapshot {
	s := e.w.bothSnapshot(e.ID, e.Coin, e.Coin.Signet) // wallet/both.go
	s.HiddenReady = true
	if e.Coin.Signet || e.w.findsCoins(e.ID) {
		s.ReceiveAddr = e.w.Address(e.ID)
	}
	e.w.Mu.Lock()
	defer e.w.Mu.Unlock()
	e.w.bothLocked(&s, e.ID)
	wc := e.w.Chains[e.ID]
	s.Height = wc.C.Height()
	s.Bumpable, s.FeeNote = len(wc.Bumpable()), wc.C.FeeNote()
	lockVB := int64(nodes.ChildOverheadB + nodes.ChildOutputVB)
	silent := s.Height == 0 // the node didn't answer
	if mp, err := wc.C.RPC.GetRawMempool(); err == nil {
		s.Mempool = len(mp)
	}
	for _, u := range wc.Coins {
		if wc.Spent[u.Op] {
			continue // spent by a transaction still waiting for a block
		}
		r, err := wc.C.RPC.GetTxOut(&u.Op.Hash, u.Op.Index, true)
		silent = silent || err != nil
		if err != nil || r == nil {
			continue
		}
		if r.Confirmations > 0 {
			s.WalletSats += u.Amt
			lockVB += nodes.InputVB(wc.ScriptOf(u))
		} else {
			s.WalletPend += u.Amt
		}
		if string(wc.ScriptOf(u)) == string(wc.Pay) {
			s.TaprootSats += u.Amt
		}
	}
	// The most one deposit can lock: every confirmed coin, less the fee for
	// spending them all (nodes/btc_fees.go). The page's Max button uses it.
	if s.WalletSats > 0 {
		s.MaxLock = max(0, s.WalletSats-wc.C.FeeFor(lockVB))
	}
	s.Earlier = e.w.OldNote(wc)
	if v := wc.Vault; v != nil {
		e.news(s.Height, v.held())
		s.Vault = e.VaultView(wc, v, s.Height)
	}
	s.Events = e.Shown()
	if silent { // keep showing your coins as they were, not as zero
		g := e.good
		if g.Height > 0 {
			s.Height, s.Mempool, s.WalletSats, s.WalletPend, s.TaprootSats, s.MaxLock = g.Height, g.Mempool, g.WalletSats, g.WalletPend, g.TaprootSats, g.MaxLock
			if s.Vault != nil && g.Vault != nil {
				s.Vault = g.Vault
			}
		}
		if e.goodAt.IsZero() {
			e.goodAt = time.Now()
		}
		s.NodeDown = nodeDown(e.Coin.Name, time.Since(e.goodAt))
		return s
	}
	e.good, e.goodAt = s, time.Now()
	return s
}

func (e *BTCPage) VaultView(wc *wChain, v *WVault, height int64) *talk.VaultView {
	c, g, l := wc.C, v.Gen(), v.Latest()
	var exitG *rules.Vgen // which vault output an exit was requested from
	for i, gg := range v.Gens {
		if c.IsSeen(gg.ExitTx) {
			exitG = gg
			if s := rules.LastOfGen(v.States, i); s != nil {
				g, l = gg, s // (an earlier one, if the last buying capacity never got to the chain: sendExit)
			}
		}
	}
	vv := &talk.VaultView{Locked: g.VaultAmt, UserSats: l.UserSats, ExchSats: l.ExchSats, BestState: -1,
		ClockTotal: v.Def.Delay, Revocation: true, PenaltyDelay: v.Def.D2, PublishedState: -1,
		PublishedBy: v.PublishedBy, SweepKind: v.SweepKind, CloseKind: v.Closed,
		UserDeposit: g.UserDep, ExchDeposit: g.ExchDep, ExitSent: v.ExitSent,
		FundPending: v.SpliceTx != nil && g == v.Gen() && c.Confs(v.SpliceTx) == 0,
		Scripts:     v.Def.ScriptsView(g), Hidden: v.Def.Hidden}
	if v.Published != nil {
		vv.PublishedState = v.Published.Index
	}
	vv.Address = nodes.Address(v.Def.VaultScript(g.Num), &wc.Cfg.Params)
	for _, st := range v.States {
		sv := talk.StateView{Index: st.Index, Label: st.Label, UserSats: st.UserSats, ExchSats: st.ExchSats, RevHash: hex.EncodeToString(st.RHash)}
		if st.Revoked && st.RSecret != nil {
			sv.Secret = hex.EncodeToString(st.RSecret)
		}
		vv.States = append(vv.States, sv)
	}
	// Status, from the chain as this wallet sees it.
	exitConfs := int64(0)
	if exitG != nil {
		vv.ExitSent = true
		if exitConfs = c.Confs(exitG.ExitTx); exitConfs > 0 {
			left := v.Def.Delay - exitConfs
			if left < 0 {
				left = 0
			}
			vv.ClockStarted, vv.ClockDone, vv.ClockReady = true, v.Def.Delay-left, left == 0
		}
	}
	if v.CloseTx != nil {
		vv.CloseTxid = v.CloseTx.TxHash().String()
	}
	fundConfs, _ := c.Seen(g.VaultOut.Hash)
	switch {
	case v.Closed != "" && v.CloseTx != nil && c.Confs(v.CloseTx) > 0:
		vv.Status = "closed"
	case v.Closed != "":
		vv.Status = "closing"
	case fundConfs == 0 || vv.FundPending:
		vv.Status = "funding"
	case exitG != nil && exitConfs == 0:
		vv.Status = "exit_pending"
	case exitG != nil && vv.ClockReady:
		vv.Status = "ready"
	case exitG != nil:
		vv.Status = "exit_window"
	default:
		vv.Status = "open"
	}
	return vv
}
