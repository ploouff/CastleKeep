package exchange

// An exchange put back from a daily copy of its file (store/save_daily.go) is
// behind on every vault that traded after the copy was made. On Bitcoin and
// Litecoin that's dangerous for it: the newest state it knows may have been
// replaced since, and its secret given to the wallet. Publishing it when the
// user leaves would cost the exchange its whole share. So:
//
//   - A daily copy says that it's one (XSave.Copy). An exchange that starts from
//     one marks every open vault: until its wallet has been in touch, nothing
//     new is agreed there, and an exit waits half its window before the
//     exchange publishes the state it knows.
//   - Open limit orders are cancelled: they may have been filled since.
//   - A wallet that hears of it (FillOffer.PutBack, or a refusal with AskShow)
//     shows the exchange what it's missing (/v1/vault/show): the vault outputs and
//     states since. The exchange believes only what carries its own signature,
//     and the user's.
//
// After that an EVM vault trades on. A Bitcoin or Litecoin vault that had moved
// on can only be settled: the exchange has lost its secret for the newest
// state, so it can't give it up for a next one.
//
// What nobody can bring back: cash that changed after the copy, and vaults
// opened after it (their wallets can still leave alone, as with an exchange
// that's gone). And a wallet can keep quiet about newer states, or show one
// that isn't the newest: the wait during an exit limits that, nothing more.
//
// Test networks only. Not audited.

import (
	"fmt"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"
)

// putBackOnly: see above.
const putBackOnly = "The exchange was put back from an older copy of its records, so it can't trade in this vault any more. Press Settle to get your share back, then lock your coins again."

// putBackWhy is why its limit orders are cancelled.
const putBackWhy = "the exchange was put back from an older copy of its records"

const (
	IdsSkipped   = 1000 // order numbers the wallets may have had since the copy
	PagesSkipped = 32   // one-time keys the exchange may have used without the wallet hearing of it
)

// ------------------------------------------------------------------ the exchange's side

// putBackFrom marks what an exchange that starts from a copy can't be sure of
// (x.mu held, everything loaded). at is when the copy was made.
func (x *Exchange) putBackFrom(at int64) {
	n := 0
	x.eachVault(func(v anyVault) {
		if v.open() {
			v.base().PutBack, v.base().touched = true, true
			n++
		}
	})
	x.PutBackAt = at
	x.OrderSeq += IdsSkipped
	x.endOrders()
	fmt.Printf("This exchange starts from the daily copy of %s. Trades and cash from after that are missing. %s: nothing new happens in one until its wallet has shown what it has, which it does by itself. Open limit orders are cancelled.\n",
		time.Unix(at, 0).Format("2 Jan 15:04"), basics.Plural(n, "open vault"))
}

// PutBackNote is the admin page's line about it.
func (x *Exchange) PutBackNote() string {
	if x.PutBackAt == 0 {
		return ""
	}
	n := 0
	x.eachVault(func(v anyVault) {
		if v.base().PutBack && !v.over() {
			n++
		}
	})
	s := "This exchange was put back from its copy of " + time.Unix(x.PutBackAt, 0).Format("2 Jan 15:04") + "."
	if n > 0 {
		s += " " + basics.Plural(n, "open vault") + " still to hear from: trading there goes on once the wallet has been in touch."
	}
	return s
}

// asksToShow: a vault of this account on this coin is still to hear from.
func (x *Exchange) asksToShow(account, chain string) (asks bool) {
	if x.PutBackAt != 0 {
		x.vaultsOn(chain, func(v anyVault) {
			asks = asks || v.base().PutBack && !v.over() && v.base().Account == account
		})
	}
	return
}

// settleOnly: the exchange has no secret for the newest state.
func (v *XVault) settleOnly() bool { return len(v.States) > 0 && v.Latest().RSecret == nil }

func notTheirs(f string, a ...any) error {
	return basics.UserErr("What your wallet has of this vault doesn't check out: %s.", fmt.Sprintf(f, a...))
}

// show takes over what a wallet has and the exchange, put back from a copy,
// doesn't. Nothing changes unless all of it checks out.
func (x *Exchange) show(r talk.ShowReq) (talk.ShowResp, error) {
	x.Mu.Lock()
	defer x.Mu.Unlock()
	if nodes.IsEVM(r.Chain) {
		return x.showEVM(r)
	}
	v, xc, err := x.vault(r.VaultID)
	if err != nil {
		return talk.ShowResp{}, err
	}
	if v.Account != r.Account || v.Chain != r.Chain || len(v.States) == 0 {
		return talk.ShowResp{}, basics.UserErr(talk.UnknownVault)
	}
	if !v.PutBack {
		return talk.ShowResp{SettleOnly: v.settleOnly()}, nil
	}
	have := v.Latest()
	if len(r.States) == 0 || !rules.SameState(have, r.States[0]) || len(r.Gens) < len(v.Gens) {
		return talk.ShowResp{}, notTheirs("state #%d isn't the one the exchange has", have.Index)
	}
	gens := append([]*rules.Vgen(nil), v.Gens...)
	for i, gr := range r.Gens {
		if i < len(gens) {
			if gens[i].VaultOut != gr.Out {
				return talk.ShowResp{}, notTheirs("another deposit")
			}
			continue
		}
		g, err := v.Def.NextGen(gens, gr, rules.TheUser, rules.TheExchange) // (rules/btc.go)
		if err != nil {
			return talk.ShowResp{}, notTheirs("%v", err)
		}
		gens = append(gens, g)
	}
	states := append([]*rules.Pstate(nil), v.States...)
	var gaveUp []byte // the wallet's secret for the newest state the exchange has
	for i, sr := range r.States {
		if i == 0 {
			gaveUp = sr.USecret
			continue
		}
		s, err := v.Def.NextState(gens, states[len(states)-1], sr)
		if err != nil {
			return talk.ShowResp{}, notTheirs("%v", err)
		}
		if s.Revoked = s.Ends(rules.TheUser, s.USecret); !s.Revoked {
			s.USecret = nil
		}
		if !s.Ends(rules.TheExchange, s.RSecret) {
			s.RSecret = nil
		}
		states = append(states, s)
	}
	l := states[len(states)-1]
	if g := gens[l.Gen]; l != have && (!v.Def.StateSigned(rules.TheExchange, g, l, l.ExchSigU) || !v.Def.StateSigned(rules.TheUser, g, l, l.UserSigE)) {
		return talk.ShowResp{}, notTheirs("state #%d isn't signed by both sides", l.Index)
	}
	if err := rules.WholeRecord(gens, l); err != nil {
		return talk.ShowResp{}, notTheirs("%v", err)
	}
	splice, err := nodes.TxLoad(r.Splice)
	if err != nil {
		return talk.ShowResp{}, notTheirs("its last deposit can't be read")
	}

	// All of it checks out.
	took := len(states) - len(v.States)
	if took > 0 {
		have.End(rules.TheUser, gaveUp)
		if len(gens) > len(v.Gens) {
			v.SpliceTx, v.spliceFinished = splice, splice == nil
		}
		v.Gens, v.States, v.Pend = gens, states, nil
		v.log("The wallet showed %s from after the exchange's copy; the newest is #%d (%s)", basics.Plural(took, "state"), l.Index, l.Label)
	}
	if tx := v.Def.SettleTx(v.Gen(), l); v.settleTx == nil && xc.C.IsSeen(tx) {
		v.settleTx, v.Settling = tx, true // since the copy
	}
	v.PutBack = false
	x.endOrders()
	return talk.ShowResp{Took: took, SettleOnly: v.settleOnly()}, x.SaveNow()
}

func (x *Exchange) showEVM(r talk.ShowReq) (talk.ShowResp, error) {
	xe, v, err := x.ethVault(r.Chain, r.VaultID)
	if err != nil {
		return talk.ShowResp{}, err
	}
	if v.Account != r.Account || len(v.States) == 0 {
		return talk.ShowResp{}, basics.UserErr(talk.UnknownVault)
	}
	if !v.PutBack {
		return talk.ShowResp{}, nil
	}
	have, shown := v.Latest(), rules.EthStatesLoad(r.EVM)
	if len(shown) == 0 || shown[0].Split() != have.Split() {
		return talk.ShowResp{}, notTheirs("state #%d isn't the one the exchange has", have.Index)
	}
	states, err := rules.NextEthStates(v.States, r.EVM) // (rules/evm.go)
	if err != nil {
		return talk.ShowResp{}, notTheirs("%v", err)
	}
	c, l, took := xe.Cv(v), states[len(states)-1], len(states)-len(v.States)
	if took > 0 {
		cv, err := c.ReadVaultID(v.ID)
		if err != nil {
			return talk.ShowResp{}, err
		}
		if err := l.Split().Fits(cv); err != nil {
			return talk.ShowResp{}, notTheirs("%v", err)
		}
		if !xe.signs(v).SignedBoth(l.Split(), l.ExchSig, l.UserSig) {
			return talk.ShowResp{}, notTheirs("state #%d isn't signed by both sides", l.Index)
		}
		v.States = states
		if v.Pend != nil {
			v.Pend = nil
		}
		v.log("The wallet showed %s from after the exchange's copy; the newest is #%d (%s)", basics.Plural(took, "state"), l.Index, l.Label)
	}
	if v.PQ != nil { // no one-time key may sign twice
		b := v.PQ.Book
		for _, s := range shown {
			b.Next, v.PQ.TheirMax = max(b.Next, rules.PQPage(s.ExchSig)+1), max(v.PQ.TheirMax, rules.PQPage(s.UserSig))
		}
		b.Next = min(b.Next+PagesSkipped, rules.PQExitPage)
	}
	v.PutBack = false
	x.endOrders()
	return talk.ShowResp{Took: took}, x.SaveNow()
}
