package wallet

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	"castlekeep-console/nodes"
	"castlekeep-console/rules"
	"castlekeep-console/talk"

	"github.com/btcsuite/btcd/wire"
)

type wTowerRec struct{ URL, Token string }

// UseTower makes the wallet keep a separate watchtower up to date: its main
// one. It is saved, so later runs carry on with it until StopTower. In place of
// another one, that has to forget the wallet first (StopTower says why).
func (w *Wallet) UseTower(url string) error {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	if f := w.First(); f.Tower != "" && f.Tower != strings.TrimRight(url, "/") {
		if err := w.stopTower(); err != nil {
			return err
		}
	}
	for _, e := range w.allHeld() { // at each exchange it's a wallet of its own to the watchtower
		e.useTower(url)
	}
	w.Keep()
	return nil
}

func (w *Wallet) useTower(url string) {
	w.Tower = strings.TrimRight(url, "/")
	for i, m := range w.More {
		if m.URL == w.Tower { // it was one of the others: the same one, with the token it knows
			w.TowerToken = m.Token
			w.More = append(w.More[:i:i], w.More[i+1:]...)
			break
		}
	}
	if w.TowerToken == "" {
		w.TowerToken = newTowerToken()
	}
	w.towerSent, w.TowerErr = "", ""
}

// StopTower tells the watchtower to forget this wallet, then stops using it.
// It refuses if the watchtower can't be told and may have a balance to publish
// (mayPublishFor): later trades would replace that, and the exchange may punish it.
func (w *Wallet) StopTower() error {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	return w.stopTower()
}

func (w *Wallet) stopTower() error {
	defer w.Keep()
	for _, e := range w.allHeld() {
		if e.Tower == "" {
			continue
		}
		var client door.Asker = door.TowerClient
		if e.TowerHere != nil {
			client = e.TowerHere
		}
		if err := door.CallAs("the watchtower", client, e.Tower, "/v1/tower/forget", talk.TowerAuth{Wallet: e.Account, Token: e.TowerToken}, nil); err != nil && e.mayPublishFor() {
			return err
		}
		e.Tower, e.TowerToken, e.towerSent, e.TowerErr, e.TowerStat = "", "", "", "", nil
	}
	return nil
}

// mayPublishFor: the watchtower may hold a balance of an open Bitcoin or
// Litecoin vault to publish. It only gets one that pays the user more than
// their deposit. (w.mu held.)
func (w *Wallet) mayPublishFor() bool {
	for _, wc := range w.Chains {
		for _, v := range wc.Vaults() {
			if v.Closed != "" && v.CloseSure {
				continue
			}
			if len(v.Splices) > 0 || v.towerHigh {
				return true // (it may have been given one of these too)
			}
			for _, s := range v.States {
				if s.UserSats > v.Gens[s.Gen].UserDep {
					return true
				}
			}
		}
	}
	return false
}

// TowerURL is the separate watchtower in use ("" for none).
func (w *Wallet) TowerURL() string {
	w.Mu.Lock()
	defer w.Mu.Unlock()
	return w.Tower
}

// UserCopy is the user's copy of state s, signed by both.
func (v *WVault) UserCopy(g *rules.Vgen, s *rules.Pstate) *wire.MsgTx {
	sp := v.Def.StatePath(g)
	return sp.Both(s.Utx, sp.Sign(s.Utx, v.Key), s.ExchSigU)
}

// PenaltySweep takes the exchange's share of revoked state s with its secret.
// Its txid doesn't depend on the signature, so the wallet can recognise the
// watchtower's copy on the chain.
func (v *WVault) PenaltySweep(s *rules.Pstate) *wire.MsgTx {
	return s.R.RevPath(v.Def, s.RAmt).SweepTx(s.ROut(), 0, v.Key, v.Def.UserSweep, s.RSecret)
}

// maybeOff: the file is from the moment a trade was being agreed, and until
// the exchange has answered, that trade may have been called off since. The
// watchtower got that state before the file did, so there's nothing to add
// that couldn't be wrong.
func (v *WVault) maybeOff() bool { return v.Wait != nil && !v.Sure }

// towerUpdate is everything the watchtower needs. (w.mu held.)
func (w *Wallet) towerUpdate() talk.TowerUpdate {
	u := talk.TowerUpdate{Wallet: w.Account, Token: w.TowerToken, Name: w.Name}
	if w.main != nil {
		u.Name = strings.TrimSpace(w.Name + " at " + w.About().Name)
	}
	for _, id := range basics.SortedKeys(w.Chains) {
		for _, v := range w.Chains[id].Vaults() {
			if len(v.States) == 0 {
				continue
			}
			// Done only once it's in a block: until then something else may close
			// the vault instead, with an old balance, while this wallet isn't running.
			tv := &talk.TowerUTXOVault{Chain: id, VaultID: v.ID, Done: v.over()}
			for gi, g := range v.Gens {
				var l *rules.Pstate
				for _, s := range v.States {
					if s.Gen == gi {
						l = s
					}
				}
				if l == nil || gi == len(v.Gens)-1 && v.maybeOff() {
					continue
				}
				tg := &talk.TowerGen{ExitTxid: g.ExitTx.TxHash().String(), LatestIndex: l.Index, Agreed: l.Index + 1}
				if v.towerTry && gi == len(v.Gens)-1 {
					tg.Agreed-- // only offered so far (towerBefore)
				}
				if v.towerOver && gi == len(v.Gens)-1 {
					tg.LatestIndex++ // in place of an offered state the wallet is dropping (dropUTXO)
				}
				state := ""
				if l.UserSats > g.UserDep && !l.Revoked && l.ExchSigU != nil {
					c := v.UserCopy(g, l)
					tg.Latest, state = nodes.TxHex(c), c.TxHash().String()
				}
				tg.Marks = rules.TowerMarks(v.Key, tg.ExitTxid, tg.LatestIndex, state, tg.Agreed)
				tv.Gens = append(tv.Gens, tg)
			}
			// Splices the exchange may send at any time: what follows from their
			// new vault output, in case the wallet isn't running then.
			for _, c := range v.Splices {
				tg := &talk.TowerGen{ExitTxid: c.Gen.ExitTx.TxHash().String(), LatestIndex: c.St.Index}
				state := ""
				if c.St.UserSats > c.Gen.UserDep {
					u := v.UserCopy(c.Gen, c.St)
					tg.Latest, state = nodes.TxHex(u), u.TxHash().String()
				}
				tg.Marks = rules.TowerMarks(v.Key, tg.ExitTxid, tg.LatestIndex, state, 0)
				tv.Gens = append(tv.Gens, tg)
			}
			for _, s := range v.States {
				if s.Revoked && s.RSecret != nil && s.RIdx >= 0 {
					tv.Breaches = append(tv.Breaches, &talk.TowerBreach{Index: s.Index, StateTxid: s.Etx.TxHash().String(), Exit: v.Gens[s.Gen].ExitTx.TxHash().String(), Sweep: nodes.TxHex(v.PenaltySweep(s))})
				}
			}
			u.UTXO = append(u.UTXO, tv)
		}
	}
	for _, id := range basics.SortedKeys(w.EVM) {
		we := w.EVM[id]
		v := we.Vault
		if v == nil || len(v.States) == 0 {
			continue
		}
		l := v.Latest()
		u.EVM = append(u.EVM, &talk.TowerEVMVault{Chain: id, VaultID: v.ID.String(), Contract: we.Cv(v).Contract, PQ: v.PQ != nil, Index: l.Index,
			UserSats: l.UserSats, Least: v.least(), UserSig: l.UserSig, ExchSig: l.ExchSig, Done: v.CloseSure})
	}
	return u
}

// towerPrint changes whenever the watchtower needs a new update. (w.mu held.)
func (w *Wallet) towerPrint() string {
	var b strings.Builder
	for _, id := range basics.SortedKeys(w.Chains) {
		for _, v := range w.Chains[id].Vaults() {
			revoked := 0
			for _, s := range v.States {
				if s.Revoked {
					revoked++
				}
			}
			fmt.Fprintf(&b, "%s/%s/%d/%d/%d/%v/%d/%v;", id, v.ID, len(v.Gens), len(v.States), revoked, v.over(), len(v.Splices), v.maybeOff())
		}
	}
	for _, id := range basics.SortedKeys(w.EVM) {
		if v := w.EVM[id].Vault; v != nil {
			fmt.Fprintf(&b, "%s/%s/%d/%v;", id, v.Key(), len(v.States), v.CloseSure)
		}
	}
	return b.String()
}

// towerMark is a towerPrint short enough to send along.
func towerMark(print string) string {
	h := sha256.Sum256([]byte(print))
	return hex.EncodeToString(h[:16])
}

// TowerSend gives the watchtower anything new, and refreshes its status every
// 10 seconds. After a failure it waits 15 seconds before trying again, unless
// now is set. (w.mu held.)
func (w *Wallet) TowerSend(now bool) error {
	if w.Tower == "" {
		return nil
	}
	fp := w.towerPrint()
	if w.main != nil && fp == "" && w.TowerStat == nil && !now {
		return nil // nothing at this exchange so far
	}
	wait := 10 * time.Second
	if w.TowerErr != "" {
		wait = 15 * time.Second
	} else if fp != w.towerSent {
		wait = 0
	}
	if !now && time.Since(w.TowerAt) < wait {
		return nil
	}
	var st talk.TowerStatus
	var err error
	var client door.Asker = door.TowerClient
	if w.TowerHere != nil {
		client = w.TowerHere
	}
	if !w.TowerAsked && w.unsure() {
		// What it has before this wallet's file changes it: a file can be behind (wallet/catchup.go).
		err = door.CallAs("the watchtower", client, w.Tower, "/v1/tower/status", talk.TowerAuth{Wallet: w.Account, Token: w.TowerToken}, &st)
		if err != nil && (!basics.Refused(err) || tooOften(err)) {
			w.TowerAt, w.TowerErr = time.Now(), err.Error()
			return err
		}
		w.TowerKnew, w.TowerAsked, st = w.ownWords(st.Newest), true, talk.TowerStatus{}
	}
	// A full update (which also signs the wallet up) unless the watchtower already
	// has everything: then just its status. After any failure, a full update again.
	if fp == w.towerSent && w.TowerStat != nil && w.TowerErr == "" && !now {
		err = door.CallAs("the watchtower", client, w.Tower, "/v1/tower/status", talk.TowerAuth{Wallet: w.Account, Token: w.TowerToken}, &st)
		if err == nil && st.Print != "" && st.Print != towerMark(fp) {
			fp = "" // it was put back from an older copy of its file: everything again, with the next round
		}
	} else {
		u := w.towerUpdate()
		u.Print = towerMark(fp)
		err = door.CallAs("the watchtower", client, w.Tower, "/v1/tower/update", u, &st)
	}
	w.TowerAt = time.Now()
	if err != nil {
		w.TowerErr = err.Error()
		return err
	}
	w.towerSent, w.TowerStat, w.TowerErr = fp, &st, ""
	return nil
}

// TowerBefore hands the watchtower state st (not yet in v.states) before the
// wallet gives up the previous state's secret. (w.mu held.)
func (w *Wallet) TowerBefore(v *WVault, st *rules.Pstate) error {
	if w.Tower == "" {
		return nil
	}
	v.States, v.towerOffer, v.towerTry = append(v.States, st), true, true
	v.towerHigh = v.towerHigh || st.UserSats > v.Gens[st.Gen].UserDep
	defer func() { v.States, v.towerTry = v.States[:len(v.States)-1], false }()
	return w.TowerSend(true)
}

// TowerNote is a line for the page about the separate watchtower. (w.mu held.)
func (w *Wallet) TowerNote(chain string) string {
	if w.Tower == "" {
		return ""
	}
	at := "Separate watchtower at " + w.Tower + ": "
	if w.TowerErr != "" {
		if !strings.Contains(w.TowerErr, "Couldn't reach") {
			return at + "it refused the last update (" + w.TowerErr + "). Trades on Bitcoin and Litecoin wait until it takes one."
		}
		return at + "can't be reached right now. Trades on Bitcoin and Litecoin wait until it's back, so it never holds a state you've given up."
	}
	st := w.TowerStat
	if st == nil {
		return at + "connecting…"
	}
	runs := false
	for _, c := range st.Chains {
		runs = runs || c == chain
	}
	name := strings.ToUpper(chain)
	if nodes.IsEVM(chain) {
		name = nodes.EVMName(chain)
	}
	if !runs {
		return at + "it isn't watching " + name + " (it was started without it)."
	}
	s := at + "nothing to watch for you right now"
	if st.Vaults > 0 {
		s = at + fmt.Sprintf("watching %s for you, with %s ready to send if needed", basics.Plural(st.Vaults, "vault"), basics.Plural(st.Ready, "transaction"))
		if st.Ready == 0 {
			s = at + fmt.Sprintf("watching %s for you (nothing it would need to send yet)", basics.Plural(st.Vaults, "vault"))
		}
	}
	if st.LastCheck == 0 {
		s += "; it hasn't looked at the chains yet."
	} else {
		ago := time.Since(time.Unix(st.LastCheck, 0)).Round(time.Second)
		if ago < 0 {
			ago = 0
		}
		s += fmt.Sprintf("; it last looked %s ago.", ago)
	}
	for _, c := range st.FeeLow {
		if c == chain {
			at := st.FeeAddr
			if nodes.IsSol(chain) {
				at = st.SolAddr
			}
			s += fmt.Sprintf(" It needs a little test %s for fees at %s.", EVMTicker(basics.NetOf(chain)), at)
		}
	}
	if n := len(st.Events); n > 0 {
		e := st.Events[n-1]
		if i := strings.Index(e, "  "); i >= 0 {
			e = e[i+2:]
		}
		s += " Latest: " + e
	}
	return s
}

func EVMTicker(chain string) string {
	if c, ok := nodes.EVMByID(chain); ok {
		return c.Ticker
	}
	return "ETH"
}
