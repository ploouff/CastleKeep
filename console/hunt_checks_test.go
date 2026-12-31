//go:build !js

package main

// What the bug hunt (hunt_test.go) checks once everything has come to rest:
//
//   - nothing is left unfinished, and wallet and exchange hold the same
//     newest state of every open vault
//   - each account's cash is what the wallet's own history adds up to
//   - each vault's shares moved by exactly the trades in that history
//   - a closed vault paid each side what its newest state said (or more, for
//     the side that was cheated)
//   - every coin on the chain has an owner that knows about it
//   - each program comes back from its file the same, and the exchange's
//     proof of reserves holds
//
// At the end every vault is closed and every wallet sends out all it has, so
// no coin can be stuck.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/exchange"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
	"castlekeep-console/wallet"

	"github.com/btcsuite/btcd/wire"
)

// huntLedger follows the hunt's coins through the blocks of the Bitcoin and
// Litecoin chains, without asking any of the programs.
type huntLedger struct {
	h     *hunt
	next  map[string]int64 // the next block to read
	outs  map[string]map[wire.OutPoint]*wire.TxOut
	spent map[string]map[wire.OutPoint]*wire.MsgTx
	evm   map[string]int64 // contract -> the first vault number of this hunt
	paid  map[string]bool  // vaults whose payout is checked
}

func newLedger(h *hunt) *huntLedger {
	l := &huntLedger{h: h, next: map[string]int64{}, outs: map[string]map[wire.OutPoint]*wire.TxOut{}, spent: map[string]map[wire.OutPoint]*wire.MsgTx{},
		evm: map[string]int64{}, paid: map[string]bool{}}
	for _, c := range []string{"btc", "ltc"} {
		n, err := h.utxoEngine(c).RPC.GetBlockCount()
		h.ok(err)
		l.next[c], l.outs[c], l.spent[c] = n+1, map[wire.OutPoint]*wire.TxOut{}, map[wire.OutPoint]*wire.MsgTx{}
	}
	if third == basics.SolID {
		h.watchSolana()
		return l
	}
	for _, k := range huntKinds() {
		l.evm[h.contract(k)] = h.nextID(k)
	}
	return l
}

// huntKinds are the contracts: "" and "q" for the third chain's vaults, and
// usdThird for dollars.
func huntKinds() []string {
	if nodes.USDOn(third) == "" {
		return []string{"", "q"}
	}
	return []string{"", "q", usdThird}
}

// huntKind is where a coin's vault is.
func huntKind(c string, pq bool) string {
	if c == usdThird {
		return usdThird
	}
	return map[bool]string{true: "q"}[pq]
}

// huntCoin is the coin of a kind of contract.
func huntCoin(kind string) string {
	if kind == usdThird {
		return usdThird
	}
	return third
}

func (h *hunt) contract(kind string) string {
	ep := h.ee.Endpoint()
	switch kind {
	case "q":
		return ep.PQContract
	case usdThird:
		return ep.USDContract
	}
	return ep.Contract
}

// light reads the vault contract straight from the node.
func (h *hunt) light(kind string) *nodes.EthEngine {
	ep := h.ee.Endpoint()
	ep.Contract = h.contract(kind)
	e := nodes.LightFor(third, ep)
	if kind == usdThird {
		return nodes.USDLight(e, ep.Contract)
	}
	return e
}

func (h *hunt) nextID(kind string) int64 {
	b, err := h.light(kind).EthCall(nodes.Calldata("nextId()"))
	h.ok(err)
	return new(big.Int).SetBytes(b).Int64()
}

func (l *huntLedger) given(chain string, op wire.OutPoint, amt int64) {
	l.outs[chain][op] = wire.NewTxOut(amt, nil)
}

func (l *huntLedger) read(chain string) {
	h, rpc := l.h, l.h.utxoEngine(chain).RPC
	tip, err := rpc.GetBlockCount()
	h.ok(err)
	for ; l.next[chain] <= tip; l.next[chain]++ {
		h.moves.Add(1)
		hash, err := rpc.GetBlockHash(l.next[chain])
		h.ok(err)
		b, err := rpc.GetBlock(hash)
		h.ok(err)
		for _, tx := range b.Transactions[1:] {
			ours, all, in, out := false, true, int64(0), int64(0)
			for _, i := range tx.TxIn {
				o := l.outs[chain][i.PreviousOutPoint]
				if o == nil {
					all = false
					continue
				}
				ours = true
				in += o.Value
				l.spent[chain][i.PreviousOutPoint] = tx
			}
			if !ours {
				continue
			}
			id := tx.TxHash()
			for i, o := range tx.TxOut {
				l.outs[chain][wire.OutPoint{Hash: id, Index: uint32(i)}] = o
				out += o.Value
			}
			if fee := in - out; all && fee > 500_000 {
				h.wrong("%s transaction %s pays a fee of %d", chain, id, fee)
			}
		}
	}
}

// ---- coming to rest

func (h *hunt) rest(why string) {
	if s := trippedOver(); s != "" {
		h.wrong("%s", s)
	}
	h.say("--- everything comes to rest (%s)", why)
	h.faults = false
	h.spells = map[string]*huntSpell{}
	h.startAll()
	for _, x := range h.xs {
		for _, c := range huntCoins() {
			x.x.Admin(talk.AdminReq{Chain: c, Mode: "honest"})
		}
	}
	for _, p := range h.progs() {
		p.crashIn, p.full = 0, 0
	}
	left := ""
	for i := 0; i < 16; i++ {
		for _, w := range h.ws {
			for _, e := range w.w.Everywhere() {
				e.Mu.Lock()
				if e.IntoNext = (time.Time{}); i > 9 { // (a move that starts now needs a few rounds too)
					e.IntoNext = time.Now().Add(time.Hour)
				}
				for k := range e.Asked {
					e.Asked[k].At -= wallet.AskedFor + 1
				}
				for c, b := range e.Buys {
					if b.End == "" && i > 5 {
						b.Until = 1
					}
					b.Next = time.Time{}
					_ = c
				}
				e.Mu.Unlock()
			}
		}
		h.pressAgain()
		for _, c := range huntChains {
			h.blocks(c, 1, 0)
		}
		h.tick()
		if left = h.leftOver(); left == "" && i >= 2 {
			break
		}
	}
	if left != "" {
		h.wrong("still unfinished at rest: %s", left)
		return
	}
	h.arrivedLate()
	for _, w := range h.ws {
		if w.old {
			h.coinsBack(w)
		}
	}
	h.check()
	if len(h.found) == 0 {
		h.reserves()
	}
	if len(h.found) == 0 && h.chance(0.3) {
		for _, p := range h.progs() {
			h.again(p)
		}
	}
	h.faults = true
}

// pressAgain asks for buying capacity again where the page says so: the
// exchange lost its half of an unfinished one when it stopped.
func (h *hunt) pressAgain() {
	for _, w := range h.ws {
		for at, e := range w.w.Everywhere() {
			for _, c := range []string{"btc", "ltc"} {
				var sats int64
				if v := e.Chains[c].Vault; v != nil && v.Closed == "" && len(v.Splices) > 0 && v.Splices[len(v.Splices)-1].No {
					sats = v.Splices[len(v.Splices)-1].Sats
				}
				if sats > 0 {
					h.do(w, at, talk.ActionReq{Chain: c, Action: "capacity", Sats: sats})
				}
			}
		}
	}
}

// exiting: an exit is under way on this EVM vault. Which split it pays shows
// at its end, and with that whether an unfinished trade happened.
func (h *hunt) exiting(c, key string) bool {
	pq, id, _ := rules.ParseEthVault(c, key)
	cv, err := h.light(huntKind(c, pq)).ReadVaultID(id)
	return err == nil && cv.ExitStart != 0
}

func (h *hunt) leftOver() string {
	var out []string
	add := func(f string, a ...any) { out = append(out, fmt.Sprintf(f, a...)) }
	for _, w := range h.ws {
		for at, e := range w.w.Everywhere() {
			who := w.name + " at " + h.xs[at].name
			e.Mu.Lock()
			if e.SwapOpen != nil {
				add("%s: a swap (%+v)", who, *e.SwapOpen)
			}
			if len(e.IntoVault) != 0 {
				add("%s: %v cents on their way to the dollar vault", who, e.IntoVault)
			}
			if len(e.Asked) > 0 {
				add("%s: %d orders asked for", who, len(e.Asked))
			}
			for c, b := range e.Buys {
				if b.End == "" {
					add("%s: a one-step buy on %s at step %q (%s)", who, c, b.At, b.Why)
				}
			}
			for c, wc := range e.Chains {
				if v := wc.Vault; v != nil && v.Closed == "" {
					if v.Wait != nil {
						add("%s: a trade on %s (%s)", who, c, v.WaitWhy)
					}
					if len(v.Splices) > 0 {
						add("%s: %d splices on %s", who, len(v.Splices), c)
					}
					if v.ExchFault != "" {
						add("%s: the exchange broke the rules on %s: %s", who, c, v.ExchFault)
					}
				}
			}
			for c, we := range e.EVM {
				if v := we.Vault; v != nil && v.Closed == "" {
					if v.Wait != nil && !h.exiting(c, v.Key()) {
						add("%s: a trade on %s (%s)", who, c, v.Wait.Why)
					}
					if v.CapPending || v.CapUnsure {
						add("%s: capacity on %s", who, c)
					}
					leaving := false // an older copy doesn't know of its own exit request
					if cv, err := we.Cv(v).ReadVaultID(v.ID); err == nil && v.Sure {
						leaving = cv.ExitStart != 0
					}
					if len(v.States) == 0 && v.ExitTx == "" && !leaving {
						add("%s: the vault on %s isn't registered: %s", who, c, v.OpenWhy)
					}
					if v.ExchFault != "" {
						add("%s: the exchange broke the rules on %s: %s", who, c, v.ExchFault)
					}
				}
			}
			e.Mu.Unlock()
		}
	}
	for _, x := range h.xs {
		x.x.Mu.Lock()
		for id, v := range x.x.Vaults {
			if v.Closed == "" && v.Opened && v.Pend != nil && v.Pend.Kind == "order" && !h.blocked(id) {
				add("%s: an offer on %s vault %s", x.name, v.Chain, id)
			}
		}
		for c, xe := range x.x.EVM {
			for id, v := range xe.Vaults {
				if !v.Closed && v.Pend != nil && v.Pend.Kind != "open" && !h.exiting(c, id) {
					add("%s: an offer (%s) on %s vault %s", x.name, v.Pend.Kind, c, id)
				}
			}
		}
		x.x.Mu.Unlock()
	}
	return strings.Join(out, "; ")
}

// ---- the books

// moved adds up what trades did to the user's side, over a vault's states.
func moved(label []string, user []int64) (n int64) {
	for i := 1; i < len(user); i++ {
		if !strings.HasPrefix(label[i], "Exchange locked") {
			n += user[i] - user[i-1]
		}
	}
	return
}

// kept checks that every buy and one-step swap that says it's done kept what
// the button promised: at most that price and fee, or at least so many coins.
func (h *hunt) kept(who string, e *wallet.Wallet, at string, hist []wallet.HEntry) {
	for chain, b := range e.Buys {
		if !b.OK || chain == usdThird {
			continue
		}
		done := false
		for _, n := range hist {
			if n.At != at || n.Kind != "buy" || n.Chain != chain || n.Note == "first coins" {
				continue
			}
			if b.Give > 0 {
				done = done || n.Note == "swap" && n.With == b.With && n.Sats >= b.Least
			} else {
				done = done || n.Sats == b.Sats && n.Price <= b.Most && n.Fee <= rules.FeeOf(basics.TradeCost(true, b.Sats, b.Most), b.Rate)
			}
		}
		if !done && len(hist) < wallet.HistKeep {
			h.wrong("%s: says it bought %s (%+v), and no trade in its history is like that", who, chain, *b)
		}
	}
	for _, n := range hist {
		if n.At == at && (n.Fee < 0 || n.Fee > rules.FeeOf(n.Cents+n.Fee, rules.FeeMost)+1) {
			h.wrong("%s: a fee of %d cents on a trade of %d", who, n.Fee, n.Cents)
		}
	}
}

func (h *hunt) check() {
	for _, c := range []string{"btc", "ltc"} {
		h.ledger.read(c)
	}
	for _, w := range h.ws {
		hist := w.w.Hist
		for at, e := range w.w.Everywhere() {
			x := h.xs[at].x
			who := w.name + " at " + h.xs[at].name
			key := map[bool]string{true: "", false: e.Key}[at == 0]
			cash, coins := int64(0), map[string]int64{}
			swaps := int64(0)
			for _, n := range hist {
				if n.At != key {
					continue
				}
				switch n.Kind {
				case "cash":
					cash += n.Cents
				case "buy":
					if n.Note == "first coins" { // these come to the wallet, not into a vault
						cash -= n.Cents
						continue
					}
					if coins[n.Chain] += n.Sats; n.With == usdThird {
						coins[usdThird] -= n.Cents * basics.USDCent
						if n.Note == "swap" {
							swaps++
						}
					} else {
						cash -= n.Cents
					}
				case "sell":
					if coins[n.Chain] -= n.Sats; n.With == usdThird {
						coins[usdThird] += n.Cents * basics.USDCent
					} else {
						cash += n.Cents
					}
				case "movein":
					cash -= n.Cents
					coins[usdThird] += n.Sats
				case "moveout":
					cash += n.Cents
					coins[usdThird] -= n.Sats
				}
			}
			h.kept(who, e, key, hist)
			// A swap of dollars for as many coins as they buy can leave a cent,
			// which is cash then. The history only has what the coins cost.
			if over := x.CashOf[e.Account] - cash; over > 0 && over <= swaps {
				cash += over
				coins[usdThird] -= over * basics.USDCent
			}
			if got := x.CashOf[e.Account]; got != cash && !w.old {
				h.wrong("%s: the exchange says %d cents, the wallet's history adds up to %d", who, got, cash)
			}
			if x.CashOf[e.Account] < 0 {
				h.wrong("%s: cash below zero: %d", who, x.CashOf[e.Account])
			}
			for _, c := range huntCoins() {
				var got int64
				if huntEVM(c) {
					for _, v := range x.EVM[c].Vaults {
						if v.Account == e.Account {
							var l []string
							var u []int64
							for _, s := range v.States {
								l, u = append(l, s.Label), append(u, s.UserSats)
							}
							got += moved(l, u)
						}
					}
				} else {
					for _, v := range x.Vaults {
						if v.Account == e.Account && v.Chain == c {
							var l []string
							var u []int64
							for _, s := range huntStates(v) {
								l, u = append(l, s.Label), append(u, s.UserSats)
							}
							got += moved(l, u)
						}
					}
				}
				if got != coins[c] && !w.old {
					h.wrong("%s: trades moved %d on %s by the exchange's states, %d by the wallet's history", who, got, c, coins[c])
				}
				h.same(who, e, x, c)
				if !w.far && huntBehind(e, c) {
					h.wrong("%s: its %s vault had a newer state than its own file or the server's copy", who, c)
				}
			}
			h.orders(who, e, x, w.old)
		}
	}
	h.payouts(false)
	h.owners(false)
	h.contracts(false)
}

// blocked: the wallet was opened from an older copy, and an offer on this
// vault can neither be finished nor dropped: it waits for the vault to close
// (letGo in wallet/catchup.go).
func (h *hunt) blocked(id string) bool {
	for _, w := range h.ws {
		for _, e := range w.w.Everywhere() {
			for _, wc := range e.Chains {
				for _, v := range wc.Vaults() {
					if v.ID == id && v.Blocked {
						return true
					}
				}
			}
		}
	}
	return false
}

func huntBehind(e *wallet.Wallet, c string) bool {
	if we := e.EVM[c]; we != nil {
		return we.Vault != nil && we.Vault.Behind
	}
	wc := e.Chains[c]
	return wc.Vault != nil && wc.Vault.Behind
}

// huntStates are a vault's states in order, without offers that were dropped
// and published after all.
func huntStates(v *exchange.XVault) (out []*rules.Pstate) {
	for _, s := range v.States {
		if s.Index == len(out) {
			out = append(out, s)
		}
	}
	return
}

// same checks that both sides hold the same newest state of an open vault.
func (h *hunt) same(who string, e *wallet.Wallet, x *exchange.Exchange, c string) {
	if huntEVM(c) {
		v := e.EVM[c].Vault
		if v == nil || v.Closed != "" {
			return
		}
		xv := x.EVM[c].Vaults[v.Key()]
		if xv == nil && len(v.States) == 0 && (v.ExitTx != "" || h.exiting(c, v.Key())) { // (an older copy of its file doesn't know of the exit itself)
			return // its owner left before the exchange had registered it, which needs nobody
		}
		if xv != nil && len(v.States) == 0 && len(xv.States) == 0 && h.exiting(c, v.Key()) {
			return // the same, with only the exchange's half of that done
		}
		if xv == nil {
			h.wrong("%s: the exchange doesn't know %s vault %s", who, c, v.Key())
			return
		}
		if len(v.States) == 0 || len(xv.States) == 0 {
			h.wrong("%s: %s vault %s has %d states for the wallet and %d for the exchange", who, c, v.Key(), len(v.States), len(xv.States))
			return
		}
		a, b := v.Latest(), xv.Latest()
		if len(v.States) != len(xv.States) || a.UserSats != b.UserSats || a.ExchSats != b.ExchSats {
			h.wrong("%s: %s vault %s is at state #%d (%d/%d) for the wallet, #%d (%d/%d) for the exchange", who, c, v.Key(), len(v.States)-1, a.UserSats, a.ExchSats, len(xv.States)-1, b.UserSats, b.ExchSats)
		}
		cv, err := h.light(huntKind(c, v.PQ != nil)).ReadVaultID(v.ID)
		h.ok(err)
		if cv.Amount != a.UserSats+a.ExchSats {
			h.wrong("%s: %s vault %s holds %d, its newest state splits %d", who, c, v.Key(), cv.Amount, a.UserSats+a.ExchSats)
		}
		return
	}
	v := e.Chains[c].Vault
	if v == nil || v.Closed != "" {
		return
	}
	xv := x.Vaults[v.ID]
	if xv == nil {
		h.wrong("%s: the exchange doesn't know %s vault %s", who, c, v.ID)
		return
	}
	a, b := v.Latest(), xv.Latest()
	if len(v.States) != len(xv.States) || a.UserSats != b.UserSats || a.ExchSats != b.ExchSats || a.Gen != b.Gen || len(v.Gens) != len(xv.Gens) {
		h.wrong("%s: %s vault %s is at state #%d (%d/%d, output %d) for the wallet, #%d (%d/%d, output %d) for the exchange", who, c, v.ID, len(v.States)-1, a.UserSats, a.ExchSats, a.Gen,
			len(xv.States)-1, b.UserSats, b.ExchSats, b.Gen)
		return
	}
	for i := 0; i < len(v.States)-1; i++ {
		if s, t := v.States[i], xv.States[i]; !s.Revoked || s.RSecret == nil || !t.Revoked || t.USecret == nil {
			h.wrong("%s: %s vault %s: state #%d isn't given up on both sides", who, c, v.ID, i)
			return
		}
	}
	if o := h.ledger.outs[c][v.Gen().VaultOut]; o == nil || o.Value != v.Gen().VaultAmt {
		h.wrong("%s: %s vault %s isn't on the chain", who, c, v.ID)
	} else if tx := h.ledger.spent[c][v.Gen().VaultOut]; tx != nil && tx.TxHash() != v.Gen().ExitTx.TxHash() {
		h.wrong("%s: %s vault %s is spent by %s, but the wallet thinks it's open", who, c, v.ID, tx.TxHash())
	}
}

func (h *hunt) orders(who string, e *wallet.Wallet, x *exchange.Exchange, old bool) {
	for _, c := range huntChains {
		b := x.Books[c]
		if b == nil {
			continue
		}
		open := func(o *exchange.BookOrder) bool {
			id, err := e.VaultID(c)
			return err == nil && id == o.Vault
		}
		filled := map[*exchange.BookOrder]int64{}
		waits := map[*exchange.BookOrder]int64{}
		for _, l := range b.Legs {
			filled[l.Order] += l.Sats
			if !l.Done {
				waits[l.Order] += l.Sats
			}
		}
		for _, o := range b.Orders {
			if o.House || o.Account != e.Account {
				continue
			}
			if o.Left < 0 || o.Left > o.Sats {
				h.wrong("%s: order #%d has %d left of %d", who, o.ID, o.Left, o.Sats)
			}
			if n := filled[o]; n != 0 && n != o.Sats-o.Left {
				h.wrong("%s: order #%d filled %d, but its fills add up to %d", who, o.ID, o.Sats-o.Left, n)
			}
			if o.Live() && !open(o) {
				h.wrong("%s: order #%d on %s is %s, but its vault is closed", who, o.ID, c, o.Status)
			}
			if id, err := e.VaultID(usdThird); o.Pay != "" && (o.Live() || waits[o] > 0) && (err != nil || nodes.PayKey(usdThird, id) != o.Pay) {
				h.wrong("%s: order #%d on %s is %s, but the dollar vault that pays for it is closed", who, o.ID, c, o.Status)
			}
			if waits[o] > 0 && open(o) {
				h.wrong("%s: order #%d on %s has a fill of %d that isn't signed", who, o.ID, c, waits[o])
			}
			if old {
				continue
			}
			if w := e.Placed[o.ID]; w == nil && o.Live() {
				h.wrong("%s: the wallet doesn't know its order #%d on %s", who, o.ID, c)
			} else if w != nil && o.Live() && w.Left != o.Left {
				h.wrong("%s: order #%d on %s has %d left for the wallet, %d for the exchange", who, o.ID, c, w.Left, o.Left)
			}
		}
	}
}

// ---- payouts

const huntFees = 8000 // what a closing vault's own transactions may cost

func (h *hunt) payouts(last bool) {
	l := h.ledger
	for _, x := range h.xs {
		for id, v := range x.x.Vaults {
			key := x.name + "/" + v.Chain + "/" + id
			if len(v.Gens) == 0 || l.paid[key] || l.outs[v.Chain][v.Gens[0].VaultOut] == nil {
				continue
			}
			user, exch, waits, open := l.follow(v)
			if open {
				if last {
					h.wrong("%s is still open at the end (closed: %q)", key, v.Closed)
				}
				continue
			}
			if waits != "" {
				if last {
					h.wrong("%s: %s was never collected (user %d, exchange %d; published by %q, sweep %q)", key, waits, user, exch, v.PublishedBy, v.SweepKind)
				}
				continue
			}
			l.paid[key] = true
			states := huntStates(v)
			s := states[len(states)-1]
			h.paidOut(key, user, exch, s.UserSats, s.ExchSats, v.Closed+" "+v.SweepKind)
		}
	}
	for _, kind := range huntKinds() {
		for id, p := range h.evmPaid(kind) {
			for _, x := range h.xs {
				v := x.x.EVM[huntCoin(kind)].Vaults[id]
				key := x.name + "/" + huntCoin(kind) + "/" + id
				if v == nil || l.paid[key] || len(v.States) == 0 || !strings.EqualFold(p.exch, x.x.EVM[third].Addr) {
					continue
				}
				l.paid[key] = true
				h.paidOut(key, p.userGot, p.exchGot, v.Latest().UserSats, v.Latest().ExchSats, p.how)
			}
		}
	}
}

func (h *hunt) paidOut(key string, user, exch, userWant, exchWant int64, how string) {
	how = strings.TrimSpace(how)
	h.say("    %s closed (%s): user %d of %d, exchange %d of %d%s%s", key, how, user, userWant, exch, exchWant,
		map[bool]string{true: ", the user cheated"}[h.cheats[key]], map[bool]string{true: ", the exchange wasn't there or not honest"}[h.taint[key]])
	if user < userWant-huntFees && !h.cheats[key] && !(h.alone[key] && h.anyFar()) { // (a copy from long ago, and nobody to ask)
		h.wrong("%s (%s) paid the user %d instead of %d", key, how, user, userWant)
	}
	if exch < exchWant-huntFees && !h.taint[key] {
		h.wrong("%s (%s) paid the exchange %d instead of %d", key, how, exch, exchWant)
	}
	if h.cheats[key] && !h.taint[key] && user > userWant+huntFees {
		h.wrong("%s (%s): the user cheated and got %d instead of %d", key, how, user, userWant)
	}
}

func (h *hunt) anyFar() bool {
	for _, w := range h.ws {
		if w.far {
			return true
		}
	}
	return false
}

// follow finds what a Bitcoin or Litecoin vault paid, from its deposit through
// every transaction until the coins are at one side's own address.
func (l *huntLedger) follow(v *exchange.XVault) (user, exch int64, waits string, open bool) {
	d := v.Def
	at := 0
	op := v.Gens[0].VaultOut
	for { // splices
		tx := l.spent[v.Chain][op]
		if tx == nil {
			return 0, 0, "", true
		}
		if at+1 < len(v.Gens) && tx.TxHash() == v.Gens[at+1].VaultOut.Hash {
			at++
			op = v.Gens[at].VaultOut
			continue
		}
		break
	}
	var walk func(op wire.OutPoint)
	walk = func(op wire.OutPoint) {
		tx := l.spent[v.Chain][op]
		if tx == nil && l.outs[v.Chain][op].Value <= 2*nodes.TxFee {
			return // collecting it would cost more
		}
		if tx == nil {
			waits += fmt.Sprintf("%d at %s ", l.outs[v.Chain][op].Value, op)
			return
		}
		id := tx.TxHash()
		for i, o := range tx.TxOut {
			switch {
			case bytes.Equal(o.PkScript, d.UserPay), bytes.Equal(o.PkScript, d.UserAnchor), bytes.Equal(o.PkScript, d.UserSweep):
				user += o.Value
			case bytes.Equal(o.PkScript, d.ExchPay):
				exch += o.Value
			default:
				walk(wire.OutPoint{Hash: id, Index: uint32(i)})
			}
		}
	}
	walk(op)
	return user, exch, strings.TrimSpace(waits), false
}

type huntPaid struct {
	user, exch       string
	userGot, exchGot int64
	how              string
}

// evmPaid reads what the contract paid out, from its events.
func (h *hunt) evmPaid(kind string) map[string]huntPaid {
	out := map[string]huntPaid{}
	if third == basics.SolID {
		for key, p := range h.solPaid {
			if k, id, _ := strings.Cut(key, " "); k == kind {
				out[id] = p
			}
		}
		return out
	}
	c := h.light(kind)
	for _, ev := range []struct {
		name string
		at   int // the word with the user's amount
	}{{"Settled(uint256,uint64,uint256,uint256)", 1}, {"Finalized(uint256,uint256,uint256)", 0}} {
		r, err := c.Call("eth_getLogs", map[string]any{"fromBlock": "0x0", "toBlock": "latest", "address": h.contract(kind), "topics": []string{"0x" + fmt.Sprintf("%x", nodes.Keccak([]byte(ev.name)))}})
		h.ok(err)
		var logs []struct {
			Topics []string
			Data   string
		}
		h.ok(json.Unmarshal(r, &logs))
		for _, g := range logs {
			id, _ := new(big.Int).SetString(strings.TrimPrefix(g.Topics[1], "0x"), 16)
			if id.Int64() < h.ledger.evm[h.contract(kind)] {
				continue
			}
			word := func(i int) int64 {
				n, _ := new(big.Int).SetString(strings.TrimPrefix(g.Data, "0x")[i*64:(i+1)*64], 16)
				return nodes.FromWei(n)
			}
			cv, err := c.ReadVaultID(id)
			h.ok(err)
			out[rules.EthVaultKey(kind == "q", id)] = huntPaid{cv.User, cv.Exchange, word(ev.at), word(ev.at + 1), ev.name[:strings.IndexByte(ev.name, '(')]}
		}
	}
	return out
}

// ---- owners

// owners checks that every unspent coin on the Bitcoin and Litecoin chains is
// known to the program it belongs to. (A question its node didn't answer just
// now is asked again at the next tick.)
func (h *hunt) owners(last bool) {
	if h.unowned(false, last) > 0 {
		h.tick()
	}
	h.unowned(true, last)
}

func (h *hunt) unowned(tell, last bool) (missing int) {
	for _, c := range []string{"btc", "ltc"} {
		known := map[wire.OutPoint]string{}
		has := map[wire.OutPoint]bool{}
		for op, o := range h.ledger.outs[c] {
			if h.ledger.spent[c][op] != nil || o.PkScript == nil {
				continue
			}
			for _, w := range h.ws {
				if w.w.Chains[c].Ours(o.PkScript) {
					known[op] = w.name
				}
			}
			for _, x := range h.xs {
				if bytes.Equal(o.PkScript, x.x.Chains[c].Pay) {
					known[op] = x.name
				}
			}
		}
		for _, w := range h.ws {
			for _, u := range w.w.Chains[c].Coins {
				has[u.Op] = true
			}
		}
		for _, x := range h.xs {
			for _, u := range x.x.Chains[c].Coins {
				has[u.Op] = true
			}
		}
		var ops []wire.OutPoint
		for op := range known {
			ops = append(ops, op)
		}
		sort.Slice(ops, func(i, j int) bool { return ops[i].String() < ops[j].String() })
		for _, op := range ops {
			if v := h.ledger.outs[c][op].Value; !has[op] && v > rules.SendDust { // (an exit request's small outputs are only there to speed it up)
				if missing++; tell {
					h.wrong("%s doesn't know about its %s coin %s of %d", known[op], c, op, h.ledger.outs[c][op].Value)
				}
			}
		}
		if last && tell {
			for op, o := range h.ledger.outs[c] {
				if h.ledger.spent[c][op] == nil && o.PkScript != nil && known[op] == "" && o.Value > 2*nodes.TxFee {
					h.wrong("%s coin %s of %d belongs to nobody at the end", c, op, o.Value)
				}
			}
		}
	}
	return
}

// contracts checks that every open vault in the contracts is known to its
// wallet and its exchange.
func (h *hunt) contracts(last bool) {
	for _, kind := range huntKinds() {
		c := h.light(kind)
		for _, id := range h.vaultIDs(kind) {
			cv, err := c.ReadVaultID(id)
			h.ok(err)
			if cv.Closed {
				continue
			}
			key, coin := rules.EthVaultKey(kind == "q", id), huntCoin(kind)
			who, lost := "nobody", false
			for _, w := range h.ws {
				if !strings.EqualFold(w.w.EthAddress(coin), cv.User) {
					continue
				}
				who = w.name
				found := false
				for _, e := range w.w.Everywhere() {
					if v := e.EVM[coin].Vault; v != nil && v.Key() == key && v.Closed == "" {
						found = true
					}
				}
				reg := false // an exchange that knows it can tell the wallet about it
				for _, x := range h.xs {
					reg = reg || x.x.EVM[coin].Vaults[key] != nil
				}
				if !found && (reg || !w.far) {
					h.wrong("%s has forgotten its open vault %s of %d on %s", w.name, key, cv.Amount, coin)
				}
				// Put back from a copy older than the vault, which no exchange
				// heard of either: nobody is left to close it.
				lost = !found && !reg && w.far
			}
			if last && !lost {
				h.wrong("vault %s on %s (%s's) is still open at the end", key, coin, who)
			}
		}
	}
}

// ---- proof of reserves

func (h *hunt) reserves() {
	on := true
	eth := third
	if third == basics.SolID {
		eth = ""
	}
	time.Sleep(time.Second)
	for _, x := range h.xs {
		if _, err := x.x.ReservesSet(exchange.ReservesSetReq{On: &on, Chain: &eth, Now: true}); err != nil {
			h.say("no snapshot at %s: %v", x.name, err)
		}
	}
	h.blocks(third, 1, 0)
	h.tick()
}

// proof reads what the wallet itself found when it last checked.
func (h *hunt) proof(w *huntW) {
	if w.dead {
		return
	}
	for at, e := range w.w.Everywhere() {
		e.Mu.Lock()
		if e.Res != nil && e.Res.Check != nil {
			for _, it := range e.Res.Check.Items {
				if it.Result == "bad" {
					h.wrong("%s at %s: the proof of reserves doesn't hold: %s: %s", w.name, h.xs[at].name, it.What, it.Note)
				}
			}
		}
		e.Mu.Unlock()
	}
}

// ---- the end

func (h *hunt) finish() {
	h.rest("the end")
	h.faults = false
	if len(h.found) > 0 {
		return
	}
	for _, w := range h.ws {
		for at := range h.xs {
			for _, c := range huntCoins() {
				key := h.vaultKey(w, at, c)
				if key == "" {
					continue
				}
				how := huntPick(h, "settle", "settle", "exit")
				h.noteExit(w, at, c, key, how)
				h.do(w, at, talk.ActionReq{Chain: c, Action: how})
			}
		}
	}
	for round := 0; round < 3; round++ {
		for _, c := range huntChains {
			h.window(c)
		}
		for _, w := range h.ws {
			for at := range h.xs {
				for _, c := range huntCoins() {
					if key := h.vaultKey(w, at, c); key != "" {
						if out := h.do(w, at, talk.ActionReq{Chain: c, Action: "claim"}); round > 0 && out != "" {
							h.do(w, at, talk.ActionReq{Chain: c, Action: "exit"})
						}
					}
				}
			}
		}
		for i := 0; i < 26; i++ {
			for _, c := range huntChains {
				h.blocks(c, 1, 0)
			}
			if i%6 == 0 || i > 22 {
				h.tick()
			}
		}
	}
	for _, w := range h.ws {
		for at := range h.xs {
			for _, c := range huntCoins() {
				if key := h.vaultKey(w, at, c); key != "" {
					h.wrong("%s couldn't close %s", w.name, key)
				}
			}
		}
	}
	h.arrivedLate()
	for _, w := range h.ws {
		if w.old {
			h.coinsBack(w)
		}
	}
	h.check()
	h.payouts(true)
	h.owners(true)
	h.contracts(true)
	if len(h.found) > 0 {
		return
	}
	// Every coin can be spent: each wallet sends all of them away.
	for i, w := range h.ws {
		to := h.ws[(i+1)%len(h.ws)]
		for _, c := range []string{"btc", "ltc"} {
			sum := w.w.Balance(c)
			if sum < 50_000 {
				continue
			}
			q, err := w.w.Send(wallet.SendReq{Chain: c, Address: to.w.Address(c), All: true}, true)
			if err != nil {
				h.wrong("%s can't send its last %d on %s: %v", w.name, sum, c, err)
				continue
			}
			h.blocks(c, 1, 0)
			h.tick()
			if left := w.w.Balance(c); left != 0 {
				h.wrong("%s sent all of its %d on %s (%d and a fee of %d), and %d is left", w.name, sum, c, q.Sats, q.Fee, left)
			}
		}
	}
}
